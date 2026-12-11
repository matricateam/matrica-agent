package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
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
	if err := rt.UpdateResources([]Resource{{ID: "res_api_01", URL: api.URL, HealthPath: "/healthz/v2"}}); err != nil {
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

func TestReadinessV2TargetChangeWithDelayedConfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var api1Hits atomic.Int32
	api1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api1Hits.Add(1)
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

	// Update assignment to ra_18 BEFORE local config updates to api2.
	// Neither old-target probes nor ra_18 reports may occur until UpdateResources runs.
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.assignments.v1","assignments":[{"resource_id":"res_api_01","assignment_revision":"ra_18"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	hitsBeforeWait := api1Hits.Load()
	_ = ctrl.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if line, err := reader.ReadString('\n'); err == nil {
		t.Fatalf("unexpected report before local config updated for ra_18: %q", line)
	}
	if api1Hits.Load() != hitsBeforeWait {
		t.Fatalf("old target api1 was probed while ra_18 awaited local config: before=%d after=%d", hitsBeforeWait, api1Hits.Load())
	}
	// An unrelated UpdateResources call (res_api_01 still on api1) must NOT unlock ra_18.
	if err := rt.UpdateResources([]Resource{
		{ID: "res_api_01", URL: api1.URL, HealthPath: "/healthz"},
		{ID: "res_other", URL: api2.URL, HealthPath: "/healthz"},
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	_ = ctrl.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
	if line, err := reader.ReadString('\n'); err == nil {
		t.Fatalf("unexpected report after unrelated UpdateResources for ra_18: %q", line)
	}
	if api1Hits.Load() != hitsBeforeWait {
		t.Fatalf("old target api1 was probed after unrelated UpdateResources: before=%d after=%d", hitsBeforeWait, api1Hits.Load())
	}
	_ = ctrl.SetDeadline(deadline)

	if err := rt.UpdateResources([]Resource{{ID: "res_api_01", URL: api2.URL, HealthPath: "/healthz"}}); err != nil {
		t.Fatal(err)
	}
	nowUnix.Add(1)
	rep2 := readReport()
	if rep2.AssignmentRevision != "ra_18" || rep2.Status != "not_ready" {
		t.Fatalf("expected first report after config update to be ra_18 not_ready, got: %+v", rep2)
	}
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.result.v1","event_id":"` + rep2.EventID + `","outcome":"accepted"}` + "\n")); err != nil {
		t.Fatal(err)
	}

	cancel()
	<-done
}

func TestReadinessV2ProbeInterval(t *testing.T) {
	// Default intervals: v1 stays 5s, v2 defaults to 15s.
	rtDefault, err := NewWithConfig(Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got := rtDefault.effectiveProbeInterval(false); got != defaultProbeInterval {
		t.Fatalf("v1 default probe interval = %v, want %v", got, defaultProbeInterval)
	}
	if got := rtDefault.effectiveProbeInterval(true); got != 15*time.Second {
		t.Fatalf("v2 default probe interval = %v, want 15s", got)
	}

	// Verify actual periodic HTTP probe spacing in v2.
	var mu sync.Mutex
	var hitTimes []time.Time
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hitTimes = append(hitTimes, time.Now())
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer api.Close()

	const wantInterval = 70 * time.Millisecond
	rt, err := NewWithConfig(Config{
		Resources:     []Resource{{ID: "res_api_01", URL: api.URL, HealthPath: "/healthz"}},
		ProbeInterval: wantInterval,
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.readinessV2.Store(true)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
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
	if _, err := ctrl.Write([]byte{'M', 'T', 1, 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.assignments.v1","assignments":[{"resource_id":"res_api_01","assignment_revision":"ra_1"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(hitTimes)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(hitTimes) < 2 {
		t.Fatalf("expected at least 2 probes, got %d", len(hitTimes))
	}
	delta := hitTimes[1].Sub(hitTimes[0])
	if delta < wantInterval-15*time.Millisecond {
		t.Fatalf("probe interval too short: %v (want >= %v)", delta, wantInterval-15*time.Millisecond)
	}
}

func TestReadinessV2UnchangedResourceNotReprobedOnAssignmentUpdate(t *testing.T) {
	var mu sync.Mutex
	var api1Hits []time.Time
	var api2Hits atomic.Int32

	api1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		api1Hits = append(api1Hits, time.Now())
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer api1.Close()

	api2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api2Hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer api2.Close()

	const wantInterval = 120 * time.Millisecond
	rt, err := NewWithConfig(Config{
		Resources: []Resource{
			{ID: "res_api_01", URL: api1.URL, HealthPath: "/healthz"},
			{ID: "res_api_02", URL: api2.URL, HealthPath: "/healthz"},
		},
		ProbeInterval: wantInterval,
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.readinessV2.Store(true)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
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
	if _, err := ctrl.Write([]byte{'M', 'T', 1, 2}); err != nil {
		t.Fatal(err)
	}
	// Assign only res_api_01 initially.
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.assignments.v1","assignments":[{"resource_id":"res_api_01","assignment_revision":"ra_1"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}

	// Wait for first probe of res_api_01.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(api1Hits)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Add res_api_02 in a new assignment list while res_api_01 is unchanged.
	if _, err := ctrl.Write([]byte(`{"kind":"resource.readiness.assignments.v1","assignments":[{"resource_id":"res_api_01","assignment_revision":"ra_1"},{"resource_id":"res_api_02","assignment_revision":"ra_2"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}

	// Wait for res_api_02 to be probed and for res_api_01 to have its 2nd periodic probe.
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n1 := len(api1Hits)
		mu.Unlock()
		if api2Hits.Load() >= 1 && n1 >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	if api2Hits.Load() < 1 {
		t.Fatal("expected newly assigned res_api_02 to be probed")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(api1Hits) < 2 {
		t.Fatalf("expected at least 2 probes for res_api_01, got %d", len(api1Hits))
	}
	delta := api1Hits[1].Sub(api1Hits[0])
	if delta < wantInterval-20*time.Millisecond {
		t.Fatalf("unchanged res_api_01 was re-probed too early on assignment update: %v (want >= %v)", delta, wantInterval-20*time.Millisecond)
	}
}
