package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/matricateam/matrica-agent/internal/agent"
	"github.com/matricateam/matrica-agent/internal/credstore"
	"github.com/matricateam/matrica-agent/internal/profile"
)

func TestSecondGUILaunchActivatesFirst(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()

	activated := make(chan string, 1)
	out1, w1 := io.Pipe()
	defer out1.Close()
	defer w1.Close()
	guiCtx, stopFirst := context.WithCancel(ctx)
	firstDone := make(chan int, 1)
	go func() {
		defer w1.Close()
		firstDone <- runBrowserGUIWithActivate(guiCtx, []string{"--no-browser", "--no-tray", "--config-dir", dir}, w1, io.Discard, time.Now, run, func(u string) {
			select {
			case activated <- u:
			default:
			}
		})
	}()

	firstURL, err := bufio.NewReader(out1).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	firstURL = strings.TrimSpace(firstURL)
	if !strings.HasPrefix(firstURL, "http://127.0.0.1:") {
		t.Fatalf("unexpected first GUI URL: %q", firstURL)
	}

	var out2, err2 bytes.Buffer
	code := runBrowserGUIWithActivate(ctx, []string{"--no-browser", "--no-tray", "--config-dir", dir}, &out2, &err2, time.Now, run, nil)
	if code != 0 {
		t.Fatalf("second GUI launch returned %d: %s", code, err2.String())
	}
	if _, ok := parseLocalGUIURL(out2.String()); ok {
		t.Fatalf("second GUI output must not parse as a local GUI URL: %q", out2.String())
	}
	if got, ok := parseLocalGUIURL(firstURL + "\n"); !ok || got != firstURL {
		t.Fatalf("parseLocalGUIURL(%q) = (%q, %v), want (%q, true)", firstURL, got, ok, firstURL)
	}
	select {
	case gotURL := <-activated:
		if gotURL != firstURL {
			t.Fatalf("activated URL = %q, want %q", gotURL, firstURL)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("second GUI launch did not activate first instance")
	}

	stopFirst()
	if code := <-firstDone; code != 0 {
		t.Fatalf("first GUI exited with %d", code)
	}

	// After clean exit, a fresh instance acquires ownership again.
	release, wasActivated, err := acquireGUIInstance(dir, nil)
	if err != nil || wasActivated {
		t.Fatalf("expected fresh GUI ownership after exit, activated=%v err=%v", wasActivated, err)
	}
	release()
}

func TestSharedIdentityLockPreventsDuplicateAndReleasesOnCrash(t *testing.T) {
	if os.Getenv("MATRICA_TEST_LOCK_HOLDER") == "1" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		unlock, err := acquireIdentityLock(args[0], args[1], args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer unlock()
		writeRuntimeStatus(args[1], agent.TunnelStatus{
			Phase:         agent.PhaseConnected,
			TunnelID:      "tun_crashed",
			LastSuccessAt: func() *time.Time { now := time.Now().UTC(); return &now }(),
		})
		fmt.Println("LOCKED")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}

	dir := t.TempDir()
	catalog, err := profile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := catalog.Create("Primary", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := catalog.Create("DuplicateIdentity", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	const sharedNode = "node_same_identity"

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestSharedIdentityLockPreventsDuplicateAndReleasesOnCrash$", "--", catalog.Dir, p1.Store.Dir, sharedNode)
	cmd.Env = append(os.Environ(), "MATRICA_TEST_LOCK_HOLDER=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "LOCKED" {
		t.Fatalf("child did not acquire lock: line=%q err=%v", line, err)
	}

	// Same profile lock fails busy.
	if _, err := acquireIdentityLock(catalog.Dir, p1.Store.Dir, sharedNode); err != errIdentityBusy {
		t.Fatalf("same profile lock err = %v, want errIdentityBusy", err)
	}
	// Different profile holding the same node_id ALSO fails busy.
	if _, err := acquireIdentityLock(catalog.Dir, p2.Store.Dir, sharedNode); err != errIdentityBusy {
		t.Fatalf("same node_id across profiles err = %v, want errIdentityBusy", err)
	}
	// Live status reports connected while process holds OS lock.
	if st, ok := readRuntimeStatus(catalog.Dir, p1.Store.Dir, sharedNode); !ok || st.Phase != agent.PhaseConnected {
		t.Fatalf("expected live connected status while lock held, got ok=%v st=%+v", ok, st)
	}

	// Hard-kill child process (crash simulation): OS must release lock immediately.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	// After crash, runtime status must NOT falsely report connected, while preserving last_success_at.
	stAfterCrash, ok := readRuntimeStatus(catalog.Dir, p1.Store.Dir, sharedNode)
	if !ok || stAfterCrash.Phase != agent.PhaseStopped || stAfterCrash.LastSuccessAt == nil {
		t.Fatalf("expected crash-safe stopped status preserving last_success_at, got ok=%v st=%+v", ok, stAfterCrash)
	}

	unlock, err := acquireIdentityLock(catalog.Dir, p1.Store.Dir, sharedNode)
	if err != nil {
		t.Fatalf("lock was not released after crash: %v", err)
	}
	unlock()
}

func TestGUIConcurrentTwoNodesIsolationRecoverAndCLILock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dir := t.TempDir()
	catalog, err := profile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pA, err := catalog.Create("Node A", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	pB, err := catalog.Create("Node B", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	expires := now.Add(time.Hour)
	if err := pA.Store.Save(credstore.Record{
		NodeID: "node_alpha", CredentialID: "cred_alpha_1", Secret: "dc_alpha_secret_1",
		IssuedAt: now, ExpiresAt: expires,
	}); err != nil {
		t.Fatal(err)
	}
	if err := pB.Store.Save(credstore.Record{
		NodeID: "node_beta", CredentialID: "cred_beta_1", Secret: "dc_beta_secret_1",
		IssuedAt: now, ExpiresAt: expires,
	}); err != nil {
		t.Fatal(err)
	}

	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok-from-beta")
	}))
	defer upstreamB.Close()
	resFileB := filepath.Join(pB.Store.Dir, "resources.json")
	if err := os.WriteFile(resFileB, []byte(fmt.Sprintf(`[{"id":"res_beta","url":%q,"health_path":"/health"}]`, upstreamB.URL)), 0o600); err != nil {
		t.Fatal(err)
	}

	// Mock Control Plane for recovering Node A while Node B remains connected.
	controlServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/v1/recovery" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"node_id":"node_alpha","credential_id":"cred_alpha_2","credential_secret":"dc_alpha_secret_2","issued_at":%q,"expires_at":%q}`,
			now.Format(time.RFC3339), expires.Format(time.RFC3339))
	}))
	defer controlServer.Close()

	var (
		mu             sync.Mutex
		muxB           *yamux.Session
		socketA        *websocket.Conn
		bDisconnects   atomic.Int32
		alphaConnected = make(chan string, 4)
		betaConnected  = make(chan struct{}, 2)
		revokeAlpha    atomic.Bool
	)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		credID := r.Header.Get("X-Matrica-Credential-Id")
		switch credID {
		case "cred_alpha_1", "cred_alpha_2":
			if revokeAlpha.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("X-Matrica-Session-Expires-At", expires.UTC().Format(time.RFC3339))
			w.Header().Set("X-Matrica-Tunnel-Id", "tun_"+credID)
			socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
			if err != nil {
				return
			}
			defer socket.CloseNow()
			mu.Lock()
			socketA = socket
			mu.Unlock()
			alphaConnected <- credID
			_, _ = io.Copy(io.Discard, websocket.NetConn(ctx, socket, websocket.MessageBinary))
		case "cred_beta_1":
			w.Header().Set("X-Matrica-Session-Expires-At", expires.UTC().Format(time.RFC3339))
			w.Header().Set("X-Matrica-Tunnel-Id", "tun_beta_1")
			socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
			if err != nil {
				return
			}
			defer func() {
				bDisconnects.Add(1)
				socket.CloseNow()
			}()
			mux, err := yamux.Client(websocket.NetConn(ctx, socket, websocket.MessageBinary), yamux.DefaultConfig())
			if err != nil {
				return
			}
			defer mux.Close()
			mu.Lock()
			muxB = mux
			mu.Unlock()
			betaConnected <- struct{}{}
			<-mux.CloseChan()
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer gateway.Close()

	cert := filepath.Join(dir, "gateway.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MATRICA_GATEWAY_CA_FILE", cert)
	t.Setenv("MATRICA_OTLP_URL", "")

	gui := &agentGUI{ctx: ctx, runner: run, now: time.Now, catalog: &catalog, host: "127.0.0.1:8080", path: "/multi/"}
	gui.setProfile(pA)
	origin := "http://" + gui.host
	postForm := func(values url.Values) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, origin+gui.path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		gui.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("POST %v -> %d (%s)", values, w.Code, w.Body.String())
		}
	}
	getPage := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		gui.ServeHTTP(w, httptest.NewRequest(http.MethodGet, origin+gui.path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET -> %d", w.Code)
		}
		return w.Body.String()
	}
	probeBetaTraffic := func() {
		t.Helper()
		mu.Lock()
		m := muxB
		mu.Unlock()
		if m == nil {
			t.Fatal("Beta yamux session missing")
		}
		stream, err := m.Open()
		if err != nil {
			t.Fatalf("Beta tunnel stream failed: %v", err)
		}
		defer stream.Close()
		if _, err := stream.Write([]byte{'M', 'T', 1, 1}); err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodGet, "http://beta.local/check", nil)
		req.Header.Set("X-Matrica-Resource-Id", "res_beta")
		if err := req.Write(stream); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(stream), req)
		if err != nil {
			t.Fatalf("Beta HTTP response failed: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || string(body) != "ok-from-beta" {
			t.Fatalf("unexpected Beta response: %d %q", resp.StatusCode, string(body))
		}
	}

	// 1. Start Node A.
	postForm(url.Values{"action": {"start"}, "current_profile": {pA.ID}, "gateway": {gateway.URL}})
	select {
	case got := <-alphaConnected:
		if got != "cred_alpha_1" {
			t.Fatalf("unexpected alpha credential: %s", got)
		}
	case <-ctx.Done():
		t.Fatal("Node A did not connect")
	}

	// 2. While Node A is running, switch to Node B and start Node B concurrently.
	postForm(url.Values{"action": {"select-profile"}, "current_profile": {pA.ID}, "profile": {pB.ID}})
	if gui.view().ProfileID != pB.ID {
		t.Fatal("GUI blocked profile switch while Node A was running")
	}
	postForm(url.Values{"action": {"start"}, "current_profile": {pB.ID}, "gateway": {gateway.URL}, "resources": {resFileB}})
	select {
	case <-betaConnected:
	case <-ctx.Done():
		t.Fatal("Node B did not connect concurrently with Node A")
	}

	// Wait until client-side status tracker records confirmed connection for both nodes.
	waitPhase := func(id string, want agent.TunnelPhase) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for gui.statusFor(id).Phase != want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := gui.statusFor(id).Phase; got != want {
			t.Fatalf("profile %s phase = %s, want %s", id, got, want)
		}
	}
	waitPhase(pA.ID, agent.PhaseConnected)
	waitPhase(pB.ID, agent.PhaseConnected)

	// Verify CLI `status --json` reports live tunnel diagnostics without secrets.
	var statusPayload struct {
		Profiles []profileView `json:"profiles"`
	}
	var lastStatusJSON string
	deadlineStatus := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadlineStatus) {
		var statusOut, statusErr bytes.Buffer
		if code := run(ctx, []string{"status", "--json", "--config-dir", dir, "--profile", pB.ID}, strings.NewReader(""), &statusOut, &statusErr, time.Now); code != 0 {
			t.Fatalf("status --json failed (%d): %s", code, statusErr.String())
		}
		lastStatusJSON = statusOut.String()
		if strings.Contains(lastStatusJSON, "dc_beta_secret_1") {
			t.Fatal("status --json leaked credential secret")
		}
		if err := json.Unmarshal(statusOut.Bytes(), &statusPayload); err == nil && len(statusPayload.Profiles) == 1 && statusPayload.Profiles[0].Tunnel != nil && statusPayload.Profiles[0].Tunnel.Phase == agent.PhaseConnected {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(statusPayload.Profiles) != 1 || statusPayload.Profiles[0].Tunnel == nil || statusPayload.Profiles[0].Tunnel.Phase != agent.PhaseConnected {
		t.Fatalf("status --json did not report live connected tunnel: %s", lastStatusJSON)
	}

	// Verify CLI cannot start a duplicate tunnel for Node B while GUI holds its lock,
	// and that the rejected CLI attempt does NOT overwrite Node B's live runtime status.
	var cliOut, cliErr bytes.Buffer
	cliCode := run(ctx, []string{"run", "--config-dir", dir, "--profile", pB.ID, "--gateway", gateway.URL}, strings.NewReader(""), &cliOut, &cliErr, time.Now)
	if cliCode == 0 || !strings.Contains(cliErr.String(), "در حال اجراست") {
		t.Fatalf("CLI duplicate run should fail with busy error, code=%d stderr=%q", cliCode, cliErr.String())
	}
	var afterDupOut bytes.Buffer
	if code := run(ctx, []string{"status", "--json", "--config-dir", dir, "--profile", pB.ID}, strings.NewReader(""), &afterDupOut, io.Discard, time.Now); code != 0 {
		t.Fatalf("status --json after duplicate CLI failed: %d", code)
	}
	var afterDup struct {
		Profiles []profileView `json:"profiles"`
	}
	if err := json.Unmarshal(afterDupOut.Bytes(), &afterDup); err != nil || len(afterDup.Profiles) != 1 || afterDup.Profiles[0].Tunnel == nil || afterDup.Profiles[0].Tunnel.Phase != agent.PhaseConnected {
		t.Fatalf("rejected duplicate CLI overwrote live status: %s", afterDupOut.String())
	}

	// Verify GUI HTML renders both profiles connected and zero secrets.
	view := gui.view()
	if view.ActiveCount != 2 {
		t.Fatalf("expected 2 active connections, got %d", view.ActiveCount)
	}
	page := getPage()
	for _, want := range []string{"dir=\"rtl\"", "Estedad", "node_alpha", "node_beta", "تونل تأیید شد", "گزارش تشخیصی"} {
		if !strings.Contains(page, want) {
			t.Fatalf("GUI page missing %q", want)
		}
	}
	for _, secret := range []string{"dc_alpha_secret_1", "dc_beta_secret_1"} {
		if strings.Contains(page, secret) {
			t.Fatalf("GUI page leaked secret %q", secret)
		}
	}

	// 3. Switch back to Node A, stop Node A, verify Node B stays connected and serves traffic.
	postForm(url.Values{"action": {"select-profile"}, "current_profile": {pB.ID}, "profile": {pA.ID}})
	postForm(url.Values{"action": {"stop"}, "current_profile": {pA.ID}})
	deadline := time.Now().Add(3 * time.Second)
	for gui.view().Operation != "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if gui.statusFor(pA.ID).Phase != agent.PhaseStopped {
		t.Fatalf("Node A did not stop: %+v", gui.statusFor(pA.ID))
	}
	if gui.statusFor(pB.ID).Phase != agent.PhaseConnected || bDisconnects.Load() != 0 {
		t.Fatalf("stopping Node A affected Node B: status=%+v disconnects=%d", gui.statusFor(pB.ID), bDisconnects.Load())
	}
	probeBetaTraffic()

	// 4. Recover Node A while Node B remains connected, then reconnect Node A with new credential.
	postForm(url.Values{"action": {"recover"}, "current_profile": {pA.ID}, "control": {controlServer.URL}, "token": {"rec_alpha_recovery"}})
	deadline = time.Now().Add(5 * time.Second)
	for gui.view().Operation != "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	recA, err := pA.Store.Load()
	if err != nil || recA.CredentialID != "cred_alpha_2" {
		t.Fatalf("Node A recovery failed: rec=%+v err=%v", recA, err)
	}
	if bDisconnects.Load() != 0 {
		t.Fatal("recovering Node A disconnected Node B")
	}

	// Reconnect Node A with cred_alpha_2, then revoke it (4401) and verify Node B is still untouched.
	postForm(url.Values{"action": {"start"}, "current_profile": {pA.ID}, "gateway": {gateway.URL}})
	select {
	case got := <-alphaConnected:
		if got != "cred_alpha_2" {
			t.Fatalf("expected cred_alpha_2 after recovery, got %s", got)
		}
	case <-ctx.Done():
		t.Fatal("Node A did not reconnect after recovery")
	}
	mu.Lock()
	sA := socketA
	mu.Unlock()
	revokeAlpha.Store(true)
	_ = sA.Close(4401, "credential_revoked")

	deadline = time.Now().Add(5 * time.Second)
	for (gui.statusFor(pA.ID).Phase != agent.PhaseCredentialRevoked || gui.view().Operation != "") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if gui.statusFor(pA.ID).Phase != agent.PhaseCredentialRevoked || gui.view().Operation != "" {
		t.Fatalf("expected Node A credential_revoked and idle, phase=%+v op=%q", gui.statusFor(pA.ID), gui.view().Operation)
	}
	if gui.statusFor(pB.ID).Phase != agent.PhaseConnected || bDisconnects.Load() != 0 {
		t.Fatalf("revocation error on Node A affected Node B: status=%+v disconnects=%d", gui.statusFor(pB.ID), bDisconnects.Load())
	}
	probeBetaTraffic()

	// 5. Recover Node A AFTER credential revocation and verify status & diagnostics
	// clear immediately BEFORE reconnecting (no stale credential_revoked error or file).
	revokeAlpha.Store(false)
	postForm(url.Values{"action": {"recover"}, "current_profile": {pA.ID}, "control": {controlServer.URL}, "token": {"rec_alpha_recovery_2"}})
	deadline = time.Now().Add(5 * time.Second)
	for gui.view().Operation != "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	afterRecoverView := gui.view()
	if !strings.Contains(afterRecoverView.Message, "بازیابی شد") {
		t.Fatalf("expected Node A recover success message, got %q", afterRecoverView.Message)
	}
	if gui.statusFor(pA.ID).Phase != agent.PhaseStopped || gui.statusFor(pA.ID).ErrorCode != "" || gui.statusFor(pA.ID).ErrorMessage != "" {
		t.Fatalf("Node A tracker kept stale error after recover: %+v", gui.statusFor(pA.ID))
	}
	if afterRecoverView.TunnelStatus.Phase != agent.PhaseStopped || afterRecoverView.TunnelStatus.ErrorCode != "" || afterRecoverView.TunnelStatus.ErrorMessage != "" {
		t.Fatalf("Node A view kept stale error after recover: %+v", afterRecoverView.TunnelStatus)
	}
	if strings.Contains(afterRecoverView.DiagnosticReport, "credential_revoked") || strings.Contains(afterRecoverView.DiagnosticReport, "error_code:") {
		t.Fatalf("DiagnosticReport kept stale error after recover:\n%s", afterRecoverView.DiagnosticReport)
	}
	if _, err := os.Stat(filepath.Join(pA.Store.Dir, runtimeStatusFile)); !os.IsNotExist(err) {
		t.Fatalf("expected runtime-status.json removed after recover, stat err=%v", err)
	}
	for _, s := range afterRecoverView.ProfileSummaries {
		if s.ID == pA.ID && (s.TunnelStatus.Phase != agent.PhaseStopped || s.TunnelStatus.ErrorCode != "") {
			t.Fatalf("profile summary kept stale error after recover: %+v", s)
		}
	}
	if bDisconnects.Load() != 0 {
		t.Fatal("recovering Node A after revocation disconnected Node B")
	}

	// 6. Clean exit stops Node B.
	postForm(url.Values{"action": {"exit"}, "current_profile": {pA.ID}})
	gui.waitAll()
	if gui.statusFor(pB.ID).Phase != agent.PhaseStopped {
		t.Fatalf("exit did not stop Node B: %+v", gui.statusFor(pB.ID))
	}
}

