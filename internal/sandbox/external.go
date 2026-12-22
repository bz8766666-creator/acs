package sandbox

import (
	"context"
	"strings"
)

// RunningContainersByLabel returns IP -> label value for running containers
// that carry labelName on the named Docker network. It is used for the
// dedicated Strix sandbox containers: their strix-run-id label maps them back
// to a task so the transparent gateway can enforce that task's scope.
//
// The manager's Docker client is the same one used for ARTEX sandboxes. In a
// deployment that uses the limited docker-socket-proxy, the extra list call may
// be denied; callers must treat an error as "no mapping" (fail closed).
func (m *Manager) RunningContainersByLabel(ctx context.Context, labelName, network string) (map[string]string, error) {
	if m == nil || !m.Enabled() || m.docker == nil || strings.TrimSpace(labelName) == "" || strings.TrimSpace(network) == "" {
		return map[string]string{}, nil
	}
	items, err := m.docker.ListContainersByLabel(ctx, map[string]string{labelName: ""})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i := range items {
		it := &items[i]
		if !strings.EqualFold(strings.TrimSpace(it.State), "running") {
			continue
		}
		nw, ok := it.NetworkSettings.Networks[network]
		if !ok || strings.TrimSpace(nw.IPAddress) == "" {
			continue
		}
		val := strings.TrimSpace(it.Labels[labelName])
		if val != "" {
			out[strings.TrimSpace(nw.IPAddress)] = val
		}
	}
	return out, nil
}
