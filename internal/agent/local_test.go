package agent

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalApprovalLifecycle(t *testing.T) {
	var hits atomic.Int32
	var down atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			if down.Load() {
				w.WriteHeader(503)
			}
			return
		}
		if r.Header.Get("X-Matrica-Resource-Revision") != "" || r.Header.Get("X-Request-ID") != "request38" {
			t.Error("bad upstream headers")
		}
		hits.Add(1)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "local.json")
	var local LocalServices
	local.Configure("node", path, nil)
	rt, err := NewWithConfig(Config{Local: &local})
	if err != nil {
		t.Fatal(err)
	}
	ch := local.begin(rt)
	var snap readinessInbound
	if err := json.Unmarshal([]byte(`{"type":"resource.snapshot","tunnel_id":"first","scope":{"tenant_id":"tenant","workspace_id":"space","node_id":"node"},"sequence":1,"resources":{"api":{"revision":1,"state":"active","service":{"name":"سرویس","kind":"http"}}}}`), &snap); err != nil {
		t.Fatal(err)
	}
	apply := func(m readinessInbound) {
		t.Helper()
		if !local.receive(ch, m) {
			t.Fatal("invalid frame")
		}
	}
	check := func(rev string, ok bool) {
		t.Helper()
		req := httptest.NewRequest("GET", "http://gateway/test", nil)
		req.Header.Set("X-Matrica-Resource-Id", "api")
		req.Header.Set("X-Request-ID", "request38")
		if rev != "" {
			req.Header.Set("X-Matrica-Resource-Revision", rev)
		}
		w := httptest.NewRecorder()
		before := hits.Load()
		rt.serveHTTP(w, req)
		if (w.Code == 200) != ok || (hits.Load() > before) != ok {
			t.Fatalf("status=%d want success=%t", w.Code, ok)
		}
	}
	apply(snap)
	apply(snap)
	check("1", false)
	key := func() string {
		t.Helper()
		rs := local.Requests()
		if len(rs) != 1 {
			t.Fatal(len(rs))
		}
		return rs[0].Key
	}
	if local.Decide(key(), true) == nil {
		t.Fatal("untested approval")
	}
	down.Store(true)
	if local.Test(context.Background(), key(), server.URL, "/health") == nil {
		t.Fatal("unhealthy")
	}
	down.Store(false)
	old := key()
	if err := local.Test(context.Background(), old, server.URL, "/health"); err != nil {
		t.Fatal(err)
	}
	if local.Decide(old, true) == nil {
		t.Fatal("stale form")
	}
	if err := local.Decide(key(), true); err != nil {
		t.Fatal(err)
	}
	check("1", false)
	ack := func() readinessInbound {
		t.Helper()
		select {
		case d := <-ch:
			if !d.Approved || d.ID != "api" {
				t.Fatal("wrong approval")
			}
			return readinessInbound{TunnelID: d.Tunnel, EventID: d.Event, Outcome: "accepted", syncFields: syncFields{Scope: d.Scope, ResourceID: d.ID, Revision: d.Revision, State: "active"}}
		default:
			t.Fatal("missing confirmation")
			return readinessInbound{}
		}
	}
	first := ack()
	bad := first
	bad.Scope.Node = "other"
	apply(bad)
	check("1", false)
	apply(first)
	if rt.routes.Load().resources[0].displayURL != "" {
		t.Fatal("local address leaked")
	}
	check("", false)
	check("2", false)
	check("1", true)
	for _, offline := range []bool{false, true, false} {
		down.Store(offline)
		h, ok := rt.probeHTTP(context.Background(), context.Background(), rt.routes.Load().resources[0])
		if !ok || offline && h.Status != "not_ready" || !offline && h.Status != "ready" {
			t.Fatalf("health %v", h)
		}
	}
	local.end(ch)
	check("1", false)
	local.Configure("node", path, nil)
	ch = local.begin(rt)
	snap.TunnelID = "second"
	apply(snap)
	apply(first)
	check("1", false)
	second := ack()
	second.Outcome = "duplicate"
	apply(second)
	check("1", true)
	snap.Sequence++
	d := snap.Resources["api"]
	d.Revision++
	snap.Resources = map[string]desired{"api": d}
	apply(snap)
	apply(second)
	check("1", false)
	check("2", false)
	if err := local.Decide(key(), false); err != nil {
		t.Fatal(err)
	}
	if d := <-ch; d.Approved || d.Revision != 2 {
		t.Fatal("wrong rejection")
	}
	snap.Sequence++
	snap.Resources = map[string]desired{}
	apply(snap)
	check("2", false)
	if len(local.Requests()) != 0 {
		t.Fatal("removed service")
	}
}

