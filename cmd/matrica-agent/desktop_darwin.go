//go:build desktop && cgo

package main

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework AppKit -framework WebKit
#include <stdlib.h>
void matricaRunDesktop(const char *url);
void matricaFinishDesktop(void);
void matricaShowDesktopError(void);
*/
import "C"

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func init() {
	// AppKit must run on the original main thread.
	runtime.LockOSThread()
	desktopMain = runDarwinDesktop
}

func runDarwinDesktop(args []string) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if len(args) == 1 && args[0] == "version" {
		return run(ctx, args, os.Stdin, os.Stdout, os.Stderr, time.Now)
	}

	address, output := io.Pipe()
	defer address.Close()
	finished := make(chan int, 1)
	go func() {
		flags := append(append([]string{}, args...), "--no-browser", "--no-tray")
		code := runBrowserGUI(ctx, flags, output, os.Stderr, time.Now, run)
		finished <- code
		output.Close()
	}()
	line, err := bufio.NewReader(address).ReadString('\n')
	if err != nil {
		code := <-finished
		if code != 0 {
			C.matricaShowDesktopError()
		}
		return code
	}

	guiURL := C.CString(strings.TrimSpace(line))
	defer C.free(unsafe.Pointer(guiURL))
	result := make(chan int, 1)
	go func() {
		result <- <-finished
		C.matricaFinishDesktop()
	}()
	C.matricaRunDesktop(guiURL)
	cancel()
	return <-result
}
