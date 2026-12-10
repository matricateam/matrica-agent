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
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	metricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	otlpmetrics "go.opentelemetry.io/proto/otlp/metrics/v1"
	otlpresource "go.opentelemetry.io/proto/otlp/resource/v1"
	otlptrace "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/matricateam/matrica-agent/internal/session"
)

func TestMAT012ContractFilterPassesAgentTelemetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const privateMarker = "private-qa-payload-secret"
	var (
		mu              sync.Mutex
		collectorTraces []*tracepb.ExportTraceServiceRequest
		collectorMetric []*metricpb.ExportMetricsServiceRequest
		droppedRecords  atomic.Int64
		strippedAttrs   atomic.Int64
	)

	// Gateway handler enforcing the MAT-012 v1 allowlist and enriching with verified identity.
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ce := r.Header.Get("Content-Encoding"); ce != "" && ce != "identity" {
			t.Errorf("unsupported Content-Encoding %q", ce)
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		if r.Header.Get("Content-Type") != "application/x-protobuf" ||
			r.Header.Get("X-Matrica-Credential-Id") != "cred_demo_01" ||
			r.Header.Get("Authorization") != "Bearer dc_demo_secret_01" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || bytes.Contains(raw, []byte(privateMarker)) {
			t.Errorf("private marker leaked or unreadable body: err=%v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		switch r.URL.Path {
		case "/otlp/v1/traces":
			var in tracepb.ExportTraceServiceRequest
			if err := proto.Unmarshal(raw, &in); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			filtered := &tracepb.ExportTraceServiceRequest{}
			for _, rs := range in.ResourceSpans {
				svcName := ""
				for _, kv := range rs.GetResource().GetAttributes() {
					if kv.Key == "service.name" && kv.GetValue().GetStringValue() == "matrica-agent" {
						svcName = "matrica-agent"
					} else {
						strippedAttrs.Add(1)
					}
				}
				if svcName == "" {
					droppedRecords.Add(1)
					continue
				}
				outRS := &otlptrace.ResourceSpans{
					Resource: &otlpresource.Resource{
						Attributes: []*commonpb.KeyValue{
							strKV("service.name", svcName),
							strKV("matrica.tenant.id", "tenant_demo_01"),
							strKV("matrica.workspace.id", "ws_demo_01"),
							strKV("matrica.node.id", "node_demo_07"),
						},
					},
				}
				for _, ss := range rs.ScopeSpans {
					if ss.GetScope().GetName() != "matrica.agent" {
						droppedRecords.Add(1)
						continue
					}
					if len(ss.GetScope().GetAttributes()) != 0 {
						strippedAttrs.Add(int64(len(ss.GetScope().GetAttributes())))
					}
					outSS := &otlptrace.ScopeSpans{Scope: &commonpb.InstrumentationScope{Name: "matrica.agent"}}
					for _, sp := range ss.Spans {
						if sp.Name != "matrica.agent.resource.request" || sp.Kind != otlptrace.Span_SPAN_KIND_CLIENT {
							droppedRecords.Add(1)
							continue
						}
						if len(sp.Events) != 0 || len(sp.Links) != 0 {
							droppedRecords.Add(1)
							continue
						}
						allowedAttrs, dropped := filterMAT012Attributes(sp.Attributes)
						strippedAttrs.Add(dropped)
						outSS.Spans = append(outSS.Spans, &otlptrace.Span{
							TraceId:           sp.TraceId,
							SpanId:            sp.SpanId,
							ParentSpanId:      sp.ParentSpanId,
							TraceState:        sp.TraceState,
							Name:              sp.Name,
							Kind:              sp.Kind,
							StartTimeUnixNano: sp.StartTimeUnixNano,
							EndTimeUnixNano:   sp.EndTimeUnixNano,
							Attributes:        allowedAttrs,
							Status:            sp.Status,
						})
					}
					if len(outSS.Spans) > 0 {
						outRS.ScopeSpans = append(outRS.ScopeSpans, outSS)
					}
				}
				if len(outRS.ScopeSpans) > 0 {
					filtered.ResourceSpans = append(filtered.ResourceSpans, outRS)
				}
			}
			mu.Lock()
			collectorTraces = append(collectorTraces, filtered)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(http.StatusOK)

		case "/otlp/v1/metrics":
			var in metricpb.ExportMetricsServiceRequest
			if err := proto.Unmarshal(raw, &in); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			filtered := &metricpb.ExportMetricsServiceRequest{}
			for _, rm := range in.ResourceMetrics {
				svcName := ""
				for _, kv := range rm.GetResource().GetAttributes() {
					if kv.Key == "service.name" && kv.GetValue().GetStringValue() == "matrica-agent" {
						svcName = "matrica-agent"
					} else {
						strippedAttrs.Add(1)
					}
				}
				if svcName == "" {
					droppedRecords.Add(1)
					continue
				}
				outRM := &otlpmetrics.ResourceMetrics{
					Resource: &otlpresource.Resource{
						Attributes: []*commonpb.KeyValue{
							strKV("service.name", svcName),
							strKV("matrica.tenant.id", "tenant_demo_01"),
							strKV("matrica.workspace.id", "ws_demo_01"),
							strKV("matrica.node.id", "node_demo_07"),
						},
					},
				}
				for _, sm := range rm.ScopeMetrics {
					if sm.GetScope().GetName() != "matrica.agent" {
						droppedRecords.Add(1)
						continue
					}
					if len(sm.GetScope().GetAttributes()) != 0 {
						strippedAttrs.Add(int64(len(sm.GetScope().GetAttributes())))
					}
					outSM := &otlpmetrics.ScopeMetrics{Scope: &commonpb.InstrumentationScope{Name: "matrica.agent"}}
					for _, m := range sm.Metrics {
						sum := m.GetSum()
						if m.Name != "matrica.agent.resource.requests" || m.Unit != "{request}" || sum == nil ||
							sum.AggregationTemporality != otlpmetrics.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA ||
							!sum.IsMonotonic {
							droppedRecords.Add(1)
							continue
						}
						var points []*otlpmetrics.NumberDataPoint
						for _, dp := range sum.DataPoints {
							for _, ex := range dp.Exemplars {
								if len(ex.FilteredAttributes) != 0 {
									strippedAttrs.Add(int64(len(ex.FilteredAttributes)))
								}
							}
							allowedAttrs, dropped := filterMAT012Attributes(dp.Attributes)
							strippedAttrs.Add(dropped)
							points = append(points, &otlpmetrics.NumberDataPoint{
								Attributes:        allowedAttrs,
								StartTimeUnixNano: dp.StartTimeUnixNano,
								TimeUnixNano:      dp.TimeUnixNano,
								Value:             dp.Value,
								Exemplars:         dp.Exemplars,
							})
						}
						outSM.Metrics = append(outSM.Metrics, &otlpmetrics.Metric{
							Name: m.Name,
							Unit: m.Unit,
							Data: &otlpmetrics.Metric_Sum{
								Sum: &otlpmetrics.Sum{
									AggregationTemporality: sum.AggregationTemporality,
									IsMonotonic:            sum.IsMonotonic,
									DataPoints:             points,
								},
							},
						})
					}
					if len(outSM.Metrics) > 0 {
						outRM.ScopeMetrics = append(outRM.ScopeMetrics, outSM)
					}
				}
				if len(outRM.ScopeMetrics) > 0 {
					filtered.ResourceMetrics = append(filtered.ResourceMetrics, outRM)
				}
			}
			mu.Lock()
			collectorMetric = append(collectorMetric, filtered)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(http.StatusOK)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gateway.Close()

	opts := defaultTelemetryOptions()
	opts.transport = gateway.Client().Transport.(*http.Transport).Clone()
	credSession := session.NewCredential(time.Now().Add(time.Hour))
	tel, err := newTelemetry(ctx, gateway.URL, DeviceCredential{
		ID:      "cred_demo_01",
		Secret:  "dc_demo_secret_01",
		Session: &credSession,
	}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(ctx) }()

	apiOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer apiOK.Close()

	apiDown := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	downURL := apiDown.URL
	apiDown.Close()

	rt, err := New([]Resource{
		{ID: "api_ok", URL: apiOK.URL},
		{ID: "api_down", URL: downURL},
	}, tel.Traces, tel.Metrics)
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

	sendQA := func(method, resID, path, traceID, parentID string, wantStatus int) {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		_ = conn.SetDeadline(deadline)
		if _, err := conn.Write([]byte{'M', 'T', 1, 1}); err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, "http://gateway"+path+"?secret="+privateMarker, strings.NewReader(privateMarker))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Matrica-Resource-Id", resID)
		req.Header.Set("Authorization", "Bearer "+privateMarker)
		req.Header.Set("traceparent", "00-"+traceID+"-"+parentID+"-01")
		if err := req.Write(conn); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s %s status = %d, want %d", method, path, resp.StatusCode, wantStatus)
		}
	}

	spanEnded := watchSpanEnds(tel.Traces, 4)
	const (
		tr1, p1 = "11111111111111111111111111111111", "1111111111111111"
		tr2, p2 = "22222222222222222222222222222222", "2222222222222222"
		tr3, p3 = "33333333333333333333333333333333", "3333333333333333"
	)
	sendQA(http.MethodPost, "api_ok", "/orders", tr1, p1, http.StatusAccepted)
	sendQA(http.MethodGet, "api_ok", "/fail", tr2, p2, http.StatusInternalServerError)
	sendQA(http.MethodDelete, "api_down", "/items", tr3, p3, http.StatusBadGateway)
	waitForSpans(t, ctx, spanEnded, 3)

	if err := tel.Traces.ForceFlush(ctx); err != nil {
		t.Fatalf("Traces.ForceFlush failed: %v", err)
	}
	if err := tel.Metrics.ForceFlush(ctx); err != nil {
		t.Fatalf("Metrics.ForceFlush failed: %v", err)
	}

	if d := droppedRecords.Load(); d != 0 {
		t.Fatalf("Gateway MAT-012 filter dropped %d records, want 0", d)
	}
	if s := strippedAttrs.Load(); s != 0 {
		t.Fatalf("Gateway MAT-012 filter stripped %d attributes, want 0", s)
	}

	mu.Lock()
	defer mu.Unlock()
	spanByTrace := make(map[string]*otlptrace.Span)
	for _, batch := range collectorTraces {
		for _, rs := range batch.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, sp := range ss.Spans {
					spanByTrace[fmt.Sprintf("%x", sp.TraceId)] = sp
				}
			}
		}
	}
	if len(spanByTrace) != 3 {
		t.Fatalf("collector received %d spans, want 3", len(spanByTrace))
	}
	if sp := spanByTrace[tr1]; sp == nil || sp.GetStatus().GetCode() != otlptrace.Status_STATUS_CODE_OK {
		t.Fatalf("expected 202 span with OK status, got %+v", sp)
	}
	if sp := spanByTrace[tr2]; sp == nil || sp.GetStatus().GetCode() != otlptrace.Status_STATUS_CODE_ERROR ||
		sp.GetStatus().GetMessage() != "upstream_http_error" {
		t.Fatalf("expected 500 span with upstream_http_error, got %+v", sp)
	}
	if sp := spanByTrace[tr3]; sp == nil || sp.GetStatus().GetCode() != otlptrace.Status_STATUS_CODE_ERROR ||
		sp.GetStatus().GetMessage() != "upstream_unavailable" {
		t.Fatalf("expected 502 span with upstream_unavailable, got %+v", sp)
	}

	var totalMetricCount int64
	seenStatus := make(map[int64]bool)
	for _, batch := range collectorMetric {
		for _, rm := range batch.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					for _, dp := range m.GetSum().GetDataPoints() {
						totalMetricCount += dp.GetAsInt()
						for _, kv := range dp.Attributes {
							if kv.Key == "http.response.status_code" {
								seenStatus[kv.GetValue().GetIntValue()] = true
							}
						}
					}
				}
			}
		}
	}
	if totalMetricCount != 3 || !seenStatus[202] || !seenStatus[500] || !seenStatus[502] {
		t.Fatalf("unexpected collector metrics count=%d statuses=%v", totalMetricCount, seenStatus)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func filterMAT012Attributes(attrs []*commonpb.KeyValue) ([]*commonpb.KeyValue, int64) {
	var out []*commonpb.KeyValue
	var dropped int64
	for _, kv := range attrs {
		switch kv.Key {
		case "http.request.method":
			switch kv.GetValue().GetStringValue() {
			case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
				out = append(out, kv)
			default:
				dropped++
			}
		case "http.response.status_code":
			code := kv.GetValue().GetIntValue()
			if code >= 100 && code <= 599 {
				out = append(out, kv)
			} else {
				dropped++
			}
		default:
			dropped++
		}
	}
	return out, dropped
}

func strKV(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func TestOTLPRetryAfterAndBudgetForTracesAndMetrics(t *testing.T) {
	cases := []struct {
		name           string
		status         int
		retryAfter     string
		wantAttempts   int
		wantWait       time.Duration
		wantFlushError bool
	}{
		{
			name:         "429_numeric_retry_after",
			status:       http.StatusTooManyRequests,
			retryAfter:   "12",
			wantAttempts: 2,
			wantWait:     12 * time.Second,
		},
		{
			name:         "503_http_date_retry_after",
			status:       http.StatusServiceUnavailable,
			retryAfter:   "Thu, 10 Dec 2026 10:00:20 GMT",
			wantAttempts: 2,
			wantWait:     20 * time.Second,
		},
		{
			name:           "503_retry_after_exceeds_budget_drops_immediately",
			status:         http.StatusServiceUnavailable,
			retryAfter:     "60",
			wantAttempts:   1,
			wantWait:       0,
			wantFlushError: true,
		},
		{
			name:         "429_invalid_retry_after_falls_back_to_backoff",
			status:       http.StatusTooManyRequests,
			retryAfter:   "invalid",
			wantAttempts: 2,
			wantWait:     3 * time.Second,
		},
	}

	for _, signal := range []string{"traces", "metrics"} {
		for _, tc := range cases {
			t.Run(signal+"/"+tc.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()

				var attempts atomic.Int32
				gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					n := attempts.Add(1)
					if n == 1 {
						if tc.retryAfter != "" {
							w.Header().Set("Retry-After", tc.retryAfter)
						}
						w.WriteHeader(tc.status)
						return
					}
					w.Header().Set("Content-Type", "application/x-protobuf")
					w.WriteHeader(http.StatusOK)
				}))
				defer gateway.Close()

				var (
					clockMu sync.Mutex
					now     = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
					sleeps  []time.Duration
				)
				opts := defaultTelemetryOptions()
				opts.transport = gateway.Client().Transport.(*http.Transport).Clone()
				opts.now = func() time.Time {
					clockMu.Lock()
					defer clockMu.Unlock()
					return now
				}
				opts.sleep = func(_ context.Context, d time.Duration) error {
					clockMu.Lock()
					defer clockMu.Unlock()
					sleeps = append(sleeps, d)
					now = now.Add(d)
					return nil
				}

				credSession := session.NewCredential(now.Add(time.Hour))
				tel, err := newTelemetry(ctx, gateway.URL, DeviceCredential{
					ID:      "cred_demo_09",
					Secret:  "dc_demo_secret",
					Session: &credSession,
				}, opts)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tel.Shutdown(ctx) }()

				var flushErr error
				if signal == "traces" {
					_, span := tel.Traces.Tracer("matrica.agent").Start(ctx, "matrica.agent.resource.request")
					span.End()
					flushErr = tel.Traces.ForceFlush(ctx)
				} else {
					c, err := tel.Metrics.Meter("matrica.agent").Int64Counter("matrica.agent.resource.requests")
					if err != nil {
						t.Fatal(err)
					}
					c.Add(ctx, 1)
					flushErr = tel.Metrics.ForceFlush(ctx)
				}

				if (flushErr != nil) != tc.wantFlushError {
					t.Fatalf("ForceFlush err = %v, wantErr=%v", flushErr, tc.wantFlushError)
				}
				if got := int(attempts.Load()); got != tc.wantAttempts {
					t.Fatalf("attempts = %d, want %d", got, tc.wantAttempts)
				}
				clockMu.Lock()
				var totalSlept time.Duration
				for _, d := range sleeps {
					totalSlept += d
				}
				sleepCount := len(sleeps)
				clockMu.Unlock()
				if tc.wantWait == 0 && sleepCount != 0 {
					t.Fatalf("expected 0 sleeps when batch dropped, got %v", sleeps)
				}
				if tc.wantWait > 0 && totalSlept < tc.wantWait {
					t.Fatalf("slept %v, want >= %v", totalSlept, tc.wantWait)
				}
			})
		}
	}

	t.Run("real_wall_clock_respects_retry_after_minimum", func(t *testing.T) {
		for _, signal := range []string{"traces", "metrics"} {
			t.Run(signal, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()

				var (
					mu    sync.Mutex
					times []time.Time
				)
				gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					times = append(times, time.Now())
					n := len(times)
					mu.Unlock()
					if n == 1 {
						w.Header().Set("Retry-After", "1")
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					w.Header().Set("Content-Type", "application/x-protobuf")
					w.WriteHeader(http.StatusOK)
				}))
				defer gateway.Close()

				opts := defaultTelemetryOptions()
				opts.transport = gateway.Client().Transport.(*http.Transport).Clone()
				opts.initialBackoff = 20 * time.Millisecond
				opts.retryBudget = 5 * time.Second

				credSession := session.NewCredential(time.Now().Add(time.Hour))
				tel, err := newTelemetry(ctx, gateway.URL, DeviceCredential{
					ID:      "cred_wall_01",
					Secret:  "dc_wall_secret",
					Session: &credSession,
				}, opts)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tel.Shutdown(ctx) }()

				if signal == "traces" {
					_, sp := tel.Traces.Tracer("matrica.agent").Start(ctx, "matrica.agent.resource.request")
					sp.End()
					if err := tel.Traces.ForceFlush(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					c, err := tel.Metrics.Meter("matrica.agent").Int64Counter("matrica.agent.resource.requests")
					if err != nil {
						t.Fatal(err)
					}
					c.Add(ctx, 1)
					if err := tel.Metrics.ForceFlush(ctx); err != nil {
						t.Fatal(err)
					}
				}
				mu.Lock()
				defer mu.Unlock()
				if len(times) != 2 {
					t.Fatalf("got %d attempts, want 2", len(times))
				}
				if delta := times[1].Sub(times[0]); delta < 900*time.Millisecond {
					t.Fatalf("second attempt sent too early after %v (Retry-After: 1)", delta)
				}
			})
		}
	})
}

