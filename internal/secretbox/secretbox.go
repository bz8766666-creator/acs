// Package secretbox provides the application-level key used to encrypt
// credential-like values at rest (LLM API keys, notification channel configs,
// MCP server env, sensitive settings) and backup streams.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	stringPrefix = "enc:v1:"
	jsonEnvelope = "__artex_enc"
)

var (
	keyMu sync.RWMutex
	key   []byte
)

// LoadOrCreateKey reads a 32-byte key from path, generating a new 0600 key if
// the file does not exist. The key file is deliberately separate from backups.
func LoadOrCreateKey(path string) ([]byte, error) {
	if data, err := os.ReadFile(path); err == nil {
		data = []byte(strings.TrimSpace(string(data)))
		if len(data) != 32 {
			return nil, fmt.Errorf("secret key %s must be exactly 32 bytes", path)
		}
		return data, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		return nil, err
	}
	return buf, nil
}

// SetKey installs the process-wide secret key. Passing nil disables encryption
// (useful in unit tests and local tooling).
func SetKey(k []byte) error {
	if k == nil {
		keyMu.Lock()
		key = nil
		keyMu.Unlock()
		return nil
	}
	if len(k) != 32 {
		return fmt.Errorf("secret key must be exactly 32 bytes")
	}
	cp := append([]byte(nil), k...)
	keyMu.Lock()
	key = cp
	keyMu.Unlock()
	return nil
}

func currentKey() []byte {
	keyMu.RLock()
	defer keyMu.RUnlock()
	return key
}

// Enabled reports whether a key has been installed.
func Enabled() bool { return len(currentKey()) == 32 }

func newAEAD(k []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// EncryptString encrypts a non-empty string when a key is installed. Values
// already carrying the prefix are left untouched so migrations are idempotent.
func EncryptString(plain string) (string, error) {
	if plain == "" || strings.HasPrefix(plain, stringPrefix) {
		return plain, nil
	}
	k := currentKey()
	if len(k) == 0 {
		return plain, nil
	}
	aead, err := newAEAD(k)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nil, nonce, []byte(plain), nil)
	return stringPrefix + base64.RawURLEncoding.EncodeToString(append(nonce, sealed...)), nil
}

// DecryptString decrypts a value previously produced by EncryptString. Plain
// legacy values are returned unchanged.
func DecryptString(stored string) (string, error) {
	if !strings.HasPrefix(stored, stringPrefix) {
		return stored, nil
	}
	k := currentKey()
	if len(k) == 0 {
		return "", errors.New("encrypted secret found but secret key is not loaded")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(stored, stringPrefix))
	if err != nil {
		return "", err
	}
	aead, err := newAEAD(k)
	if err != nil {
		return "", err
	}
	if len(raw) < aead.NonceSize() {
		return "", errors.New("encrypted secret is truncated")
	}
	nonce, ciphertext := raw[:aead.NonceSize()], raw[aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// EncryptJSON wraps a JSON document in an encrypted envelope. Empty, invalid
// envelopes and already-encrypted values pass through unchanged.
func EncryptJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || !Enabled() {
		return raw, nil
	}
	if _, ok := decodeEnvelope(raw); ok {
		return raw, nil
	}
	enc, err := EncryptString(string(raw))
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(map[string]string{jsonEnvelope: enc})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DecryptJSON unwraps an encrypted JSON envelope, returning legacy plaintext
// JSON unchanged.
func DecryptJSON(raw json.RawMessage) (json.RawMessage, error) {
	enc, ok := decodeEnvelope(raw)
	if !ok {
		return raw, nil
	}
	plain, err := DecryptString(enc)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(plain), nil
}

func decodeEnvelope(raw json.RawMessage) (string, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj) != 1 {
		return "", false
	}
	v, ok := obj[jsonEnvelope]
	if !ok {
		return "", false
	}
	var enc string
	if err := json.Unmarshal(v, &enc); err != nil || enc == "" {
		return "", false
	}
	return enc, true
}
