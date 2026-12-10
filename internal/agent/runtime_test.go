package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	metricdata "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracedata "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestTunnelHealthAndTelemetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const traceID = "9ffc458b19d744959c34afb8a06c2f66"
	const parentID = "9f1e2d3c4b5a6789"
	const private = "private-fixture-marker"
	exports := make(chan string, 2)
	release := make(chan struct{})
	var traceSeen, metricsSeen, released sync.Once
	releaseExports := func() { released.Do(func() { close(release) }) }
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+private ||
			r.Header.Get("X-Matrica-Credential-Id") != "test-device" ||
			r.Header.Get("Content-Type") != "application/x-protobuf" || r.Header.Get("Content-Encoding") != "" {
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
						if ss.Scope.GetName() == "matrica.agent" &&
							span.Name == "matrica.agent.resource.request" && span.Kind == tracedata.Span_SPAN_KIND_CLIENT &&
							fmt.Sprintf("%x", span.TraceId) == traceID &&
							fmt.Sprintf("%x", span.ParentSpanId) == parentID {
							traceSeen.Do(func() { exports <- "trace" })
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
						if sm.Scope.GetName() == "matrica.agent" &&
							metric.Name == "matrica.agent.resource.requests" && metric.Unit == "{request}" &&
							metric.GetSum().GetIsMonotonic() &&
							metric.GetSum().GetAggregationTemporality() == metricdata.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA {
							metricsSeen.Do(func() { exports <- "metrics" })
						}
					}
				}
			}
		default:
			t.Error("unexpected OTLP path")
		}
		// The ingress remains available while its Collector is down.
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Retry-After", "60")
		http.Error(w, "collector unavailable", http.StatusServiceUnavailable)
	}))
	defer gateway.Close()
	defer releaseExports()

	telemetry, err := newTelemetry(ctx, gateway.URL, "test-device", private,
		gateway.Client().Transport.(*http.Transport).Clone())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = telemetry.Shutdown(ctx) }()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Matrica-Resource-Id") != "" {
			t.Error("Agent routing header reached local API")
		}
		w.Header().Set("X-Matrica-Agent-Error", "spoofed")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()
	second := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer second.Close()

	rt, err := New([]Resource{{ID: "api", URL: api.URL}, {ID: "second", URL: second.URL}},
		telemetry.Traces, telemetry.Metrics)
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
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var report healthReport
		if err := json.Unmarshal(line, &report); err != nil {
			t.Fatal(err)
		}
		if !rt.Connected() || report.Type != "resource_health" || report.ObservedAt.IsZero() ||
			len(report.Resources) != 2 || report.Resources[0].ID != "api" ||
			report.Resources[0].Status != first || report.Resources[1].Status != "ready" {
			t.Fatalf("unexpected resource health when expecting %s", first)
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
			t.Fatalf("unexpected proxy status %d", resp.StatusCode)
		}
	}

	checkHealth("ready")
	request(http.StatusAccepted, "")
	flush := make(chan error, 2)
	go func() { flush <- telemetry.Traces.ForceFlush(ctx) }()
	go func() { flush <- telemetry.Metrics.ForceFlush(ctx) }()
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
	releaseExports()
	for range 2 {
		if err := <-flush; err == nil {
			t.Error("expected export to encounter the simulated Collector outage")
		}
	}

	api.Close()
	checkHealth("unavailable")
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

