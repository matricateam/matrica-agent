//go:build !(linux || darwin || freebsd || netbsd || openbsd || windows)

package credstore

import "errors"

// LockPath is not implemented on this platform.
func LockPath(string) (func(), error) {
	return nil, errors.New("file locking is not supported on this platform")
}

// IsPathLocked reports false on platforms without OS file locking.
func IsPathLocked(string) (bool, error) {
	return false, errors.New("file locking is not supported on this platform")
}

// Lock is not implemented on this platform. Enrollment fails closed rather
// than risk two concurrent enrollments overwriting each other.
func (s *Store) Lock() (func(), error) {
	return nil, errors.New("credential store locking is not supported on this platform")
}
