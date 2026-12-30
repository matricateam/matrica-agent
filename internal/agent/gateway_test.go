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
		done <- runWithGatewayConfig(ctx, gateway.URL, DeviceCredential{
			ID: "fixture-device", Secret: "fixture-secret", ExpiresAt: time.Now().Add(time.Minute),
		}, Config{
			Resources: []Resource{
				{ID: "api", URL: api.URL, HealthPath: "/ready"},
				{ID: "backup", URL: backup.URL},
			},
			ProbeInterval:     25 * time.Millisecond,
			SnapshotInterval:  time.Second,
			ProbeTimeout:      200 * time.Millisecond,
			ProbeRoundTimeout: 400 * time.Millisecond,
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
	readReport := func(reader *bufio.Reader) healthReport {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var got healthReport
		if err := json.Unmarshal(line, &got); err != nil {
			t.Fatal(err)
		}
		if got.Type != "resource_health" || len(got.Resources) != 2 ||
			got.Resources[0].ID != "api" || got.Resources[1].ID != "backup" ||
			got.Resources[1].Status != "unknown" {
			t.Fatalf("unexpected health report: %+v", got)
		}
		return got
	}
	waitStatus := func(reader *bufio.Reader, wantAPI string) {
		t.Helper()
		for {
			if got := readReport(reader); got.Resources[0].Status == wantAPI {
				return
			}
		}
	}

	control := open(2)
	reader := bufio.NewReader(control)
	waitStatus(reader, "ready")
	healthStatus.Store(http.StatusServiceUnavailable)
	waitStatus(reader, "not_ready")

	callHTTP := func() {
		t.Helper()
		conn := open(1)
		defer conn.Close()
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
	}
	callHTTP()

	// Force the active control stream to terminate so Agent releases controlActive before EOF,
	// verify HTTP keeps working, then reopen a second control stream on a single attempt.
	if _, err := io.WriteString(control, "{invalid\n"); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := reader.ReadBytes('\n'); err != nil {
			break
		}
	}
	_ = control.Close()

	callHTTP()

	control2 := open(2)
	reader2 := bufio.NewReader(control2)
	_ = readReport(reader2)

	// Recover readiness on the reopened control stream and stop reconnecting on revocation.
	healthStatus.Store(http.StatusOK)
	waitStatus(reader2, "ready")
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

func TestGatewayCloseCodesAndReconnect(t *testing.T) {
	t.Run("4402_credential_expired_stops", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		var attempts atomic.Int32
		gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/_matrica/agent/v1/tunnel" {
				w.WriteHeader(http.StatusOK)
				return
			}
			attempts.Add(1)
			w.Header().Set("X-Matrica-Session-Expires-At", time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
			socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
			if err != nil {
				t.Error(err)
				return
			}
			defer socket.CloseNow()
			_ = socket.Close(4402, "credential_expired")
		}))
		defer gateway.Close()

		err := runWithGatewayConfig(ctx, gateway.URL, DeviceCredential{
			ID: "fixture-device", Secret: "fixture-secret", ExpiresAt: time.Now().Add(time.Minute),
		}, Config{
			ProbeInterval: 50 * time.Millisecond, SnapshotInterval: time.Second,
		}, gateway.Client().Transport.(*http.Transport).Clone())
		var notice *TunnelClose
		if !errors.As(err, &notice) || notice.Reason != "credential_expired" || notice.Retryable {
			t.Fatalf("runWithGatewayConfig error = %v, want *TunnelClose(credential_expired)", err)
		}
		if got := attempts.Load(); got != 1 {
			t.Fatalf("attempts = %d, want 1", got)
		}
	})

	t.Run("1001_going_away_and_429_retry_after_reconnect", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		var (
			attempts    atomic.Int32
			attempt2At  atomic.Int64
			attempt3At  atomic.Int64
			reconnected = make(chan struct{})
		)
		gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/_matrica/agent/v1/tunnel" {
				w.WriteHeader(http.StatusOK)
				return
			}
			n := attempts.Add(1)
			switch n {
			case 1:
				w.Header().Set("X-Matrica-Session-Expires-At", time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
				socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
				if err != nil {
					t.Error(err)
					return
				}
				defer socket.CloseNow()
				conf := yamux.DefaultConfig()
				conf.LogOutput = io.Discard
				mux, err := yamux.Client(tunnelTransport{
					ReadWriter: websocket.NetConn(ctx, socket, websocket.MessageBinary), close: socket.CloseNow,
				}, conf)
				if err != nil {
					t.Error(err)
					return
				}
				defer mux.Close()
				_ = socket.Close(websocket.StatusGoingAway, "gateway_going_away")
			case 2:
				attempt2At.Store(time.Now().UnixNano())
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				attempt3At.Store(time.Now().UnixNano())
				w.Header().Set("X-Matrica-Session-Expires-At", time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
				socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
				if err != nil {
					t.Error(err)
					return
				}
				defer socket.CloseNow()
				if n == 3 {
					close(reconnected)
				}
				<-ctx.Done()
			}
		}))
		defer gateway.Close()

		done := make(chan error, 1)
		go func() {
			done <- runWithGatewayConfig(ctx, gateway.URL, DeviceCredential{
				ID: "fixture-device", Secret: "fixture-secret", ExpiresAt: time.Now().Add(time.Minute),
			}, Config{
				ProbeInterval: 50 * time.Millisecond, SnapshotInterval: time.Second,
			}, gateway.Client().Transport.(*http.Transport).Clone())
		}()

		select {
		case <-reconnected:
		case err := <-done:
			t.Fatalf("Agent stopped unexpectedly before reconnect: %v", err)
		case <-ctx.Done():
			t.Fatal("Agent did not reconnect after 1001 + 429")
		}

		cancel()
		<-done
		if got := attempts.Load(); got != 3 {
			t.Fatalf("attempts = %d, want 3", got)
		}
		wait := time.Duration(attempt3At.Load() - attempt2At.Load())
		if wait < 900*time.Millisecond {
			t.Fatalf("429 Retry-After elapsed = %v, want >= 900ms", wait)
		}
	})

	t.Run("403_forbidden_preserves_reason_and_stops_reconnect_and_otlp", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			body       string
			wantReason string
			wantPlain  bool
		}{
			{name: "node_disabled", body: `{"code":"node_disabled","retryable":false}`, wantReason: "node_disabled"},
			{name: "workspace_unbound", body: `{"code":"workspace_unbound","retryable":false}`, wantReason: "workspace_unbound"},
			{name: "plain_403", body: `forbidden`, wantPlain: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()

				var (
					tunnelAttempts atomic.Int32
					otlpHits       atomic.Int32
				)
				gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/_matrica/agent/v1/tunnel":
						tunnelAttempts.Add(1)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, tc.body)
					case "/otlp/v1/traces", "/otlp/v1/metrics":
						otlpHits.Add(1)
						w.WriteHeader(http.StatusForbidden)
					default:
						http.NotFound(w, r)
					}
				}))
				defer gateway.Close()

				err := runWithGatewayConfig(ctx, gateway.URL, DeviceCredential{
					ID: "fixture-device", Secret: "fixture-secret", ExpiresAt: time.Now().Add(time.Minute),
				}, Config{
					ProbeInterval: 50 * time.Millisecond, SnapshotInterval: time.Second,
				}, gateway.Client().Transport.(*http.Transport).Clone())

				if tc.wantPlain {
					if !errors.Is(err, ErrNodeAccessDenied) {
						t.Fatalf("err = %v, want ErrNodeAccessDenied", err)
					}
				} else {
					var notice *TunnelClose
					if !errors.As(err, &notice) || notice.Reason != tc.wantReason || notice.Retryable {
						t.Fatalf("err = %v, want *TunnelClose(%s)", err, tc.wantReason)
					}
				}
				if got := tunnelAttempts.Load(); got != 1 {
					t.Fatalf("tunnel attempts = %d, want 1", got)
				}
				if got := otlpHits.Load(); got != 0 {
					t.Fatalf("OTLP requests after 403 handshake = %d, want 0", got)
				}
			})
		}
	})
}

