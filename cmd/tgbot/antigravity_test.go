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

func TestAntigravityCommandAndLoginReportUsageAndProviderFailures(t *testing.T) {
	for _, args := range [][]string{
		{}, {"unknown"}, {"list", "extra"}, {"add"}, {"login"},
	} {
		if err := antigravityCommand(args); err == nil {
			t.Errorf("accepted invalid agy arguments %#v", args)
		}
	}

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "bots.json")
	if err := os.WriteFile(configPath, []byte(`{"dataDir":`+`"`+dataDir+`","bots":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	account, err := antigravity.AddAccount(dataDir, "work")
	if err != nil {
		t.Fatal(err)
	}
	if err := antigravityCommand([]string{"--config", configPath, "login", "missing"}); err == nil {
		t.Fatal("login accepted an unknown Antigravity account")
	}
	binDir := t.TempDir()
	t.Setenv("PATH", binDir)
	if err := antigravityCommand([]string{"--config", configPath, "list"}); err == nil || !strings.Contains(err.Error(), "unavailable on PATH") {
		t.Fatalf("missing agy CLI error = %v", err)
	}

	cli := filepath.Join(binDir, "agy")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if signedIn, err := antigravitySignedIn(t.TempDir()); err != nil || signedIn {
		t.Fatalf("failed status command = %v, %v", signedIn, err)
	}
	if err := antigravityLogin(dataDir, account.ID); err == nil || !strings.Contains(err.Error(), "sign-in failed") {
		t.Fatalf("failed Antigravity login = %v", err)
	}

	if err := os.WriteFile(cli, []byte("#!/bin/sh\nif [ \"$2\" = \"--status\" ]; then exit 1; fi\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := antigravityLogin(dataDir, account.ID); err == nil || !strings.Contains(err.Error(), "did not confirm sign-in") {
		t.Fatalf("unconfirmed Antigravity login = %v", err)
	}
}

func TestAntigravityCommandRemoveDeletesNamedAccount(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "bots.json")
	if err := os.WriteFile(configPath, []byte(`{"dataDir":"`+dataDir+`","bots":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := antigravity.AddAccount(dataDir, "temp"); err != nil {
		t.Fatal(err)
	}
	if err := antigravityCommand([]string{"--config", configPath, "remove", "temp"}); err != nil {
		t.Fatalf("agy remove temp: %v", err)
	}
	accounts, err := antigravity.Accounts(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 || accounts[0].ID != "" {
		t.Fatalf("expected only CLI default remaining, got %#v", accounts)
	}
	if err := antigravityCommand([]string{"--config", configPath, "remove", "default"}); err == nil {
		t.Fatal("agy remove allowed deleting CLI default")
	}
}
