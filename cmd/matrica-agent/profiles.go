package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/matricateam/matrica-agent/internal/agent"
	"github.com/matricateam/matrica-agent/internal/control"
	"github.com/matricateam/matrica-agent/internal/credstore"
	"github.com/matricateam/matrica-agent/internal/profile"
)

func runProfile(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, profileUsage)
		return 2
	}
	command := args[0]
	fs := flag.NewFlagSet("matrica-agent profile "+command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	machine := fs.Bool("json", false, "خروجی ساخت‌یافته")
	dir := fs.String("config-dir", "", "پوشهٔ داده")
	id := fs.String("profile", "", "شناسهٔ محلی پروفایل")
	name := fs.String("name", "", "نام پروفایل")
	migrateEndpoints := fs.Bool("migrate-endpoints", false, "انتقال نشانی‌های معتبر از تنظیمات نسخهٔ قبلی")
	local := fs.Bool("local-only", false, "تأیید حذف دادهٔ محلی")
	target := fs.String("to", "", "مسیر تازه برای داده‌های قابل خواندن با نسخهٔ قبلی")
	var options profile.Settings
	fs.StringVar(&options.Control, "control", "", "نشانی Control Plane")
	fs.StringVar(&options.Gateway, "gateway", "", "نشانی Gateway")
	fs.StringVar(&options.Resources, "resources", "", "مسیر فایل Resource")
	fs.BoolVar(&options.AutoConnect, "auto-connect", false, "ترجیح اتصال خودکار")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		return 2
	}
	catalog, err := profile.Open(*dir)
	if err != nil {
		return fail(stderr, err)
	}
	if *migrateEndpoints {
		if command != "create" && command != "update" {
			return 2
		}
		controlAddress := strings.TrimSpace(options.Control)
		if _, err := control.New(controlAddress, nil); controlAddress != "" && err != nil {
			options.Control = ""
		}
		if !validProfileGateway(strings.TrimSpace(options.Gateway)) {
			options.Gateway = ""
		}
	}
	switch command {
	case "list":
		profiles, err := catalog.List()
		if err != nil {
			return fail(stderr, err)
		}
		if *machine {
			return printProfiles(catalog.Dir, profiles, stdout, stderr, time.Now())
		}
		for _, p := range profiles {
			fmt.Fprintf(stdout, "%s\t%s\n", p.ID, p.Name)
		}
	case "create":
		options, err = profileSettings(options)
		if err != nil {
			return fail(stderr, err)
		}
		p, err := catalog.Create(*name, options)
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, p.ID)
	case "update":
		p, err := catalog.Resolve(*id, false)
		if err != nil {
			return fail(stderr, err)
		}
		if err := catalog.Update(p.ID, func(settings profile.Settings) (profile.Settings, error) {
			fs.Visit(func(f *flag.Flag) {
				switch f.Name {
				case "control":
					settings.Control = options.Control
				case "gateway":
					settings.Gateway = options.Gateway
				case "resources":
					settings.Resources = options.Resources
				case "auto-connect":
					settings.AutoConnect = options.AutoConnect
				}
			})
			return profileSettings(settings)
		}); err != nil {
			return fail(stderr, err)
		}
	case "reset":
		if *id == "" || !*local {
			return 2
		}
		p, resolveErr := catalog.Resolve(*id, false)
		if err := catalog.ClearCredential(*id); err != nil {
			return fail(stderr, err)
		}
		if resolveErr == nil && p.Store != nil {
			clearRuntimeStatus(p.Store.Dir)
		}
	case "delete":
		if *id == "" || !*local {
			fmt.Fprintln(stderr, "حذف محلی به --profile ID و --local-only نیاز دارد. لغو دسترسی سرور از داشبورد انجام می‌شود.")
			return 2
		}
		p, resolveErr := catalog.Resolve(*id, false)
		if err := catalog.Delete(*id); err != nil {
			return fail(stderr, err)
		}
		if resolveErr == nil && p.Store != nil {
			clearRuntimeStatus(p.Store.Dir)
		}
	case "rollback":
		if *target == "" {
			fmt.Fprintln(stderr, "مسیر تازه را با --to مشخص کنید. نسخهٔ قبلی اعتبار را به قالب قدیمی و در پوشهٔ محدود به کاربر می‌خواند.")
			return 2
		}
		if err := catalog.ExportLegacy(*target); err != nil {
			return fail(stderr, err)
		}
	default:
		fmt.Fprint(stderr, profileUsage)
		return 2
	}
	return 0
}

