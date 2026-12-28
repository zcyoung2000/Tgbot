package codebuddy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"tgbot/internal/provider"
)

type modelConfig struct {
	Models          []provider.Model `json:"models"`
	AvailableModels []string         `json:"availableModels"`
}

func (p *Provider) Models(ctx context.Context, workspace string) ([]provider.Model, error) {
	configDir := os.Getenv("CODEBUDDY_CONFIG_DIR")
	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		configDir = filepath.Join(home, ".codebuddy")
	}
	user, err := readModelConfig(configDir)
	if err != nil {
		return nil, err
	}
	project, projectErr := readModelConfig(filepath.Join(workspace, ".codebuddy"))
	if projectErr != nil {
		project = modelConfig{}
	}

	// An explicit empty project list clears the user's filter. An omitted
	// list inherits it. Both levels may define or rename individual models.
	ids := project.AvailableModels
	if ids == nil {
		ids = user.AvailableModels
	}
	unfiltered := len(ids) == 0
	if unfiltered {
		ids, err = p.builtinModelIDs(ctx, workspace)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	names := make(map[string]string)
	for _, config := range []modelConfig{user, project} {
		for _, model := range config.Models {
			id := strings.TrimSpace(model.ID)
			names[id] = strings.TrimSpace(model.Name)
			if unfiltered {
				ids = append(ids, id)
			}
		}
	}
	if unfiltered {
		ids = append(ids, os.Getenv("CODEBUDDY_MODEL"))
	}
	seen := make(map[string]bool)
	models := make([]provider.Model, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		name := names[id]
		if name == "" {
			name = id
		}
		models = append(models, provider.Model{ID: id, Name: name})
	}
	if len(models) == 0 && err != nil {
		return nil, fmt.Errorf("list CodeBuddy models: %w", err)
	}
	return models, nil
}

func readModelConfig(dir string) (modelConfig, error) {
	path := filepath.Join(dir, "models.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return modelConfig{}, nil
	}
	if err != nil {
		return modelConfig{}, err
	}
	var config modelConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return modelConfig{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return config, nil
}

// CodeBuddy 2.x lists its built-in model IDs under --model in the CLI help.
var supportedModels = regexp.MustCompile(`(?i)currently\s+supported:\s*\(([^)]+)\)`)

func (p *Provider) builtinModelIDs(ctx context.Context, workspace string) ([]string, error) {
	cmd := exec.CommandContext(ctx, p.Command, "--help")
	cmd.Dir = workspace
	cmd.Env = cmd.Environ()
	languageSet := false
	for index, value := range cmd.Env {
		if strings.HasPrefix(value, "CODEBUDDY_TUI_LANGUAGE=") {
			cmd.Env[index] = "CODEBUDDY_TUI_LANGUAGE=en"
			languageSet = true
			break
		}
	}
	if !languageSet {
		cmd.Env = append(cmd.Env, "CODEBUDDY_TUI_LANGUAGE=en")
	}
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	_, option, found := strings.Cut(string(output), "--model <model>")
	if !found {
		return nil, nil
	}
	option, _, _ = strings.Cut(option, "--")
	match := supportedModels.FindStringSubmatch(option)
	if match == nil {
		return nil, nil
	}
	return strings.Split(match[1], ","), nil
}