func TestReconnectWait(t *testing.T) {
	for _, tc := range []struct {
		delay, retryAfter time.Duration
		offline           bool
		minWait, maxWait  time.Duration
	}{
		{1, 0, true, 1, 2},
		{2, 0, true, 2, 3},
		{4, 0, true, 4, 5},
		{8, 0, true, 4, 5},
		{30, 0, true, 4, 5},
		{30, 0, false, 30, 31},
		{8, 0, false, 8, 10},
		{30, 45, false, 45, 46},
		{30, 45, true, 45, 46},
	} {
		got := reconnectWait(tc.delay*time.Second, tc.retryAfter*time.Second, tc.offline)
		if got < tc.minWait*time.Second || got >= tc.maxWait*time.Second {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}

func TestGatewayRetriesAfterMissingHTTPResponse(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var attempts atomic.Int32
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			return
		}
		if attempts.Add(1) == 1 {
			// Drop the transport before sending any HTTP headers.
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		w.Header().Set("X-Matrica-Session-Expires-At", time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{tunnelSubprotocol}})
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		// A definitive close on the recovered tunnel must stop retries.
		_ = ws.Close(4402, "credential_expired")
	}))
	defer gateway.Close()
	err := runWithGatewayConfig(ctx, gateway.URL, DeviceCredential{
		ID: "fixture-device", Secret: "fixture-secret", ExpiresAt: time.Now().Add(time.Minute),
	}, Config{}, gateway.Client().Transport.(*http.Transport).Clone())
	var notice *TunnelClose
	if !errors.As(err, &notice) || notice.Reason != "credential_expired" || attempts.Load() != 2 {
		t.Fatalf("attempts=%d, error=%v", attempts.Load(), err)
	}
}
