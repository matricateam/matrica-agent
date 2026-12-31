// Package agent handles streams from an authenticated Gateway tunnel.
package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/matricateam/matrica-agent/internal/session"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

const (
	defaultProbeInterval       = 5 * time.Second
	defaultSnapshotInterval    = 30 * time.Second
	defaultProbeTimeout        = 3 * time.Second
	defaultProbeRoundTimeout   = 4 * time.Second
	defaultMaxConcurrentProbes = 8
	defaultBodyIdleTimeout     = 15 * time.Second
	instrumentationScope       = "matrica.agent"
	requestSpanName            = "matrica.agent.resource.request"
	requestMetricName          = "matrica.agent.resource.requests"
)

var (
	traceStateValuePattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,64}$`)
	displayURLPattern      = regexp.MustCompile(`^https?://[^\s@/?#]+$`)
	errUpgradeNotSupported = errors.New("HTTP upgrade is not supported in P0")
	errBodyIdleTimeout     = errors.New("upstream response body idle timeout")
)

const maxDisplayURLLength = 256

// DeviceMetadata is display-only device information reported during
// handshake and periodic status reports.
type DeviceMetadata struct {
	Hostname     string `json:"hostname,omitempty"`
	OS           string `json:"os,omitempty"`
	Arch         string `json:"arch,omitempty"`
	AgentVersion string `json:"agent_version,omitempty"`
}

func (d DeviceMetadata) isEmpty() bool {
	return d.Hostname == "" && d.OS == "" && d.Arch == "" && d.AgentVersion == ""
}

type Resource struct {
	private    bool
	ID         string `json:"id"`
	URL        string `json:"url"`
	HealthPath string `json:"health_path,omitempty"`
	DisplayURL string `json:"display_url,omitempty"`
}

type CloseNotice struct {
	Type      string `json:"type"`
	TunnelID  string `json:"tunnel_id,omitempty"`
	Reason    string `json:"reason"`
	Retryable bool   `json:"retryable"`
}

type Config struct {
	Local                 *LocalServices
	Status                *StatusTracker
	GatewayTLS            *tls.Config
	CollectorURL          string
	CollectorTLS          *tls.Config
	Resources             []Resource
	Device                DeviceMetadata
	Traces                trace.TracerProvider
	Metrics               metric.MeterProvider
	Credential            *session.Credential
	OnCloseNotice         func(CloseNotice)
	AllowedTraceStateKeys []string
	ProbeInterval         time.Duration
	SnapshotInterval      time.Duration
	ProbeTimeout          time.Duration
	ProbeRoundTimeout     time.Duration
	MaxConcurrentProbes   int
	BodyIdleTimeout       time.Duration
	Now                   func() time.Time
}

type resource struct {
	id         string
	address    string
	probeURL   string
	displayURL string
}

type routeTable struct {
	version   uint64
	resources []resource
	byID      map[string]*httputil.ReverseProxy
}

type telemetrySink struct {
	tracer   trace.Tracer
	requests metric.Int64Counter
}

type outcomeKey struct{}

type requestOutcome struct {
	statusCode   int
	agentError   string
	bodyTimedOut atomic.Bool
}

type Runtime struct {
	local               *LocalServices
	status              *StatusTracker
	routes              atomic.Pointer[routeTable]
	telemetry           atomic.Pointer[telemetrySink]
	connected           atomic.Bool
	readinessV2         atomic.Bool
	displayURLSupported atomic.Bool
	transport           *http.Transport
	proxyTransport      http.RoundTripper
	probeTransport      *http.Transport
	probeClient         *http.Client
	credential          *session.Credential
	onCloseNotice       func(CloseNotice)
	allowedTraceState   map[string]struct{}
	probeInterval       time.Duration
	probeIntervalCustom bool
	snapshotInterval    time.Duration
	probeTimeout        time.Duration
	probeRoundTimeout   time.Duration
	maxConcurrentProbes int
	bodyIdleTimeout     time.Duration
	device              DeviceMetadata
	now                 func() time.Time
	configMu            sync.Mutex
	configChanged       chan struct{}
}

// New constructs a Runtime with default settings for the supplied resources and telemetry providers.
func New(resources []Resource, traces trace.TracerProvider, metrics metric.MeterProvider) (*Runtime, error) {
	return NewWithConfig(Config{
		Resources: resources,
		Traces:    traces,
		Metrics:   metrics,
	})
}

