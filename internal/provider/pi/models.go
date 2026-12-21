package pi

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"tgbot/internal/provider"
)

func (p *Provider) Models(ctx context.Context, _ string) ([]provider.Model, error) {
	args := []string{"--list-models"}
	if p.agentDir != "" {
		args = []string{"--agent-dir", p.agentDir, "--list-models"}
	}
	command := exec.CommandContext(ctx, "pi", args...)
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		details := strings.TrimSpace(stderr.String())
		if details != "" {
			return nil, fmt.Errorf("list Pi models: %w: %s", err, details)
		}
		return nil, fmt.Errorf("list Pi models: %w", err)
	}
	var models []provider.Model
	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 || fields[0] == "provider" || strings.Trim(fields[0], "-") == "" {
			continue
		}
		id := fields[0] + "/" + fields[1]
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, provider.Model{ID: id, Name: id})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(models) == 0 {
		details := strings.TrimSpace(stderr.String())
		if details != "" {
			return nil, fmt.Errorf("list Pi models returned no models: %s", details)
		}
		return nil, fmt.Errorf("list Pi models returned no models")
	}
	return models, nil
}
