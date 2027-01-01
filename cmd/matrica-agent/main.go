// Command matrica-agent enrolls a device, runs its Gateway tunnel,
// and recovers the same node after its credential expires or is revoked.
//
// Tokens are read from standard input, never from arguments, so they do
// not appear in the process list or shell history.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/matricateam/matrica-agent/internal/control"
	"github.com/matricateam/matrica-agent/internal/credstore"
	"github.com/matricateam/matrica-agent/internal/enroll"
	"github.com/matricateam/matrica-agent/internal/profile"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"
var revision = "unknown"
var desktopMain func([]string) int

func agentVersion() string {
	if v := strings.TrimSpace(version); v != "" && v != "dev" {
		return v
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := strings.TrimSpace(info.Main.Version); v != "" && v != "(devel)" {
			return v
		}
	}
	return "dev"
}

const usage = `استفاده:
  matrica-agent enroll [--approval headless|manual] [--hostname NAME] [--control URL] [--config-dir DIR] [--profile ID]
  matrica-agent recover [--node NODE_ID] [--control URL] [--config-dir DIR] [--profile ID]
  matrica-agent status [--json] [--config-dir DIR] [--profile ID]
  matrica-agent run [--gateway URL] [--resources FILE] [--config-dir DIR] [--profile ID]
  matrica-agent version
` + profileUsage + `  matrica-agent gui [--config-dir DIR] [--profile ID] [--control URL] [--gateway URL] [--resources FILE]

بدون --approval، توکن ثبت از ورودی استاندارد خوانده می‌شود.
--node فقط وقتی لازم است که اعتباری روی این دستگاه ذخیره نشده باشد؛
در غیر این صورت Node ذخیره‌شده مرجع است و باید با --node یکی باشد.
نشانی Control Plane را می‌توانید با MATRICA_CONTROL_URL هم بدهید.
نشانی HTTPS درگاه را می‌توانید با MATRICA_GATEWAY_URL هم بدهید.
`

