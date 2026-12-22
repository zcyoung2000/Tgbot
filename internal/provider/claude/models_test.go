package claude

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestModelsReadsConfiguredModelAllowlist(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("ANTHROPIC_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "")
	settings := []byte("{\"availableModels\":[\"custom-one\",\"custom-two\"]}")
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	models, err := New().Models(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "custom-one" || models[1].ID != "custom-two" {
		t.Fatalf("models = %#v", models)
	}
}

func TestModelsMergesManagedSettingsAndEnvironmentWithoutDuplicates(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("ANTHROPIC_MODEL", "from-env")
	t.Setenv("ANTHROPIC_DEFAULT_OPUS_MODEL", "custom-one")
	t.Setenv("ANTHROPIC_DEFAULT_SONNET_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "")
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), []byte("{\"model\":\"settings-model\",\"availableModels\":[\"custom-one\"]}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "managed-settings.json"), []byte("{\"availableModels\":[\"managed-model\",\"custom-one\"]}"), 0o600); err != nil {
		t.Fatal(err)
	}
	models, err := New().Models(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 4 {
		t.Fatalf("models = %#v", models)
	}
	for _, model := range models {
		if model.ID == "" {
			t.Fatal("empty Claude model ID")
		}
	}
}

func TestModelsIgnoresMalformedSettingsAndMissingFiles(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	for _, key := range []string{"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
		t.Setenv(key, "")
	}
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	models, err := New().Models(context.Background(), "")
	if err != nil || len(models) != 0 {
		t.Fatalf("malformed settings models = %#v, error = %v", models, err)
	}
}
