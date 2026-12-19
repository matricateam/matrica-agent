package credstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSecretServiceEnvelopeWithoutPlaintextFallback(t *testing.T) {
	bin := t.TempDir()
	key := filepath.Join(t.TempDir(), "fixture-key")
	t.Setenv("MATRICA_TEST_KEY", key)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(bin, "dbus-send"), []byte("#!/bin/sh\nprintf '%s\\n' 'string \"org.freedesktop.secrets\"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
set -eu
case "$1" in
store)
	umask 077
	cat > "$MATRICA_TEST_KEY"
	;;
lookup)
	cat "$MATRICA_TEST_KEY"
	;;
clear)
	rm -f "$MATRICA_TEST_KEY"
	;;
*)
	exit 1
	;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "secret-tool"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s := Store{Dir: t.TempDir()}
	first := record("node", "credential", "secret_fixture")
	if err := s.Save(first); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.Path())
	if err != nil || bytes.Contains(raw, []byte(first.Secret)) || !bytes.Contains(raw, []byte(`"secret-service"`)) {
		t.Fatalf("credential was not protected by a keyring envelope: %v", err)
	}
	second := record("node", "rotated", "rotated_fixture")
	if err := s.SaveRecovered(first.NodeID, second); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Load(); err != nil || got != second {
		t.Fatalf("the rotated credential could not be read: %v", err)
	}
	if err := os.Rename(key, key+".offline"); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(second); !errors.Is(err, errProtection) {
		t.Fatalf("missing keyring key did not fail closed: %v", err)
	}
	if err := os.Rename(key+".offline", key); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleting the credential retained its keyring key: %v", err)
	}
}