func main() {
	if desktopMain != nil {
		os.Exit(desktopMain(os.Args[1:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "run-app" {
		// Let the app bridge handle an abandoned stdout pipe as a write error.
		signal.Ignore(syscall.SIGPIPE)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, time.Now))
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, now func() time.Time) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, args := args[0], args[1:]
	if cmd == "version" && len(args) == 0 {
		fmt.Fprintf(stdout, "matrica-agent %s (%s) %s/%s\n", agentVersion(), revision, runtime.GOOS, runtime.GOARCH)
		return 0
	}
	if cmd == "profile" {
		return runProfile(args, stdout, stderr)
	}
	if cmd == "run" {
		return runTunnel(ctx, args, stderr, now, false)
	}
	if cmd == "run-app" {
		return runAppTunnel(ctx, stdin, stdout, stderr, func(ctx context.Context) int {
			return runTunnel(ctx, args, stderr, now, true)
		})
	}
	if cmd == "gui" {
		return runGUI(ctx, args, stdout, stderr, now)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	controlURL := fs.String("control", os.Getenv("MATRICA_CONTROL_URL"), "نشانی Control Plane")
	configDir := fs.String("config-dir", "", "پوشهٔ نگه‌داری اعتبار")
	machine := fs.Bool("json", false, "خروجی ساخت‌یافتهٔ وضعیت")
	profileID := fs.String("profile", "", "شناسهٔ محلی پروفایل")
	approval := fs.String("approval", "", "ثبت با تأیید پلتفرم: headless یا manual")
	node := fs.String("node", "", "شناسهٔ Node برای بازیابی وقتی اعتباری ذخیره نشده است")
	hostname := fs.String("hostname", "", "نام نمایشی دستگاه؛ پیش‌فرض hostname سیستم")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if cmd != "status" && cmd != "enroll" && cmd != "recover" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	catalog, err := profile.Open(*configDir)
	if err != nil {
		return fail(stderr, err)
	}
	p, err := catalog.Resolve(*profileID, false)
	if err != nil {
		return fail(stderr, err)
	}
	store := p.Store
	if cmd == "status" {
		if *machine {
			return printProfiles(catalog.Dir, []profile.Profile{p}, stdout, stderr, now())
		}
		return status(catalog.Dir, p, stdout, stderr, now())
	}
	*controlURL = cliSetting(fs, "control", *controlURL, p.Control)
	if *controlURL == "" {
		fmt.Fprintln(stderr, "نشانی Control Plane را با --control یا MATRICA_CONTROL_URL بدهید.")
		return 2
	}
	client, err := control.New(*controlURL, nil)
	if err != nil {
		fmt.Fprintln(stderr, "نشانی Control Plane پذیرفته نشد:", err)
		return 2
	}
	if p.ID == "" {
		p, err = catalog.Resolve("", true)
		if err != nil {
			return fail(stderr, err)
		}
		store = p.Store
	}
	if *hostname == "" {
		*hostname, _ = os.Hostname()
	}
	svc := &enroll.Service{
		API:   client,
		Store: store,
		Device: control.Device{
			Hostname:     *hostname,
			OS:           runtime.GOOS,
			Arch:         runtime.GOARCH,
			AgentVersion: agentVersion(),
		},
	}

	in := bufio.NewReader(stdin)
	var rec credstore.Record
	switch {
	case cmd == "recover":
		token, err := prompt(ctx, stdin, in, stderr, "توکن بازیابی را از داشبورد وارد کنید: ")
		if err != nil {
			return fail(stderr, err)
		}
		if rec, err = svc.Recover(ctx, token, *node); err != nil {
			return fail(stderr, err)
		}
		clearRuntimeStatus(store.Dir)
		fmt.Fprintf(stdout, "همان Node بازیابی شد. node_id=%s، اعتبار تازه تا %s معتبر است.\n", rec.NodeID, rec.ExpiresAt.UTC().Format(time.RFC3339))
		return 0
	case *approval != "":
		show := func(p control.Pending) {
			if notify, ok := ctx.Value(pairingKey{}).(func(string, time.Time)); ok && notify != nil {
				notify(p.PairingCode, p.ExpiresAt)
			}
			fmt.Fprintf(stdout, "کد تطبیق: %s\nاین کد را در داشبورد تأیید کنید. مهلت تا %s است.\n", p.PairingCode, p.ExpiresAt.UTC().Format(time.RFC3339))
			if *approval == enroll.ModeHeadless {
				fmt.Fprintln(stdout, "منتظر تأیید هستیم…")
			}
		}
		completion := func(ctx context.Context) (string, error) {
			return prompt(ctx, stdin, in, stderr, "پس از تأیید، توکن تکمیل را از داشبورد وارد کنید: ")
		}
		if rec, err = svc.Approval(ctx, *approval, show, completion); err != nil {
			return fail(stderr, err)
		}
	default:
		token, err := prompt(ctx, stdin, in, stderr, "توکن ثبت را از داشبورد وارد کنید: ")
		if err != nil {
			return fail(stderr, err)
		}
		if rec, err = svc.Join(ctx, token); err != nil {
			return fail(stderr, err)
		}
	}
	clearRuntimeStatus(store.Dir)
	fmt.Fprintf(stdout, "دستگاه ثبت شد. node_id=%s، اعتبار تا %s معتبر است.\n", rec.NodeID, rec.ExpiresAt.UTC().Format(time.RFC3339))
	return 0
}

func status(catalogDir string, p profile.Profile, stdout, stderr io.Writer, now time.Time) int {
	rec, err := p.Store.Load()
	if errors.Is(err, credstore.ErrNotFound) {
		fmt.Fprintln(stdout, "این دستگاه هنوز ثبت نشده است. matrica-agent enroll را اجرا کنید.")
		return 1
	}
	if err != nil {
		return fail(stderr, err)
	}
	if rec.Session().CanAttempt(now) {
		fmt.Fprintf(stdout, "node_id=%s، credential_id=%s، معتبر تا %s\n", rec.NodeID, rec.CredentialID, rec.ExpiresAt.UTC().Format(time.RFC3339))
		if rtStatus, ok := readRuntimeStatus(catalogDir, p.Store.Dir, rec.NodeID); ok {
			fmt.Fprintln(stdout, rtStatus.DiagnosticReport(p.Name, rec.NodeID))
		}
		return 0
	}
	fmt.Fprintf(stdout, "اعتبار node_id=%s منقضی شده است. از داشبورد توکن بازیابی بگیرید و matrica-agent recover را اجرا کنید.\n", rec.NodeID)
	if rtStatus, ok := readRuntimeStatus(catalogDir, p.Store.Dir, rec.NodeID); ok {
		fmt.Fprintln(stdout, rtStatus.DiagnosticReport(p.Name, rec.NodeID))
	}
	return 1
}

// prompt reads one secret line. On a terminal, echo is turned off so the
// value is not shown while typed or pasted; a pipe is read as is. The read
// stops when ctx is done, so Ctrl-C works and the terminal is restored.
func prompt(ctx context.Context, stdin io.Reader, in *bufio.Reader, stderr io.Writer, label string) (string, error) {
	if f, ok := stdin.(*os.File); ok {
		restore, err := disableEcho(f)
		if err != nil {
			return "", errors.New("آماده‌سازی ورودی امن توکن ممکن نشد")
		}
		if restore != nil {
			defer func() {
				restore()
				fmt.Fprintln(stderr)
			}()
		}
	}
	fmt.Fprint(stderr, label)
	type answer struct {
		line string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		line, err := in.ReadString('\n')
		got <- answer{line, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case a := <-got:
		if a.err != nil && !(errors.Is(a.err, io.EOF) && a.line != "") {
			return "", errors.New("توکنی وارد نشد")
		}
		return strings.TrimSpace(a.line), nil
	}
}

// fail prints an operator message. It never prints token or credential
// values: API errors carry only the status and the contract error code.
func fail(stderr io.Writer, err error) int {
	if errors.Is(err, profile.ErrNotFound) {
		fmt.Fprintln(stderr, "پروفایل محلی پیدا نشد. برای دیدن شناسه‌ها matrica-agent profile list را اجرا کنید.")
		return 1
	}
	fmt.Fprintln(stderr, explain(err))
	return 1
}

func explain(err error) string {
	var apiErr *control.APIError
	var netErr *control.TransportError
	switch {
	case errors.Is(err, enroll.ErrAlreadyEnrolled):
		return "این دستگاه قبلاً ثبت شده است. برای اعتبار تازهٔ همان Node از matrica-agent recover استفاده کنید."
	case errors.Is(err, enroll.ErrEnrollmentEnded):
		return "درخواست ثبت پیش از دریافت اعتبار منقضی یا مصرف شد. دوباره ثبت را شروع کنید."
	case errors.Is(err, credstore.ErrBusy):
		return "ثبت یا بازیابی دیگری برای همین پوشه در حال اجراست. پس از پایان آن دوباره تلاش کنید."
	case errors.Is(err, credstore.ErrNodeMismatch):
		return "Node درخواست‌شده با Node ثبت‌شده روی این دستگاه یکی نیست. اعتبار فعلی تغییری نکرد."
	case errors.Is(err, credstore.ErrNotFound):
		return "Node قبلی روی این دستگاه پیدا نشد. شناسهٔ Node را با --node بدهید."
	case errors.Is(err, context.DeadlineExceeded):
		return "مهلت درخواست ثبت تمام شد. دوباره ثبت را شروع کنید."
	case errors.Is(err, context.Canceled):
		return "عملیات متوقف شد."
	case errors.As(err, &netErr):
		return "اتصال به Control Plane برقرار نشد. شبکه را بررسی و دوباره تلاش کنید."
	case errors.As(err, &apiErr):
		return explainCode(apiErr)
	}
	return "خطا: " + err.Error()
}

func explainCode(e *control.APIError) string {
	switch e.Code {
	case "enrollment_consumed":
		return "این توکن یا درخواست ثبت قبلاً مصرف شده است. از داشبورد توکن تازه بگیرید."
	case "enrollment_expired":
		return "مهلت توکن ثبت تمام شده است. از داشبورد توکن تازه بگیرید."
	case "recovery_consumed":
		return "این توکن بازیابی قبلاً مصرف شده است. از داشبورد توکن تازه بگیرید."
	case "recovery_expired":
		return "مهلت توکن بازیابی تمام شده است. از داشبورد توکن تازه بگیرید."
	case "completion_token_required":
		return "برای حالت manual، توکن تکمیل از داشبورد لازم است."
	case "enrollment_pending":
		return "درخواست ثبت هنوز در داشبورد تأیید نشده است."
	}
	switch {
	case e.Status >= 300 && e.Status < 400:
		return "Control Plane درخواست را به نشانی دیگری هدایت کرد. برای حفظ توکن، تغییرمسیر دنبال نمی‌شود. نشانی --control را بررسی کنید."
	case e.Status == 401:
		return "توکن پذیرفته نشد. توکن را بررسی کنید یا از داشبورد توکن تازه بگیرید."
	case e.Status == 400:
		if e.Code != "" {
			return "درخواست پذیرفته نشد (" + e.Code + "). قالب توکن و ورودی‌ها را بررسی کنید."
		}
		return "درخواست پذیرفته نشد. قالب توکن را بررسی کنید."
	case e.Status == 429 || e.Status == 503:
		return "Control Plane فعلاً پاسخ نمی‌دهد. کمی بعد دوباره تلاش کنید."
	}
	return e.Error()
}
