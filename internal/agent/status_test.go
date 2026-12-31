package agent

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/matricateam/matrica-agent/internal/session"
)

func TestTunnelStatusBackoffAndManualStopCancelsRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var attempts atomic.Int32
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		attempts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer gateway.Close()

	var (
		mu       sync.Mutex
		history  []TunnelStatus
		retrying = make(chan TunnelStatus, 8)
	)
	tracker := NewStatusTracker(time.Now, func(st TunnelStatus) {
		mu.Lock()
		history = append(history, st)
		mu.Unlock()
		if st.Phase == PhaseRetrying {
			select {
			case retrying <- st:
			default:
			}
		}
	})

	runCtx, stopRun := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		expires := time.Now().Add(time.Hour)
		s := session.NewCredential(expires)
		done <- RunWithConfig(runCtx, gateway.URL, DeviceCredential{
			ID: "cred_retry", Secret: "dc_secret_must_not_leak", ExpiresAt: expires, Session: &s,
		}, Config{
			Status:     tracker,
			GatewayTLS: &tls.Config{RootCAs: gateway.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		})
	}()

	var r1, r2 TunnelStatus
	select {
	case r1 = <-retrying:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first retry status")
	}
	select {
	case r2 = <-retrying:
	case <-ctx.Done():
		t.Fatal("timed out waiting for second retry status")
	}
	if r1.RetryAttempt != 1 || r2.RetryAttempt != 2 {
		t.Fatalf("expected retry attempts 1 then 2, got %d then %d", r1.RetryAttempt, r2.RetryAttempt)
	}
	if r2.RetryDelayMs <= r1.RetryDelayMs {
		t.Fatalf("expected exponential backoff delay to grow: attempt1=%dms attempt2=%dms", r1.RetryDelayMs, r2.RetryDelayMs)
	}
	if r1.ErrorCode != "gateway_unavailable" || r2.NextRetryAt == nil {
		t.Fatalf("unexpected retry metadata: r1=%+v r2=%+v", r1, r2)
	}

	attemptsBeforeStop := attempts.Load()
	stopRun()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("manual stop did not cancel retry wait promptly")
	}
	if attempts.Load() != attemptsBeforeStop {
		t.Fatalf("manual stop allowed extra retry attempt: before=%d after=%d", attemptsBeforeStop, attempts.Load())
	}
	final := tracker.Snapshot()
	if final.Phase != PhaseStopped || final.RetryAttempt != 0 || final.NextRetryAt != nil {
		t.Fatalf("expected clean stopped status after manual cancel, got %+v", final)
	}
	mu.Lock()
	sawConnecting := false
	for _, st := range history {
		if st.Phase == PhaseConnecting {
			sawConnecting = true
		}
		if strings.Contains(st.DiagnosticReport("p", "n"), "dc_secret_must_not_leak") {
			mu.Unlock()
			t.Fatal("diagnostic report leaked credential secret")
		}
	}
	mu.Unlock()
	if !sawConnecting {
		t.Fatal("never observed connecting phase")
	}
}

func TestTunnelStatusConnectedRevokedAndExpired(t *testing.T) {
	cases := []struct {
		name        string
		closeCode   websocket.StatusCode
		wantPhase   TunnelPhase
		wantErrCode string
	}{
		{"revoked_4401", 4401, PhaseCredentialRevoked, "credential_revoked"},
		{"expired_4402", 4402, PhaseCredentialExpired, "credential_expired"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			expires := time.Now().Add(time.Hour)
			connected := make(chan TunnelStatus, 2)
			closeNow := make(chan struct{})
			gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/_matrica/agent/v1/tunnel" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("X-Matrica-Session-Expires-At", expires.UTC().Format(time.RFC3339))
				w.Header().Set("X-Matrica-Tunnel-Id", "tun_status_check")
				socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"matrica-tunnel.v1"}})
				if err != nil {
					t.Error(err)
					return
				}
				defer socket.CloseNow()
				<-closeNow
				_ = socket.Close(tc.closeCode, tc.wantErrCode)
			}))
			defer gateway.Close()

			tracker := NewStatusTracker(time.Now, func(st TunnelStatus) {
				if st.Phase == PhaseConnected {
					select {
					case connected <- st:
					default:
					}
				}
			})

			s := session.NewCredential(expires)
			done := make(chan error, 1)
			go func() {
				done <- RunWithConfig(ctx, gateway.URL, DeviceCredential{
					ID: "cred_life", Secret: "dc_life_secret", ExpiresAt: expires, Session: &s,
				}, Config{
					Status:     tracker,
					GatewayTLS: &tls.Config{RootCAs: gateway.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
				})
			}()

			select {
			case st := <-connected:
				if st.TunnelID != "tun_status_check" || st.LastSuccessAt == nil || st.SessionExpiresAt == nil {
					t.Fatalf("connected status missing tunnel metadata: %+v", st)
				}
			case <-ctx.Done():
				t.Fatal("timed out waiting for connected status")
			}

			close(closeNow)
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("run did not stop on definitive credential close")
			}

			final := tracker.Snapshot()
			if final.Phase != tc.wantPhase || final.ErrorCode != tc.wantErrCode {
				t.Fatalf("final status = (%s, %s), want (%s, %s)", final.Phase, final.ErrorCode, tc.wantPhase, tc.wantErrCode)
			}
			if final.LastSuccessAt == nil {
				t.Fatal("last_success_at was lost after terminal close")
			}
			diag := final.DiagnosticReport("Demo", "node_demo")
			if !strings.Contains(diag, "last_success_at:") || !strings.Contains(diag, tc.wantErrCode) {
				t.Fatalf("diagnostic report missing expected fields:\n%s", diag)
			}
			if strings.Contains(diag, "dc_life_secret") {
				t.Fatal("diagnostic report leaked credential secret")
			}
		})
	}
}