func TestCLIToGUIBusyShowsLiveCLIOwnerStatusImmediately(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dir := t.TempDir()
	catalog, err := profile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := catalog.Create("CLI Owned", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	expires := now.Add(time.Hour)
	if err := p.Store.Save(credstore.Record{
		NodeID: "node_cli_owner", CredentialID: "cred_cli_1", Secret: "dc_cli_secret_1",
		IssuedAt: now, ExpiresAt: expires,
	}); err != nil {
		t.Fatal(err)
	}

	connected := make(chan struct{}, 1)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("X-Matrica-Session-Expires-At", expires.UTC().Format(time.RFC3339))
		w.Header().Set("X-Matrica-Tunnel-Id", "tun_cli_live")
		socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
		if err != nil {
			return
		}
		defer socket.CloseNow()
		select {
		case connected <- struct{}{}:
		default:
		}
		_, _ = io.Copy(io.Discard, websocket.NetConn(ctx, socket, websocket.MessageBinary))
	}))
	defer gateway.Close()

	cert := filepath.Join(dir, "gateway.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MATRICA_GATEWAY_CA_FILE", cert)
	t.Setenv("MATRICA_OTLP_URL", "")

	// Start CLI tunnel and wait until runtime-status.json reports connected.
	cliCtx, stopCLI := context.WithCancel(ctx)
	cliDone := make(chan int, 1)
	go func() {
		cliDone <- run(cliCtx, []string{"run", "--config-dir", dir, "--profile", p.ID, "--gateway", gateway.URL}, strings.NewReader(""), io.Discard, io.Discard, time.Now)
	}()
	defer func() {
		stopCLI()
		<-cliDone
	}()

	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("CLI tunnel did not connect")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st, ok := readRuntimeStatus(catalog.Dir, p.Store.Dir, "node_cli_owner"); ok && st.Phase == agent.PhaseConnected && st.TunnelID == "tun_cli_live" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cliStatusBefore, ok := readRuntimeStatus(catalog.Dir, p.Store.Dir, "node_cli_owner")
	if !ok || cliStatusBefore.Phase != agent.PhaseConnected {
		t.Fatalf("CLI did not persist connected runtime status: ok=%v st=%+v", ok, cliStatusBefore)
	}

	// Attempt to start the SAME profile in GUI while CLI holds the lock,
	// without waiting for any subsequent CLI status update.
	gui := &agentGUI{ctx: ctx, runner: run, now: time.Now, catalog: &catalog, host: "127.0.0.1:8080", path: "/cli-gui/"}
	gui.setProfile(p)
	origin := "http://" + gui.host
	form := url.Values{"action": {"start"}, "current_profile": {p.ID}, "gateway": {gateway.URL}}
	req := httptest.NewRequest(http.MethodPost, origin+gui.path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	rec := httptest.NewRecorder()
	gui.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GUI start POST returned %d", rec.Code)
	}
	if done := gui.pending(); done != nil {
		<-done
	}

	// Immediately inspect GUI view & HTML BEFORE any further CLI update.
	view := gui.view()
	if !strings.Contains(view.Message, "در حال اجراست") {
		t.Fatalf("expected duplicate-run error in operation message, got %q", view.Message)
	}
	if view.TunnelStatus.Phase != agent.PhaseConnected || view.TunnelStatus.TunnelID != "tun_cli_live" || view.TunnelStatus.ErrorCode != "" {
		t.Fatalf("main view hid live CLI owner status: %+v", view.TunnelStatus)
	}
	if view.ActiveCount != 1 {
		t.Fatalf("expected ActiveCount=1 for live CLI owner, got %d", view.ActiveCount)
	}
	var foundSummary bool
	for _, s := range view.ProfileSummaries {
		if s.ID == p.ID {
			foundSummary = true
			if s.TunnelStatus.Phase != agent.PhaseConnected || s.TunnelStatus.TunnelID != "tun_cli_live" || s.TunnelStatus.ErrorCode != "" {
				t.Fatalf("profile list hid live CLI owner status: %+v", s.TunnelStatus)
			}
		}
	}
	if !foundSummary {
		t.Fatal("profile missing from ProfileSummaries")
	}

	pageRec := httptest.NewRecorder()
	gui.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, origin+gui.path, nil))
	page := pageRec.Body.String()
	for _, want := range []string{"تونل تأیید شد", "tun_cli_live", "در حال اجراست"} {
		if !strings.Contains(page, want) {
			t.Fatalf("GUI page missing %q after CLI->GUI busy attempt", want)
		}
	}
	if strings.Contains(page, "identity_busy") {
		t.Fatal("GUI page showed identity_busy instead of live CLI owner status")
	}
}

