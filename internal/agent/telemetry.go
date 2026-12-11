package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/matricateam/matrica-agent/internal/session"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	otelresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

const (
	exportBudget             = 30 * time.Second
	otlpContentType          = "application/x-protobuf"
	maxOTLPRequestBytes      = 1 << 20
	maxOTLPResponseBytes     = 64 << 10
	partialAcceptedFixedText = "telemetry partially accepted"
)

var (
	v1IDPattern            = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	errCredentialRejected  = errors.New("Gateway rejected the device credential")
	ErrNodeAccessDenied    = errors.New("Gateway denied access for this device")
	errInvalidOTLPResponse = errors.New("invalid OTLP response")
)

// DeviceCredential binds tunnel and OTLP telemetry export to one issued device credential.
type DeviceCredential struct {
	ID        string
	Secret    string
	ExpiresAt time.Time
	Session   *session.Credential
}

func (c DeviceCredential) String() string {
	return "DeviceCredential{ID:" + c.ID + ",Secret:[REDACTED]}"
}

func (c DeviceCredential) GoString() string {
	return c.String()
}

// Telemetry owns the background exporters for one device credential.
type Telemetry struct {
	Traces        *sdktrace.TracerProvider
	Metrics       *sdkmetric.MeterProvider
	httpTransport *http.Transport
	cred          DeviceCredential
	now           func() time.Time
	revoked       *atomic.Bool
	closed        atomic.Bool
	ctx           context.Context
	stop          context.CancelCauseFunc
}

type telemetryOptions struct {
	direct         bool
	transport      *http.Transport
	now            func() time.Time
	sleep          func(context.Context, time.Duration) error
	attemptTimeout time.Duration
	retryBudget    time.Duration
	initialBackoff time.Duration
	maxBackoff     time.Duration
	maxRetries     int
	metricInterval time.Duration
}

func defaultTelemetryOptions() telemetryOptions {
	return telemetryOptions{
		now:            time.Now,
		sleep:          sleepWithContext,
		attemptTimeout: 3 * time.Second,
		retryBudget:    exportBudget,
		initialBackoff: 3 * time.Second,
		maxBackoff:     15 * time.Second,
		maxRetries:     3,
		metricInterval: 10 * time.Second,
	}
}

// NewTelemetry sends OTLP only to the configured HTTPS Gateway origin.
// The Gateway derives the device scope from the credential on each export.
func NewTelemetry(ctx context.Context, gateway, credentialID, secret string) (*Telemetry, error) {
	opts := defaultTelemetryOptions()
	opts.transport = &http.Transport{IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 3 * time.Second}
	return newTelemetry(ctx, gateway, DeviceCredential{ID: credentialID, Secret: secret}, opts)
}

// NewTelemetryWithCredential binds background OTLP export to an explicit DeviceCredential lifecycle.
func NewTelemetryWithCredential(ctx context.Context, gateway string, cred DeviceCredential) (*Telemetry, error) {
	if cred.Session == nil && cred.ExpiresAt.IsZero() {
		return nil, errors.New("telemetry requires a session credential or expiration")
	}
	if cred.Session != nil && *cred.Session == (session.Credential{}) {
		return nil, errors.New("telemetry requires a non-zero session credential")
	}
	opts := defaultTelemetryOptions()
	opts.transport = &http.Transport{IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 3 * time.Second}
	return newTelemetry(ctx, gateway, cred, opts)
}

