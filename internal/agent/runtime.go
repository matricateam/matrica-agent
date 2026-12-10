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
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

type Resource struct {
	ID  string
	URL string
}

type resource struct {
	id, address string
}

type Runtime struct {
	resources  []resource
	byID       map[string]*httputil.ReverseProxy
	tracer     trace.Tracer
	operations metric.Int64Counter
	connected  atomic.Bool
	transport  *http.Transport
}

// New freezes the registered routes for the lifetime of the runtime.
func New(resources []Resource, traces trace.TracerProvider, metrics metric.MeterProvider) (*Runtime, error) {
	operations, err := metrics.Meter("matrica.agent").Int64Counter("matrica.agent.operations")
	if err != nil {
		return nil, err
	}
	rt := &Runtime{
		byID:       make(map[string]*httputil.ReverseProxy),
		tracer:     traces.Tracer("matrica.agent"),
		operations: operations,
		transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
			TLSHandshakeTimeout:   2 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second,
			IdleConnTimeout:       30 * time.Second,
		},
	}
	for _, entry := range resources {
		target, err := url.Parse(entry.URL)
		if err != nil || target.Hostname() == "" || target.User != nil ||
			(target.Scheme != "http" && target.Scheme != "https") {
			return nil, errors.New("invalid registered resource URL")
		}
		if entry.ID == "" || len(entry.ID) > 256 || rt.byID[entry.ID] != nil {
			return nil, errors.New("invalid or duplicate resource ID")
		}
		port := target.Port()
		if port == "" {
			port = "80"
			if target.Scheme == "https" {
				port = "443"
			}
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
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				proxyError(w, "upstream_unavailable")
			},
		}
		rt.byID[entry.ID] = proxy
		rt.resources = append(rt.resources, resource{entry.ID, net.JoinHostPort(target.Hostname(), port)})
	}
	if err := validateReportCapacity(rt.resources); err != nil {
		return nil, err
	}
	return rt, nil
}

func (rt *Runtime) Connected() bool { return rt.connected.Load() }

func (rt *Runtime) serveHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := (propagation.TraceContext{}).Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	parent := trace.SpanContextFromContext(ctx).WithTraceState(trace.TraceState{})
	ctx = trace.ContextWithRemoteSpanContext(ctx, parent)
	ctx, span := rt.tracer.Start(ctx, "agent.proxy", trace.WithSpanKind(trace.SpanKindServer))
	defer span.End()
	rt.count(ctx, "proxy")

	ids := r.Header.Values("X-Matrica-Resource-Id")
	if len(ids) != 1 || rt.byID[ids[0]] == nil {
		proxyError(w, "resource_not_registered")
		return
	}
	rt.byID[ids[0]].ServeHTTP(w, r.WithContext(ctx))
}

func (rt *Runtime) count(ctx context.Context, operation string) {
	rt.operations.Add(ctx, 1, metric.WithAttributes(attribute.String("operation", operation)))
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

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rt.tunnelEvent(ctx, "tunnel_connected")
	defer rt.tunnelEvent(ctx, "tunnel_disconnected")
	probe := rt.startProbes(ctx)
	defer func() {
		cancel()
		<-probe.done
	}()

	streams := &streamListener{
		Listener:   tunnel,
		ctx:        ctx,
		report:     probe.report,
		accepted:   make(chan acceptedStream),
		acceptDone: make(chan struct{}),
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
	cancel()
	_ = server.Close()
	<-streams.acceptDone
	streams.controls.Wait()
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

func (rt *Runtime) tunnelEvent(ctx context.Context, operation string) {
	ctx, span := rt.tracer.Start(ctx, "agent."+operation)
	defer span.End()
	rt.count(ctx, operation)
}
