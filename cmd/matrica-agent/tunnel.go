package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/matricateam/matrica-agent/internal/agent"
	"github.com/matricateam/matrica-agent/internal/credstore"
)

func runTunnel(ctx context.Context, args []string, stderr io.Writer, now func() time.Time) int {
	fs := flag.NewFlagSet("matrica-agent run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	gateway := fs.String("gateway", os.Getenv("MATRICA_GATEWAY_URL"), "نشانی HTTPS درگاه")
	resourceFile := fs.String("resources", "", "مسیر فایل JSON سرویس‌های محلی")
	configDir := fs.String("config-dir", "", "پوشهٔ نگه‌داری اعتبار")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	if *gateway == "" {
		fmt.Fprintln(stderr, "نشانی درگاه را با --gateway یا MATRICA_GATEWAY_URL بدهید.")
		return 2
	}
	resources, err := loadResources(*resourceFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	store, err := credentialStore(*configDir)
	if err != nil {
		fmt.Fprintln(stderr, "پوشهٔ تنظیمات کاربر پیدا نشد.")
		return 1
	}
	record, err := store.Load()
	if errors.Is(err, credstore.ErrNotFound) {
		fmt.Fprintln(stderr, "این دستگاه هنوز ثبت نشده است. matrica-agent enroll را اجرا کنید.")
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "خواندن اعتبار ذخیره‌شده ممکن نشد.")
		return 1
	}
	credential := record.Session()
	const recoverMessage = "اعتبار دستگاه منقضی یا رد شده است. matrica-agent recover را اجرا کنید."
	if !credential.CanAttempt(now()) {
		fmt.Fprintln(stderr, recoverMessage)
		return 1
	}
	err = agent.Run(ctx, *gateway, agent.DeviceCredential{
		ID: record.CredentialID, Secret: record.Secret, ExpiresAt: record.ExpiresAt, Session: &credential,
	}, resources)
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
	fmt.Fprintln(stderr, "اجرای Tunnel متوقف شد.", err)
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
