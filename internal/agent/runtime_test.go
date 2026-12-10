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
	"testing"
	"time"

	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestTunnelHealthAndTelemetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const traceID = "9ffc458b19d744959c34afb8a06c2f66"
	const parentID = "9f1e2d3c4b5a6789"
	const private = "private-fixture-marker"
	exports := make(chan string, 16)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
						if span.Name == "agent.proxy" &&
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
						if metric.Name == "matrica.agent.operations" {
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
