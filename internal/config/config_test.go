package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"tgbot/internal/credentials"
)

func TestBotIDRejectsPathTraversal(t *testing.T) {
	for _, id := range []string{"../other", "/tmp/x", "a/b"} {
		if (BotConfig{ID: id, OwnerID: 1, Provider: "codex", Workspace: "/tmp"}).ValidateProject() == nil {
			t.Errorf("expected invalid id %q", id)
		}
	}
}

func TestBotConfigValidation(t *testing.T) {
	cfg := BotConfig{ID: "project-dev", TelegramID: 2, managedToken: "test-token", OwnerID: 1, Provider: "codex", Workspace: t.TempDir()}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRequiresCreationRecord(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("TGBOT_PROFILE_DIR", "")
	path := filepath.Join(root, "bots.json")
	dataDir := filepath.Join(root, "data")
	v, err := credentials.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Save("account-owner", 7); err != nil {
		t.Fatal(err)
	}
	legacy := Project{Profile: BotConfig{ID: "external", TelegramID: 200, OwnerID: 7, Provider: "pi", Workspace: root}, Username: "external_bot", ManagerID: 100, Token: "200:fake"}
	if err := v.Save("projects", []Project{legacy}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Config{DataDir: dataDir, Bots: []BotConfig{legacy.Profile}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || len(cfg.Bots) != 0 {
		t.Fatalf("unexpected legacy runtimes: %d, %v", len(cfg.Bots), err)
	}
	created := Project{Profile: BotConfig{ID: "new", TelegramID: 300, OwnerID: 7, Provider: "pi", Workspace: root}, Username: "new_bot", ManagerID: 100, Token: "300:fake"}
	if err := SaveProjects(v, []Project{created}); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil || len(cfg.Bots) != 1 || cfg.Bots[0].TelegramID != 300 || cfg.Bots[0].Token() != created.Token {
		t.Fatalf("created bot missing: %v", err)
	}
	if err := SaveProjects(v, nil); err != nil {
		t.Fatal(err)
	}
	var prior []Project
	if err := v.Load("projects", &prior); err != nil || len(prior) != 1 || prior[0] != legacy {
		t.Fatalf("legacy data changed: %v", err)
	}
	for _, tc := range []struct{ owner, manager int64 }{{8, 100}, {7, 0}, {7, 300}} {
		invalid := created
		invalid.Profile.OwnerID = tc.owner
		invalid.ManagerID = tc.manager
		if err := SaveProjects(v, []Project{invalid}); err == nil {
			t.Errorf("accepted invalid owner/manager: %+v", tc)
		}
	}
}
