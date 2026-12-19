package profile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/matricateam/matrica-agent/internal/atomicfile"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

// ExportLegacy prepares the files understood by the previous Agent in a new,
// private directory. It only exports the migrated default profile and leaves
// the running installation unmodified.
func (c Catalog) ExportLegacy(destination string) error {
	p, err := c.Resolve("", false)
	if err != nil {
		return err
	}
	if !p.Migrated {
		return errors.New("پروفایل مهاجرت‌یافته‌ای برای بازگشت وجود ندارد")
	}
	unlock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlock()
	destination, err = filepath.Abs(destination)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(destination); err == nil {
		return errors.New("مسیر بازگشت باید پوشه‌ای تازه باشد")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(destination), ".matrica-rollback-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := restrictRollback(dir); err != nil {
		return err
	}
	record, err := p.Store.Load()
	if err == nil {
		data, err := json.MarshalIndent(record, "", "  ")
		if err != nil {
			return err
		}
		defer clear(data)
		if err := atomicfile.Write(filepath.Join(dir, "credential.json"), data, nil); err != nil {
			return err
		}
	} else if !errors.Is(err, credstore.ErrNotFound) {
		return err
	}
	resource, err := os.ReadFile(filepath.Join(c.Dir, resourcesFile))
	if err == nil {
		if err := atomicfile.Write(filepath.Join(dir, resourcesFile), resource, nil); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return atomicfile.Replace(dir, destination)
}
