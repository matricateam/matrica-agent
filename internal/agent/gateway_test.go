package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

func TestGatewayTunnelLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var healthStatus atomic.Int32
	healthStatus.Store(http.StatusOK)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ready" {
			w.WriteHeader(int(healthStatus.Load()))
			return
		}
		if r.URL.RawQuery != "tag=one&tag=%2ftwo" {
			t.Error("proxy changed the request query")
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer backup.Close()
	type incomingTunnel struct {
		socket *websocket.Conn
		mux    *yamux.Session
	}
	connected := make(chan incomingTunnel, 1)
	var attempts atomic.Int32
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusOK)
			return
		}
		attempts.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-secret" ||
			r.Header.Get("X-Matrica-Credential-Id") != "fixture-device" ||
			r.Header.Get("X-Matrica-Protocol-Version") != "1" {
			t.Error("invalid tunnel handshake headers")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Matrica-Session-Expires-At", time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
		socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
		if err != nil {
			t.Error("could not upgrade the tunnel")
			return
		}
		defer socket.CloseNow()
		conf := yamux.DefaultConfig()
		conf.LogOutput = io.Discard
		mux, err := yamux.Client(tunnelTransport{
			ReadWriter: websocket.NetConn(ctx, socket, websocket.MessageBinary), close: socket.CloseNow,
		}, conf)
		if err != nil {
			t.Error("could not open Gateway multiplexer")
			return
		}
		defer mux.Close()
		select {
		case connected <- incomingTunnel{socket, mux}:
		case <-ctx.Done():
			return
		}
		<-mux.CloseChan()
	}))
	defer gateway.Close()

	done := make(chan error, 1)
	go func() {
		done <- runWithGateway(ctx, gateway.URL, DeviceCredential{
			ID: "fixture-device", Secret: "fixture-secret", ExpiresAt: time.Now().Add(time.Minute),
		}, []Resource{
			{ID: "api", URL: api.URL, HealthPath: "/ready"},
			{ID: "backup", URL: backup.URL},
		}, gateway.Client().Transport.(*http.Transport).Clone())
	}()
	var tunnel incomingTunnel
	select {
	case tunnel = <-connected:
	case err := <-done:
		t.Fatalf("Agent stopped before connecting: %v", err)
	case <-ctx.Done():
		t.Fatal("Agent did not connect")
	}

	open := func(kind byte) net.Conn {
		t.Helper()
		conn, err := tunnel.mux.Open()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		deadline, _ := ctx.Deadline()
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write([]byte{'M', 'T', 1, kind}); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	report := func(reader *bufio.Reader, first string) {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var got healthReport
		if err := json.Unmarshal(line, &got); err != nil {
			t.Fatal(err)
		}
		if got.Type != "resource_health" || len(got.Resources) != 2 || got.Resources[0].ID != "api" ||
			got.Resources[0].Status != first || got.Resources[1].Status != "ready" {
			t.Fatalf("expected api=%s, backup=ready", first)
		}
	}
	control := open(2)
	reader := bufio.NewReader(control)
	report(reader, "ready")
	healthStatus.Store(http.StatusServiceUnavailable)
	report(reader, "unavailable")

	conn := open(1)
	if _, err := io.WriteString(conn, "GET /qa?tag=one&tag=%2ftwo HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("HTTP status = %d, want 202", response.StatusCode)
	}

	// Recover readiness on the same connection and stop reconnecting on revocation.
	healthStatus.Store(http.StatusOK)
	report(reader, "ready")
	if err := tunnel.socket.Close(4401, "credential_revoked"); err != nil && ctx.Err() != nil {
		t.Fatal("Gateway close timed out")
	}
	select {
	case err := <-done:
		var notice *TunnelClose
		if !errors.As(err, &notice) || notice.Reason != "credential_revoked" || notice.Retryable {
			t.Fatalf("Agent did not stop on revocation: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Agent retried after revocation")
	}
	if attempts.Load() != 1 {
		t.Fatal("Agent reused a revoked credential")
	}
}
