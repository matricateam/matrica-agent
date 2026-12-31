package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/matricateam/matrica-agent/internal/agent"
	"github.com/matricateam/matrica-agent/internal/credstore"
	"github.com/matricateam/matrica-agent/internal/profile"
)

func runTunnel(ctx context.Context, args []string, stderr io.Writer, now func() time.Time, app bool) int {
	command, flagOutput := "matrica-agent run", stderr
	if app {
		command, flagOutput = "matrica-agent run-app", io.Discard
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(flagOutput)
	gateway := fs.String("gateway", os.Getenv("MATRICA_GATEWAY_URL"), "نشانی HTTPS درگاه")
	resourceFile := fs.String("resources", "", "مسیر فایل JSON سرویس‌های محلی")
	configDir := fs.String("config-dir", "", "پوشهٔ نگه‌داری اعتبار")
	profileID := fs.String("profile", "", "شناسهٔ محلی پروفایل")
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil || fs.NArg() != 0 {
		if app {
			fmt.Fprintln(stderr, "گزینه‌های اجرای تونل نامعتبر است.")
		} else if err == nil {
			fs.Usage()
		}
		return 2
	}
	catalog, err := profile.Open(*configDir)
	if err != nil {
		return failTunnelProfile(stderr, err, app)
	}
	p, err := catalog.Resolve(*profileID, false)
	if err != nil {
		return failTunnelProfile(stderr, err, app)
	}
	*gateway = cliSetting(fs, "gateway", *gateway, p.Gateway)
	if *gateway == "" {
		fmt.Fprintln(stderr, "نشانی درگاه را با --gateway یا MATRICA_GATEWAY_URL بدهید.")
		return 2
	}
	gatewayTLS, err := tlsClientConfig(os.Getenv("MATRICA_GATEWAY_CA_FILE"), "", "")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	collectorURL := os.Getenv("MATRICA_OTLP_URL")
	var collectorTLS *tls.Config
	if collectorURL != "" {
		certFile, keyFile := os.Getenv("MATRICA_OTLP_CERT_FILE"), os.Getenv("MATRICA_OTLP_KEY_FILE")
		if certFile == "" || keyFile == "" {
			fmt.Fprintln(stderr, "برای ارسال مستقیم OTLP، گواهی و کلید ایجنت را تنظیم کنید.")
			return 2
		}
		collectorTLS, err = tlsClientConfig(os.Getenv("MATRICA_OTLP_CA_FILE"), certFile, keyFile)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	hasOverride := false
	fs.Visit(func(f *flag.Flag) { hasOverride = hasOverride || f.Name == "resources" })
	if !hasOverride {
		*resourceFile, err = p.ResourcePath()
		if err != nil {
			return failTunnelProfile(stderr, err, app)
		}
	}
	resources, err := loadResources(*resourceFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	record, err := p.Store.Load()
	if errors.Is(err, credstore.ErrNotFound) {
		fmt.Fprintln(stderr, "این دستگاه هنوز ثبت نشده است. matrica-agent enroll را اجرا کنید.")
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "خواندن اعتبار ذخیره‌شده ممکن نشد.")
		return 1
	}
	tracker, _ := ctx.Value(statusKey{}).(*agent.StatusTracker)
	if tracker != nil {
		// Detach any prior disk-persistence callback until we own the identity lock.
		tracker.SetOnChange(nil)
	}
	unlockIdentity, err := acquireIdentityLock(catalog.Dir, p.Store.Dir, record.NodeID)
	if err != nil {
		if errors.Is(err, errIdentityBusy) {
			// Do not overwrite runtime-status.json owned by the active lock holder.
			if tracker != nil {
				tracker.SetTerminal(agent.PhaseError, "identity_busy", errIdentityBusy.Error())
			}
			fmt.Fprintln(stderr, errIdentityBusy.Error())
			return 1
		}
		fmt.Fprintln(stderr, "گرفتن قفل هویت دستگاه ممکن نشد.")
		return 1
	}
	defer unlockIdentity()

	if tracker == nil {
		tracker = agent.NewStatusTracker(now, nil)
	}
	persistStatus := func(st agent.TunnelStatus) {
		writeRuntimeStatus(p.Store.Dir, st)
	}
	if guiOnChange, ok := ctx.Value(statusPersistKey{}).(func(agent.TunnelStatus)); ok && guiOnChange != nil {
		tracker.SetOnChange(func(st agent.TunnelStatus) {
			writeRuntimeStatus(p.Store.Dir, st)
			guiOnChange(st)
		})
	} else {
		tracker.SetOnChange(persistStatus)
	}

	credential := record.Session()
	const recoverMessage = "اعتبار دستگاه منقضی یا رد شده است. matrica-agent recover را اجرا کنید."
	if !credential.CanAttempt(now()) {
		tracker.SetTerminal(agent.PhaseCredentialExpired, "credential_expired", "اعتبار دستگاه منقضی شده است")
		fmt.Fprintln(stderr, recoverMessage)
		return 1
	}
	local, _ := ctx.Value(servicesKey{}).(*agent.LocalServices)
	if local != nil {
		local.Configure(record.NodeID, filepath.Join(p.Store.Dir, "local-services.json"), resources)
	}
	hostname, _ := os.Hostname()
	err = agent.RunWithConfig(ctx, *gateway, agent.DeviceCredential{
		ID: record.CredentialID, Secret: record.Secret, ExpiresAt: record.ExpiresAt, Session: &credential,
	}, agent.Config{
		Local: local, Status: tracker, Resources: resources,
		GatewayTLS:   gatewayTLS,
		CollectorURL: collectorURL,
		CollectorTLS: collectorTLS,
		Device: agent.DeviceMetadata{
			Hostname:     hostname,
			OS:           runtime.GOOS,
			Arch:         runtime.GOARCH,
			AgentVersion: agentVersion(),
		},
	})
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return 0
	}
	var notice *agent.TunnelClose
	if errors.Is(err, agent.ErrNodeAccessDenied) || (errors.As(err, &notice) && isAccessDeniedReason(notice.Reason)) {
		fmt.Fprintln(stderr, explainAccessDenied(notice))
		return 1
	}
	if !credential.CanAttempt(now()) {
		fmt.Fprintln(stderr, recoverMessage)
		return 1
	}
	if errors.As(err, &notice) && notice.Reason == "session_replaced" {
		fmt.Fprintln(stderr, "نشست جدید این دستگاه جایگزین نشست فعلی شد.")
		return 0
	}
	if app {
		fmt.Fprintln(stderr, "اجرای تونل متوقف شد. نشانی Gateway و تنظیمات دستگاه را بررسی کنید.")
	} else {
		fmt.Fprintln(stderr, "اجرای Tunnel متوقف شد.", err)
	}
	return 1
}

func failTunnelProfile(stderr io.Writer, err error, app bool) int {
	if !app || errors.Is(err, profile.ErrNotFound) {
		return fail(stderr, err)
	}
	fmt.Fprintln(stderr, "خواندن تنظیمات پروفایل ممکن نشد.")
	return 1
}

func isAccessDeniedReason(reason string) bool {
	return reason == "node_disabled" || reason == "workspace_unbound"
}

func explainAccessDenied(notice *agent.TunnelClose) string {
	if notice != nil {
		switch notice.Reason {
		case "node_disabled":
			return "این دستگاه در داشبورد غیرفعال است. وضعیت دستگاه و دسترسی آن را بررسی کنید."
		case "workspace_unbound":
			return "این دستگاه به فضای کاری تخصیص ندارد. تخصیص فضای کاری و وضعیت دستگاه را در داشبورد بررسی کنید."
		}
	}
	return "دسترسی این دستگاه رد شد. وضعیت فعال‌بودن دستگاه و تخصیص فضای کاری را در داشبورد بررسی کنید."
}

func loadResources(path string) ([]agent.Resource, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("باز کردن فایل سرویس‌های محلی ممکن نشد")
	}
	defer file.Close()

	var resources []agent.Resource
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&resources); err != nil || resources == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errors.New("فایل سرویس‌های محلی باید آرایه‌ای JSON از id، url و health_path اختیاری باشد")
	}
	return resources, nil
}

func tlsClientConfig(caFile, certFile, keyFile string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, errors.New("خواندن CA خصوصی ممکن نشد")
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("CA خصوصی معتبر نیست")
		}
	}
	if certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, errors.New("خواندن گواهی و کلید OTLP ممکن نشد")
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}
