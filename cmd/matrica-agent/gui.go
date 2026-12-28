package main

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/matricateam/matrica-agent/internal/agent"
	"github.com/matricateam/matrica-agent/internal/credstore"
	"github.com/matricateam/matrica-agent/internal/profile"
)

var (
	enrollTokenPattern  = regexp.MustCompile(`^enr_[A-Za-z0-9_-]+$`)
	recoverTokenPattern = regexp.MustCompile(`^rec_[A-Za-z0-9_-]+$`)
)

func sanitizeToken(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return "", false
	}
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, trimmed)
	if cleaned == "" {
		return "", false
	}
	return cleaned, true
}

//go:embed gui.html
var guiHTML string

//go:embed estedad.ttf
var guiFont []byte

//go:embed estedad-OFL.txt
var guiFontLicense string

var guiTemplate = template.Must(template.New("agent").Parse(guiHTML))

type guiSettings = profile.Settings

type guiView struct {
	Services       []agent.LocalRequest
	ActiveServices []agent.LocalRequest
	guiSettings
	Path, Dir, Node, Credential, Operation, Message string
	ProfileID, ProfileName                          string
	Profiles                                        []profile.Profile
}

type guiRunner func(context.Context, []string, io.Reader, io.Writer, io.Writer, func() time.Time) int

type servicesKey struct{}
type agentGUI struct {
	services    agent.LocalServices
	ctx         context.Context
	runner      guiRunner
	now         func() time.Time
	store       *credstore.Store
	catalog     *profile.Catalog
	profileID   string
	profileName string
	host        string
	path        string
	mu          sync.Mutex
	settings    guiSettings
	operation   string
	message     string
	stop        context.CancelFunc
	exit        context.CancelFunc
	done        chan struct{}
}

func runGUI(ctx context.Context, args []string, stdout, stderr io.Writer, now func() time.Time) int {
	return runBrowserGUI(ctx, args, stdout, stderr, now, run)
}

