package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const skillVersionKeep = 10

var skillVersionMu sync.Mutex

type skillVersionMeta struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Reason    string    `json:"reason"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
}

func (s *Server) skillVersionsRoot() string {
	return filepath.Join(s.dataDir, "skill-versions")
}

func validSkillVersionID(id string) bool {
	if id == "" || len(id) > 64 || strings.ContainsAny(id, `/\\`) || strings.Contains(id, "..") {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && r != '.' && r != '-' && r != 'T' && r != 'Z' {
			return false
		}
	}
	return true
}

// snapshotSkillVersion stores the current directory before a mutating API
// operation. Snapshots live outside skillDir and are bounded per skill.
func (s *Server) snapshotSkillVersion(name, reason string) (*skillVersionMeta, error) {
	if !validSkillName(name) {
		return nil, fmt.Errorf("invalid skill name")
	}
	src := filepath.Join(s.skillDir, name)
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		if err == nil {
			err = fmt.Errorf("skill is not a directory")
		}
		return nil, err
	}
	skillVersionMu.Lock()
	defer skillVersionMu.Unlock()
	root := filepath.Join(s.skillVersionsRoot(), name)
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	id := now.Format("20060102T150405.000000000Z")
	dst := filepath.Join(root, id)
	if _, err := os.Stat(dst); err == nil {
		id = now.Format("20060102T150405.000000000Z") + fmt.Sprintf("-%d", now.Nanosecond()%1000)
		dst = filepath.Join(root, id)
	}
	tmp := filepath.Join(root, ".tmp-"+id)
	_ = os.RemoveAll(tmp)
	if err := copySkillTree(src, tmp, true); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	meta := &skillVersionMeta{ID: id, CreatedAt: now, Reason: reason}
	meta.Files, meta.Bytes, _ = skillTreeStats(tmp)
	mb, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, "meta.json"), mb, 0o640); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	s.pruneSkillVersions(name)
	return meta, nil
}

func (s *Server) pruneSkillVersions(name string) {
	root := filepath.Join(s.skillVersionsRoot(), name)
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var ids []string
	for _, e := range ents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	for i := skillVersionKeep; i < len(ids); i++ {
		_ = os.RemoveAll(filepath.Join(root, ids[i]))
	}
}

func (s *Server) listSkillVersions(name string) ([]skillVersionMeta, error) {
	root := filepath.Join(s.skillVersionsRoot(), name)
	ents, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return []skillVersionMeta{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]skillVersionMeta, 0, len(ents))
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || !validSkillVersionID(e.Name()) {
			continue
		}
		m := skillVersionMeta{ID: e.Name()}
		if b, err := os.ReadFile(filepath.Join(root, e.Name(), "meta.json")); err == nil {
			_ = json.Unmarshal(b, &m)
			m.ID = e.Name()
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (s *Server) restoreSkillVersion(name, id string) error {
	if !validSkillName(name) || !validSkillVersionID(id) {
		return fmt.Errorf("invalid skill version")
	}
	skillVersionMu.Lock()
	defer skillVersionMu.Unlock()
	src := filepath.Join(s.skillVersionsRoot(), name, id)
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		return fmt.Errorf("skill version not found")
	}
	active := filepath.Join(s.skillDir, name)
	// Give the current contents their own rollback point, unless they are absent.
	tmp := filepath.Join(s.skillDir, ".restore-"+name+"-"+id)
	_ = os.RemoveAll(tmp)
	if err := copySkillTree(src, tmp, false); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	// meta.json is version metadata, not part of the active skill tree.
	_ = os.Remove(filepath.Join(tmp, "meta.json"))
	if err := os.RemoveAll(active); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, active); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return nil
}

// copySkillTree recursively copies directories/files/symlinks. includeMeta is
// false when restoring into the live skillDir.
func copySkillTree(src, dst string, includeMeta bool) error {
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		if rel == "meta.json" && !includeMeta {
			return nil
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.Type()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case d.Type().IsRegular():
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, in)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		default:
			return nil
		}
	})
	return err
}

func skillTreeStats(root string) (int, int64, error) {
	files := 0
	var bytes int64
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.Name() != "meta.json" {
			files++
			bytes += info.Size()
		}
		return nil
	})
	return files, bytes, err
}

func (s *Server) listSkillVersionsHTTP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	vs, err := s.listSkillVersions(name)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"versions": vs})
}

func (s *Server) restoreSkillVersionHTTP(w http.ResponseWriter, r *http.Request) {
	name, id := r.PathValue("name"), r.PathValue("id")
	if !validSkillName(name) || !validSkillVersionID(id) {
		writeErr(w, 400, "invalid skill version")
		return
	}
	if _, err := s.snapshotSkillVersion(name, "before restore "+id); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := s.restoreSkillVersion(name, id); err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "restored": id})
}
