package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/matricateam/matrica-agent/internal/session"
	"go.opentelemetry.io/otel/metric"
)

// Run connects to the configured Gateway and serves tunnels for a single
// credential issuance. Recovery starts a new Run with the new credential.
func Run(ctx context.Context, gateway string, credential DeviceCredential, resources []Resource) error {
	return RunWithConfig(ctx, gateway, credential, Config{Resources: resources})
}

func RunWithConfig(ctx context.Context, gateway string, credential DeviceCredential, cfg Config) error {
	return runWithGatewayConfig(ctx, gateway, credential, cfg, &http.Transport{
		TLSClientConfig:     cfg.GatewayTLS,
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSHandshakeTimeout: 3 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	})
}

func runWithGateway(ctx context.Context, gateway string, credential DeviceCredential, resources []Resource, transport *http.Transport) error {
	return runWithGatewayConfig(ctx, gateway, credential, Config{Resources: resources}, transport)
}

func runWithGatewayConfig(ctx context.Context, gateway string, credential DeviceCredential, cfg Config, transport *http.Transport) error {
	origin, err := gatewayOrigin(gateway)
	if err != nil {
		return err
	}
	if !v1IDPattern.MatchString(credential.ID) || credential.Secret == "" ||
		strings.TrimSpace(credential.Secret) != credential.Secret || strings.ContainsAny(credential.Secret, "\r\n") {
		return errors.New("tunnel requires a valid device credential")
	}
	if credential.Session == nil {
		if credential.ExpiresAt.IsZero() {
			return errors.New("device credential requires an expiration or session")
		}
		s := session.NewCredential(credential.ExpiresAt)
		credential.Session = &s
	} else if *credential.Session == (session.Credential{}) {
		return errors.New("device credential requires a non-zero session")
	}

	expired := &TunnelClose{Reason: "credential_expired"}
	var (
		runCtx context.Context
		stop   context.CancelFunc
	)
	if !credential.ExpiresAt.IsZero() {
		runCtx, stop = context.WithDeadlineCause(ctx, credential.ExpiresAt, expired)
	} else {
		runCtx, stop = context.WithCancel(ctx)
	}
	defer stop()
	if runCtx.Err() != nil {
		cause := context.Cause(runCtx)
		if errors.Is(cause, expired) {
			cfg.Status.SetTerminal(PhaseCredentialExpired, "credential_expired", "اعتبار دستگاه منقضی شده است")
		} else if errors.Is(ctx.Err(), context.Canceled) {
			cfg.Status.SetStopped(true)
		}
		return cause
	}
	if !credential.Session.CanAttempt(time.Now()) {
		cfg.Status.SetTerminal(PhaseCredentialExpired, "credential_expired", "اعتبار دستگاه منقضی شده است")
		return expired
	}

	opts := defaultTelemetryOptions()
	opts.transport = transport.Clone()
	telemetryOrigin := origin.String()
	if cfg.CollectorURL != "" {
		if cfg.CollectorTLS == nil || len(cfg.CollectorTLS.Certificates) == 0 {
			return errors.New("direct OTLP requires a client certificate")
		}
		opts.direct = true
		opts.transport = &http.Transport{
			TLSClientConfig:     cfg.CollectorTLS.Clone(),
			DialContext:         (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
			TLSHandshakeTimeout: 3 * time.Second,
			IdleConnTimeout:     30 * time.Second,
		}
		opts.transport.TLSClientConfig.MinVersion = max(opts.transport.TLSClientConfig.MinVersion, tls.VersionTLS12)
		telemetryOrigin = cfg.CollectorURL
	}
	tel, err := newTelemetry(runCtx, telemetryOrigin, credential, opts)
	if err != nil {
		return err
	}
	defer func() {
		tel.stop(nil)
		shutdown, cancel := context.WithTimeout(context.Background(), exportBudget)
		defer cancel()
		_ = tel.Shutdown(shutdown)
	}()

	cfg.Traces = tel.Traces
	cfg.Metrics = tel.Metrics
	cfg.Credential = credential.Session
	rt, err := NewWithConfig(cfg)
	if err != nil {
		return err
	}
	if opts.direct {
		_, err := tel.Metrics.Meter("matrica.agent").Int64ObservableGauge(
			"matrica.agent.gateway.tunnel.connected",
			metric.WithInt64Callback(func(_ context.Context, observer metric.Int64Observer) error {
				var connected int64
				if rt.Connected() {
					connected = 1
				}
				observer.Observe(connected)
				return nil
			}),
		)
		if err != nil {
			return err
		}
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport, CheckRedirect: refuseRedirect}
	headers := make(http.Header)
	headers.Set("X-Matrica-Protocol-Version", "1")
	headers.Set(capabilitiesHeader, readinessCapability+";max_assignment_frame_bytes="+strconv.Itoa(maxAssignmentFrameBytes))
	if cfg.Local != nil {
		headers.Set(capabilitiesHeader, headers.Get(capabilitiesHeader)+", client-sync.v2")
	}
	headers.Set("X-Matrica-Credential-Id", credential.ID)
	headers.Set("Authorization", "Bearer "+credential.Secret)
	setDeviceMetadataHeaders(headers, cfg.Device)
	origin.Path = "/_matrica/agent/v1/tunnel"

	loopCtx := runCtx
	if !opts.direct {
		loopCtx = tel.ctx
	}
	delay := time.Second
	retryAttempt := 0
	for loopCtx.Err() == nil && credential.Session.CanAttempt(time.Now()) {
		start := time.Now()
		res, err := rt.connect(loopCtx, origin.String(), client, headers, credential.Session)
		noResponse := errors.Is(err, errGatewayUnreachable)
		if err != nil && !noResponse {
			if errors.Is(err, errCredentialRejected) {
				credential.Session.Reject()
				tel.stop(errCredentialRejected)
				rt.status.SetTerminal(PhaseCredentialRevoked, "credential_revoked", "اعتبار دستگاه توسط درگاه رد شد")
			} else if errors.Is(err, ErrNodeAccessDenied) {
				credential.Session.Reject()
				tel.stop(ErrNodeAccessDenied)
				rt.status.SetTerminal(PhaseCredentialRevoked, "access_denied", "دسترسی این دستگاه توسط درگاه رد شد")
			} else {
				var notice *TunnelClose
				if errors.As(err, &notice) {
					if !notice.Retryable && isDefinitiveCredentialReason(notice.Reason) {
						credential.Session.Reject()
						if isAccessDeniedReason(notice.Reason) {
							tel.stop(ErrNodeAccessDenied)
						} else {
							tel.stop(errCredentialRejected)
						}
					}
					if notice.Reason == "credential_expired" {
						rt.status.SetTerminal(PhaseCredentialExpired, notice.Reason, "اعتبار دستگاه منقضی شده است")
					} else if isDefinitiveCredentialReason(notice.Reason) {
						rt.status.SetTerminal(PhaseCredentialRevoked, notice.Reason, describeCloseReason(notice.Reason))
					} else {
						rt.status.SetTerminal(PhaseError, notice.Reason, describeCloseReason(notice.Reason))
					}
				} else {
					rt.status.SetTerminal(PhaseError, "gateway_error", err.Error())
				}
			}
			return err
		}
		if cause := context.Cause(loopCtx); cause != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				rt.status.SetStopped(true)
			} else if errors.Is(cause, expired) {
				rt.status.SetTerminal(PhaseCredentialExpired, "credential_expired", "اعتبار دستگاه منقضی شده است")
			} else if errors.Is(cause, errCredentialRejected) {
				rt.status.SetTerminal(PhaseCredentialRevoked, "credential_revoked", "اعتبار دستگاه توسط درگاه رد شد")
			} else if errors.Is(cause, ErrNodeAccessDenied) {
				rt.status.SetTerminal(PhaseCredentialRevoked, "access_denied", "دسترسی این دستگاه توسط درگاه رد شد")
			}
			return cause
		}
		if !credential.Session.CanAttempt(time.Now()) {
			rt.status.SetTerminal(PhaseCredentialExpired, "credential_expired", "اعتبار دستگاه منقضی شده است")
			return expired
		}
		if time.Since(start) >= 30*time.Second || res.wasConnected {
			delay = time.Second
			retryAttempt = 0
		}
		retryAttempt++
		wait := reconnectWait(delay, res.retryAfter, noResponse)
		code, message := res.retryCode, res.retryMessage
		if noResponse {
			code = "gateway_unreachable"
			message = "پاسخی از درگاه دریافت نشد"
		} else if code == "" {
			code = "tunnel_disconnected"
			message = "اتصال تونل قطع شد"
		}
		rt.status.setRetrying(retryAttempt, wait, code, message)
		timer := time.NewTimer(wait)
		select {
		case <-loopCtx.Done():
			timer.Stop()
		case <-timer.C:
		}
		delay = min(2*delay, 30*time.Second)
	}
	if cause := context.Cause(loopCtx); cause != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			rt.status.SetStopped(true)
		} else if errors.Is(cause, expired) {
			rt.status.SetTerminal(PhaseCredentialExpired, "credential_expired", "اعتبار دستگاه منقضی شده است")
		} else if errors.Is(cause, errCredentialRejected) {
			rt.status.SetTerminal(PhaseCredentialRevoked, "credential_revoked", "اعتبار دستگاه توسط درگاه رد شد")
		} else if errors.Is(cause, ErrNodeAccessDenied) {
			rt.status.SetTerminal(PhaseCredentialRevoked, "access_denied", "دسترسی این دستگاه توسط درگاه رد شد")
		}
		return cause
	}
	if !credential.Session.CanAttempt(time.Now()) {
		rt.status.SetTerminal(PhaseCredentialExpired, "credential_expired", "اعتبار دستگاه منقضی شده است")
		return expired
	}
	rt.status.SetStopped(true)
	return nil
}

