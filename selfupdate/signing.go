package selfupdate

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// sumsSigAsset is the detached Ed25519 signature over the exact SHA256SUMS bytes.
const sumsSigAsset = "SHA256SUMS.sig"

// releaseSigningPublicKey is set at release build time via
//
//	-ldflags "-X github.com/Autumn-27/artex/selfupdate.releaseSigningPublicKey=<base64>"
//
// It is the base64 of the raw 32-byte Ed25519 public key. Empty means this build
// uses the legacy SHA256SUMS-only path; official builds are expected to embed it.
var releaseSigningPublicKey = ""

// SignedUpdates reports whether this build enforces the release signature.
func SignedUpdates() bool {
	return strings.TrimSpace(releaseSigningPublicKey) != ""
}

func decodeReleasePublicKey() (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(releaseSigningPublicKey))
	if err != nil {
		return nil, fmt.Errorf("更新签名公钥不是有效的 base64: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("更新签名公钥长度应为 %d 字节，实际 %d 字节", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// fetchSumsSignature downloads SHA256SUMS.sig and verifies it against the exact
// bytes of SHA256SUMS. The signature is fetched from the same Release over the
// already allow-listed GitHub HTTPS path; the pinned public key is what prevents
// a release/asset replacement from being trusted.
func fetchSumsSignature(ctx context.Context, c *http.Client, rel *Release, sums []byte) error {
	asset, ok := rel.FindAsset(sumsSigAsset)
	if !ok {
		return fmt.Errorf("该 Release 没有 %s，无法验证更新签名，拒绝升级", sumsSigAsset)
	}
	body, err := get(ctx, c, asset.URL)
	if err != nil {
		return fmt.Errorf("下载 %s: %w", sumsSigAsset, err)
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, 4096))
	if err != nil {
		return fmt.Errorf("读取 %s: %w", sumsSigAsset, err)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("%s 内容格式无效", sumsSigAsset)
	}
	pub, err := decodeReleasePublicKey()
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, sums, sig) {
		return fmt.Errorf("%s 签名验证失败，拒绝升级", sumsSigAsset)
	}
	return nil
}
