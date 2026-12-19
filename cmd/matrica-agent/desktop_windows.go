//go:build desktop

package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"runtime"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	gui "github.com/lxn/walk/declarative"
	"golang.org/x/sys/windows"
)

func init() {
	desktopMain = runDesktop
}

func runDesktop(args []string) int {
	return runDesktopWindow(args, nil)
}

func runDesktopWindow(args []string, ready func(*walk.MainWindow, func(), func(), func())) int {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const title = "Matrica Agent"
	flags := flag.NewFlagSet(title, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configDir := flags.String("config-dir", "", "پوشهٔ داده")
	resourceFile := flags.String("resources", "", "مسیر فایل Resource")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		if !errors.Is(err, flag.ErrHelp) {
			walk.MsgBox(nil, title, "پارامترهای پذیرفته‌شده: --config-dir DIR، --resources FILE", walk.MsgBoxIconError)
			return 2
		}
		walk.MsgBox(nil, title, "برای انتخاب مسیر داده یا فایل Resource از --config-dir DIR و --resources FILE استفاده کنید.", walk.MsgBoxIconInformation)
		return 0
	}
	store, err := credentialStore(*configDir)
	if err != nil {
		walk.MsgBox(nil, title, err.Error(), walk.MsgBoxIconError)
		return 1
	}

	font, removeFont := desktopFont()
	defer removeFont()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	controller := &agentGUI{ctx: ctx, runner: run, now: time.Now, store: store}
	var (
		window                     *walk.MainWindow
		control, gateway, resource *walk.LineEdit
		node, token                *walk.LineEdit
		credential, state, message *walk.Label
		enrollmentHint             *walk.Label
		enroll, recoverNode        *walk.PushButton
		start, stop, exit          *walk.PushButton
	)
	exiting := false
	refresh := func() {
		view := controller.view()
		switch view.Operation {
		case "running":
			_ = state.SetText("در حال اجرا")
		case "stopping":
			_ = state.SetText("در حال توقف")
		case "enrolling":
			_ = state.SetText("در حال ثبت یا بازیابی")
		default:
			_ = state.SetText("متوقف")
		}
		text := view.Credential
		if view.Node != "" {
			text += "  ·  " + view.Node
		}
		_ = credential.SetText(text)
		_ = message.SetText(view.Message)
		idle := view.Operation == "" && !exiting
		start.SetEnabled(idle)
		enroll.SetEnabled(idle && view.Node == "")
		enrollmentHint.SetVisible(view.Node != "")
		recoverNode.SetEnabled(idle)
		node.SetEnabled(idle && view.Node == "")
		stop.SetEnabled(view.Operation == "running" && !exiting)
	}
	act := func(action string) {
		settings := guiSettings{Control: control.Text(), Gateway: gateway.Text(), Resources: resource.Text()}
		controller.apply(action, settings, token.Text(), node.Text())
		if action == "enroll" || action == "recover" {
			_ = token.SetText("")
		}
		refresh()
	}
	startTunnel := func() { act("start") }
	stopTunnel := func() { act("stop") }
	exitWindow := func() { _ = window.Close() }
	browseResources := func() {
		dialog := walk.FileDialog{Title: "انتخاب فایل Resource", Filter: "JSON (*.json)|*.json|All files (*.*)|*.*", FilePath: resource.Text()}
		if selected, err := dialog.ShowOpen(window); err == nil && selected {
			_ = resource.SetText(dialog.FilePath)
		}
	}
	layout := gui.MainWindow{
		AssignTo: &window, Title: title, Size: gui.Size{Width: 650, Height: 580},
		MinSize: gui.Size{Width: 580, Height: 520}, RightToLeftLayout: true,
		Font: gui.Font{Family: font, PointSize: 10}, Layout: gui.VBox{},
		Children: []gui.Widget{
			gui.GroupBox{Title: "وضعیت دستگاه", Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.Label{Text: "اعتبار محلی"}, gui.Label{AssignTo: &credential},
				gui.Label{Text: "Agent"}, gui.Label{AssignTo: &state},
				gui.Label{Text: "مسیر داده"}, gui.LineEdit{Text: store.Dir, ReadOnly: true},
			}},
			gui.GroupBox{Title: "اجرای Agent", Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.Label{Text: "نشانی Gateway"}, gui.LineEdit{AssignTo: &gateway, Text: os.Getenv("MATRICA_GATEWAY_URL"), CueBanner: "https://agent.example.test"},
				gui.Label{Text: "فایل Resource (اختیاری)"},
				gui.Composite{Layout: gui.HBox{MarginsZero: true}, Children: []gui.Widget{
					gui.LineEdit{AssignTo: &resource, Text: *resourceFile}, gui.PushButton{Text: "انتخاب فایل…", OnClicked: browseResources},
				}},
				gui.PushButton{AssignTo: &start, Text: "شروع", OnClicked: startTunnel},
				gui.PushButton{AssignTo: &stop, Text: "توقف", OnClicked: stopTunnel},
			}},
			gui.GroupBox{Title: "ثبت یا بازیابی دستگاه", Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.Label{Text: "نشانی Control Plane"}, gui.LineEdit{AssignTo: &control, Text: os.Getenv("MATRICA_CONTROL_URL"), CueBanner: "https://control.example.test"},
				gui.Label{Text: "توکن ثبت یا بازیابی"}, gui.LineEdit{AssignTo: &token, PasswordMode: true},
				gui.Label{Text: "شناسهٔ دستگاه برای بازیابی"}, gui.LineEdit{AssignTo: &node, CueBanner: "در صورت نبود اعتبار قبلی"},
				gui.PushButton{AssignTo: &enroll, Text: "ثبت با توکن", OnClicked: func() { act("enroll") }},
				gui.PushButton{AssignTo: &recoverNode, Text: "بازیابی", OnClicked: func() { act("recover") }},
				gui.Label{AssignTo: &enrollmentHint, ColumnSpan: 2, Text: "این دستگاه ثبت شده است. برای دریافت اعتبار تازه، از «بازیابی» استفاده کنید."},
			}},
			gui.Label{AssignTo: &message, Text: " ", MinSize: gui.Size{Height: 25}},
			gui.VSpacer{},
			gui.Composite{Layout: gui.HBox{MarginsZero: true}, Children: []gui.Widget{
				gui.HSpacer{}, gui.PushButton{AssignTo: &exit, Text: "خروج (Exit)", OnClicked: exitWindow},
			}},
		},
	}
	if err := layout.Create(); err != nil {
		walk.MsgBox(nil, title, err.Error(), walk.MsgBoxIconError)
		return 1
	}
	window.Closing().Attach(func(canceled *bool, _ walk.CloseReason) {
		done := controller.pending()
		if done == nil {
			cancel()
			return
		}
		*canceled = true
		if exiting {
			return
		}
		exiting = true
		exit.SetEnabled(false)
		refresh()
		_ = state.SetText("در حال توقف و خروج")
		cancel()
		go func() {
			<-done
			window.Synchronize(func() { _ = window.Close() })
		}()
	})
	refresh()
	go func() {
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				window.Synchronize(func() {
					if ctx.Err() == nil {
						refresh()
					}
				})
			}
		}
	}()
	if ready != nil {
		ready(window, startTunnel, stopTunnel, exitWindow)
	}
	return window.Run()
}

func desktopFont() (string, func()) {
	gdi := windows.NewLazySystemDLL("gdi32.dll")
	add := gdi.NewProc("AddFontMemResourceEx")
	remove := gdi.NewProc("RemoveFontMemResourceEx")
	var count uint32
	handle, _, _ := add.Call(uintptr(unsafe.Pointer(&guiFont[0])), uintptr(len(guiFont)), 0, uintptr(unsafe.Pointer(&count)))
	if handle == 0 {
		return "Segoe UI", func() {}
	}
	return "Estedad", func() { _, _, _ = remove.Call(handle) }
}
