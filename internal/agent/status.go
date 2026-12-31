package agent

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// TunnelPhase represents the live lifecycle state of one profile's tunnel,
// derived directly from real Gateway responses and local stop controls.
type TunnelPhase string

const (
	PhaseStopped           TunnelPhase = "stopped"
	PhaseConnecting        TunnelPhase = "connecting"
	PhaseConnected         TunnelPhase = "connected"
	PhaseRetrying          TunnelPhase = "retrying"
	PhaseCredentialExpired TunnelPhase = "credential_expired"
	PhaseCredentialRevoked TunnelPhase = "credential_revoked"
	PhaseError             TunnelPhase = "error"
)

// ServiceHealth reports the health of one local service separately from the
// tunnel connection state. It never includes credentials or raw tokens.
type ServiceHealth struct {
	ID            string     `json:"id"`
	Name          string     `json:"name,omitempty"`
	Status        string     `json:"status"`
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
	LatencyMs     *int64     `json:"latency_ms,omitempty"`
	ErrorReason   string     `json:"error_reason,omitempty"`
}

// TunnelStatus is a secret-free diagnostic snapshot of a single tunnel
// connection and its local services.
type TunnelStatus struct {
	Phase            TunnelPhase     `json:"phase"`
	TunnelID         string          `json:"tunnel_id,omitempty"`
	ConnectedAt      *time.Time      `json:"connected_at,omitempty"`
	SessionExpiresAt *time.Time      `json:"session_expires_at,omitempty"`
	LastSuccessAt    *time.Time      `json:"last_success_at,omitempty"`
	RetryAttempt     int             `json:"retry_attempt,omitempty"`
	RetryDelayMs     int64           `json:"retry_delay_ms,omitempty"`
	NextRetryAt      *time.Time      `json:"next_retry_at,omitempty"`
	ErrorCode        string          `json:"error_code,omitempty"`
	ErrorMessage     string          `json:"error_message,omitempty"`
	UpdatedAt        time.Time       `json:"updated_at,omitempty"`
	Services         []ServiceHealth `json:"services,omitempty"`
}

// Label returns a human-readable Persian status label for the tunnel phase.
func (s TunnelStatus) Label() string {
	switch s.Phase {
	case PhaseConnecting:
		return "در حال اتصال"
	case PhaseConnected:
		return "تونل تأیید شد"
	case PhaseRetrying:
		if s.RetryDelayMs > 0 {
			sec := (s.RetryDelayMs + 500) / 1000
			if sec < 1 {
				sec = 1
			}
			return fmt.Sprintf("در انتظار تلاش مجدد (تلاش %d · فاصله %d ثانیه)", max(s.RetryAttempt, 1), sec)
		}
		return "در انتظار تلاش مجدد"
	case PhaseCredentialExpired:
		return "اعتبار منقضی شد"
	case PhaseCredentialRevoked:
		return "اعتبار لغو یا رد شد"
	case PhaseError:
		return "خطای اتصال"
	default:
		return "متوقف"
	}
}

// ServiceStatusLabel returns a human-readable Persian health label for a service.
func ServiceStatusLabel(status string) string {
	switch status {
	case "ready":
		return "سالم"
	case "not_ready":
		return "ناسالم"
	default:
		return "نامشخص"
	}
}

// ServiceReasonLabel translates a probe error code into a concise Persian cause.
func ServiceReasonLabel(reason string) string {
	switch reason {
	case "":
		return ""
	case "timeout":
		return "مهلت پاسخ تمام شد"
	case "connection_refused":
		return "اتصال به پورت محلی رد شد"
	case "connection_failed":
		return "برقراری اتصال محلی ممکن نشد"
	case "http_status":
		return "کد پاسخ سلامت ناموفق بود"
	default:
		return reason
	}
}

