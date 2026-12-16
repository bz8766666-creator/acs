// Package builtinskills keeps the built-in skill tree in sync with the ARTEX
// binary. Built-in skills are embedded at build time; startup copies new or
// updated versions into the on-disk skill directory while preserving skills the
// operator has modified.
package builtinskills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/Autumn-27/artex"
)

const stateSchema = 1

// Result lists what one sync did. Slices are sorted by skill name.
type Result struct {
	Version   string   `json:"version"`
	Installed []string `json:"installed,omitempty"`
	Updated   []string `json:"updated,omitempty"`
	UpToDate  []string `json:"up_to_date,omitempty"`
	Preserved []string `json:"preserved,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

type skillState struct {
	Hash    string `json:"hash"`
	Version string `json:"version,omitempty"`
}

type stateFile struct {
	Schema  int                   `json:"schema"`
	Version string                `json:"version,omitempty"`
	Skills  map[string]skillState `json:"skills"`
}

func newState() stateFile {
	return stateFile{Schema: stateSchema, Skills: map[string]skillState{}}
}

// Sync updates skillDir from the skills embedded in the ARTEX binary. statePath
// stores the last installed builtin hashes; it lives outside the skill tree so
// the skill listing API does not expose it.
func Sync(skillDir, statePath, version string) (*Result, error) {
	return syncFS(artex.BuiltinSkills, "skills", skillDir, statePath, version)
}

func syncFS(src fs.FS, base, skillDir, statePath, version string) (*Result, error) {
	if skillDir == "" {
		return nil, errors.New("builtin skills: skill directory is empty")
	}
	if statePath == "" {
		return nil, errors.New("builtin skills: state path is empty")
	}
	entries, err := fs.ReadDir(src, base)
	if err != nil {
		return nil, fmt.Errorf("read embedded skills: %w", err)
	}
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return nil, err
	}
	state, stateWarning, err := loadState(statePath)
	if err != nil {
		return nil, err
	}
	res := &Result{Version: version}
	if stateWarning != "" {
		res.Warnings = append(res.Warnings, stateWarning)
	}
	if state.Skills == nil {
		state.Skills = map[string]skillState{}
	}
	state.Schema = stateSchema
	state.Version = version

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		target := filepath.Join(skillDir, name)
		embeddedHash, err := hashFS(src, path.Join(base, name))
		if err != nil {
			return res, fmt.Errorf("hash embedded skill %s: %w", name, err)
		}
		prev, hadPrev := state.Skills[name]
		info, statErr := os.Stat(target)
		if errors.Is(statErr, os.ErrNotExist) {
			if err := installSkill(src, path.Join(base, name), skillDir, target); err != nil {
				return res, fmt.Errorf("install skill %s: %w", name, err)
			}
			state.Skills[name] = skillState{Hash: embeddedHash, Version: version}
			res.Installed = append(res.Installed, name)
			continue
		}
		if statErr != nil {
			return res, fmt.Errorf("stat skill %s: %w", name, statErr)
		}
		if !info.IsDir() {
			res.Preserved = append(res.Preserved, name)
			res.Warnings = append(res.Warnings, fmt.Sprintf("skill %s exists but is not a directory; left untouched", name))
			state.Skills[name] = skillState{Hash: embeddedHash, Version: version}
			continue
		}
		targetHash, err := HashDir(target)
		if err != nil {
			res.Preserved = append(res.Preserved, name)
			res.Warnings = append(res.Warnings, fmt.Sprintf("skill %s could not be hashed (%v); left untouched", name, err))
			if hadPrev {
				state.Skills[name] = prev
			} else {
				state.Skills[name] = skillState{Hash: embeddedHash, Version: version}
			}
			continue
		}
		switch {
		case targetHash == embeddedHash:
			state.Skills[name] = skillState{Hash: embeddedHash, Version: version}
			res.UpToDate = append(res.UpToDate, name)
		case hadPrev && prev.Hash != "" && targetHash == prev.Hash:
			// The on-disk copy is exactly a previously installed builtin, not a
			// user modification: move it to the version embedded in this binary.
			if err := installSkill(src, path.Join(base, name), skillDir, target); err != nil {
				return res, fmt.Errorf("update skill %s: %w", name, err)
			}
			state.Skills[name] = skillState{Hash: embeddedHash, Version: version}
			res.Updated = append(res.Updated, name)
		default:
			// Unknown previous content (first versioned start after an upgrade) or
			// user modifications: preserve it and record the current builtin hash
			// as the new baseline so future upgrades keep preserving it.
			state.Skills[name] = skillState{Hash: embeddedHash, Version: version}
			res.Preserved = append(res.Preserved, name)
			res.Warnings = append(res.Warnings, fmt.Sprintf("skill %s has user changes or an unknown prior version; preserved (embedded version %s)", name, shortHash(embeddedHash)))
		}
	}
	if err := saveState(statePath, state); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("save builtin skill state: %v", err))
		return res, nil
	}
	return res, nil
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func loadState(path string) (stateFile, string, error) {
	st := newState()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, "", nil
	}
	if err != nil {
		return st, "", err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return newState(), fmt.Sprintf("built-in skill state %s is unreadable; existing skills will be treated as user-modified: %v", path, err), nil
	}
	if st.Skills == nil {
		st.Skills = map[string]skillState{}
	}
	return st, "", nil
}

func saveState(path string, st stateFile) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".builtin-skills-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		// Windows does not replace an existing destination with Rename. The
		// state file is advisory; fall back to remove+rename there, preserving
		// the existing conservative behavior on other platforms.
		if runtime.GOOS == "windows" {
			if removeErr := os.Remove(path); removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
				if retryErr := os.Rename(name, path); retryErr == nil {
					return nil
				}
			}
		}
		return err
	}
	return nil
}

// skipBuiltinPath excludes local dependency/cache artifacts that may exist in a
// developer checkout. They are not part of a built-in skill and must never be
// copied into another machine's skill_dir by the sync.
func skipBuiltinPath(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		switch seg {
		case "node_modules", ".git", "__pycache__", ".pytest_cache", ".venv":
			return true
		}
	}
	base := path.Base(rel)
	return base == ".DS_Store" || base == "Thumbs.db" || strings.HasSuffix(base, ".pyc") || strings.HasSuffix(base, ".pyo")
}

// installSkill materializes an embedded skill into a sibling temp directory and
// swaps it into place. The previous directory is kept as a backup until the
// new one is in place, so a failed update leaves the old skill usable.
func installSkill(src fs.FS, root, parent, target string) error {
	tmp, err := os.MkdirTemp(parent, ".artex-skill-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	err = fs.WalkDir(src, root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := relSlash(root, p)
		if rel == "." {
			return nil
		}
		if skipBuiltinPath(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		dest := filepath.Join(tmp, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(dest, 0o755)
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o644)
	})
	if err != nil {
		return err
	}
	if _, err := os.Stat(target); err == nil {
		backup := fmt.Sprintf("%s.artex-old-%d", target, time.Now().UnixNano())
		if err := os.Rename(target, backup); err != nil {
			return err
		}
		if err := os.Rename(tmp, target); err != nil {
			_ = os.Rename(backup, target)
			return err
		}
		_ = os.RemoveAll(backup)
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(tmp, target)
}

// HashDir returns a deterministic content hash of a skill directory. It covers
// relative paths and file contents; directories and empty directories are not
// part of the hash.
func HashDir(dir string) (string, error) {
	type item struct {
		rel  string
		line string
	}
	var items []item
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			items = append(items, item{rel: rel, line: rel + "\x00link\x00" + target})
		case d.Type().IsRegular():
			h, err := hashFile(p)
			if err != nil {
				return err
			}
			items = append(items, item{rel: rel, line: rel + "\x00file\x00" + h})
		default:
			items = append(items, item{rel: rel, line: rel + "\x00type\x00" + d.Type().String()})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].rel < items[j].rel })
	h := sha256.New()
	for _, it := range items {
		_, _ = io.WriteString(h, it.line)
		_, _ = io.WriteString(h, "\n")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func relSlash(root, p string) string {
	if p == root {
		return "."
	}
	prefix := root + "/"
	if strings.HasPrefix(p, prefix) {
		return p[len(prefix):]
	}
	return p
}

func hashFS(src fs.FS, root string) (string, error) {
	type item struct {
		rel  string
		line string
	}
	var items []item
	err := fs.WalkDir(src, root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := relSlash(root, p)
		if d.IsDir() {
			if skipBuiltinPath(rel) {
				return fs.SkipDir
			}
			return nil
		}
		if skipBuiltinPath(rel) {
			return nil
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		items = append(items, item{rel: rel, line: rel + "\x00file\x00" + hex.EncodeToString(sum[:])})
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].rel < items[j].rel })
	h := sha256.New()
	for _, it := range items {
		_, _ = io.WriteString(h, it.line)
		_, _ = io.WriteString(h, "\n")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
