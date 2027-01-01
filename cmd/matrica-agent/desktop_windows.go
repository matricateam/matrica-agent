//go:build desktop

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	gui "github.com/lxn/walk/declarative"
	"github.com/matricateam/matrica-agent/internal/agent"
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
	defer runtime.LockOSThread()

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

	var activateWindow atomic.Pointer[func()]
	releaseInstance, activated, err := acquireGUIInstance(catalog.Dir, func() {
		if fn := activateWindow.Load(); fn != nil {
			(*fn)()
		}
	})
	if err != nil {
		walk.MsgBox(nil, title, explain(err), walk.MsgBoxIconError)
		return 1
	}
	if activated {
		return 0
	}
	defer releaseInstance()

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
		notify                                                   *walk.NotifyIcon
		trayStart, trayStop                                      *walk.Action
		control, gateway, resource                               *walk.LineEdit
		openProfile, activeConnections                           *walk.Label
		profileList                                              *walk.ComboBox
		profileIDs                                               []string
		profileName, dataDir                                     *walk.LineEdit
		autoConnect                                              *walk.CheckBox
		selectProfile, createProfile, saveProfile, deleteProfile *walk.PushButton
		node, token, pairingCodeEdit                                           *walk.LineEdit
		pairingBox                                                             *walk.Composite
		credential, state, serviceHealth, message                              *walk.Label
		enrollmentHint, pairingMeta                                            *walk.Label
		enroll, enrollHeadless, copyPairing, cancelEnroll, recoverNode, resetCred *walk.PushButton
		start, stop, exit                                                      *walk.PushButton
	)
	exiting := false
	quitting := false
	trayNotified := false
	refresh := func() {
		view := controller.view()
		statusText := view.TunnelLabel
		switch view.Operation {
		case "stopping":
			statusText = "در حال توقف"
		case "enrolling":
			if view.PairingCode != "" {
				statusText = "منتظر تأیید کد تطبیق در داشبورد"
			} else {
				statusText = "در حال ثبت یا بازیابی"
			}
		}
		if view.TunnelStatus.TunnelID != "" && view.TunnelStatus.Phase == agent.PhaseConnected {
			statusText += "  ·  " + view.TunnelStatus.TunnelID
		}
		_ = state.SetText(statusText)
		if notify != nil {
			tip := fmt.Sprintf("%s — %s (فعال: %d)", title, statusText, view.ActiveCount)
			_ = notify.SetToolTip(tip)
		}
		_ = activeConnections.SetText(formatActiveConnections(view))
		_ = serviceHealth.SetText(formatServiceHealthSummary(view.TunnelStatus.Services))
		text := view.Credential
		if view.Node != "" {
			text += "  ·  " + view.Node
		}
		_ = credential.SetText(text)
		msgText := view.Message
		if msgText == "" && view.TunnelStatus.ErrorMessage != "" {
			msgText = view.TunnelStatus.ErrorMessage
		}
		_ = message.SetText(msgText)
		_ = dataDir.SetText(view.Dir)
		_ = openProfile.SetText(view.ProfileName)
		idle := view.Operation == "" && !exiting
		running := view.Operation == "running" && !exiting
		enrolling := view.Operation == "enrolling" && !exiting
		hasPairing := view.PairingCode != ""
		start.SetEnabled(idle)
		if trayStart != nil {
			_ = trayStart.SetEnabled(idle)
		}
		enroll.SetEnabled(idle && view.Node == "")
		enrollHeadless.SetEnabled(idle && view.Node == "")
		pairingBox.SetVisible(enrolling || hasPairing)
		wantCode := view.PairingCode
		if wantCode == "" && enrolling {
			wantCode = "در حال دریافت کد…"
		}
		if pairingCodeEdit.Text() != wantCode {
			_ = pairingCodeEdit.SetText(wantCode)
		}
		copyPairing.SetEnabled(hasPairing && !exiting)
		cancelEnroll.SetEnabled(enrolling)
		pairingMeta.SetVisible(hasPairing)
		if hasPairing {
			meta := "کد را در داشبورد تأیید کنید تا دستگاه خودکار ثبت شود."
			if view.PairingExpiresAt != nil && !view.PairingExpiresAt.IsZero() {
				meta += " مهلت تا " + view.PairingExpiresAt.UTC().Format(time.RFC3339)
			}
			if pairingMeta.Text() != meta {
				_ = pairingMeta.SetText(meta)
			}
		}
		enrollmentHint.SetVisible(view.Node != "")
		recoverNode.SetEnabled(idle)
		resetCred.SetEnabled(idle && view.Node != "")
		resetCred.SetVisible(view.Node != "")
		node.SetEnabled(idle && view.Node == "")
		// Switching or creating profiles stays enabled while other profiles run.
		profileList.SetEnabled(!exiting && len(profileIDs) != 0)
		selectProfile.SetEnabled(!exiting && len(profileIDs) != 0)
		createProfile.SetEnabled(!exiting)
		saveProfile.SetEnabled(idle && view.ProfileID != "")
		deleteProfile.SetEnabled(idle && view.ProfileID != "")
		autoConnect.SetEnabled(idle && view.ProfileID != "")
		stop.SetEnabled(running)
		if trayStop != nil {
			_ = trayStop.SetEnabled(running)
		}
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
	showWindow := func() {
		restoreForeground(uintptr(window.Handle()))
		window.Show()
		_ = window.Activate()
	}
	startTunnel := func() { act("start") }
	stopTunnel := func() { act("stop") }
	exitWindow := func() {
		quitting = true
		_ = window.Close()
	}
	browseResources := func() {
		dialog := walk.FileDialog{Title: "انتخاب فایل Resource", Filter: "JSON (*.json)|*.json|All files (*.*)|*.*", FilePath: resource.Text()}
		if selected, err := dialog.ShowOpen(window); err == nil && selected {
			_ = resource.SetText(dialog.FilePath)
		}
	}
	copyPairingCode := func() {
		code := controller.view().PairingCode
		if code == "" {
			return
		}
		if err := walk.Clipboard().SetText(code); err != nil {
			controller.setMessage("کپی کد تطبیق ممکن نشد.")
			refresh()
			return
		}
		controller.setMessage("کد تطبیق کپی شد. آن را در داشبورد تأیید کنید.")
		refresh()
	}
	layout := gui.MainWindow{
		AssignTo: &window, Title: title, Size: gui.Size{Width: 740, Height: 820},
		MinSize: gui.Size{Width: 620, Height: 720}, RightToLeftLayout: true,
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
			gui.GroupBox{Title: "وضعیت دستگاه و تونل", Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.Label{Text: "پروفایل باز"}, gui.Label{AssignTo: &openProfile},
				gui.Label{Text: "اتصال‌های فعال"}, gui.Label{AssignTo: &activeConnections},
				gui.Label{Text: "اعتبار محلی"}, gui.Label{AssignTo: &credential},
				gui.Label{Text: "وضعیت تونل"}, gui.Label{AssignTo: &state},
				gui.Label{Text: "سلامت سرویس‌ها"}, gui.Label{AssignTo: &serviceHealth},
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
				gui.Label{Text: "توکن ثبت یا بازیابی"}, gui.LineEdit{AssignTo: &token, PasswordMode: true, CueBanner: "برای ثبت با کد تطبیق لازم نیست"},
				gui.Label{Text: "شناسهٔ دستگاه برای بازیابی"}, gui.LineEdit{AssignTo: &node, CueBanner: "در صورت نبود اعتبار قبلی"},
				gui.PushButton{AssignTo: &enroll, Text: "ثبت با توکن", OnClicked: func() { act("enroll") }},
				gui.PushButton{AssignTo: &enrollHeadless, Text: "ثبت با کد تطبیق", OnClicked: func() { act("enroll-headless") }},
				gui.Composite{AssignTo: &pairingBox, ColumnSpan: 2, Visible: false, Layout: gui.HBox{MarginsZero: true}, Children: []gui.Widget{
					gui.Label{Text: "کد تطبیق"},
					gui.LineEdit{AssignTo: &pairingCodeEdit, ReadOnly: true},
					gui.PushButton{AssignTo: &copyPairing, Text: "کپی کد", OnClicked: copyPairingCode},
					gui.PushButton{AssignTo: &cancelEnroll, Text: "لغو ثبت", OnClicked: func() { act("cancel-enroll") }},
				}},
				gui.Label{AssignTo: &pairingMeta, ColumnSpan: 2, Visible: false},
				gui.PushButton{AssignTo: &recoverNode, Text: "بازیابی", OnClicked: func() { act("recover") }},
				gui.PushButton{AssignTo: &resetCred, Text: "پاک کردن اعتبار محلی (ثبت جدید)", OnClicked: func() {
					if walk.MsgBox(window, title, "اعتبار محلی این دستگاه پاک شود تا بتوانید دوباره ثبت کنید؟", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) == walk.DlgCmdYes {
						act("reset")
					}
				}},
				gui.Label{AssignTo: &enrollmentHint, ColumnSpan: 2, Text: "این دستگاه ثبت شده است. برای اعتبار تازه از «بازیابی»، یا پس از حذف در پنل از «پاک کردن اعتبار محلی» استفاده کنید."},
			}},
			gui.Label{AssignTo: &message, Text: " ", MinSize: gui.Size{Height: 25}},
			gui.VSpacer{},
			gui.Composite{Layout: gui.HBox{MarginsZero: true}, Children: []gui.Widget{
				gui.PushButton{Text: "درخواست‌های سرویس", OnClicked: func() { showServices(window, controller) }},
				gui.PushButton{Text: "گزارش تشخیصی", OnClicked: func() { showDiagnostics(window, controller) }},
				gui.HSpacer{},
				gui.PushButton{AssignTo: &exit, Text: "خروج (Exit)", OnClicked: exitWindow},
			}},
		},
	}
	if err := layout.Create(); err != nil {
		walk.MsgBox(nil, title, err.Error(), walk.MsgBoxIconError)
		return 1
	}
	bringToFront := func() {
		window.Synchronize(showWindow)
	}
	activateWindow.Store(&bringToFront)

	if icon := walk.IconApplication(); icon != nil {
		_ = window.SetIcon(icon)
	}
	if ni, err := walk.NewNotifyIcon(window); err == nil {
		notify = ni
		defer func() { _ = notify.Dispose() }()
		if icon := walk.IconApplication(); icon != nil {
			_ = notify.SetIcon(icon)
		}
		_ = notify.SetToolTip(title)
		notify.MouseDown().Attach(func(_, _ int, button walk.MouseButton) {
			if button == walk.LeftButton {
				showWindow()
			}
		})
		notify.MessageClicked().Attach(showWindow)

		showAction := walk.NewAction()
		_ = showAction.SetText("نمایش پنجره")
		showAction.Triggered().Attach(showWindow)

		trayStart = walk.NewAction()
		_ = trayStart.SetText("شروع")
		trayStart.Triggered().Attach(startTunnel)

		trayStop = walk.NewAction()
		_ = trayStop.SetText("توقف")
		trayStop.Triggered().Attach(stopTunnel)

		exitAction := walk.NewAction()
		_ = exitAction.SetText("خروج (Exit)")
		exitAction.Triggered().Attach(exitWindow)

		actions := notify.ContextMenu().Actions()
		_ = actions.Add(showAction)
		_ = actions.Add(walk.NewSeparatorAction())
		_ = actions.Add(trayStart)
		_ = actions.Add(trayStop)
		_ = actions.Add(walk.NewSeparatorAction())
		_ = actions.Add(exitAction)
		_ = notify.SetVisible(true)
	}
	window.Closing().Attach(func(canceled *bool, reason walk.CloseReason) {
		if !quitting && notify != nil && reason == walk.CloseReasonUser {
			*canceled = true
			window.Hide()
			if !trayNotified {
				trayNotified = true
				_ = notify.ShowInfo(title, "برنامه در نوار وظیفه (System Tray) فعال است. برای خروج کامل، روی آیکون کلیک راست کنید و «خروج (Exit)» را بزنید.")
			}
			return
		}
		controller.stopAll()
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
			window.Synchronize(func() {
				quitting = true
				_ = window.Close()
			})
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

func restoreForeground(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	const swRestore = 9
	_, _, _ = user32.NewProc("ShowWindow").Call(hwnd, swRestore)
	_, _, _ = user32.NewProc("SetForegroundWindow").Call(hwnd)
}

func formatActiveConnections(view guiView) string {
	var parts []string
	for _, s := range view.ProfileSummaries {
		if s.Operation == "running" || s.TunnelStatus.Phase == agent.PhaseConnected || s.TunnelStatus.Phase == agent.PhaseConnecting || s.TunnelStatus.Phase == agent.PhaseRetrying {
			parts = append(parts, s.Name+": "+s.TunnelLabel)
		}
	}
	if len(parts) == 0 {
		return "۰ پروفایل فعال"
	}
	return fmt.Sprintf("%d پروفایل فعال (%s)", len(parts), strings.Join(parts, " · "))
}

func formatServiceHealthSummary(services []agent.ServiceHealth) string {
	if len(services) == 0 {
		return "سرویسی گزارش نشده است"
	}
	parts := make([]string, 0, len(services))
	for _, s := range services {
		label := s.Name
		if label == "" {
			label = s.ID
		}
		entry := label + ": " + agent.ServiceStatusLabel(s.Status)
		if s.ErrorReason != "" {
			entry += " (" + agent.ServiceReasonLabel(s.ErrorReason) + ")"
		}
		parts = append(parts, entry)
	}
	return strings.Join(parts, "  ·  ")
}

func showDiagnostics(owner *walk.MainWindow, g *agentGUI) {
	view := g.view()
	var lines []string
	lines = append(lines, view.DiagnosticReport)
	if len(view.ProfileSummaries) > 1 {
		lines = append(lines, "", "--- خلاصهٔ همهٔ پروفایل‌ها ---")
		for _, s := range view.ProfileSummaries {
			lines = append(lines, s.TunnelStatus.DiagnosticReport(s.Name, s.Node), "")
		}
	}
	report := strings.TrimSpace(strings.Join(lines, "\n"))
	var dlg *walk.Dialog
	_, err := (gui.Dialog{
		AssignTo:          &dlg,
		Title:             "گزارش تشخیصی (بدون اطلاعات حساس)",
		RightToLeftLayout: true,
		MinSize:           gui.Size{Width: 540, Height: 380},
		Layout:            gui.VBox{},
		Children: []gui.Widget{
			gui.TextEdit{Text: report, ReadOnly: true, VScroll: true},
			gui.Composite{Layout: gui.HBox{MarginsZero: true}, Children: []gui.Widget{
				gui.HSpacer{},
				gui.PushButton{Text: "بستن", OnClicked: func() { dlg.Accept() }},
			}},
		},
	}).Run(owner)
	if err != nil {
		walk.MsgBox(owner, "گزارش تشخیصی", report, walk.MsgBoxIconInformation)
	}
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

func showServices(owner *walk.MainWindow, g *agentGUI) {
	view := g.view()
	svcs := g.servicesFor(view.ProfileID)
	requests := svcs.Requests()
	if len(requests) == 0 {
		active := svcs.Active()
		if len(active) == 0 {
			walk.MsgBox(owner, "سرویس‌ها", "درخواست جدیدی موجود نیست", walk.MsgBoxIconInformation)
			return
		}
		var lines []string
		lines = append(lines, "درخواست تازه‌ای در انتظار نیست. سرویس‌های تأییدشدهٔ این نشست:")
		for _, item := range active {
			lines = append(lines, "نام: ⁨"+item.Name+"⁩ · شناسه: ⁦"+item.ID+"⁩ · مقصد: ⁦"+item.Target.URL+item.Target.HealthPath+"⁩")
		}
		walk.MsgBox(owner, "سرویس‌ها", strings.Join(lines, "\n"), walk.MsgBoxIconInformation)
		return
	}
	for _, entry := range requests {
		var dialog *walk.Dialog
		var address, path *walk.LineEdit
		var status *walk.Label
		health := entry.Target.HealthPath
		if health == "" {
			health = "/"
		}
		key := entry.Key
		decide := func(approve bool) {
			if err := svcs.Decide(key, approve); err != nil {
				status.SetText(err.Error())
				return
			}
			dialog.Accept()
		}
		test := func() {
			err := svcs.Test(g.ctx, key, address.Text(), path.Text())
			for _, current := range svcs.Requests() {
				if current.ID != entry.ID || current.Name != entry.Name || current.Kind != entry.Kind {
					continue
				}
				key = current.Key
				_ = address.SetText(current.Target.URL)
				if current.Target.HealthPath != "" {
					_ = path.SetText(current.Target.HealthPath)
				}
				if err != nil {
					status.SetText(err.Error())
					return
				}
				if current.Tested {
					summary := strings.Join([]string{
						"آزمون موفق بود. اتصال به این مقصد را تأیید می‌کنید؟",
						"نام سرویس: ⁨" + current.Name + "⁩",
						"پروتکل: ⁦" + current.Kind + "⁩",
						"میزبان: ⁦" + current.Host() + "⁩",
						"پورت: ⁦" + current.Port() + "⁩",
						"مسیر سلامت: ⁦" + current.Target.HealthPath + "⁩",
						"نشانی: ⁦" + current.Target.URL + "⁩",
					}, "\n")
					if walk.MsgBox(dialog, "تأیید مقصد", summary, walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) == walk.DlgCmdYes {
						decide(true)
					}
				}
				return
			}
			status.SetText("درخواست تغییر کرد. پنجره را دوباره باز کنید.")
		}
		_, err := (gui.Dialog{AssignTo: &dialog, Title: "تأیید سرویس محلی", RightToLeftLayout: true, MinSize: gui.Size{Width: 480, Height: 290}, Layout: gui.VBox{}, Children: []gui.Widget{
			gui.Composite{Layout: gui.Grid{Columns: 2}, Children: []gui.Widget{
				gui.Label{Text: "نام سرویس"}, gui.Label{Text: "⁨" + entry.Name + "⁩"},
				gui.Label{Text: "شناسهٔ سرویس"}, gui.Label{Text: "⁦" + entry.ID + "⁩"},
				gui.Label{Text: "پروتکل"}, gui.Label{Text: "⁦" + entry.Kind + "⁩"},
				gui.Label{Text: "نشانی محلی با پورت"}, gui.LineEdit{AssignTo: &address, Text: entry.Target.URL, CueBanner: entry.Kind + "://127.0.0.1:8080"},
				gui.Label{Text: "مسیر سلامت"}, gui.LineEdit{AssignTo: &path, Text: health, CueBanner: "/health"},
			}},
			gui.Label{AssignTo: &status, Text: entry.Message},
			gui.Composite{Layout: gui.HBox{MarginsZero: true}, Children: []gui.Widget{
				gui.PushButton{Text: "آزمون و بررسی مقصد", OnClicked: test},
				gui.PushButton{Text: "رد درخواست", OnClicked: func() { decide(false) }},
			}},
		}}).Run(owner)
		if err != nil {
			walk.MsgBox(owner, "خطا", "نمایش درخواست ممکن نشد", walk.MsgBoxIconError)
		}
	}
}
