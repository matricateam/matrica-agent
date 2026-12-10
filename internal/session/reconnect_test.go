package session_test

import (
	"errors"
	"testing"
	"time"

	"github.com/matricateam/matrica-agent/internal/credstore"
)

func TestReconnectWithStoredCredential(t *testing.T) {
	deadline := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	store := &credstore.Store{Dir: t.TempDir()}
	if err := store.Save(credstore.Record{
		NodeID: "node_demo", CredentialID: "credential_demo",
		Secret: "fixture", ExpiresAt: deadline,
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}

	transient := errors.New("temporary network failure")
	denied := errors.New("definitive credential denial")
	for _, tc := range []struct {
		name     string
		ticks    []time.Time
		outcomes []error
	}{
		{
			name:     "retry after network failure and stop after denial",
			ticks:    []time.Time{deadline.Add(-3 * time.Second), deadline.Add(-2 * time.Second), deadline.Add(-time.Second)},
			outcomes: []error{transient, denied},
		},
		{
			name:     "stop at expiry even after a network failure",
			ticks:    []time.Time{deadline.Add(-time.Second), deadline, deadline.Add(time.Second)},
			outcomes: []error{transient},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credential := stored.Session()
			calls := 0
			connect := func() error {
				t.Helper()
				if calls == len(tc.outcomes) {
					t.Fatal("attempted to connect with an expired or rejected credential")
				}
				outcome := tc.outcomes[calls]
				calls++
				return outcome
			}

			// Each tick represents a new attempt by the same session owner.
			for _, now := range tc.ticks {
				if credential.CanAttempt(now) && errors.Is(connect(), denied) {
					credential.Reject()
				}
			}
			if calls != len(tc.outcomes) {
				t.Fatalf("made %d connection attempts, want %d", calls, len(tc.outcomes))
			}
		})
	}
}
