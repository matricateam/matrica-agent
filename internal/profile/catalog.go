// Package profile manages the local profiles shared by both Agent front ends.
package profile

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/matricateam/matrica-agent/internal/atomicfile"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

const metadataFile = "profile.json"
const resourcesFile = "resources.json"
const defaultName = "پروفایل پیش‌فرض"

var ErrNotFound = errors.New("profile not found")

type Settings struct {
	Control     string `json:"control,omitempty"`
	Gateway     string `json:"gateway,omitempty"`
	Resources   string `json:"resources,omitempty"`
	AutoConnect bool   `json:"auto_connect"`
}

// Node identity is read from the credential so recovery cannot leave a
// separate metadata copy pointing at a different node.
type Profile struct {
	ID   string `json:"profile_id"`
	Name string `json:"name"`
	Settings
	Migrated bool             `json:"migrated,omitempty"`
	Deleted  bool             `json:"deleted,omitempty"`
	Store    *credstore.Store `json:"-"`
}

type Catalog struct {
	Dir          string
	beforeCommit func(string) error
}

func Open(dir string) (Catalog, error) {
	if dir == "" {
		var err error
		dir, err = credstore.DefaultDir()
		if err != nil {
			return Catalog{}, err
		}
	}
	dir, err := filepath.Abs(dir)
	return Catalog{Dir: dir}, err
}

func (c Catalog) lock() (func(), error) {
	return (&credstore.Store{Dir: c.Dir}).Lock()
}

func (c Catalog) legacy() (Profile, error) {
	p, err := c.legacyMetadata()
	if err == nil {
		p.Store = c.credentials(c.Dir, p.ID)
	}
	return p, err
}

func (c Catalog) legacyMetadata() (Profile, error) {
	p, err := readMetadata(c.Dir)
	if !errors.Is(err, ErrNotFound) {
		return p, err
	}
	id, err := (&credstore.Store{Dir: c.Dir}).MigrationID()
	if err != nil {
		return Profile{}, err
	}
	if !validID(id) {
		return Profile{}, ErrNotFound
	}
	return Profile{ID: id, Name: defaultName, Migrated: true}, nil
}

// Resolve opens an existing profile. With no ID, it preserves the original
// --config-dir behavior and migrates an existing single-profile installation.
func (c Catalog) Resolve(id string, createDefault bool) (Profile, error) {
	if id != "" {
		if !validID(id) {
			return Profile{}, ErrNotFound
		}
		p, err := c.legacy()
		if err == nil && p.ID == id {
			return active(p)
		}
		p, err = c.read(filepath.Join(c.Dir, "profiles", id))
		if err != nil {
			return Profile{}, err
		}
		if p.ID != id {
			return Profile{}, ErrNotFound
		}
		return active(p)
	}
	p, err := c.legacy()
	if err == nil {
		return active(p)
	}
	if !errors.Is(err, ErrNotFound) {
		return Profile{}, err
	}
	found, err := c.hasLegacyFiles()
	if err != nil {
		return Profile{}, err
	}
	if !found && !createDefault {
		return Profile{Store: &credstore.Store{Dir: c.Dir}}, nil
	}
	return c.initLegacy(createDefault)
}

func active(p Profile) (Profile, error) {
	if p.Deleted {
		return Profile{}, ErrNotFound
	}
	return p, nil
}

func (c Catalog) hasLegacyFiles() (bool, error) {
	for _, name := range []string{"credential.json", resourcesFile} {
		_, err := os.Stat(filepath.Join(c.Dir, name))
		switch {
		case err == nil:
			return true, nil
		case !errors.Is(err, os.ErrNotExist):
			return false, err
		}
	}
	return false, nil
}

func (c Catalog) initLegacy(create bool) (Profile, error) {
	unlock, err := c.lock()
	if err != nil {
		return Profile{}, err
	}
	defer unlock()
	if p, err := c.legacy(); !errors.Is(err, ErrNotFound) {
		if err != nil {
			return Profile{}, err
		}
		return active(p)
	}
	found, err := c.hasLegacyFiles()
	if err != nil {
		return Profile{}, err
	}
	if !found && !create {
		return Profile{Store: &credstore.Store{Dir: c.Dir}}, nil
	}
	id, err := newID()
	if err != nil {
		return Profile{}, err
	}
	p := Profile{ID: id, Name: defaultName, Migrated: found}
	store := &credstore.Store{Dir: c.Dir}
	migrated, err := store.Migrate(id, c.beforeCommit)
	if err != nil {
		return Profile{}, fmt.Errorf("legacy credential migration: %w", err)
	}
	if !migrated {
		if err := c.write(c.Dir, p); err != nil {
			return Profile{}, err
		}
	}
	p.Store = c.credentials(c.Dir, p.ID)
	return p, nil
}

