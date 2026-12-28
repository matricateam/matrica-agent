package main

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/matricateam/matrica-agent/internal/credstore"
	"github.com/matricateam/matrica-agent/internal/profile"
)

func TestGUIEnrollmentAndRequestIsolation(t *testing.T) {
	const token = "enr_gui_fixture"
	const secret = "dc_gui_fixture"
	now := time.Now().UTC()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Token string `json:"enrollment_token"`
		}
		if r.URL.Path != "/agent/v1/enrollments/join" || json.NewDecoder(r.Body).Decode(&request) != nil || request.Token != token {
			t.Error("unexpected enrollment request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"node_id":"node_gui","credential_id":"cred_gui","credential_secret":%q,"issued_at":%q,"expires_at":%q}`,
			secret, now.Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gui := &agentGUI{
		ctx: ctx, runner: run, now: time.Now, store: &credstore.Store{Dir: t.TempDir()},
		host: "127.0.0.1:8080", path: "/test-key/",
	}
	form := url.Values{"control": {server.URL}, "token": {token}, "action": {"enroll"}}
	post := func(host, path, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://"+host+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		gui.ServeHTTP(w, r)
		return w
	}
	localOrigin := "http://" + gui.host
	pageResponse := httptest.NewRecorder()
	gui.ServeHTTP(pageResponse, httptest.NewRequest(http.MethodGet, localOrigin+gui.path, nil))
	if got := pageResponse.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("form page referrer policy = %q, want same-origin", got)
	}
	if got := post(gui.host, gui.path, "https://other.example").Code; got != http.StatusForbidden {
		t.Fatalf("cross-origin response = %d", got)
	}
	if got := post(gui.host, gui.path, "null").Code; got != http.StatusForbidden {
		t.Fatalf("null origin response = %d", got)
	}
	if got := post("other.example", gui.path, localOrigin).Code; got != http.StatusNotFound {
		t.Fatalf("foreign Host response = %d", got)
	}
	if got := post(gui.host, "/", localOrigin).Code; got != http.StatusNotFound {
		t.Fatalf("wrong path response = %d", got)
	}
	response := post(gui.host, gui.path, localOrigin)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != gui.path {
		t.Fatalf("enrollment form response = %d, redirect = %q", response.Code, response.Header().Get("Location"))
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		gui.mu.Lock()
		busy := gui.operation != ""
		gui.mu.Unlock()
		if !busy || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	w := httptest.NewRecorder()
	gui.ServeHTTP(w, httptest.NewRequest(http.MethodGet, localOrigin+gui.path, nil))
	page := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(page, "<code>node_gui</code>") {
		t.Fatal("local page did not show the enrolled node")
	}
	if strings.Contains(page, token) || strings.Contains(page, secret) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("local page could expose or cache credentials")
	}
}

func TestGUITunnelStartAndStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	expires := time.Now().Add(time.Hour)
	store := &credstore.Store{Dir: t.TempDir()}
	if err := store.Save(credstore.Record{
		NodeID: "node_gui", CredentialID: "cred_gui", Secret: "dc_gui_fixture",
		IssuedAt: time.Now(), ExpiresAt: expires,
	}); err != nil {
		t.Fatal(err)
	}
	connected := make(chan struct{}, 1)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Header.Get("Authorization") != "Bearer dc_gui_fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Matrica-Session-Expires-At", expires.UTC().Format(time.RFC3339))
		socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer socket.CloseNow()
		connected <- struct{}{}
		_, _ = io.Copy(io.Discard, websocket.NetConn(ctx, socket, websocket.MessageBinary))
	}))
	defer gateway.Close()
	cert := filepath.Join(store.Dir, "gateway.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MATRICA_GATEWAY_CA_FILE", cert)
	t.Setenv("MATRICA_OTLP_URL", "")
	gui := &agentGUI{ctx: ctx, runner: run, now: time.Now, store: store, host: "127.0.0.1:8080", path: "/test-key/"}
	action := func(name string) {
		form := url.Values{"action": {name}, "gateway": {gateway.URL}}
		origin := "http://" + gui.host
		r := httptest.NewRequest(http.MethodPost, origin+gui.path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		gui.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("%s response = %d", name, w.Code)
		}
	}
	action("start")
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("GUI did not establish the tunnel")
	}
	action("stop")
	for {
		gui.mu.Lock()
		stopped := gui.operation == "" && gui.stop == nil
		gui.mu.Unlock()
		if stopped {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("GUI did not stop the tunnel")
		case <-time.After(10 * time.Millisecond):
		}
	}
	record, err := store.Load()
	if err != nil || record.NodeID != "node_gui" {
		t.Fatalf("stop did not preserve the node: %v", err)
	}
}

