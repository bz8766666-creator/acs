package cairnimport

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const defaultMaxEvidenceBytes int64 = 256 << 20

type evidenceResult struct {
	Status     string // none|ok|missing|unverified
	SourcePath string
	StoredPath string
	SHA256     string
	Size       int64
	Detail     string
	Copied     bool
	Existing   bool
}

type evidenceResolver struct {
	rootAbs  string
	rootRaw  string
	dstDir   string
	dataDir  string
	maxBytes int64
	dryRun   bool
}

func newEvidenceResolver(opts Options) (*evidenceResolver, error) {
	r := &evidenceResolver{dryRun: opts.DryRun}
	maxBytes := opts.MaxEvidenceBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxEvidenceBytes
	}
	r.maxBytes = maxBytes
	if strings.TrimSpace(opts.EvidenceRoot) != "" {
		abs, err := filepath.Abs(opts.EvidenceRoot)
		if err != nil {
			return nil, err
		}
		st, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("evidence root: %w", err)
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("evidence root is not a directory: %s", abs)
		}
		r.rootRaw = abs
		r.rootAbs = abs
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			r.rootAbs = real
		}
	}
	if strings.TrimSpace(opts.EvidenceDir) != "" {
		abs, err := filepath.Abs(opts.EvidenceDir)
		if err != nil {
			return nil, err
		}
		r.dstDir = abs
	}
	if strings.TrimSpace(opts.DataDir) != "" {
		abs, err := filepath.Abs(opts.DataDir)
		if err != nil {
			return nil, err
		}
		r.dataDir = abs
	}
	return r, nil
}

// within reports whether path is root or inside it (after lexical cleaning).
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// candidates lists the legacy locations an evidence_ref may be relative to.
// Old prompts stored paths both relative to the workspace and relative to the
// project folder, so all common roots are tried, but every candidate must stay
// inside the configured evidence root.
func evidenceCandidates(root, pid, ref string) []string {
	if filepath.IsAbs(ref) {
		return []string{filepath.Clean(ref)}
	}
	ref = filepath.Clean(ref)
	dir := filepath.Dir(root)
	grand := filepath.Dir(dir)
	raw := []string{
		filepath.Join(root, "projects", pid, ref),
		filepath.Join(root, ref),
		filepath.Join(root, pid, ref),
		filepath.Join(dir, ref),
		filepath.Join(grand, ref),
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = filepath.Clean(p)
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// resolve locates one evidence reference and, on apply, copies it into the
// content-addressed evidence store. Dry-run hashes the source but writes
// nothing.
func (r *evidenceResolver) resolve(pid, ref string) (evidenceResult, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return evidenceResult{Status: "none"}, nil
	}
	if r.rootAbs == "" {
		return evidenceResult{Status: "unverified", Detail: "evidence root not configured"}, nil
	}
	sawOutside := false
	sawDirectory := false
	var lastErr error
	absRef := filepath.IsAbs(ref)
	for _, cand := range evidenceCandidates(r.rootAbs, pid, ref) {
		if !within(r.rootAbs, cand) {
			// Relative candidates are just alternative roots and may naturally
			// fall outside; only an explicitly absolute outside path is a
			// containment violation.
			if absRef {
				sawOutside = true
			}
			continue
		}
		st, err := os.Stat(cand)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				lastErr = err
			}
			continue
		}
		if !st.Mode().IsRegular() {
			sawDirectory = true
			continue
		}
		real, err := filepath.EvalSymlinks(cand)
		if err != nil {
			lastErr = err
			continue
		}
		if !within(r.rootAbs, real) {
			sawOutside = true
			continue
		}
		if st.Size() > r.maxBytes {
			return evidenceResult{Status: "unverified", SourcePath: cand, Size: st.Size(),
				Detail: fmt.Sprintf("file larger than max evidence size %d bytes", r.maxBytes)}, nil
		}
		return r.storeOrHash(cand, st.Size())
	}
	switch {
	case sawOutside:
		return evidenceResult{Status: "unverified", Detail: "evidence reference resolves outside evidence root"}, nil
	case sawDirectory:
		return evidenceResult{Status: "unverified", Detail: "evidence reference is not a regular file"}, nil
	case lastErr != nil:
		return evidenceResult{Status: "unverified", Detail: lastErr.Error()}, nil
	default:
		return evidenceResult{Status: "missing", Detail: "file not found under evidence root"}, nil
	}
}

