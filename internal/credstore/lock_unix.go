//go:build linux || darwin || freebsd || netbsd || openbsd

package credstore

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// LockPath acquires a non-blocking exclusive OS lock on path.
// The OS releases the lock automatically when the returned function is called
// or if the process exits or crashes.
func LockPath(path string) (func(), error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(dir, 0o700)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}, nil
}

// IsPathLocked reports whether another open file description currently holds
// LockPath(path). It does not create the lock file if it does not exist.
func IsPathLocked(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
	return false, nil
}

// Lock takes an exclusive, non-blocking lock on the store directory for
// one enrollment or recovery. It fails with ErrBusy while another process
// holds it. The lock is released by the returned function or when the
// process exits.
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
