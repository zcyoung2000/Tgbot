package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"

	"tgbot/internal/provider"
)

func (*Provider) Models(ctx context.Context, _ string) ([]provider.Model, error) {
	output, err := exec.CommandContext(ctx, "codex", "debug", "models").Output()
	if err != nil {
		return nil, fmt.Errorf("list Codex models: %w", err)
	}
	var catalog struct {
		Models []struct {
			Slug           string `json:"slug"`
			DisplayName    string `json:"display_name"`
			Visibility     string `json:"visibility"`
			SupportedInAPI bool   `json:"supported_in_api"`
		} `json:"models"`
	}
	if err := json.Unmarshal(output, &catalog); err != nil {
		return nil, fmt.Errorf("parse Codex model catalog: %w", err)
	}
	models := make([]provider.Model, 0, len(catalog.Models))
	for _, item := range catalog.Models {
		if item.Slug == "" || (item.Visibility != "" && item.Visibility != "list") || !item.SupportedInAPI {
			continue
		}
		name := item.DisplayName
		if name == "" {
			name = item.Slug
		}
		models = append(models, provider.Model{ID: item.Slug, Name: name})
	}
	return models, nil
}
