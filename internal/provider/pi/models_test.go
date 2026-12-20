package pi

import (
	"context"
	"os"
	"path/filepath"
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
