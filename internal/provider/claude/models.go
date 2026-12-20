package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"tgbot/internal/provider"
)

func (*Provider) Models(_ context.Context, _ string) ([]provider.Model, error) {
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		configDir = filepath.Join(home, ".claude")
	}
	var configured struct {
		AvailableModels []string `json:"availableModels"`
		Model           string   `json:"model"`
	}
	for _, name := range []string{"settings.json", "managed-settings.json"} {
		data, err := os.ReadFile(filepath.Join(configDir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var settings struct {
			AvailableModels []string `json:"availableModels"`
			Model           string   `json:"model"`
		}
		if json.Unmarshal(data, &settings) == nil {
			configured.AvailableModels = append(configured.AvailableModels, settings.AvailableModels...)
			if settings.Model != "" {
				configured.AvailableModels = append(configured.AvailableModels, settings.Model)
			}
		}
	}
	for _, key := range []string{
		"ANTHROPIC_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL",
		"ANTHROPIC_DEFAULT_SONNET_MODEL",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	} {
		if model := os.Getenv(key); model != "" {
			configured.AvailableModels = append(configured.AvailableModels, model)
		}
	}
	seen := make(map[string]struct{})
	models := make([]provider.Model, 0, len(configured.AvailableModels))
	for _, id := range configured.AvailableModels {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, provider.Model{ID: id, Name: id})
	}
	return models, nil
}
