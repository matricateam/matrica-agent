package credstore

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os/exec"
	"time"
)

const keyringProtection = "secret-service"

func protect(data []byte, previous *protectedRecord) (protectedRecord, error) {
	var record protectedRecord
	var key []byte
	if previous != nil && previous.Protection == keyringProtection {
		record.Reference = previous.Reference
		var err error
		key, err = lookupKey(record.Reference)
		if err != nil {
			return record, err
		}
	} else {
		if !secretServiceAvailable() {
			return record, nil
		}
		id := make([]byte, 16)
		key = make([]byte, 32)
		if _, err := rand.Read(id); err != nil {
			return record, err
		}
		if _, err := rand.Read(key); err != nil {
			return record, err
		}
		record.Reference = hex.EncodeToString(id)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "secret-tool", "store", "--label=Matrica Agent", "application", "matrica-agent", "reference", record.Reference)
		cmd.Stdin = bytes.NewReader([]byte(hex.EncodeToString(key)))
		if err := cmd.Run(); err != nil {
			return protectedRecord{}, errProtection
		}
	}
	defer clear(key)
	aead, err := keyCipher(key)
	if err != nil {
		return record, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return record, err
	}
	record.Protection = keyringProtection
	record.Data = aead.Seal(nonce, nonce, data, []byte(record.Reference))
	return record, nil
}

func unprotect(record protectedRecord) ([]byte, error) {
	if record.Protection != keyringProtection {
		return nil, errProtection
	}
	key, err := lookupKey(record.Reference)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	aead, err := keyCipher(key)
	if err != nil || len(record.Data) < aead.NonceSize() {
		return nil, errProtection
	}
	nonce, data := record.Data[:aead.NonceSize()], record.Data[aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, data, []byte(record.Reference))
	if err != nil {
		return nil, errProtection
	}
	return plain, nil
}

func secretServiceAvailable() bool {
	if _, err := exec.LookPath("secret-tool"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, method := range []string{"ListNames", "ListActivatableNames"} {
		out, err := exec.CommandContext(ctx, "dbus-send", "--session", "--print-reply", "--dest=org.freedesktop.DBus",
			"/org/freedesktop/DBus", "org.freedesktop.DBus."+method).Output()
		if err == nil && bytes.Contains(out, []byte(`"org.freedesktop.secrets"`)) {
			return true
		}
	}
	return false
}

func lookupKey(reference string) ([]byte, error) {
	if !validKeyReference(reference) {
		return nil, errProtection
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "secret-tool", "lookup", "application", "matrica-agent", "reference", reference).Output()
	defer clear(out)
	if err != nil {
		return nil, errProtection
	}
	encoded := bytes.TrimSpace(out)
	key := make([]byte, hex.DecodedLen(len(encoded)))
	if n, err := hex.Decode(key, encoded); err != nil || n != 32 {
		clear(key)
		return nil, errProtection
	}
	return key, nil
}

func validKeyReference(reference string) bool {
	id, err := hex.DecodeString(reference)
	return err == nil && len(id) == 16 && hex.EncodeToString(id) == reference
}

func keyCipher(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errProtection
	}
	return cipher.NewGCM(block)
}

func forgetProtection(record protectedRecord) error {
	if record.Protection != keyringProtection {
		return nil
	}
	if !validKeyReference(record.Reference) {
		return errProtection
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "secret-tool", "clear", "application", "matrica-agent", "reference", record.Reference)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	// An empty result with exit 1 also occurs when an earlier cleanup
	// already removed the item. Service and unlock errors emit diagnostics.
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1 && len(out) == 0) {
		return errProtection
	}
	return nil
}
