// Package credstore keeps the node credential of this Agent on disk.
//
// The credential lives in a single file with mode 0600 inside a directory
// with mode 0700. A new credential is written to a temporary file in the
// same directory, synced and then renamed over the old file, so a failed
// write leaves the previous credential intact.
package credstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"time"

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
	data, err := ioutil.ReadFile(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return Record{}, fmt.Errorf("stored credential is unreadable: %w", err)
	}
	if r.NodeID == "" || r.CredentialID == "" || r.Secret == "" {
		return Record{}, errors.New("stored credential is incomplete")
	}
	return r, nil
}

// Save stores r, replacing any previous credential atomically.
func (s *Store) Save(r Record) error {
	if r.NodeID == "" || r.CredentialID == "" || r.Secret == "" || r.ExpiresAt.IsZero() {
		return errors.New("refusing to store an incomplete credential")
	}
	if err := s.ensureDir(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := ioutil.TempFile(s.Dir, "."+fileName+".*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if s.writeHook != nil {
		if err := s.writeHook(tmpPath); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpPath, s.Path()); err != nil {
		return err
	}
	committed = true
	if dir, err := os.Open(s.Dir); err == nil {
		dir.Sync()
		dir.Close()
	}
	return nil
}

// Clear removes the stored credential file so the device can be enrolled anew.
// It returns nil when no credential is stored.
func (s *Store) Clear() error {
	unlock, err := s.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.Remove(s.Path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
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
