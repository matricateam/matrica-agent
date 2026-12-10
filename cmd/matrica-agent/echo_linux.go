package main

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

func termios(fd uintptr, req uintptr, t *syscall.Termios) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(t))); errno != 0 {
		return errno
	}
	return nil
}

// disableEcho turns off terminal echo on f while a secret is typed or
// pasted. It returns a nil restore function for non-terminal input.
func disableEcho(f *os.File) (restore func(), err error) {
	var old syscall.Termios
	if err := termios(f.Fd(), syscall.TCGETS, &old); err != nil {
		if errors.Is(err, syscall.ENOTTY) {
			return nil, nil
		}
		return nil, err
	}
	quiet := old
	quiet.Lflag &^= syscall.ECHO | syscall.ECHONL
	quiet.Lflag |= syscall.ICANON | syscall.ISIG
	if err := termios(f.Fd(), syscall.TCSETS, &quiet); err != nil {
		return nil, err
	}
	return func() { termios(f.Fd(), syscall.TCSETS, &old) }, nil
}
