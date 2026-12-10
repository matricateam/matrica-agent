package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/matricateam/matrica-agent/internal/session"
)

func TestHTTPReadinessTransitionsAndUnknownWithoutHealthPath(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var healthStatus atomic.Int32
	healthStatus.Store(http.StatusOK)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(int(healthStatus.Load()))
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	var noProbeHits atomic.Int32
	noProbe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		noProbeHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer noProbe.Close()

	rt, err := NewWithConfig(Config{
		Resources: []Resource{
			{ID: "api", URL: api.URL, HealthPath: "/healthz"},
			{ID: "no-probe", URL: noProbe.URL},
		},
		ProbeInterval:     25 * time.Millisecond,
		SnapshotInterval:  time.Second,
		ProbeTimeout:      200 * time.Millisecond,
		ProbeRoundTimeout: 400 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	ctrl, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	deadline, _ := ctx.Deadline()
	_ = ctrl.SetDeadline(deadline)
	if _, err := ctrl.Write([]byte{'M', 'T', 1, 2}); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(ctrl)

	waitStatus := func(want string) {
		t.Helper()
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatal(err)
			}
			var rep healthReport
			if err := json.Unmarshal(line, &rep); err != nil {
				t.Fatal(err)
			}
			if len(rep.Resources) != 2 || rep.Resources[1].ID != "no-probe" || rep.Resources[1].Status != "unknown" {
				t.Fatalf("unexpected no-probe readiness: %+v", rep.Resources)
			}
			if !rt.Connected() {
				t.Fatal("tunnel unexpectedly disconnected during readiness transition")
			}
			if rep.Resources[0].Status == want {
				return
			}
		}
	}

	waitStatus("ready")
	healthStatus.Store(http.StatusServiceUnavailable)
	waitStatus("not_ready")
	healthStatus.Store(http.StatusOK)
	waitStatus("ready")

	if hits := noProbeHits.Load(); hits != 0 {
		t.Fatalf("resource without HealthPath received %d probe hits, want 0", hits)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCloseNoticeRevokesCredentialAndTransientDropAllowsReconnect(t *testing.T) {
	t.Run("definitive_close_notice", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		cred := session.NewCredential(time.Now().Add(time.Hour))
		notices := make(chan CloseNotice, 1)

		rt, err := NewWithConfig(Config{
			Credential: &cred,
			OnCloseNotice: func(n CloseNotice) {
				notices <- n
			},
			ProbeInterval:    50 * time.Millisecond,
			SnapshotInterval: time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		tunnel, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer tunnel.Close()
		done := make(chan error, 1)
		go func() { done <- rt.Serve(ctx, tunnel) }()

		ctrl, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer ctrl.Close()
		deadline, _ := ctx.Deadline()
		_ = ctrl.SetDeadline(deadline)
		if _, err := ctrl.Write([]byte{'M', 'T', 1, 2}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(ctrl, `{"type":"close_notice","tunnel_id":"tun_demo_21","reason":"credential_revoked"}`+"\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(ctrl, `{"type":"close_notice","tunnel_id":"tun_demo_21","reason":"credential_revoked","retryable":false}`+"\n"); err != nil {
			t.Fatal(err)
		}

		select {
		case err := <-done:
			var tc *TunnelClose
			if !errors.As(err, &tc) || tc.TunnelID != "tun_demo_21" || tc.Reason != "credential_revoked" || tc.Retryable {
				t.Fatalf("Serve error = %v, want *TunnelClose(tun_demo_21, credential_revoked, retryable=false)", err)
			}
		case <-ctx.Done():
			t.Fatal("Serve did not exit after close_notice")
		}
		select {
		case n := <-notices:
			if n.Reason != "credential_revoked" || n.Retryable || n.TunnelID != "tun_demo_21" {
				t.Fatalf("unexpected notice: %+v", n)
			}
		case <-ctx.Done():
			t.Fatal("OnCloseNotice was not called")
		}
		if cred.CanAttempt(time.Now()) {
			t.Fatal("credential must be rejected after non-retryable credential_revoked close_notice")
		}
		if rt.Connected() {
			t.Fatal("Runtime stayed connected after close_notice")
		}
	})

	t.Run("transient_drop", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		cred := session.NewCredential(time.Now().Add(time.Hour))
		rt, err := NewWithConfig(Config{
			Credential:       &cred,
			ProbeInterval:    50 * time.Millisecond,
			SnapshotInterval: time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		tunnel, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- rt.Serve(ctx, tunnel) }()

		for !rt.Connected() {
			select {
			case <-ctx.Done():
				t.Fatal("runtime did not enter connected state")
			default:
				time.Sleep(5 * time.Millisecond)
			}
		}
		_ = tunnel.Close()
		if err := <-done; err != nil {
			t.Fatalf("Serve error = %v", err)
		}
		if !cred.CanAttempt(time.Now()) {
			t.Fatal("transient tunnel drop must keep credential eligible for reconnect")
		}
	})
}

func TestProbeConcurrencyCapAndRoundDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
	)
	slowAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			select {
			case <-time.After(60 * time.Millisecond):
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer slowAPI.Close()

	fastAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer fastAPI.Close()

	resources := []Resource{{ID: "fast", URL: fastAPI.URL}}
	for i := 0; i < 12; i++ {
		resources = append(resources, Resource{
			ID:         fmt.Sprintf("slow_%02d", i),
			URL:        slowAPI.URL,
			HealthPath: "/healthz",
		})
	}

	rt, err := NewWithConfig(Config{
		Resources:           resources,
		MaxConcurrentProbes: 3,
		ProbeTimeout:        200 * time.Millisecond,
		ProbeRoundTimeout:   140 * time.Millisecond,
		ProbeInterval:       5 * time.Second,
		SnapshotInterval:    10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	ctrl, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	deadline, _ := ctx.Deadline()
	_ = ctrl.SetDeadline(deadline)
	if _, err := ctrl.Write([]byte{'M', 'T', 1, 2}); err != nil {
		t.Fatal(err)
	}

	// Normal HTTP request succeeds promptly while bounded probes are running.
	httpConn, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = httpConn.SetDeadline(deadline)
	if _, err := io.WriteString(httpConn, "MT\x01\x01GET / HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: fast\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(httpConn), nil)
	_ = httpConn.Close()
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("HTTP status = %d, want 202", resp.StatusCode)
	}

	line, err := bufio.NewReader(ctrl).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var rep healthReport
	if err := json.Unmarshal(line, &rep); err != nil {
		t.Fatal(err)
	}
	if peak := maxInFlight.Load(); peak > 3 {
		t.Fatalf("peak concurrent probes = %d, want <= 3", peak)
	}
	unknownCount := 0
	for _, item := range rep.Resources {
		if item.ID == "fast" {
			continue
		}
		if item.Status == "unknown" {
			unknownCount++
			if item.ObservedAt != nil {
				t.Fatalf("unfinished probe %s fabricated an ObservedAt %v", item.ID, item.ObservedAt)
			}
		}
	}
	if unknownCount == 0 {
		t.Fatalf("expected some probes unfinished at round deadline to remain unknown, got %+v", rep.Resources)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPerResourceObservedAtAndOldestGroupTimestamp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	fastHealth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer fastHealth.Close()

	slowHealth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer slowHealth.Close()

	rt, err := NewWithConfig(Config{
		Resources: []Resource{
			{ID: "fast", URL: fastHealth.URL, HealthPath: "/healthz"},
			{ID: "slow", URL: slowHealth.URL, HealthPath: "/healthz"},
		},
		ProbeInterval:     5 * time.Second,
		SnapshotInterval:  10 * time.Second,
		ProbeTimeout:      500 * time.Millisecond,
		ProbeRoundTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	ctrl, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	deadline, _ := ctx.Deadline()
	_ = ctrl.SetDeadline(deadline)
	if _, err := ctrl.Write([]byte{'M', 'T', 1, 2}); err != nil {
		t.Fatal(err)
	}

	line, err := bufio.NewReader(ctrl).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var rep healthReport
	if err := json.Unmarshal(line, &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Resources) != 2 || rep.Resources[0].ObservedAt == nil || rep.Resources[1].ObservedAt == nil {
		t.Fatalf("missing per-resource timestamps: %+v", rep)
	}
	t1 := *rep.Resources[0].ObservedAt
	t2 := *rep.Resources[1].ObservedAt
	if t2.Sub(t1) < 100*time.Millisecond {
		t.Fatalf("expected fast resource timestamp (%v) to stay well ahead of slow resource (%v)", t1, t2)
	}
	if !rep.ObservedAt.Equal(t1) {
		t.Fatalf("group observed_at (%v) must equal oldest resource observation (%v)", rep.ObservedAt, t1)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSessionCancellationDiscardsInFlightProbeFailures(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var round atomic.Int32
	probeEntered := make(chan struct{})
	var enteredOnce sync.Once

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if round.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			return
		}
		enteredOnce.Do(func() { close(probeEntered) })
		<-r.Context().Done()
	}))
	defer api.Close()

	rt, err := NewWithConfig(Config{
		Resources:         []Resource{{ID: "api", URL: api.URL, HealthPath: "/healthz"}},
		ProbeInterval:     20 * time.Millisecond,
		SnapshotInterval:  time.Second,
		ProbeTimeout:      time.Second,
		ProbeRoundTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()
	sessionCtx, sessionCancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- rt.Serve(sessionCtx, tunnel) }()

	ctrl, err := (&net.Dialer{}).DialContext(ctx, "tcp", tunnel.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	deadline, _ := ctx.Deadline()
	_ = ctrl.SetDeadline(deadline)
	if _, err := ctrl.Write([]byte{'M', 'T', 1, 2}); err != nil {
		t.Fatal(err)
	}

	reader := bufio.NewReader(ctrl)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var initial healthReport
	if err := json.Unmarshal(line, &initial); err != nil {
		t.Fatal(err)
	}
	if len(initial.Resources) != 1 || initial.Resources[0].Status != "ready" {
		t.Fatalf("unexpected initial report: %+v", initial)
	}

	select {
	case <-probeEntered:
	case <-ctx.Done():
		t.Fatal("second probe never entered")
	}
	sessionCancel()

	// Must exit cleanly with zero not_ready frames emitted due to cancellation.
	for {
		extra, err := reader.ReadBytes('\n')
		if err != nil {
			break
		}
		var rep healthReport
		if json.Unmarshal(extra, &rep) == nil && len(rep.Resources) > 0 && rep.Resources[0].Status == "not_ready" {
			t.Fatalf("cancellation-induced not_ready frame emitted: %+v", rep)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type blockingWriteConn struct {
	net.Conn
	writeStarted chan struct{}
	releaseWrite chan struct{}
	once         sync.Once
}

func (b *blockingWriteConn) Write(p []byte) (int, error) {
	b.once.Do(func() {
		close(b.writeStarted)
		<-b.releaseWrite
	})
	return b.Conn.Write(p)
}

func TestRapidReadinessChangesCoalesceToLatestWithoutRegression(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	p := &probes{
		changed:          make(chan struct{}),
		done:             make(chan struct{}),
		snapshotInterval: time.Hour,
	}
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Millisecond)
	t2 := t0.Add(20 * time.Millisecond)
	tOld := t0.Add(5 * time.Millisecond)

	p.update(healthReport{
		Type:       "resource_health",
		Resources:  []health{{ID: "api", Status: "ready", ObservedAt: &t0}},
		ObservedAt: t0,
	}, 1)

	agentSide, gwSide := net.Pipe()
	defer gwSide.Close()

	writeStarted := make(chan struct{})
	releaseWrite := make(chan struct{})
	wrapped := &blockingWriteConn{
		Conn:         agentSide,
		writeStarted: writeStarted,
		releaseWrite: releaseWrite,
	}

	reportDone := make(chan struct{})
	go func() {
		defer close(reportDone)
		p.report(ctx, wrapped, nil, nil)
	}()

	<-writeStarted
	// Two rapid transitions while delivery is blocked.
	p.update(healthReport{
		Type:       "resource_health",
		Resources:  []health{{ID: "api", Status: "not_ready", ObservedAt: &t1, Reason: "http_status"}},
		ObservedAt: t1,
	}, 1)
	p.update(healthReport{
		Type:       "resource_health",
		Resources:  []health{{ID: "api", Status: "ready", ObservedAt: &t2}},
		ObservedAt: t2,
	}, 1)
	close(releaseWrite)

	reader := bufio.NewReader(gwSide)
	_ = gwSide.SetReadDeadline(time.Now().Add(2 * time.Second))
	line1, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var r1 healthReport
	if err := json.Unmarshal(line1, &r1); err != nil {
		t.Fatal(err)
	}

	line2, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var r2 healthReport
	if err := json.Unmarshal(line2, &r2); err != nil {
		t.Fatal(err)
	}
	if r2.Resources[0].Status != "ready" || !r2.ObservedAt.Equal(t2) {
		t.Fatalf("expected coalesced latest report (ready @ %v), got %+v", t2, r2)
	}

	// Older observation must not roll state backwards or emit an older frame.
	p.update(healthReport{
		Type:       "resource_health",
		Resources:  []health{{ID: "api", Status: "not_ready", ObservedAt: &tOld, Reason: "timeout"}},
		ObservedAt: tOld,
	}, 1)

	_ = gwSide.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
	if extra, err := reader.ReadBytes('\n'); err == nil {
		t.Fatalf("unexpected regressive frame emitted: %s", string(extra))
	}

	_ = gwSide.Close()
	<-reportDone
}

type failNthWriteListener struct {
	net.Listener
	failWriteNum int32
	writes       atomic.Int32
	wrappedOnce  atomic.Bool
}

type failNthWriteConn struct {
	net.Conn
	failAt int32
	writes *atomic.Int32
}

func (c *failNthWriteConn) Write(p []byte) (int, error) {
	if c.writes.Add(1) == c.failAt {
		return 0, errors.New("simulated transient control stream write failure")
	}
	return c.Conn.Write(p)
}

func (l *failNthWriteListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if l.wrappedOnce.CompareAndSwap(false, true) {
		return &failNthWriteConn{Conn: conn, failAt: l.failWriteNum, writes: &l.writes}, nil
	}
	return conn, nil
}

func TestControlStreamReopenImmediateAndSingleWriter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var healthStatus atomic.Int32
	healthStatus.Store(http.StatusOK)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(int(healthStatus.Load()))
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	rt, err := NewWithConfig(Config{
		Resources:         []Resource{{ID: "api", URL: api.URL, HealthPath: "/healthz"}},
		ProbeInterval:     25 * time.Millisecond,
		SnapshotInterval:  time.Second,
		ProbeTimeout:      200 * time.Millisecond,
		ProbeRoundTimeout: 400 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	rawTunnel, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tunnel := &failNthWriteListener{Listener: rawTunnel, failWriteNum: 2}
	defer tunnel.Close()
	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, tunnel) }()

	// Simulated Gateway -> Control -> Dashboard readiness store.
	var dashMu sync.Mutex
	dashboard := map[string]string{}
	assigned := map[string]bool{"api": true}
	publishToDashboard := func(rep healthReport) {
		dashMu.Lock()
		defer dashMu.Unlock()
		for _, item := range rep.Resources {
			if assigned[item.ID] {
				dashboard[item.ID] = item.Status
			}
		}
	}

	openControl := func() net.Conn {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", rawTunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		deadline, _ := ctx.Deadline()
		_ = conn.SetDeadline(deadline)
		if _, err := conn.Write([]byte{'M', 'T', 1, 2}); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	callHTTP := func() int {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", rawTunnel.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		_ = conn.SetDeadline(deadline)
		if _, err := io.WriteString(conn, "MT\x01\x01GET /qa HTTP/1.1\r\nHost: gateway\r\nX-Matrica-Resource-Id: api\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// 1. First control stream receives initial "ready" report.
	first := openControl()
	firstReader := bufio.NewReader(first)
	line, err := firstReader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var initial healthReport
	if err := json.Unmarshal(line, &initial); err != nil {
		t.Fatal(err)
	}
	publishToDashboard(initial)

	// 2. Flip API to 503 -> triggers 2nd Write on `first`, which fails in failNthWriteConn.
	// Wait until `first` observes Agent-side close (proving controlActive was already released).
	healthStatus.Store(http.StatusServiceUnavailable)
	var buf [64]byte
	if _, err := first.Read(buf[:]); err == nil {
		t.Fatal("expected first control stream to close after write failure")
	}
	_ = first.Close()

	// HTTP traffic keeps passing across control failure.
	if status := callHTTP(); status != http.StatusAccepted {
		t.Fatalf("HTTP status during control recovery = %d, want 202", status)
	}

	// 3. Reopen `second` ONCE immediately (NO retry loop, NO sleep!).
	second := openControl()
	defer second.Close()
	secondReader := bufio.NewReader(second)
	line2, err := secondReader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("reopened control stream failed on single attempt: %v", err)
	}
	var recovered healthReport
	if err := json.Unmarshal(line2, &recovered); err != nil {
		t.Fatal(err)
	}
	publishToDashboard(recovered)

	// 4. While `second` is active, a duplicate control stream must be closed immediately with 0 writes.
	dup := openControl()
	defer dup.Close()
	_ = dup.SetReadDeadline(time.Now().Add(time.Second))
	n, dupErr := dup.Read(buf[:])
	if n != 0 || !errors.Is(dupErr, io.EOF) {
		t.Fatalf("expected duplicate control stream to be closed with EOF (0 bytes), got n=%d err=%v", n, dupErr)
	}

	// 5. Flip API back to 200 and verify Dashboard receives update on the reopened stream.
	healthStatus.Store(http.StatusOK)
	for {
		line3, err := secondReader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var rep healthReport
		if err := json.Unmarshal(line3, &rep); err != nil {
			t.Fatal(err)
		}
		publishToDashboard(rep)
		if len(rep.Resources) == 1 && rep.Resources[0].Status == "ready" {
			break
		}
	}

	dashMu.Lock()
	finalDash := dashboard["api"]
	dashMu.Unlock()
	if finalDash != "ready" {
		t.Fatalf("dashboard readiness = %q, want ready", finalDash)
	}

	_ = tunnel.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestNewRejectsOversizedHealthReport(t *testing.T) {
	resources := make([]Resource, 350)
	prefix := strings.Repeat("a", 122)
	for i := range resources {
		resources[i] = Resource{
			ID:  fmt.Sprintf("%s-%05d", prefix, i),
			URL: "http://127.0.0.1:8080",
		}
	}
	if _, err := New(resources, nil, nil); err == nil {
		t.Fatal("expected New to reject resource configuration exceeding 64 KiB control report limit")
	}
}

type yamuxObservedFailWriteConn struct {
	net.Conn
	failAt      int32
	writes      atomic.Int32
	readOnce    sync.Once
	readStopped chan struct{}
}

func (c *yamuxObservedFailWriteConn) Write(p []byte) (int, error) {
	if c.writes.Add(1) == c.failAt {
		return 0, errors.New("injected control write failure")
	}
	return c.Conn.Write(p)
}

func (c *yamuxObservedFailWriteConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		c.readOnce.Do(func() { close(c.readStopped) })
	}
	return n, err
}

type yamuxFirstControlWrapListener struct {
	net.Listener
	wrapped     atomic.Bool
	readStopped chan struct{}
}

func (l *yamuxFirstControlWrapListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if l.wrapped.CompareAndSwap(false, true) {
		return &yamuxObservedFailWriteConn{
			Conn:        conn,
			failAt:      2,
			readStopped: l.readStopped,
		}, nil
	}
	return conn, nil
}

func TestControlStreamReaderExitsWithoutPeerCloseOnYamux(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var healthStatus atomic.Int32
	healthStatus.Store(http.StatusOK)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(int(healthStatus.Load()))
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	rt, err := NewWithConfig(Config{
		Resources:        []Resource{{ID: "api", URL: api.URL, HealthPath: "/healthz"}},
		ProbeInterval:    20 * time.Millisecond,
		SnapshotInterval: time.Second,
		ProbeTimeout:     200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	serverSide, clientSide := net.Pipe()
	defer serverSide.Close()
	defer clientSide.Close()

	serverConf := yamux.DefaultConfig()
	serverConf.LogOutput = io.Discard
	serverConf.StreamCloseTimeout = 5 * time.Minute
	muxServer, err := yamux.Server(serverSide, serverConf)
	if err != nil {
		t.Fatal(err)
	}
	defer muxServer.Close()

	clientConf := yamux.DefaultConfig()
	clientConf.LogOutput = io.Discard
	clientConf.StreamCloseTimeout = 5 * time.Minute
	muxClient, err := yamux.Client(clientSide, clientConf)
	if err != nil {
		t.Fatal(err)
	}
	defer muxClient.Close()

	firstReadStopped := make(chan struct{})
	wrappedTunnel := &yamuxFirstControlWrapListener{
		Listener:    muxServer,
		readStopped: firstReadStopped,
	}

	done := make(chan error, 1)
	go func() { done <- rt.Serve(ctx, wrappedTunnel) }()

	openControl := func() net.Conn {
		t.Helper()
		stream, err := muxClient.Open()
		if err != nil {
			t.Fatal(err)
		}
		if deadline, ok := ctx.Deadline(); ok {
			_ = stream.SetDeadline(deadline)
		}
		if _, err := stream.Write([]byte{'M', 'T', 1, 2}); err != nil {
			t.Fatal(err)
		}
		return stream
	}

	// 1. Open first control stream and intentionally leave the peer half OPEN (never Close until cleanup).
	first := openControl()
	t.Cleanup(func() { _ = first.Close() })
	firstReader := bufio.NewReader(first)
	line1, err := firstReader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var initial healthReport
	if err := json.Unmarshal(line1, &initial); err != nil {
		t.Fatal(err)
	}
	if len(initial.Resources) != 1 || initial.Resources[0].Status != "ready" {
		t.Fatalf("initial report = %+v, want api=ready", initial)
	}

	// 2. Flip API to 503 so the 2nd write on `first` fails. Do NOT close `first` on the peer side.
	healthStatus.Store(http.StatusServiceUnavailable)
	select {
	case <-firstReadStopped:
	case <-time.After(time.Second):
		t.Fatal("first control stream reader blocked waiting for peer close on yamux")
	}

	// Wait for peer to observe Agent-side FIN (EOF) while still keeping peer's half open.
	if _, err := firstReader.ReadBytes('\n'); err == nil {
		t.Fatal("expected EOF on first control stream after Agent write failure")
	}

	// 3. Reopen replacement control stream on the SAME yamux tunnel (single attempt) while `first` is still unclosed by peer.
	second := openControl()
	defer second.Close()
	secondReader := bufio.NewReader(second)
	line2, err := secondReader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("reopened control stream failed: %v", err)
	}
	var recovered healthReport
	if err := json.Unmarshal(line2, &recovered); err != nil {
		t.Fatal(err)
	}
	if len(recovered.Resources) != 1 || recovered.Resources[0].Status != "not_ready" {
		t.Fatalf("reopened stream initial report = %+v, want api=not_ready", recovered)
	}

	// 4. Flip API back to 200 and verify the reopened stream delivers `ready`.
	healthStatus.Store(http.StatusOK)
	for {
		line3, err := secondReader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var rep healthReport
		if err := json.Unmarshal(line3, &rep); err != nil {
			t.Fatal(err)
		}
		if len(rep.Resources) == 1 && rep.Resources[0].Status == "ready" {
			break
		}
	}

	// 5. Close tunnel and confirm Serve exits promptly without hanging on `first`.
	_ = muxServer.Close()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, yamux.ErrSessionShutdown) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Serve hung waiting for unclosed control stream reader")
	}
}