func newTelemetry(ctx context.Context, gateway string, cred DeviceCredential, opts telemetryOptions) (*Telemetry, error) {
	origin, err := gatewayOrigin(gateway)
	if err != nil {
		return nil, err
	}
	if !v1IDPattern.MatchString(cred.ID) || cred.Secret == "" ||
		strings.TrimSpace(cred.Secret) != cred.Secret || strings.ContainsAny(cred.Secret, "\r\n") {
		return nil, errors.New("telemetry requires a valid device credential")
	}
	if cred.Session == nil {
		exp := cred.ExpiresAt
		if exp.IsZero() {
			exp = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
		}
		s := session.NewCredential(exp)
		cred.Session = &s
	} else if *cred.Session == (session.Credential{}) {
		return nil, errors.New("telemetry requires a non-zero session credential")
	}

	if opts.transport == nil {
		opts.transport = &http.Transport{IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 3 * time.Second}
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.sleep == nil {
		opts.sleep = sleepWithContext
	}
	if opts.attemptTimeout <= 0 {
		opts.attemptTimeout = 3 * time.Second
	}
	if opts.retryBudget <= 0 {
		opts.retryBudget = exportBudget
	}
	if opts.initialBackoff <= 0 {
		opts.initialBackoff = 3 * time.Second
	}
	if opts.maxBackoff <= 0 {
		opts.maxBackoff = 15 * time.Second
	}
	if opts.maxRetries < 0 {
		opts.maxRetries = 0
	}
	if opts.metricInterval <= 0 {
		opts.metricInterval = 10 * time.Second
	}

	lifetime, stop := context.WithCancelCause(ctx)
	tel := &Telemetry{
		httpTransport: opts.transport,
		cred:          cred,
		now:           opts.now,
		revoked:       &atomic.Bool{},
		ctx:           lifetime,
		stop:          stop,
	}

	client := &http.Client{
		Transport: &telemetryTransport{
			base:           opts.transport,
			direct:         opts.direct,
			cred:           cred,
			now:            opts.now,
			sleep:          opts.sleep,
			attemptTimeout: opts.attemptTimeout,
			retryBudget:    opts.retryBudget,
			initialBackoff: opts.initialBackoff,
			maxBackoff:     opts.maxBackoff,
			maxRetries:     opts.maxRetries,
			revoked:        tel.revoked,
			closed:         &tel.closed,
			lifetime:       lifetime,
			stop:           stop,
		},
		CheckRedirect: refuseRedirect,
	}
	headers := map[string]string{
		"X-Matrica-Credential-Id": cred.ID,
		"Authorization":           "Bearer " + cred.Secret,
	}
	pathPrefix := "/otlp"
	if opts.direct {
		pathPrefix = ""
		headers = nil
	}
	base := origin.String()
	traceExporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(base+pathPrefix+"/v1/traces"),
		otlptracehttp.WithHeaders(headers),
		otlptracehttp.WithHTTPClient(client),
		otlptracehttp.WithCompression(otlptracehttp.NoCompression),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
	)
	if err != nil {
		stop(nil)
		return nil, errors.New("could not initialize trace export")
	}
	metricExporter, err := otlpmetrichttp.New(ctx,
		otlpmetrichttp.WithEndpointURL(base+pathPrefix+"/v1/metrics"),
		otlpmetrichttp.WithHeaders(headers),
		otlpmetrichttp.WithHTTPClient(client),
		otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression),
		otlpmetrichttp.WithTemporalitySelector(func(sdkmetric.InstrumentKind) metricdata.Temporality {
			return metricdata.DeltaTemporality
		}),
		otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig{Enabled: false}),
	)
	if err != nil {
		stop(nil)
		_ = traceExporter.Shutdown(ctx)
		return nil, errors.New("could not initialize metric export")
	}

	service := otelresource.NewSchemaless(attribute.String("service.name", "matrica-agent"))
	tel.Traces = sdktrace.NewTracerProvider(
		sdktrace.WithResource(service),
		sdktrace.WithBatcher(traceExporter,
			sdktrace.WithMaxQueueSize(1024),
			sdktrace.WithMaxExportBatchSize(128),
			sdktrace.WithExportTimeout(opts.retryBudget),
		),
	)
	tel.Metrics = sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(service),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter,
			sdkmetric.WithInterval(opts.metricInterval),
			sdkmetric.WithTimeout(opts.retryBudget),
		)),
	)
	return tel, nil
}

// Active reports whether exports are still permitted under this device credential.
func (t *Telemetry) Active() bool {
	if t == nil {
		return false
	}
	return !t.closed.Load() && !t.revoked.Load() && t.ctx.Err() == nil && t.cred.Session.CanAttempt(t.now())
}

