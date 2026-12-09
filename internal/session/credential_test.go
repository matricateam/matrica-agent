package session

import (
	"testing"
	"time"
)

func TestCredentialDeadline(t *testing.T) {
	deadline := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	c := NewCredential(deadline)
	if !c.CanAttempt(deadline.Add(-time.Nanosecond)) {
		t.Fatal("expected an attempt before expiry")
	}
	if c.CanAttempt(deadline) || c.CanAttempt(deadline.Add(time.Second)) {
		t.Fatal("credential must stop at its deadline")
	}
	if (Credential{}).CanAttempt(deadline) {
		t.Fatal("missing deadline allowed an attempt")
	}
}

func TestDenialIsScopedToOneCredential(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	first := NewCredential(now.Add(time.Hour))
	second := NewCredential(now.Add(time.Hour))
	first.Reject()
	if first.CanAttempt(now) || !second.CanAttempt(now) {
		t.Fatal("denial must stop exactly one credential")
	}
	recovered := NewCredential(now.Add(72 * time.Hour))
	if !recovered.CanAttempt(now) || first.CanAttempt(now) {
		t.Fatal("recovery must leave the old credential rejected")
	}
}

func TestCredentialCopiesShareDenial(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	original := NewCredential(now.Add(time.Hour))
	before := original
	if !before.CanAttempt(now) {
		t.Fatal("valid credential copy should allow an attempt")
	}

	before.Reject()
	after := original
	if original.CanAttempt(now) || before.CanAttempt(now) || after.CanAttempt(now) {
		t.Fatal("all copies of the same credential must observe the denial")
	}
}