// NewWithConfig constructs a Runtime with explicit readiness probe, lifecycle, and timeout settings.
func NewWithConfig(cfg Config) (*Runtime, error) {
	allowedKeys := make(map[string]struct{})
	if len(cfg.AllowedTraceStateKeys) == 0 {
		allowedKeys["matrica"] = struct{}{}
	} else {
		for _, k := range cfg.AllowedTraceStateKeys {
			k = strings.TrimSpace(k)
			if k == "" {
				return nil, errors.New("allowed tracestate key cannot be empty")
			}
			allowedKeys[k] = struct{}{}
		}
	}

	probeInterval := cfg.ProbeInterval
	probeIntervalCustom := probeInterval > 0
	if !probeIntervalCustom {
		probeInterval = defaultProbeInterval
	}
	snapshotInterval := cfg.SnapshotInterval
	if snapshotInterval <= 0 {
		snapshotInterval = defaultSnapshotInterval
	}
	probeTimeout := cfg.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = defaultProbeTimeout
	}
	probeRoundTimeout := cfg.ProbeRoundTimeout
	if probeRoundTimeout <= 0 {
		probeRoundTimeout = defaultProbeRoundTimeout
	}
	maxConcurrentProbes := cfg.MaxConcurrentProbes
	if maxConcurrentProbes <= 0 {
		maxConcurrentProbes = defaultMaxConcurrentProbes
	}
	bodyIdleTimeout := cfg.BodyIdleTimeout
	if bodyIdleTimeout <= 0 {
		bodyIdleTimeout = defaultBodyIdleTimeout
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	proxyBase := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		TLSHandshakeTimeout:   2 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	probeBase := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		TLSHandshakeTimeout:   2 * time.Second,
		ResponseHeaderTimeout: probeTimeout,
		IdleConnTimeout:       30 * time.Second,
	}

	rt := &Runtime{local: cfg.Local,
		status:              cfg.Status,
		transport:           proxyBase,
		proxyTransport:      &idleBodyTransport{base: proxyBase, bodyIdleTimeout: bodyIdleTimeout},
		probeTransport:      probeBase,
		probeClient:         &http.Client{Transport: probeBase, CheckRedirect: refuseRedirect},
		credential:          cfg.Credential,
		onCloseNotice:       cfg.OnCloseNotice,
		allowedTraceState:   allowedKeys,
		probeInterval:       probeInterval,
		probeIntervalCustom: probeIntervalCustom,
		snapshotInterval:    snapshotInterval,
		probeTimeout:        probeTimeout,
		probeRoundTimeout:   probeRoundTimeout,
		maxConcurrentProbes: maxConcurrentProbes,
		bodyIdleTimeout:     bodyIdleTimeout,
		device:              cfg.Device,
		now:                 nowFn,
		configChanged:       make(chan struct{}),
	}

	if err := rt.SetTelemetry(cfg.Traces, cfg.Metrics); err != nil {
		return nil, err
	}
	table, err := rt.buildRouteTable(cfg.Resources, 1)
	if err != nil {
		return nil, err
	}
	rt.routes.Store(table)
	return rt, nil
}

// SetTelemetry atomically swaps the TracerProvider and MeterProvider used for subsequent requests.
func (rt *Runtime) SetTelemetry(traces trace.TracerProvider, metrics metric.MeterProvider) error {
	if traces == nil {
		traces = tracenoop.NewTracerProvider()
	}
	if metrics == nil {
		metrics = metricnoop.NewMeterProvider()
	}
	requests, err := metrics.Meter(instrumentationScope).Int64Counter(
		requestMetricName,
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return err
	}
	rt.telemetry.Store(&telemetrySink{
		tracer:   traces.Tracer(instrumentationScope),
		requests: requests,
	})
	return nil
}

// UpdateResources atomically replaces both proxy routes and readiness probe targets.
// Invalid configurations are rejected without changing the active route table.
func (rt *Runtime) UpdateResources(resources []Resource) error {
	rt.configMu.Lock()
	defer rt.configMu.Unlock()

	var nextVersion uint64 = 1
	if current := rt.routes.Load(); current != nil {
		nextVersion = current.version + 1
	}
	table, err := rt.buildRouteTable(resources, nextVersion)
	if err != nil {
		return err
	}
	rt.routes.Store(table)
	close(rt.configChanged)
	rt.configChanged = make(chan struct{})
	return nil
}

