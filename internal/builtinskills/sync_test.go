package builtinskills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/fstest"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mapFS(files map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, data := range files {
		out[name] = &fstest.MapFile{Data: []byte(data)}
	}
	return out
}

func TestSyncInstallsUpdatesAndPreservesUserChanges(t *testing.T) {
	root := t.TempDir()
	skillDir := filepath.Join(root, "skills")
	statePath := filepath.Join(root, "state", "builtin-skills.json")
	v1 := mapFS(map[string]string{
		"skills/alpha/SKILL.md":                  "alpha v1",
		"skills/alpha/scripts/run.py":            "print('v1')",
		"skills/alpha/node_modules/pkg/index.js": "must not be installed",
		"skills/alpha/__pycache__/run.pyc":       "must not be installed",
		"skills/alpha/.DS_Store":                 "must not be installed",
		"skills/beta/SKILL.md":                   "beta v1",
	})
	res, err := syncFS(v1, "skills", skillDir, statePath, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Installed, []string{"alpha", "beta"}) {
		t.Fatalf("installed = %v", res.Installed)
	}
	if got, _ := os.ReadFile(filepath.Join(skillDir, "alpha", "SKILL.md")); string(got) != "alpha v1" {
		t.Fatalf("alpha content = %q", got)
	}
	for _, ignored := range []string{"node_modules/pkg/index.js", "__pycache__/run.pyc", ".DS_Store"} {
		if _, err := os.Stat(filepath.Join(skillDir, "alpha", ignored)); !os.IsNotExist(err) {
			t.Fatalf("generated artifact %s was installed", ignored)
		}
	}
	if _, err := os.Stat(filepath.Join(skillDir, "custom-user")); !os.IsNotExist(err) {
		t.Fatalf("user skill should not be touched: %v", err)
	}

	res, err = syncFS(v1, "skills", skillDir, statePath, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.UpToDate) != 2 || len(res.Installed) != 0 || len(res.Updated) != 0 {
		t.Fatalf("second sync = %+v", res)
	}

	// User edits beta; a newer binary must not overwrite it. alpha has no user
	// edits and is exactly the previously installed builtin, so it updates.
	writeFile(t, filepath.Join(skillDir, "beta", "SKILL.md"), "beta user edit")
	v2 := mapFS(map[string]string{
		"skills/alpha/SKILL.md":       "alpha v2",
		"skills/alpha/scripts/run.py": "print('v2')",
		"skills/beta/SKILL.md":        "beta v2",
	})
	res, err = syncFS(v2, "skills", skillDir, statePath, "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Updated, []string{"alpha"}) || !reflect.DeepEqual(res.Preserved, []string{"beta"}) {
		t.Fatalf("upgrade result = %+v", res)
	}
	if got, _ := os.ReadFile(filepath.Join(skillDir, "alpha", "SKILL.md")); string(got) != "alpha v2" {
		t.Fatalf("alpha after upgrade = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(skillDir, "beta", "SKILL.md")); string(got) != "beta user edit" {
		t.Fatalf("beta user edit was lost: %q", got)
	}

	// A missing builtin is restored on the next start.
	if err := os.RemoveAll(filepath.Join(skillDir, "alpha")); err != nil {
		t.Fatal(err)
	}
	res, err = syncFS(v2, "skills", skillDir, statePath, "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Installed, []string{"alpha"}) || !reflect.DeepEqual(res.Preserved, []string{"beta"}) {
		t.Fatalf("reinstall result = %+v", res)
	}

	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var st stateFile
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.Schema != stateSchema || st.Version != "1.1.0" || len(st.Skills) != 2 {
		t.Fatalf("state = %+v", st)
	}
}

func TestSyncRejectsUnsupportedSourceAndMissingStatePath(t *testing.T) {
	if _, err := syncFS(nil, "skills", t.TempDir(), "", "v"); err == nil {
		t.Fatal("empty state path should fail")
	}
	if _, err := Sync(t.TempDir(), "", "v"); err == nil {
		t.Fatal("empty state path should fail")
	}
}

func TestHashDirDetectsContentAndPathChanges(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "SKILL.md"), "body")
	writeFile(t, filepath.Join(dir, "scripts", "a.py"), "print(1)")
	first, err := HashDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := HashDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatal("hash is not deterministic")
	}
	writeFile(t, filepath.Join(dir, "scripts", "a.py"), "print(2)")
	changed, err := HashDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if changed == first {
		t.Fatal("hash ignored file content change")
	}
	writeFile(t, filepath.Join(dir, "extra.md"), "extra")
	extra, err := HashDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if extra == changed {
		t.Fatal("hash ignored added file")
	}
}

func TestSyncRealEmbeddedSkills(t *testing.T) {
	root := t.TempDir()
	res, err := Sync(filepath.Join(root, "skills"), filepath.Join(root, "state.json"), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Installed) == 0 {
		t.Fatal("expected the binary to embed built-in skills")
	}
	found := false
	for _, name := range res.Installed {
		if name == "api-recon" {
			found = true
		}
	}
	if !found {
		t.Fatalf("api-recon not installed: %v", res.Installed)
	}
	if _, err := os.Stat(filepath.Join(root, "skills", "api-recon", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}
