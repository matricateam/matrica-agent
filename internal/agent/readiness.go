package agent

import (
	"bufio"
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	capabilitiesHeader       = "X-Matrica-Capabilities"
	readinessCapability      = "resource.readiness.v1"
	displayURLCapability     = "resource.display_url.v1"
	maxAssignmentFrameBytes  = 65536
	readinessSampleInterval  = 15 * time.Second
	readinessSampleFreshness = 45 * time.Second
	readinessRetryMin        = time.Second
	readinessRetryMax        = 8 * time.Second

	kindReadinessReport      = "resource.readiness.v1"
	kindReadinessAssignments = "resource.readiness.assignments.v1"
	kindReadinessResult      = "resource.readiness.result.v1"
)

// readinessNegotiated reports whether the 101 response confirms the
// resource.readiness.v1 capability with a frame limit the Agent can honour.
// Unknown tokens and parameters are ignored. Without confirmation the session
// stays on the v1 control cycle.
func readinessNegotiated(h http.Header) bool {
	for _, value := range h.Values(capabilitiesHeader) {
		for _, token := range strings.Split(value, ",") {
			parts := strings.Split(token, ";")
			if strings.TrimSpace(parts[0]) != readinessCapability {
				continue
			}
			for _, param := range parts[1:] {
				key, val, ok := strings.Cut(strings.TrimSpace(param), "=")
				if !ok || strings.TrimSpace(key) != "max_assignment_frame_bytes" {
					continue
				}
				n, err := strconv.Atoi(strings.TrimSpace(val))
				if err == nil && n >= maxAssignmentFrameBytes {
					return true
				}
			}
		}
	}
	return false
}

// displayURLNegotiated reports whether the Gateway 101 response confirms
// support for display_url on resource.readiness.v1 reports.
func displayURLNegotiated(h http.Header) bool {
	for _, value := range h.Values(capabilitiesHeader) {
		for _, token := range strings.Split(value, ",") {
			parts := strings.Split(token, ";")
			if strings.TrimSpace(parts[0]) == displayURLCapability {
				return true
			}
		}
	}
	return false
}

type readinessReport struct {
	Kind               string          `json:"kind"`
	EventID            string          `json:"event_id"`
	ResourceID         string          `json:"resource_id"`
	AssignmentRevision string          `json:"assignment_revision"`
	SampledAt          string          `json:"sampled_at"`
	Status             string          `json:"status"`
	DisplayURL         string          `json:"display_url,omitempty"`
	Device             *DeviceMetadata `json:"device,omitempty"`
}

type readinessInbound struct {
	syncFields
	Type        string `json:"type"`
	Kind        string `json:"kind"`
	TunnelID    string `json:"tunnel_id"`
	Reason      string `json:"reason"`
	Retryable   *bool  `json:"retryable"`
	EventID     string `json:"event_id"`
	Outcome     string `json:"outcome"`
	Assignments *[]struct {
		ResourceID         string `json:"resource_id"`
		AssignmentRevision string `json:"assignment_revision"`
	} `json:"assignments"`
}

type pendingSample struct {
	report    readinessReport
	sampledAt time.Time
	sent      bool
	attempts  int
	nextSend  time.Time
}

type resourceAssignment struct {
	revision  string
	adoptedAt time.Time
}

func newEventID() string {
	var b [8]byte
	_, _ = crand.Read(b[:])
	return "evt_probe_" + hex.EncodeToString(b[:])
}

