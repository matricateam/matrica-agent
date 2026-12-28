package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/matricateam/matrica-agent/internal/agent"
	"github.com/matricateam/matrica-agent/internal/credstore"
	"github.com/matricateam/matrica-agent/internal/profile"
)

func TestAppTunnelRequiresWatchFirst(t *testing.T) {
	for _, line := range []string{
		"",
		"{\"action\":\"watch\"}",
		"{\"action\":\"approve\",\"key\":\"old\"}\n{\"action\":\"watch\"}\n",
		"{\"action\":\"watch\",\"unexpected\":\"private-value\"}\n",
	} {
		var stdout, stderr bytes.Buffer
		code := runAppTunnel(context.Background(), strings.NewReader(line), &stdout, &stderr, func(context.Context) int {
			t.Error("tunnel started before a valid watch frame")
			return 0
		})
		if code != 2 || stdout.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "private-value") {
			t.Fatalf("unexpected handling of invalid handshake: exit=%d, stdout=%q, stderr=%q", code, &stdout, &stderr)
		}
	}
}

func TestAppTunnelReturnsWithoutWaitingForStdin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stdin, parent := io.Pipe()
	defer parent.Close()
	defer stdin.Close()
	done := make(chan int, 1)
	go func() {
		done <- runAppTunnel(ctx, stdin, io.Discard, io.Discard, func(context.Context) int { return 2 })
	}()
	if _, err := io.WriteString(parent, "{\"action\":\"watch\"}\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 2 {
			t.Fatalf("exit=%d, want the tunnel startup status", code)
		}
	case <-ctx.Done():
		t.Fatal("startup failure waited for the app to close stdin")
	}
}

type failAppOutput struct {
	initial chan struct{}
}

func (w *failAppOutput) Write(p []byte) (int, error) {
	select {
	case <-w.initial:
		return 0, io.ErrClosedPipe
	default:
		close(w.initial)
		return len(p), nil
	}
}

func TestAppTunnelCancelsOnOutputFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stdin, parent := io.Pipe()
	defer parent.Close()
	defer stdin.Close()
	output := &failAppOutput{initial: make(chan struct{})}
	done := make(chan int, 1)
	go func() {
		done <- runAppTunnel(ctx, stdin, output, io.Discard, func(ctx context.Context) int {
			if local, ok := ctx.Value(servicesKey{}).(*agent.LocalServices); !ok || local == nil {
				t.Error("local services are missing")
			}
			<-ctx.Done()
			return 0
		})
	}()
	if _, err := io.WriteString(parent, "{\"action\":\"watch\"}\n{\"action\":\"reject\",\"key\":\"stale\"}\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 1 || ctx.Err() != nil {
			t.Fatalf("exit=%d, parent context=%v", code, ctx.Err())
		}
	case <-ctx.Done():
		t.Fatal("failed output did not stop the tunnel")
	}
}

type appTestOutput chan []byte

func (w appTestOutput) Write(p []byte) (int, error) {
	select {
	case w <- bytes.Clone(p):
		return len(p), nil
	default:
		return 0, io.ErrShortWrite
	}
}

func TestAppTunnelLocalApprovalLifecycle(t *testing.T) {
	t.Run("default", func(t *testing.T) { checkAppApproval(t, false) })
	t.Run("named", func(t *testing.T) { checkAppApproval(t, true) })
}