func TestTelemetryCredentialRevocationAndRecoverySwap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		mu       sync.Mutex
		credHits = map[string]int{}
	)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credID := r.Header.Get("X-Matrica-Credential-Id")
		mu.Lock()
		credHits[credID]++
		mu.Unlock()
		if credID == "cred-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer gateway.Close()

	cred1Session := session.NewCredential(time.Now().Add(time.Hour))
	cred1 := DeviceCredential{
		ID:      "cred-1",
		Secret:  "dc_secret_one",
		Session: &cred1Session,
	}
	opts1 := defaultTelemetryOptions()
	opts1.transport = gateway.Client().Transport.(*http.Transport).Clone()
	tel1, err := newTelemetry(ctx, gateway.URL, cred1, opts1)
	if err != nil {
		t.Fatal(err)
	}

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	rt, err := New([]Resource{{ID: "api", URL: api.URL}}, tel1.Traces, tel1.Metrics)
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

	sendHTTP := func() {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		_ = conn.SetDeadline(deadline)
		if _, err := io.WriteString(conn, "MT\x01\x01GET / HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}

	spanEnded1 := watchSpanEnds(tel1.Traces, 4)
	sendHTTP()
	waitForSpans(t, ctx, spanEnded1, 1)
	if err := tel1.Traces.ForceFlush(ctx); err == nil {
		t.Fatal("expected 401 trace flush error on revoked cred-1")
	}
	if cred1.Session.CanAttempt(time.Now()) {
		t.Fatal("cred-1 session must be rejected after OTLP 401")
	}
	if tel1.Active() {
		t.Fatal("tel1 must report inactive after OTLP 401")
	}
	mu.Lock()
	hitsAfterRevoke := credHits["cred-1"]
	mu.Unlock()

	// Subsequent exports and Shutdown with cred-1 must make zero network calls.
	_, sp := tel1.Traces.Tracer("matrica.agent").Start(ctx, "matrica.agent.resource.request")
	sp.End()
	_ = tel1.Traces.ForceFlush(ctx)
	_ = tel1.Metrics.ForceFlush(ctx)
	_ = tel1.Shutdown(ctx)

	mu.Lock()
	hitsAfterShutdown := credHits["cred-1"]
	mu.Unlock()
	if hitsAfterShutdown != hitsAfterRevoke {
		t.Fatalf("revoked cred-1 sent extra requests after 401: before=%d after=%d", hitsAfterRevoke, hitsAfterShutdown)
	}

	// Recover node with cred-2 and hot-swap Telemetry on Runtime.
	cred2Session := session.NewCredential(time.Now().Add(time.Hour))
	cred2 := DeviceCredential{
		ID:      "cred-2",
		Secret:  "dc_secret_two",
		Session: &cred2Session,
	}
	opts2 := defaultTelemetryOptions()
	opts2.transport = gateway.Client().Transport.(*http.Transport).Clone()
	tel2, err := newTelemetry(ctx, gateway.URL, cred2, opts2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel2.Shutdown(ctx) }()

	if err := rt.SetTelemetry(tel2.Traces, tel2.Metrics); err != nil {
		t.Fatal(err)
	}
	spanEnded2 := watchSpanEnds(tel2.Traces, 4)
	sendHTTP()
	waitForSpans(t, ctx, spanEnded2, 1)
	if err := tel2.Traces.ForceFlush(ctx); err != nil {
		t.Fatalf("recovered trace ForceFlush failed: %v", err)
	}
	if err := tel2.Metrics.ForceFlush(ctx); err != nil {
		t.Fatalf("recovered metric ForceFlush failed: %v", err)
	}

	mu.Lock()
	cred1Final := credHits["cred-1"]
	cred2Final := credHits["cred-2"]
	mu.Unlock()
	if cred1Final != hitsAfterRevoke {
		t.Fatalf("cred-1 hit count increased after swap: %d vs %d", cred1Final, hitsAfterRevoke)
	}
	if cred2Final < 2 {
		t.Fatalf("expected trace and metrics under cred-2, got %d requests", cred2Final)
	}

	// Expired session credential makes zero HTTP requests from the start.
	expiredSession := session.NewCredential(time.Now().Add(-time.Second))
	expiredCred := DeviceCredential{
		ID:      "cred-expired",
		Secret:  "dc_expired",
		Session: &expiredSession,
	}
	optsExp := defaultTelemetryOptions()
	optsExp.transport = gateway.Client().Transport.(*http.Transport).Clone()
	telExp, err := newTelemetry(ctx, gateway.URL, expiredCred, optsExp)
	if err != nil {
		t.Fatal(err)
	}
	_, expSpan := telExp.Traces.Tracer("matrica.agent").Start(ctx, "matrica.agent.resource.request")
	expSpan.End()
	_ = telExp.Traces.ForceFlush(ctx)
	_ = telExp.Shutdown(ctx)
	mu.Lock()
	expHits := credHits["cred-expired"]
	mu.Unlock()
	if expHits != 0 {
		t.Fatalf("expired credential made %d OTLP requests, want 0", expHits)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTelemetryInvalid200ResponseAndPartialSuccess(t *testing.T) {
	const untrustedMsg = "sensitive-server-diagnostic-text"

	for _, signal := range []string{"traces", "metrics"} {
		t.Run(signal, func(t *testing.T) {
			var mode atomic.Int32 // 0=valid_empty, 1=partial_success, 2=partial_zero_warning, 3=invalid_proto, 4=invalid_content_type, 5=unknown_fields
			gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode.Load() {
				case 0:
					w.WriteHeader(http.StatusOK)
				case 1:
					w.Header().Set("Content-Type", "application/x-protobuf")
					var out []byte
					if r.URL.Path == "/otlp/v1/traces" {
						out, _ = proto.Marshal(&tracepb.ExportTraceServiceResponse{
							PartialSuccess: &tracepb.ExportTracePartialSuccess{RejectedSpans: 2, ErrorMessage: untrustedMsg},
						})
					} else {
						out, _ = proto.Marshal(&metricpb.ExportMetricsServiceResponse{
							PartialSuccess: &metricpb.ExportMetricsPartialSuccess{RejectedDataPoints: 3, ErrorMessage: untrustedMsg},
						})
					}
					_, _ = w.Write(out)
				case 2:
					w.Header().Set("Content-Type", "application/x-protobuf")
					var out []byte
					if r.URL.Path == "/otlp/v1/traces" {
						out, _ = proto.Marshal(&tracepb.ExportTraceServiceResponse{
							PartialSuccess: &tracepb.ExportTracePartialSuccess{RejectedSpans: 0, ErrorMessage: untrustedMsg},
						})
					} else {
						out, _ = proto.Marshal(&metricpb.ExportMetricsServiceResponse{
							PartialSuccess: &metricpb.ExportMetricsPartialSuccess{RejectedDataPoints: 0, ErrorMessage: untrustedMsg},
						})
					}
					_, _ = w.Write(out)
				case 3:
					w.Header().Set("Content-Type", "application/x-protobuf")
					_, _ = w.Write([]byte("not-protobuf-" + untrustedMsg))
				case 4:
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					_, _ = w.Write([]byte("<html>" + untrustedMsg + "</html>"))
				case 5:
					w.Header().Set("Content-Type", "application/x-protobuf")
					_, _ = w.Write([]byte{0x20, 0x20})
				}
			}))
			defer gateway.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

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

			opts := defaultTelemetryOptions()
			opts.transport = gateway.Client().Transport.(*http.Transport).Clone()
			credSession := session.NewCredential(time.Now().Add(time.Hour))
			tel, err := newTelemetry(ctx, gateway.URL, DeviceCredential{
				ID:      "test-device",
				Secret:  "secret",
				Session: &credSession,
			}, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tel.Shutdown(ctx) }()

			emitAndFlush := func() error {
				if signal == "traces" {
					_, sp := tel.Traces.Tracer("matrica.agent").Start(ctx, "matrica.agent.resource.request")
					sp.End()
					return tel.Traces.ForceFlush(ctx)
				}
				c, err := tel.Metrics.Meter("matrica.agent").Int64Counter("matrica.agent.resource.requests")
				if err != nil {
					return err
				}
				c.Add(ctx, 1)
				return tel.Metrics.ForceFlush(ctx)
			}

			// 0. Valid empty 200.
			mode.Store(0)
			if err := emitAndFlush(); err != nil {
				t.Fatalf("empty 200 failed: %v", err)
			}

			// 1. Valid partial_success preserves count and removes untrusted text.
			mode.Store(1)
			if err := emitAndFlush(); err != nil {
				t.Fatalf("partial_success 200 failed: %v", err)
			}

			// 2. Partial success with 0 rejected count and untrusted message replaces with fixed constant.
			mode.Store(2)
			if err := emitAndFlush(); err != nil {
				t.Fatalf("zero-count partial_success 200 failed: %v", err)
			}

			// 3. Invalid protobuf 200 must error without leaking untrusted text.
			mode.Store(3)
			if err := emitAndFlush(); err == nil {
				t.Fatal("expected corrupt protobuf 200 response to return error")
			} else if strings.Contains(err.Error(), untrustedMsg) {
				t.Fatalf("untrusted text leaked into ForceFlush error: %v", err)
			}

			// 4. Invalid Content-Type 200 must error without leaking untrusted text.
			mode.Store(4)
			if err := emitAndFlush(); err == nil {
				t.Fatal("expected text/html 200 response to return error")
			} else if strings.Contains(err.Error(), untrustedMsg) {
				t.Fatalf("untrusted text leaked into ForceFlush error: %v", err)
			}

			// 5. Unknown protobuf fields in 200 response must error.
			mode.Store(5)
			if err := emitAndFlush(); err == nil {
				t.Fatal("expected unknown protobuf fields in 200 response to return error")
			} else if strings.Contains(err.Error(), untrustedMsg) {
				t.Fatalf("untrusted text leaked into ForceFlush error: %v", err)
			}

			mu.Lock()
			joined := strings.Join(errs, "\n")
			mu.Unlock()
			if strings.Contains(joined, untrustedMsg) {
				t.Fatalf("untrusted server error message leaked into OTel errors: %s", joined)
			}
			if signal == "traces" && !strings.Contains(joined, "2 spans rejected") {
				t.Fatalf("expected rejected span count in OTel errors, got: %s", joined)
			}
			if signal == "metrics" && !strings.Contains(joined, "3 metric data points rejected") {
				t.Fatalf("expected rejected metric data point count in OTel errors, got: %s", joined)
			}
			if !strings.Contains(joined, partialAcceptedFixedText) {
				t.Fatalf("expected fixed partial accepted text in OTel errors, got: %s", joined)
			}
		})
	}
}

