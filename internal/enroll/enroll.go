// Package enroll runs the Agent side of device enrollment and same-node
// recovery: it calls the Control Plane and stores the issued credential.
package enroll

import (
	"context"
	"errors"
	"fmt"

	"time"

	"github.com/matricateam/matrica-agent/internal/control"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

// Modes of platform approval delivered in P0. Browser callback and polling
// fallback follow in a later step.
const (
	ModeHeadless = "headless"
	ModeManual   = "manual"
)

// ErrAlreadyEnrolled means this Agent already holds a node credential.
// A second enrollment would create a new node; recovery keeps the old one.
var ErrAlreadyEnrolled = errors.New("this agent already holds a node credential")

// ErrEnrollmentEnded means the approval request expired or was consumed
// before this Agent claimed it.
var ErrEnrollmentEnded = errors.New("enrollment request ended before it was claimed")

// API is the subset of the Control Plane client used by the flows.
type API interface {
	Join(ctx context.Context, enrollmentToken string, device control.Device) (control.Credential, error)
	Start(ctx context.Context, mode string, device control.Device) (control.Pending, error)
	Watch(ctx context.Context, enrollmentID, claimProof, lastEventID string, onEvent func(control.StatusEvent) bool) error
	Claim(ctx context.Context, enrollmentID, claimProof, completionToken string) (control.Credential, error)
	Recover(ctx context.Context, recoveryToken string) (control.Credential, error)
}

// Service holds what every flow needs.
type Service struct {
	API    API
	Store  *credstore.Store
	Device control.Device

	// ReconnectDelay is the first wait before reopening a dropped status
	// stream. It doubles up to MaxReconnectDelay.
	ReconnectDelay    time.Duration
	MaxReconnectDelay time.Duration
}

// Join enrolls with a one-time enrollment token.
func (s *Service) Join(ctx context.Context, enrollmentToken string) (credstore.Record, error) {
	unlock, err := s.Store.Lock()
	if err != nil {
		return credstore.Record{}, err
	}
	defer unlock()
	if err := s.ensureNotEnrolled(); err != nil {
		return credstore.Record{}, err
	}
	cred, err := s.API.Join(ctx, enrollmentToken, s.Device)
	if err != nil {
		return credstore.Record{}, err
	}
	return s.store(cred, "")
}

// Approval drives platform approval in headless or manual mode.
// show receives the pending request so the operator can see the pairing
// code. completion is called in manual mode to read the completion token.
func (s *Service) Approval(ctx context.Context, mode string, show func(control.Pending), completion func(context.Context) (string, error)) (credstore.Record, error) {
	if mode != ModeHeadless && mode != ModeManual {
		return credstore.Record{}, fmt.Errorf("unsupported approval mode %q", mode)
	}
	if mode == ModeManual && completion == nil {
		return credstore.Record{}, errors.New("manual approval needs a completion token reader")
	}
	unlock, err := s.Store.Lock()
	if err != nil {
		return credstore.Record{}, err
	}
	defer unlock()
	if err := s.ensureNotEnrolled(); err != nil {
		return credstore.Record{}, err
	}
	pending, err := s.API.Start(ctx, mode, s.Device)
	if err != nil {
		return credstore.Record{}, err
	}
	if show != nil {
		show(pending)
	}
	// The Control Plane owns the expiry: a late stream frame or claim
	// reports expired, so no local deadline is derived from the device clock.

	token := ""
	if mode == ModeHeadless {
		if err := s.waitApproved(ctx, pending); err != nil {
			return credstore.Record{}, err
		}
	} else {
		if token, err = completion(ctx); err != nil {
			return credstore.Record{}, err
		}
	}
	cred, err := s.API.Claim(ctx, pending.EnrollmentID, pending.ClaimProof, token)
	if err != nil {
		return credstore.Record{}, err
	}
	return s.store(cred, "")
}

// waitApproved follows the status stream and reopens it after a drop,
// resuming from the last event. Each reopened stream starts with the
// current status, so a status change during the gap is not lost.
func (s *Service) waitApproved(ctx context.Context, p control.Pending) error {
	delay := s.ReconnectDelay
	if delay <= 0 {
		delay = time.Second
	}
	maxDelay := s.MaxReconnectDelay
	if maxDelay < delay {
		maxDelay = 30 * time.Second
	}
	lastID := ""
	for {
		var final string
		err := s.API.Watch(ctx, p.EnrollmentID, p.ClaimProof, lastID, func(ev control.StatusEvent) bool {
			if ev.ID != "" {
				lastID = ev.ID
			}
			if ev.Status == control.StatusPending {
				return true
			}
			final = ev.Status
			return false
		})
		switch final {
		case control.StatusApproved:
			return nil
		case control.StatusExpired, control.StatusConsumed:
			return ErrEnrollmentEnded
		case "":
		default:
			return fmt.Errorf("unexpected enrollment status %q", final)
		}
		var apiErr *control.APIError
		if errors.As(err, &apiErr) && apiErr.Definitive() {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.As(err, &apiErr) && apiErr.RetryAfter > delay {
			delay = apiErr.RetryAfter
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		if delay *= 2; delay > maxDelay {
			delay = maxDelay
		}
	}
}

// Recover exchanges a recovery token for a fresh credential of the same
// node. When a credential is stored, its node is the reference and
// expectedNode, if given, must match it; the check runs before the token is
// spent. expectedNode is required only when nothing is stored yet, for
// example after a Join answer was lost.
func (s *Service) Recover(ctx context.Context, recoveryToken, expectedNode string) (credstore.Record, error) {
	unlock, err := s.Store.Lock()
	if err != nil {
		return credstore.Record{}, err
	}
	defer unlock()
	stored, err := s.Store.Load()
	switch {
	case err == nil:
		if expectedNode != "" && expectedNode != stored.NodeID {
			return credstore.Record{}, credstore.ErrNodeMismatch
		}
		expectedNode = stored.NodeID
	case errors.Is(err, credstore.ErrNotFound):
		if expectedNode == "" {
			return credstore.Record{}, fmt.Errorf("the node to recover is unknown: %w", err)
		}
	default:
		return credstore.Record{}, err
	}
	cred, err := s.API.Recover(ctx, recoveryToken)
	if err != nil {
		return credstore.Record{}, err
	}
	return s.store(cred, expectedNode)
}

func (s *Service) ensureNotEnrolled() error {
	_, err := s.Store.Load()
	switch {
	case err == nil:
		return ErrAlreadyEnrolled
	case errors.Is(err, credstore.ErrNotFound):
		return nil
	default:
		return err
	}
}

func (s *Service) store(c control.Credential, expectedNode string) (credstore.Record, error) {
	r := credstore.Record{NodeID: c.NodeID, CredentialID: c.CredentialID, Secret: c.Secret, IssuedAt: c.IssuedAt, ExpiresAt: c.ExpiresAt}
	var err error
	if expectedNode != "" {
		err = s.Store.SaveRecovered(expectedNode, r)
	} else {
		err = s.Store.Save(r)
	}
	if err != nil {
		return credstore.Record{}, err
	}
	return r, nil
}
