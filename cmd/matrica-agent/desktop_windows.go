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
	"github.com/matricateam/matrica-agent/internal/profile"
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
	profileID := flags.String("profile", "", "شناسهٔ محلی پروفایل")
	controlURL := flags.String("control", os.Getenv("MATRICA_CONTROL_URL"), "نشانی Control Plane")
	gatewayURL := flags.String("gateway", os.Getenv("MATRICA_GATEWAY_URL"), "نشانی Gateway")
	resourceFile := flags.String("resources", "", "مسیر فایل Resource")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		if !errors.Is(err, flag.ErrHelp) {
			walk.MsgBox(nil, title, "پارامترهای پذیرفته‌شده: --config-dir DIR، --profile ID، --control URL، --gateway URL، --resources FILE", walk.MsgBoxIconError)
			return 2
		}
		walk.MsgBox(nil, title, "برای انتخاب پروفایل و مسیر داده از --profile ID و --config-dir DIR استفاده کنید. --resources FILE مسیر فایل Resource را تعیین می‌کند.", walk.MsgBoxIconInformation)
		return 0
	}
	catalog, err := profile.Open(*configDir)
	if err != nil {
		walk.MsgBox(nil, title, explain(err), walk.MsgBoxIconError)
		return 1
	}
	p, err := chooseGUIProfile(catalog, *profileID)
	if err != nil {
		walk.MsgBox(nil, title, explain(err), walk.MsgBoxIconError)
		return 1
	}
	settings := p.Settings
	settings.Control = cliSetting(flags, "control", *controlURL, settings.Control)
	settings.Gateway = cliSetting(flags, "gateway", *gatewayURL, settings.Gateway)
	settings.Resources = cliSetting(flags, "resources", *resourceFile, settings.Resources)

	font, removeFont := desktopFont()
	defer removeFont()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	controller := &agentGUI{ctx: ctx, runner: run, now: time.Now, store: p.Store, catalog: &catalog, profileID: p.ID, profileName: p.Name, settings: settings}
	var (
		window                                                   *walk.MainWindow
		control, gateway, resource                               *walk.LineEdit
		openProfile                                              *walk.Label
		profileList                                              *walk.ComboBox
		profileIDs                                               []string
		profileName, dataDir                                     *walk.LineEdit
		autoConnect                                              *walk.CheckBox
		selectProfile, createProfile, saveProfile, deleteProfile *walk.PushButton
		node, token                                              *walk.LineEdit
		credential, state, message                               *walk.Label
		enrollmentHint                                           *walk.Label
		enroll, recoverNode                                      *walk.PushButton
		start, stop, exit                                        *walk.PushButton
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
		_ = dataDir.SetText(view.Dir)
		_ = openProfile.SetText(view.ProfileName)
		idle := view.Operation == "" && !exiting
		start.SetEnabled(idle)
		enroll.SetEnabled(idle && view.Node == "")
		enrollmentHint.SetVisible(view.Node != "")
		recoverNode.SetEnabled(idle)
		node.SetEnabled(idle && view.Node == "")
		profileList.SetEnabled(idle && len(profileIDs) != 0)
		selectProfile.SetEnabled(idle && len(profileIDs) != 0)
		createProfile.SetEnabled(idle)
		saveProfile.SetEnabled(idle && view.ProfileID != "")
		deleteProfile.SetEnabled(idle && view.ProfileID != "")
		autoConnect.SetEnabled(idle && view.ProfileID != "")
		stop.SetEnabled(view.Operation == "running" && !exiting)
	}
	readSettings := func() guiSettings {
		return guiSettings{
			Control: control.Text(), Gateway: gateway.Text(), Resources: resource.Text(),
			AutoConnect: autoConnect.Checked(),
		}
	}
	syncProfiles := func() {
		profiles, err := controller.profiles()
		if err != nil {
			walk.MsgBox(window, title, explain(err), walk.MsgBoxIconError)
			return
		}
		view := controller.view()
		profileIDs = make([]string, len(profiles))
		names := make([]string, len(profiles))
		selected := -1
		for i, p := range profiles {
			profileIDs[i], names[i] = p.ID, p.Name
			if view.ProfileID == p.ID {
				selected = i
			}
		}
		_ = profileList.SetModel(names)
		_ = profileList.SetCurrentIndex(selected)
	}
	syncSettings := func(view guiView) {
		_ = control.SetText(view.Control)
		_ = gateway.SetText(view.Gateway)
		_ = resource.SetText(view.Resources)
		autoConnect.SetChecked(view.AutoConnect)
		_ = token.SetText("")
		_ = node.SetText("")
	}
	act := func(action string) {
		selected := controller.view().ProfileID
		controller.apply(action, readSettings(), token.Text(), node.Text(), nil)
		if action == "enroll" || action == "recover" {
			_ = token.SetText("")
		}
		if controller.view().ProfileID != selected {
			syncProfiles()
		}
		refresh()
	}
	manage := func(action string) {
		view := controller.view()
		target := ""
		index := profileList.CurrentIndex()
		if index >= 0 && index < len(profileIDs) {
			target = profileIDs[index]
		}
		localOnly := false
		if action == "delete-profile" {
			confirmed := walk.MsgBox(window, "حذف محلی پروفایل",
				"اعتبار و تنظیمات محلی «"+view.ProfileName+"» حذف می‌شوند. لغو دسترسی سرور از داشبورد انجام می‌شود. پروفایل محلی حذف شود؟",
				walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2)
			if confirmed != walk.DlgCmdYes {
				return
			}
			localOnly = true
		}
		controller.manageProfile(action, view.ProfileID, target, profileName.Text(), localOnly, readSettings())
		updated := controller.view()
		if view.ProfileID != updated.ProfileID {
			_ = profileName.SetText("")
			syncSettings(updated)
		}
		syncProfiles()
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
		AssignTo: &window, Title: title, Size: gui.Size{Width: 700, Height: 720},
		MinSize: gui.Size{Width: 600, Height: 645}, RightToLeftLayout: true,
		Font: gui.Font{Family: font, PointSize: 10}, Layout: gui.VBox{},
		Children: []gui.Widget{
			gui.GroupBox{Title: "پروفایل‌های محلی", Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.ComboBox{AssignTo: &profileList, Model: []string{}},
				gui.PushButton{AssignTo: &selectProfile, Text: "بازکردن پروفایل", OnClicked: func() { manage("select-profile") }},
				gui.LineEdit{AssignTo: &profileName, CueBanner: "نام پروفایل تازه", MaxLength: 100},
				gui.PushButton{AssignTo: &createProfile, Text: "ساخت پروفایل", OnClicked: func() { manage("create-profile") }},
				gui.PushButton{AssignTo: &saveProfile, Text: "ذخیرهٔ تنظیمات", OnClicked: func() { manage("save-profile") }},
				gui.PushButton{AssignTo: &deleteProfile, Text: "حذف محلی", OnClicked: func() { manage("delete-profile") }},
			}},
			gui.GroupBox{Title: "وضعیت دستگاه", Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.Label{Text: "پروفایل باز"}, gui.Label{AssignTo: &openProfile},
				gui.Label{Text: "اعتبار محلی"}, gui.Label{AssignTo: &credential},
				gui.Label{Text: "Agent"}, gui.Label{AssignTo: &state},
				gui.Label{Text: "مسیر داده"}, gui.LineEdit{AssignTo: &dataDir, ReadOnly: true},
			}},
			gui.GroupBox{Title: "اجرای Agent", Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.Label{Text: "نشانی Gateway"}, gui.LineEdit{AssignTo: &gateway, Text: settings.Gateway, CueBanner: "https://agent.example.test"},
				gui.Label{Text: "فایل Resource (اختیاری)"},
				gui.Composite{Layout: gui.HBox{MarginsZero: true}, Children: []gui.Widget{
					gui.LineEdit{AssignTo: &resource, Text: settings.Resources}, gui.PushButton{Text: "انتخاب فایل…", OnClicked: browseResources},
				}},
				gui.CheckBox{AssignTo: &autoConnect, ColumnSpan: 2, Text: "ترجیح اتصال خودکار", Checked: settings.AutoConnect},
				gui.PushButton{AssignTo: &start, Text: "شروع", OnClicked: startTunnel},
				gui.PushButton{AssignTo: &stop, Text: "توقف", OnClicked: stopTunnel},
			}},
			gui.GroupBox{Title: "ثبت یا بازیابی دستگاه", Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.Label{Text: "نشانی Control Plane"}, gui.LineEdit{AssignTo: &control, Text: settings.Control, CueBanner: "https://control.example.test"},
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
	syncProfiles()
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
