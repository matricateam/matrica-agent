//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"sync"
	"time"

	"fyne.io/systray"
	"github.com/godbus/dbus/v5"
)

var checkSessionBus = sessionBusAvailable

func sessionBusAvailable() bool {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return false
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// safeEnd invokes fyne.io/systray's shutdown hook while guarding against its
// nil-connection panic when nativeStart returns early after a D-Bus failure.
func safeEnd(end func()) {
	if end == nil {
		return
	}
	defer func() {
		_ = recover()
	}()
	end()
}

func startTray(ctx context.Context, gui *agentGUI, url string, cancel context.CancelFunc) func() {
	if !checkSessionBus() {
		return func() {}
	}
	const title = "Matrica Agent"
	trayCtx, stopLoop := context.WithCancel(ctx)
	var (
		start, end func()
		once       sync.Once
	)
	onReady := func() {
		if icon := trayIconPNG(); len(icon) > 0 {
			systray.SetIcon(icon)
		}
		systray.SetTitle(title)
		systray.SetTooltip(title + " — متوقف")
		systray.SetOnTapped(func() { openGUI(url) })

		showItem := systray.AddMenuItem("نمایش پنجره", "باز کردن رابط کاربری Matrica Agent")
		systray.AddSeparator()
		startItem := systray.AddMenuItem("شروع", "شروع اتصال Tunnel")
		stopItem := systray.AddMenuItem("توقف", "توقف اتصال Tunnel")
		systray.AddSeparator()
		exitItem := systray.AddMenuItem("خروج (Exit)", "توقف Agent و خروج کامل")

		syncState := func() {
			view := gui.view()
			var statusText string
			switch view.Operation {
			case "running":
				statusText = "در حال اجرا"
			case "stopping":
				statusText = "در حال توقف"
			case "enrolling":
				statusText = "در حال ثبت یا بازیابی"
			default:
				statusText = "متوقف"
			}
			systray.SetTooltip(title + " — " + statusText)
			if view.Operation == "" {
				startItem.Enable()
			} else {
				startItem.Disable()
			}
			if view.Operation == "running" {
				stopItem.Enable()
			} else {
				stopItem.Disable()
			}
		}
		syncState()

		go func() {
			ticker := time.NewTicker(400 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-trayCtx.Done():
					return
				case <-ticker.C:
					syncState()
				case <-showItem.ClickedCh:
					openGUI(url)
				case <-startItem.ClickedCh:
					view := gui.view()
					gui.apply("start", view.guiSettings, "", "", &view.ProfileID)
					syncState()
				case <-stopItem.ClickedCh:
					view := gui.view()
					gui.apply("stop", view.guiSettings, "", "", nil)
					syncState()
				case <-exitItem.ClickedCh:
					view := gui.view()
					gui.apply("exit", view.guiSettings, "", "", nil)
					cancel()
					return
				}
			}
		}()
	}
	start, end = systray.RunWithExternalLoop(onReady, func() { stopLoop() })
	start()
	return func() {
		once.Do(func() {
			stopLoop()
			safeEnd(end)
		})
	}
}

func trayIconPNG() []byte {
	const size = 32
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	bg := color.NRGBA{R: 0x20, G: 0x58, B: 0x49, A: 0xff}
	fg := color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	for y := 2; y < size-2; y++ {
		for x := 2; x < size-2; x++ {
			img.SetNRGBA(x, y, bg)
		}
	}
	// Simple "M" glyph for Matrica.
	for y := 9; y <= 22; y++ {
		for dx := 0; dx < 3; dx++ {
			img.SetNRGBA(8+dx, y, fg)
			img.SetNRGBA(21+dx, y, fg)
		}
	}
	for i := 0; i < 6; i++ {
		for dx := 0; dx < 2; dx++ {
			img.SetNRGBA(10+i+dx, 10+i, fg)
			img.SetNRGBA(20-i+dx, 10+i, fg)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}
