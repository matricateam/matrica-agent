//go:build desktop

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

const (
	desktopTitle = "Matrica Agent"

	// Win32 window messages.
	wmNull            = 0x0000
	wmDestroy         = 0x0002
	wmMove            = 0x0003
	wmSize            = 0x0005
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmGetMinMaxInfo   = 0x0024
	wmLButtonUp       = 0x0202
	wmRButtonUp       = 0x0205
	wmMoving          = 0x0216
	wmDPIChanged      = 0x02E0
	wmContextMenu     = 0x007B
	wmApp             = 0x8000

	wmAppTray     = wmApp + 1
	wmAppActivate = wmApp + 2
	wmAppQuit     = wmApp + 3
	wmAppRefresh  = wmApp + 4
	wmAppReload   = wmApp + 5

	// Win32 window styles and show commands.
	wsOverlappedWindow = 0x00CF0000
	wsClipChildren     = 0x02000000
	swHide             = 0
	swShow             = 5
	swRestore          = 9
	spiGetWorkArea     = 0x0030
	idcArrow           = 32512
	idiApplication     = 32512
	mbOK               = 0x00000000
	mbIconError        = 0x00000010
	mbIconInformation  = 0x00000040

	// Win32 tray constants.
	nimAdd              = 0x00000000
	nimModify           = 0x00000001
	nimDelete           = 0x00000002
	nifMessage          = 0x00000001
	nifIcon             = 0x00000002
	nifTip              = 0x00000004
	nifInfo             = 0x00000010
	niifInfo            = 0x00000001
	ninBalloonUserClick = 0x0405

	// Win32 popup menu constants.
	mfString     = 0x00000000
	mfGrayed     = 0x00000001
	mfSeparator  = 0x00000800
	tpmRightBtn  = 0x0002
	tpmNonotify  = 0x0080
	tpmReturnCmd = 0x0100

	// Popup menu command IDs.
	trayCmdShow  = 1001
	trayCmdStart = 1002
	trayCmdStop  = 1003
	trayCmdExit  = 1004

	// Logical default and minimum window dimensions (at 96 DPI).
	defaultWinWidth  = 860
	defaultWinHeight = 780
	minWinWidth      = 540
	minWinHeight     = 520

	// Win32 COLORREF (0x00BBGGRR) matching gui.html background #eef4f1.
	desktopBgColorRef = 0x00f1f4ee
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	ole32    = windows.NewLazySystemDLL("ole32.dll")

	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procUnregisterClassW       = user32.NewProc("UnregisterClassW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procPostQuitMessage        = user32.NewProc("PostQuitMessage")
	procShowWindow             = user32.NewProc("ShowWindow")
	procUpdateWindow           = user32.NewProc("UpdateWindow")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procIsWindowVisible        = user32.NewProc("IsWindowVisible")
	procSystemParametersInfoW  = user32.NewProc("SystemParametersInfoW")
	procGetDpiForWindow        = user32.NewProc("GetDpiForWindow")
	procMessageBoxW            = user32.NewProc("MessageBoxW")
	procLoadCursorW            = user32.NewProc("LoadCursorW")
	procLoadIconW              = user32.NewProc("LoadIconW")
	procCreateIconFromResEx    = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
	procCreateSolidBrush       = gdi32.NewProc("CreateSolidBrush")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procCoInitializeEx         = ole32.NewProc("CoInitializeEx")
	procCoUninitialize         = ole32.NewProc("CoUninitialize")
)

// Test seams for headless CI and fallback verification.
var (
	detectWebView2     = defaultDetectWebView2
	openDesktopBrowser = openGUI
)

func defaultDetectWebView2() (string, error) {
	return webviewloader.GetAvailableCoreWebView2BrowserVersionString("")
}

type desktopTestHandle struct {
	URL     string
	WebView bool
	Start   func()
	Stop    func()
	Exit    func()
}

type winPoint struct {
	x, y int32
}

type winRect struct {
	left, top, right, bottom int32
}

type winMsg struct {
	hwnd     uintptr
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	pt       winPoint
	lPrivate uint32
}

type minMaxInfo struct {
	ptReserved     winPoint
	ptMaxSize      winPoint
	ptMaxPosition  winPoint
	ptMinTrackSize winPoint
	ptMaxTrackSize winPoint
}

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uTimeoutOrVer    uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

var (
	desktopAppsMu     sync.RWMutex
	desktopApps       = make(map[uintptr]*winDesktopApp)
	desktopWndProcPtr = windows.NewCallback(desktopWndProc)
	desktopClassSeq   atomic.Uint64
)

type winDesktopApp struct {
	hwnd          uintptr
	hwndAtomic    atomic.Uintptr
	icon          uintptr
	ownIcon       bool
	bgBrush       uintptr
	className     *uint16
	hInstance     uintptr
	taskbarMsg    uint32
	trayInstalled bool
	trayNotified  bool

	chromium    *edge.Chromium
	hasWebView  bool
	tempDataDir string

	controller *agentGUI
	localURL   string
	cancel     context.CancelFunc

	quitting atomic.Bool
	exitOnce sync.Once
	exitCode atomic.Int32
}

func init() {
	desktopMain = runDesktop
}

func runDesktop(args []string) int {
	return runDesktopWindow(args, nil)
}

func runDesktopWindow(args []string, ready func(desktopTestHandle)) int {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if len(args) == 1 && args[0] == "version" {
		return run(ctx, args, os.Stdin, os.Stdout, os.Stderr, time.Now)
	}
	if code, handled := checkDesktopHelpOrFlags(args, ready == nil); handled {
		return code
	}

	// Ensure STA COM is initialized on this OS thread (needed when invoked from tests).
	const coinitApartmentThreaded = 0x2
	hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded)
	if hr == 0 || hr == 1 { // S_OK or S_FALSE
		defer procCoUninitialize.Call()
	}

	type readyPayload struct {
		gui    *agentGUI
		url    string
		cancel context.CancelFunc
	}
	readyCh := make(chan readyPayload, 1)
	finished := make(chan int, 1)
	var errBuf bytes.Buffer
	var appPtr atomic.Pointer[winDesktopApp]

	go func() {
		flags := append(append([]string{}, args...), "--no-browser", "--no-tray")
		code := runBrowserGUIWithHooks(ctx, flags, io.Discard, &errBuf, time.Now, run, guiHooks{
			onActivate: func(string) {
				if app := appPtr.Load(); app != nil {
					if h := app.hwndAtomic.Load(); h != 0 {
						_, _, _ = procPostMessageW.Call(h, wmAppActivate, 0, 0)
					}
				}
			},
			onReady: func(g *agentGUI, u string, stopServer context.CancelFunc) {
				select {
				case readyCh <- readyPayload{gui: g, url: u, cancel: stopServer}:
				default:
				}
			},
		})
		finished <- code
	}()

	var payload readyPayload
	select {
	case payload = <-readyCh:
	case code := <-finished:
		if code != 0 && ready == nil {
			msg := strings.TrimSpace(errBuf.String())
			if msg == "" {
				msg = "رابط Matrica Agent باز نشد. پارامترهای اجرا را بررسی کنید."
			}
			showMessageBox(desktopTitle, msg, mbIconError)
		}
		return code
	}

	app, err := createDesktopApp(payload.gui, payload.url, func() {
		payload.cancel()
		cancel()
	})
	if err != nil {
		payload.cancel()
		cancel()
		code := <-finished
		if ready == nil {
			showMessageBox(desktopTitle, err.Error(), mbIconError)
		}
		if code != 0 {
			return code
		}
		return 1
	}
	appPtr.Store(app)
	defer func() {
		appPtr.Store(nil)
		app.cleanup()
	}()

	// Try to embed Edge WebView2; if runtime is absent, fall back cleanly to default browser + tray.
	if app.tryInitWebView() {
		app.showWindow()
	} else {
		openDesktopBrowser(app.localURL)
		if app.trayInstalled && ready == nil {
			app.showBalloon(desktopTitle, "WebView2 روی این سیستم یافت نشد؛ رابط در مرورگر باز شد و Matrica Agent در نوار وظیفه (System Tray) فعال است.")
		}
	}

	hwnd := app.hwnd

	// Watcher: when the HTTP GUI server stops (e.g. Exit button in gui.html or SIGINT), exit the Win32 loop.
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		code := <-finished
		app.exitCode.Store(int32(code))
		if hwnd != 0 {
			_, _, _ = procPostMessageW.Call(hwnd, wmAppQuit, 0, 0)
		}
	}()

	// Periodic tray tooltip refresh.
	tickerStop := make(chan struct{})
	defer close(tickerStop)
	go func() {
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-tickerStop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if hwnd != 0 && !app.quitting.Load() {
					_, _, _ = procPostMessageW.Call(hwnd, wmAppRefresh, 0, 0)
				}
			}
		}
	}()

	if ready != nil {
		handle := desktopTestHandle{
			URL:     app.localURL,
			WebView: app.hasWebView,
			Start:   func() { app.startSelected() },
			Stop:    func() { app.stopSelected() },
			Exit:    func() { app.requestQuit() },
		}
		go ready(handle)
	}

	// Win32 message loop on the main OS thread.
	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	// Guarantee backend server & tunnels have fully shut down before returning.
	app.requestQuit()
	<-watcherDone
	return int(app.exitCode.Load())
}

