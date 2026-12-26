package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/matricateam/matrica-agent/internal/credstore"
)

func TestEmptyInstallationIsReadOnlyAndProfilesStayIndependent(t *testing.T) {
	root := filepath.Join(t.TempDir(), "empty")
	c := Catalog{Dir: root}
	for i := 0; i < 2; i++ {
		list, err := c.List()
		if err != nil || len(list) != 0 {
			t.Fatalf("empty list length=%d: %v", len(list), err)
		}
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reading an empty installation created the store: %v", err)
	}

	first, err := c.Create("First", Settings{Control: "https://first.example.test", AutoConnect: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Create("Second", Settings{Control: "https://second.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID {
		t.Fatal("two explicit profiles share a local ID")
	}
	if _, err := first.Store.Load(); !errors.Is(err, credstore.ErrNotFound) {
		t.Fatalf("creating a profile created a node: %v", err)
	}
	for i, p := range []Profile{first, second} {
		node := []string{"node_first", "node_second"}[i]
		if err := p.Store.Save(fixtureCredential(node)); err != nil {
			t.Fatal(err)
		}
	}

	reopened := Catalog{Dir: root}
	p, err := reopened.Resolve(first.ID, false)
	if err != nil || p.Settings != first.Settings {
		t.Fatalf("first profile preferences did not survive reopening: %v", err)
	}
	stored, err := p.Store.Load()
	if err != nil || stored.NodeID != "node_first" {
		t.Fatalf("wrong node after reopening: %v", err)
	}
	if err := p.Store.SaveRecovered("node_first", fixtureCredential("node_second")); !errors.Is(err, credstore.ErrNodeMismatch) {
		t.Fatalf("cross-profile recovery was accepted: %v", err)
	}
	recovered := fixtureCredential("node_first")
	recovered.CredentialID = "cred_recovered"
	if err := p.Store.SaveRecovered("node_first", recovered); err != nil {
		t.Fatal(err)
	}
	if r, err := p.Store.Load(); err != nil || r != recovered {
		t.Fatalf("recovery did not replace the credential for the same node: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := reopened.Delete(first.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Store.Lock(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale handle can still mutate a deleted profile: %v", err)
	}
	if _, err := os.Stat(p.Store.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted credential is still on disk: %v", err)
	}
	list, err := reopened.List()
	if err != nil || len(list) != 1 || list[0].ID != second.ID || list[0].Settings != second.Settings {
		t.Fatalf("deleting one profile changed the other: %v", err)
	}
	stored, err = list[0].Store.Load()
	if err != nil || stored.NodeID != "node_second" {
		t.Fatalf("other profile lost its own node: %v", err)
	}
}

func TestLegacyMigrationRetriesWithoutLosingDataAndExportsRollback(t *testing.T) {
	root := t.TempDir()
	c := Catalog{Dir: root}
	record := fixtureCredential("node_legacy")
	plain, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	resource := []byte(`[{"id":"orders","url":"http://127.0.0.1:8081"}]`)
	for name, data := range map[string][]byte{"credential.json": plain, resourcesFile: resource} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	interrupted := errors.New("interrupted before profile publication")
	c.beforeCommit = func(string) error { return interrupted }
	if _, err := c.Resolve("", false); !errors.Is(err, interrupted) {
		t.Fatalf("unexpected migration result: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, metadataFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed migration published a profile: %v", err)
	}
	verifyFile(t, filepath.Join(root, "credential.json"), plain)
	c.beforeCommit = nil
	p, err := c.Resolve("", false)
	if err != nil || !p.Migrated || p.ID == "" {
		t.Fatalf("migration retry failed: %v", err)
	}
	if reopened, err := c.Resolve("", false); err != nil || reopened.ID != p.ID {
		t.Fatalf("migration allocated a second profile: %v", err)
	}
	stored, err := p.Store.Load()
	if err != nil || stored != record {
		t.Fatalf("migration lost legacy credential: %v", err)
	}
	if path, err := p.ResourcePath(); err != nil || path != filepath.Join(root, resourcesFile) {
		t.Fatalf("legacy Resource file not found: %v", err)
	}
	verifyFile(t, filepath.Join(root, resourcesFile), resource)
	if runtime.GOOS == "windows" {
		data, err := os.ReadFile(p.Store.Path())
		if err != nil || bytes.Contains(data, []byte(record.Secret)) || !bytes.Contains(data, []byte(`"dpapi"`)) {
			t.Fatalf("Windows migration left an unprotected credential: %v", err)
		}
	}
	restored := filepath.Join(t.TempDir(), "legacy")
	if err := c.ExportLegacy(restored); err != nil {
		t.Fatal(err)
	}
	if err := c.ExportLegacy(restored); err == nil {
		t.Fatal("rollback overwrote an existing directory")
	}
	verifyFile(t, filepath.Join(restored, resourcesFile), resource)
	data, err := os.ReadFile(filepath.Join(restored, "credential.json"))
	var previousFormat credstore.Record
	if err != nil || json.Unmarshal(data, &previousFormat) != nil || previousFormat != record {
		t.Fatalf("legacy-format export is unreadable: %v", err)
	}
	if _, err := p.Store.Load(); err != nil {
		t.Fatalf("export changed the current installation: %v", err)
	}
	sharedPath := filepath.Join(root, resourcesFile)
	second, err := c.Create("Uses legacy Resources", Settings{Resources: sharedPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Store.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted legacy credential is still on disk: %v", err)
	}
	reopened, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if profiles, err := reopened.List(); err != nil || len(profiles) != 1 || profiles[0].ID != second.ID {
		t.Fatalf("expected only the surviving profile after removal: %v", err)
	}
	survivor, err := reopened.Resolve(second.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	path, err := survivor.ResourcePath()
	if err != nil || path != sharedPath {
		t.Fatalf("reopened profile did not retain the shared Resource path: %v", err)
	}
	verifyFile(t, path, resource)
}

func TestClearCredentialPreservesMigratedProfile(t *testing.T) {
	root := t.TempDir()
	legacy, err := json.Marshal(fixtureCredential("node_legacy"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "credential.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	c := Catalog{Dir: root}
	migrated, err := c.Resolve("", false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := c.Create("Other", Settings{})
	if err != nil {
		t.Fatal(err)
	}
	otherCredential := fixtureCredential("node_other")
	if err := other.Store.Save(otherCredential); err != nil {
		t.Fatal(err)
	}

	if err := c.ClearCredential(migrated.ID); err != nil {
		t.Fatal(err)
	}
	reopened, err := c.Resolve(migrated.ID, false)
	if err != nil || reopened.ID != migrated.ID || !reopened.Migrated {
		t.Fatalf("reset lost the migrated profile: %v", err)
	}
	if _, err := reopened.Store.Load(); !errors.Is(err, credstore.ErrNotFound) {
		t.Fatalf("expected no credential after reset: %v", err)
	}
	if record, err := other.Store.Load(); err != nil || record != otherCredential {
		t.Fatalf("reset changed the other profile's credential: %v", err)
	}
}

func fixtureCredential(node string) credstore.Record {
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	return credstore.Record{
		NodeID: node, CredentialID: "credential_fixture",
		Secret: "dc_fixture_for_local_test", IssuedAt: now, ExpiresAt: now.Add(time.Hour),
	}
}

func verifyFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("unexpected data at %s: %v", filepath.Base(path), err)
	}
}
