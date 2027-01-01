package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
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
	"sync/atomic"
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

//go:embed gui.js
var guiJS []byte

//go:embed estedad.ttf
var guiFont []byte

//go:embed estedad-OFL.txt
var guiFontLicense string

var guiFuncs = template.FuncMap{
	"serviceStatusLabel": agent.ServiceStatusLabel,
	"serviceReasonLabel": agent.ServiceReasonLabel,
	"formatTime": func(t *time.Time) string {
		if t == nil || t.IsZero() {
			return "—"
		}
		return t.UTC().Format(time.RFC3339)
	},
}

var guiTemplate = template.Must(template.New("agent").Funcs(guiFuncs).Parse(guiHTML))

type guiSettings = profile.Settings

type profileSummary struct {
	ID           string
	Name         string
	Node         string
	Selected     bool
	Operation    string
	TunnelStatus agent.TunnelStatus
	TunnelLabel  string
	Message      string
}

type guiView struct {
	Services       []agent.LocalRequest
	ActiveServices []agent.LocalRequest
	guiSettings
	Path, Dir, Node, Credential, Operation, Message string
	PairingCode                                     string
	PairingExpiresAt                                *time.Time
	ProfileID, ProfileName                          string
	Profiles                                        []profile.Profile
	ProfileSummaries                                []profileSummary
	TunnelStatus                                    agent.TunnelStatus
	TunnelLabel                                     string
	DiagnosticReport                                string
	ActiveCount                                     int
	AutoRefresh                                     bool
	StateHash                                       string
}

type guiRunner func(context.Context, []string, io.Reader, io.Writer, io.Writer, func() time.Time) int

type servicesKey struct{}
type statusKey struct{}
type statusPersistKey struct{}
type pairingKey struct{}

type profileRuntime struct {
	services         *agent.LocalServices
	tracker          *agent.StatusTracker
	operation        string
	message          string
	pairingCode      string
	pairingExpiresAt *time.Time
	stop             context.CancelFunc
	done             chan struct{}
}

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
	sessions    map[string]*profileRuntime
	primaryKey  string
	primarySet  bool
}

type guiHooks struct {
	onActivate func(string)
	onReady    func(*agentGUI, string, context.CancelFunc)
}

func runGUI(ctx context.Context, args []string, stdout, stderr io.Writer, now func() time.Time) int {
	return runBrowserGUI(ctx, args, stdout, stderr, now, run)
}

func runBrowserGUI(ctx context.Context, args []string, stdout, stderr io.Writer, now func() time.Time, runner guiRunner) int {
	return runBrowserGUIWithHooks(ctx, args, stdout, stderr, now, runner, guiHooks{})
}

func runBrowserGUIWithActivate(ctx context.Context, args []string, stdout, stderr io.Writer, now func() time.Time, runner guiRunner, onActivate func(string)) int {
	return runBrowserGUIWithHooks(ctx, args, stdout, stderr, now, runner, guiHooks{onActivate: onActivate})
}

func runBrowserGUIWithHooks(ctx context.Context, args []string, stdout, stderr io.Writer, now func() time.Time, runner guiRunner, hooks guiHooks) int {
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
	var activeURL atomic.Value
	releaseInstance, activated, err := acquireGUIInstance(catalog.Dir, func() {
		u, _ := activeURL.Load().(string)
		if hooks.onActivate != nil {
			hooks.onActivate(u)
			return
		}
		if u != "" && !*noBrowser {
			openGUI(u)
		}
	})
	if err != nil {
		return fail(stderr, err)
	}
	if activated {
		fmt.Fprintln(stdout, "رابط گرافیکی Matrica Agent در حال اجراست و پنجرهٔ فعال جلو آورده شد.")
		return 0
	}
	defer releaseInstance()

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
	url := "http://" + gui.host + gui.path
	activeURL.Store(url)
	if !*noTray {
		stopTray := startTray(ctx, gui, url, cancel)
		defer stopTray()
	}
	server := &http.Server{
		Handler: gui, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(listener) }()
	fmt.Fprintln(stdout, url)
	if hooks.onReady != nil {
		hooks.onReady(gui, url, cancel)
	}
	if !*noBrowser {
		openGUI(url)
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-finished:
	}
	cancel()
	gui.stopAll()
	_ = server.Close()
	gui.waitAll()
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fail(stderr, serveErr)
	}
	return 0
}

