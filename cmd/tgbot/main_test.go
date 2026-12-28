package main

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/managerbot"
	"tgbot/internal/sendfile"
	"tgbot/internal/skill"
	"tgbot/internal/supervisor"
)

func TestMainDispatchesInstalledToolAndAdminEntryPoints(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	configPath := filepath.Join(root, "bots.json")
	dataDir := filepath.Join(root, "data")
	data, err := json.Marshal(config.Config{DataDir: dataDir, WebApp: config.WebAppConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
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
		{Profile: config.BotConfig{ID: "manager", Name: "Manager", TelegramID: 100, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "manager-workspace"), Manager: true}, Username: "manager_bot", ManagerID: 999},
		{Profile: config.BotConfig{ID: "child", Name: "Child", TelegramID: 101, OwnerID: 7, Provider: "pi", Workspace: filepath.Join(root, "child-workspace")}, Username: "child_bot", ManagerID: 999, Token: "101:token"},
	}
	if err := config.SaveProjects(vault, projects); err != nil {
		t.Fatal(err)
	}

	call := func(args ...string) {
		t.Helper()
		previous := os.Args
		os.Args = args
		main()
		os.Args = previous
	}

	call("tgbot", "list", "--config", configPath)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	toolPath, stopFile, err := sendfile.Start(ctx, func(_ context.Context, path string) error {
		if path != "report.md" {
			t.Errorf("sent path = %q", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stopFile()
	t.Setenv("TGBOT_SEND_SOCKET", toolPath)
	call("tgbot-send", "report.md")

	skillStore, err := skill.NewStore(filepath.Join(dataDir, "bots", "child", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	skillSocket, stopSkill, err := skill.StartLibrary(ctx, skill.NewLibrary(nil, skillStore))
	if err != nil {
		t.Fatal(err)
	}
	defer stopSkill()
	t.Setenv("TGBOT_SKILL_SOCKET", skillSocket)
	call("tgbot-skill", "list")

	managerSocket, stopManager, err := managerbot.Start(ctx, configPath, "manager")
	if err != nil {
		t.Fatal(err)
	}
	defer stopManager()
	t.Setenv("TGBOT_MANAGER_SOCKET", managerSocket)
	call("tgbot-manager", "list")

	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	call("tgbot", "agy", "--config", configPath, "list")

	runControlMain(t, filepath.Join(root, "control-empty"), nil)
	runControlMain(t, filepath.Join(root, "control-bot"), []config.BotConfig{{ID: "broken"}})
}

func runControlMain(t *testing.T, dataDir string, bots []config.BotConfig) {
	t.Helper()
	shortRoot, err := os.MkdirTemp("/tmp", "tgbot-main-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortRoot) })
	dataDir = filepath.Join(shortRoot, filepath.Base(dataDir))
	root := shortRoot
	configPath := filepath.Join(root, "bots.json")
	cfg := config.Config{DataDir: dataDir, WebApp: config.WebAppConfig{Listen: "127.0.0.1:0"}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Bots = bots
	ctx, cancel := context.WithCancel(context.Background())
	manager, err := supervisor.New(ctx, configPath, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx, cfg) }()
	deadline := time.Now().Add(2 * time.Second)
	var lastControlErr error
	for {
		if _, err := supervisor.Control(dataDir, "status", ""); err == nil {
			break
		} else {
			lastControlErr = err
		}
		if time.Now().After(deadline) {
			cancel()
			runErr := <-done
			t.Fatalf("supervisor socket did not start for main control test: control=%v, run=%v", lastControlErr, runErr)
		}
		time.Sleep(5 * time.Millisecond)
	}
	previousArgs, previousFlags := os.Args, flag.CommandLine
	os.Args = []string{"tgbot", "--data-dir", dataDir, "--control", "status"}
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	main()
	os.Args, flag.CommandLine = previousArgs, previousFlags
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("supervisor shutdown after main control: %v", err)
	}
}

func TestMainStartsEmptySupervisorUntilTerminationSignal(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "tgbot-main-run-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	configPath := filepath.Join(root, "bots.json")
	dataDir := filepath.Join(root, "data")
	data, err := json.Marshal(config.Config{DataDir: dataDir, WebApp: config.WebAppConfig{Listen: "127.0.0.1:0"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	previousArgs, previousFlags := os.Args, flag.CommandLine
	os.Args = []string{"tgbot", "--config", configPath, "--allow-empty"}
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	done := make(chan struct{})
	go func() { main(); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := supervisor.Control(dataDir, "status", ""); err == nil {
			break
		}
		if time.Now().After(deadline) {
			os.Args, flag.CommandLine = previousArgs, previousFlags
			select {
			case <-done:
			default:
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				<-done
			}
			t.Fatal("empty supervisor did not begin serving")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		os.Args, flag.CommandLine = previousArgs, previousFlags
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		os.Args, flag.CommandLine = previousArgs, previousFlags
		t.Fatal("main did not stop the supervisor after SIGTERM")
	}
	os.Args, flag.CommandLine = previousArgs, previousFlags
}
