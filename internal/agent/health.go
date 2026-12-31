package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const maxControlLine = 64 << 10

type health struct {
	ID                 string     `json:"resource_id"`
	Status             string     `json:"status"`
	DisplayURL         string     `json:"display_url,omitempty"`
	ObservedAt         *time.Time `json:"observed_at,omitempty"`
	Latency            *int64     `json:"latency_ms,omitempty"`
	Reason             string     `json:"reason,omitempty"`
	AssignmentRevision string     `json:"-"`
}

type healthReport struct {
	Type       string          `json:"type"`
	Device     *DeviceMetadata `json:"device,omitempty"`
	Resources  []health        `json:"resources"`
	ObservedAt time.Time       `json:"observed_at"`
}

// TunnelClose is a Gateway control notice for the authenticated session.
type TunnelClose struct {
	TunnelID  string
	Reason    string
	Retryable bool
}

func (e *TunnelClose) Error() string { return "Gateway closed the tunnel: " + e.Reason }

type controlMessage struct {
	Type      string `json:"type"`
	TunnelID  string `json:"tunnel_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Retryable *bool  `json:"retryable,omitempty"`
}

type probes struct {
	runtime          *Runtime
	mu               sync.Mutex
	latest           healthReport
	configVersion    uint64
	seq              uint64
	changed          chan struct{}
	done             chan struct{}
	snapshotInterval time.Duration
	now              func() time.Time
	// v2 selects the resource.readiness.v1 control protocol negotiated for
	// this tunnel session. It is fixed for the lifetime of the session.
	v2                  bool
	displayURLSupported bool

	synced           bool
	assignmentUpdate uint64
	assignments      map[string]probeAssignment
	assignCh         chan struct{}
}

type probeAssignment struct {
	revision string
	// membership identifies an uninterrupted presence in the assignment lists.
	membership uint64
}

func validateReportCapacity(resources []resource, device *DeviceMetadata) error {
	maxTime := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	maxLatency := int64(math.MaxInt64)
	worst := healthReport{
		Type:       "resource_health",
		Device:     device,
		Resources:  make([]health, len(resources)),
		ObservedAt: maxTime,
	}
	for i, entry := range resources {
		worst.Resources[i] = health{
			ID:         entry.id,
			Status:     "not_ready",
			DisplayURL: entry.displayURL,
			ObservedAt: &maxTime,
			Latency:    &maxLatency,
			Reason:     "connection_refused",
		}
	}
	line, err := json.Marshal(worst)
	if err != nil || len(line)+1 > maxControlLine {
		return errors.New("registered resources exceed control report size limit")
	}
	return nil
}

func (rt *Runtime) effectiveProbeInterval(v2 bool) time.Duration {
	if v2 && !rt.probeIntervalCustom {
		return readinessSampleInterval
	}
	return rt.probeInterval
}

func (rt *Runtime) startProbes(ctx context.Context) *probes {
	p := &probes{runtime: rt,
		changed:             make(chan struct{}),
		done:                make(chan struct{}),
		snapshotInterval:    rt.snapshotInterval,
		now:                 rt.now,
		v2:                  rt.readinessV2.Load(),
		displayURLSupported: rt.displayURLSupported.Load(),
		assignCh:            make(chan struct{}),
	}
	go func() {
		defer close(p.done)
		probeInterval := rt.effectiveProbeInterval(p.v2)
		var tick <-chan time.Time
		var timer *time.Timer
		if p.v2 {
			timer = time.NewTimer(probeInterval)
			timer.Stop()
			defer timer.Stop()
		} else {
			ticker := time.NewTicker(probeInterval)
			defer ticker.Stop()
			tick = ticker.C
		}

		type revisionBinding struct {
			probeAssignment
			probeURL string
		}
		type probeStamp struct {
			revision string
			probeURL string
			at       time.Time
		}
		var lastVersion uint64
		lastByID := make(map[string]health)
		boundByID := make(map[string]revisionBinding)
		probedByID := make(map[string]probeStamp)
		for {
			if ctx.Err() != nil {
				return
			}
			table, cfgCh := rt.currentRoutes()
			if table.version != lastVersion {
				if !p.v2 {
					lastByID = make(map[string]health)
				}
				lastVersion = table.version
			}

			var assignCh <-chan struct{}
			var activeAssignments map[string]probeAssignment
			if p.v2 {
				var synced bool
				synced, activeAssignments, assignCh = p.assignmentSnapshot()
				if !synced || len(activeAssignments) == 0 {
					select {
					case <-ctx.Done():
						return
					case <-cfgCh:
					case <-assignCh:
					}
					continue
				}
			}

			roundCtx, roundCancel := context.WithTimeout(ctx, rt.probeRoundTimeout)
			doneRound := make(chan struct{})
			go func() {
				select {
				case <-cfgCh:
					roundCancel()
				case <-assignCh:
					roundCancel()
				case <-doneRound:
				case <-ctx.Done():
					roundCancel()
				}
			}()

			results := make([]health, len(table.resources))
			unfinished := make([]bool, len(table.resources))
			sem := make(chan struct{}, rt.maxConcurrentProbes)
			var pending sync.WaitGroup
			aborted := false

			eligibleRev := func(entry resource) (string, bool) {
				if !p.v2 {
					return "", true
				}
				assignment, ok := activeAssignments[entry.id]
				if !ok {
					return "", false
				}
				if prev, exists := boundByID[entry.id]; exists {
					if prev.membership != assignment.membership {
						delete(lastByID, entry.id)
						delete(probedByID, entry.id)
					} else {
						revisionChanged := prev.revision != assignment.revision
						targetChanged := prev.probeURL != entry.probeURL
						// Keep the last matched pair until both sides of the change arrive.
						if revisionChanged != targetChanged {
							return "", false
						}
					}
				}
				boundByID[entry.id] = revisionBinding{probeAssignment: assignment, probeURL: entry.probeURL}
				return assignment.revision, true
			}

			var started []probeStamp
			var nextProbe time.Time
			if p.v2 {
				started = make([]probeStamp, len(table.resources))
			}
			schedule := func(at time.Time) {
				due := at.Add(probeInterval)
				if nextProbe.IsZero() || due.Before(nextProbe) {
					nextProbe = due
				}
			}
			for i, entry := range table.resources {
				assignRev, ok := eligibleRev(entry)
				if !ok {
					continue
				}
				if p.v2 {
					if stamp, seen := probedByID[entry.id]; seen &&
						stamp.revision == assignRev &&
						stamp.probeURL == entry.probeURL &&
						time.Now().Before(stamp.at.Add(probeInterval)) {
						schedule(stamp.at)
						if prev, hasPrev := lastByID[entry.id]; hasPrev && prev.AssignmentRevision == assignRev {
							results[i] = prev
						}
						continue
					}
				}
				if entry.probeURL == "" {
					results[i] = health{ID: entry.id, Status: "unknown", AssignmentRevision: assignRev}
					continue
				}
				select {
				case sem <- struct{}{}:
				case <-roundCtx.Done():
					aborted = true
				}
				if aborted {
					if p.v2 {
						schedule(time.Now())
					}
					for j := i; j < len(table.resources); j++ {
						jRev, jOK := eligibleRev(table.resources[j])
						if !jOK {
							continue
						}
						if table.resources[j].probeURL == "" {
							results[j] = health{ID: table.resources[j].id, Status: "unknown", AssignmentRevision: jRev}
						} else {
							unfinished[j] = true
						}
					}
					break
				}
				pending.Add(1)
				go func(idx int, res resource, rev string) {
					defer pending.Done()
					defer func() { <-sem }()
					if roundCtx.Err() != nil {
						unfinished[idx] = true
						return
					}
					if p.v2 {
						started[idx] = probeStamp{revision: rev, probeURL: res.probeURL, at: time.Now()}
					}
					h, ok := rt.probeHTTP(ctx, roundCtx, res)
					if ok {
						h.AssignmentRevision = rev
						results[idx] = h
					} else {
						unfinished[idx] = true
					}
				}(i, entry, assignRev)
			}
			pending.Wait()
			for i, stamp := range started {
				if !stamp.at.IsZero() {
					probedByID[table.resources[i].id] = stamp
					schedule(stamp.at)
				}
			}
			close(doneRound)
			roundCancel()

			if ctx.Err() != nil {
				return
			}
			if current := rt.routes.Load(); current == nil || current.version != table.version {
				continue
			}

			var oldest time.Time
			for i, entry := range table.resources {
				if unfinished[i] {
					if prev, ok := lastByID[entry.id]; ok {
						results[i] = prev
					} else {
						results[i] = health{ID: entry.id, Status: "unknown"}
					}
				} else if results[i].ObservedAt != nil {
					lastByID[entry.id] = results[i]
				}
				if results[i].ID != "" {
					results[i].DisplayURL = entry.displayURL
				}
				if results[i].ObservedAt != nil && (oldest.IsZero() || results[i].ObservedAt.Before(oldest)) {
					oldest = *results[i].ObservedAt
				}
			}
			if oldest.IsZero() {
				oldest = rt.now().UTC()
			}

			p.update(healthReport{
				Type:       "resource_health",
				Device:     rt.reportDevice(),
				Resources:  results,
				ObservedAt: oldest,
			}, table.version)

			if p.v2 {
				tick = nil
				if !nextProbe.IsZero() {
					timer.Reset(time.Until(nextProbe))
					tick = timer.C
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-cfgCh:
			case <-assignCh:
			case <-tick:
			}
			if p.v2 {
				timer.Stop()
			}
		}
	}()
	return p
}

func (rt *Runtime) probeHTTP(sessionCtx, roundCtx context.Context, entry resource) (health, bool) {
	if sessionCtx.Err() != nil || roundCtx.Err() != nil {
		return health{}, false
	}
	probeCtx, probeCancel := context.WithTimeout(roundCtx, rt.probeTimeout)
	defer probeCancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, entry.probeURL, nil)
	if err != nil {
		return health{}, false
	}
	start := rt.now()
	resp, err := rt.probeClient.Do(req)
	observedAt := rt.now().UTC()
	if sessionCtx.Err() != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return health{}, false
	}
	if err != nil {
		if roundCtx.Err() != nil {
			return health{}, false
		}
		if probeCtx.Err() == context.DeadlineExceeded {
			return health{ID: entry.id, Status: "not_ready", ObservedAt: &observedAt, Reason: "timeout"}, true
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return health{ID: entry.id, Status: "not_ready", ObservedAt: &observedAt, Reason: "connection_refused"}, true
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return health{ID: entry.id, Status: "not_ready", ObservedAt: &observedAt, Reason: "timeout"}, true
		}
		return health{ID: entry.id, Status: "not_ready", ObservedAt: &observedAt, Reason: "connection_failed"}, true
	}

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if sessionCtx.Err() != nil {
		return health{}, false
	}
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		latency := rt.now().Sub(start).Milliseconds()
		if latency < 0 {
			latency = 0
		}
		return health{ID: entry.id, Status: "ready", ObservedAt: &observedAt, Latency: &latency}, true
	}
	return health{ID: entry.id, Status: "not_ready", ObservedAt: &observedAt, Reason: "http_status"}, true
}

func (p *probes) update(report healthReport, configVersion uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if configVersion < p.configVersion {
		return
	}
	if configVersion == p.configVersion && !p.latest.ObservedAt.IsZero() && report.ObservedAt.Before(p.latest.ObservedAt) {
		return
	}
	changed := p.v2 || p.latest.Type == "" || configVersion != p.configVersion || len(p.latest.Resources) != len(report.Resources)
	if !changed {
		for i, previous := range p.latest.Resources {
			if previous.ID != report.Resources[i].ID || previous.Status != report.Resources[i].Status {
				changed = true
				break
			}
		}
	}
	p.latest = report
	p.configVersion = configVersion
	p.seq++
	if changed {
		close(p.changed)
		p.changed = make(chan struct{})
	}
	if p.runtime != nil && p.runtime.status != nil {
		resources := append([]health(nil), report.Resources...)
		names := p.runtime.local.names()
		p.runtime.status.updateServices(resources, names)
	}
}

func (p *probes) setAssignments(synced bool, next map[string]string) {
	p.mu.Lock()
	p.synced = synced
	if synced {
		p.assignmentUpdate++
		assignments := make(map[string]probeAssignment, len(next))
		for id, revision := range next {
			membership := p.assignmentUpdate
			if prev, ok := p.assignments[id]; ok {
				membership = prev.membership
			}
			assignments[id] = probeAssignment{revision: revision, membership: membership}
		}
		p.assignments = assignments
	}
	close(p.assignCh)
	p.assignCh = make(chan struct{})
	p.mu.Unlock()
}

func (p *probes) assignmentSnapshot() (bool, map[string]probeAssignment, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.synced, p.assignments, p.assignCh
}

func (p *probes) report(ctx context.Context, conn net.Conn, releaseSlot func(), onNotice func(CloseNotice)) {
	if p.v2 {
		p.reportV2(ctx, conn, releaseSlot, onNotice)
		return
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer cancel()
		scanner := bufio.NewScanner(conn)
		scanner.Buffer(make([]byte, 4096), maxControlLine)
		for scanner.Scan() {
			if streamCtx.Err() != nil {
				return
			}
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			var msg controlMessage
			if err := json.Unmarshal(line, &msg); err != nil {
				return
			}
			if msg.Type == "close_notice" {
				if msg.Retryable == nil || !isControlCloseReason(msg.Reason) {
					continue
				}
				if onNotice != nil {
					onNotice(CloseNotice{
						Type:      msg.Type,
						TunnelID:  msg.TunnelID,
						Reason:    msg.Reason,
						Retryable: *msg.Retryable,
					})
				}
				return
			}
		}
	}()

	defer func() {
		<-readDone
	}()
	defer func() {
		cancel()
		_ = conn.SetReadDeadline(time.Unix(1, 0))
		if releaseSlot != nil {
			releaseSlot()
		}
		_ = conn.Close()
	}()

	ticker := time.NewTicker(p.snapshotInterval)
	defer ticker.Stop()
	var lastSentSeq uint64
	forceSnapshot := true
	for {
		if streamCtx.Err() != nil {
			return
		}
		p.mu.Lock()
		report, seq, changed := p.latest, p.seq, p.changed
		p.mu.Unlock()

		if report.Type != "" && (forceSnapshot || seq != lastSentSeq) {
			if streamCtx.Err() != nil {
				return
			}
			line, err := json.Marshal(report)
			if err != nil || len(line)+1 > maxControlLine {
				return
			}
			if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
				return
			}
			if _, err := conn.Write(append(line, '\n')); err != nil {
				return
			}
			lastSentSeq = seq
			forceSnapshot = false
		}
		select {
		case <-streamCtx.Done():
			return
		case <-changed:
		case <-ticker.C:
			forceSnapshot = true
		}
	}
}

func isControlCloseReason(reason string) bool {
	if isDefinitiveCredentialReason(reason) {
		return true
	}
	switch reason {
	case "session_replaced", "gateway_going_away":
		return true
	default:
		return false
	}
}

const maxPendingPreambles = 32

type acceptedStream struct {
	conn net.Conn
	err  error
}

// streamListener classifies streams concurrently before handing HTTP streams
// to net/http. Control reporting runs independently of preamble reads.
type streamListener struct {
	net.Listener
	ctx           context.Context
	report        func(context.Context, net.Conn, func(), func(CloseNotice))
	onNotice      func(CloseNotice)
	accepted      chan acceptedStream
	acceptDone    chan struct{}
	controls      sync.WaitGroup
	controlActive atomic.Bool
}

func (l *streamListener) Accept() (net.Conn, error) {
	select {
	case stream, ok := <-l.accepted:
		if !ok {
			return nil, net.ErrClosed
		}
		return stream.conn, stream.err
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	}
}

func (l *streamListener) dispatch() {
	defer close(l.acceptDone)
	defer close(l.accepted)
	var pending sync.WaitGroup
	defer pending.Wait()
	slots := make(chan struct{}, maxPendingPreambles)
	for {
		select {
		case slots <- struct{}{}:
		case <-l.ctx.Done():
			return
		}

		conn, err := l.Listener.Accept()
		if err != nil {
			select {
			case l.accepted <- acceptedStream{err: err}:
			case <-l.ctx.Done():
			}
			<-slots
			if temporary, ok := err.(interface{ Temporary() bool }); ok && temporary.Temporary() {
				continue
			}
			return
		}

		pending.Add(1)
		go func() {
			defer pending.Done()
			defer func() { <-slots }()
			l.classify(conn)
		}()
	}
}

func (l *streamListener) classify(conn net.Conn) {
	stop := context.AfterFunc(l.ctx, func() { _ = conn.Close() })
	kind, err := readStreamType(conn)
	if err == nil && kind == 2 && l.controlActive.CompareAndSwap(false, true) {
		l.controls.Add(1)
		go func() {
			defer l.controls.Done()
			defer stop()
			l.report(l.ctx, conn, func() {
				l.controlActive.Store(false)
			}, l.onNotice)
		}()
		return
	}
	defer stop()
	if err == nil && kind == 1 {
		select {
		case l.accepted <- acceptedStream{conn: conn}:
			return
		case <-l.ctx.Done():
		}
	}
	_ = conn.Close()
}