var errGatewayUnreachable = errors.New("no HTTP response from gateway")

func reconnectWait(delay, retryAfter time.Duration, noResponse bool) time.Duration {
	// A network interruption can outlast the first few attempts. Keep a
	// jittered 4–5s polling window while offline, without shortening an
	// explicit server delay or changing backoff after an HTTP response.
	if noResponse {
		delay = min(delay, 4*time.Second)
	}
	jitter := time.Duration(rand.Int64N(int64(delay / 4)))
	return max(retryAfter, min(delay+jitter, 30*time.Second))
}

const (
	tunnelSubprotocol    = "matrica-tunnel.v1"
	deviceHostnameHeader = "X-Matrica-Device-Hostname"
	deviceOSHeader       = "X-Matrica-Device-OS"
	deviceArchHeader     = "X-Matrica-Device-Arch"
	agentVersionHeader   = "X-Matrica-Agent-Version"
)

func setDeviceMetadataHeaders(headers http.Header, device DeviceMetadata) {
	set := func(name, value string) {
		value = strings.TrimSpace(value)
		if value == "" || strings.ContainsAny(value, "\r\n") {
			return
		}
		headers.Set(name, value)
	}
	set(deviceHostnameHeader, device.Hostname)
	set(deviceOSHeader, device.OS)
	set(deviceArchHeader, device.Arch)
	set(agentVersionHeader, device.AgentVersion)
}