func (rt *Runtime) currentRoutes() (*routeTable, <-chan struct{}) {
	rt.configMu.Lock()
	defer rt.configMu.Unlock()
	return rt.routes.Load(), rt.configChanged
}

func (rt *Runtime) buildRouteTable(resources []Resource, version uint64) (*routeTable, error) {
	table := &routeTable{
		version:   version,
		resources: make([]resource, 0, len(resources)),
		byID:      make(map[string]*httputil.ReverseProxy, len(resources)),
	}
	for _, entry := range resources {
		if !v1IDPattern.MatchString(entry.ID) || table.byID[entry.ID] != nil {
			return nil, errors.New("invalid or duplicate resource ID")
		}
		target, err := url.Parse(entry.URL)
		if err != nil || target.Hostname() == "" || target.User != nil ||
			(target.Scheme != "http" && target.Scheme != "https") ||
			target.RawQuery != "" || target.ForceQuery || target.Fragment != "" {
			return nil, errors.New("invalid registered resource URL")
		}
		port, err := parseValidPort(target)
		if err != nil {
			return nil, errors.New("invalid registered resource URL port")
		}
		var probeURL string
		if entry.HealthPath != "" {
			probeURL, err = resolveHealthProbeURL(target, entry.HealthPath)
			if err != nil {
				return nil, err
			}
		}

		proxy := &httputil.ReverseProxy{
			Transport:     rt.proxyTransport,
			FlushInterval: -1,
			ErrorLog:      log.New(io.Discard, "", 0),
			Rewrite: func(req *httputil.ProxyRequest) {
				req.SetURL(target)
				req.Out.URL.RawQuery = req.In.URL.RawQuery
				req.Out.URL.ForceQuery = req.In.URL.ForceQuery
				req.Out.Header.Del("X-Matrica-Resource-Id")
				req.Out.Header.Del("Upgrade")
			},
			ModifyResponse: func(response *http.Response) error {
				response.Header.Del("X-Matrica-Agent-Error")
				if response.StatusCode == http.StatusSwitchingProtocols {
					_ = response.Body.Close()
					return errUpgradeNotSupported
				}
				if outcome, ok := response.Request.Context().Value(outcomeKey{}).(*requestOutcome); ok && outcome != nil {
					outcome.statusCode = response.StatusCode
				}
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				if errors.Is(err, errUpgradeNotSupported) {
					if outcome, ok := r.Context().Value(outcomeKey{}).(*requestOutcome); ok && outcome != nil {
						outcome.statusCode = http.StatusNotImplemented
						outcome.agentError = "upgrade_not_supported"
					}
					http.Error(w, "HTTP upgrade is not supported", http.StatusNotImplemented)
					return
				}
				if outcome, ok := r.Context().Value(outcomeKey{}).(*requestOutcome); ok && outcome != nil {
					outcome.statusCode = http.StatusBadGateway
					outcome.agentError = "upstream_unavailable"
				}
				proxyError(w, "upstream_unavailable")
			},
		}
		displayURL, err := resolveDisplayURL(target, entry.DisplayURL)
		if entry.private {
			displayURL = ""
		}
		if err != nil {
			return nil, err
		}
		table.byID[entry.ID] = proxy
		table.resources = append(table.resources, resource{
			id:         entry.ID,
			address:    net.JoinHostPort(target.Hostname(), port),
			probeURL:   probeURL,
			displayURL: displayURL,
		})
	}
	if err := validateReportCapacity(table.resources, rt.reportDevice()); err != nil {
		return nil, err
	}
	return table, nil
}

// resolveDisplayURL returns a display-only scheme://host[:port] label per ADR-0008.
// It strips paths from the local target URL and rejects credentials, paths, queries,
// fragments, or unsupported schemes so secrets and sensitive paths are never reported.
func resolveDisplayURL(target *url.URL, explicit string) (string, error) {
	if explicit == "" {
		derived := target.Scheme + "://" + target.Host
		if len(derived) > maxDisplayURLLength || !displayURLPattern.MatchString(derived) {
			return "", errors.New("invalid derived resource display_url")
		}
		return derived, nil
	}
	if len(explicit) > maxDisplayURLLength || !displayURLPattern.MatchString(explicit) {
		return "", errors.New("invalid resource display_url")
	}
	parsed, err := url.Parse(explicit)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Path != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", errors.New("invalid resource display_url")
	}
	if _, err := parseValidPort(parsed); err != nil {
		return "", errors.New("invalid resource display_url")
	}
	return explicit, nil
}

