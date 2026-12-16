package strixrunner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type dockerContainer struct {
	ID      string            `json:"Id"`
	Created int64             `json:"Created"`
	Labels  map[string]string `json:"Labels"`
}

// reapOrphanContainers removes only containers carrying the runner-managed
// label, through the dedicated proxy. A container is kept while its job is
// live; a missing job record or a terminal job older than ttl is reclaimed.
func (s *Server) reapOrphanContainers(ctx context.Context, now time.Time) (int, error) {
	if strings.TrimSpace(s.cfg.DockerHost) == "" {
		return 0, nil
	}
	base := strings.TrimRight(s.cfg.DockerHost, "/")
	filters, _ := json.Marshal(map[string][]string{"label": {"strix.runner.managed=true"}})
	q := url.Values{"all": {"1"}, "filters": {string(filters)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/containers/json?"+q.Encode(), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("X-Strix-Docker-Token", s.cfg.DockerToken)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return 0, fmt.Errorf("list containers: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var containers []dockerContainer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&containers); err != nil {
		return 0, err
	}
	removed := 0
	for _, c := range containers {
		if c.Labels["strix.runner.managed"] != "true" || c.Labels["strix.runner.owner"] != "strix-runner" {
			continue
		}
		runID := c.Labels["strix.run-id"]
		keep := false
		if runID != "" {
			if job, err := s.jobs.Get(runID); err == nil {
				switch job.Status {
				case "running", "queued", "cancelling":
					// A live marker is authoritative. Without one, a crashed
					// process must not pin its containers forever: reclaim after
					// the same TTL used for abandoned job directories.
					if s.jobs.ActiveFresh(runID, now, s.cfg.JobTTL) {
						keep = true
					} else {
						keep = now.Sub(job.UpdatedAt) < s.cfg.JobTTL
					}
				default:
					keep = now.Sub(job.UpdatedAt) < s.cfg.JobTTL
				}
			} else if c.Created > 0 && now.Sub(time.Unix(c.Created, 0)) < s.cfg.JobTTL {
				keep = true
			}
		} else if c.Created > 0 && now.Sub(time.Unix(c.Created, 0)) < s.cfg.JobTTL {
			keep = true
		}
		if keep {
			continue
		}
		del, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+"/containers/"+url.PathEscape(c.ID)+"?force=1", nil)
		if err != nil {
			continue
		}
		del.Header.Set("X-Strix-Docker-Token", s.cfg.DockerToken)
		r, err := (&http.Client{Timeout: 30 * time.Second}).Do(del)
		if err != nil {
			log.Printf("[strix-runner] reap container %s: %v", c.ID, err)
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1024))
		_ = r.Body.Close()
		if r.StatusCode >= 200 && r.StatusCode < 300 || r.StatusCode == http.StatusNotFound {
			removed++
		}
	}
	return removed, nil
}
