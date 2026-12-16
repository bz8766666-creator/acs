package clauderunner

import (
	"encoding/json"
	"fmt"
	"os"
)

// Manifest pins the Claude Code CLI installed in the runner image.
type Manifest struct {
	Schema           int    `json:"schema"`
	Runner           string `json:"runner"`
	ClaudeCLIPackage string `json:"claude_cli_package"`
	ClaudeCLIVersion string `json:"claude_cli_version"`
	NodeImage        string `json:"node_image"`
	RunnerImage      string `json:"runner_image"`
}

func LoadManifest(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if m.ClaudeCLIVersion == "" || m.ClaudeCLIPackage == "" {
		return Manifest{}, fmt.Errorf("%s is missing Claude CLI version facts", path)
	}
	return m, nil
}