func (t *Telemetry) Shutdown(ctx context.Context) error {
	err := errors.Join(t.Traces.Shutdown(ctx), t.Metrics.Shutdown(ctx))
	t.closed.Store(true)
	t.stop(nil)
	t.httpTransport.CloseIdleConnections()
	return err
}

func gatewayOrigin(gateway string) (*url.URL, error) {
	origin, err := url.Parse(gateway)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		(origin.EscapedPath() != "" && origin.EscapedPath() != "/") ||
		origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
		return nil, errors.New("telemetry Gateway must be an HTTPS origin")
	}
	if _, err := parseValidPort(origin); err != nil {
		return nil, errors.New("telemetry Gateway has an invalid port")
	}
	origin.Path, origin.RawPath = "", ""
	return origin, nil
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type telemetryTransport struct {
	base           http.RoundTripper
	direct         bool
	cred           DeviceCredential
	now            func() time.Time
	sleep          func(context.Context, time.Duration) error
	attemptTimeout time.Duration
	retryBudget    time.Duration
	initialBackoff time.Duration
	maxBackoff     time.Duration
	maxRetries     int
	revoked        *atomic.Bool
	closed         *atomic.Bool
	lifetime       context.Context
	stop           context.CancelCauseFunc
}

func (t *telemetryTransport) stopped() bool {
	return t.closed.Load() || t.revoked.Load() || t.lifetime.Err() != nil || !t.cred.Session.CanAttempt(t.now())
}

func (t *telemetryTransport) stoppedError() error {
	if cause := context.Cause(t.lifetime); cause != nil && cause != context.Canceled {
		return cause
	}
	if t.revoked.Load() {
		return errCredentialRejected
	}
	if !t.cred.Session.CanAttempt(t.now()) {
		return errCredentialRejected
	}
	return errors.New("OTLP telemetry credential is no longer active")
}