func runBrowserGUI(ctx context.Context, args []string, stdout, stderr io.Writer, now func() time.Time, runner guiRunner) int {
	flags := flag.NewFlagSet("matrica-agent gui", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var settings guiSettings
	flags.StringVar(&settings.Control, "control", os.Getenv("MATRICA_CONTROL_URL"), "نشانی Control Plane")
	flags.StringVar(&settings.Gateway, "gateway", os.Getenv("MATRICA_GATEWAY_URL"), "نشانی HTTPS درگاه")
	flags.StringVar(&settings.Resources, "resources", "", "مسیر فایل JSON سرویس‌های محلی")
	dir := flags.String("config-dir", "", "پوشهٔ نگه‌داری اعتبار")
	profileID := flags.String("profile", "", "شناسهٔ محلی پروفایل")
	noBrowser := flags.Bool("no-browser", false, "فقط نشانی رابط را نمایش بده")
	noTray := flags.Bool("no-tray", false, "آیکون System Tray را نمایش نده")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	catalog, err := profile.Open(*dir)
	if err != nil {
		return fail(stderr, err)
	}
	p, err := chooseGUIProfile(catalog, *profileID)
	if err != nil {
		return fail(stderr, err)
	}
	settings.Control = cliSetting(flags, "control", settings.Control, p.Control)
	settings.Gateway = cliSetting(flags, "gateway", settings.Gateway, p.Gateway)
	settings.Resources = cliSetting(flags, "resources", settings.Resources, p.Resources)
	settings.AutoConnect = p.AutoConnect
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return fail(stderr, err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fail(stderr, err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	gui := &agentGUI{
		ctx: ctx, runner: runner, now: now, store: p.Store, profileID: p.ID, profileName: p.Name, catalog: &catalog, host: listener.Addr().String(),
		path: "/" + hex.EncodeToString(nonce[:]) + "/", settings: settings, exit: cancel,
	}
	if !*noTray {
		stopTray := startTray(ctx, gui, "http://"+gui.host+gui.path, cancel)
		defer stopTray()
	}
	server := &http.Server{
		Handler: gui, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(listener) }()
	url := "http://" + gui.host + gui.path
	fmt.Fprintln(stdout, url)
	if !*noBrowser {
		openGUI(url)
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-finished:
	}
	cancel()
	_ = server.Close()
	if done := gui.pending(); done != nil {
		<-done
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fail(stderr, serveErr)
	}
	return 0
}

func openGUI(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	case "darwin":
		cmd = exec.Command("/usr/bin/open", url)
	default:
		return
	}
	go func() { _ = cmd.Run() }()
}

func (g *agentGUI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	// Preserve Origin on same-origin form posts without sending the GUI URL to other origins.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Host != g.host {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == g.path+"estedad.ttf" {
		w.Header().Set("Content-Type", "font/ttf")
		_, _ = w.Write(guiFont)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == g.path+"font-license.txt" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, guiFontLicense)
		return
	}
	if r.URL.Path != g.path {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		g.show(w)
	case http.MethodPost:
		if r.Header.Get("Origin") != "http://"+g.host {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		if key := r.PostForm.Get("request"); key != "" {
			var err error
			switch r.PostForm.Get("decision") {
			case "test":
				err = g.services.Test(r.Context(), key, r.PostForm.Get("address"), r.PostForm.Get("health"))
			case "approve", "reject":
				err = g.services.Decide(key, r.PostForm.Get("decision") == "approve")
			default:
				http.Error(w, "Invalid action", 400)
				return
			}
			g.mu.Lock()
			if err != nil {
				g.message = err.Error()
			} else {
				g.message = ""
			}
			g.mu.Unlock()
		} else if !g.act(r) {
			http.Error(w, "Invalid action", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, g.path, http.StatusSeeOther)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (g *agentGUI) show(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	view := g.view()
	view.Services = g.services.Requests()
	view.ActiveServices = g.services.Active()
	var err error
	view.Profiles, err = g.profiles()
	if err != nil && view.Message == "" {
		view.Message = explain(err)
	}
	_ = guiTemplate.Execute(w, view)
}

func (g *agentGUI) view() guiView {
	g.mu.Lock()
	view := guiView{guiSettings: g.settings, Path: g.path, Dir: g.store.Dir, ProfileID: g.profileID, ProfileName: g.profileName, Operation: g.operation, Message: g.message}
	store := g.store
	g.mu.Unlock()
	record, err := store.Load()
	switch {
	case errors.Is(err, credstore.ErrNotFound):
		view.Credential = "ثبت نشده"
	case err != nil:
		view.Credential = "خواندن اعتبار ممکن نشد"
	default:
		view.Node = record.NodeID
		if g.now().Before(record.ExpiresAt) {
			view.Credential = "اعتبار محلی معتبر است"
		} else {
			view.Credential = "اعتبار محلی منقضی شده"
		}
	}
	return view
}

// chooseGUIProfile opens the configured profile or the first available
// profile. An empty installation remains empty until the user acts.
func chooseGUIProfile(catalog profile.Catalog, id string) (profile.Profile, error) {
	p, err := catalog.Resolve(id, false)
	if id != "" || (err == nil && p.ID != "") || (err != nil && !errors.Is(err, profile.ErrNotFound)) {
		return p, err
	}
	list, err := catalog.List()
	if err != nil {
		return profile.Profile{}, err
	}
	if len(list) != 0 {
		return list[0], nil
	}
	return profile.Profile{Store: &credstore.Store{Dir: catalog.Dir}}, nil
}

func (g *agentGUI) setProfile(p profile.Profile) {
	g.profileID, g.profileName = p.ID, p.Name
	g.store = p.Store
	g.settings = p.Settings
}

func (g *agentGUI) profiles() ([]profile.Profile, error) {
	if g.catalog == nil {
		return nil, nil
	}
	return g.catalog.List()
}

func (g *agentGUI) manageProfile(action, expected, target, name string, localOnly bool, settings guiSettings) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.catalog == nil || g.operation != "" || g.ctx.Err() != nil {
		return
	}
	if expected != g.profileID {
		g.message = "پروفایل انتخاب‌شده تغییر کرده است. وضعیت را به‌روزرسانی کنید."
		return
	}
	var err error
	var p profile.Profile
	switch action {
	case "select-profile":
		if target == "" {
			return
		}
		p, err = g.catalog.Resolve(target, false)
		if err == nil {
			g.setProfile(p)
			g.message = "پروفایل باز شد."
		}
	case "create-profile":
		settings, err = profileSettings(settings)
		if err == nil {
			p, err = g.catalog.Create(name, settings)
		}
		if err == nil {
			g.setProfile(p)
			g.message = "پروفایل محلی ساخته شد. ثبت دستگاه را جداگانه انجام دهید."
		}
	case "save-profile":
		settings, err = profileSettings(settings)
		if err == nil {
			err = g.catalog.Update(g.profileID, func(profile.Settings) (profile.Settings, error) { return settings, nil })
		}
		if err == nil {
			g.settings = settings
			g.message = "تنظیمات پروفایل ذخیره شد."
		}
	case "delete-profile":
		if !localOnly {
			g.message = "حذف محلی را تأیید کنید. برای لغو دسترسی سرور از داشبورد استفاده کنید."
			return
		}
		err = g.catalog.Delete(g.profileID)
		if err == nil {
			p, err = chooseGUIProfile(*g.catalog, "")
		}
		if err == nil {
			g.setProfile(p)
			g.message = "پروفایل محلی حذف شد. دسترسی روی سرور را از داشبورد مدیریت کنید."
		}
	}
	if err != nil {
		g.message = explain(err)
	}
}

func (g *agentGUI) prepareGUIProfile(action string, settings guiSettings) (guiSettings, error) {
	if g.catalog == nil {
		return settings, nil
	}
	settings, err := profileSettings(settings)
	if err != nil {
		return settings, err
	}
	if g.profileID == "" && action != "start" {
		p, err := g.catalog.Resolve("", true)
		if err != nil {
			return settings, err
		}
		g.setProfile(p)
	}
	if g.profileID != "" {
		if err := g.catalog.Update(g.profileID, func(profile.Settings) (profile.Settings, error) { return settings, nil }); err != nil {
			return settings, err
		}
	}
	return settings, nil
}

func (g *agentGUI) commandArgs(command string) []string {
	if g.catalog == nil {
		return []string{command, "--config-dir", g.store.Dir}
	}
	args := []string{command, "--config-dir", g.catalog.Dir}
	if g.profileID != "" {
		args = append(args, "--profile", g.profileID)
	}
	return args
}

func (g *agentGUI) act(r *http.Request) bool {
	action := r.PostFormValue("action")
	expected := r.PostFormValue("current_profile")
	settings := guiSettings{
		Control: r.PostFormValue("control"), Gateway: r.PostFormValue("gateway"), Resources: r.PostFormValue("resources"),
		AutoConnect: r.PostFormValue("auto_connect") == "yes",
	}
	switch action {
	case "select-profile", "create-profile", "save-profile", "delete-profile":
		g.manageProfile(action, expected, r.PostFormValue("profile"), r.PostFormValue("name"), r.PostFormValue("local_only") == "yes", settings)
		return true
	default:
		return g.apply(action, settings, r.PostFormValue("token"), r.PostFormValue("node"), &expected)
	}
}

func (g *agentGUI) apply(action string, settings guiSettings, token, node string, expected *string) bool {
	switch action {
	case "start", "stop", "enroll", "recover", "reset", "exit":
	default:
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ctx.Err() != nil {
		return true
	}
	if action == "exit" {
		g.message = "در حال توقف و خروج…"
		if g.stop != nil {
			g.operation = "stopping"
			g.stop()
		}
		if g.exit != nil {
			g.exit()
		}
		return true
	}
	if g.catalog != nil && expected != nil && *expected != g.profileID {
		g.message = "پروفایل انتخاب‌شده تغییر کرده است. وضعیت را به‌روزرسانی کنید."
		return true
	}
	if action == "stop" {
		if g.stop != nil {
			g.operation = "stopping"
			g.stop()
		}
		return true
	}
	if g.operation != "" {
		return true
	}
	settings.Control = strings.TrimSpace(settings.Control)
	settings.Gateway = strings.TrimSpace(settings.Gateway)
	settings.Resources = strings.TrimSpace(settings.Resources)
	g.message = ""
	if action == "reset" {
		var err error
		if g.catalog != nil && g.profileID != "" {
			err = g.catalog.ClearCredential(g.profileID)
		} else {
			err = g.store.Clear()
		}
		if err != nil {
			g.message = explain(err)
		} else {
			g.message = "اعتبار محلی پاک شد. اکنون می‌توانید دستگاه را دوباره ثبت کنید."
		}
		return true
	}
	if action == "start" && settings.Gateway == "" {
		g.message = "نشانی درگاه را وارد کنید."
		return true
	}
	if action != "start" {
		cleanToken, ok := sanitizeToken(token)
		if settings.Control == "" || !ok {
			g.message = "نشانی Control و توکن یک‌خطی را وارد کنید."
			return true
		}
		if action == "enroll" && (len(cleanToken) > 128 || !enrollTokenPattern.MatchString(cleanToken)) {
			g.message = "قالب توکن ثبت معتبر نیست. توکن ثبت باید با enr_ شروع شود و فقط شامل حروف انگلیسی، رقم، - و _ باشد."
			return true
		}
		if action == "recover" && (len(cleanToken) > 128 || !recoverTokenPattern.MatchString(cleanToken)) {
			g.message = "قالب توکن بازیابی معتبر نیست. توکن بازیابی باید با rec_ شروع شود و فقط شامل حروف انگلیسی، رقم، - و _ باشد."
			return true
		}
		token = cleanToken
	}
	settings, err := g.prepareGUIProfile(action, settings)
	if err != nil {
		g.message = explain(err)
		return true
	}
	g.settings = settings
	if action == "start" {
		args := append(g.commandArgs("run"), "--gateway", settings.Gateway)
		if settings.Resources != "" {
			args = append(args, "--resources", settings.Resources)
		}
		ctx, cancel := context.WithCancel(g.ctx)
		g.stop, g.operation = cancel, "running"
		g.done = make(chan struct{})
		go g.execute(ctx, cancel, args, "")
		return true
	}
	args := append(g.commandArgs(action), "--control", settings.Control)
	if action == "recover" {
		args = append(args, "--node", strings.TrimSpace(node))
	}
	ctx, cancel := context.WithTimeout(g.ctx, 25*time.Second)
	g.operation = "enrolling"
	g.done = make(chan struct{})
	go g.execute(ctx, cancel, args, token)
	return true
}

func (g *agentGUI) execute(ctx context.Context, cancel context.CancelFunc, args []string, token string) {
	var stdout, stderr bytes.Buffer
	code := g.runner(context.WithValue(ctx, servicesKey{}, &g.services), args, strings.NewReader(token+"\n"), &stdout, &stderr, g.now)
	cancel()
	g.mu.Lock()
	defer g.mu.Unlock()
	defer close(g.done)
	g.done = nil
	g.operation, g.stop = "", nil
	if code == 0 && args[0] == "run" {
		g.message = "Agent متوقف شد."
		return
	}
	message := stdout.String()
	if code != 0 {
		message = stderr.String()
	}
	if token != "" {
		message = strings.ReplaceAll(message, token, "•••")
	}
	g.message = strings.TrimSpace(message)
}

func (g *agentGUI) pending() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.done
}
