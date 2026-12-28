package managerbot

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	socket, stop, err := Start(ctx, configPath, "manager")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	t.Setenv(socketEnvironment, socket)

	var output strings.Builder
	if err := Execute([]string{"list"}, strings.NewReader(""), &output); err != nil || !strings.Contains(output.String(), "child	Child	pi") {
		t.Fatalf("Bot list = %q, error = %v", output.String(), err)
	}
	if err := Execute([]string{"list"}, strings.NewReader(""), failedManagerWriter{}); err == nil {
		t.Fatal("Manager list ignored output writer failure")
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
	if err := Execute([]string{"mcp", "add", "child", "--name", "filesystem", "--command", "npx"}, strings.NewReader(""), &output); err == nil {
		t.Fatal("manager accepted a duplicate MCP server")
	}
	if err := Execute([]string{"mcp", "list", "unknown"}, strings.NewReader(""), &output); err == nil || !strings.Contains(err.Error(), "unknown Bot") {
		t.Fatalf("unknown MCP target error = %v", err)
	}
	if err := Execute([]string{"mcp", "list", "manager"}, strings.NewReader(""), &output); err == nil || !strings.Contains(err.Error(), "only other Bots") {
		t.Fatalf("self-target MCP error = %v", err)
	}
	if err := Execute([]string{"mcp", "delete", "child", "missing"}, strings.NewReader(""), &output); err == nil {
		t.Fatal("manager deleted a missing MCP server")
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
	output.Reset()
	if err := Execute([]string{"skill", "list", "child"}, strings.NewReader(""), &output); err != nil || !strings.Contains(output.String(), "Summarize decisions") || strings.Contains(output.String(), "Keep decisions") {
		t.Fatalf("child Skill list = %q, error = %v", output.String(), err)
	}
	updated := strings.Replace(document, "Summarize decisions", "Updated decisions", 1)
	if err := Execute([]string{"skill", "update", "child", "summarize"}, strings.NewReader(updated), &output); err != nil {
		t.Fatal(err)
	}
	if saved, err := skillStore.Get("summarize"); err != nil || !strings.Contains(saved.Description, "Updated decisions") {
		t.Fatalf("updated target Skill = %#v, error = %v", saved, err)
	}
	if err := Execute([]string{"skill", "list", "unknown"}, strings.NewReader(""), &output); err == nil {
		t.Fatal("manager listed an unknown Bot")
	}
	if err := Execute([]string{"skill", "add", "manager", "owned"}, strings.NewReader(document), &output); err == nil {
		t.Fatal("Manager modified its own Skill library")
	}
	if err := Execute([]string{"skill", "delete", "child", "missing"}, strings.NewReader(""), &output); err == nil {
		t.Fatal("Manager deleted a missing Skill")
	}
	own, err := skill.NewStore(filepath.Join(root, "bots", "manager", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if documents, err := own.List(); err != nil || len(documents) != 0 {
		t.Fatalf("manager Skills = %#v, error = %v", documents, err)
	}
	globalDocument := strings.Replace(document, "summarize", "shared", 1)
	if err := Execute([]string{"skill", "global", "add", "shared"}, strings.NewReader(globalDocument), &output); err != nil {
		t.Fatal(err)
	}
	globalStore, err := skill.NewStore(filepath.Join(root, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := globalStore.Get("shared"); err != nil || saved.Content != globalDocument {
		t.Fatalf("global Skill = %#v, error = %v", saved, err)
	}
	output.Reset()
	if err := Execute([]string{"skill", "global", "list"}, strings.NewReader(""), &output); err != nil || !strings.Contains(output.String(), "shared") {
		t.Fatalf("global Skill list = %q, error = %v", output.String(), err)
	}
	if err := Execute([]string{"skill", "global", "delete", "shared"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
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

func TestManagerHandleRejectsMalformedAndInactiveRequests(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "bots.json")
	if err := os.WriteFile(configPath, []byte("{\"dataDir\":\"/tmp\"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	service := &server{ctx: ctx, configPath: configPath, managerID: "manager"}
	for _, test := range []struct{ name, input, want string }{
		{name: "malformed", input: "invalid\n", want: "invalid manager request"},
		{name: "inactive", input: "{\"action\":\"list\"}\n", want: "no longer active"},
	} {
		t.Run(test.name, func(t *testing.T) {
			left, right := net.Pipe()
			_ = right.SetDeadline(time.Now().Add(time.Second))
			done := make(chan struct{})
			go func() { service.handle(left); close(done) }()
			if _, err := right.Write([]byte(test.input)); err != nil {
				t.Fatal(err)
			}
			var result response
			if err := json.NewDecoder(right).Decode(&result); err != nil {
				t.Fatal(err)
			}
			_ = right.Close()
			<-done
			if !strings.Contains(result.Error, test.want) {
				t.Fatalf("response = %#v", result)
			}
		})
	}
	if result := service.dispatch(request{Action: "unknown"}); result.Error == "" {
		t.Fatal("dispatch accepted an unknown operation")
	}
}

type failedManagerWriter struct{}

func (failedManagerWriter) Write([]byte) (int, error) { return 0, errors.New("writer failed") }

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

func TestManagerToolArgumentEdgesAndInactiveExecution(t *testing.T) {
	for _, args := range [][]string{
		{}, {"unknown"}, {"create", "--id", "x"}, {"create", "--unknown", "x"},
		{"delete"}, {"mcp", "list"}, {"mcp", "list", "child", "extra"},
		{"mcp", "add", "child", "--name", "name", "--command", "cmd", "--env", "INVALID"},
		{"skill", "unknown", "child"}, {"skill", "delete", "child"},
	} {
		if _, err := parseArguments(args, strings.NewReader("")); err == nil {
			t.Errorf("accepted invalid manager arguments %#v", args)
		}
	}
	if _, err := parseArguments([]string{"mcp", "add", "child", "--name", "server", "--command", "cmd", "--arg", "a", "--arg=b", "--env", "A=one", "--env", "B=two"}, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	req, err := parseArguments([]string{"mcp", "add", "child", "--name", "server", "--command", "cmd", "--arg", "one", "--arg=-v"}, strings.NewReader(""))
	if err != nil || req.Server == nil || len(req.Server.Args) != 2 || req.Server.Args[0] != "one" || req.Server.Args[1] != "-v" {
		t.Fatalf("parsed repeated --arg = %#v, err = %v", req, err)
	}
	t.Setenv(socketEnvironment, "")
	if err := Execute([]string{"list"}, strings.NewReader(""), &strings.Builder{}); err == nil {
		t.Fatal("manager Execute succeeded without active socket")
	}
	tooLarge := strings.Repeat("x", skill.MaxDocumentBytes+1)
	if _, err := parseArguments([]string{"skill", "add", "child", "name"}, strings.NewReader(tooLarge)); err == nil {
		t.Fatal("accepted oversized Skill input")
	}
}

func TestManagerCreateDeleteAndAdminSubprocessUseExpectedArguments(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "bots.json")
	cfg := config.Config{DataDir: root}
	data, err := json.Marshal(cfg)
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
	project := config.Project{Profile: config.BotConfig{ID: "child", Name: "Child", TelegramID: 101, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "workspace")}, Username: "child_bot", ManagerID: 99, Token: "101:token"}
	if err := config.SaveProjects(vault, []config.Project{project}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(root, "args.log")
	fake := filepath.Join(root, "tgbot-fake")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$TGBOT_ADMIN_ARGS_LOG\"\nprintf 'admin-output\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TGBOT_ADMIN_ARGS_LOG", logPath)
	service := &server{ctx: context.Background(), configPath: configPath, managerID: "manager", selfPath: fake}
	created := service.create(CreateInput{ID: "new", Name: "New Bot", Username: "@new_bot", Provider: "pi", Model: "model-x", Workspace: "/workspace/new"})
	if created.Error != "" || created.Message != "admin-output" {
		t.Fatalf("create response = %#v", created)
	}
	args, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"create", "--bot", "new", "--username", "new_bot", "--provider", "pi", "--model", "model-x", "--workspace", "/workspace/new"} {
		if !strings.Contains(string(args), expected) {
			t.Errorf("create args %q omit %q", args, expected)
		}
	}
	deleted := service.delete(cfg, "child")
	if deleted.Error != "" || deleted.Message != "admin-output" {
		t.Fatalf("delete response = %#v", deleted)
	}
	args, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"delete", "--bot", "child", "--telegram", "--confirm", "child_bot"} {
		if !strings.Contains(string(args), expected) {
			t.Errorf("delete args %q omit %q", args, expected)
		}
	}
	if result := service.delete(cfg, "manager"); result.Error == "" {
		t.Fatal("Manager deleted itself")
	}
	if result := service.delete(cfg, "unknown"); result.Error == "" {
		t.Fatal("deleted unregistered Bot")
	}
	if result := (&server{ctx: context.Background(), selfPath: filepath.Join(root, "missing")}).runAdmin("list"); result.Error == "" {
		t.Fatal("runAdmin accepted failed subprocess")
	}
}

func TestManagerToolManagesChildBotSchedules(t *testing.T) {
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
	socket, stop, err := Start(ctx, configPath, "manager")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	t.Setenv(socketEnvironment, socket)

	var out strings.Builder
	if err := Execute([]string{"schedule", "create", "child", "--kind", "reminder", "--name", "Standup", "--daily", "09:00", "--timezone", "UTC", "--text", "Sync"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("schedule create: %v", err)
	}
	out.Reset()
	if err := Execute([]string{"schedule", "list", "child"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("schedule list: %v", err)
	}
	var tasks []struct {
		ID      string
		Name    string
		Enabled bool
	}
	if err := json.Unmarshal([]byte(out.String()), &tasks); err != nil || len(tasks) != 1 || tasks[0].Name != "Standup" || !tasks[0].Enabled {
		t.Fatalf("listed tasks = %q, err = %v", out.String(), err)
	}
	id := tasks[0].ID
	if err := Execute([]string{"schedule", "pause", "child", id}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("schedule pause: %v", err)
	}
	if err := Execute([]string{"schedule", "resume", "child", id}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("schedule resume: %v", err)
	}
	out.Reset()
	if err := Execute([]string{"schedule", "runs", "child", id}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("schedule runs: %v", err)
	}
	if err := Execute([]string{"schedule", "delete", "child", id}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("schedule delete: %v", err)
	}
	if err := Execute([]string{"schedule", "list", "manager"}, strings.NewReader(""), &out); err == nil {
		t.Fatal("Manager managed its own schedules")
	}
}
