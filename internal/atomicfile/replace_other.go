//go:build !windows

package atomicfile

import (
	"os"
	"path/filepath"
)

func Replace(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(to)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func Read(path string) ([]byte, error) {
	return os.ReadFile(path)
}
