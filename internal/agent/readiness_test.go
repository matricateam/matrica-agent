package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadinessNegotiated(t *testing.T) {
	cases := []struct {
		name   string
		header string
		want   bool
	}{
		{name: "exact", header: "resource.readiness.v1;max_assignment_frame_bytes=65536", want: true},
		{name: "larger_limit_and_unknown_tokens", header: "foo;bar=1, resource.readiness.v1;extra=x;max_assignment_frame_bytes=131072", want: true},
		{name: "smaller_limit", header: "resource.readiness.v1;max_assignment_frame_bytes=1024", want: false},
		{name: "missing_limit", header: "resource.readiness.v1", want: false},
		{name: "empty", header: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			if tc.header != "" {
				h.Set(capabilitiesHeader, tc.header)
			}
			if got := readinessNegotiated(h); got != tc.want {
				t.Fatalf("readinessNegotiated(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
}

func TestReadinessV2LifecycleAndRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var healthStatus atomic.Int32
	var probeCount atomic.Int32
	healthStatus.Store(http.StatusOK)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeCount.Add(1)
		w.WriteHeader(int(healthStatus.Load()))
	}))
	defer api.Close()

	var nowUnix atomic.Int64
	nowUnix.Store(time.Date(2026, 12, 10, 9, 0, 15, 0, time.UTC).Unix())

	rt, err := NewWithConfig(Config{
		Resources: []Resource{
			{ID: "res_api_01", URL: api.URL, HealthPath: "/healthz"},
		},
		ProbeInterval:     20 * time.Millisecond,
		SnapshotInterval:  time.Second,
		ProbeTimeout:      200 * time.Millisecond,
		ProbeRoundTimeout: 400 * time.Millisecond,
		Now:               func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.readinessV2.Store(true)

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

	// Before assignments arrive, agent must not probe locally or send any readiness report.
	_ = ctrl.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	reader := bufio.NewReader(ctrl)
	if line, err := reader.ReadString('\n'); err == nil {
		t.Fatalf("unexpected report before assignments: %s", line)
	}
	if got := probeCount.Load(); got != 0 {
		t.Fatalf("unexpected local probes before assignments: got %d, want 0", got)
	}
	_ = ctrl.SetReadDeadline(deadline)

	// Send initial assignment list.
	assignMsg := `{"kind":"resource.readiness.assignments.v1","assignments":[{"resource_id":"res_api_01","assignment_revision":"ra_17"}]}` + "\n"
	if _, err := ctrl.Write([]byte(assignMsg)); err != nil {
		t.Fatal(err)
	}

	readReport := func() readinessReport {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read report: %v", err)
		}
		var rep readinessReport
		if err := json.Unmarshal([]byte(line), &rep); err != nil {
			t.Fatalf("unmarshal report %q: %v", line, err)
		}
		return rep
	}

	rep1 := readReport()
	if rep1.Kind != kindReadinessReport || rep1.ResourceID != "res_api_01" || rep1.AssignmentRevision != "ra_17" || rep1.Status != "ready" || rep1.EventID == "" {
		t.Fatalf("unexpected first report: %+v", rep1)
	}

	// Respond with retryable; agent must retry with the same event_id.
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.result.v1","event_id":"` + rep1.EventID + `","outcome":"retryable"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	nowUnix.Add(2)
	repRetry := readReport()
	if repRetry.EventID != rep1.EventID || repRetry.AssignmentRevision != "ra_17" {
		t.Fatalf("retry did not preserve event_id: got %+v, want %s", repRetry, rep1.EventID)
	}

	// Accept the retried report.
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.result.v1","event_id":"` + rep1.EventID + `","outcome":"accepted"}` + "\n")); err != nil {
		t.Fatal(err)
	}

	// Update assignment_revision; next report must carry ra_18.
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.assignments.v1","assignments":[{"resource_id":"res_api_01","assignment_revision":"ra_18"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}
	healthStatus.Store(http.StatusServiceUnavailable)
	nowUnix.Add(1)
	for {
		rep2 := readReport()
		if rep2.AssignmentRevision == "ra_18" && rep2.Status == "not_ready" {
			if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.result.v1","event_id":"` + rep2.EventID + `","outcome":"accepted"}` + "\n")); err != nil {
				t.Fatal(err)
			}
			break
		}
	}

	cancel()
	<-done
}

func TestReadinessV2TargetChangeWithDelayedConfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	api1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer api1.Close()

	api2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer api2.Close()

	var nowUnix atomic.Int64
	nowUnix.Store(time.Date(2026, 12, 10, 9, 0, 15, 0, time.UTC).Unix())

	rt, err := NewWithConfig(Config{
		Resources: []Resource{
			{ID: "res_api_01", URL: api1.URL, HealthPath: "/healthz"},
		},
		ProbeInterval:     20 * time.Millisecond,
		SnapshotInterval:  time.Second,
		ProbeTimeout:      200 * time.Millisecond,
		ProbeRoundTimeout: 400 * time.Millisecond,
		Now:               func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.readinessV2.Store(true)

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

	reader := bufio.NewReader(ctrl)
	readReport := func() readinessReport {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read report: %v", err)
		}
		var rep readinessReport
		if err := json.Unmarshal([]byte(line), &rep); err != nil {
			t.Fatalf("unmarshal report %q: %v", line, err)
		}
		return rep
	}

	// Assign ra_17 -> api1 (200 OK).
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.assignments.v1","assignments":[{"resource_id":"res_api_01","assignment_revision":"ra_17"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}
	rep1 := readReport()
	if rep1.AssignmentRevision != "ra_17" || rep1.Status != "ready" {
		t.Fatalf("unexpected ra_17 report: %+v", rep1)
	}
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.result.v1","event_id":"` + rep1.EventID + `","outcome":"accepted"}` + "\n")); err != nil {
		t.Fatal(err)
	}

	// Update assignment to ra_18, then update local config to api2 (503) after a short delay.
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.assignments.v1","assignments":[{"resource_id":"res_api_01","assignment_revision":"ra_18"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if err := rt.UpdateResources([]Resource{{ID: "res_api_01", URL: api2.URL, HealthPath: "/healthz"}}); err != nil {
		t.Fatal(err)
	}
	nowUnix.Add(1)
	for {
		rep2 := readReport()
		if rep2.AssignmentRevision == "ra_18" && rep2.Status == "not_ready" {
			if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.result.v1","event_id":"` + rep2.EventID + `","outcome":"accepted"}` + "\n")); err != nil {
				t.Fatal(err)
			}
			break
		}
	}

	cancel()
	<-done
}
