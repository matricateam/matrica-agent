package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/matricateam/matrica-agent/internal/session"
)

func TestTunnelHealthAndTelemetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const traceID = "9ffc458b19d744959c34afb8a06c2f66"
	const parentID = "9f1e2d3c4b5a6789"
	const private = "private-fixture-marker"
	exports := make(chan string, 16)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ce := r.Header.Get("Content-Encoding"); ce != "" && ce != "identity" {
			t.Errorf("unexpected Content-Encoding %q", ce)
		}
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+private ||
			r.Header.Get("X-Matrica-Credential-Id") != "test-device" ||
			r.Header.Get("Content-Type") != "application/x-protobuf" {
			t.Error("invalid OTLP authentication or content type")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || bytes.Contains(body, []byte(private)) {
			t.Error("invalid OTLP payload or private content exported")
		}
		switch r.URL.Path {
		case "/otlp/v1/traces":
			var batch tracepb.ExportTraceServiceRequest
			if err := proto.Unmarshal(body, &batch); err != nil {
				t.Error("invalid span batch")
			}
			for _, rs := range batch.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					for _, span := range ss.Spans {
						if span.Name == "matrica.agent.resource.request" &&
							fmt.Sprintf("%x", span.TraceId) == traceID &&
							fmt.Sprintf("%x", span.ParentSpanId) == parentID {
							exports <- "trace"
						}
					}
				}
			}
		case "/otlp/v1/metrics":
			var batch metricpb.ExportMetricsServiceRequest
			if err := proto.Unmarshal(body, &batch); err != nil {
				t.Error("invalid metric batch")
			}
			for _, rm := range batch.ResourceMetrics {
				for _, sm := range rm.ScopeMetrics {
					for _, metric := range sm.Metrics {
						if metric.Name == "matrica.agent.resource.requests" {
							exports <- "metrics"
						}
					}
				}
			}
		default:
			t.Error("unexpected OTLP path")
		}
		// The ingress remains available while its Collector is down.
		http.Error(w, "collector unavailable", http.StatusServiceUnavailable)
	}))
	defer gateway.Close()

	opts := defaultTelemetryOptions()
	opts.transport = gateway.Client().Transport.(*http.Transport).Clone()
	opts.initialBackoff = 10 * time.Millisecond
	opts.maxBackoff = 20 * time.Millisecond
	opts.maxRetries = 1
	opts.retryBudget = time.Second

	credSession := session.NewCredential(time.Now().Add(time.Hour))
	telemetry, err := newTelemetry(ctx, gateway.URL, DeviceCredential{
		ID:      "test-device",
		Secret:  private,
		Session: &credSession,
	}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = telemetry.Shutdown(ctx) }()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Header.Get("X-Matrica-Resource-Id") != "" {
			t.Error("Agent routing header reached local API")
		}
		w.Header().Set("X-Matrica-Agent-Error", "spoofed")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer second.Close()

	rt, err := NewWithConfig(Config{
		Resources: []Resource{
			{ID: "api", URL: api.URL, HealthPath: "/healthz"},
			{ID: "second", URL: second.URL, HealthPath: "/healthz"},
		},
		Traces:            telemetry.Traces,
		Metrics:           telemetry.Metrics,
		ProbeInterval:     30 * time.Millisecond,
		SnapshotInterval:  time.Second,
		ProbeTimeout:      250 * time.Millisecond,
		ProbeRoundTimeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	open := func(kind byte) net.Conn {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		deadline, _ := ctx.Deadline()
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write([]byte{'M', 'T', 1, kind}); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	control := open(2)
	reader := bufio.NewReader(control)
	checkHealth := func(first string) {
		t.Helper()
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var report healthReport
			if err := json.Unmarshal(line, &report); err != nil {
				t.Fatal(err)
			}
			if !rt.Connected() || report.Type != "resource_health" || report.ObservedAt.IsZero() ||
				len(report.Resources) != 2 || report.Resources[0].ID != "api" || report.Resources[1].Status != "ready" {
				t.Fatalf("unexpected resource health %+v", report)
			}
			if report.Resources[0].Status == first {
				return
			}
		}
	}
	request := func(status int, agentError string) {
		t.Helper()
		conn := open(1)
		defer conn.Close()
		req, err := http.NewRequest(http.MethodPost, "http://gateway/qa?fixture="+private, strings.NewReader(private))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Matrica-Resource-Id", "api")
		req.Header.Set("Authorization", "Bearer "+private)
		req.Header.Set("tracestate", "fixture="+private)
		req.Header.Set("traceparent", "00-"+traceID+"-"+parentID+"-01")
		if err := req.Write(conn); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status || resp.Header.Get("X-Matrica-Agent-Error") != agentError {
			t.Fatalf("unexpected proxy status %d agentError=%q", resp.StatusCode, resp.Header.Get("X-Matrica-Agent-Error"))
		}
	}

	spanEnded := watchSpanEnds(telemetry.Traces, 4)
	checkHealth("ready")
	request(http.StatusAccepted, "")
	waitForSpans(t, ctx, spanEnded, 1)
	if err := telemetry.Traces.ForceFlush(ctx); err == nil {
		t.Error("expected trace export to encounter the simulated Collector outage")
	}
	if err := telemetry.Metrics.ForceFlush(ctx); err == nil {
		t.Error("expected metric export to encounter the simulated Collector outage")
	}
	seen := map[string]bool{}
	for !seen["trace"] || !seen["metrics"] {
		select {
		case signal := <-exports:
			seen[signal] = true
		case <-ctx.Done():
			t.Fatal("Gateway did not receive correlated trace and metrics")
		}
	}
	request(http.StatusAccepted, "")

	api.Close()
	checkHealth("not_ready")
	request(http.StatusBadGateway, "upstream_unavailable")
	if err := tunnel.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rt.Connected() {
		t.Fatal("tunnel remained connected after cancellation")
	}
}

func TestSlowPreambleDoesNotBlockHTTPOrTunnelShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()
	rt, err := New([]Resource{{ID: "api", URL: api.URL}}, otel.GetTracerProvider(), otel.GetMeterProvider())
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()

	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()
	dial := func() net.Conn {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	slow := dial()
	if _, err := slow.Write([]byte{'M'}); err != nil {
		t.Fatal(err)
	}
	fast := dial()
	deadline, _ := ctx.Deadline()
	if err := fast.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(fast, "MT\x01\x01GET / HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(fast), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("HTTP status = %d, want 202", response.StatusCode)
	}

	if err := tunnel.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("shutdown waited for the incomplete preamble")
	}
}