func (c Catalog) List() ([]Profile, error) {
	var result []Profile
	p, err := c.Resolve("", false)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if p.ID != "" {
		result = append(result, p)
	}
	root := filepath.Join(c.Dir, "profiles")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !validID(entry.Name()) {
			continue
		}
		p, err := c.read(filepath.Join(root, entry.Name()))
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !p.Deleted && p.ID == entry.Name() {
			result = append(result, p)
		}
	}
	return result, nil
}

func (c Catalog) Create(name string, settings Settings) (Profile, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 100 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return Profile{}, errors.New("نام پروفایل باید بین ۱ تا ۱۰۰ نویسه و در یک خط باشد")
	}
	unlock, err := c.lock()
	if err != nil {
		return Profile{}, err
	}
	defer unlock()
	id, err := newID()
	if err != nil {
		return Profile{}, err
	}
	root := filepath.Join(c.Dir, "profiles")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return Profile{}, err
	}
	dir := filepath.Join(root, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Profile{}, err
	}
	p := Profile{ID: id, Name: name, Settings: settings}
	if err := c.write(dir, p); err != nil {
		_ = os.Remove(dir)
		return Profile{}, err
	}
	p.Store = c.credentials(dir, id)
	return p, nil
}

func (c Catalog) Update(id string, change func(Settings) (Settings, error)) error {
	if !validID(id) {
		return ErrNotFound
	}
	unlock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlock()
	p, err := c.Resolve(id, false)
	if err != nil {
		return err
	}
	if p.ID == "" {
		return ErrNotFound
	}
	p.Settings, err = change(p.Settings)
	if err != nil {
		return err
	}
	return c.write(p.Store.Dir, p)
}

// ClearCredential resets the active profile's local credential without removing its settings.
func (c Catalog) ClearCredential(id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	unlock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlock()
	p, err := c.Resolve(id, false)
	if err != nil {
		return err
	}
	// A migrated profile can still derive its ID from the credential envelope.
	if p.Migrated {
		if err := c.write(p.Store.Dir, p); err != nil {
			return err
		}
	}
	return p.Store.Delete()
}

func (c Catalog) Delete(id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	unlock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlock()
	dir := filepath.Join(c.Dir, "profiles", id)
	if p, err := c.legacy(); err == nil && p.ID == id {
		dir = c.Dir
	}
	p, err := c.read(dir)
	if dir == c.Dir {
		p, err = c.legacy()
	}
	if err != nil {
		return err
	}
	if p.ID != id {
		return ErrNotFound
	}
	if !p.Deleted {
		if err := c.write(dir, Profile{ID: p.ID, Deleted: true}); err != nil {
			return err
		}
	}
	// The tombstone makes deletion durable and prevents legacy re-import
	// if the process exits before cleanup. A repeated delete retries cleanup.
	// Resource files are caller-owned, even at the default path. Other
	// profiles and invocations using --resources can refer to the same file.
	return (&credstore.Store{Dir: dir}).Delete()
}

func (p Profile) ResourcePath() (string, error) {
	if p.Resources != "" {
		return p.Resources, nil
	}
	path := filepath.Join(p.Store.Dir, resourcesFile)
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return path, err
}

func (c Catalog) credentials(dir, id string) *credstore.Store {
	return &credstore.Store{
		Dir:      dir,
		LockFile: filepath.Join(c.Dir, ".lock"),
		Check: func() error {
			p, err := readMetadata(dir)
			if dir == c.Dir && errors.Is(err, ErrNotFound) {
				p, err = c.legacyMetadata()
			}
			if err != nil {
				return err
			}
			if p.ID != id || p.Deleted {
				return ErrNotFound
			}
			return nil
		},
	}
}

func (c Catalog) read(dir string) (Profile, error) {
	p, err := readMetadata(dir)
	if err != nil {
		return Profile{}, err
	}
	p.Store = c.credentials(dir, p.ID)
	return p, nil
}

func readMetadata(dir string) (Profile, error) {
	data, err := os.ReadFile(filepath.Join(dir, metadataFile))
	if errors.Is(err, os.ErrNotExist) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	var p Profile
	if err := json.Unmarshal(data, &p); err != nil || !validID(p.ID) || (!p.Deleted && p.Name == "") {
		return Profile{}, errors.New("stored profile is unreadable")
	}
	return p, nil
}

func (c Catalog) write(dir string, p Profile) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, metadataFile), append(data, '\n'), c.beforeCommit)
}

func newID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 16 && hex.EncodeToString(b) == id
}
