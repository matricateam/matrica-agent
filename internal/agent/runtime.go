// Package agent handles streams from an authenticated Gateway tunnel.
package agent

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	instrumentationScope = "matrica.agent"
	requestSpanName      = "matrica.agent.resource.request"
	requestMetricName    = "matrica.agent.resource.requests"
)

var resourceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

type Resource struct {
	ID         string
	URL        string
	HealthPath string // Optional absolute path on the registered URL's origin.
}

type resource struct {
	id, address, healthURL string
}

type Runtime struct {
	resources    []resource
	byID         map[string]*httputil.ReverseProxy
	tracer       trace.Tracer
	requests     metric.Int64Counter
	connected    atomic.Bool
	transport    *http.Transport
	healthClient *http.Client
}

// New freezes the registered routes for the lifetime of the runtime.
func New(resources []Resource, traces trace.TracerProvider, metrics metric.MeterProvider) (*Runtime, error) {
	requests, err := metrics.Meter(instrumentationScope).Int64Counter(requestMetricName, metric.WithUnit("{request}"))
	if err != nil {
		return nil, err
	}
	rt := &Runtime{
		byID:     make(map[string]*httputil.ReverseProxy),
		tracer:   traces.Tracer(instrumentationScope),
		requests: requests,
		transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
			TLSHandshakeTimeout:   2 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second,
			IdleConnTimeout:       30 * time.Second,
		},
	}
	rt.healthClient = &http.Client{Transport: rt.transport, CheckRedirect: refuseRedirect}
	for _, entry := range resources {
		target, err := url.Parse(entry.URL)
		if err != nil || target.Hostname() == "" || target.User != nil ||
			target.RawQuery != "" || target.ForceQuery || target.Fragment != "" ||
			(target.Scheme != "http" && target.Scheme != "https") {
			return nil, errors.New("invalid registered resource URL")
		}
		if !resourceID.MatchString(entry.ID) || rt.byID[entry.ID] != nil {
			return nil, errors.New("invalid or duplicate resource ID")
		}
		port, err := originPort(target)
		if err != nil {
			return nil, err
		}
		entryConfig := resource{id: entry.ID, address: net.JoinHostPort(target.Hostname(), port)}
		if entry.HealthPath != "" {
			path, err := url.ParseRequestURI(entry.HealthPath)
			if err != nil || !strings.HasPrefix(entry.HealthPath, "/") ||
				strings.HasPrefix(path.Path, "//") || path.RawQuery != "" || path.ForceQuery || strings.Contains(entry.HealthPath, "#") {
				return nil, errors.New("health path must be an absolute path on the registered resource")
			}
			path.Scheme, path.Host = target.Scheme, target.Host
			entryConfig.healthURL = path.String()
		}
		proxy := &httputil.ReverseProxy{
			Transport: rt.transport,
			ErrorLog:  log.New(io.Discard, "", 0),
			Rewrite: func(req *httputil.ProxyRequest) {
				req.SetURL(target)
				req.Out.URL.RawQuery = req.In.URL.RawQuery
				req.Out.Header.Del("X-Matrica-Resource-Id")
			},
			ModifyResponse: func(response *http.Response) error {
				response.Header.Del("X-Matrica-Agent-Error")
				if response.StatusCode == http.StatusSwitchingProtocols {
					return errors.New("resource HTTP upgrade is unsupported")
				}
				result := response.Request.Context().Value(proxyResultKey{}).(*proxyResult)
				result.status = response.StatusCode
				response.Body = &idleResponseBody{ReadCloser: response.Body, cancel: result.cancel}
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
				result := r.Context().Value(proxyResultKey{}).(*proxyResult)
				result.status, result.failure = http.StatusBadGateway, "upstream_unavailable"
				proxyError(w, "upstream_unavailable")
			},
		}
		rt.byID[entry.ID] = proxy
		rt.resources = append(rt.resources, entryConfig)
	}
	if err := validateReportCapacity(rt.resources); err != nil {
		return nil, err
	}
	return rt, nil
}

