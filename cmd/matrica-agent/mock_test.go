package main

// These tests drive the CLI against the official contracts/v1 mock. They
// run when MATRICA_CONTRACTS_DIR points at contracts/v1 of a checkout of
// matricateam/matrica-control at tag contracts/v1.0.0:
//
//	git clone --branch contracts/v1.0.0 https://github.com/matricateam/matrica-control.git matrica-control-contracts
//	MATRICA_CONTRACTS_DIR=$PWD/matrica-control-contracts/contracts/v1 go test ./cmd/matrica-agent -run Mock -v

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matricateam/matrica-agent/internal/control"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

// Raw fixture values that must never reach operator output.
var rawValue = regexp.MustCompile(`(enr|claim|cmp|rec|dc)_test_[A-Za-z0-9_-]+`)

// The mock compares expiry against this fixed clock.
var mockNow = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func startMock(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("MATRICA_CONTRACTS_DIR")
	if dir == "" {
		t.Skip("MATRICA_CONTRACTS_DIR is not set")
	}
	python := os.Getenv("PYTHON")
	if python == "" {
		python = "python3"
	}
	cmd := exec.Command(python, "-B", filepath.Join(dir, "mock.py"), "--port", "0")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("mock did not start: %v", err)
	}
	m := regexp.MustCompile(`http://127\.0\.0\.1:\d+`).FindString(line)
	if m == "" {
		t.Fatalf("unexpected mock banner %q", line)
	}
	return m
}

type result struct {
	code           int
	stdout, stderr string
}

func cli(t *testing.T, ctx context.Context, base, dir string, stdin io.Reader, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	full := append([]string{args[0], "--control", base, "--config-dir", dir, "--hostname", "qa-api-linux"}, args[1:]...)
	if args[0] == "status" {
		full = []string{"status", "--config-dir", dir}
	}
	code := run(ctx, full, stdin, &out, &errOut, func() time.Time { return mockNow })
	r := result{code, out.String(), errOut.String()}
	if rawValue.MatchString(r.stdout + r.stderr) {
		t.Fatalf("%v printed a raw credential or token", args)
	}
	return r
}

func approve(t *testing.T, base, pairingCode string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/workspaces/ws_demo_01/enrollments/approve", strings.NewReader(fmt.Sprintf(`{"pairing_code":%q}`, pairingCode)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "__Host-matrica-management=test-management")
	req.Header.Set("Origin", base)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve %s: %d", pairingCode, resp.StatusCode)
	}
}

func TestMockJoinWithToken(t *testing.T) {
	base := startMock(t)
	ctx := context.Background()

	dir := t.TempDir()
	r := cli(t, ctx, base, dir, strings.NewReader("enr_test_valid\n"), "enroll")
	if r.code != 0 || !strings.Contains(r.stdout, "node_id=node_demo_07") {
		t.Fatalf("join: %+v", r)
	}
	rec, err := (&credstore.Store{Dir: dir}).Load()
	if err != nil || rec.CredentialID != "cred_demo_09" || rec.ExpiresAt.Sub(rec.IssuedAt) != 72*time.Hour {
		t.Fatalf("stored %v %v", rec, err)
	}
	assertPrivate(t, dir)
	if r := cli(t, ctx, base, dir, nil, "status"); r.code != 0 || !strings.Contains(r.stdout, "cred_demo_09") {
		t.Fatalf("status: %+v", r)
	}

	for _, tc := range []struct{ token, want string }{
		{"enr_test_valid", "قبلاً مصرف شده"}, // reused token: 409 enrollment_consumed
		{"enr_test_consumed", "قبلاً مصرف شده"},
		{"enr_test_expired", "مهلت توکن ثبت"},    // 410 enrollment_expired
		{"enr_test_unknown", "توکن پذیرفته نشد"}, // 401
	} {
		fresh := t.TempDir()
		r := cli(t, ctx, base, fresh, strings.NewReader(tc.token+"\n"), "enroll")
		if r.code == 0 || !strings.Contains(r.stderr, tc.want) {
			t.Fatalf("%s: %+v", tc.token, r)
		}
		if _, err := (&credstore.Store{Dir: fresh}).Load(); err != credstore.ErrNotFound {
			t.Fatalf("%s: rejected join stored a credential", tc.token)
		}
	}

	before, err := os.ReadFile(filepath.Join(dir, "credential.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, token string }{
		{"consumed", "enr_test_valid"},
		{"expired", "enr_test_expired"},
		{"invalid", "enr_test_unknown"},
	} {
		t.Run("already enrolled/"+tc.name, func(t *testing.T) {
			r := cli(t, ctx, base, dir, strings.NewReader(tc.token+"\n"), "enroll")
			if r.code == 0 || !strings.Contains(r.stderr, "این دستگاه قبلاً ثبت شده است") {
				t.Fatal("expected the already-enrolled message")
			}
			after, err := os.ReadFile(filepath.Join(dir, "credential.json"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("enrollment changed the stored credential")
			}
		})
	}
}

func TestMockHeadlessApproval(t *testing.T) {
	base := startMock(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	out := newWatchedWriter("ECRZ-VFDV")
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"enroll", "--approval", "headless", "--control", base, "--config-dir", dir, "--hostname", "qa-api-linux"}, strings.NewReader(""), out, io.Discard, time.Now)
	}()
	select {
	case <-out.seen:
	case <-ctx.Done():
		t.Fatal("pairing code was not shown")
	}
	time.Sleep(200 * time.Millisecond) // let the status stream open on pending
	approve(t, base, "ECRZ-VFDV")
	if code := <-done; code != 0 {
		t.Fatalf("headless enroll failed: %s", out.String())
	}
	if leak := rawValue.FindString(out.String()); leak != "" {
		t.Fatalf("printed %s", leak)
	}
	if rec, err := (&credstore.Store{Dir: dir}).Load(); err != nil || rec.NodeID != "node_demo_07" {
		t.Fatalf("stored %v %v", rec, err)
	}
}

