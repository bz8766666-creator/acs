package secretbox

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func withTestKey(t *testing.T) {
	t.Helper()
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	if err := SetKey(k); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetKey(nil) })
}

func TestStringRoundTripAndLegacyPassThrough(t *testing.T) {
	withTestKey(t)
	enc, err := EncryptString("sk-test-secret")
	if err != nil || enc == "sk-test-secret" {
		t.Fatalf("encrypt failed: %q %v", enc, err)
	}
	plain, err := DecryptString(enc)
	if err != nil || plain != "sk-test-secret" {
		t.Fatalf("decrypt = %q, %v", plain, err)
	}
	if got, err := DecryptString("legacy-plaintext"); err != nil || got != "legacy-plaintext" {
		t.Fatalf("legacy pass-through = %q, %v", got, err)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	withTestKey(t)
	raw := []byte(`{"webhook":"https://example.test","secret":"s3cret"}`)
	enc, err := EncryptJSON(raw)
	if err != nil || bytes.Equal(enc, raw) {
		t.Fatalf("encrypt json failed: %s %v", enc, err)
	}
	dec, err := DecryptJSON(enc)
	if err != nil || !bytes.Equal(dec, raw) {
		t.Fatalf("decrypt json = %s, %v", dec, err)
	}
}

func TestBackupStreamRoundTrip(t *testing.T) {
	withTestKey(t)
	var cipher bytes.Buffer
	w, err := NewBackupEncryptWriter(&cipher)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("0123456789abcdef"), 20000)
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(cipher.Bytes(), payload) {
		t.Fatal("backup was not encrypted")
	}
	r, err := OpenBackupStream(bytes.NewReader(cipher.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("round trip mismatch: got %d bytes want %d", len(got), len(payload))
	}
}

func TestBackupStreamLegacyPlaintext(t *testing.T) {
	withTestKey(t)
	plain := []byte("legacy-unencrypted-backup")
	r, err := OpenBackupStream(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("legacy = %q, %v", got, err)
	}
}

func TestLoadOrCreateKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "secrets.key")
	k, err := LoadOrCreateKey(path)
	if err != nil || len(k) != 32 {
		t.Fatalf("key = %d bytes, %v", len(k), err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key perms = %o, want 600", info.Mode().Perm())
	}
	again, err := LoadOrCreateKey(path)
	if err != nil || !bytes.Equal(k, again) {
		t.Fatal("key was not stable")
	}
}

func TestLoadKeyPreservesBinaryWhitespace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "secrets.key")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	key := append([]byte{' '}, bytes.Repeat([]byte{'a'}, 30)...)
	key = append(key, '\n')
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("load key with binary whitespace bytes: %v", err)
	}
	if !bytes.Equal(got, key) {
		t.Fatalf("key bytes changed on read: %q", got)
	}
}
