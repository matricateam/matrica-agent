// Package credstore keeps the node credential of this Agent on disk.
//
// Updates to a credential are published atomically with platform protection.
package credstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/matricateam/matrica-agent/internal/atomicfile"
	"github.com/matricateam/matrica-agent/internal/session"
)

const (
	fileName = "credential.json"
	lockName = ".lock"
)

// ErrBusy means another enrollment or recovery holds the store.
var ErrBusy = errors.New("another enrollment or recovery is running for this credential store")

// ErrNotFound means no credential has been stored yet.
var ErrNotFound = errors.New("no stored credential")

var errProtection = errors.New("credential protection is unavailable or the protected credential cannot be read")

type protectedRecord struct {
	MigrationID string `json:"legacy_profile_id,omitempty"`
	Protection  string `json:"protection"`
	Reference   string `json:"reference,omitempty"`
	Data        []byte `json:"data"`
}

// ErrNodeMismatch means a recovery answer named a different node than the
// one being recovered. The stored credential is left unchanged.
var ErrNodeMismatch = errors.New("recovered credential belongs to a different node")

// Record is the stored credential of one node.
type Record struct {
	NodeID       string    `json:"node_id"`
	CredentialID string    `json:"credential_id"`
	Secret       string    `json:"credential_secret"`
	IssuedAt     time.Time `json:"issued_at"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// String omits the secret so that the value is safe to log.
func (r Record) String() string {
	return fmt.Sprintf("node=%s credential=%s expires_at=%s", r.NodeID, r.CredentialID, r.ExpiresAt.UTC().Format(time.RFC3339))
}

// GoString keeps %#v from printing the secret.
func (r Record) GoString() string { return "credstore.Record{" + r.String() + "}" }

// Session creates the local connection model for this issuance. Keep the
// returned handle across connection attempts so they share its denial state.
func (r Record) Session() session.Credential { return session.NewCredential(r.ExpiresAt) }

// Store reads and writes the credential file in Dir.
type Store struct {
	Dir string

	// LockFile lets profile operations share a lock across the installation.
	LockFile string
	// Check verifies the profile is still active after the lock is acquired.
	Check func() error

	// writeHook, when set by tests, runs after the temporary file is
	// written and before it replaces the stored credential.
	writeHook func(tmpPath string) error
}

// DefaultDir is $XDG_CONFIG_HOME/matrica-agent, or ~/.config/matrica-agent.
func DefaultDir() (string, error) {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "matrica-agent"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "matrica-agent"), nil
}

// Path is the credential file path.
func (s *Store) Path() string { return filepath.Join(s.Dir, fileName) }

// Load returns the stored credential or ErrNotFound.
func (s *Store) Load() (Record, error) {
	if s.Check != nil {
		if err := s.Check(); err != nil {
			return Record{}, err
		}
	}
	r, _, err := s.load()
	return r, err
}

func (s *Store) load() (Record, protectedRecord, error) {
	data, err := atomicfile.Read(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, protectedRecord{}, ErrNotFound
	}
	if err != nil {
		return Record{}, protectedRecord{}, err
	}
	defer clear(data)
	var envelope protectedRecord
	if err := json.Unmarshal(data, &envelope); err != nil {
		return Record{}, envelope, errors.New("stored credential is unreadable")
	}
	if envelope.Protection != "" {
		data, err = unprotect(envelope)
		if err != nil {
			return Record{}, envelope, err
		}
		defer clear(data)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return Record{}, envelope, errors.New("stored credential is unreadable")
	}
	if r.NodeID == "" || r.CredentialID == "" || r.Secret == "" {
		return Record{}, envelope, errors.New("stored credential is incomplete")
	}
	return r, envelope, nil
}

// MigrationID reads the legacy profile marker from the same atomic record
// as its credential. It does not decrypt the credential.
func (s *Store) MigrationID() (string, error) {
	data, err := atomicfile.Read(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer clear(data)
	var envelope protectedRecord
	if err := json.Unmarshal(data, &envelope); err != nil {
		return "", errors.New("stored credential is unreadable")
	}
	return envelope.MigrationID, nil
}

// Migrate publishes the marker and protected credential as one record.
// The caller holds the lock. A resource-only installation has no credential
// to move and publishes its profile separately.
func (s *Store) Migrate(id string, beforeReplace func(string) error) (bool, error) {
	r, previous, err := s.load()
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	previous.MigrationID = id
	return true, s.write(r, previous, beforeReplace)
}

// Save replaces the previous credential atomically.
func (s *Store) Save(r Record) error {
	if r.NodeID == "" || r.CredentialID == "" || r.Secret == "" || r.ExpiresAt.IsZero() {
		return errors.New("refusing to store an incomplete credential")
	}
	if s.Check != nil {
		if err := s.Check(); err != nil {
			return err
		}
	}
	_, previous, err := s.load()
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return s.write(r, previous, s.writeHook)
}

func (s *Store) write(r Record, previous protectedRecord, hook func(string) error) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	plain, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	defer clear(plain)
	record, err := protect(plain, &previous)
	if err != nil {
		return err
	}
	record.MigrationID = previous.MigrationID
	newReference := record.Reference != "" && record.Reference != previous.Reference
	data := plain
	if record.Protection != "" {
		data, err = json.Marshal(record)
	} else if record.MigrationID != "" {
		data, err = json.MarshalIndent(struct {
			Record
			MigrationID string `json:"legacy_profile_id"`
		}{r, record.MigrationID}, "", "  ")
		defer clear(data)
	}
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.Path(), append(data, '\n'), hook); err != nil {
		if newReference {
			_ = forgetProtection(record)
		}
		return err
	}
	return nil
}

// Delete removes local credentials without making any server request.
// The caller holds the installation lock.
func (s *Store) Delete() error {
	data, err := os.ReadFile(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer clear(data)
	var envelope protectedRecord
	if json.Unmarshal(data, &envelope) == nil {
		if err := forgetProtection(envelope); err != nil {
			return err
		}
	}
	return os.Remove(s.Path())
}

func (s *Store) prepareLock() (string, error) {
	if s.LockFile != "" {
		return s.LockFile, nil
	}
	if err := s.ensureDir(); err != nil {
		return "", err
	}
	return filepath.Join(s.Dir, lockName), nil
}

// Clear removes the stored credential file so the device can be enrolled anew.
// It returns nil when no credential is stored.
func (s *Store) Clear() error {
	unlock, err := s.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	return s.Delete()
}

func (s *Store) ensureDir() error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	// MkdirAll does not tighten an existing directory.
	return os.Chmod(s.Dir, 0o700)
}

// SaveRecovered stores r only if it belongs to expectedNode.
func (s *Store) SaveRecovered(expectedNode string, r Record) error {
	if expectedNode == "" || r.NodeID != expectedNode {
		return ErrNodeMismatch
	}
	return s.Save(r)
}
