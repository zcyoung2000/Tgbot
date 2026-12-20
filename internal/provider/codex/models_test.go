package codex

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestModelsReadsTheCLICatalog(t *testing.T) {
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\necho '{\"models\":[{\"slug\":\"model-a\",\"display_name\":\"Model A\",\"visibility\":\"list\",\"supported_in_api\":true},{\"slug\":\"hidden\",\"visibility\":\"hidden\",\"supported_in_api\":true}]}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	models, err := New().Models(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "model-a" || models[0].Name != "Model A" {
		t.Fatalf("models = %#v", models)
	}
}
