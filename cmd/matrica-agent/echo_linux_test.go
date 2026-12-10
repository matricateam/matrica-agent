package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// openPTY returns the master and slave ends of a new pseudo-terminal.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	var unlock int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		t.Skipf("unlockpt: %v", e)
	}
	var n uint32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); e != 0 {
		t.Skipf("ptsname: %v", e)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("open slave: %v", err)
	}
	t.Cleanup(func() { s.Close(); m.Close() })
	return m, s
}

func TestPromptHidesTypedTokenOnTerminal(t *testing.T) {
	master, slave := openPTY(t)
	var before syscall.Termios
	if err := termios(slave.Fd(), syscall.TCGETS, &before); err != nil || before.Lflag&syscall.ECHO == 0 {
		t.Skip("terminal does not echo by default")
	}

	// Collect everything the terminal shows.
	shown := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		chunk := make([]byte, 256)
		for {
			n, err := master.Read(chunk)
			buf.Write(chunk[:n])
			if err != nil {
				break
			}
		}
		shown <- buf.String()
	}()

	go func() {
		time.Sleep(100 * time.Millisecond)
		master.Write([]byte("enr_test_valid\n"))
	}()
	var stderr bytes.Buffer
	got, err := prompt(context.Background(), slave, bufio.NewReader(slave), &stderr, "token: ")
	if err != nil || got != "enr_test_valid" {
		t.Fatalf("got %q %v", got, err)
	}
	var after syscall.Termios
	if err := termios(slave.Fd(), syscall.TCGETS, &after); err != nil || after.Lflag != before.Lflag {
		t.Fatalf("terminal mode not restored: %v", err)
	}
	slave.Close() // the master read ends once no slave descriptor is open
	if out := <-shown; strings.Contains(out, "enr_test_valid") {
		t.Fatalf("terminal echoed the token: %q", out)
	}
}

func TestPromptStopsOnCancel(t *testing.T) {
	_, slave := openPTY(t)
	ctx, cancel := context.WithCancel(context.Background())
	var before, after syscall.Termios
	termios(slave.Fd(), syscall.TCGETS, &before)
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	if _, err := prompt(ctx, slave, bufio.NewReader(slave), &bytes.Buffer{}, "token: "); err != context.Canceled {
		t.Fatalf("got %v", err)
	}
	termios(slave.Fd(), syscall.TCGETS, &after)
	if after.Lflag != before.Lflag {
		t.Fatal("terminal mode not restored after cancel")
	}
}
