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

func TestModelsFiltersUnsupportedAndUsesSlugAsFallbackName(t *testing.T) {
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\necho '{\"models\":[{\"slug\":\"fallback\",\"visibility\":\"list\",\"supported_in_api\":true},{\"slug\":\"hidden-api\",\"visibility\":\"list\",\"supported_in_api\":false},{\"slug\":\"visible-default\",\"supported_in_api\":true},{\"display_name\":\"missing-slug\",\"supported_in_api\":true}]}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	models, err := New().Models(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].Name != "fallback" || models[1].ID != "visible-default" || models[1].Name != "visible-default" {
		t.Fatalf("models = %#v", models)
	}
}

func TestModelsRejectsInvalidJSONAndCLIFailure(t *testing.T) {
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\necho invalid-json\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	if _, err := New().Models(context.Background(), ""); err == nil {
		t.Fatal("accepted invalid Codex model JSON")
	}
	if err := os.WriteFile(cli, []byte("#!/bin/sh\necho unavailable >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := New().Models(context.Background(), ""); err == nil {
		t.Fatal("accepted failed Codex model command")
	}
}
