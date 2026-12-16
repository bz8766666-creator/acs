// Command release-sign generates the ARTEX update-signing key pair and signs a
// SHA256SUMS file for a release. It is a maintainer tool; it is not shipped in
// the ARTEX release archives.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/Autumn-27/artex/internal/releasesign"
)

func main() {
	generate := flag.Bool("generate", false, "generate a new Ed25519 key pair and print base64 keys")
	keyFile := flag.String("key-file", "", "file containing the base64 private key (or set ARTEX_RELEASE_SIGNING_KEY)")
	in := flag.String("in", "", "checksum file to sign")
	out := flag.String("out", "", "signature output path (default stdout)")
	flag.Parse()

	if *generate {
		pub, priv, err := releasesign.Generate()
		if err != nil {
			log.Fatalf("生成签名密钥失败: %v", err)
		}
		fmt.Fprintln(os.Stderr, "private_key 必须保存在密钥库或 GitHub Actions secret 中，不要提交到仓库。")
		fmt.Printf("public_key=%s\nprivate_key=%s\n", releasesign.Encode(pub), releasesign.Encode(priv.Seed()))
		return
	}
	if *in == "" {
		fmt.Fprintln(os.Stderr, "需要 -in <SHA256SUMS>；使用 -generate 生成密钥对")
		flag.Usage()
		os.Exit(2)
	}
	encoded := strings.TrimSpace(os.Getenv("ARTEX_RELEASE_SIGNING_KEY"))
	if *keyFile != "" {
		raw, err := os.ReadFile(*keyFile)
		if err != nil {
			log.Fatalf("读取签名私钥失败: %v", err)
		}
		encoded = strings.TrimSpace(string(raw))
	}
	if encoded == "" {
		log.Fatal("未提供签名私钥：设置 ARTEX_RELEASE_SIGNING_KEY 或使用 -key-file")
	}
	priv, err := releasesign.ParsePrivateKey(encoded)
	if err != nil {
		log.Fatalf("解析签名私钥失败: %v", err)
	}
	if expect := strings.TrimSpace(os.Getenv("ARTEX_RELEASE_SIGNING_PUBLIC_KEY")); expect != "" {
		if releasesign.PublicKeyString(priv) != expect {
			log.Fatal("签名私钥与 ARTEX_RELEASE_SIGNING_PUBLIC_KEY 不匹配；拒绝生成不能被现有客户端验证的签名")
		}
	}
	data, err := os.ReadFile(*in)
	if err != nil {
		log.Fatalf("读取待签名文件失败: %v", err)
	}
	sig := releasesign.Encode(releasesign.Sign(priv, data))
	if *out == "" {
		fmt.Println(sig)
		return
	}
	if err := os.WriteFile(*out, []byte(sig+"\n"), 0o644); err != nil {
		log.Fatalf("写入签名失败: %v", err)
	}
}