// reportV2 runs the resource.readiness.v1 control exchange on one control
// stream. Nothing is sampled or sent until the first complete assignment list
// arrives on this stream; every list replaces the previous one as a whole.
func (p *probes) reportV2(ctx context.Context, conn net.Conn, releaseSlot func(), onNotice func(CloseNotice)) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	inbound := make(chan readinessInbound, 16)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer cancel()
		scanner := bufio.NewScanner(conn)
		scanner.Buffer(make([]byte, 4096), maxAssignmentFrameBytes+1)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			if len(scanner.Bytes())+1 > maxAssignmentFrameBytes {
				return
			}
			var msg readinessInbound
			if err := json.Unmarshal(line, &msg); err != nil {
				return
			}
			if msg.Type == "close_notice" {
				if msg.Retryable == nil || !isControlCloseReason(msg.Reason) {
					continue
				}
				if onNotice != nil {
					onNotice(CloseNotice{Type: msg.Type, TunnelID: msg.TunnelID, Reason: msg.Reason, Retryable: *msg.Retryable})
				}
				return
			}
			select {
			case inbound <- msg:
			case <-streamCtx.Done():
				return
			}
		}
	}()
	defer func() { <-readDone }()
	defer func() {
		cancel()
		_ = conn.SetReadDeadline(time.Unix(1, 0))
		if releaseSlot != nil {
			releaseSlot()
		}
		_ = conn.Close()
	}()

	var (
		synced      bool
		assignments = map[string]resourceAssignment{}
		pending     = map[string]*pendingSample{}
		lastAt      = map[string]time.Time{}
		lastStatus  = map[string]string{}
	)
	defer p.setAssignments(false, nil)
	tunnelID, _ := ctx.Value(syncTunnelKey{}).(string)
	var local *LocalServices
	var decisions <-chan confirmation
	if p.runtime != nil && tunnelID != "" {
		local = p.runtime.local
	}
	if local != nil {
		decisions = local.begin(p.runtime)
		defer local.end(decisions)
	}
	write := func(r any) bool {
		line, err := json.Marshal(r)
		if err != nil || len(line)+1 > maxControlLine {
			return false
		}
		if conn.SetWriteDeadline(time.Now().Add(time.Second)) != nil {
			return false
		}
		_, err = conn.Write(append(line, '\n'))
		return err == nil
	}

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		if streamCtx.Err() != nil {
			return
		}
		now := p.now().UTC()
		if synced {
			p.mu.Lock()
			latest := p.latest
			p.mu.Unlock()
			for _, h := range latest.Resources {
				a, ok := assignments[h.ID]
				if !ok || h.ObservedAt == nil || (h.Status != "ready" && h.Status != "not_ready") {
					continue
				}
				if h.AssignmentRevision != a.revision {
					continue
				}
				at := h.ObservedAt.UTC().Truncate(time.Second)
				if !at.After(lastAt[h.ID]) {
					continue
				}
				if cur, ok := pending[h.ID]; ok && !at.After(cur.sampledAt) {
					continue
				}
				displayURL := ""
				var device *DeviceMetadata
				if p.displayURLSupported {
					displayURL = h.DisplayURL
					device = latest.Device
				}
				pending[h.ID] = &pendingSample{
					sampledAt: at,
					nextSend:  now,
					report: readinessReport{
						Kind: kindReadinessReport, EventID: newEventID(), ResourceID: h.ID,
						AssignmentRevision: h.AssignmentRevision, SampledAt: at.Format(time.RFC3339), Status: h.Status,
						DisplayURL: displayURL,
						Device:     device,
					},
				}
			}
			for id, s := range pending {
				if !s.sampledAt.Add(readinessSampleFreshness).After(now) {
					delete(pending, id)
					continue
				}
				if s.nextSend.After(now) {
					continue
				}
				if !write(s.report) {
					return
				}
				s.sent = true
				s.attempts++
				backoff := min(readinessRetryMin<<(s.attempts-1), readinessRetryMax)
				s.nextSend = now.Add(backoff)
			}
		}

		wait := time.Second
		for _, s := range pending {
			if d := s.nextSend.Sub(now); d > 0 && d < wait {
				wait = d
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
		p.mu.Lock()
		changed := p.changed
		p.mu.Unlock()
		select {
		case <-streamCtx.Done():
			return
		case <-changed:
		case <-timer.C:
		case d := <-decisions:
			if !write(d) {
				return
			}
		case msg := <-inbound:
			if local != nil && ((msg.Type == "resource.snapshot" && msg.TunnelID != tunnelID) || !local.receive(decisions, msg)) {
				return
			}
			switch msg.Kind {
			case kindReadinessAssignments:
				if msg.Assignments == nil {
					continue
				}
				next := make(map[string]resourceAssignment, len(*msg.Assignments))
				for _, a := range *msg.Assignments {
					if a.ResourceID == "" || a.AssignmentRevision == "" {
						continue
					}
					if prev, ok := assignments[a.ResourceID]; ok && prev.revision == a.AssignmentRevision {
						next[a.ResourceID] = prev
					} else {
						next[a.ResourceID] = resourceAssignment{revision: a.AssignmentRevision, adoptedAt: p.now().UTC()}
					}
				}
				for id, s := range pending {
					if cur, ok := next[id]; !ok || cur.revision != s.report.AssignmentRevision {
						delete(pending, id)
					}
				}
				for id := range lastAt {
					if cur, ok := next[id]; !ok || cur.revision != assignments[id].revision {
						delete(lastAt, id)
						delete(lastStatus, id)
					}
				}
				revMap := make(map[string]string, len(next))
				for id, a := range next {
					revMap[id] = a.revision
				}
				assignments, synced = next, true
				p.setAssignments(true, revMap)
			case kindReadinessResult:
				for id, s := range pending {
					if s.report.EventID != msg.EventID {
						continue
					}
					switch msg.Outcome {
					case "accepted", "duplicate", "rejected":
						lastAt[id] = s.sampledAt
						if msg.Outcome != "rejected" {
							lastStatus[id] = s.report.Status
						}
						delete(pending, id)
					case "retryable":
						// Keep event_id and content; retry on the backoff already scheduled.
					}
				}
			}
		}
	}
}
