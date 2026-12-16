package selfupdate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestFetchSumsEnforcesReleaseSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	oldKey := releaseSigningPublicKey
	t.Cleanup(func() { releaseSigningPublicKey = oldKey })
	releaseSigningPublicKey = base64.StdEncoding.EncodeToString(pub)
	if !SignedUpdates() {
		t.Fatal("SignedUpdates false while a key is embedded")
	}
	sums := []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  artex.zip\n")
	validSig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums)) + "\n"

	tests := []struct {
		name     string
		serveSum []byte
		sigBody  string
		withSig  bool
		public   string
		wantErr  string
	}{
		{name: "valid", serveSum: sums, sigBody: validSig, withSig: true},
		{name: "tampered sums", serveSum: []byte("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff  artex.zip\n"), sigBody: validSig, withSig: true, wantErr: "签名验证失败"},
		{name: "missing sig asset", serveSum: sums, withSig: false, wantErr: "SHA256SUMS.sig"},
		{name: "bad signature encoding", serveSum: sums, sigBody: "not-base64\n", withSig: true, wantErr: "内容格式无效"},
		{name: "invalid public key", serveSum: sums, sigBody: validSig, withSig: true, public: "not-a-key", wantErr: "公钥"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			releaseSigningPublicKey = base64.StdEncoding.EncodeToString(pub)
			if tc.public != "" {
				releaseSigningPublicKey = tc.public
			}
			rel := &Release{TagName: "v9.9.9", Assets: []Asset{
				{Name: sumsAsset, URL: "https://github.com/SHA256SUMS"},
			}}
			if tc.withSig {
				rel.Assets = append(rel.Assets, Asset{Name: sumsSigAsset, URL: "https://github.com/SHA256SUMS.sig"})
			}
			client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
				body := []byte(nil)
				status := http.StatusOK
				switch {
				case strings.HasSuffix(r.URL.Path, sumsSigAsset):
					body = []byte(tc.sigBody)
				case strings.HasSuffix(r.URL.Path, sumsAsset):
					body = tc.serveSum
				default:
					status = http.StatusNotFound
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body))}, nil
			})}
			got, err := fetchSums(context.Background(), client, rel)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("fetchSums error = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got["artex.zip"] != strings.Repeat("0123456789abcdef", 4) {
				t.Fatalf("parsed sums = %v", got)
			}
		})
	}
}

func TestFetchSumsLegacyWithoutSigningKey(t *testing.T) {
	oldKey := releaseSigningPublicKey
	t.Cleanup(func() { releaseSigningPublicKey = oldKey })
	releaseSigningPublicKey = ""
	if SignedUpdates() {
		t.Fatal("SignedUpdates true with no key")
	}
	rel := &Release{TagName: "v9.9.9", Assets: []Asset{
		{Name: sumsAsset, URL: "https://github.com/SHA256SUMS"},
	}}
	client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  artex.zip\n"))}, nil
	})}
	if _, err := fetchSums(context.Background(), client, rel); err != nil {
		t.Fatalf("legacy unsigned build should still verify SHA256SUMS: %v", err)
	}
}