func TestBrowserGUIWaitsForOperationOnExit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started, cleaning, cleaned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	finishCleanup := sync.OnceFunc(func() { close(release) })
	defer finishCleanup()
	runner := func(ctx context.Context, _ []string, _ io.Reader, _, _ io.Writer, _ func() time.Time) int {
		close(started)
		<-ctx.Done()
		close(cleaning)
		<-release
		close(cleaned)
		return 0
	}
	out, address := io.Pipe()
	defer out.Close()
	defer address.Close()
	exited := make(chan bool, 1)
	args := []string{"--no-browser", "--config-dir", t.TempDir()}
	go func() {
		defer address.Close()
		code := runBrowserGUI(ctx, args, address, io.Discard, time.Now, runner)
		select {
		case <-cleaned:
			exited <- code == 0
		default:
			exited <- false
		}
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	page := strings.TrimSpace(line)
	target, err := url.Parse(page)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"action": {"start"}, "gateway": {"https://example.test"}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, page, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", target.Scheme+"://"+target.Host)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("Start response = %d", response.StatusCode)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("operation did not start")
	}
	cancel()
	select {
	case <-cleaning:
	case <-time.After(time.Second):
		t.Fatal("operation was not canceled")
	}
	select {
	case <-exited:
		t.Fatal("browser GUI exited before operation cleanup finished")
	case <-time.After(100 * time.Millisecond):
	}
	finishCleanup()
	select {
	case ok := <-exited:
		if !ok {
			t.Fatal("expected browser GUI to exit successfully after cleanup")
		}
	case <-time.After(time.Second):
		t.Fatal("browser GUI did not exit after cleanup")
	}
}

