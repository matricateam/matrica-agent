package credstore

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func (s *Store) Lock() (func(), error) {
	path, err := s.prepareLock()
	if err != nil {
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
	unlock := func() { file.Close() }
	if s.Check != nil {
		if err := s.Check(); err != nil {
			unlock()
			return nil, err
		}
	}
	return unlock, nil
}