func TestLocalControlStream(t *testing.T) {
	var local LocalServices
	local.Configure("device", filepath.Join(t.TempDir(), "bindings.json"), nil)
	rt, err := NewWithConfig(Config{Local: &local})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), syncTunnelKey{}, "stream"))
	defer cancel()
	p := &probes{runtime: rt, now: time.Now, assignCh: make(chan struct{}), changed: make(chan struct{})}
	client, gateway := net.Pipe()
	defer gateway.Close()
	gateway.SetDeadline(time.Now().Add(4 * time.Second))
	done := make(chan struct{})
	go func() { defer close(done); p.reportV2(ctx, client, nil, nil) }()
	frame := `{"type":"resource.snapshot","tunnel_id":"stream","scope":{"tenant_id":"tenant","workspace_id":"workspace","node_id":"device"},"sequence":1,"resources":{"api":{"revision":2,"state":"pending_local","service":{"name":"API","kind":"http"}}}}`
	if _, err = gateway.Write([]byte(frame + "\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(local.Requests()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	requests := local.Requests()
	if len(requests) != 1 {
		t.Fatal("missing request")
	}
	if err = local.Decide(requests[0].Key, false); err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err = json.NewDecoder(gateway).Decode(&wire); err != nil {
		t.Fatal(err)
	}
	if len(wire) != 7 || wire["type"] != "resource.confirm" || wire["approved"] != false || wire["resource_id"] != "api" || wire["revision"] != float64(2) || wire["tunnel_id"] != "stream" {
		t.Fatal("unexpected wire confirmation")
	}
	gateway.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream remained open")
	}
	if len(local.Requests()) != 0 {
		t.Fatal("stale request")
	}
}

func TestLocalTargetNormalizationSortingAndActiveView(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	var local LocalServices
	local.Configure("node_1", filepath.Join(t.TempDir(), "local.json"), nil)
	rt, err := NewWithConfig(Config{Local: &local})
	if err != nil {
		t.Fatal(err)
	}
	ch := local.begin(rt)
	defer local.end(ch)

	var snap readinessInbound
	if err := json.Unmarshal([]byte(`{"type":"resource.snapshot","tunnel_id":"tun_1","scope":{"tenant_id":"ten_1","workspace_id":"ws_1","node_id":"node_1"},"sequence":1,"resources":{"res_b":{"revision":1,"state":"pending_local","service":{"name":"سرویس دوم","kind":"http"}},"res_a":{"revision":1,"state":"pending_local","service":{"name":"سرویس اول","kind":"http"}}}}`), &snap); err != nil {
		t.Fatal(err)
	}
	if !local.receive(ch, snap) {
		t.Fatal("snapshot rejected")
	}
	reqs := local.Requests()
	if len(reqs) != 2 || reqs[0].ID != "res_a" || reqs[1].ID != "res_b" {
		t.Fatalf("unexpected request order: %+v", reqs)
	}
	if err := local.Test(context.Background(), reqs[0].Key, " "+server.URL+"/ ", " /health "); err != nil {
		t.Fatalf("normalized test failed: %v", err)
	}
	reqs = local.Requests()
	if reqs[0].Target.URL != server.URL || reqs[0].Target.HealthPath != "/health" || reqs[0].Host() != "127.0.0.1" || reqs[0].Port() == "" {
		t.Fatalf("unexpected normalized target: %+v host=%q port=%q", reqs[0].Target, reqs[0].Host(), reqs[0].Port())
	}
	if err := local.Decide(reqs[0].Key, true); err != nil {
		t.Fatal(err)
	}
	pending := local.Requests()
	if !pending[0].Pending {
		t.Fatal("expected pending flag while awaiting panel confirmation")
	}
	d := <-ch
	ack := readinessInbound{
		TunnelID: d.Tunnel, EventID: d.Event, Outcome: "accepted",
		syncFields: syncFields{Scope: d.Scope, ResourceID: d.ID, Revision: d.Revision, State: "active"},
	}
	if !local.receive(ch, ack) {
		t.Fatal("confirmation ack rejected")
	}
	active := local.Active()
	if len(active) != 1 || active[0].ID != "res_a" || active[0].Host() != "127.0.0.1" || active[0].Target.HealthPath != "/health" {
		t.Fatalf("unexpected active services: %+v", active)
	}
	if got := local.Requests(); len(got) != 1 || got[0].ID != "res_b" {
		t.Fatalf("expected only res_b pending, got %+v", got)
	}
}

func TestOptionalLocalHealthPath(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "GET" || r.RequestURI != "/" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	for _, path := range []string{"", "  "} {
		addr, normalized := normalizeLocalTarget(server.URL, path)
		if normalized != "" {
			t.Fatal("manual test must not enable periodic probes")
		}
		if err := testTarget(context.Background(), "http", addr, normalized); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"relative", "//invalid.example"} {
		if testTarget(context.Background(), "http", server.URL, path) == nil {
			t.Errorf("accepted %q", path)
		}
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("got %d requests, want 2", got)
	}
	if testTarget(context.Background(), "http", server.URL, "/missing") == nil {
		t.Fatal("accepted 404")
	}
}
