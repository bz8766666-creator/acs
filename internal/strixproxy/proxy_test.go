package strixproxy

import (
	"testing"
)

func testProxy(t *testing.T) *Proxy {
	t.Helper()
	p, err := New(Config{Token: "tok", HostJobRoot: t.TempDir(), SandboxNetwork: "strix-sandbox", KaliImage: "cairn/strix-kali@sha256:test"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func baseCreate() map[string]any {
	return map[string]any{
		"Image":  "cairn/strix-kali@sha256:test",
		"Labels": map[string]any{"strix-run-id": "run-abc"},
		"HostConfig": map[string]any{
			"NetworkMode": "strix-sandbox",
			"CapAdd":      []any{"NET_RAW", "NET_ADMIN"},
			"Memory":      float64(1024 * 1024 * 1024),
			"PidsLimit":   float64(256),
			"NanoCpus":    float64(2_000_000_000),
		},
	}
}

func TestProxyRejectsHostEscapePrimitives(t *testing.T) {
	p := testProxy(t)
	if err := p.validateCreate(baseCreate()); err != nil {
		t.Fatalf("baseline rejected: %v", err)
	}
	cases := []struct {
		name string
		edit func(map[string]any)
	}{
		{"wrong image", func(m map[string]any) { m["Image"] = "cairn/strix-kali:latest" }},
		{"root user", func(m map[string]any) { m["User"] = "root" }},
		{"privileged", func(m map[string]any) { m["HostConfig"].(map[string]any)["Privileged"] = true }},
		{"host gateway", func(m map[string]any) {
			m["HostConfig"].(map[string]any)["ExtraHosts"] = []any{"host.docker.internal:host-gateway"}
		}},
		{"host network", func(m map[string]any) { m["HostConfig"].(map[string]any)["NetworkMode"] = "host" }},
		{"sys admin", func(m map[string]any) { m["HostConfig"].(map[string]any)["CapAdd"] = []any{"SYS_ADMIN"} }},
		{"bind escape", func(m map[string]any) { m["HostConfig"].(map[string]any)["Binds"] = []any{"/etc:/workspace:ro"} }},
		{"missing memory", func(m map[string]any) { delete(m["HostConfig"].(map[string]any), "Memory") }},
		{"excessive memory", func(m map[string]any) { m["HostConfig"].(map[string]any)["Memory"] = float64(16 * 1024 * 1024 * 1024) }},
		{"unbounded pids", func(m map[string]any) { delete(m["HostConfig"].(map[string]any), "PidsLimit") }},
		{"unbounded cpus", func(m map[string]any) { delete(m["HostConfig"].(map[string]any), "NanoCpus") }},
	}
	for _, tc := range cases {
		m := baseCreate()
		tc.edit(m)
		if err := p.validateCreate(m); err == nil {
			t.Fatalf("%s: expected rejection", tc.name)
		}
	}
}

func TestProxyRequiresManagedFilter(t *testing.T) {
	if !filtersRequireManaged(`{"label":["strix.runner.managed=true"]}`) {
		t.Fatal("managed filter not recognized")
	}
	if filtersRequireManaged(`{"label":["artex.managed=true"]}`) {
		t.Fatal("unrelated filter accepted")
	}
}
