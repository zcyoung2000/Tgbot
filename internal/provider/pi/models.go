package pi

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"tgbot/internal/provider"
)

func (*Provider) Models(ctx context.Context, _ string) ([]provider.Model, error) {
	output, err := exec.CommandContext(ctx, "pi", "--list-models").Output()
	if err != nil {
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
	return models, nil
}