func originPort(target *url.URL) (string, error) {
	port := target.Port()
	if port != "" || strings.HasSuffix(target.Host, ":") {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return "", errors.New("invalid registered resource port")
		}
		return port, nil
	}
	if target.Scheme == "https" {
		return "443", nil
	}
	return "80", nil
}

func (rt *Runtime) Connected() bool { return rt.connected.Load() }

type proxyResultKey struct{}

type proxyResult struct {
	status  int
	failure string
	cancel  context.CancelFunc
}

func (rt *Runtime) serveHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := (propagation.TraceContext{}).Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	parent := trace.SpanContextFromContext(ctx).WithTraceState(trace.TraceState{})
	ctx = trace.ContextWithRemoteSpanContext(ctx, parent)
	ctx, span := rt.tracer.Start(ctx, requestSpanName, trace.WithSpanKind(trace.SpanKindClient))
	defer span.End()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := proxyResult{cancel: cancel}
	defer func() {
		attrs := requestAttributes(r.Method, result.status)
		span.SetAttributes(attrs...)
		if result.status >= 400 {
			span.SetStatus(codes.Error, result.failure)
		}
		rt.requests.Add(ctx, 1, metric.WithAttributes(attrs...))
	}()

	ids := r.Header.Values("X-Matrica-Resource-Id")
	if len(ids) != 1 || rt.byID[ids[0]] == nil {
		result.status, result.failure = http.StatusBadGateway, "resource_not_registered"
		proxyError(w, "resource_not_registered")
		return
	}
	if r.Header.Get("Upgrade") != "" || r.Method == http.MethodConnect {
		result.status = http.StatusNotImplemented
		http.Error(w, http.StatusText(result.status), result.status)
		return
	}
	rt.byID[ids[0]].ServeHTTP(w, r.WithContext(context.WithValue(ctx, proxyResultKey{}, &result)))
}

func requestAttributes(method string, status int) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		attrs = append(attrs, attribute.String("http.request.method", method))
	}
	if status >= 100 && status <= 599 {
		attrs = append(attrs, attribute.Int("http.response.status_code", status))
	}
	return attrs
}

type idleResponseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (body *idleResponseBody) Read(buf []byte) (int, error) {
	timer := time.AfterFunc(5*time.Second, body.cancel)
	defer timer.Stop()
	return body.ReadCloser.Read(buf)
}

func proxyError(w http.ResponseWriter, reason string) {
	w.Header().Set("X-Matrica-Agent-Error", reason)
	http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
}

// Serve consumes Gateway-opened streams for one authenticated tunnel.
// The transport owns keepalive, authentication and reconnection.
func (rt *Runtime) Serve(ctx context.Context, tunnel net.Listener) error {
	if !rt.connected.CompareAndSwap(false, true) {
		return errors.New("an authenticated tunnel is already active")
	}
	defer rt.connected.Store(false)
	defer rt.transport.CloseIdleConnections()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	probe := rt.startProbes(ctx)
	defer func() {
		cancel(nil)
		<-probe.done
	}()

	streams := &streamListener{
		Listener:    tunnel,
		ctx:         ctx,
		report:      probe.report,
		closeTunnel: cancel,
		accepted:    make(chan acceptedStream),
		acceptDone:  make(chan struct{}),
	}
	go streams.dispatch()
	server := &http.Server{
		Handler:           http.HandlerFunc(rt.serveHTTP),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ErrorLog:          log.New(io.Discard, "", 0),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err := server.Serve(streams)
	cancel(nil)
	_ = server.Close()
	<-streams.acceptDone
	streams.controls.Wait()
	var notice *TunnelClose
	if errors.As(context.Cause(ctx), &notice) {
		return notice
	}
	if errors.Is(err, net.ErrClosed) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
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