func TestControlStreamReopenSendsLatestHealth(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	api := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer api.Close()

	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	telemetry, err := newTelemetry(ctx, gateway.URL, "test-device", "secret",
		gateway.Client().Transport.(*http.Transport).Clone())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = telemetry.Shutdown(ctx) }()

	rt, err := New([]Resource{{ID: "api", URL: api.URL}}, telemetry.Traces, telemetry.Metrics)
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

	openControl := func() net.Conn {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write([]byte{'M', 'T', 1, 2}); err != nil {
			t.Fatal(err)
		}
		return conn
	}

	readReport := func(conn net.Conn) healthReport {
		t.Helper()
		if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var report healthReport
		if err := json.Unmarshal(line, &report); err != nil {
			t.Fatal(err)
		}
		return report
	}

	first := openControl()
	if r := readReport(first); len(r.Resources) != 1 || r.Resources[0].Status != "ready" {
		t.Fatalf("unexpected initial report: %+v", r)
	}
	_ = first.Close()

	// Wait briefly for the closed control stream to release controlActive, then reopen.
	var second net.Conn
	var report healthReport
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		second = openControl()
		if err := second.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err == nil {
			if line, err := bufio.NewReader(second).ReadBytes('\n'); err == nil {
				if err := json.Unmarshal(line, &report); err == nil && len(report.Resources) == 1 {
					break
				}
			}
		}
		_ = second.Close()
		time.Sleep(25 * time.Millisecond)
	}
	defer func() {
		if second != nil {
			_ = second.Close()
		}
	}()
	if len(report.Resources) != 1 || report.Resources[0].ID != "api" || report.Resources[0].Status != "ready" {
		t.Fatalf("expected immediate latest health on reopened control stream, got %+v", report)
	}

	if _, err := io.WriteString(second, "{\"type\":\"close_notice\",\"reason\":\"credential_revoked\",\"retryable\":false}\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var notice *TunnelClose
		if !errors.As(err, &notice) || notice.Reason != "credential_revoked" || notice.Retryable {
			t.Fatalf("unexpected control close result: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("control close notice did not stop the tunnel")
	}
}

func TestResourceConfiguration(t *testing.T) {
	api := Resource{ID: strings.Repeat("a", 128), URL: "http://127.0.0.1:65535"}
	for _, invalid := range []Resource{
		{ID: strings.Repeat("a", 129), URL: api.URL},
		{ID: "with space", URL: api.URL},
		{ID: "api", URL: "http://127.0.0.1:0"},
		{ID: "api", URL: "https://127.0.0.1:65536"},
		{ID: "api", URL: "http://127.0.0.1/?keep=true"},
		{ID: "api", URL: api.URL, HealthPath: "//elsewhere/ready"},
	} {
		if _, err := New([]Resource{invalid}, otel.GetTracerProvider(), otel.GetMeterProvider()); err == nil {
			t.Errorf("accepted invalid resource configuration: %+v", invalid)
		}
	}
	if _, err := New([]Resource{api, api}, otel.GetTracerProvider(), otel.GetMeterProvider()); err == nil {
		t.Error("accepted a duplicate resource ID")
	}
	if _, err := New([]Resource{api, {ID: "default-port", URL: "https://[::1]", HealthPath: "/ready"}},
		otel.GetTracerProvider(), otel.GetMeterProvider()); err != nil {
		t.Fatalf("rejected valid resource configuration: %v", err)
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

func TestNewRejectsOversizedHealthReport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	telemetry, err := newTelemetry(ctx, gateway.URL, "test-device", "secret",
		gateway.Client().Transport.(*http.Transport).Clone())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = telemetry.Shutdown(ctx) }()

	resources := make([]Resource, 400)
	prefix := strings.Repeat("a", 122)
	for i := range resources {
		resources[i] = Resource{
			ID:  fmt.Sprintf("%s-%05d", prefix, i),
			URL: "http://127.0.0.1:8080",
		}
	}
	if _, err := New(resources, telemetry.Traces, telemetry.Metrics); err == nil ||
		err.Error() != "registered resources exceed control report size limit" {
		t.Fatal("expected New to reject resource configuration exceeding 64 KiB control report limit")
	}
}

func TestTelemetryPreservesPartialSuccessCountWithoutServerMessage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const untrustedMsg = "sensitive-server-diagnostic-text"
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		switch r.URL.Path {
		case "/otlp/v1/traces":
			out, err := proto.Marshal(&tracepb.ExportTraceServiceResponse{
				PartialSuccess: &tracepb.ExportTracePartialSuccess{
					RejectedSpans: 2,
					ErrorMessage:  untrustedMsg,
				},
			})
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = w.Write(out)
		case "/otlp/v1/metrics":
			out, err := proto.Marshal(&metricpb.ExportMetricsServiceResponse{
				PartialSuccess: &metricpb.ExportMetricsPartialSuccess{
					RejectedDataPoints: 3,
					ErrorMessage:       untrustedMsg,
				},
			})
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = w.Write(out)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gateway.Close()

	var (
		mu   sync.Mutex
		errs []string
	)
	prevHandler := otel.GetErrorHandler()
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		mu.Lock()
		errs = append(errs, err.Error())
		mu.Unlock()
	}))
	t.Cleanup(func() { otel.SetErrorHandler(prevHandler) })

	telemetry, err := newTelemetry(ctx, gateway.URL, "test-device", "secret",
		gateway.Client().Transport.(*http.Transport).Clone())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = telemetry.Shutdown(ctx) }()

	_, span := telemetry.Traces.Tracer("matrica.agent").Start(ctx, "test.span")
	span.End()
	counter, err := telemetry.Metrics.Meter("matrica.agent").Int64Counter("matrica.agent.operations")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(ctx, 1)

	if err := telemetry.Traces.ForceFlush(ctx); err != nil {
		t.Fatalf("unexpected trace ForceFlush error: %v", err)
	}
	if err := telemetry.Metrics.ForceFlush(ctx); err != nil {
		t.Fatalf("unexpected metric ForceFlush error: %v", err)
	}

	mu.Lock()
	joined := strings.Join(errs, "\n")
	mu.Unlock()
	if strings.Contains(joined, untrustedMsg) {
		t.Fatalf("untrusted server error message leaked into OTel errors: %s", joined)
	}
	if !strings.Contains(joined, "2 spans rejected") {
		t.Fatalf("expected rejected span count in OTel errors, got: %s", joined)
	}
	if !strings.Contains(joined, "3 metric data points rejected") {
		t.Fatalf("expected rejected metric data point count in OTel errors, got: %s", joined)
	}
}