func checkDesktopHelpOrFlags(args []string, showDialogs bool) (int, bool) {
	flags := flag.NewFlagSet(desktopTitle, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.String("config-dir", "", "")
	flags.String("profile", "", "")
	flags.String("control", "", "")
	flags.String("gateway", "", "")
	flags.String("resources", "", "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		if errors.Is(err, flag.ErrHelp) {
			if showDialogs {
				showMessageBox(desktopTitle, "برای انتخاب پروفایل و مسیر داده از --profile ID و --config-dir DIR استفاده کنید. --resources FILE مسیر فایل Resource را تعیین می‌کند.", mbIconInformation)
			}
			return 0, true
		}
		if showDialogs {
			showMessageBox(desktopTitle, "پارامترهای پذیرفته‌شده: --config-dir DIR، --profile ID، --control URL، --gateway URL، --resources FILE", mbIconError)
		}
		return 2, true
	}
	return 0, false
}

func createDesktopApp(controller *agentGUI, localURL string, cancel context.CancelFunc) (*winDesktopApp, error) {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	classNameStr := fmt.Sprintf("MatricaAgentDesktopWnd_%d_%d", os.Getpid(), desktopClassSeq.Add(1))
	className, err := windows.UTF16PtrFromString(classNameStr)
	if err != nil {
		return nil, err
	}
	titlePtr, err := windows.UTF16PtrFromString(desktopTitle)
	if err != nil {
		return nil, err
	}

	icon, ownIcon := createMatricaHICON()
	cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
	bgBrush, _, _ := procCreateSolidBrush.Call(desktopBgColorRef)

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   desktopWndProcPtr,
		hInstance:     hInst,
		hIcon:         icon,
		hCursor:       cursor,
		hbrBackground: bgBrush,
		lpszClassName: className,
		hIconSm:       icon,
	}
	if r, _, regErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		if ownIcon && icon != 0 {
			_, _, _ = procDestroyIcon.Call(icon)
		}
		if bgBrush != 0 {
			_, _, _ = procDeleteObject.Call(bgBrush)
		}
		return nil, fmt.Errorf("ثبت پنجرهٔ برنامه ممکن نشد: %w", regErr)
	}

	x, y, w, h := centeredWindowRect(defaultWinWidth, defaultWinHeight)
	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlappedWindow|wsClipChildren,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		_, _, _ = procUnregisterClassW.Call(uintptr(unsafe.Pointer(className)), hInst)
		if ownIcon && icon != 0 {
			_, _, _ = procDestroyIcon.Call(icon)
		}
		if bgBrush != 0 {
			_, _, _ = procDeleteObject.Call(bgBrush)
		}
		return nil, fmt.Errorf("ساخت پنجرهٔ برنامه ممکن نشد: %w", createErr)
	}

	taskbarName, _ := windows.UTF16PtrFromString("TaskbarCreated")
	taskbarMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(taskbarName)))

	app := &winDesktopApp{
		hwnd:       hwnd,
		icon:       icon,
		ownIcon:    ownIcon,
		bgBrush:    bgBrush,
		className:  className,
		hInstance:  hInst,
		taskbarMsg: uint32(taskbarMsg),
		controller: controller,
		localURL:   localURL,
		cancel:     cancel,
	}
	app.hwndAtomic.Store(hwnd)

	desktopAppsMu.Lock()
	desktopApps[hwnd] = app
	desktopAppsMu.Unlock()

	app.installTray()
	return app, nil
}