func TestProfileResetClearsStaleRuntimeStatusAndAutoRefreshFollowsSelected(t *testing.T) {
	dir := t.TempDir()
	catalog, err := profile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pA, err := catalog.Create("Alpha", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	pB, err := catalog.Create("Beta", profile.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	writeRuntimeStatus(pA.Store.Dir, agent.TunnelStatus{
		Phase:        agent.PhaseCredentialRevoked,
		ErrorCode:    "credential_revoked",
		ErrorMessage: "اعتبار لغو شده است",
	})

	// CLI profile reset clears stale runtime-status.json (used by Android & CLI).
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"profile", "reset", "--config-dir", dir, "--profile", pA.ID, "--local-only"}, strings.NewReader(""), &out, &errOut, time.Now); code != 0 {
		t.Fatalf("profile reset failed (%d): %s", code, errOut.String())
	}
	if _, ok := readRuntimeStatus(catalog.Dir, pA.Store.Dir, ""); ok {
		t.Fatal("profile reset left stale runtime-status.json on disk")
	}

	// Background profile retrying must NOT force meta-refresh on a different idle selected profile.
	gui := &agentGUI{ctx: context.Background(), runner: run, now: time.Now, catalog: &catalog, host: "127.0.0.1:8080", path: "/r/"}
	gui.setProfile(pA)
	gui.mu.Lock()
	rtA := gui.sessionLocked(pA.ID)
	rtA.operation = "running"
	rtA.tracker.SetTerminal(agent.PhaseRetrying, "gateway_unreachable", "retry")
	gui.mu.Unlock()
	if !gui.view().AutoRefresh {
		t.Fatal("expected AutoRefresh=true when selected profile is retrying")
	}
	gui.mu.Lock()
	gui.setProfile(pB)
	gui.mu.Unlock()
	if gui.view().AutoRefresh {
		t.Fatal("expected AutoRefresh=false when selected profile is idle even if another profile is retrying")
	}
}
