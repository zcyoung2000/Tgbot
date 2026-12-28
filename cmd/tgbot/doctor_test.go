package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tgbot/internal/config"
	"tgbot/internal/credentials"
)

func TestDoctorReportsConfigVaultAndProviders(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("TGBOT_PROFILE_DIR", "")
	configPath := filepath.Join(root, "bots.json")
	dataDir := filepath.Join(root, "data")
	data, err := json.Marshal(config.Config{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := credentials.Open(dataDir); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("TGBOT_STT_PROVIDER", "off")

	var out bytes.Buffer
	if err := runDoctor(configPath, &out); err != nil {
		t.Fatalf("runDoctor failed: %v\noutput:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "[OK  ] config") || !strings.Contains(out.String(), "[OK  ] provider:pi") {
		t.Fatalf("doctor output = %s", out.String())
	}
}

func TestLocalMCPCLIManagesBotServers(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("TGBOT_PROFILE_DIR", "")
	configPath := filepath.Join(root, "bots.json")
	dataDir := filepath.Join(root, "data")
	data, _ := json.Marshal(config.Config{DataDir: dataDir})
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	vault, err := credentials.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	projects := []config.Project{
		{Profile: config.BotConfig{ID: "dev", Name: "Dev", TelegramID: 100, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "ws")}, Username: "dev_bot", ManagerID: 99, Token: "100:tok"},
	}
	if err := config.SaveProjects(vault, projects); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	cmd := newRootCommand(&out)
	cmd.SetArgs([]string{"mcp", "--config", configPath, "add", "--bot", "dev", "--name", "fs", "--command", "npx", "--arg", "-y", "--env", "KEY=@env:SECRET"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mcp add: %v", err)
	}
	out.Reset()
	cmd = newRootCommand(&out)
	cmd.SetArgs([]string{"mcp", "--config", configPath, "list", "--bot", "dev"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mcp list: %v", err)
	}
	if !strings.Contains(out.String(), `"fs"`) || strings.Contains(out.String(), "SECRET") {
		t.Fatalf("mcp list output = %s", out.String())
	}
	out.Reset()
	cmd = newRootCommand(&out)
	cmd.SetArgs([]string{"mcp", "--config", configPath, "delete", "--bot", "dev", "fs"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mcp delete: %v", err)
	}
}

func TestBareUpdateReturnsExplicitError(t *testing.T) {
	var out bytes.Buffer
	cmd := newRootCommand(&out)
	cmd.SetArgs([]string{"update"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "self-update") {
		t.Fatalf("expected bare update guidance error, got %v", err)
	}
}
