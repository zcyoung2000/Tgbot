package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstallationMode(t *testing.T) {
	root := t.TempDir()
	userPath := filepath.Join(root, "home", "alice", ".local", "bin", "tgbot")
	systemPath := filepath.Join(root, "usr", "local", "bin", "tgbot")
	for _, path := range []string{userPath, systemPath} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("binary"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	userExecutable, err := resolvedPath(userPath)
	if err != nil {
		t.Fatal(err)
	}
	mode, installed, err := installationMode(userExecutable, userPath, systemPath)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "user" || installed != userPath {
		t.Fatalf("user installation = (%q, %q), want (%q, %q)", mode, installed, "user", userPath)
	}

	systemExecutable, err := resolvedPath(systemPath)
	if err != nil {
		t.Fatal(err)
	}
	mode, installed, err = installationMode(systemExecutable, userPath, systemPath)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "system" || installed != systemPath {
		t.Fatalf("system installation = (%q, %q), want (%q, %q)", mode, installed, "system", systemPath)
	}
}
