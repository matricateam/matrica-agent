package main

import (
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
// pasted. It reports false when f is not a terminal, for example a pipe.
func disableEcho(f *os.File) (restore func(), ok bool) {
	var old syscall.Termios
	if termios(f.Fd(), syscall.TCGETS, &old) != nil {
		return nil, false
	}
	quiet := old
	quiet.Lflag &^= syscall.ECHO
	quiet.Lflag |= syscall.ICANON | syscall.ISIG
	if termios(f.Fd(), syscall.TCSETS, &quiet) != nil {
		return nil, false
	}
	return func() { termios(f.Fd(), syscall.TCSETS, &old) }, true
}
