package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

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
	exportBudget    = 3 * time.Second
	otlpContentType = "application/x-protobuf"
	maxOTLPResponse = 4096
)

var (
	errCredentialRejected  = errors.New("Gateway rejected the device credential")
	errInvalidOTLPResponse = errors.New("invalid OTLP Gateway response")
)

// Telemetry owns the background exporters for one device credential.
type Telemetry struct {
	Traces        *sdktrace.TracerProvider
	Metrics       *sdkmetric.MeterProvider
	httpTransport *http.Transport
	ctx           context.Context
	stop          context.CancelCauseFunc
}

// NewTelemetry sends OTLP only to the configured HTTPS Gateway origin.
// The Gateway derives the device scope from the credential on each export.
func NewTelemetry(ctx context.Context, gateway, credentialID, secret string) (*Telemetry, error) {
	tr := &http.Transport{IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 3 * time.Second}
	return newTelemetry(ctx, gateway, credentialID, secret, tr)
}

func newTelemetry(ctx context.Context, gateway, credentialID, secret string, tr *http.Transport) (*Telemetry, error) {
	origin, err := gatewayOrigin(gateway)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(credentialID) == "" || strings.TrimSpace(secret) == "" ||
		strings.ContainsAny(credentialID+secret, "\r\n") {
		return nil, errors.New("telemetry requires a valid device credential")
	}

	lifetime, stop := context.WithCancelCause(ctx)
	client := &http.Client{Transport: telemetryTransport{tr, lifetime, stop}, Timeout: exportBudget, CheckRedirect: refuseRedirect}
	headers := map[string]string{
		"X-Matrica-Credential-Id": credentialID,
		"Authorization":           "Bearer " + secret,
	}
	base := origin.String()
	retry := otlptracehttp.RetryConfig{
		Enabled: true, InitialInterval: 250 * time.Millisecond, MaxInterval: time.Second, MaxElapsedTime: exportBudget,
	}
	traceExporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(base+"/otlp/v1/traces"),
		otlptracehttp.WithHeaders(headers), otlptracehttp.WithHTTPClient(client),
		otlptracehttp.WithCompression(otlptracehttp.NoCompression), otlptracehttp.WithTimeout(exportBudget),
		otlptracehttp.WithRetry(retry),
	)
	if err != nil {
		stop(nil)
		return nil, errors.New("could not initialize trace export")
	}
	metricExporter, err := otlpmetrichttp.New(ctx,
		otlpmetrichttp.WithEndpointURL(base+"/otlp/v1/metrics"),
		otlpmetrichttp.WithHeaders(headers), otlpmetrichttp.WithHTTPClient(client),
		otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression), otlpmetrichttp.WithTimeout(exportBudget),
		otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig(retry)),
		otlpmetrichttp.WithTemporalitySelector(func(sdkmetric.InstrumentKind) metricdata.Temporality {
			return metricdata.DeltaTemporality
		}),
	)
	if err != nil {
		stop(nil)
		_ = traceExporter.Shutdown(ctx)
		return nil, errors.New("could not initialize metric export")
	}

	service := otelresource.NewSchemaless(attribute.String("service.name", "matrica-agent"))
	return &Telemetry{
		Traces: sdktrace.NewTracerProvider(sdktrace.WithResource(service),
			sdktrace.WithBatcher(traceExporter, sdktrace.WithMaxQueueSize(1024),
				sdktrace.WithMaxExportBatchSize(128), sdktrace.WithExportTimeout(exportBudget))),
		Metrics: sdkmetric.NewMeterProvider(sdkmetric.WithResource(service),
			sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter,
				sdkmetric.WithInterval(10*time.Second), sdkmetric.WithTimeout(exportBudget)))),
		httpTransport: tr,
		ctx:           lifetime,
		stop:          stop,
	}, nil
}

func (t *Telemetry) Shutdown(ctx context.Context) error {
	defer t.httpTransport.CloseIdleConnections()
	defer t.stop(nil)
	return errors.Join(t.Traces.Shutdown(ctx), t.Metrics.Shutdown(ctx))
}

