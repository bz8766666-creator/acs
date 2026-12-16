// Package releasesign handles the Ed25519 key format used for ARTEX release
// checksum signatures. Keys are raw base64 values: 32-byte public keys and
// either a 32-byte seed or a 64-byte private key.
package releasesign

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
)

// Encode returns the standard base64 form used in release config and artifacts.
func Encode(b []byte) string {
	return base64.StdEncoding.EncodeToString(b)
}

// Decode parses the standard base64 key/signature form.
func Decode(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(strings.TrimSpace(s))
}

// Generate creates a new Ed25519 key pair.
func Generate() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	return ed25519.GenerateKey(rand.Reader)
}

// ParsePrivateKey accepts the base64 of an Ed25519 seed (32 bytes) or private
// key (64 bytes).
func ParsePrivateKey(encoded string) (ed25519.PrivateKey, error) {
	raw, err := Decode(encoded)
	if err != nil {
		return nil, fmt.Errorf("签名私钥不是有效的 base64: %w", err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	default:
		return nil, fmt.Errorf("签名私钥长度应为 %d 或 %d 字节，实际 %d 字节", ed25519.SeedSize, ed25519.PrivateKeySize, len(raw))
	}
}

// PublicKeyString derives the base64 public key for a private key.
func PublicKeyString(priv ed25519.PrivateKey) string {
	return Encode(priv.Public().(ed25519.PublicKey))
}

// Sign returns the detached signature for data.
func Sign(priv ed25519.PrivateKey, data []byte) []byte {
	return ed25519.Sign(priv, data)
}

// Verify checks a detached signature.
func Verify(pub ed25519.PublicKey, data, sig []byte) bool {
	return ed25519.Verify(pub, data, sig)
}
