package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	probeInterval    = 5 * time.Second
	snapshotInterval = 30 * time.Second
	maxControlLine   = 64 << 10
)

type health struct {
	ID      string `json:"resource_id"`
	Status  string `json:"status"`
	Latency *int64 `json:"latency_ms,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

type healthReport struct {
	Type       string    `json:"type"`
	Resources  []health  `json:"resources"`
	ObservedAt time.Time `json:"observed_at"`
}

type probes struct {
	mu      sync.Mutex
	latest  healthReport
	changed chan struct{}
	done    chan struct{}
}

func validateReportCapacity(resources []resource) error {
	worst := healthReport{
		Type:       "resource_health",
		Resources:  make([]health, len(resources)),
		ObservedAt: time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC),
	}
	for i, entry := range resources {
		worst.Resources[i] = health{
			ID:     entry.id,
			Status: "unavailable",
			Reason: "connection_refused",
		}
	}
	line, err := json.Marshal(worst)
	if err != nil || len(line)+1 > maxControlLine {
		return errors.New("registered resources exceed control report size limit")
	}
	return nil
}

func (rt *Runtime) startProbes(ctx context.Context) *probes {
	p := &probes{changed: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		ticker := time.NewTicker(probeInterval)
		defer ticker.Stop()
		for {
			report := healthReport{Type: "resource_health", Resources: make([]health, len(rt.resources))}
			var pending sync.WaitGroup
			for i, entry := range rt.resources {
				pending.Add(1)
				go func(i int, entry resource) {
					defer pending.Done()
					report.Resources[i] = rt.probe(ctx, entry)
				}(i, entry)
			}
			pending.Wait()
			report.ObservedAt = time.Now().UTC()
			p.update(report)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return p
}

func (rt *Runtime) probe(ctx context.Context, entry resource) health {
	ctx, span := rt.tracer.Start(ctx, "agent.resource.probe")
	defer span.End()
	rt.count(ctx, "resource_probe")

	start := time.Now()
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", entry.address)
	switch {
	case err == nil:
		_ = conn.Close()
		latency := time.Since(start).Milliseconds()
		return health{ID: entry.id, Status: "ready", Latency: &latency}
	case errors.Is(err, syscall.ECONNREFUSED):
		return health{ID: entry.id, Status: "unavailable", Reason: "connection_refused"}
	default:
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return health{ID: entry.id, Status: "unavailable", Reason: "timeout"}
		}
		return health{ID: entry.id, Status: "unavailable", Reason: "connection_failed"}
	}
}

func (p *probes) update(report healthReport) {
	p.mu.Lock()
	defer p.mu.Unlock()
	changed := p.latest.Type == ""
	for i, previous := range p.latest.Resources {
		changed = changed || previous.Status != report.Resources[i].Status
	}
	p.latest = report
	if changed {
		close(p.changed)
		p.changed = make(chan struct{})
	}
}

func (p *probes) report(ctx context.Context, conn net.Conn) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer cancel()
		var buf [1]byte
		_, _ = conn.Read(buf[:])
	}()

	ticker := time.NewTicker(snapshotInterval)
	defer ticker.Stop()
	for {
		p.mu.Lock()
		report, changed := p.latest, p.changed
		p.mu.Unlock()
		if report.Type != "" {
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
		}
		select {
		case <-streamCtx.Done():
			return
		case <-changed:
		case <-ticker.C:
		}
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
	report        func(context.Context, net.Conn)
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
			l.report(l.ctx, conn)
			l.controlActive.Store(false)
			_ = conn.Close()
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
