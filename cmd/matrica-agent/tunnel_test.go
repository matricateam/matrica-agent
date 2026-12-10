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

func TestRunForbiddenStopsReconnectAndTelemetryWithoutSuggestingRecover(t *testing.T) {
	if os.Getenv("MATRICA_TEST_TUNNEL_FORBIDDEN_CHILD") == "1" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Exit(run(context.Background(), args, os.Stdin, os.Stdout, os.Stderr, time.Now))
	}
	if runtime.GOOS != "linux" {
		t.Skip("the CLI fixture loads its private CA through SSL_CERT_FILE on Linux")
	}

	for _, tc := range []struct {
		name    string
		mode    string // "handshake_disabled", "handshake_unbound", "handshake_plain", "reconnect_after_active", "otlp_403"
		body    string
		wantSub string
	}{
		{
			name:    "handshake_403_node_disabled",
			mode:    "handshake_disabled",
			body:    `{"code":"node_disabled","retryable":false}`,
			wantSub: "غیرفعال",
		},
		{
			name:    "handshake_403_workspace_unbound",
			mode:    "handshake_unbound",
			body:    `{"code":"workspace_unbound","retryable":false}`,
			wantSub: "فضای کاری",
		},
		{
			name:    "handshake_403_plain",
			mode:    "handshake_plain",
			body:    `forbidden`,
			wantSub: "فضای کاری",
		},
		{
			name:    "active_tunnel_then_403_stops_reconnect_and_otlp",
			mode:    "reconnect_after_active",
			body:    `{"code":"node_disabled","retryable":false}`,
			wantSub: "غیرفعال",
		},
		{
			name:    "otlp_403_stops_active_tunnel_and_otlp",
			mode:    "otlp_403",
			wantSub: "فضای کاری",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			dir := t.TempDir()
			record := credstore.Record{
				NodeID: "node_demo", CredentialID: "cred_demo", Secret: "dc_test_forbidden_fixture",
				IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
			}
			if err := (&credstore.Store{Dir: dir}).Save(record); err != nil {
				t.Fatal("could not save the fixture credential")
			}

			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/ready" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.WriteHeader(http.StatusAccepted)
			}))
			defer api.Close()
			resources := filepath.Join(dir, "resources.json")
			if err := os.WriteFile(resources, []byte(fmt.Sprintf(`[{"id":"res_api","url":%q,"health_path":"/ready"}]`, api.URL)), 0o600); err != nil {
				t.Fatal(err)
			}

			type activeTunnel struct {
				socket *websocket.Conn
				mux    *yamux.Session
			}
			connected := make(chan activeTunnel, 1)
			var (
				tunnelAttempts   int32
				otlpHitsAfter403 int32
				saw403           int32
			)
			stateCh := make(chan struct{}, 1)
			stateCh <- struct{}{}
			withState := func(fn func()) {
				<-stateCh
				defer func() { stateCh <- struct{}{} }()
				fn()
			}

			gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/_matrica/agent/v1/tunnel":
					var attempt int32
					withState(func() {
						tunnelAttempts++
						attempt = tunnelAttempts
					})
					if (tc.mode == "reconnect_after_active" && attempt == 1) || tc.mode == "otlp_403" {
						if tc.mode == "otlp_403" && attempt > 1 {
							w.WriteHeader(http.StatusForbidden)
							return
						}
						w.Header().Set("X-Matrica-Session-Expires-At", record.ExpiresAt.UTC().Format(time.RFC3339))
						socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
						if err != nil {
							t.Error("Gateway fixture could not accept tunnel")
							return
						}
						defer socket.CloseNow()
						conf := yamux.DefaultConfig()
						conf.LogOutput = io.Discard
						mux, err := yamux.Client(websocket.NetConn(ctx, socket, websocket.MessageBinary), conf)
						if err != nil {
							t.Error("Gateway fixture could not open yamux")
							return
						}
						defer mux.Close()
						select {
						case connected <- activeTunnel{socket, mux}:
						case <-ctx.Done():
							return
						}
						<-mux.CloseChan()
						return
					}
					withState(func() { saw403 = 1 })
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, tc.body)
				case "/otlp/v1/traces", "/otlp/v1/metrics":
					if tc.mode == "otlp_403" {
						var already int32
						withState(func() {
							already = saw403
							if already == 1 {
								otlpHitsAfter403++
							}
							saw403 = 1
						})
						w.WriteHeader(http.StatusForbidden)
						return
					}
					withState(func() {
						if saw403 == 1 {
							otlpHitsAfter403++
						}
					})
					w.Header().Set("Content-Type", "application/x-protobuf")
					_, _ = w.Write([]byte{0x0a, 0x00})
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
			cmd := exec.CommandContext(ctx, binary, "-test.run=^TestRunForbiddenStopsReconnectAndTelemetryWithoutSuggestingRecover$", "--",
				"run", "--config-dir", dir, "--resources", resources)
			cmd.Env = append(os.Environ(), "MATRICA_TEST_TUNNEL_FORBIDDEN_CHILD=1", "SSL_CERT_FILE="+cert, "MATRICA_GATEWAY_URL="+gateway.URL)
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

			if tc.mode == "reconnect_after_active" || tc.mode == "otlp_403" {
				var active activeTunnel
				select {
				case active = <-connected:
				case <-ctx.Done():
					t.Fatal("CLI did not establish initial tunnel")
				}
				// Send one HTTP request so telemetry has spans/metrics queued.
				stream, err := active.mux.Open()
				if err != nil {
					t.Fatal(err)
				}
				deadline, _ := ctx.Deadline()
				_ = stream.SetDeadline(deadline)
				if _, err := io.WriteString(stream, "MT\x01\x01GET /qa HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: res_api\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(bufio.NewReader(stream), nil)
				_ = stream.Close()
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()

				if tc.mode == "reconnect_after_active" {
					// Trigger transient reconnect; next handshake returns 403.
					_ = active.socket.Close(websocket.StatusGoingAway, "gateway_going_away")
				}
			}

			err = cmd.Wait()
			if err == nil {
				t.Fatal("expected non-zero exit status on 403 access denial")
			}
			out := output.String()
			if strings.Contains(out, "matrica-agent recover") {
				t.Fatalf("403 access denial must not suggest matrica-agent recover, got: %q", out)
			}
			if !strings.Contains(out, tc.wantSub) {
				t.Fatalf("expected access/assignment guidance containing %q, got: %q", tc.wantSub, out)
			}
			if strings.Contains(out, record.Secret) {
				t.Fatal("CLI leaked credential secret in stderr")
			}

			var gotAttempts, gotOTLPAfter int32
			withState(func() {
				gotAttempts = tunnelAttempts
				gotOTLPAfter = otlpHitsAfter403
			})
			wantAttempts := int32(1)
			if tc.mode == "reconnect_after_active" {
				wantAttempts = 2
			}
			if gotAttempts != wantAttempts {
				t.Fatalf("tunnel attempts = %d, want %d (must stop reconnecting after 403)", gotAttempts, wantAttempts)
			}
			if gotOTLPAfter != 0 {
				t.Fatalf("OTLP exports sent after 403 = %d, want 0", gotOTLPAfter)
			}
		})
	}
}