func (r *evidenceResolver) storeOrHash(src string, size int64) (evidenceResult, error) {
	res := evidenceResult{SourcePath: src, Size: size}
	if r.dstDir == "" {
		h, n, err := hashFile(src)
		if err != nil {
			return res, err
		}
		res.SHA256, res.Size = h, n
		res.Status = "unverified"
		res.Detail = "evidence copy disabled"
		return res, nil
	}
	if r.dryRun {
		h, n, err := hashFile(src)
		if err != nil {
			return res, err
		}
		res.SHA256, res.Size = h, n
		res.StoredPath = r.storedPathFor(h)
		res.Status = "ok"
		return res, nil
	}
	sha, n, stored, copied, existing, err := r.copyFileToStore(src)
	if err != nil {
		return res, err
	}
	res.SHA256, res.Size, res.StoredPath = sha, n, stored
	res.Copied, res.Existing = copied, existing
	res.Status = "ok"
	return res, nil
}

// copyFileToStore copies src to blobs/<sha[:2]>/<sha> atomically. The hash is
// computed while copying, so one read both verifies and stores the file.
func (r *evidenceResolver) copyFileToStore(src string) (sha string, n int64, stored string, copied, existing bool, err error) {
	f, err := os.Open(src)
	if err != nil {
		return
	}
	defer f.Close()
	staging := filepath.Join(r.dstDir, ".staging")
	if err = os.MkdirAll(staging, 0o750); err != nil {
		return
	}
	tmp, err := os.CreateTemp(staging, "evidence-")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()
	h := sha256.New()
	n, err = io.Copy(io.MultiWriter(tmp, h), f)
	if err != nil {
		return
	}
	if n > r.maxBytes {
		err = fmt.Errorf("evidence file larger than %d bytes", r.maxBytes)
		return
	}
	if err = tmp.Sync(); err != nil {
		return
	}
	if err = tmp.Close(); err != nil {
		return
	}
	if err = os.Chmod(tmpName, 0o640); err != nil {
		return
	}
	sha = hex.EncodeToString(h.Sum(nil))
	dir := filepath.Join(r.dstDir, "blobs", sha[:2])
	if err = os.MkdirAll(dir, 0o750); err != nil {
		return
	}
	final := filepath.Join(dir, sha)
	if _, statErr := os.Stat(final); statErr == nil {
		existing = true
	}
	if err = os.Rename(tmpName, final); err != nil {
		return
	}
	copied = !existing
	stored = r.storedPathFor(sha)
	return
}

func (r *evidenceResolver) storedPathFor(sha string) string {
	full := filepath.Join(r.dstDir, "blobs", sha[:2], sha)
	if r.dataDir != "" && within(r.dataDir, full) {
		if rel, err := filepath.Rel(r.dataDir, full); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return full
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// storeBytes writes an in-memory artifact (Strix run file) the same way as a
// legacy finding evidence file.
func (r *evidenceResolver) storeBytes(data []byte) (sha, stored string, copied, existing bool, err error) {
	if r.dstDir == "" {
		h := sha256.Sum256(data)
		return hex.EncodeToString(h[:]), "", false, false, nil
	}
	if int64(len(data)) > r.maxBytes {
		return "", "", false, false, fmt.Errorf("artifact larger than %d bytes", r.maxBytes)
	}
	h := sha256.Sum256(data)
	sha = hex.EncodeToString(h[:])
	dir := filepath.Join(r.dstDir, "blobs", sha[:2])
	if err = os.MkdirAll(dir, 0o750); err != nil {
		return
	}
	final := filepath.Join(dir, sha)
	if r.dryRun {
		if _, statErr := os.Stat(final); statErr == nil {
			existing = true
			copied = false
		} else {
			copied = true
		}
		return sha, r.storedPathFor(sha), copied, existing, nil
	}
	if _, statErr := os.Stat(final); statErr == nil {
		existing = true
	}
	staging := filepath.Join(r.dstDir, ".staging")
	if err = os.MkdirAll(staging, 0o750); err != nil {
		return
	}
	tmp, err := os.CreateTemp(staging, "artifact-")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err = tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err = os.Chmod(tmpName, 0o640); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err = os.Rename(tmpName, final); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	copied = !existing
	stored = r.storedPathFor(sha)
	return
}

// evidenceText is the human-readable evidence column for an imported finding.
func evidenceText(ref string, r evidenceResult) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || r.Status == "none" {
		return ""
	}
	switch r.Status {
	case "ok":
		if r.StoredPath != "" {
			return fmt.Sprintf("Legacy Cairn evidence: %s\nImported evidence: %s (sha256 %s, %d bytes)",
				ref, r.StoredPath, r.SHA256, r.Size)
		}
		return "Legacy Cairn evidence: " + ref
	case "missing":
		return fmt.Sprintf("Legacy Cairn evidence: %s (file not found during migration)", ref)
	default:
		detail := r.Detail
		if detail == "" {
			detail = "not verified"
		}
		return fmt.Sprintf("Legacy Cairn evidence: %s (not verified: %s)", ref, detail)
	}
}
