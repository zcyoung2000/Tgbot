package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tgbot/internal/provider/antigravity"
)

func TestAntigravityAccountAddUsesAnIsolatedGoogleLogin(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "bots.json")
	config := []byte("{\"dataDir\":\"" + dataDir + "\",\"bots\":[]}\n")
	if err := os.WriteFile(configPath, config, 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(root, "agy.log")
	cli := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\nprintf '%s|%s\\n' \"$GEMINI_HOME\" \"$*\" >> \"$TGBOT_AGY_LOG\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GEMINI_HOME", "/wrong/account")
	t.Setenv("TGBOT_AGY_LOG", logPath)

	if err := antigravityCommand([]string{"--config", configPath, "add", "work"}); err != nil {
		t.Fatal(err)
	}
	accounts, err := antigravity.Accounts(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 || accounts[1].Name != "work" {
		t.Fatalf("accounts = %#v", accounts)
	}
	profile, err := antigravity.ProfileDirectory(dataDir, accounts[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	want := profile + "|login --no-browser\n" + profile + "|login --status\n"
	if string(log) != want || strings.Contains(string(log), "/wrong/account") {
		t.Fatalf("agy commands = %q, want %q", log, want)
	}
}