func checkAppApproval(t *testing.T, named bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	record := credstore.Record{
		NodeID: "node_app", CredentialID: "cred_app", Secret: "dc_test_app_fixture",
		IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := (&credstore.Store{Dir: dir}).Save(record); err != nil {
		t.Fatal(err)
	}
	args := []string{"run-app", "--config-dir", dir}
	if named {
		catalog, err := profile.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		second, err := catalog.Create("Second", profile.Settings{})
		if err != nil {
			t.Fatal(err)
		}
		record.CredentialID = "second-credential"
		if err := second.Store.Save(record); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--profile", second.ID)
		t.Cleanup(func() {
			if _, err := os.Stat(filepath.Join(dir, "local-services.json")); !os.IsNotExist(err) {
				t.Error("default approval file changed")
			}
		})
	}
	probeRespond := make(chan struct{})
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" {
			t.Errorf("unexpected health probe path")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		select {
		case <-probeRespond:
		case <-r.Context().Done():
		}
	}))
	defer health.Close()
	advanceRevision := make(chan struct{})
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Header.Get("X-Matrica-Credential-Id") != record.CredentialID {
			t.Error("unexpected profile")
			w.WriteHeader(403)
			return
		}
		if !strings.Contains(r.Header.Get("X-Matrica-Capabilities"), "client-sync.v2") {
			t.Error("app tunnel omitted local confirmation capability")
		}
		w.Header().Set("X-Matrica-Capabilities", "resource.readiness.v1;max_assignment_frame_bytes=65536, client-sync.v2")
		w.Header().Set("X-Matrica-Tunnel-Id", "tunnel_app")
		w.Header().Set("X-Matrica-Session-Expires-At", record.ExpiresAt.UTC().Format(time.RFC3339))
		socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
		if err != nil {
			t.Error("accept fixture tunnel:", err)
			return
		}
		defer socket.CloseNow()
		cfg := yamux.DefaultConfig()
		cfg.LogOutput = io.Discard
		mux, err := yamux.Client(websocket.NetConn(ctx, socket, websocket.MessageBinary), cfg)
		if err != nil {
			t.Error("start fixture multiplexer:", err)
			return
		}
		defer mux.Close()
		stream, err := mux.OpenStream()
		if err != nil {
			t.Error("open fixture control stream:", err)
			return
		}
		defer stream.Close()
		deadline, _ := ctx.Deadline()
		_ = stream.SetDeadline(deadline)

		const snapshot = `{"type":"resource.snapshot","tunnel_id":"tunnel_app","scope":{"tenant_id":"tenant","workspace_id":"workspace","node_id":"node_app"},"sequence":1,"resources":{"api":{"revision":1,"state":"pending_local","service":{"name":"API","kind":"http"}}}}`
		if _, err = io.WriteString(stream, "MT\x01\x02"+snapshot+"\n"); err != nil {
			t.Error("send fixture service:", err)
			return
		}
		var decision struct {
			Event    string         `json:"event_id"`
			Resource string         `json:"resource_id"`
			Type     string         `json:"type"`
			Scope    map[string]any `json:"scope"`
			Approved bool           `json:"approved"`
		}
		decoder := json.NewDecoder(stream)
		err = decoder.Decode(&decision)
		if err != nil || decision.Type != "resource.confirm" || !decision.Approved || decision.Resource != "api" || decision.Event == "" {
			t.Error("Gateway did not receive a valid approval")
			return
		}
		response := map[string]any{
			"type": "resource.confirm.result", "event_id": decision.Event, "tunnel_id": "tunnel_app",
			"resource_id": "api", "scope": decision.Scope, "revision": 1, "state": "active", "outcome": "accepted",
		}
		if err := json.NewEncoder(stream).Encode(response); err != nil {
			t.Error("acknowledge fixture approval:", err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-advanceRevision:
		}
		nextSnapshot := strings.NewReplacer(`"sequence":1`, `"sequence":2`, `"revision":1`, `"revision":2`).Replace(snapshot)
		if _, err := io.WriteString(stream, nextSnapshot+"\n"); err != nil {
			t.Error("send updated fixture service:", err)
			return
		}
		decision.Approved, decision.Event = true, ""
		if err := decoder.Decode(&decision); err != nil || decision.Type != "resource.confirm" || decision.Approved || decision.Resource != "api" || decision.Event == "" {
			t.Error("Gateway did not receive a valid rejection")
			return
		}
		response["revision"], response["event_id"], response["state"] = 2, decision.Event, "rejected"
		if err := json.NewEncoder(stream).Encode(response); err != nil {
			t.Error("acknowledge fixture rejection:", err)
			return
		}
		<-mux.CloseChan()
	}))
	defer gateway.Close()
	cert := filepath.Join(dir, "gateway.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MATRICA_GATEWAY_CA_FILE", cert)
	t.Setenv("MATRICA_OTLP_URL", "")
	stdin, parent := io.Pipe()
	defer parent.Close()
	defer stdin.Close()
	output := make(appTestOutput, 16)
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, append(args, "--gateway", gateway.URL), stdin, output, &stderr, time.Now)
	}()
	decode := func(matches func(appSnapshot) bool) appSnapshot {
		t.Helper()
		for {
			select {
			case data := <-output:
				var frame appSnapshot
				var wire struct {
					Services []map[string]any `json:"services"`
					Error    *string          `json:"error"`
				}
				if err := json.Unmarshal(data, &frame); err != nil {
					t.Fatal("invalid snapshot JSON:", err)
				}
				if err := json.Unmarshal(data, &wire); err != nil || wire.Services == nil || wire.Error == nil {
					t.Fatal("snapshot omitted required fields")
				}
				for _, service := range wire.Services {
					if len(service) != 10 {
						t.Fatal("service omitted required fields")
					}
				}
				if matches(frame) {
					return frame
				}
			case code := <-done:
				t.Fatalf("tunnel stopped before snapshot (exit=%d): %s", code, &stderr)
			case <-ctx.Done():
				t.Fatal("timed out waiting for a service snapshot")
			}
		}
	}
	if _, err := io.WriteString(parent, "{\"action\":\"watch\"}\n"); err != nil {
		t.Fatal(err)
	}
	first := decode(func(appSnapshot) bool { return true })
	if len(first.Services) != 0 || first.Error != "" {
		t.Fatal("initial snapshot is not empty")
	}
	pending := decode(func(s appSnapshot) bool { return len(s.Services) == 1 })
	key := pending.Services[0].Key
	if _, err := fmt.Fprintf(parent, "{\"action\":\"test\",\"key\":%q,\"url\":%q,\"healthPath\":\"/ready\"}\n", key, health.URL); err != nil {
		t.Fatal(err)
	}
	probing := decode(func(s appSnapshot) bool { return len(s.Services) == 1 && s.Services[0].Pending })
	if probing.Services[0].Tested || probing.Services[0].Key == key {
		t.Fatal("snapshot did not signal the in-progress probe")
	}
	close(probeRespond)
	tested := decode(func(s appSnapshot) bool { return len(s.Services) == 1 && s.Services[0].Tested })
	service := tested.Services[0]
	if service.Key != probing.Services[0].Key || service.Pending || service.Active || service.URL != health.URL || service.HealthPath != "/ready" {
		t.Fatal("tested snapshot did not reflect the new key and target")
	}
	if _, err := fmt.Fprintf(parent, "{\"action\":\"approve\",\"key\":%q}\n", key); err != nil {
		t.Fatal(err)
	}
	failed := decode(func(s appSnapshot) bool { return s.Error != "" })
	if len(failed.Services) != 1 || failed.Services[0].Active || failed.Services[0].Pending {
		t.Fatal("stale approval changed the service")
	}
	if _, err := fmt.Fprintf(parent, "{\"action\":\"approve\",\"key\":%q}\n", service.Key); err != nil {
		t.Fatal(err)
	}
	decode(func(s appSnapshot) bool { return len(s.Services) == 1 && s.Services[0].Active })
	close(advanceRevision)
	newRevision := decode(func(s appSnapshot) bool {
		return len(s.Services) == 1 && !s.Services[0].Active && s.Services[0].Key != service.Key
	})
	if newRevision.Services[0].Tested || newRevision.Services[0].URL != "" {
		t.Fatal("new revision reused the approval or previous target")
	}
	if _, err := fmt.Fprintf(parent, "{\"action\":\"reject\",\"key\":%q}\n", newRevision.Services[0].Key); err != nil {
		t.Fatal(err)
	}
	decode(func(s appSnapshot) bool { return len(s.Services) == 0 })
	_ = parent.Close()
	select {
	case code := <-done:
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("unexpected result on app EOF: exit=%d, stderr=%s", code, &stderr)
		}
	case <-ctx.Done():
		t.Fatal("closing the app input did not stop the tunnel")
	}
}