func (a *winDesktopApp) tryInitWebView() bool {
	ver, err := detectWebView2()
	if err != nil || strings.TrimSpace(ver) == "" {
		return false
	}
	tempDir, err := os.MkdirTemp("", "matrica-agent-wv2-*")
	if err != nil {
		return false
	}
	a.tempDataDir = tempDir

	chromium := edge.NewChromium()
	chromium.DataPath = tempDir
	chromium.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)
	chromium.SetErrorCallback(func(err error) {
		fmt.Fprintf(os.Stderr, "webview2: %v\n", err)
	})
	chromium.WebResourceRequestedCallback = func(req *edge.ICoreWebView2WebResourceRequest, args *edge.ICoreWebView2WebResourceRequestedEventArgs) {
		reqURI, rerr := req.GetUri()
		if rerr != nil {
			return
		}
		if isAllowedDesktopRequest(a.localURL, reqURI) {
			return
		}
		if env := chromium.Environment(); env != nil {
			if resp, cerr := env.CreateWebResourceResponse(nil, 403, "Forbidden", ""); cerr == nil {
				defer resp.Release()
				_ = args.PutResponse(resp)
			}
		}
	}

	if !chromium.Embed(a.hwnd) {
		return false
	}
	a.chromium = chromium
	a.hasWebView = true

	// Lock down WebView2 settings to match macOS WKWebView security posture.
	if settings, serr := chromium.GetSettings(); serr == nil && settings != nil {
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutAreDevToolsEnabled(false)
		_ = settings.PutAreHostObjectsAllowed(false)
		_ = settings.PutAreDefaultScriptDialogsEnabled(false)
	}
	_ = chromium.PutIsGeneralAutofillEnabled(false)
	_ = chromium.PutIsPasswordAutosaveEnabled(false)
	_ = chromium.PutIsSwipeNavigationEnabled(false)
	_ = chromium.AllowExternalDrag(false)
	chromium.SetBackgroundColour(0xee, 0xf4, 0xf1, 0xff)
	chromium.AddWebResourceRequestedFilter("*", edge.COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL)
	chromium.Resize()
	chromium.Navigate(a.localURL)
	return true
}