func (t *telemetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.stopped() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, t.stoppedError()
	}

	var payload []byte
	if req.Body != nil {
		var err error
		payload, err = io.ReadAll(io.LimitReader(req.Body, maxOTLPRequestBytes+1))
		_ = req.Body.Close()
		if err != nil {
			return nil, errors.New("OTLP request body read failed")
		}
		if len(payload) > maxOTLPRequestBytes {
			return nil, errors.New("OTLP request exceeds size limit")
		}
	}

	budgetDeadline := t.now().Add(t.retryBudget)

	backoff := t.initialBackoff
	for attempt := 0; ; attempt++ {
		if t.stopped() {
			return nil, t.stoppedError()
		}
		if err := req.Context().Err(); err != nil {
			return nil, errors.New("OTLP export canceled")
		}
		remaining := remainingBudget(req.Context(), budgetDeadline, t.now())
		if remaining <= 0 {
			return nil, errors.New("OTLP retry budget exhausted")
		}
		attemptLimit := t.attemptTimeout
		if remaining < attemptLimit {
			attemptLimit = remaining
		}

		attemptCtx, attemptCancel := context.WithTimeout(req.Context(), attemptLimit)
		stopLifetime := context.AfterFunc(t.lifetime, attemptCancel)
		attemptReq := req.Clone(attemptCtx)
		if t.direct {
			// Prevent SDK environment headers or device credentials from crossing this boundary.
			attemptReq.Header = http.Header{"Content-Type": {otlpContentType}}
		}
		if len(payload) > 0 {
			attemptReq.Body = io.NopCloser(bytes.NewReader(payload))
			attemptReq.ContentLength = int64(len(payload))
		} else {
			attemptReq.Body = http.NoBody
			attemptReq.ContentLength = 0
		}

		resp, err := t.base.RoundTrip(attemptReq)
		stopLifetime()
		if err != nil {
			attemptCancel()
			if t.stopped() {
				return nil, t.stoppedError()
			}
			if req.Context().Err() != nil {
				return nil, errors.New("OTLP transport canceled")
			}
			rem := remainingBudget(req.Context(), budgetDeadline, t.now())
			if attempt < t.maxRetries && backoff < rem {
				if sleepErr := t.sleepUntilStopped(req.Context(), backoff); sleepErr != nil || t.stopped() {
					if t.stopped() {
						return nil, t.stoppedError()
					}
					return nil, errors.New("OTLP transport canceled")
				}
				backoff = min(backoff*2, t.maxBackoff)
				continue
			}
			return nil, errors.New("OTLP transport failed")
		}

		switch {
		case resp.StatusCode == http.StatusUnauthorized && !t.direct:
			drainAndClose(resp.Body, maxOTLPResponseBytes)
			attemptCancel()
			t.cred.Session.Reject()
			t.revoked.Store(true)
			t.stop(errCredentialRejected)
			return nil, errCredentialRejected

		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable:
			retryAfterHdr := resp.Header.Get("Retry-After")
			drainAndClose(resp.Body, maxOTLPResponseBytes)
			attemptCancel()

			wait := backoff
			if retryAfter, ok := parseRetryAfter(retryAfterHdr, t.now()); ok && retryAfter > wait {
				wait = retryAfter
			}
			rem := remainingBudget(req.Context(), budgetDeadline, t.now())
			if attempt >= t.maxRetries || wait >= rem {
				return emptySanitizedResponse(resp), nil
			}
			if sleepErr := t.sleepUntilStopped(req.Context(), wait); sleepErr != nil || t.stopped() {
				if t.stopped() {
					return nil, t.stoppedError()
				}
				return nil, errors.New("OTLP export canceled")
			}
			backoff = min(backoff*2, t.maxBackoff)
			continue

		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOTLPResponseBytes+1))
			_ = resp.Body.Close()
			attemptCancel()
			if readErr != nil || len(body) > maxOTLPResponseBytes || resp.StatusCode != http.StatusOK {
				return nil, errInvalidOTLPResponse
			}
			ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
			if ct == "" {
				if len(body) > 0 {
					return nil, errInvalidOTLPResponse
				}
			} else {
				mediaType, _, parseErr := mime.ParseMediaType(ct)
				if parseErr != nil || mediaType != otlpContentType {
					return nil, errInvalidOTLPResponse
				}
			}

			sanitized, sanitizeErr := sanitizeOTLPResponse(req.URL.Path, body)
			if sanitizeErr != nil {
				return nil, sanitizeErr
			}
			if len(sanitized) > 0 {
				resp.Header.Set("Content-Type", otlpContentType)
				resp.Body = io.NopCloser(bytes.NewReader(sanitized))
				resp.ContentLength = int64(len(sanitized))
			} else {
				resp.Body = http.NoBody
				resp.ContentLength = 0
			}
			resp.Status = strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode)
			return resp, nil

		default:
			drainAndClose(resp.Body, maxOTLPResponseBytes)
			attemptCancel()
			return emptySanitizedResponse(resp), nil
		}
	}
}

func (t *telemetryTransport) sleepUntilStopped(ctx context.Context, d time.Duration) error {
	sleepCtx, cancelSleep := context.WithCancel(ctx)
	stopLifetime := context.AfterFunc(t.lifetime, cancelSleep)
	defer stopLifetime()
	defer cancelSleep()
	return t.sleep(sleepCtx, d)
}

func emptySanitizedResponse(resp *http.Response) *http.Response {
	resp.Body = http.NoBody
	resp.ContentLength = 0
	resp.Status = strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode)
	return resp
}

func drainAndClose(body io.ReadCloser, limit int64) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, limit))
	_ = body.Close()
}

