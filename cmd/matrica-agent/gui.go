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

	"github.com/matricateam/matrica-agent/internal/credstore"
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

type guiSettings struct {
	Control, Gateway, Resources string
}

type guiView struct {
	guiSettings
	Path, Dir, Node, Credential, Operation, Message string
}

type guiRunner func(context.Context, []string, io.Reader, io.Writer, io.Writer, func() time.Time) int

type agentGUI struct {
	ctx       context.Context
	runner    guiRunner
	now       func() time.Time
	store     *credstore.Store
	host      string
	path      string
	mu        sync.Mutex
	settings  guiSettings
	operation string
	message   string
	stop      context.CancelFunc
	exit      context.CancelFunc
	done      chan struct{}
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
	store, err := credentialStore(*dir)
	if err != nil {
		return fail(stderr, err)
	}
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
		ctx: ctx, runner: runner, now: now, store: store, host: listener.Addr().String(),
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
		if !g.act(r) {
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
	_ = guiTemplate.Execute(w, g.view())
}

func (g *agentGUI) view() guiView {
	g.mu.Lock()
	view := guiView{guiSettings: g.settings, Path: g.path, Dir: g.store.Dir, Operation: g.operation, Message: g.message}
	g.mu.Unlock()
	record, err := g.store.Load()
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

func (g *agentGUI) act(r *http.Request) bool {
	return g.apply(r.PostFormValue("action"), guiSettings{
		Control: r.PostFormValue("control"), Gateway: r.PostFormValue("gateway"), Resources: r.PostFormValue("resources"),
	}, r.PostFormValue("token"), r.PostFormValue("node"))
}

func (g *agentGUI) apply(action string, settings guiSettings, token, node string) bool {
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
	g.settings = guiSettings{
		Control:   strings.TrimSpace(settings.Control),
		Gateway:   strings.TrimSpace(settings.Gateway),
		Resources: strings.TrimSpace(settings.Resources),
	}
	args := []string{action, "--config-dir", g.store.Dir}
	g.message = ""
	if action == "reset" {
		if err := g.store.Clear(); err != nil {
			g.message = explain(err)
		} else {
			g.message = "اعتبار محلی پاک شد. اکنون می‌توانید دستگاه را دوباره ثبت کنید."
		}
		return true
	}
	if action == "start" {
		if g.settings.Gateway == "" {
			g.message = "نشانی درگاه را وارد کنید."
			return true
		}
		ctx, cancel := context.WithCancel(g.ctx)
		g.stop, g.operation = cancel, "running"
		g.done = make(chan struct{})
		go g.execute(ctx, cancel, []string{"run", "--config-dir", g.store.Dir, "--gateway", g.settings.Gateway, "--resources", g.settings.Resources}, "")
		return true
	}
	cleanToken, ok := sanitizeToken(token)
	if g.settings.Control == "" || !ok {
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
	args = append(args, "--control", g.settings.Control)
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
	code := g.runner(ctx, args, strings.NewReader(token+"\n"), &stdout, &stderr, g.now)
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