func (a *winDesktopApp) showWindow() {
	if !a.hasWebView {
		openDesktopBrowser(a.localURL)
		return
	}
	if a.hwnd == 0 {
		return
	}
	_, _, _ = procShowWindow.Call(a.hwnd, swRestore)
	_, _, _ = procUpdateWindow.Call(a.hwnd)
	_, _, _ = procSetForegroundWindow.Call(a.hwnd)
	if a.chromium != nil {
		_ = a.chromium.Show()
		a.chromium.Resize()
		a.chromium.Focus()
	}
}

func (a *winDesktopApp) hideWindow() {
	if a.hwnd == 0 {
		return
	}
	if a.chromium != nil {
		_ = a.chromium.Hide()
	}
	_, _, _ = procShowWindow.Call(a.hwnd, swHide)
}

func (a *winDesktopApp) startSelected() {
	if a.controller == nil || a.quitting.Load() {
		return
	}
	view := a.controller.view()
	a.controller.apply("start", view.guiSettings, "", "", &view.ProfileID)
	if h := a.hwndAtomic.Load(); h != 0 {
		_, _, _ = procPostMessageW.Call(h, wmAppRefresh, 0, 0)
		_, _, _ = procPostMessageW.Call(h, wmAppReload, 0, 0)
	}
}