// DiagnosticReport formats a secret-free diagnostic summary containing the
// tunnel state, last successful connection time, error cause, and per-service
// health.
func (s TunnelStatus) DiagnosticReport(profileName, nodeID string) string {
	var b strings.Builder
	if profileName != "" {
		fmt.Fprintf(&b, "profile: %s\n", profileName)
	}
	if nodeID != "" {
		fmt.Fprintf(&b, "node_id: %s\n", nodeID)
	}
	phase := s.Phase
	if phase == "" {
		phase = PhaseStopped
	}
	fmt.Fprintf(&b, "tunnel_phase: %s\n", phase)
	if s.TunnelID != "" {
		fmt.Fprintf(&b, "tunnel_id: %s\n", s.TunnelID)
	}
	if s.LastSuccessAt != nil {
		fmt.Fprintf(&b, "last_success_at: %s\n", s.LastSuccessAt.UTC().Format(time.RFC3339))
	} else {
		fmt.Fprintf(&b, "last_success_at: none\n")
	}
	if s.Phase == PhaseRetrying {
		fmt.Fprintf(&b, "retry_attempt: %d\n", s.RetryAttempt)
		fmt.Fprintf(&b, "retry_delay_ms: %d\n", s.RetryDelayMs)
		if s.NextRetryAt != nil {
			fmt.Fprintf(&b, "next_retry_at: %s\n", s.NextRetryAt.UTC().Format(time.RFC3339))
		}
	}
	if s.ErrorCode != "" || s.ErrorMessage != "" {
		fmt.Fprintf(&b, "error_code: %s\n", s.ErrorCode)
		if s.ErrorMessage != "" {
			fmt.Fprintf(&b, "error_cause: %s\n", s.ErrorMessage)
		}
	}
	if !s.UpdatedAt.IsZero() {
		fmt.Fprintf(&b, "updated_at: %s\n", s.UpdatedAt.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(&b, "services: %d\n", len(s.Services))
	for _, svc := range s.Services {
		lastOK := "none"
		if svc.LastSuccessAt != nil {
			lastOK = svc.LastSuccessAt.UTC().Format(time.RFC3339)
		}
		line := fmt.Sprintf("  - id=%s", svc.ID)
		if svc.Name != "" {
			line += fmt.Sprintf(" name=%s", svc.Name)
		}
		line += fmt.Sprintf(" status=%s last_success_at=%s", svc.Status, lastOK)
		if svc.LatencyMs != nil {
			line += fmt.Sprintf(" latency_ms=%d", *svc.LatencyMs)
		}
		if svc.ErrorReason != "" {
			line += fmt.Sprintf(" error=%s", svc.ErrorReason)
		}
		b.WriteString(line + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// StatusTracker maintains thread-safe tunnel and per-service health diagnostics
// for one profile execution.
type StatusTracker struct {
	emitMu   sync.Mutex
	mu       sync.Mutex
	now      func() time.Time
	status   TunnelStatus
	services map[string]ServiceHealth
	onChange func(TunnelStatus)
}

func NewStatusTracker(now func() time.Time, onChange func(TunnelStatus)) *StatusTracker {
	if now == nil {
		now = time.Now
	}
	return &StatusTracker{
		now:      now,
		status:   TunnelStatus{Phase: PhaseStopped},
		services: make(map[string]ServiceHealth),
		onChange: onChange,
	}
}

func (t *StatusTracker) SetOnChange(fn func(TunnelStatus)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.onChange = fn
	t.mu.Unlock()
}

func (t *StatusTracker) Snapshot() TunnelStatus {
	if t == nil {
		return TunnelStatus{Phase: PhaseStopped}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snapshotLocked()
}

func (t *StatusTracker) snapshotLocked() TunnelStatus {
	cp := t.status
	if cp.Phase == "" {
		cp.Phase = PhaseStopped
	}
	if len(t.services) > 0 {
		cp.Services = make([]ServiceHealth, 0, len(t.services))
		for _, svc := range t.services {
			cp.Services = append(cp.Services, cloneServiceHealth(svc))
		}
		slices.SortFunc(cp.Services, func(a, b ServiceHealth) int {
			return strings.Compare(a.ID, b.ID)
		})
	} else {
		cp.Services = nil
	}
	cp.ConnectedAt = cloneTimePtr(cp.ConnectedAt)
	cp.SessionExpiresAt = cloneTimePtr(cp.SessionExpiresAt)
	cp.LastSuccessAt = cloneTimePtr(cp.LastSuccessAt)
	cp.NextRetryAt = cloneTimePtr(cp.NextRetryAt)
	return cp
}

func (t *StatusTracker) mutate(fn func()) {
	if t == nil {
		return
	}
	t.emitMu.Lock()
	defer t.emitMu.Unlock()
	t.mu.Lock()
	fn()
	t.status.UpdatedAt = t.now().UTC()
	cb := t.onChange
	var snap TunnelStatus
	if cb != nil {
		snap = t.snapshotLocked()
	}
	t.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

func (t *StatusTracker) setConnecting() {
	t.mutate(func() {
		t.status.Phase = PhaseConnecting
		t.status.NextRetryAt = nil
		t.status.RetryDelayMs = 0
	})
}

func (t *StatusTracker) setConnected(tunnelID string, expires time.Time) {
	t.mutate(func() {
		now := t.now().UTC()
		exp := expires.UTC()
		t.status.Phase = PhaseConnected
		t.status.TunnelID = tunnelID
		t.status.ConnectedAt = &now
		t.status.LastSuccessAt = &now
		if !exp.IsZero() {
			t.status.SessionExpiresAt = &exp
		}
		t.status.RetryAttempt = 0
		t.status.RetryDelayMs = 0
		t.status.NextRetryAt = nil
		t.status.ErrorCode = ""
		t.status.ErrorMessage = ""
	})
}

func (t *StatusTracker) setRetrying(attempt int, wait time.Duration, code, message string) {
	t.mutate(func() {
		now := t.now().UTC()
		next := now.Add(wait)
		t.status.Phase = PhaseRetrying
		t.status.TunnelID = ""
		t.status.ConnectedAt = nil
		t.status.RetryAttempt = attempt
		t.status.RetryDelayMs = wait.Milliseconds()
		t.status.NextRetryAt = &next
		t.status.ErrorCode = code
		t.status.ErrorMessage = message
	})
}

func (t *StatusTracker) SetStopped(clearError bool) {
	t.mutate(func() {
		t.status.Phase = PhaseStopped
		t.status.TunnelID = ""
		t.status.ConnectedAt = nil
		t.status.RetryAttempt = 0
		t.status.RetryDelayMs = 0
		t.status.NextRetryAt = nil
		if clearError {
			t.status.ErrorCode = ""
			t.status.ErrorMessage = ""
		}
	})
}

func (t *StatusTracker) SetTerminal(phase TunnelPhase, code, message string) {
	t.mutate(func() {
		t.status.Phase = phase
		t.status.TunnelID = ""
		t.status.ConnectedAt = nil
		t.status.RetryAttempt = 0
		t.status.RetryDelayMs = 0
		t.status.NextRetryAt = nil
		t.status.ErrorCode = code
		t.status.ErrorMessage = message
	})
}

func (t *StatusTracker) updateServices(resources []health, names map[string]string) {
	t.mutate(func() {
		seen := make(map[string]struct{}, len(resources))
		for _, r := range resources {
			if r.ID == "" {
				continue
			}
			seen[r.ID] = struct{}{}
			prev := t.services[r.ID]
			next := ServiceHealth{
				ID:            r.ID,
				Name:          prev.Name,
				Status:        r.Status,
				LastCheckedAt: cloneTimePtr(r.ObservedAt),
				LastSuccessAt: cloneTimePtr(prev.LastSuccessAt),
				ErrorReason:   r.Reason,
			}
			if name := names[r.ID]; name != "" {
				next.Name = name
			}
			if r.Latency != nil {
				lat := *r.Latency
				next.LatencyMs = &lat
			}
			if r.Status == "ready" && r.ObservedAt != nil {
				at := r.ObservedAt.UTC()
				next.LastSuccessAt = &at
				next.ErrorReason = ""
			}
			t.services[r.ID] = next
		}
		for id := range t.services {
			if _, ok := seen[id]; !ok {
				delete(t.services, id)
			}
		}
	})
}

func cloneTimePtr(ts *time.Time) *time.Time {
	if ts == nil {
		return nil
	}
	v := ts.UTC()
	return &v
}

func cloneServiceHealth(s ServiceHealth) ServiceHealth {
	out := s
	out.LastCheckedAt = cloneTimePtr(s.LastCheckedAt)
	out.LastSuccessAt = cloneTimePtr(s.LastSuccessAt)
	if s.LatencyMs != nil {
		v := *s.LatencyMs
		out.LatencyMs = &v
	}
	return out
}
