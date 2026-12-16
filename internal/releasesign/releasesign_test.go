package releasesign

import (
	"crypto/ed25519"
	"strings"
	"testing"
)

func TestGenerateParseSignVerify(t *testing.T) {
	pub, priv, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if PublicKeyString(priv) != Encode(pub) {
		t.Fatal("derived public key does not match generated public key")
	}
	data := []byte("checksum line\n")
	sig := Sign(priv, data)
	if !Verify(pub, data, sig) {
		t.Fatal("generated signature did not verify")
	}
	if Verify(pub, []byte("tampered"), sig) {
		t.Fatal("signature verified for different data")
	}
	for _, encoded := range []string{Encode(priv.Seed()), Encode(priv)} {
		parsed, err := ParsePrivateKey(encoded)
		if err != nil {
			t.Fatalf("parse private key: %v", err)
		}
		if !Verify(pub, data, Sign(parsed, data)) {
			t.Fatal("parsed key did not reproduce signature")
		}
	}
	if _, err := ParsePrivateKey("not base64"); err == nil {
		t.Fatal("invalid base64 accepted")
	}
	if _, err := ParsePrivateKey(Encode([]byte("too short"))); err == nil || !strings.Contains(err.Error(), "长度") {
		t.Fatalf("short key error = %v", err)
	}
	if _, err := ParsePrivateKey(Encode(make([]byte, ed25519.PrivateKeySize+1))); err == nil {
		t.Fatal("wrong-size key accepted")
	}
}