func (rt *Runtime) reportDevice() *DeviceMetadata {
	if rt.device.isEmpty() {
		return nil
	}
	d := rt.device
	return &d
}

func resolveHealthProbeURL(base *url.URL, healthPath string) (string, error) {
	if healthPath == "" || healthPath[0] != '/' || (len(healthPath) > 1 && healthPath[1] == '/') {
		return "", errors.New("invalid resource health path")
	}
	for i := 0; i < len(healthPath); i++ {
		b := healthPath[i]
		if b < 0x20 || b == 0x7f || b == ' ' || b == '\\' || b == '#' {
			return "", errors.New("invalid resource health path")
		}
	}
	parsed, err := url.ParseRequestURI(healthPath)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.ForceQuery {
		return "", errors.New("invalid resource health path")
	}
	resolved := base.ResolveReference(parsed)
	if resolved.Scheme != base.Scheme || resolved.Host != base.Host {
		return "", errors.New("invalid resource health path")
	}
	return resolved.String(), nil
}

func (rt *Runtime) Connected() bool { return rt.connected.Load() }

func (rt *Runtime) serveHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := (propagation.TraceContext{}).Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		filtered := filterTraceState(sc.TraceState(), rt.allowedTraceState)
		ctx = trace.ContextWithRemoteSpanContext(ctx, sc.WithTraceState(filtered))
	}

	sink := rt.telemetry.Load()
	ctx, span := sink.tracer.Start(ctx, requestSpanName, trace.WithSpanKind(trace.SpanKindClient))
	outcome := &requestOutcome{}
	ctx = context.WithValue(ctx, outcomeKey{}, outcome)

	defer func() {
		attrs := make([]attribute.KeyValue, 0, 2)
		if isAllowedHTTPMethod(r.Method) {
			attrs = append(attrs, attribute.String("http.request.method", r.Method))
		}
		if outcome.statusCode >= 100 && outcome.statusCode <= 599 {
			attrs = append(attrs, attribute.Int("http.response.status_code", outcome.statusCode))
		}
		span.SetAttributes(attrs...)
		switch {
		case outcome.bodyTimedOut.Load():
			span.SetStatus(codes.Error, "upstream_idle_timeout")
		case outcome.agentError != "":
			span.SetStatus(codes.Error, outcome.agentError)
		case outcome.statusCode >= 500:
			span.SetStatus(codes.Error, "upstream_http_error")
		case outcome.statusCode > 0:
			span.SetStatus(codes.Ok, "")
		}
		sink.requests.Add(ctx, 1, metric.WithAttributes(attrs...))
		span.End()
	}()

	if isUpgradeRequest(r) {
		outcome.statusCode = http.StatusNotImplemented
		outcome.agentError = "upgrade_not_supported"
		http.Error(w, "HTTP upgrade is not supported", http.StatusNotImplemented)
		return
	}

	table := rt.routes.Load()
	ids := r.Header.Values("X-Matrica-Resource-Id")
	if len(ids) != 1 || !rt.local.allowed(ids[0], r.Header, table, rt) || table == nil || table.byID[ids[0]] == nil {
		outcome.statusCode = http.StatusBadGateway
		outcome.agentError = "resource_not_registered"
		proxyError(w, "resource_not_registered")
		return
	}
	r.Header.Del("X-Matrica-Resource-Revision")
	table.byID[ids[0]].ServeHTTP(w, r.WithContext(ctx))
}

func isAllowedHTTPMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return true
	default:
		return false
	}
}