func (a *winDesktopApp) stopSelected() {
	if a.controller == nil || a.quitting.Load() {
		return
	}
	view := a.controller.view()
	a.controller.apply("stop", view.guiSettings, "", "", nil)
	if h := a.hwndAtomic.Load(); h != 0 {
		_, _, _ = procPostMessageW.Call(h, wmAppRefresh, 0, 0)
		_, _, _ = procPostMessageW.Call(h, wmAppReload, 0, 0)
	}
}

func (a *winDesktopApp) reloadIfVisible() {
	if !a.hasWebView || a.chromium == nil || a.hwnd == 0 {
		return
	}
	if vis, _, _ := procIsWindowVisible.Call(a.hwnd); vis != 0 {
		a.chromium.Navigate(a.localURL)
	}
}

func (a *winDesktopApp) requestQuit() {
	a.exitOnce.Do(func() {
		a.quitting.Store(true)
		if a.controller != nil {
			view := a.controller.view()
			a.controller.apply("exit", view.guiSettings, "", "", nil)
		}
		if a.cancel != nil {
			a.cancel()
		}
	})
}

func (a *winDesktopApp) installTray() {
	if a.hwnd == 0 {
		return
	}
	nid := notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             a.hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmAppTray,
		hIcon:            a.icon,
	}
	copyUTF16Fixed(nid.szTip[:], desktopTitle)
	if r, _, _ := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid))); r != 0 {
		a.trayInstalled = true
		a.refreshTrayTooltip()
	}
}

func (a *winDesktopApp) removeTray() {
	if !a.trayInstalled || a.hwnd == 0 {
		return
	}
	nid := notifyIconDataW{
		cbSize: uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:   a.hwnd,
		uID:    1,
	}
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	a.trayInstalled = false
}

