package clauderunner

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

// Job is one runner-owned Claude CLI invocation. The directory name is the
// run_id; it owns workspace/, artifacts/ and home/ (CLI configuration) separately.
type Job struct {
	RunID       string     `json:"run_id"`
	TaskID      string     `json:"task_id,omitempty"`
	AgentKey    string     `json:"agent_key,omitempty"`
	ProfileName string     `json:"profile_name,omitempty"`
	Model       string     `json:"model,omitempty"`
	SessionID   string     `json:"session_id,omitempty"`
	Resume      string     `json:"resume,omitempty"`
	Status      string     `json:"status"`
	ExitCode    int        `json:"exit_code,omitempty"`
	Error       string     `json:"error,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
}

type JobStore struct {
	root string
	mu   sync.Mutex
}

func NewJobStore(root string) (*JobStore, error) {
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) || root == "/" {
		return nil, fmt.Errorf("claude runner job root must be an absolute non-root path (got %q)", root)
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, err
	}
	return &JobStore{root: root}, nil
}

func (s *JobStore) Root() string { return s.root }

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

func (s *JobStore) Dir(runID string) (string, error) { return s.jobDir(runID) }

func (s *JobStore) Create(job *Job) (*Job, error) {
	if job == nil {
		job = &Job{}
	}
	if job.RunID == "" {
		job.RunID = newRunID()
	}
	dir, err := s.jobDir(job.RunID)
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

func (s *JobStore) UpdateStatus(runID, status, errMsg string) error {
	job, err := s.Get(runID)
	if err != nil {
		return err
	}
	job.Status, job.Error, job.UpdatedAt = status, errMsg, time.Now().UTC()
	dir, err := s.jobDir(runID)
	if err != nil {
		return err
	}
	return writeJob(filepath.Join(dir, "job.json"), job)
}

func (s *JobStore) MarkFinished(runID, status, errMsg string, exitCode int) error {
	job, err := s.Get(runID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	job.Status, job.Error, job.ExitCode, job.UpdatedAt, job.FinishedAt = status, errMsg, exitCode, now, &now
	dir, err := s.jobDir(runID)
	if err != nil {
		return err
	}
	return writeJob(filepath.Join(dir, "job.json"), job)
}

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
		if info, err := os.Stat(filepath.Join(dir, "active")); err == nil && now.Sub(info.ModTime()) < ttl {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		job, jerr := s.Get(e.Name())
		if jerr == nil && now.Sub(job.UpdatedAt) < ttl {
			continue
		}
		if jerr != nil && now.Sub(info.ModTime()) < ttl {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			continue
		}
		removed++
	}
	return removed, nil
}
