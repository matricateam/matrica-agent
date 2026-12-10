//go:build linux || darwin || freebsd || netbsd || openbsd

package credstore

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// Lock takes an exclusive, non-blocking lock on the store directory for
// one enrollment or recovery. It fails with ErrBusy while another process
// holds it. The lock is released by the returned function or when the
// process exits.
func (s *Store) Lock() (func(), error) {
	if err := s.ensureDir(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