func (a *winDesktopApp) refreshTrayTooltip() {
	if !a.trayInstalled || a.hwnd == 0 || a.controller == nil {
		return
	}
	tip := formatTrayTooltip(desktopTitle, a.controller.view())
	nid := notifyIconDataW{
		cbSize: uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:   a.hwnd,
		uID:    1,
		uFlags: nifTip,
	}
	copyUTF16Fixed(nid.szTip[:], tip)
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (a *winDesktopApp) showBalloon(title, body string) {
	if !a.trayInstalled || a.hwnd == 0 {
		return
	}
	nid := notifyIconDataW{
		cbSize:      uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:        a.hwnd,
		uID:         1,
		uFlags:      nifInfo,
		dwInfoFlags: niifInfo,
	}
	copyUTF16Fixed(nid.szInfoTitle[:], title)
	copyUTF16Fixed(nid.szInfo[:], body)
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (a *winDesktopApp) showTrayMenu() {
	if a.hwnd == 0 {
		return
	}
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	view := a.controller.view()
	quitting := a.quitting.Load()
	startFlags := uintptr(mfString)
	if view.Operation != "" || quitting {
		startFlags |= mfGrayed
	}
	stopFlags := uintptr(mfString)
	if view.Operation != "running" || quitting {
		stopFlags |= mfGrayed
	}
	exitFlags := uintptr(mfString)
	if quitting {
		exitFlags |= mfGrayed
	}

	appendMenuText(menu, mfString, trayCmdShow, "نمایش پنجره")
	_, _, _ = procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenuText(menu, startFlags, trayCmdStart, "شروع")
	appendMenuText(menu, stopFlags, trayCmdStop, "توقف")
	_, _, _ = procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenuText(menu, exitFlags, trayCmdExit, "خروج (Exit)")

	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(a.hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(
		menu,
		tpmRightBtn|tpmReturnCmd|tpmNonotify,
		uintptr(pt.x), uintptr(pt.y),
		0, a.hwnd, 0,
	)
	_, _, _ = procPostMessageW.Call(a.hwnd, wmNull, 0, 0)

	switch cmd {
	case trayCmdShow:
		a.showWindow()
	case trayCmdStart:
		a.startSelected()
	case trayCmdStop:
		a.stopSelected()
	case trayCmdExit:
		a.requestQuit()
	}
}

func (a *winDesktopApp) cleanup() {
	a.removeTray()
	if a.chromium != nil {
		a.chromium.ShuttingDown()
		a.chromium = nil
	}
	if a.hwnd != 0 {
		hwnd := a.hwnd
		desktopAppsMu.Lock()
		delete(desktopApps, hwnd)
		desktopAppsMu.Unlock()
		a.hwnd = 0
		a.hwndAtomic.Store(0)
		_, _, _ = procDestroyWindow.Call(hwnd)
	}
	if a.className != nil {
		_, _, _ = procUnregisterClassW.Call(uintptr(unsafe.Pointer(a.className)), a.hInstance)
		a.className = nil
	}
	if a.ownIcon && a.icon != 0 {
		_, _, _ = procDestroyIcon.Call(a.icon)
		a.icon = 0
	}
	if a.bgBrush != 0 {
		_, _, _ = procDeleteObject.Call(a.bgBrush)
		a.bgBrush = 0
	}
	if a.tempDataDir != "" {
		removeDirBestEffort(a.tempDataDir)
		a.tempDataDir = ""
	}
}

func desktopWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	desktopAppsMu.RLock()
	app := desktopApps[hwnd]
	desktopAppsMu.RUnlock()
	if app == nil {
		ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return ret
	}

	if app.taskbarMsg != 0 && msg == app.taskbarMsg {
		app.trayInstalled = false
		app.installTray()
		return 0
	}

	switch msg {
	case wmSize:
		if app.hasWebView && app.chromium != nil {
			app.chromium.Resize()
		}
		return 0
	case wmMove, wmMoving:
		if app.hasWebView && app.chromium != nil {
			_ = app.chromium.NotifyParentWindowPositionChanged()
		}
		return 0
	case wmDPIChanged:
		if app.hasWebView && app.chromium != nil {
			app.chromium.Resize()
		}
		return 0
	case wmGetMinMaxInfo:
		if lParam != 0 {
			mmi := (*minMaxInfo)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
			scale := windowDPIScale(hwnd)
			mmi.ptMinTrackSize.x = int32(float64(minWinWidth) * scale)
			mmi.ptMinTrackSize.y = int32(float64(minWinHeight) * scale)
		}
		return 0
	case wmClose:
		if !app.quitting.Load() && app.trayInstalled && app.hasWebView {
			app.hideWindow()
			if !app.trayNotified {
				app.trayNotified = true
				app.showBalloon(desktopTitle, "برنامه در نوار وظیفه (System Tray) فعال است. برای خروج کامل، روی آیکون کلیک راست کنید و «خروج (Exit)» را بزنید.")
			}
			return 0
		}
		app.requestQuit()
		return 0
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wParam != 0 {
			app.requestQuit()
		}
		return 0
	case wmAppTray:
		switch uint32(lParam & 0xffff) {
		case wmLButtonUp, ninBalloonUserClick:
			app.showWindow()
		case wmRButtonUp, wmContextMenu:
			app.showTrayMenu()
		}
		return 0
	case wmAppActivate:
		app.showWindow()
		return 0
	case wmAppRefresh:
		app.refreshTrayTooltip()
		return 0
	case wmAppReload:
		app.reloadIfVisible()
		return 0
	case wmAppQuit:
		app.removeTray()
		if app.chromium != nil {
			app.chromium.ShuttingDown()
			_ = app.chromium.Hide()
			app.chromium = nil
		}
		desktopAppsMu.Lock()
		delete(desktopApps, hwnd)
		desktopAppsMu.Unlock()
		app.hwnd = 0
		app.hwndAtomic.Store(0)
		_, _, _ = procDestroyWindow.Call(hwnd)
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

// isAllowedDesktopRequest enforces the same local-only navigation boundary as
// macOS WKWebView: only the ephemeral loopback GUI page and its embedded font
// assets on the exact same host and nonce path are allowed.
func isAllowedDesktopRequest(allowedBaseURL, reqURL string) bool {
	base, err := url.Parse(allowedBaseURL)
	if err != nil || base.Scheme != "http" || base.Host == "" || base.Path == "" {
		return false
	}
	req, err := url.Parse(reqURL)
	if err != nil || req.Scheme != "http" || req.Host != base.Host || req.User != nil || req.RawQuery != "" {
		return false
	}
	escaped := req.EscapedPath()
	return escaped == base.Path ||
		escaped == base.Path+"estedad.ttf" ||
		escaped == base.Path+"font-license.txt" ||
		escaped == base.Path+"gui.js" ||
		escaped == base.Path+"state"
}

func formatTrayTooltip(title string, view guiView) string {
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
	if statusText == "" {
		statusText = "متوقف"
	}
	return fmt.Sprintf("%s — %s (فعال: %d)", title, statusText, view.ActiveCount)
}

func copyUTF16Fixed(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	encoded := utf16.Encode([]rune(s))
	limit := len(dst) - 1
	if len(encoded) > limit {
		encoded = encoded[:limit]
	}
	copy(dst, encoded)
	dst[len(encoded)] = 0
}

func appendMenuText(menu uintptr, flags uintptr, id uintptr, text string) {
	ptr, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	_, _, _ = procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(ptr)))
}

func showMessageBox(title, body string, flags uint32) {
	tPtr, _ := windows.UTF16PtrFromString(title)
	bPtr, _ := windows.UTF16PtrFromString(body)
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(bPtr)), uintptr(unsafe.Pointer(tPtr)), uintptr(mbOK|flags))
}

