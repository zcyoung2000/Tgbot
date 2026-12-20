package supervisor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/credentials"
)

func TestControlSocketListsIsolatedBotFailure(t *testing.T) {
	// Keep both the isolated HOME and the socket below Darwin's path limit.
	root, err := os.MkdirTemp("/tmp", "tgbot-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("TGBOT_PROFILE_DIR", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Config{DataDir: filepath.Join(root, "data")}
	configPath := filepath.Join(root, "bots.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	v, err := credentials.Open(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Save("account-owner", 7); err != nil {
		t.Fatal(err)
	}
	// Simulate a confirmed creation awaiting its first token fetch.
	project := config.Project{Profile: config.BotConfig{ID: "dev", Name: "Dev", TelegramID: 9, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "workspace")}, Username: "dev_bot", ManagerID: 8}
	if err := config.SaveProjects(v, []config.Project{project}); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := New(ctx, configPath, cfg)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx, cfg) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(manager.socketPath); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("supervisor stopped before creating socket: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("control socket did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	result, err := Control(cfg.DataDir, "list", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if len(result.Bots) != 1 || result.Bots[0].ID != "dev" || result.Bots[0].State != "failed" {
		cancel()
		t.Fatalf("unexpected bot status: %+v", result.Bots)
	}
	project.Profile.Name = "Updated Dev"
	if err := config.SaveProjects(v, []config.Project{project}); err != nil {
		t.Fatal(err)
	}
	result, err = Control(cfg.DataDir, "reload", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if len(result.Bots) != 1 || result.Bots[0].Name != "Updated Dev" {
		cancel()
		t.Fatalf("reload did not apply profile: %+v", result.Bots)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
