package clauderunner

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Profile is the per-run Anthropic-compatible Claude CLI configuration. The API
// key is held only in memory and is passed to the child via its environment; it
// is never written to job.json/request metadata.
type Profile struct {
	Name    string `json:"name,omitempty"`
	Format  string `json:"format"`
	Model   string `json:"model"`
	BaseURL string `json:"base_url,omitempty"`
	APIKey  string `json:"api_key"`
	Proxy   string `json:"proxy,omitempty"`
}

// ValidateProfile enforces the T4.1 Anthropic-only contract. Other profile formats
// must be rejected or explicitly bridged; the runner never assumes conversion.
func ValidateProfile(p *Profile) error {
	if p == nil {
		return errors.New("profile is required")
	}
	if strings.ToLower(strings.TrimSpace(p.Format)) != "anthropic" {
		return fmt.Errorf("claude-runner requires an anthropic profile (got %q)", p.Format)
	}
	if strings.TrimSpace(p.Model) == "" {
		return errors.New("profile.model is required")
	}
	if strings.TrimSpace(p.APIKey) == "" {
		return errors.New("profile.api_key is required")
	}
	if base := strings.TrimSpace(p.BaseURL); base != "" {
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("profile.base_url must be an http(s) URL: %q", base)
		}
	}
	return nil
}
