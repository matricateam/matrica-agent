package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

func TestRunUsesStoredCredential(t *testing.T) {
	if os.Getenv("MATRICA_TEST_TUNNEL_CHILD") == "1" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Exit(run(context.Background(), args, os.Stdin, os.Stdout, os.Stderr, time.Now))
	}
	if runtime.GOOS != "linux" {
		t.Skip("the CLI fixture loads its private CA through SSL_CERT_FILE on Linux")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	record := credstore.Record{
		NodeID: "node_demo", CredentialID: "cred_demo", Secret: "dc_test_local_fixture",
		IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := (&credstore.Store{Dir: dir}).Save(record); err != nil {
		t.Fatal("could not save the fixture credential")
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ready":
			w.WriteHeader(http.StatusNoContent)
		case "/qa":
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	resources := filepath.Join(dir, "resources.json")
	if err := os.WriteFile(resources, []byte(fmt.Sprintf(`[{"id":"res_api","url":%q,"health_path":"/ready"}]`, api.URL)), 0o600); err != nil {
		t.Fatal(err)
	}

	type tunnel struct {
		socket *websocket.Conn
		mux    *yamux.Session
	}
	connected := make(chan tunnel, 1)
	exported := make(chan string, 8)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+record.Secret ||
			r.Header.Get("X-Matrica-Credential-Id") != record.CredentialID {
			t.Error("Gateway did not receive authentication from the stored credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/otlp/v1/traces", "/otlp/v1/metrics":
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) == 0 || bytes.Contains(body, []byte(record.Secret)) {
				t.Error("missing or unsafe OTLP payload")
			}
			select {
			case exported <- r.URL.Path:
			default:
			}
			w.Header().Set("Content-Type", "application/x-protobuf")
			_, _ = w.Write([]byte{0x0a, 0x00}) // Empty partial_success field.
		case "/_matrica/agent/v1/tunnel":
			w.Header().Set("X-Matrica-Session-Expires-At", record.ExpiresAt.UTC().Format(time.RFC3339))
			socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
			if err != nil {
				t.Error("Gateway fixture could not accept the tunnel")
				return
			}
			defer socket.CloseNow()
			config := yamux.DefaultConfig()
			config.LogOutput = io.Discard
			mux, err := yamux.Client(websocket.NetConn(ctx, socket, websocket.MessageBinary), config)
			if err != nil {
				t.Error("Gateway fixture could not open yamux")
				return
			}
			defer mux.Close()
			select {
			case connected <- tunnel{socket, mux}:
			case <-ctx.Done():
				return
			}
			<-mux.CloseChan()
		default:
			http.NotFound(w, r)
		}
	}))
	defer gateway.Close()
	cert := filepath.Join(dir, "gateway.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestRunUsesStoredCredential$", "--",
		"run", "--config-dir", dir, "--resources", resources)
	cmd.Env = append(os.Environ(), "MATRICA_TEST_TUNNEL_CHILD=1", "SSL_CERT_FILE="+cert, "MATRICA_GATEWAY_URL="+gateway.URL)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()

	var active tunnel
	select {
	case active = <-connected:
	case <-ctx.Done():
		t.Fatal("CLI did not establish the tunnel")
	}
	openStream := func(kind byte) net.Conn {
		t.Helper()
		stream, err := active.mux.Open()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stream.Close() })
		deadline, _ := ctx.Deadline()
		if err := stream.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Write([]byte{'M', 'T', 1, kind}); err != nil {
			t.Fatal(err)
		}
		return stream
	}
	var report struct {
		Type      string `json:"type"`
		Resources []struct {
			ID     string `json:"resource_id"`
			Status string `json:"status"`
		} `json:"resources"`
	}
	if err := json.NewDecoder(openStream(2)).Decode(&report); err != nil {
		t.Fatal(err)
	}
	if report.Type != "resource_health" || len(report.Resources) != 1 ||
		report.Resources[0].ID != "res_api" || report.Resources[0].Status != "ready" {
		t.Fatal("CLI did not report readiness for the configured resource")
	}
	stream := openStream(1)
	if _, err := io.WriteString(stream, "GET /qa HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: res_api\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("HTTP status = %d, want 202", response.StatusCode)
	}
	seen := map[string]bool{}
	for !seen["/otlp/v1/traces"] || !seen["/otlp/v1/metrics"] {
		select {
		case signal := <-exported:
			seen[signal] = true
		case <-ctx.Done():
			t.Fatal("CLI did not export both OTLP signals")
		}
	}
	_ = active.socket.Close(4401, "credential_revoked")
	if err := cmd.Wait(); err == nil || !strings.Contains(output.String(), "matrica-agent recover") ||
		strings.Contains(output.String(), record.Secret) {
		t.Fatal("CLI did not stop safely and surface the recovery command after revocation")
	}
}
