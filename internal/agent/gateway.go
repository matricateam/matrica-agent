package agent

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

// DeviceCredential is one issuance for an enrolled device.
type DeviceCredential struct {
	ID        string
	Secret    string
	ExpiresAt time.Time
}

// Run connects to the configured Gateway and serves tunnels for a single
// credential issuance. Recovery starts a new Run with the new credential.
func Run(ctx context.Context, gateway string, credential DeviceCredential, resources []Resource) error {
	return runWithGateway(ctx, gateway, credential, resources, &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSHandshakeTimeout: 3 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	})
}

func runWithGateway(ctx context.Context, gateway string, credential DeviceCredential, resources []Resource, transport *http.Transport) error {
	origin, err := gatewayOrigin(gateway)
	if err != nil {
		return err
	}
	expired := &TunnelClose{Reason: "credential_expired"}
	ctx, stop := context.WithDeadlineCause(ctx, credential.ExpiresAt, expired)
	defer stop()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	telemetry, err := newTelemetry(ctx, origin.String(), credential.ID, credential.Secret, transport.Clone())
	if err != nil {
		return err
	}
	defer func() {
		telemetry.stop(nil)
		shutdown, cancel := context.WithTimeout(context.Background(), exportBudget)
		defer cancel()
		_ = telemetry.Shutdown(shutdown)
	}()
	rt, err := New(resources, telemetry.Traces, telemetry.Metrics)
	if err != nil {
		return err
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: refuseRedirect}
	headers := make(http.Header)
	headers.Set("X-Matrica-Protocol-Version", "1")
	headers.Set("X-Matrica-Credential-Id", credential.ID)
	headers.Set("Authorization", "Bearer "+credential.Secret)
	origin.Path = "/_matrica/agent/v1/tunnel"

	ctx = telemetry.ctx
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		retryAfter, err := rt.connect(ctx, origin.String(), client, headers)
		if err != nil {
			return err
		}
		if time.Since(start) >= 30*time.Second {
			delay = time.Second
		}
		jitter := time.Duration(rand.Int64N(int64(delay / 4)))
		timer := time.NewTimer(max(retryAfter, min(delay+jitter, 30*time.Second)))
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		delay = min(2*delay, 30*time.Second)
	}
	return context.Cause(ctx)
}

const tunnelSubprotocol = "matrica-tunnel.v1"

func (rt *Runtime) connect(ctx context.Context, endpoint string, client *http.Client, headers http.Header) (time.Duration, error) {
	handshake, cancel := context.WithTimeout(ctx, 5*time.Second)
	socket, response, err := websocket.Dial(handshake, endpoint, &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: headers, Subprotocols: []string{tunnelSubprotocol},
	})
	cancel()
	if err != nil {
		if response == nil {
			return 0, nil
		}
		if response.Body != nil {
			defer response.Body.Close()
		}
		switch response.StatusCode {
		case http.StatusUnauthorized:
			return 0, errCredentialRejected
		case http.StatusForbidden:
			return 0, errors.New("Gateway denied the tunnel")
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			seconds, _ := retryAfterSeconds(response.Header.Get("Retry-After"), time.Now())
			return time.Duration(seconds) * time.Second, nil
		default:
			return 0, errors.New("Gateway did not accept the tunnel protocol")
		}
	}
	defer socket.CloseNow()
	if socket.Subprotocol() != tunnelSubprotocol {
		return 0, errors.New("Gateway did not negotiate the tunnel protocol")
	}
	expires, err := time.Parse(time.RFC3339, response.Header.Get("X-Matrica-Session-Expires-At"))
	if err != nil || !time.Now().Before(expires) {
		return 0, errors.New("Gateway returned an invalid session expiration")
	}
	sessionCtx, endSession := context.WithDeadline(ctx, expires)
	defer endSession()
	conf := yamux.DefaultConfig()
	conf.KeepAliveInterval = 15 * time.Second
	conf.ConnectionWriteTimeout = 30 * time.Second
	conf.StreamOpenTimeout = 5 * time.Second
	conf.LogOutput = io.Discard
	mux, err := yamux.Server(tunnelTransport{
		ReadWriter: websocket.NetConn(sessionCtx, socket, websocket.MessageBinary), close: socket.CloseNow,
	}, conf)
	if err != nil {
		return 0, errors.New("could not initialize the tunnel multiplexer")
	}
	defer mux.Close()
	err = rt.Serve(sessionCtx, mux)
	var notice *TunnelClose
	if errors.As(err, &notice) {
		if !notice.Retryable || notice.Reason != "gateway_going_away" {
			return 0, notice
		}
		return 0, nil
	}
	switch websocket.CloseStatus(err) {
	case 4401:
		return 0, &TunnelClose{Reason: "credential_revoked"}
	case 4402:
		return 0, &TunnelClose{Reason: "credential_expired"}
	case 4409:
		return 0, &TunnelClose{Reason: "session_replaced"}
	default:
		return 0, nil
	}
}

type tunnelTransport struct {
	io.ReadWriter
	close func() error
}

func (t tunnelTransport) Close() error { return t.close() }