func windowDPIScale(hwnd uintptr) float64 {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if dpi, _, _ := procGetDpiForWindow.Call(hwnd); dpi >= 96 {
			return float64(dpi) / 96.0
		}
	}
	return 1.0
}

func centeredWindowRect(width, height int32) (x, y, w, h int32) {
	var work winRect
	if r, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0); r != 0 {
		workW := work.right - work.left
		workH := work.bottom - work.top
		if width > workW-40 && workW > 400 {
			width = workW - 40
		}
		if height > workH-40 && workH > 400 {
			height = workH - 40
		}
		return work.left + (workW-width)/2, work.top + (workH-height)/2, width, height
	}
	return 100, 100, width, height
}

func createMatricaHICON() (uintptr, bool) {
	pngBytes := desktopIconPNG()
	if len(pngBytes) > 0 {
		icon, _, _ := procCreateIconFromResEx.Call(
			uintptr(unsafe.Pointer(&pngBytes[0])),
			uintptr(len(pngBytes)),
			1, // fIcon = TRUE
			0x00030000,
			32, 32,
			0, // LR_DEFAULTCOLOR
		)
		if icon != 0 {
			return icon, true
		}
	}
	fallback, _, _ := procLoadIconW.Call(0, idiApplication)
	return fallback, false
}

func desktopIconPNG() []byte {
	const size = 32
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	bg := color.NRGBA{R: 0x20, G: 0x58, B: 0x49, A: 0xff}
	fg := color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	for y := 2; y < size-2; y++ {
		for x := 2; x < size-2; x++ {
			img.SetNRGBA(x, y, bg)
		}
	}
	// Simple "M" glyph matching Matrica's brand tray icon.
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

func removeDirBestEffort(dir string) {
	for range 6 {
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
