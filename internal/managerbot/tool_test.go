package managerbot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/mcpserver"
	"tgbot/internal/skill"
)

func TestManagerToolMaintainsPrivateMCPAndSkillLibraries(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "user-config"))
	t.Setenv("HOME", filepath.Join(root, "home"))
	configPath := filepath.Join(root, "bots.json")
	data, err := json.Marshal(config.Config{DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	vault, err := credentials.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	projects := []config.Project{
		{Profile: config.BotConfig{ID: "manager", Name: "Manager", TelegramID: 100, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "manager-workspace"), Manager: true}, Username: "manager_bot", ManagerID: 999},
		{Profile: config.BotConfig{ID: "child", Name: "Child", TelegramID: 101, OwnerID: 7, Provider: "pi", Workspace: filepath.Join(root, "child-workspace")}, Username: "child_bot", ManagerID: 999},
	}
	if err := config.SaveProjects(vault, projects); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	socket, stop, err := Start(ctx, configPath, root, "manager")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	t.Setenv(socketEnvironment, socket)

	var output strings.Builder
	if err := Execute([]string{"list"}, strings.NewReader(""), &output); err != nil || !strings.Contains(output.String(), "child	Child	pi") {
		t.Fatalf("Bot list = %q, error = %v", output.String(), err)
	}
	output.Reset()
	if err := Execute([]string{"mcp", "add", "child", "--name", "filesystem", "--command", "npx", "--arg", "-y", "--env", "API_KEY=@env:TEST_MCP_KEY"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := Execute([]string{"mcp", "list", "child"}, strings.NewReader(""), &output); err != nil || !strings.Contains(output.String(), "[configured]") || strings.Contains(output.String(), "TEST_MCP_KEY") {
		t.Fatalf("MCP list = %q, error = %v", output.String(), err)
	}
	mcpStore := mcpserver.NewStore(filepath.Join(root, "bots", "child"))
	if servers, err := mcpStore.List(); err != nil || len(servers) != 1 || servers[0].Name != "filesystem" {
		t.Fatalf("child MCP servers = %#v, error = %v", servers, err)
	}

	document := strings.Join([]string{"---", "name: summarize", "description: Summarize decisions", "---", "", "# Summarize", "Keep decisions."}, string(rune(10)))
	output.Reset()
	if err := Execute([]string{"skill", "add", "child", "summarize"}, strings.NewReader(document), &output); err != nil {
		t.Fatal(err)
	}
	skillStore, err := skill.NewStore(filepath.Join(root, "bots", "child", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := skillStore.Get("summarize"); err != nil || saved.Content != document {
		t.Fatalf("target Skill = %#v, error = %v", saved, err)
	}
	own, err := skill.NewStore(filepath.Join(root, "bots", "manager", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if documents, err := own.List(); err != nil || len(documents) != 0 {
		t.Fatalf("manager Skills = %#v, error = %v", documents, err)
	}
	if err := Execute([]string{"skill", "delete", "child", "summarize"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if err := Execute([]string{"mcp", "delete", "child", "filesystem"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	projects[0].Profile.Manager = false
	if err := config.SaveProjects(vault, projects); err != nil {
		t.Fatal(err)
	}
	if err := Execute([]string{"list"}, strings.NewReader(""), &output); err == nil || !strings.Contains(err.Error(), "not enabled as a manager") {
		t.Fatalf("disabled Manager tool error = %v", err)
	}
}

func TestManagerToolParsesCreationAndRejectsInvalidOperations(t *testing.T) {
	input, err := parseArguments([]string{"create", "--id", "sample", "--name", "Sample", "--username", "sample_bot", "--provider", "codex"}, strings.NewReader(""))
	if err != nil || input.Create == nil || input.Create.ID != "sample" {
		t.Fatalf("create request = %#v, error = %v", input, err)
	}
	if _, err := parseArguments([]string{"mcp", "add", "child", "--name", "files"}, strings.NewReader("")); err == nil {
		t.Fatal("incomplete MCP add unexpectedly succeeded")
	}
	if _, err := parseArguments([]string{"skill", "add", "child", "skill", "extra"}, strings.NewReader("")); err == nil {
		t.Fatal("invalid Skill add unexpectedly succeeded")
	}
}
