//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/matricateam/matrica-agent/internal/credstore"
)

func TestLinuxTrayFallbackWhenDBusUnreachable(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "missing-dbus.sock"))

	if sessionBusAvailable() {
		t.Fatal("expected sessionBusAvailable to return false for missing socket")
	}

	ctx, cancel := context.WithCancel(context.Background())
	gui := &agentGUI{
		ctx:   ctx,
		now:   time.Now,
		store: &credstore.Store{Dir: t.TempDir()},
	}
	stopTray := startTray(ctx, gui, "http://127.0.0.1:8080/test/", cancel)
	// Must not panic when D-Bus session bus was unreachable.
	stopTray()
	cancel()

	guiCtx, guiCancel := context.WithCancel(context.Background())
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runBrowserGUI(guiCtx, []string{"--no-browser", "--config-dir", t.TempDir()}, &stdout, &stderr, time.Now, run)
	}()
	time.Sleep(100 * time.Millisecond)
	guiCancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("runBrowserGUI exited with %d, stderr=%q", code, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runBrowserGUI did not exit cleanly after cancel")
	}
}

func TestLinuxTrayFallbackWhenDBusUnset(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	if sessionBusAvailable() {
		t.Fatal("expected sessionBusAvailable to return false when DBUS_SESSION_BUS_ADDRESS is empty")
	}
	guiCtx, guiCancel := context.WithCancel(context.Background())
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runBrowserGUI(guiCtx, []string{"--no-browser", "--config-dir", t.TempDir()}, &stdout, &stderr, time.Now, run)
	}()
	time.Sleep(100 * time.Millisecond)
	guiCancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("runBrowserGUI exited with %d, stderr=%q", code, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runBrowserGUI did not exit cleanly after cancel")
	}
}

func TestLinuxTraySafeExitWhenStartupFailsAfterInitialProbe(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "missing-dbus.sock"))
	prev := checkSessionBus
	checkSessionBus = func() bool { return true }
	t.Cleanup(func() { checkSessionBus = prev })

	ctx, cancel := context.WithCancel(context.Background())
	gui := &agentGUI{
		ctx:   ctx,
		now:   time.Now,
		store: &credstore.Store{Dir: t.TempDir()},
	}
	stopTray := startTray(ctx, gui, "http://127.0.0.1:8080/test/", cancel)
	// Allow onReady goroutine to fire before shutdown, reproducing the exact
	// fyne.io/systray partial-startup state where instance.conn remains nil.
	time.Sleep(50 * time.Millisecond)
	stopTray()
	cancel()

	guiCtx, guiCancel := context.WithCancel(context.Background())
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runBrowserGUI(guiCtx, []string{"--no-browser", "--config-dir", t.TempDir()}, &stdout, &stderr, time.Now, run)
	}()
	time.Sleep(100 * time.Millisecond)
	guiCancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("runBrowserGUI exited with %d after failed tray startup, stderr=%q", code, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runBrowserGUI did not exit cleanly after failed tray startup")
	}
}