func sanitizeOTLPResponse(path string, body []byte) ([]byte, error) {
	if len(body) == 0 {
		return nil, nil
	}
	switch path {
	case "/otlp/v1/traces", "/v1/traces":
		var msg tracepb.ExportTraceServiceResponse
		if err := proto.Unmarshal(body, &msg); err != nil || len(msg.ProtoReflect().GetUnknown()) > 0 {
			return nil, errInvalidOTLPResponse
		}
		if ps := msg.GetPartialSuccess(); ps != nil {
			rejected := ps.GetRejectedSpans()
			if rejected < 0 {
				return nil, errInvalidOTLPResponse
			}
			if rejected > 0 {
				out, err := proto.Marshal(&tracepb.ExportTraceServiceResponse{
					PartialSuccess: &tracepb.ExportTracePartialSuccess{RejectedSpans: rejected},
				})
				if err != nil {
					return nil, errInvalidOTLPResponse
				}
				return out, nil
			}
			if ps.GetErrorMessage() != "" {
				out, err := proto.Marshal(&tracepb.ExportTraceServiceResponse{
					PartialSuccess: &tracepb.ExportTracePartialSuccess{ErrorMessage: partialAcceptedFixedText},
				})
				if err != nil {
					return nil, errInvalidOTLPResponse
				}
				return out, nil
			}
		}
		return nil, nil

	case "/otlp/v1/metrics", "/v1/metrics":
		var msg metricpb.ExportMetricsServiceResponse
		if err := proto.Unmarshal(body, &msg); err != nil || len(msg.ProtoReflect().GetUnknown()) > 0 {
			return nil, errInvalidOTLPResponse
		}
		if ps := msg.GetPartialSuccess(); ps != nil {
			rejected := ps.GetRejectedDataPoints()
			if rejected < 0 {
				return nil, errInvalidOTLPResponse
			}
			if rejected > 0 {
				out, err := proto.Marshal(&metricpb.ExportMetricsServiceResponse{
					PartialSuccess: &metricpb.ExportMetricsPartialSuccess{RejectedDataPoints: rejected},
				})
				if err != nil {
					return nil, errInvalidOTLPResponse
				}
				return out, nil
			}
			if ps.GetErrorMessage() != "" {
				out, err := proto.Marshal(&metricpb.ExportMetricsServiceResponse{
					PartialSuccess: &metricpb.ExportMetricsPartialSuccess{ErrorMessage: partialAcceptedFixedText},
				})
				if err != nil {
					return nil, errInvalidOTLPResponse
				}
				return out, nil
			}
		}
		return nil, nil

	default:
		return nil, errInvalidOTLPResponse
	}
}

func parseRetryAfter(header string, now time.Time) (time.Duration, bool) {
	val := strings.TrimSpace(header)
	if val == "" {
		return 0, false
	}
	if isASCIIDigits(val) {
		secs, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return time.Duration(math.MaxInt64), true
		}
		if secs == 0 {
			return time.Second, true
		}
		if secs > int64(math.MaxInt64/time.Second) {
			return time.Duration(math.MaxInt64), true
		}
		return time.Duration(secs) * time.Second, true
	}
	target, err := http.ParseTime(val)
	if err != nil {
		return 0, false
	}
	delta := target.Sub(now)
	if delta <= 0 {
		return time.Second, true
	}
	if delta > time.Duration(math.MaxInt64)-time.Second {
		return time.Duration(math.MaxInt64), true
	}
	secs := (delta + time.Second - 1) / time.Second
	return secs * time.Second, true
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func remainingBudget(ctx context.Context, budgetDeadline time.Time, now time.Time) time.Duration {
	rem := budgetDeadline.Sub(now)
	if d, ok := ctx.Deadline(); ok {
		if ctxRem := time.Until(d); ctxRem < rem {
			rem = ctxRem
		}
	}
	return rem
}

func parseValidPort(u *url.URL) (string, error) {
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("empty port")
	}
	port := u.Port()
	if port == "" {
		if _, p, err := net.SplitHostPort(u.Host); err == nil && p == "" {
			return "", errors.New("empty port")
		}
		if u.Scheme == "https" {
			return "443", nil
		}
		return "80", nil
	}
	if !isASCIIDigits(port) {
		return "", errors.New("invalid port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("port out of range")
	}
	return port, nil
}
