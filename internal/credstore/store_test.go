package credstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var issued = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func record(node, cred, secret string) Record {
	return Record{NodeID: node, CredentialID: cred, Secret: secret, IssuedAt: issued, ExpiresAt: issued.Add(72 * time.Hour)}
}

func TestSaveUsesPrivateModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Store{Dir: dir}
	if _, err := s.Load(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty store: got %v", err)
	}
	want := record("node_demo_07", "cred_demo_09", "dc_test_active")
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	assertMode(t, dir, 0o700)
	assertMode(t, s.Path(), 0o600)
	got, err := s.Load()
	if err != nil || got != want {
		t.Fatalf("load: %v %v", got, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %d entries", len(entries))
	}
}

func TestFailedWriteKeepsPreviousCredential(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	old := record("node_demo_11", "cred_demo_22", "dc_test_expired")
	if err := s.Save(old); err != nil {
		t.Fatal(err)
	}
	s.writeHook = func(string) error { return errors.New("disk full") }
	if err := s.Save(record("node_demo_11", "cred_demo_23", "dc_test_recovered")); err == nil {
		t.Fatal("expected the write to fail")
	}
	if got, err := s.Load(); err != nil || got != old {
		t.Fatalf("previous credential changed: %v %v", got, err)
	}
	entries, _ := os.ReadDir(s.Dir)
	if len(entries) != 1 {
		t.Fatalf("temporary file left behind: %d entries", len(entries))
	}
}

func TestRecoveryForAnotherNodeIsRefused(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	old := record("node_demo_11", "cred_demo_22", "dc_test_expired")
	if err := s.Save(old); err != nil {
		t.Fatal(err)
	}
	err := s.SaveRecovered("node_demo_11", record("node_demo_07", "cred_demo_09", "dc_test_active"))
	if !errors.Is(err, ErrNodeMismatch) {
		t.Fatalf("got %v", err)
	}
	if got, _ := s.Load(); got != old {
		t.Fatal("mismatched recovery replaced the credential")
	}
	fresh := record("node_demo_11", "cred_demo_23", "dc_test_recovered")
	if err := s.SaveRecovered("node_demo_11", fresh); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Load(); got != fresh {
		t.Fatal("recovered credential was not stored")
	}
}

func TestRecordFormattingHidesSecret(t *testing.T) {
	r := record("node_demo_07", "cred_demo_09", "dc_test_active")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if out := fmt.Sprintf(verb, r); strings.Contains(out, r.Secret) {
			t.Fatalf("%s printed the secret: %s", verb, out)
		}
	}
}

func TestSessionFollowsExpiry(t *testing.T) {
	r := record("node_demo_07", "cred_demo_09", "dc_test_active")
	c := r.Session()
	if !c.CanAttempt(issued) || c.CanAttempt(r.ExpiresAt) {
		t.Fatal("session must follow the stored expiry")
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return // NTFS uses ACLs rather than Unix permission bits.
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s: mode %o, want %o", path, got, want)
	}
}

func TestLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	unlock, err := (&Store{Dir: dir}).Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&Store{Dir: dir}).Lock(); !errors.Is(err, ErrBusy) {
		t.Fatalf("second lock: %v", err)
	}
	unlock()
	again, err := (&Store{Dir: dir}).Lock()
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again()
}
