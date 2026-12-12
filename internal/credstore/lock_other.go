//go:build !(linux || darwin || freebsd || netbsd || openbsd || windows)

package credstore

import "errors"

// Lock is not implemented on this platform. Enrollment fails closed rather
// than risk two concurrent enrollments overwriting each other.
func (s *Store) Lock() (func(), error) {
	return nil, errors.New("credential store locking is not supported on this platform")
}