func TestBaseURLValidationAndVerbatimQueryPreservation(t *testing.T) {
	t.Run("validation", func(t *testing.T) {
		invalidConfigs := []struct {
			name      string
			resources []Resource
		}{
			{"base_query", []Resource{{ID: "api", URL: "http://127.0.0.1:8080?a=1"}}},
			{"base_force_query", []Resource{{ID: "api", URL: "http://127.0.0.1:8080?"}}},
			{"base_fragment", []Resource{{ID: "api", URL: "http://127.0.0.1:8080#frag"}}},
			{"port_zero", []Resource{{ID: "api", URL: "http://127.0.0.1:0"}}},
			{"port_65536", []Resource{{ID: "api", URL: "http://127.0.0.1:65536"}}},
			{"empty_port_colon", []Resource{{ID: "api", URL: "http://127.0.0.1:"}}},
			{"userinfo", []Resource{{ID: "api", URL: "http://user@127.0.0.1:8080"}}},
			{"ftp_scheme", []Resource{{ID: "api", URL: "ftp://127.0.0.1:8080"}}},
			{"health_path_relative", []Resource{{ID: "api", URL: "http://127.0.0.1:8080", HealthPath: "healthz"}}},
			{"health_path_scheme_relative", []Resource{{ID: "api", URL: "http://127.0.0.1:8080", HealthPath: "//evil.invalid/healthz"}}},
			{"health_path_fragment", []Resource{{ID: "api", URL: "http://127.0.0.1:8080", HealthPath: "/healthz#frag"}}},
			{"id_129_chars", []Resource{{ID: strings.Repeat("a", 129), URL: "http://127.0.0.1:8080"}}},
			{"id_space", []Resource{{ID: "api 1", URL: "http://127.0.0.1:8080"}}},
			{"id_leading_dash", []Resource{{ID: "-api", URL: "http://127.0.0.1:8080"}}},
			{"id_empty", []Resource{{ID: "", URL: "http://127.0.0.1:8080"}}},
			{"id_duplicate", []Resource{{ID: "api", URL: "http://127.0.0.1:8080"}, {ID: "api", URL: "http://127.0.0.1:8081"}}},
		}
		for _, tc := range invalidConfigs {
			if _, err := New(tc.resources, nil, nil); err == nil {
				t.Errorf("%s: expected validation error, got nil", tc.name)
			}
		}

		validConfigs := [][]Resource{
			{{ID: strings.Repeat("a", 128), URL: "http://127.0.0.1"}},
			{{ID: "https_default_port", URL: "https://example.invalid"}},
			{{ID: "ipv6_default_port", URL: "https://[::1]", HealthPath: "/ready"}},
			{{ID: "max_port", URL: "http://127.0.0.1:65535", HealthPath: "/healthz"}},
		}
		for i, res := range validConfigs {
			if _, err := New(res, nil, nil); err != nil {
				t.Errorf("valid config %d rejected unexpectedly: %v", i, err)
			}
		}
	})

	t.Run("verbatim_query", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		gotQuery := make(chan string, 1)
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotQuery <- r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
		}))
		defer api.Close()

		rt, err := New([]Resource{{ID: "api", URL: api.URL}}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		tunnel, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer tunnel.Close()
		done := make(chan error, 1)
		go func() { done <- rt.Serve(ctx, tunnel) }()

		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		_ = conn.SetDeadline(deadline)

		const wantQuery = "k=1&k=2&enc=a%2Fb%20c%2Bd"
		req, err := http.NewRequest(http.MethodGet, "http://gateway/orders?"+wantQuery, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Matrica-Resource-Id", "api")
		if _, err := conn.Write([]byte{'M', 'T', 1, 1}); err != nil {
			t.Fatal(err)
		}
		if err := req.Write(conn); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		if actual := <-gotQuery; actual != wantQuery {
			t.Fatalf("upstream RawQuery = %q, want %q", actual, wantQuery)
		}
		_ = tunnel.Close()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestUpgradeRequestsExplicitlyRejectedInP0(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var upstreamHits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	rt, err := New([]Resource{{ID: "api", URL: api.URL}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	send := func(rawReq string) *http.Response {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		deadline, _ := ctx.Deadline()
		_ = conn.SetDeadline(deadline)
		if _, err := io.WriteString(conn, "MT\x01\x01"+rawReq); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}

	wsResp := send("GET /ws HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\nConnection: keep-alive, Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if wsResp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("upgrade status = %d, want 501", wsResp.StatusCode)
	}
	connectResp := send("CONNECT localhost:443 HTTP/1.1\r\nHost: localhost:443\r\nX-Matrica-Resource-Id: api\r\n\r\n")
	if connectResp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("connect status = %d, want 501", connectResp.StatusCode)
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("upstream received %d requests for rejected upgrade, want 0", hits)
	}

	normalResp := send("GET /ok HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n")
	if normalResp.StatusCode != http.StatusAccepted {
		t.Fatalf("normal request status = %d, want 202", normalResp.StatusCode)
	}
	if hits := upstreamHits.Load(); hits != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestMidBodyIdleTimeoutVsHealthyStreamingResponse(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		switch r.URL.Path {
		case "/stall":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "part-1\n")
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		case "/stream":
			w.WriteHeader(http.StatusOK)
			for i := 0; i < 5; i++ {
				_, _ = fmt.Fprintf(w, "chunk-%d\n", i)
				if flusher != nil {
					flusher.Flush()
				}
				time.Sleep(60 * time.Millisecond)
			}
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer api.Close()

	rt, err := NewWithConfig(Config{
		Resources:       []Resource{{ID: "api", URL: api.URL}},
		BodyIdleTimeout: 150 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	openHTTP := func(path string) (*http.Response, net.Conn) {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		deadline, _ := ctx.Deadline()
		_ = conn.SetDeadline(deadline)
		if _, err := io.WriteString(conn, "MT\x01\x01GET "+path+" HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp, conn
	}

	// 1. Stalled mid-body stream closes within the idle timeout, leaving tunnel intact.
	stallResp, stallConn := openHTTP("/stall")
	start := time.Now()
	bodyBytes, readErr := io.ReadAll(stallResp.Body)
	elapsed := time.Since(start)
	_ = stallResp.Body.Close()
	_ = stallConn.Close()
	if readErr == nil {
		t.Fatal("expected stalled mid-body response stream to fail/abort")
	}
	if !strings.Contains(string(bodyBytes), "part-1\n") {
		t.Fatalf("expected initial chunk before stall, got %q", string(bodyBytes))
	}
	if elapsed > time.Second {
		t.Fatalf("stalled body took too long to close: %v", elapsed)
	}

	// 2. Subsequent normal request on the same tunnel succeeds.
	okResp, okConn := openHTTP("/ok")
	_ = okResp.Body.Close()
	_ = okConn.Close()
	if okResp.StatusCode != http.StatusAccepted {
		t.Fatalf("follow-up status = %d, want 202", okResp.StatusCode)
	}

	// 3. Healthy periodic stream lasting ~300ms (> 150ms idle timeout) finishes cleanly.
	streamResp, streamConn := openHTTP("/stream")
	streamBody, streamErr := io.ReadAll(streamResp.Body)
	_ = streamResp.Body.Close()
	_ = streamConn.Close()
	if streamErr != nil {
		t.Fatalf("healthy periodic stream failed: %v", streamErr)
	}
	want := "chunk-0\nchunk-1\nchunk-2\nchunk-3\nchunk-4\n"
	if string(streamBody) != want {
		t.Fatalf("stream body = %q, want %q", string(streamBody), want)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDynamicUpdateResourcesUpdatesProxyAndProbesAtomically(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var probesB atomic.Int32
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("X-Server", "A")
		w.WriteHeader(http.StatusOK)
	}))
	defer serverA.Close()

	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			probesB.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("X-Server", "B")
		w.WriteHeader(http.StatusOK)
	}))
	defer serverB.Close()

	rt, err := NewWithConfig(Config{
		Resources:         []Resource{{ID: "api", URL: serverA.URL, HealthPath: "/healthz"}},
		ProbeInterval:     25 * time.Millisecond,
		SnapshotInterval:  time.Second,
		ProbeTimeout:      200 * time.Millisecond,
		ProbeRoundTimeout: 400 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	ctrl, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	deadline, _ := ctx.Deadline()
	_ = ctrl.SetDeadline(deadline)
	if _, err := ctrl.Write([]byte{'M', 'T', 1, 2}); err != nil {
		t.Fatal(err)
	}
	ctrlReader := bufio.NewReader(ctrl)

	waitHealth := func(pred func(healthReport) bool) healthReport {
		t.Helper()
		for {
			line, err := ctrlReader.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var rep healthReport
			if err := json.Unmarshal(line, &rep); err != nil {
				t.Fatal(err)
			}
			if pred(rep) {
				return rep
			}
		}
	}

	callAPI := func() *http.Response {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(deadline)
		if _, err := io.WriteString(conn, "MT\x01\x01GET / HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}

	waitHealth(func(r healthReport) bool {
		return len(r.Resources) == 1 && r.Resources[0].Status == "ready"
	})
	if resp := callAPI(); resp.Header.Get("X-Server") != "A" {
		t.Fatalf("expected initial server A, got %q", resp.Header.Get("X-Server"))
	}

	// Invalid update must leave active routes intact.
	if err := rt.UpdateResources([]Resource{{ID: "bad id", URL: serverB.URL}}); err == nil {
		t.Fatal("expected invalid UpdateResources to fail")
	}
	if resp := callAPI(); resp.Header.Get("X-Server") != "A" {
		t.Fatalf("expected server A after failed update, got %q", resp.Header.Get("X-Server"))
	}

	// Switch api to serverB (health 503).
	if err := rt.UpdateResources([]Resource{{ID: "api", URL: serverB.URL, HealthPath: "/healthz"}}); err != nil {
		t.Fatal(err)
	}
	waitHealth(func(r healthReport) bool {
		return len(r.Resources) == 1 && r.Resources[0].Status == "not_ready" && r.Resources[0].Reason == "http_status"
	})
	if resp := callAPI(); resp.Header.Get("X-Server") != "B" {
		t.Fatalf("expected updated server B, got %q", resp.Header.Get("X-Server"))
	}

	// Remove api; HTTP gets resource_not_registered and probes to serverB stop.
	if err := rt.UpdateResources(nil); err != nil {
		t.Fatal(err)
	}
	waitHealth(func(r healthReport) bool {
		return len(r.Resources) == 0
	})
	if resp := callAPI(); resp.StatusCode != http.StatusBadGateway || resp.Header.Get("X-Matrica-Agent-Error") != "resource_not_registered" {
		t.Fatalf("expected 502 resource_not_registered after removal, got %d %q", resp.StatusCode, resp.Header.Get("X-Matrica-Agent-Error"))
	}
	countAtRemoval := probesB.Load()
	time.Sleep(100 * time.Millisecond)
	if after := probesB.Load(); after != countAtRemoval {
		t.Fatalf("expected no probes after resource removal, before=%d after=%d", countAtRemoval, after)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type spanNotifyProcessor struct {
	sdktrace.SpanProcessor
	ended chan struct{}
}

func (p *spanNotifyProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	p.SpanProcessor.OnEnd(s)
	select {
	case p.ended <- struct{}{}:
	default:
	}
}

type spanEndObserver struct {
	ended chan struct{}
}

func (spanEndObserver) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (o spanEndObserver) OnEnd(sdktrace.ReadOnlySpan) {
	select {
	case o.ended <- struct{}{}:
	default:
	}
}
func (spanEndObserver) Shutdown(context.Context) error   { return nil }
func (spanEndObserver) ForceFlush(context.Context) error { return nil }

func watchSpanEnds(tp *sdktrace.TracerProvider, capacity int) <-chan struct{} {
	ch := make(chan struct{}, capacity)
	tp.RegisterSpanProcessor(spanEndObserver{ended: ch})
	return ch
}

func waitForSpans(t *testing.T, ctx context.Context, ended <-chan struct{}, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		select {
		case <-ended:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for span %d/%d to end", i+1, count)
		}
	}
}

func TestTraceStateAllowlistPropagation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const traceID = "0123456789abcdef0123456789abcdef"
	const parentID = "fedcba9876543210"
	const private = "private-fixture-marker"

	spanRecorder := tracetest.NewSpanRecorder()
	spanEnded := make(chan struct{}, 1)
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(&spanNotifyProcessor{
		SpanProcessor: spanRecorder,
		ended:         spanEnded,
	}))
	defer func() { _ = tp.Shutdown(ctx) }()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	rt, err := New([]Resource{{ID: "api", URL: api.URL}}, tp, nil)
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)

	req, err := http.NewRequest(http.MethodPost, "http://gateway/qa", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Matrica-Resource-Id", "api")
	req.Header.Set("traceparent", "00-"+traceID+"-"+parentID+"-01")
	req.Header.Set("tracestate", "matrica=qa-hop1,fixture="+private+",unapproved=val")
	req.Header.Set("baggage", "secret="+private)

	if _, err := conn.Write([]byte{'M', 'T', 1, 1}); err != nil {
		t.Fatal(err)
	}
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	select {
	case <-spanEnded:
	case <-ctx.Done():
		t.Fatal("timed out waiting for span to end")
	}

	ended := spanRecorder.Ended()
	if len(ended) != 1 {
		t.Fatalf("recorded %d spans, want 1", len(ended))
	}
	sc := ended[0].SpanContext()
	if sc.TraceID().String() != traceID {
		t.Fatalf("traceID = %s, want %s", sc.TraceID().String(), traceID)
	}
	if ended[0].Parent().SpanID().String() != parentID {
		t.Fatalf("parentSpanID = %s, want %s", ended[0].Parent().SpanID().String(), parentID)
	}
	if got := sc.TraceState().String(); got != "matrica=qa-hop1" {
		t.Fatalf("TraceState = %q, want %q", got, "matrica=qa-hop1")
	}
	if strings.Contains(fmt.Sprint(ended[0].Attributes()), private) {
		t.Fatal("private marker leaked into span attributes")
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCanceledProbeDoesNotPublishHealth(t *testing.T) {
	entered := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}))
	defer api.Close()
	rt, err := New([]Resource{{ID: "api", URL: api.URL, HealthPath: "/ready"}},
		otel.GetTracerProvider(), otel.GetMeterProvider())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p := rt.startProbes(ctx)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("probe did not start")
	}
	cancel()
	select {
	case <-p.done:
		if p.latest.Type != "" {
			t.Error("canceled probe published a health report")
		}
	case <-time.After(time.Second):
		t.Fatal("probe did not stop after cancellation")
	}
}
