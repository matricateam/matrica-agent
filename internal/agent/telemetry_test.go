package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOTLPRetryBudget(t *testing.T) {
	type scenario struct {
		name       string
		status     int
		retryAfter string
		retries    bool
	}
	for _, test := range []scenario{
		{"rate limit", http.StatusTooManyRequests, "1", true},
		{"unavailable", http.StatusServiceUnavailable, "1", true},
		{"beyond budget", http.StatusServiceUnavailable, "60", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			calls := map[string][]time.Time{}
			gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				calls[r.URL.Path] = append(calls[r.URL.Path], time.Now())
				n := len(calls[r.URL.Path])
				mu.Unlock()
				if n == 1 {
					w.Header().Set("Retry-After", test.retryAfter)
					w.WriteHeader(test.status)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer gateway.Close()
			telemetry := testTelemetry(t, gateway)
			for _, signal := range []string{"traces", "metrics"} {
				err := flushSignal(t, telemetry, signal)
				if test.retries != (err == nil) {
					t.Errorf("%s unexpected export result: %v", signal, err)
				}
				mu.Lock()
				times := append([]time.Time(nil), calls["/otlp/v1/"+signal]...)
				mu.Unlock()
				if test.retries {
					if len(times) != 2 || times[1].Sub(times[0]) < time.Second {
						t.Errorf("%s did not wait for Retry-After or retried more than once", signal)
					}
				} else if len(times) != 1 {
					t.Errorf("%s retried a batch beyond its budget", signal)
				}
			}
		})
	}
}

func TestOTLPRejectsInvalidSuccess(t *testing.T) {
	for _, format := range []struct {
		name, contentType, body string
	}{
		{"malformed protobuf", otlpContentType, "private-fixture-marker"},
		{"invalid media", "text/plain", "private-fixture-marker"},
		{"oversized protobuf", otlpContentType, strings.Repeat("x", maxOTLPResponse+1)},
	} {
		t.Run(format.name, func(t *testing.T) {
			t.Parallel()
			gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", format.contentType)
				_, _ = w.Write([]byte(format.body))
			}))
			defer gateway.Close()
			telemetry := testTelemetry(t, gateway)
			for _, signal := range []string{"traces", "metrics"} {
				err := flushSignal(t, telemetry, signal)
				if !errors.Is(err, errInvalidOTLPResponse) || strings.Contains(err.Error(), "private-fixture-marker") {
					t.Errorf("%s did not report a sanitized protocol error", signal)
				}
			}
		})
	}
}

func TestOTLPCredentialRejectionStopsBothSignals(t *testing.T) {
	var rejected, accepted atomic.Int32
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Matrica-Credential-Id") == "replacement" {
			accepted.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		rejected.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer gateway.Close()
	telemetry := testTelemetry(t, gateway)
	if err := flushSignal(t, telemetry, "traces"); !errors.Is(err, errCredentialRejected) {
		t.Fatal("expected a definitive trace export denial")
	}
	if err := flushSignal(t, telemetry, "metrics"); err == nil {
		t.Fatal("metrics kept exporting on the denied credential")
	}
	if err := flushSignal(t, telemetry, "traces"); err == nil || rejected.Load() != 1 {
		t.Fatal("exporter reused the denied credential")
	}
	replacement := newTestTelemetry(t, gateway, "replacement")
	for _, signal := range []string{"traces", "metrics"} {
		if err := flushSignal(t, replacement, signal); err != nil {
			t.Errorf("%s failed on the replacement credential: %v", signal, err)
		}
	}
	if accepted.Load() != 2 {
		t.Fatal("replacement credential did not export both signals")
	}
}

func testTelemetry(t *testing.T, gateway *httptest.Server) *Telemetry {
	t.Helper()
	return newTestTelemetry(t, gateway, "test-device")
}

func newTestTelemetry(t *testing.T, gateway *httptest.Server, id string) *Telemetry {
	t.Helper()
	ts, err := newTelemetry(context.Background(), gateway.URL, id, "fixture-secret",
		gateway.Client().Transport.(*http.Transport).Clone())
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

func flushSignal(t *testing.T, ts *Telemetry, signal string) error {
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
