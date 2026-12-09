// Package session models whether an agent can attempt a tunnel connection.
package session

import "time"

// Credential tracks one issued device credential. The session manager owns it.
// A different issuance gets a new Credential, including after node recovery.
type Credential struct {
	expiresAt time.Time
	rejected  bool
}

func NewCredential(expiresAt time.Time) Credential {
	return Credential{expiresAt: expiresAt}
}

// Reject records a definitive credential denial from the gateway.
// Transient connection failures must leave the credential unchanged.
func (c *Credential) Reject() {
	c.rejected = true
}

// CanAttempt permits a connection attempt, subject to gateway validation.
func (c Credential) CanAttempt(now time.Time) bool {
	return !c.rejected && !c.expiresAt.IsZero() && now.Before(c.expiresAt)
}