func TestServiceHealthReportedSeparatelyFromTunnel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var healthy atomic.Bool
	healthy.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if healthy.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upstream.Close()

	expires := time.Now().Add(time.Hour)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrica/agent/v1/tunnel" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("X-Matrica-Session-Expires-At", expires.UTC().Format(time.RFC3339))
		w.Header().Set("X-Matrica-Tunnel-Id", "tun_svc_health")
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
		_, _ = io.Copy(io.Discard, websocket.NetConn(ctx, socket, websocket.MessageBinary))
	}))
	defer gateway.Close()

	readyCh := make(chan TunnelStatus, 4)
	unhealthyCh := make(chan TunnelStatus, 4)
	tracker := NewStatusTracker(time.Now, func(st TunnelStatus) {
		if st.Phase == PhaseConnected && len(st.Services) == 1 {
			switch st.Services[0].Status {
			case "ready":
				select {
				case readyCh <- st:
				default:
				}
			case "not_ready":
				select {
				case unhealthyCh <- st:
				default:
				}
			}
		}
	})

	runCtx, stopRun := context.WithCancel(ctx)
	s := session.NewCredential(expires)
	done := make(chan error, 1)
	go func() {
		done <- RunWithConfig(runCtx, gateway.URL, DeviceCredential{
			ID: "cred_svc", Secret: "dc_svc_secret", ExpiresAt: expires, Session: &s,
		}, Config{
			Status:        tracker,
			ProbeInterval: 100 * time.Millisecond,
			Resources:     []Resource{{ID: "res_orders", URL: upstream.URL, HealthPath: "/health"}},
			GatewayTLS:    &tls.Config{RootCAs: gateway.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		})
	}()

	var stReady TunnelStatus
	select {
	case stReady = <-readyCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for ready service health")
	}
	if stReady.Services[0].LastSuccessAt == nil || stReady.Services[0].ErrorReason != "" {
		t.Fatalf("unexpected ready service health: %+v", stReady.Services[0])
	}

	// Break upstream while tunnel remains connected.
	healthy.Store(false)
	var stBad TunnelStatus
	select {
	case stBad = <-unhealthyCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for not_ready service health")
	}
	if stBad.Phase != PhaseConnected {
		t.Fatalf("tunnel phase changed when only local service failed: %s", stBad.Phase)
	}
	svc := stBad.Services[0]
	if svc.Status != "not_ready" || svc.ErrorReason != "http_status" || svc.LastSuccessAt == nil {
		t.Fatalf("expected preserved last_success_at and http_status error, got %+v", svc)
	}
	diag := stBad.DiagnosticReport("Orders", "node_orders")
	if !strings.Contains(diag, "tunnel_phase: connected") || !strings.Contains(diag, "status=not_ready") || !strings.Contains(diag, "error=http_status") {
		t.Fatalf("unexpected diagnostic output:\n%s", diag)
	}
	if strings.Contains(diag, "dc_svc_secret") {
		t.Fatal("diagnostic output leaked secret")
	}

	stopRun()
	<-done
}