func parseLocalGUIURL(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "http://127.0.0.1:") {
		return "", false
	}
	return trimmed, true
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

func (g *agentGUI) newTracker() *agent.StatusTracker {
	nowFn := g.now
	if nowFn == nil {
		nowFn = time.Now
	}
	return agent.NewStatusTracker(nowFn, nil)
}

func (g *agentGUI) sessionLocked(id string) *profileRuntime {
	if g.sessions == nil {
		g.sessions = make(map[string]*profileRuntime)
	}
	if rt, ok := g.sessions[id]; ok {
		return rt
	}
	var svcs *agent.LocalServices
	if !g.primarySet {
		g.primarySet = true
		g.primaryKey = id
		svcs = &g.services
	} else {
		svcs = &agent.LocalServices{}
	}
	rt := &profileRuntime{
		services: svcs,
		tracker:  g.newTracker(),
	}
	g.sessions[id] = rt
	return rt
}

func (g *agentGUI) syncSelectedLocked() {
	rt := g.sessionLocked(g.profileID)
	g.operation = rt.operation
	g.stop = rt.stop
	g.done = rt.done
	if rt.message != "" {
		g.message = rt.message
	}
}

func (g *agentGUI) servicesFor(profileID string) *agent.LocalServices {
	g.mu.Lock()
	defer g.mu.Unlock()
	if profileID == "" {
		profileID = g.profileID
	}
	return g.sessionLocked(profileID).services
}

func (g *agentGUI) setMessage(msg string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	rt := g.sessionLocked(g.profileID)
	rt.message = msg
	g.message = msg
}

func (g *agentGUI) statusFor(profileID string) agent.TunnelStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	if profileID == "" {
		profileID = g.profileID
	}
	return g.sessionLocked(profileID).tracker.Snapshot()
}

