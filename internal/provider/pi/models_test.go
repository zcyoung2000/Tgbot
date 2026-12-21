package pi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelsParsesProviderAndModelColumns(t *testing.T) {
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nprintf '%s\\n' 'provider    model     context' 'vendor-a    model-a   1000' 'vendor-b    model-b   2000'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	models, err := New(t.TempDir()).Models(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "vendor-a/model-a" || models[1].ID != "vendor-b/model-b" {
		t.Fatalf("models = %#v", models)
	}
}

func TestModelsUsesBotAgentDirectory(t *testing.T) {
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	argsFile := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsFile + "\"\nprintf '%s\\n' 'provider    model     context' 'vendor-a    model-a   1000'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dataDir := t.TempDir()
	if _, err := New(dataDir).Models(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(args); !strings.Contains(got, "--agent-dir\n"+filepath.Join(dataDir, "pi-agent")) {
		t.Fatalf("Pi model arguments = %q", got)
	}
}

func TestModelsIncludesPiErrorOutput(t *testing.T) {
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nprintf '%s\\n' 'No models available. Run pi auth.' >&2\nexit 1\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := New(t.TempDir()).Models(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "No models available") {
		t.Fatalf("Pi model error = %v", err)
	}
}

func TestModelsRejectsAnEmptyCatalog(t *testing.T) {
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nprintf '%s\\n' 'No models available.' >&2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := New(t.TempDir()).Models(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "returned no models") {
		t.Fatalf("empty Pi model catalog error = %v", err)
	}
}