type connectResult struct {
	retryAfter   time.Duration
	retryCode    string
	retryMessage string
	wasConnected bool
}

func describeCloseReason(reason string) string {
	switch reason {
	case "credential_revoked":
		return "اعتبار دستگاه لغو شده است"
	case "credential_expired":
		return "اعتبار دستگاه منقضی شده است"
	case "credential_invalid":
		return "اعتبار دستگاه معتبر نیست"
	case "node_disabled":
		return "این دستگاه در داشبورد غیرفعال است"
	case "workspace_unbound":
		return "این دستگاه به فضای کاری تخصیص ندارد"
	case "session_replaced":
		return "نشست جدید این دستگاه جایگزین نشست فعلی شد"
	case "gateway_going_away":
		return "درگاه در حال راه‌اندازی مجدد است"
	default:
		return reason
	}
}

func (rt *Runtime) connect(ctx context.Context, endpoint string, client *http.Client, headers http.Header, credSession *session.Credential) (connectResult, error) {
	if !credSession.CanAttempt(time.Now()) {
		return connectResult{}, &TunnelClose{Reason: "credential_expired"}
	}
	rt.status.setConnecting()
	handshake, cancel := context.WithTimeout(ctx, 5*time.Second)
	socket, response, err := websocket.Dial(handshake, endpoint, &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: headers, Subprotocols: []string{tunnelSubprotocol},
	})
	cancel()
	if err != nil {
		if response == nil {
			return connectResult{}, errGatewayUnreachable
		}
		if response.Body != nil {
			defer response.Body.Close()
		}
		switch response.StatusCode {
		case http.StatusUnauthorized:
			credSession.Reject()
			return connectResult{}, errCredentialRejected
		case http.StatusForbidden:
			credSession.Reject()
			if reason := readForbiddenReason(response.Body); reason != "" {
				return connectResult{}, &TunnelClose{Reason: reason}
			}
			return connectResult{}, ErrNodeAccessDenied
		case http.StatusUpgradeRequired:
			return connectResult{}, errors.New("Gateway denied the tunnel")
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			code, msg := "gateway_unavailable", "درگاه موقتاً در دسترس نیست"
			if response.StatusCode == http.StatusTooManyRequests {
				code, msg = "gateway_rate_limited", "محدودیت نرخ درگاه"
			}
			retryAfter, ok := parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
			if !ok {
				return connectResult{retryCode: code, retryMessage: msg}, nil
			}
			return connectResult{retryAfter: retryAfter, retryCode: code, retryMessage: msg}, nil
		default:
			return connectResult{}, errors.New("Gateway did not accept the tunnel protocol")
		}
	}
	defer socket.CloseNow()
	if socket.Subprotocol() != tunnelSubprotocol {
		return connectResult{}, errors.New("Gateway did not negotiate the tunnel protocol")
	}
	expires, err := time.Parse(time.RFC3339, response.Header.Get("X-Matrica-Session-Expires-At"))
	if err != nil || !time.Now().Before(expires) {
		return connectResult{}, errors.New("Gateway returned an invalid session expiration")
	}
	sessionCtx, endSession := context.WithDeadline(ctx, expires)
	defer endSession()
	conf := yamux.DefaultConfig()
	conf.KeepAliveInterval = 15 * time.Second
	conf.ConnectionWriteTimeout = 30 * time.Second
	conf.StreamOpenTimeout = 5 * time.Second
	conf.LogOutput = io.Discard

	closeCode := &atomic.Int32{}
	closeCode.Store(-1)
	mux, err := yamux.Server(tunnelTransport{
		ReadWriter: websocket.NetConn(sessionCtx, socket, websocket.MessageBinary),
		close:      socket.CloseNow,
		closeCode:  closeCode,
	}, conf)
	if err != nil {
		return connectResult{}, errors.New("could not initialize the tunnel multiplexer")
	}
	defer mux.Close()

	tunnelID := response.Header.Get("X-Matrica-Tunnel-Id")
	if rt.local != nil {
		for _, line := range response.Header.Values(capabilitiesHeader) {
			for _, capability := range strings.Split(line, ",") {
				if strings.TrimSpace(capability) == "client-sync.v2" {
					sessionCtx = context.WithValue(sessionCtx, syncTunnelKey{}, tunnelID)
				}
			}
		}
	}
	rt.readinessV2.Store(readinessNegotiated(response.Header))
	defer rt.readinessV2.Store(false)
	rt.displayURLSupported.Store(displayURLNegotiated(response.Header))
	defer rt.displayURLSupported.Store(false)
	rt.status.setConnected(tunnelID, expires)
	err = rt.Serve(sessionCtx, mux)
	var notice *TunnelClose
	if errors.As(err, &notice) {
		if !notice.Retryable || notice.Reason != "gateway_going_away" {
			return connectResult{wasConnected: true}, notice
		}
		return connectResult{wasConnected: true, retryCode: notice.Reason, retryMessage: describeCloseReason(notice.Reason)}, nil
	}
	code := websocket.CloseStatus(err)
	if code == -1 {
		code = websocket.StatusCode(closeCode.Load())
	}
	switch code {
	case 4401:
		return connectResult{wasConnected: true}, &TunnelClose{Reason: "credential_revoked"}
	case 4402:
		return connectResult{wasConnected: true}, &TunnelClose{Reason: "credential_expired"}
	case 4409:
		return connectResult{wasConnected: true}, &TunnelClose{Reason: "session_replaced"}
	default:
		return connectResult{wasConnected: true, retryCode: "tunnel_disconnected", retryMessage: "اتصال تونل قطع شد"}, nil
	}
}

type tunnelTransport struct {
	io.ReadWriter
	close     func() error
	closeCode *atomic.Int32
}

func (t tunnelTransport) Read(p []byte) (int, error) {
	n, err := t.ReadWriter.Read(p)
	if err != nil && t.closeCode != nil {
		if code := websocket.CloseStatus(err); code != -1 {
			t.closeCode.CompareAndSwap(-1, int32(code))
		}
	}
	return n, err
}

func (t tunnelTransport) Close() error { return t.close() }

func isAccessDeniedReason(reason string) bool {
	return reason == "node_disabled" || reason == "workspace_unbound"
}

func readForbiddenReason(body io.Reader) string {
	if body == nil {
		return ""
	}
	var payload struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(io.LimitReader(body, 4096)).Decode(&payload) == nil && isAccessDeniedReason(payload.Code) {
		return payload.Code
	}
	return ""
}
