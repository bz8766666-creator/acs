package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSkillVersionSnapshotRestore(t *testing.T) {
	root := t.TempDir()
	s := &Server{skillDir: filepath.Join(root, "skills"), dataDir: filepath.Join(root, "data")}
	name := "version-test-skill"
	if err := os.MkdirAll(filepath.Join(s.skillDir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.skillDir, name, "SKILL.md"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.snapshotSkillVersion(name, "before edit"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.skillDir, name, "SKILL.md"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	vs, err := s.listSkillVersions(name)
	if err != nil || len(vs) != 1 {
		t.Fatalf("versions=%v err=%v", vs, err)
	}
	if err := s.restoreSkillVersion(name, vs[0].ID); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(s.skillDir, name, "SKILL.md"))
	if err != nil || string(got) != "one" {
		t.Fatalf("restored=%q err=%v", got, err)
	}
	gotVersions, err := s.listSkillVersions(name)
	if err != nil || len(gotVersions) != 1 {
		t.Fatalf("version history changed unexpectedly: %v %v", gotVersions, err)
	}
}
