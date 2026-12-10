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

	// Type as soon as the prompt is visible and collect everything displayed.
	const label = "token: "
	shown := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		chunk := make([]byte, 256)
		sent := false
		for {
			n, err := master.Read(chunk)
			buf.Write(chunk[:n])
			if err != nil {
				break
			}
			if !sent && strings.Contains(buf.String(), label) {
				sent = true
				master.Write([]byte("enr_test_valid\n"))
			}
		}
		shown <- buf.String()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := prompt(ctx, slave, bufio.NewReader(slave), slave, label)
	if err != nil || got != "enr_test_valid" {
		t.Fatalf("prompt did not return the entered token: %v", err)
	}
	var after syscall.Termios
	if err := termios(slave.Fd(), syscall.TCGETS, &after); err != nil || after.Lflag != before.Lflag {
		t.Fatalf("terminal mode not restored: %v", err)
	}
	slave.Close() // the master read ends once no slave descriptor is open
	if out := <-shown; strings.Contains(out, "enr_test_valid") {
		t.Fatal("terminal echoed the token")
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

func TestPromptReadsTokenFromStdinPipe(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	const token = "enr_test_valid"
	if _, err := writer.WriteString(token + "\n"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var stderr bytes.Buffer
	got, err := prompt(ctx, reader, bufio.NewReader(reader), &stderr, "token: ")
	if err != nil || got != token || strings.Contains(stderr.String(), token) {
		t.Fatalf("prompt did not read the piped token privately: %v", err)
	}
}
