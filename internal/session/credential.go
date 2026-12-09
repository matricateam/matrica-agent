// Package session models whether an agent can attempt a tunnel connection.
package session

import (
	"sync/atomic"
	"time"
)

// Credential is a handle to one issuance. Copies share its denial state.
// A different issuance gets a new Credential, including after node recovery.
type Credential struct {
	state *credentialState
}

type credentialState struct {
	expiresAt time.Time
	rejected  uint32 // accessed atomically by the connection and denial paths
}

func NewCredential(expiresAt time.Time) Credential {
	return Credential{state: &credentialState{expiresAt: expiresAt}}
}

// Reject records a definitive credential denial from the gateway.
// Transient connection failures must leave the credential unchanged.
func (c Credential) Reject() {
	if c.state != nil {
		atomic.StoreUint32(&c.state.rejected, 1)
	}
}

// CanAttempt permits a connection attempt, subject to gateway validation.
func (c Credential) CanAttempt(now time.Time) bool {
	s := c.state
	return s != nil && !s.expiresAt.IsZero() && now.Before(s.expiresAt) && atomic.LoadUint32(&s.rejected) == 0
}
