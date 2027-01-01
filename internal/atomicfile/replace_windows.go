package atomicfile

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func isTransientShareError(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

func Replace(from, to string) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	const flags = windows.MOVEFILE_REPLACE_EXISTING | windows.MOVEFILE_WRITE_THROUGH
	for attempt := range 10 {
		err = windows.MoveFileEx(src, dst, flags)
		if err == nil || !isTransientShareError(err) {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
	}
	return err
}

// Read reads path, retrying briefly on Windows transient sharing violations
// that can occur when another goroutine or process atomically replaces path.
func Read(path string) ([]byte, error) {
	var data []byte
	var err error
	for attempt := range 6 {
		data, err = os.ReadFile(path)
		if err == nil || !isTransientShareError(err) {
			return data, err
		}
		time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
	}
	return data, err
}
