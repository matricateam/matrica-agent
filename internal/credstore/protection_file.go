//go:build !linux && !windows

package credstore

func protect([]byte, *protectedRecord) (protectedRecord, error) { return protectedRecord{}, nil }
func unprotect(protectedRecord) ([]byte, error)                 { return nil, errProtection }
func forgetProtection(protectedRecord) error                    { return nil }
