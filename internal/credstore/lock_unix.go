//go:build linux || darwin || freebsd || netbsd || openbsd

package credstore

import (
	"errors"
	"os"
	"syscall"
)

// Lock takes an exclusive, non-blocking lock on the store directory for
// one enrollment or recovery. It fails with ErrBusy while another process
// holds it. The lock is released by the returned function or when the
// process exits.
func (s *Store) Lock() (func(), error) {
	path, err := s.prepareLock()
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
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
	unlock := func() { f.Close() }
	if s.Check != nil {
		if err := s.Check(); err != nil {
			unlock()
			return nil, err
		}
	}
	return unlock, nil
}
