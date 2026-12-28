package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

	"context"
	"github.com/matricateam/matrica-agent/internal/credstore"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/matricateam/matrica-agent/internal/profile"
)

func TestGUIAndCLIShareProfilesAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	catalog, err := profile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cli := func(args ...string) (int, string) {
		t.Helper()
		var out, diagnostics bytes.Buffer
		code := run(ctx, append(args, "--config-dir", dir), strings.NewReader(""), &out, &diagnostics, time.Now)
		if code != 0 {
			return code, diagnostics.String()
		}
		return code, out.String()
	}
	code, output := cli("profile", "create", "--name", "CLI profile", "--control", "https://control.example.test")
	if code != 0 {
		t.Fatal(output)
	}
	firstID := strings.TrimSpace(output)
	reopen := func() *agentGUI {
		t.Helper()
		p, err := chooseGUIProfile(catalog, "")
		if err != nil {
			t.Fatal(err)
		}
		return &agentGUI{ctx: ctx, now: time.Now, runner: run, catalog: &catalog, profileID: p.ID,
			store: p.Store, settings: p.Settings, host: "127.0.0.1:8080", path: "/profile-test/"}
	}
	g := reopen()
	if view := g.view(); view.ProfileID != firstID || view.Control != "https://control.example.test" {
		t.Fatal("GUI did not read the CLI-created profile")
	}
	post := func(gui *agentGUI, values url.Values) {
		t.Helper()
		origin := "http://" + gui.host
		r := httptest.NewRequest(http.MethodPost, origin+gui.path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		gui.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("profile form status = %d", w.Code)
		}
	}
	post(g, url.Values{
		"action": {"create-profile"}, "current_profile": {firstID}, "name": {"GUI profile"},
		"gateway": {"https://gateway.example.test"}, "auto_connect": {"yes"},
	})
	secondID := g.view().ProfileID
	if secondID == "" || secondID == firstID {
		t.Fatal("GUI did not create an independent profile")
	}
	code, output = cli("profile", "list")
	if code != 0 || !strings.Contains(output, secondID+"\tGUI profile") {
		t.Fatal("CLI cannot see the GUI-created profile")
	}

	g = reopen()
	post(g, url.Values{"action": {"select-profile"}, "current_profile": {g.view().ProfileID}, "profile": {secondID}})
	view := g.view()
	if view.ProfileID != secondID || view.Gateway != "https://gateway.example.test" || !view.AutoConnect {
		t.Fatal("GUI profile settings did not survive a fresh GUI session")
	}
	post(g, url.Values{"action": {"delete-profile"}, "current_profile": {secondID}})
	if g.view().ProfileID != secondID {
		t.Fatal("GUI accepted deletion without local-only confirmation")
	}
	post(g, url.Values{"action": {"delete-profile"}, "current_profile": {firstID}, "local_only": {"yes"}})
	if g.view().ProfileID != secondID {
		t.Fatal("GUI applied a stale form to a different profile")
	}
	post(g, url.Values{"action": {"delete-profile"}, "current_profile": {secondID}, "local_only": {"yes"}})
	code, output = cli("profile", "list")
	if code != 0 || strings.Contains(output, secondID) || !strings.Contains(output, firstID) {
		t.Fatalf("CLI profile list did not reflect the confirmed GUI deletion: %s", output)
	}
	if code := run(ctx, []string{"status", "--config-dir", dir, "--profile", secondID}, strings.NewReader(""), io.Discard, io.Discard, time.Now); code == 0 {
		t.Fatal("deleted profile can still be selected")
	}
}

func TestAndroidProfileBridge(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	cli := func(args ...string) string {
		t.Helper()
		var out, diagnostics bytes.Buffer
		if run(context.Background(), append(args, "--config-dir", dir), strings.NewReader(""), &out, &diagnostics, func() time.Time { return now }) != 0 {
			t.Fatal(diagnostics.String())
		}
		if strings.Contains(out.String(), "fixture-secret") || strings.Contains(out.String(), "fixture-credential") {
			t.Fatal("credential data in metadata")
		}
		return strings.TrimSpace(out.String())
	}
	rows := func(args ...string) []profileView {
		t.Helper()
		var result struct {
			Version  int
			Profiles []profileView
		}
		if err := json.Unmarshal([]byte(cli(args...)), &result); err != nil || result.Version != 1 {
			t.Fatal("invalid metadata", err)
		}
		return result.Profiles
	}
	if len(rows("profile", "list", "--json")) != 0 {
		t.Fatal("empty installation")
	}
	original := credstore.Record{NodeID: "first", CredentialID: "fixture-credential", Secret: "fixture-secret", IssuedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := (&credstore.Store{Dir: dir}).Save(original); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(dir, "resources.json")
	if err := os.WriteFile(shared, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	legacy := rows("profile", "list", "--json")[0]
	if !legacy.Legacy || legacy.Dir != dir || legacy.Node != "first" || legacy.Credential != "PRESENT" {
		t.Fatal("legacy metadata")
	}
	second := cli("profile", "create", "--name", "دوم", "--resources", shared)
	cli("profile", "update", "--profile", second, "--gateway", "https://example.test", "--auto-connect=true")
	c, err := profile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Resolve(second, false)
	if err != nil {
		t.Fatal(err)
	}
	original.NodeID = "second"
	if err = b.Store.Save(original); err != nil {
		t.Fatal(err)
	}
	status := func(id string) profileView { return rows("status", "--json", "--profile", id)[0] }
	if got := status(second); !got.Auto || got.Dir == legacy.Dir || got.Node != "second" {
		t.Fatal("second metadata")
	}
	cli("profile", "reset", "--profile", legacy.ID, "--local-only")
	if got := status(legacy.ID); got.ID != legacy.ID || got.Credential != "MISSING" || got.Node != "" {
		t.Fatal("reset changed profile identity")
	}
	if status(second).Node != "second" {
		t.Fatal("unrelated credential reset")
	}
	cli("profile", "delete", "--profile", legacy.ID, "--local-only")
	remaining := rows("profile", "list", "--json")
	if len(remaining) != 1 || remaining[0].ID != second || remaining[0].Node != "second" {
		t.Fatal("incorrect deletion")
	}
	if data, err := os.ReadFile(shared); err != nil || string(data) != "[]" {
		t.Fatal("shared resource changed")
	}
}