func isUpgradeRequest(r *http.Request) bool {
	if r.Method == http.MethodConnect || strings.TrimSpace(r.Header.Get("Upgrade")) != "" {
		return true
	}
	for _, value := range r.Header.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

func filterTraceState(ts trace.TraceState, allowed map[string]struct{}) trace.TraceState {
	type entry struct {
		key, val string
	}
	var kept []entry
	ts.Walk(func(key, val string) bool {
		if _, ok := allowed[key]; ok && traceStateValuePattern.MatchString(val) {
			kept = append(kept, entry{key: key, val: val})
		}
		return true
	})
	var out trace.TraceState
	for i := len(kept) - 1; i >= 0; i-- {
		if next, err := out.Insert(kept[i].key, kept[i].val); err == nil {
			out = next
		}
	}
	return out
}

func proxyError(w http.ResponseWriter, reason string) {
	w.Header().Set("X-Matrica-Agent-Error", reason)
	http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
}

type idleBodyTransport struct {
	base            http.RoundTripper
	bodyIdleTimeout time.Duration
}

func (t *idleBodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	upstreamCtx, cancelUpstream := context.WithCancel(req.Context())
	resp, err := t.base.RoundTrip(req.WithContext(upstreamCtx))
	if err != nil {
		cancelUpstream()
		return nil, err
	}
	var outcome *requestOutcome
	if v, ok := req.Context().Value(outcomeKey{}).(*requestOutcome); ok {
		outcome = v
	}
	resp.Body = &idleReadCloser{
		rc:          resp.Body,
		idleTimeout: t.bodyIdleTimeout,
		cancel:      cancelUpstream,
		outcome:     outcome,
	}
	return resp, nil
}

type idleReadCloser struct {
	rc          io.ReadCloser
	idleTimeout time.Duration
	cancel      context.CancelFunc
	outcome     *requestOutcome
	timedOut    atomic.Bool
}

func (r *idleReadCloser) Read(p []byte) (int, error) {
	var timer *time.Timer
	if r.idleTimeout > 0 {
		timer = time.AfterFunc(r.idleTimeout, func() {
			r.timedOut.Store(true)
			r.cancel()
		})
	}
	n, err := r.rc.Read(p)
	if timer != nil {
		timer.Stop()
	}
	if err != nil && !errors.Is(err, io.EOF) && r.timedOut.Load() {
		if r.outcome != nil {
			r.outcome.bodyTimedOut.Store(true)
		}
		return n, errBodyIdleTimeout
	}
	return n, err
}

func (r *idleReadCloser) Close() error {
	err := r.rc.Close()
	r.cancel()
	return err
}

// Serve consumes Gateway-opened streams for one authenticated tunnel.
// The transport owns keepalive, authentication and reconnection.
func (rt *Runtime) Serve(ctx context.Context, tunnel net.Listener) error {
	if !rt.connected.CompareAndSwap(false, true) {
		return errors.New("an authenticated tunnel is already active")
	}
	defer rt.connected.Store(false)
	defer rt.transport.CloseIdleConnections()
	defer rt.probeTransport.CloseIdleConnections()

	sessionCtx, sessionCancel := context.WithCancelCause(ctx)
	defer sessionCancel(nil)

	probe := rt.startProbes(sessionCtx)
	defer func() {
		sessionCancel(nil)
		<-probe.done
	}()

	var noticeOnce sync.Once
	streams := &streamListener{
		Listener:   tunnel,
		ctx:        sessionCtx,
		report:     probe.report,
		accepted:   make(chan acceptedStream),
		acceptDone: make(chan struct{}),
		onNotice: func(notice CloseNotice) {
			noticeOnce.Do(func() {
				if !notice.Retryable && isDefinitiveCredentialReason(notice.Reason) && rt.credential != nil {
					rt.credential.Reject()
				}
				if rt.onCloseNotice != nil {
					rt.onCloseNotice(notice)
				}
				sessionCancel(&TunnelClose{
					TunnelID:  notice.TunnelID,
					Reason:    notice.Reason,
					Retryable: notice.Retryable,
				})
			})
		},
	}
	go streams.dispatch()

	server := &http.Server{
		Handler:           http.HandlerFunc(rt.serveHTTP),
		BaseContext:       func(net.Listener) context.Context { return sessionCtx },
		ErrorLog:          log.New(io.Discard, "", 0),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	stop := context.AfterFunc(sessionCtx, func() {
		_ = tunnel.Close()
		_ = server.Close()
	})
	defer stop()

	err := server.Serve(streams)
	sessionCancel(nil)
	_ = tunnel.Close()
	<-streams.acceptDone
	streams.controls.Wait()
	var notice *TunnelClose
	if errors.As(context.Cause(sessionCtx), &notice) {
		return notice
	}
	if errors.Is(err, net.ErrClosed) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func isDefinitiveCredentialReason(reason string) bool {
	switch reason {
	case "credential_revoked", "credential_expired", "credential_invalid", "node_disabled", "workspace_unbound":
		return true
	default:
		return false
	}
}

func readStreamType(conn net.Conn) (byte, error) {
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return 0, err
	}
	var preamble [4]byte
	if _, err := io.ReadFull(conn, preamble[:]); err != nil {
		return 0, err
	}
	if string(preamble[:3]) != "MT\x01" {
		return 0, errors.New("invalid stream preamble")
	}
	return preamble[3], conn.SetReadDeadline(time.Time{})
}