func TestHTTPAndReadinessStayResponsiveWhileOTLPStalls(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	otlpArrived := make(chan struct{})
	var arrivedOnce sync.Once
	otlpCanceled := make(chan struct{}, 2)

	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		arrivedOnce.Do(func() { close(otlpArrived) })
		<-r.Context().Done()
		otlpCanceled <- struct{}{}
		panic(http.ErrAbortHandler)
	}))
	defer gateway.Close()

	opts := defaultTelemetryOptions()
	opts.transport = gateway.Client().Transport.(*http.Transport).Clone()
	opts.attemptTimeout = 250 * time.Millisecond
	opts.retryBudget = 300 * time.Millisecond
	opts.maxRetries = 0

	credSession := session.NewCredential(time.Now().Add(time.Hour))
	tel, err := newTelemetry(ctx, gateway.URL, DeviceCredential{
		ID:      "test-device",
		Secret:  "secret",
		Session: &credSession,
	}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(ctx) }()

	var healthStatus atomic.Int32
	healthStatus.Store(http.StatusOK)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(int(healthStatus.Load()))
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	rt, err := NewWithConfig(Config{
		Resources:         []Resource{{ID: "api", URL: api.URL, HealthPath: "/healthz"}},
		Traces:            tel.Traces,
		Metrics:           tel.Metrics,
		ProbeInterval:     25 * time.Millisecond,
		SnapshotInterval:  time.Second,
		ProbeTimeout:      150 * time.Millisecond,
		ProbeRoundTimeout: 250 * time.Millisecond,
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
	readStatus := func(want string) {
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
			if len(rep.Resources) == 1 && rep.Resources[0].Status == want {
				return
			}
		}
	}
	readStatus("ready")

	// Start a stalled OTLP export in background.
	_, sp := tel.Traces.Tracer("matrica.agent").Start(ctx, "matrica.agent.resource.request")
	sp.End()
	flushDone := make(chan error, 1)
	go func() { flushDone <- tel.Traces.ForceFlush(ctx) }()

	select {
	case <-otlpArrived:
	case <-ctx.Done():
		t.Fatal("stalled OTLP request never arrived")
	}

	// While OTLP is still stalled, QA HTTP succeeds and readiness change is reported.
	httpConn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = httpConn.SetDeadline(deadline)
	if _, err := io.WriteString(httpConn, "MT\x01\x01GET /qa HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(httpConn), nil)
	_ = httpConn.Close()
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("HTTP status while OTLP stalled = %d, want 202", resp.StatusCode)
	}

	healthStatus.Store(http.StatusServiceUnavailable)
	readStatus("not_ready")

	select {
	case <-otlpCanceled:
	case <-ctx.Done():
		t.Fatal("stalled OTLP request did not time out within its attempt deadline")
	}
	if err := <-flushDone; err == nil {
		t.Fatal("expected stalled ForceFlush to fail after timeout")
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTelemetryRejectsInvalidGatewayURLAndCredential(t *testing.T) {
	ctx := context.Background()
	validSession := session.NewCredential(time.Now().Add(time.Hour))

	badGateways := []string{
		"http://gateway.invalid",
		"https://gateway.invalid/path",
		"https://gateway.invalid?a=1",
		"https://gateway.invalid#frag",
		"https://user@gateway.invalid",
		"https://gateway.invalid:0",
		"https://gateway.invalid:65536",
		"https://gateway.invalid:",
	}
	for _, gw := range badGateways {
		if _, err := NewTelemetryWithCredential(ctx, gw, DeviceCredential{ID: "cred_1", Secret: "dc_sec", Session: &validSession}); err == nil {
			t.Errorf("NewTelemetryWithCredential expected error for gateway %q", gw)
		}
		if _, err := NewTelemetry(ctx, gw, "cred_1", "dc_sec"); err == nil {
			t.Errorf("NewTelemetry expected error for gateway %q", gw)
		}
	}

	zeroSession := session.Credential{}
	badCreds := []DeviceCredential{
		{ID: "", Secret: "dc_sec", Session: &validSession},
		{ID: strings.Repeat("a", 129), Secret: "dc_sec", Session: &validSession},
		{ID: "bad id", Secret: "dc_sec", Session: &validSession},
		{ID: "cred_1", Secret: "", Session: &validSession},
		{ID: "cred_1", Secret: "dc_sec\n", Session: &validSession},
		{ID: "cred_1", Secret: "dc_sec", Session: &zeroSession},
		{ID: "cred_1", Secret: "dc_sec"},
	}
	for i, c := range badCreds {
		if _, err := NewTelemetryWithCredential(ctx, "https://gateway.invalid:443", c); err == nil {
			t.Errorf("case %d: expected error for invalid DeviceCredential", i)
		}
	}
	for _, pair := range [][2]string{
		{"", "dc_sec"},
		{strings.Repeat("a", 129), "dc_sec"},
		{"bad id", "dc_sec"},
		{"cred_1", ""},
		{"cred_1", "dc_sec\n"},
	} {
		if _, err := NewTelemetry(ctx, "https://gateway.invalid:443", pair[0], pair[1]); err == nil {
			t.Errorf("NewTelemetry(%q, ...) expected validation error", pair[0])
		}
	}

	validCred := DeviceCredential{ID: "cred_ok", Secret: "dc_top_secret_marker", Session: &validSession}
	tel, err := NewTelemetryWithCredential(ctx, "https://gateway.invalid:65535", validCred)
	if err != nil {
		t.Fatalf("expected valid max-port gateway to succeed, got %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithCancel(ctx)
		cancel()
		_ = tel.Shutdown(shutCtx)
	}()

	for _, formatted := range []string{
		validCred.String(),
		fmt.Sprintf("%v", validCred),
		fmt.Sprintf("%+v", validCred),
		fmt.Sprintf("%#v", validCred),
	} {
		if strings.Contains(formatted, "dc_top_secret_marker") {
			t.Fatalf("DeviceCredential formatting leaked secret: %s", formatted)
		}
	}
}

func TestOTLPCredentialRejectionStopsBothSignals(t *testing.T) {
	var rejected, accepted atomic.Int32
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Matrica-Credential-Id") == "replacement" {
			accepted.Add(1)
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(http.StatusOK)
			return
		}
		rejected.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer gateway.Close()

	newTestTel := func(id string) *Telemetry {
		t.Helper()
		credSession := session.NewCredential(time.Now().Add(time.Hour))
		opts := defaultTelemetryOptions()
		opts.transport = gateway.Client().Transport.(*http.Transport).Clone()
		ts, err := newTelemetry(context.Background(), gateway.URL, DeviceCredential{
			ID:      id,
			Secret:  "fixture-secret",
			Session: &credSession,
		}, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ts.stop(nil)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = ts.Shutdown(ctx)
		})
		return ts
	}
	flushSignal := func(ts *Telemetry, signal string) error {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if signal == "traces" {
			_, span := ts.Traces.Tracer(instrumentationScope).Start(ctx, requestSpanName)
			span.End()
			return ts.Traces.ForceFlush(ctx)
		}
		counter, err := ts.Metrics.Meter(instrumentationScope).Int64Counter(requestMetricName)
		if err != nil {
			t.Fatal(err)
		}
		counter.Add(ctx, 1)
		return ts.Metrics.ForceFlush(ctx)
	}

	tel := newTestTel("test-device")
	if err := flushSignal(tel, "traces"); !errors.Is(err, errCredentialRejected) {
		t.Fatalf("expected definitive trace export denial, got %v", err)
	}
	if err := flushSignal(tel, "metrics"); err == nil || rejected.Load() != 1 {
		t.Fatalf("metrics kept exporting on denied credential: err=%v rejected=%d", err, rejected.Load())
	}
	if err := flushSignal(tel, "traces"); err == nil || rejected.Load() != 1 {
		t.Fatalf("exporter reused denied credential: err=%v rejected=%d", err, rejected.Load())
	}

	replacement := newTestTel("replacement")
	for _, signal := range []string{"traces", "metrics"} {
		if err := flushSignal(replacement, signal); err != nil {
			t.Errorf("%s failed on replacement credential: %v", signal, err)
		}
	}
	if accepted.Load() != 2 {
		t.Fatalf("replacement credential accepted %d requests, want 2", accepted.Load())
	}
}

func TestTelemetry403DropsOnlyBatchAndKeepsTunnelAndNextBatchWorking(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		traceCalls atomic.Int32
		metricOK   atomic.Int32
		traceOK    atomic.Int32
	)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/otlp/v1/traces":
			if traceCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			traceOK.Add(1)
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(http.StatusOK)
		case "/otlp/v1/metrics":
			metricOK.Add(1)
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gateway.Close()

	credSession := session.NewCredential(time.Now().Add(time.Hour))
	opts := defaultTelemetryOptions()
	opts.transport = gateway.Client().Transport.(*http.Transport).Clone()
	tel, err := newTelemetry(ctx, gateway.URL, DeviceCredential{
		ID:      "cred-403-batch",
		Secret:  "dc_secret_403",
		Session: &credSession,
	}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(ctx) }()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	rt, err := New([]Resource{{ID: "api", URL: api.URL}}, tel.Traces, tel.Metrics)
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

	sendHTTP := func() {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		_ = conn.SetDeadline(deadline)
		if _, err := io.WriteString(conn, "MT\x01\x01GET /qa HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("HTTP status = %d, want 202", resp.StatusCode)
		}
	}

	ended := watchSpanEnds(tel.Traces, 4)
	sendHTTP()
	waitForSpans(t, ctx, ended, 1)
	if err := tel.Traces.ForceFlush(ctx); err == nil {
		t.Fatal("expected ForceFlush error for the single 403-rejected trace batch")
	}
	if got := traceCalls.Load(); got != 1 {
		t.Fatalf("403-rejected trace batch must not be retried, got %d calls", got)
	}
	if !credSession.CanAttempt(time.Now()) {
		t.Fatal("OTLP 403 must not reject the shared session credential")
	}
	if !tel.Active() {
		t.Fatal("OTLP 403 must leave Telemetry active")
	}
	if !rt.Connected() {
		t.Fatal("OTLP 403 must keep the tunnel connected")
	}

	// Tunnel HTTP and subsequent valid OTLP batches continue working.
	sendHTTP()
	waitForSpans(t, ctx, ended, 1)
	if err := tel.Traces.ForceFlush(ctx); err != nil {
		t.Fatalf("subsequent valid trace batch failed: %v", err)
	}
	if err := tel.Metrics.ForceFlush(ctx); err != nil {
		t.Fatalf("subsequent valid metric batch failed: %v", err)
	}
	if traceOK.Load() != 1 || metricOK.Load() < 1 {
		t.Fatalf("expected subsequent valid OTLP exports to succeed, got traceOK=%d metricOK=%d", traceOK.Load(), metricOK.Load())
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
