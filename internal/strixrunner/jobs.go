package strixrunner

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Job is the runner-owned metadata for one Strix run. The directory name is the
// stable run_id exported to the caller; STRIX_RUN_ID and the container label
// strix.run-id both use that same value.
type Job struct {
	ID         string            `json:"id"`
	TaskID     string            `json:"task_id,omitempty"`
	IntentID   string            `json:"intent_id,omitempty"`
	AgentKey   string            `json:"agent_key,omitempty"`
	Targets    []string          `json:"targets,omitempty"`
	Mode       string            `json:"scan_mode,omitempty"`
	Status     string            `json:"status"`
	CreatedAt  time.Time         `json:"created_at"`
	UpdatedAt  time.Time         `json:"updated_at"`
	FinishedAt *time.Time        `json:"finished_at,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// JobStore owns a private, flat directory per run. It is intentionally not
// backed by global "latest run" pointers: every operation addresses one run_id.
type JobStore struct {
	root string
	mu   sync.Mutex
}

func NewJobStore(root string) (*JobStore, error) {
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) || root == "/" {
		return nil, fmt.Errorf("strix runner job root must be an absolute non-root path (got %q)", root)
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, err
	}
	return &JobStore{root: root}, nil
}

func (s *JobStore) Root() string { return s.root }

// Active reports whether the job directory currently carries a live-process
// marker. T3.2's scanner creates/removes it around the Strix child process.
func (s *JobStore) Active(runID string) bool {
	dir, err := s.jobDir(runID)
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "active"))
	return err == nil
}

// ActiveFresh trusts an active marker only while it is periodically refreshed
// by a live scanner. A crash can leave the marker behind; without this check a
// dead run would pin its containers forever.
func (s *JobStore) ActiveFresh(runID string, now time.Time, ttl time.Duration) bool {
	dir, err := s.jobDir(runID)
	if err != nil {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "active"))
	if err != nil {
		return false
	}
	return ttl <= 0 || now.Sub(info.ModTime()) < ttl
}

func validRunID(id string) bool {
	if id == "" || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func newRunID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("run-%d", time.Now().UnixNano())
	}
	return "run-" + hex.EncodeToString(b[:])
}

func (s *JobStore) Dir(runID string) (string, error) { return s.jobDir(runID) }

func (s *JobStore) UpdateStatus(runID, status, errMsg string) error {
	job, err := s.Get(runID)
	if err != nil {
		return err
	}
	job.Status = status
	job.Error = errMsg
	job.UpdatedAt = time.Now().UTC()
	dir, err := s.jobDir(runID)
	if err != nil {
		return err
	}
	return writeJob(filepath.Join(dir, "job.json"), job)
}

func (s *JobStore) MarkFinished(runID, status, errMsg string) error {
	job, err := s.Get(runID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	job.Status = status
	job.Error = errMsg
	job.UpdatedAt = now
	job.FinishedAt = &now
	dir, err := s.jobDir(runID)
	if err != nil {
		return err
	}
	return writeJob(filepath.Join(dir, "job.json"), job)
}

func (s *JobStore) jobDir(runID string) (string, error) {
	if !validRunID(runID) {
		return "", fmt.Errorf("invalid run_id")
	}
	dir := filepath.Join(s.root, runID)
	if filepath.Dir(dir) != s.root {
		return "", fmt.Errorf("run_id escapes job root")
	}
	return dir, nil
}

func (s *JobStore) Create(job *Job) (*Job, error) {
	if job == nil {
		job = &Job{}
	}
	if job.ID == "" {
		job.ID = newRunID()
	}
	dir, err := s.jobDir(job.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if job.Status == "" {
		job.Status = "queued"
	}
	job.CreatedAt, job.UpdatedAt = now, now
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	if err := writeJob(filepath.Join(dir, "job.json"), job); err != nil {
		return nil, err
	}
	return job, nil
}

func writeJob(path string, job *Job) error {
	data, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *JobStore) Get(runID string) (*Job, error) {
	dir, err := s.jobDir(runID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "job.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("run %s not found", runID)
		}
		return nil, err
	}
	var job Job
	if err := json.Unmarshal(data, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

func (s *JobStore) List() ([]*Job, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	out := make([]*Job, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || !validRunID(e.Name()) {
			continue
		}
		job, err := s.Get(e.Name())
		if err != nil {
			continue
		}
		out = append(out, job)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// CleanupOrphans removes only runner-owned, terminal-or-abandoned job dirs. A
// run directory with status=running or a live `active` marker is never removed
// by the periodic reaper; T3.2's scanner owns the active marker and container
// ownership labels.
func (s *JobStore) CleanupOrphans(now time.Time, ttl time.Duration) (int, error) {
	if ttl <= 0 {
		return 0, nil
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if !e.IsDir() || !validRunID(e.Name()) {
			continue
		}
		dir := filepath.Join(s.root, e.Name())
		if info, err := os.Stat(filepath.Join(dir, "active")); err == nil {
			// T3.2's scanner refreshes the marker; a stale marker from a
			// crashed process is reclaimable like an abandoned job.
			if ttl <= 0 || now.Sub(info.ModTime()) < ttl {
				continue
			}
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		old := now.Sub(info.ModTime())
		if job, err := s.Get(e.Name()); err == nil {
			if job.Status == "running" || job.Status == "queued" {
				// A job that never got a live active marker can still be
				// abandoned after a crash/restart; use its own timestamps.
				if job.UpdatedAt.After(now) {
					continue
				}
				if now.Sub(job.CreatedAt) < ttl {
					continue
				}
			} else if now.Sub(job.UpdatedAt) < ttl {
				continue
			}
		} else if old < ttl {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			continue
		}
		removed++
	}
	return removed, nil
}

// Cancel records a runner-owned cancellation request. T3.2's scanner observes
// the marker and cancels the Strix process/containers; cancellation never
// removes the job directory or evidence.
func (s *JobStore) Cancel(runID string) (*Job, error) {
	dir, err := s.jobDir(runID)
	if err != nil {
		return nil, err
	}
	job, err := s.Get(runID)
	if err != nil {
		return nil, err
	}
	switch job.Status {
	case "done", "failed", "cancelled":
		return job, nil
	}
	job.Status = "cancelling"
	job.UpdatedAt = time.Now().UTC()
	if err := writeJob(filepath.Join(dir, "job.json"), job); err != nil {
		return nil, err
	}
	_ = os.WriteFile(filepath.Join(dir, "cancel"), []byte("1\n"), 0o600)
	return job, nil
}