const profileUsage = `  matrica-agent profile list [--config-dir DIR] [--json]
  matrica-agent profile reset --profile ID --local-only
  matrica-agent profile create --name NAME [--control URL] [--gateway URL] [--resources FILE] [--auto-connect]
  matrica-agent profile update --profile ID [--control URL] [--gateway URL] [--resources FILE] [--auto-connect=true|false]
  matrica-agent profile delete --profile ID --local-only
  matrica-agent profile rollback --to NEW_DIR
`

func profileSettings(s profile.Settings) (profile.Settings, error) {
	s.Control = strings.TrimSpace(s.Control)
	s.Gateway = strings.TrimSpace(s.Gateway)
	s.Resources = strings.TrimSpace(s.Resources)
	if s.Resources != "" {
		path, err := filepath.Abs(s.Resources)
		if err != nil {
			return s, err
		}
		s.Resources = path
	}
	if s.Control != "" {
		if _, err := control.New(s.Control, nil); err != nil {
			return s, errors.New("نشانی Control Plane پذیرفته نشد")
		}
	}
	if !validProfileGateway(s.Gateway) {
		return s, errors.New("نشانی Gateway باید یک نشانی HTTPS باشد")
	}
	return s, nil
}

func validProfileGateway(address string) bool {
	if address == "" {
		return true
	}
	u, err := url.Parse(address)
	return err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" &&
		!u.ForceQuery && u.Fragment == "" && u.Scheme == "https"
}

// cliSetting gives an explicit flag priority over a named profile. An
// environment default is used when the profile has no value.
func cliSetting(fs *flag.FlagSet, flagName, envDefault, saved string) string {
	if saved == "" {
		return envDefault
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == flagName {
			saved = envDefault
		}
	})
	return saved
}

// Only explicitly selected, non-secret metadata may cross the app process boundary.
type profileView struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	Dir        string              `json:"dir"`
	Control    string              `json:"control"`
	Gateway    string              `json:"gateway"`
	Auto       bool                `json:"auto"`
	Legacy     bool                `json:"legacy"`
	Credential string              `json:"credential"`
	Node       string              `json:"node"`
	Expiry     string              `json:"expiry"`
	Tunnel     *agent.TunnelStatus `json:"tunnel,omitempty"`
}

func printProfiles(catalogDir string, profiles []profile.Profile, out, stderr io.Writer, now time.Time) int {
	rows := make([]profileView, 0, len(profiles))
	for _, p := range profiles {
		row := profileView{ID: p.ID, Name: p.Name, Dir: p.Store.Dir, Control: p.Control, Gateway: p.Gateway, Auto: p.AutoConnect, Legacy: p.Migrated, Credential: "MISSING"}
		record, err := p.Store.Load()
		switch {
		case err == nil:
			row.Node = record.NodeID
			row.Expiry = record.ExpiresAt.UTC().Format(time.RFC3339)
			row.Credential = "EXPIRED"
			if record.ExpiresAt.After(now) {
				row.Credential = "PRESENT"
			}
		case !errors.Is(err, credstore.ErrNotFound):
			row.Credential = "UNREADABLE"
		}
		if st, ok := readRuntimeStatus(catalogDir, p.Store.Dir, row.Node); ok {
			stCopy := st
			row.Tunnel = &stCopy
		}
		rows = append(rows, row)
	}
	if err := json.NewEncoder(out).Encode(map[string]any{"version": 1, "profiles": rows}); err != nil {
		return fail(stderr, err)
	}
	return 0
}
