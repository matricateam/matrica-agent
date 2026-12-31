package credstore

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"
)

// LockPath acquires a non-blocking exclusive OS lock on path.
// The OS releases the lock automatically when the returned function is called
// or if the process exits or crashes.
func LockPath(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	handle := windows.Handle(file.Fd())
	var offset windows.Overlapped
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &offset); err != nil {
		file.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrBusy
		}
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			var rel windows.Overlapped
			_ = windows.UnlockFileEx(handle, 0, 1, 0, &rel)
			_ = file.Close()
		})
	}, nil
}

// IsPathLocked reports whether another handle currently holds LockPath(path).
// It does not create the lock file if it does not exist.
func IsPathLocked(path string) (bool, error) {
	file, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	handle := windows.Handle(file.Fd())
	var offset windows.Overlapped
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &offset); err != nil {
		_ = file.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return true, nil
		}
		return false, err
	}
	var rel windows.Overlapped
	_ = windows.UnlockFileEx(handle, 0, 1, 0, &rel)
	_ = file.Close()
	return false, nil
}

func (s *Store) Lock() (func(), error) {
	path, err := s.prepareLock()
	if err != nil {
		return nil, err
	}
	unlock, err := LockPath(path)
	if err != nil {
		return nil, err
	}
	if s.Check != nil {
		if err := s.Check(); err != nil {
			unlock()
			return nil, err
		}
	}
	return unlock, nil
}