func (g *agentGUI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; font-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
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
	if r.Method == http.MethodGet && r.URL.Path == g.path+"gui.js" {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write(guiJS)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == g.path+"state" {
		view := g.view()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(struct {
			V    string `json:"v"`
			Auto bool   `json:"auto"`
		}{V: view.StateHash, Auto: view.AutoRefresh})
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
			svcs := g.servicesFor(r.PostForm.Get("profile"))
			var err error
			switch r.PostForm.Get("decision") {
			case "test":
				err = svcs.Test(r.Context(), key, r.PostForm.Get("address"), r.PostForm.Get("health"))
			case "approve", "reject":
				err = svcs.Decide(key, r.PostForm.Get("decision") == "approve")
			default:
				http.Error(w, "Invalid action", 400)
				return
			}
			g.mu.Lock()
			rt := g.sessionLocked(g.profileID)
			if err != nil {
				rt.message = err.Error()
				g.message = err.Error()
			} else {
				rt.message = ""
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
	_ = guiTemplate.Execute(w, view)
}

func (g *agentGUI) view() guiView {
	g.mu.Lock()
	rt := g.sessionLocked(g.profileID)
	msg := rt.message
	if msg == "" {
		msg = g.message
	}
	var pairingExpires *time.Time
	if rt.pairingExpiresAt != nil && !rt.pairingExpiresAt.IsZero() {
		exp := *rt.pairingExpiresAt
		pairingExpires = &exp
	}
	view := guiView{
		guiSettings:      g.settings,
		Path:             g.path,
		Dir:              g.store.Dir,
		ProfileID:        g.profileID,
		ProfileName:      g.profileName,
		Operation:        rt.operation,
		Message:          msg,
		PairingCode:      rt.pairingCode,
		PairingExpiresAt: pairingExpires,
	}
	svcs := rt.services
	tracker := rt.tracker
	store := g.store
	catalog := g.catalog

	// Snapshot active state across all known profile sessions.
	sessionSnaps := make(map[string]struct {
		operation string
		status    agent.TunnelStatus
		message   string
	}, len(g.sessions))
	activeCount := 0
	for id, s := range g.sessions {
		st := s.tracker.Snapshot()
		if s.operation == "running" {
			activeCount++
		}
		sessionSnaps[id] = struct {
			operation string
			status    agent.TunnelStatus
			message   string
		}{operation: s.operation, status: st, message: s.message}
	}
	g.mu.Unlock()

	view.Services = svcs.Requests()
	view.ActiveServices = svcs.Active()
	view.TunnelStatus = tracker.Snapshot()
	view.ActiveCount = activeCount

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
	if catalog != nil {
		view.TunnelStatus = resolveDisplayTunnelStatus(catalog.Dir, store.Dir, view.Node, view.Operation, view.TunnelStatus)
	}
	view.AutoRefresh = view.Operation == "enrolling" || view.Operation == "stopping" ||
		view.TunnelStatus.Phase == agent.PhaseConnecting || view.TunnelStatus.Phase == agent.PhaseRetrying
	view.TunnelLabel = view.TunnelStatus.Label()
	view.DiagnosticReport = view.TunnelStatus.DiagnosticReport(view.ProfileName, view.Node)

	if catalog != nil {
		profiles, err := catalog.List()
		if err != nil {
			if view.Message == "" {
				view.Message = explain(err)
			}
		} else {
			view.Profiles = profiles
			view.ProfileSummaries = make([]profileSummary, 0, len(profiles))
			summaryActive := 0
			for _, p := range profiles {
				snap := sessionSnaps[p.ID]
				nodeID := ""
				if rec, rerr := p.Store.Load(); rerr == nil {
					nodeID = rec.NodeID
				}
				st := resolveDisplayTunnelStatus(catalog.Dir, p.Store.Dir, nodeID, snap.operation, snap.status)
				if snap.operation == "running" || (snap.operation == "" && isProfileLocked(p.Store.Dir)) {
					summaryActive++
				}
				view.ProfileSummaries = append(view.ProfileSummaries, profileSummary{
					ID:           p.ID,
					Name:         p.Name,
					Node:         nodeID,
					Selected:     p.ID == view.ProfileID,
					Operation:    snap.operation,
					TunnelStatus: st,
					TunnelLabel:  st.Label(),
					Message:      snap.message,
				})
			}
			view.ActiveCount = summaryActive
		}
	}
	view.StateHash = guiStateHash(view)
	return view
}

func guiStateHash(v guiView) string {
	h := sha256.New()
	writeField := func(s string) {
		_, _ = io.WriteString(h, s)
		_, _ = h.Write([]byte{0})
	}
	writeField(v.ProfileID)
	writeField(v.ProfileName)
	writeField(v.Node)
	writeField(v.Credential)
	writeField(v.Operation)
	writeField(v.Message)
	writeField(v.PairingCode)
	if v.PairingExpiresAt != nil && !v.PairingExpiresAt.IsZero() {
		writeField(v.PairingExpiresAt.UTC().Format(time.RFC3339))
	}
	writeField(string(v.TunnelStatus.Phase))
	writeField(v.TunnelStatus.TunnelID)
	writeField(v.TunnelStatus.ErrorCode)
	writeField(v.TunnelStatus.ErrorMessage)
	writeField(fmt.Sprintf("%d:%d:%d", v.ActiveCount, len(v.Services), len(v.ActiveServices)))
	for _, s := range v.TunnelStatus.Services {
		writeField(s.ID + ":" + string(s.Status) + ":" + s.ErrorReason)
	}
	for _, req := range v.Services {
		writeField(fmt.Sprintf("%s:%v:%v:%s", req.Key, req.Tested, req.Pending, req.Message))
	}
	for _, p := range v.ProfileSummaries {
		writeField(fmt.Sprintf("%s:%s:%s:%s", p.ID, p.Node, p.Operation, p.TunnelStatus.Phase))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func resolveDisplayTunnelStatus(catalogDir, profileDir, nodeID, operation string, local agent.TunnelStatus) agent.TunnelStatus {
	if operation == "" && catalogDir != "" {
		if diskStatus, ok := readRuntimeStatus(catalogDir, profileDir, nodeID); ok {
			if isProfileLocked(profileDir) || local.UpdatedAt.IsZero() || diskStatus.UpdatedAt.After(local.UpdatedAt) {
				return diskStatus
			}
		}
	}
	if local.Phase == "" {
		local.Phase = agent.PhaseStopped
	}
	return local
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
	rt := g.sessionLocked(p.ID)
	g.operation = rt.operation
	g.stop = rt.stop
	g.done = rt.done
	g.message = rt.message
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
	if g.catalog == nil || g.ctx.Err() != nil {
		return
	}
	if expected != g.profileID {
		g.message = "پروفایل انتخاب‌شده تغییر کرده است. وضعیت را به‌روزرسانی کنید."
		return
	}
	currentRT := g.sessionLocked(g.profileID)
	var err error
	var p profile.Profile
	switch action {
	case "select-profile":
		// Switching profiles is allowed even while one or more profiles are running.
		if target == "" {
			return
		}
		p, err = g.catalog.Resolve(target, false)
		if err == nil {
			g.setProfile(p)
			g.message = "پروفایل باز شد."
		}
	case "create-profile":
		// Creating a new profile is independent of other running profiles.
		settings, err = profileSettings(settings)
		if err == nil {
			p, err = g.catalog.Create(name, settings)
		}
		if err == nil {
			g.setProfile(p)
			g.message = "پروفایل محلی ساخته شد. ثبت دستگاه را جداگانه انجام دهید."
		}
	case "save-profile":
		if currentRT.operation != "" {
			g.message = "برای ذخیرهٔ تنظیمات، ابتدا این پروفایل را متوقف کنید."
			return
		}
		settings, err = profileSettings(settings)
		if err == nil {
			err = g.catalog.Update(g.profileID, func(profile.Settings) (profile.Settings, error) { return settings, nil })
		}
		if err == nil {
			g.settings = settings
			currentRT.message = "تنظیمات پروفایل ذخیره شد."
			g.message = currentRT.message
		}
	case "delete-profile":
		if currentRT.operation != "" {
			g.message = "ابتدا اتصال همین پروفایل را متوقف کنید و سپس حذف محلی را انجام دهید."
			return
		}
		if !localOnly {
			g.message = "حذف محلی را تأیید کنید. برای لغو دسترسی سرور از داشبورد استفاده کنید."
			return
		}
		deletedID := g.profileID
		deletedDir := g.store.Dir
		err = g.catalog.Delete(deletedID)
		if err == nil {
			clearRuntimeStatus(deletedDir)
			delete(g.sessions, deletedID)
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

func (g *agentGUI) commandArgs(command, profileID string, store *credstore.Store) []string {
	if g.catalog == nil {
		return []string{command, "--config-dir", store.Dir}
	}
	args := []string{command, "--config-dir", g.catalog.Dir}
	if profileID != "" {
		args = append(args, "--profile", profileID)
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
	case "start", "stop", "enroll", "enroll-headless", "cancel-enroll", "recover", "reset", "exit":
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
		for _, rt := range g.sessions {
			if rt.stop != nil {
				rt.operation = "stopping"
				rt.stop()
			}
		}
		g.syncSelectedLocked()
		if g.exit != nil {
			g.exit()
		}
		return true
	}
	if g.catalog != nil && expected != nil && *expected != g.profileID {
		g.message = "پروفایل انتخاب‌شده تغییر کرده است. وضعیت را به‌روزرسانی کنید."
		return true
	}
	rt := g.sessionLocked(g.profileID)
	if action == "stop" {
		if rt.operation == "running" && rt.stop != nil {
			rt.operation = "stopping"
			rt.stop()
			g.syncSelectedLocked()
		}
		return true
	}
	if action == "cancel-enroll" {
		if rt.operation == "enrolling" && rt.stop != nil {
			rt.operation = "stopping"
			rt.pairingCode = ""
			rt.pairingExpiresAt = nil
			rt.message = "در حال لغو ثبت…"
			rt.stop()
			g.syncSelectedLocked()
		}
		return true
	}
	if rt.operation != "" {
		return true
	}
	settings.Control = strings.TrimSpace(settings.Control)
	settings.Gateway = strings.TrimSpace(settings.Gateway)
	settings.Resources = strings.TrimSpace(settings.Resources)
	rt.message = ""
	rt.pairingCode = ""
	rt.pairingExpiresAt = nil
	g.message = ""
	if action == "reset" {
		var err error
		if g.catalog != nil && g.profileID != "" {
			err = g.catalog.ClearCredential(g.profileID)
		} else {
			err = g.store.Clear()
		}
		if err != nil {
			rt.message = explain(err)
		} else {
			clearRuntimeStatus(g.store.Dir)
			rt.tracker = g.newTracker()
			rt.message = "اعتبار محلی پاک شد. اکنون می‌توانید دستگاه را دوباره ثبت کنید."
		}
		g.message = rt.message
		return true
	}
	if action == "start" && settings.Gateway == "" {
		rt.message = "نشانی درگاه را وارد کنید."
		g.message = rt.message
		return true
	}
	if action == "enroll-headless" {
		if settings.Control == "" {
			rt.message = "نشانی Control Plane را وارد کنید."
			g.message = rt.message
			return true
		}
		token = ""
	} else if action != "start" {
		cleanToken, ok := sanitizeToken(token)
		if settings.Control == "" || !ok {
			rt.message = "نشانی Control و توکن یک‌خطی را وارد کنید."
			g.message = rt.message
			return true
		}
		if action == "enroll" && (len(cleanToken) > 128 || !enrollTokenPattern.MatchString(cleanToken)) {
			rt.message = "قالب توکن ثبت معتبر نیست. توکن ثبت باید با enr_ شروع شود و فقط شامل حروف انگلیسی، رقم، - و _ باشد."
			g.message = rt.message
			return true
		}
		if action == "recover" && (len(cleanToken) > 128 || !recoverTokenPattern.MatchString(cleanToken)) {
			rt.message = "قالب توکن بازیابی معتبر نیست. توکن بازیابی باید با rec_ شروع شود و فقط شامل حروف انگلیسی، رقم، - و _ باشد."
			g.message = rt.message
			return true
		}
		token = cleanToken
	}
	settings, err := g.prepareGUIProfile(action, settings)
	if err != nil {
		rt.message = explain(err)
		g.message = rt.message
		return true
	}
	g.settings = settings
	// prepareGUIProfile may have created the default profile ID.
	targetID := g.profileID
	targetStore := g.store
	rt = g.sessionLocked(targetID)

	if action == "start" {
		args := append(g.commandArgs("run", targetID, targetStore), "--gateway", settings.Gateway)
		if settings.Resources != "" {
			args = append(args, "--resources", settings.Resources)
		}
		ctx, cancel := context.WithCancel(g.ctx)
		rt.stop, rt.operation = cancel, "running"
		rt.done = make(chan struct{})
		g.syncSelectedLocked()
		go g.execute(targetID, rt, ctx, cancel, args, "")
		return true
	}
	if action == "enroll-headless" {
		args := append(g.commandArgs("enroll", targetID, targetStore), "--approval", "headless", "--control", settings.Control)
		ctx, cancel := context.WithCancel(g.ctx)
		rt.operation = "enrolling"
		rt.stop = cancel
		rt.message = "در حال دریافت کد تطبیق از Control Plane…"
		rt.done = make(chan struct{})
		g.syncSelectedLocked()
		go g.execute(targetID, rt, ctx, cancel, args, "")
		return true
	}
	args := append(g.commandArgs(action, targetID, targetStore), "--control", settings.Control)
	if action == "recover" {
		args = append(args, "--node", strings.TrimSpace(node))
	}
	ctx, cancel := context.WithTimeout(g.ctx, 25*time.Second)
	rt.operation = "enrolling"
	rt.stop = cancel
	rt.done = make(chan struct{})
	g.syncSelectedLocked()
	go g.execute(targetID, rt, ctx, cancel, args, token)
	return true
}

func (g *agentGUI) execute(profileID string, rt *profileRuntime, ctx context.Context, cancel context.CancelFunc, args []string, token string) {
	var stdout, stderr bytes.Buffer
	headless := argsHasApprovalHeadless(args)
	runCtx := context.WithValue(ctx, servicesKey{}, rt.services)
	runCtx = context.WithValue(runCtx, statusKey{}, rt.tracker)
	if headless {
		runCtx = context.WithValue(runCtx, pairingKey{}, func(code string, expiresAt time.Time) {
			g.mu.Lock()
			if rt.operation == "enrolling" {
				rt.pairingCode = code
				if !expiresAt.IsZero() {
					exp := expiresAt.UTC()
					rt.pairingExpiresAt = &exp
				} else {
					rt.pairingExpiresAt = nil
				}
				rt.message = "کد تطبیق را در داشبورد وارد و تأیید کنید. منتظر تأیید هستیم…"
				if g.profileID == profileID {
					g.message = rt.message
				}
			}
			g.mu.Unlock()
		})
	}
	code := g.runner(runCtx, args, strings.NewReader(token+"\n"), &stdout, &stderr, g.now)
	cancel()
	g.mu.Lock()
	defer g.mu.Unlock()
	done := rt.done
	rt.done = nil
	rt.operation, rt.stop = "", nil
	rt.pairingCode = ""
	rt.pairingExpiresAt = nil
	if code == 0 && args[0] == "run" {
		if rt.tracker.Snapshot().Phase != agent.PhaseStopped {
			rt.tracker.SetStopped(true)
		}
		rt.message = "Agent متوقف شد."
	} else {
		if code == 0 && (args[0] == "enroll" || args[0] == "recover") {
			// Replace the tracker cleanly so stale credential errors and disk
			// persistence callbacks from a previous run cannot linger after
			// successful enrollment or recovery.
			rt.tracker = g.newTracker()
		}
		message := stdout.String()
		if code != 0 {
			message = stderr.String()
		} else if headless {
			message = lastNonEmptyLine(message)
		}
		if token != "" {
			message = strings.ReplaceAll(message, token, "•••")
		}
		rt.message = strings.TrimSpace(message)
	}
	if g.profileID == profileID {
		g.operation, g.stop, g.done = "", nil, nil
		g.message = rt.message
	}
	if done != nil {
		close(done)
	}
}

func argsHasApprovalHeadless(args []string) bool {
	if len(args) == 0 || args[0] != "enroll" {
		return false
	}
	for i := 1; i < len(args); i++ {
		if args[i] == "--approval=headless" {
			return true
		}
		if args[i] == "--approval" && i+1 < len(args) && args[i+1] == "headless" {
			return true
		}
	}
	return false
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return strings.TrimSpace(s)
}

func (g *agentGUI) stopAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, rt := range g.sessions {
		if rt.stop != nil {
			rt.operation = "stopping"
			rt.stop()
		}
	}
	if g.sessions != nil {
		g.syncSelectedLocked()
	}
}

func (g *agentGUI) waitAll() {
	for {
		g.mu.Lock()
		var wait chan struct{}
		for _, rt := range g.sessions {
			if rt.done != nil {
				wait = rt.done
				break
			}
		}
		g.mu.Unlock()
		if wait == nil {
			return
		}
		<-wait
	}
}

// pending returns a channel closed when all currently running operations across
// all profiles have finished.
func (g *agentGUI) pending() <-chan struct{} {
	g.mu.Lock()
	var chans []chan struct{}
	for _, rt := range g.sessions {
		if rt.done != nil {
			chans = append(chans, rt.done)
		}
	}
	g.mu.Unlock()
	if len(chans) == 0 {
		return nil
	}
	if len(chans) == 1 {
		return chans[0]
	}
	all := make(chan struct{})
	go func() {
		for _, ch := range chans {
			<-ch
		}
		close(all)
	}()
	return all
}