func TestMockManualApproval(t *testing.T) {
	base := startMock(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := control.New(base, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A claim without the completion token is refused.
	_, err = client.Claim(ctx, "enrollment_demo_manual", "claim_test_manual", "")
	if apiErr, ok := err.(*control.APIError); !ok || apiErr.Code != "completion_token_required" {
		t.Fatalf("claim without completion token: %v", err)
	}

	dir := t.TempDir()
	stdinR, stdinW := io.Pipe()
	out := newWatchedWriter("QJKM-23NP")
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"enroll", "--approval", "manual", "--control", base, "--config-dir", dir, "--hostname", "qa-api-linux"}, stdinR, out, io.Discard, time.Now)
	}()
	select {
	case <-out.seen:
	case <-ctx.Done():
		t.Fatal("pairing code was not shown")
	}
	approve(t, base, "QJKM-23NP")
	io.WriteString(stdinW, "cmp_test_manual\n")
	if code := <-done; code != 0 {
		t.Fatalf("manual enroll failed: %s", out.String())
	}
	if rec, err := (&credstore.Store{Dir: dir}).Load(); err != nil || rec.NodeID != "node_demo_07" {
		t.Fatalf("stored %v %v", rec, err)
	}
}

func TestMockRecoverSameNode(t *testing.T) {
	base := startMock(t)
	ctx := context.Background()
	dir := t.TempDir()
	store := &credstore.Store{Dir: dir}
	expired := credstore.Record{NodeID: "node_demo_11", CredentialID: "cred_demo_22", Secret: "dc_test_expired", IssuedAt: mockNow.Add(-72 * time.Hour), ExpiresAt: mockNow}
	if err := store.Save(expired); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, ctx, base, dir, nil, "status"); r.code == 0 || !strings.Contains(r.stdout, "منقضی") {
		t.Fatalf("expired status: %+v", r)
	}
	for _, tc := range []struct{ token, want string }{
		{"rec_test_expired", "مهلت توکن بازیابی"},     // 410 recovery_expired
		{"rec_test_other_tenant", "توکن پذیرفته نشد"}, // 401: unknown or foreign token
	} {
		r := cli(t, ctx, base, dir, strings.NewReader(tc.token+"\n"), "recover")
		if r.code == 0 || !strings.Contains(r.stderr, tc.want) {
			t.Fatalf("%s: %+v", tc.token, r)
		}
		if got, _ := store.Load(); got != expired {
			t.Fatalf("%s changed the stored credential", tc.token)
		}
	}
	r := cli(t, ctx, base, dir, strings.NewReader("rec_test_recover\n"), "recover")
	if r.code != 0 || !strings.Contains(r.stdout, "node_id=node_demo_11") {
		t.Fatalf("recover: %+v", r)
	}
	rec, _ := store.Load()
	if rec.NodeID != "node_demo_11" || rec.CredentialID != "cred_demo_23" || !rec.Session().CanAttempt(mockNow) {
		t.Fatalf("recovered %v", rec)
	}
	r = cli(t, ctx, base, dir, strings.NewReader("rec_test_recover\n"), "recover")
	if r.code == 0 || !strings.Contains(r.stderr, "بازیابی قبلاً مصرف شده") {
		t.Fatalf("reused recovery token: %+v", r)
	}
	if got, _ := store.Load(); got != rec {
		t.Fatal("reused recovery token changed the credential")
	}
}

func assertPrivate(t *testing.T, dir string) {
	t.Helper()
	for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, "credential.json"): 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: %v %v", path, info.Mode().Perm(), err)
		}
	}
}

// watchedWriter signals once the output contains a marker.
type watchedWriter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	marker string
	seen   chan struct{}
	once   sync.Once
}

func newWatchedWriter(marker string) *watchedWriter {
	return &watchedWriter{marker: marker, seen: make(chan struct{})}
}

func (w *watchedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if strings.Contains(w.buf.String(), w.marker) {
		w.once.Do(func() { close(w.seen) })
	}
	return n, err
}

func (w *watchedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}
