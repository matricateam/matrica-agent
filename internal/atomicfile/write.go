// Package atomicfile publishes private configuration files after a complete write.
package atomicfile

import (
	"os"
	"path/filepath"
)

func Write(path string, data []byte, beforeReplace func(string) error) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	if writeErr == nil {
		writeErr = tmp.Sync()
	}
	closeErr := tmp.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if beforeReplace != nil {
		if err := beforeReplace(tmp.Name()); err != nil {
			return err
		}
	}
	return Replace(tmp.Name(), path)
}
