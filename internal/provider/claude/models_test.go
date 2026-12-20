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