func gatewayOrigin(gateway string) (*url.URL, error) {
	origin, err := url.Parse(gateway)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		(origin.EscapedPath() != "" && origin.EscapedPath() != "/") ||
		origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
		return nil, errors.New("Gateway must be an HTTPS origin")
	}
	if _, err := originPort(origin); err != nil {
		return nil, errors.New("invalid Gateway port")
	}
	origin.Path, origin.RawPath = "", ""
	return origin, nil
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type telemetryTransport struct {
	base     http.RoundTripper
	lifetime context.Context
	stop     context.CancelCauseFunc
}

func (t telemetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.lifetime.Err() != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, t.lifetime.Err()
	}
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	stop := context.AfterFunc(t.lifetime, cancel)
	defer stop()
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		return nil, errors.New("OTLP Gateway transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		t.stop(errCredentialRejected)
		return nil, errCredentialRejected
	}
	// The SDK can log response bodies, including OTLP partial-success messages.
	var sanitized []byte
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxOTLPResponse+1))
		if err != nil || len(body) > maxOTLPResponse || resp.StatusCode != http.StatusOK {
			return nil, errInvalidOTLPResponse
		}
		if mediaType := resp.Header.Get("Content-Type"); mediaType != "" || len(body) != 0 {
			value, _, err := mime.ParseMediaType(mediaType)
			if err != nil || value != otlpContentType {
				return nil, errInvalidOTLPResponse
			}
		}
		sanitized, err = sanitizeOTLPResponse(req.URL.Path, body)
		if err != nil {
			return nil, err
		}
		resp.Header.Set("Content-Type", otlpContentType)
	}
	if retryAfter := resp.Header.Get("Retry-After"); retryAfter != "" {
		resp.Header.Del("Retry-After")
		if seconds, ok := retryAfterSeconds(retryAfter, time.Now()); ok {
			// The pinned HTTP exporters cast this integer directly to time.Duration.
			// Adapt the SDK-facing response so the wire value in seconds is honored.
			resp.Header.Set("Retry-After", strconv.FormatInt(int64(time.Duration(seconds)*time.Second), 10))
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(sanitized))
	resp.ContentLength = int64(len(sanitized))
	resp.Status = strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode)
	return resp, nil
}

func retryAfterSeconds(value string, now time.Time) (int64, bool) {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		return int64(min(max(seconds, 1), 60)), true
	}
	at, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	delay := min(max(at.Sub(now), time.Second), time.Minute)
	return int64((delay + time.Second - 1) / time.Second), true
}

func sanitizeOTLPResponse(path string, body []byte) ([]byte, error) {
	const partial = "telemetry partially accepted"
	switch path {
	case "/otlp/v1/traces":
		var msg tracepb.ExportTraceServiceResponse
		if err := proto.Unmarshal(body, &msg); err != nil || msg.GetPartialSuccess().GetRejectedSpans() < 0 {
			return nil, errInvalidOTLPResponse
		}
		if result := msg.GetPartialSuccess(); result.GetRejectedSpans() > 0 || result.GetErrorMessage() != "" {
			return proto.Marshal(&tracepb.ExportTraceServiceResponse{
				PartialSuccess: &tracepb.ExportTracePartialSuccess{RejectedSpans: result.GetRejectedSpans(), ErrorMessage: partial},
			})
		}
	case "/otlp/v1/metrics":
		var msg metricpb.ExportMetricsServiceResponse
		if err := proto.Unmarshal(body, &msg); err != nil || msg.GetPartialSuccess().GetRejectedDataPoints() < 0 {
			return nil, errInvalidOTLPResponse
		}
		if result := msg.GetPartialSuccess(); result.GetRejectedDataPoints() > 0 || result.GetErrorMessage() != "" {
			return proto.Marshal(&metricpb.ExportMetricsServiceResponse{
				PartialSuccess: &metricpb.ExportMetricsPartialSuccess{RejectedDataPoints: result.GetRejectedDataPoints(), ErrorMessage: partial},
			})
		}
	default:
		return nil, errInvalidOTLPResponse
	}
	return nil, nil
}
