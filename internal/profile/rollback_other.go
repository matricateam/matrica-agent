//go:build !windows

package profile

func restrictRollback(string) error { return nil } // MkdirTemp creates mode 0700.