func TestGUIResetClearsStoredCredential(t *testing.T) {
	store := &credstore.Store{Dir: t.TempDir()}
	if err := store.Save(credstore.Record{
		NodeID: "node_old", CredentialID: "cred_old", Secret: "dc_old",
		IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	gui := &agentGUI{ctx: context.Background(), runner: run, now: time.Now, store: store, host: "127.0.0.1:8080", path: "/test-key/"}
	if view := gui.view(); view.Node != "node_old" {
		t.Fatalf("expected stored node before reset, got %q", view.Node)
	}
	if !gui.apply("reset", guiSettings{}, "", "", nil) {
		t.Fatal("reset action was rejected")
	}
	if _, err := store.Load(); err != credstore.ErrNotFound {
		t.Fatalf("expected ErrNotFound after reset, got %v", err)
	}
	if view := gui.view(); view.Node != "" || view.Credential != "ثبت نشده" {
		t.Fatalf("unexpected view after reset: %+v", view)
	}
}

func TestGUIExitCancelsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gui := &agentGUI{ctx: ctx, runner: run, now: time.Now, store: &credstore.Store{Dir: t.TempDir()}, host: "127.0.0.1:8080", path: "/test-key/", exit: cancel}
	if !gui.apply("exit", guiSettings{}, "", "", nil) {
		t.Fatal("exit action was rejected")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("exit action did not cancel GUI context")
	}
}

func TestGUITokenSanitizationAndValidation(t *testing.T) {
	const cleanToken = "rec_gui_fixture-01"
	const dirtyToken = "\u2066\u200e rec_gui_fixture-01 \u200f\u2069"
	now := time.Now().UTC()
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Token string `json:"recovery_token"`
		}
		if r.URL.Path != "/agent/v1/recovery" || json.NewDecoder(r.Body).Decode(&request) != nil || request.Token != cleanToken {
			t.Errorf("unexpected recovery request on %q", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"node_id":"node_gui","credential_id":"cred_new","credential_secret":"dc_new","issued_at":%q,"expires_at":%q}`,
			now.Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	}))
	defer server.Close()

	catalog, err := profile.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := catalog.Create("Recovery", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Store.Save(credstore.Record{
		NodeID: "node_gui", CredentialID: "cred_old", Secret: "dc_old",
		IssuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	gui := &agentGUI{ctx: context.Background(), runner: run, now: time.Now, catalog: &catalog}
	gui.setProfile(p)

	// A mismatched token must neither reach Control Plane nor save the form settings.
	gui.apply("recover", guiSettings{Control: server.URL}, "enr_wrong_prefix", "", &p.ID)
	if calls != 0 || !strings.Contains(gui.view().Message, "rec_") {
		t.Fatalf("expected local rejection for wrong prefix, calls=%d message=%q", calls, gui.view().Message)
	}
	gui.apply("enroll", guiSettings{Control: server.URL}, "rec_wrong_prefix", "", &p.ID)
	if calls != 0 || !strings.Contains(gui.view().Message, "enr_") {
		t.Fatalf("expected local rejection for enroll wrong prefix, calls=%d message=%q", calls, gui.view().Message)
	}

	saved, err := catalog.Resolve(p.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Control != "" {
		t.Fatal("invalid tokens changed the stored profile settings")
	}

	gui.apply("recover", guiSettings{Control: server.URL}, dirtyToken, "", &p.ID)
	if done := gui.pending(); done != nil {
		<-done
	}
	if calls != 1 {
		t.Fatalf("expected 1 recovery request, got %d (message=%q)", calls, gui.view().Message)
	}
	rec, err := p.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if rec.NodeID != "node_gui" || rec.CredentialID != "cred_new" {
		t.Fatal("recovery did not update the selected profile credential")
	}
}

func TestGUILocalServicePersianDisplayRetryApproveAndReject(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var targetHealthy sync.Mutex
	healthy := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHealthy.Lock()
		ok := healthy
		targetHealthy.Unlock()
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	expires := time.Now().Add(time.Hour)
	catalog, err := profile.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := catalog.Create("Service confirmation", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Store.Save(credstore.Record{
		NodeID: "node_gui_sync", CredentialID: "cred_gui_sync", Secret: "dc_gui_sync_fixture",
		IssuedAt: time.Now(), ExpiresAt: expires,
	}); err != nil {
		t.Fatal(err)
	}

	confirmations := make(chan map[string]any, 4)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("X-Matrica-Session-Expires-At", expires.UTC().Format(time.RFC3339))
		w.Header().Set("X-Matrica-Tunnel-Id", "tun_gui_1")
		w.Header().Set("X-Matrica-Capabilities", "resource.readiness.v1;max_assignment_frame_bytes=65536, client-sync.v2")
		socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer socket.CloseNow()
		mux, err := yamux.Client(websocket.NetConn(ctx, socket, websocket.MessageBinary), yamux.DefaultConfig())
		if err != nil {
			t.Error(err)
			return
		}
		defer mux.Close()
		stream, err := mux.Open()
		if err != nil {
			t.Error(err)
			return
		}
		defer stream.Close()
		if _, err := stream.Write([]byte{'M', 'T', 1, 2}); err != nil {
			t.Error(err)
			return
		}
		snap := `{"type":"resource.snapshot","tunnel_id":"tun_gui_1","scope":{"tenant_id":"ten_gui","workspace_id":"ws_gui","node_id":"node_gui_sync"},"sequence":1,"resources":{"res_approve":{"revision":1,"state":"pending_local","service":{"name":"سرویس سفارش‌ها","kind":"http"}},"res_reject":{"revision":1,"state":"pending_local","service":{"name":"سرویس گزارش","kind":"http"}}}}`
		if _, err := stream.Write([]byte(snap + "\n")); err != nil {
			t.Error(err)
			return
		}
		scanner := bufio.NewScanner(stream)
		for scanner.Scan() {
			var msg map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
				continue
			}
			if msg["type"] != "resource.confirm" {
				continue
			}
			confirmations <- msg
			state := "rejected"
			if approved, _ := msg["approved"].(bool); approved {
				state = "active"
			}
			ack, _ := json.Marshal(map[string]any{
				"outcome":     "accepted",
				"scope":       msg["scope"],
				"event_id":    msg["event_id"],
				"tunnel_id":   msg["tunnel_id"],
				"resource_id": msg["resource_id"],
				"revision":    msg["revision"],
				"state":       state,
			})
			_, _ = stream.Write(append(ack, '\n'))
		}
	}))
	defer gateway.Close()

	cert := filepath.Join(p.Store.Dir, "gateway.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MATRICA_GATEWAY_CA_FILE", cert)
	t.Setenv("MATRICA_OTLP_URL", "")

	gui := &agentGUI{ctx: ctx, runner: run, now: time.Now, catalog: &catalog, host: "127.0.0.1:8080", path: "/test-key/"}
	gui.setProfile(p)
	origin := "http://" + gui.host
	postForm := func(values url.Values) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, origin+gui.path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		gui.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("POST response = %d, body=%s", w.Code, w.Body.String())
		}
	}
	getPage := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		gui.ServeHTTP(w, httptest.NewRequest(http.MethodGet, origin+gui.path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET response = %d", w.Code)
		}
		return w.Body.String()
	}

	postForm(url.Values{"action": {"start"}, "current_profile": {p.ID}, "gateway": {gateway.URL}})
	defer func() {
		postForm(url.Values{"action": {"stop"}, "current_profile": {p.ID}})
		if done := gui.pending(); done != nil {
			<-done
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for len(gui.services.Requests()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	reqs := gui.services.Requests()
	if len(reqs) != 2 || reqs[0].ID != "res_approve" || reqs[1].ID != "res_reject" {
		t.Fatalf("unexpected pending requests: %+v", reqs)
	}

	page := getPage()
	for _, want := range []string{"<bdi>سرویس سفارش‌ها</bdi>", "<code>res_approve</code>", "<code>http</code>", "<bdi>سرویس گزارش</bdi>"} {
		if !strings.Contains(page, want) {
			t.Fatalf("page missing %q", want)
		}
	}

	// Failed test shows error reason.
	postForm(url.Values{"request": {reqs[0].Key}, "decision": {"test"}, "address": {target.URL}, "health": {"/health"}})
	page = getPage()
	if !strings.Contains(page, "پاسخ سلامت HTTP 503") {
		t.Fatalf("expected health error message in page")
	}

	// Fix service and retry: stale error clears and host/port/health path display cleanly.
	targetHealthy.Lock()
	healthy = true
	targetHealthy.Unlock()
	reqs = gui.services.Requests()
	postForm(url.Values{"request": {reqs[0].Key}, "decision": {"test"}, "address": {target.URL}, "health": {"/health"}})
	page = getPage()
	if strings.Contains(page, "پاسخ سلامت HTTP 503") {
		t.Fatalf("stale error message remained after successful retry")
	}
	for _, want := range []string{"آزمون موفق بود", "<code>127.0.0.1</code>", "<code>/health</code>", "تأیید همین مقصد"} {
		if !strings.Contains(page, want) {
			t.Fatalf("page missing %q after successful test", want)
		}
	}

	// Approve res_approve and reject res_reject.
	reqs = gui.services.Requests()
	postForm(url.Values{"request": {reqs[0].Key}, "decision": {"approve"}})
	postForm(url.Values{"request": {reqs[1].Key}, "decision": {"reject"}})
	for range 2 {
		select {
		case <-confirmations:
		case <-ctx.Done():
			t.Fatal("timed out waiting for confirmations")
		}
	}

	deadline = time.Now().Add(3 * time.Second)
	for (len(gui.services.Active()) != 1 || len(gui.services.Requests()) != 0) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	page = getPage()
	if !strings.Contains(page, "سرویس‌های تأییدشدهٔ این نشست") || !strings.Contains(page, "تأییدشده و فعال") {
		t.Fatalf("page did not show active approved service")
	}
	if strings.Contains(page, "res_reject") {
		t.Fatalf("rejected service should not remain on page")
	}
	state, err := os.ReadFile(filepath.Join(p.Store.Dir, "local-services.json"))
	if err != nil {
		t.Fatal(err)
	}
	var bindings map[string]json.RawMessage
	if err := json.Unmarshal(state, &bindings); err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings["res_approve"] == nil {
		t.Fatal("the selected profile did not save only the approved service")
	}
}
