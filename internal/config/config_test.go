package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

func TestInitCreatesProfileAwareConfigAndPreservesExistingFile(t *testing.T) {
	root := t.TempDir()
	profile := filepath.Join(root, "test-profile")
	t.Setenv("TGBOT_PROFILE_DIR", profile)
	path := filepath.Join(profile, "bots.json")
	if err := Init(path); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.DataDir != filepath.Join(profile, "data") || len(cfg.Bots) != 0 {
		t.Fatalf("initialized config = %#v, error = %v", cfg, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Init(path); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("existing config changed: %q vs %q, error=%v", after, before, err)
	}
}

func TestLoadRejectsMalformedAndWrongProfileConfiguration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "bots.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("accepted malformed config")
	}
	profile := filepath.Join(root, "profile")
	t.Setenv("TGBOT_PROFILE_DIR", profile)
	valid := Config{DataDir: filepath.Join(profile, "data")}
	raw, _ := json.Marshal(valid)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("accepted config from a different profile path")
	}
	path = filepath.Join(profile, "bots.json")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"dataDir\":\"/other\"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("accepted config with a different profile data directory")
	}
}

func TestLoadRejectsDuplicateIDs(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("TGBOT_PROFILE_DIR", "")
	dataDir := filepath.Join(root, "data")
	v, err := credentials.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	makeProject := func(id, workspace string) Project {
		return Project{Profile: BotConfig{ID: id, TelegramID: int64(len(id) + 100), OwnerID: 7, Provider: "codex", Workspace: workspace}, Username: id + "_bot", ManagerID: 1, Token: "1:" + id}
	}
	path := filepath.Join(root, "bots.json")
	projects := []Project{makeProject("same", filepath.Join(root, "one")), makeProject("same", filepath.Join(root, "two"))}
	if err := SaveProjects(v, projects); err != nil {
		t.Fatal(err)
	}
	configJSON := "{\"dataDir\":\"" + dataDir + "\"}"
	if err := os.WriteFile(path, []byte(configJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("accepted duplicate project IDs")
	}
}

func TestValidateUniqueWorkspacesRejectsSameAndSymlinkAliasedPaths(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(workspace, alias); err != nil {
		t.Fatal(err)
	}
	project := func(id, path string) Project {
		return Project{Profile: BotConfig{ID: id, Workspace: path}}
	}
	for _, paths := range [][]Project{
		{project("one", workspace), project("two", workspace)},
		{project("one", workspace), project("two", alias)},
	} {
		if err := ValidateUniqueWorkspaces(paths); err == nil || !strings.Contains(err.Error(), "same workspace") {
			t.Fatalf("duplicate workspace validation error = %v", err)
		}
	}
	if err := ValidateUniqueWorkspaces([]Project{project("one", filepath.Join(root, "new", "one")), project("two", filepath.Join(root, "new", "two"))}); err != nil {
		t.Fatalf("distinct not-yet-created workspaces rejected: %v", err)
	}
}

func TestProjectsCanLoadExistingSharedWorkspaces(t *testing.T) {
	root := t.TempDir()
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	sharedWorkspace := filepath.Join(root, "workspace")
	projects := []Project{
		{Profile: BotConfig{ID: "one", TelegramID: 101, OwnerID: 7, Provider: "pi", Workspace: sharedWorkspace}, Username: "one_bot", ManagerID: 99},
		{Profile: BotConfig{ID: "two", TelegramID: 102, OwnerID: 7, Provider: "pi", Workspace: sharedWorkspace}, Username: "two_bot", ManagerID: 99},
	}
	if err := SaveProjects(vault, projects); err != nil {
		t.Fatalf("existing shared workspaces should remain manageable: %v", err)
	}
	loaded, err := Projects(vault)
	if err != nil || len(loaded) != 2 {
		t.Fatalf("projects with shared workspaces = %d, error = %v", len(loaded), err)
	}
}

func TestBotConfigValidationCoversProviderWorkspaceOwnerAndToken(t *testing.T) {
	valid := BotConfig{ID: "bot", TelegramID: 1, OwnerID: 2, Provider: "claude-code", Workspace: t.TempDir()}
	if err := valid.ValidateStructure(); err != nil {
		t.Fatal(err)
	}
	if err := valid.Validate(); err == nil {
		t.Fatal("accepted missing token")
	}
	for _, test := range []BotConfig{
		{ID: "", TelegramID: 1, OwnerID: 2, Provider: "codex", Workspace: "/tmp"},
		{ID: "bot", TelegramID: 0, OwnerID: 2, Provider: "codex", Workspace: "/tmp"},
		{ID: "bot", TelegramID: 1, OwnerID: 0, Provider: "codex", Workspace: "/tmp"},
		{ID: "bot", TelegramID: 1, OwnerID: 2, Provider: "unknown", Workspace: "/tmp"},
		{ID: "bot", TelegramID: 1, OwnerID: 2, Provider: "codex", Workspace: ""},
	} {
		if err := test.ValidateStructure(); err == nil {
			t.Errorf("accepted invalid bot config: %#v", test)
		}
	}
	if err := valid.ValidateProject(); err != nil {
		t.Fatal(err)
	}
}

func TestTestProfileWorkspaceRestrictionChecksExistingComponents(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "test")
	t.Setenv("TGBOT_PROFILE_DIR", profile)
	workspace := filepath.Join(profile, "data", "workspaces", "bot")
	valid := BotConfig{ID: "bot", OwnerID: 1, Provider: "codex", Workspace: workspace}
	if err := valid.ValidateProject(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(workspace), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(workspace), "file"), []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := valid.ValidateProject(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(filepath.Dir(workspace), "file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := valid.ValidateProject(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(profile, "data", "workspaces")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(workspace); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "data", "workspaces", "bot"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := valid.ValidateProject(); err == nil {
		t.Fatal("accepted workspace file")
	}
	if err := os.Remove(filepath.Join(profile, "data", "workspaces", "bot")); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(t.TempDir(), "external")
	if err := os.Mkdir(external, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(profile, "data", "workspaces", "bot")); err != nil {
		t.Fatal(err)
	}
	if err := valid.ValidateProject(); err == nil {
		t.Fatal("accepted symlinked workspace component")
	}
	rootWorkspace := BotConfig{ID: "root", OwnerID: 1, Provider: "codex", Workspace: filepath.Join(profile, "data", "workspaces")}
	if err := rootWorkspace.ValidateProject(); err == nil {
		t.Fatal("accepted workspace root")
	}
}

func TestWebAppConfigValidationAndBotURL(t *testing.T) {
	t.Setenv("TGBOT_WEBAPP_ENABLED", "")
	t.Setenv("TGBOT_WEBAPP_LISTEN", "")
	t.Setenv("TGBOT_WEBAPP_PUBLIC_URL", "")
	t.Setenv("TGBOT_WEBAPP_MENU_BUTTON", "")

	def := WebAppConfig{}
	if !def.ServerEnabled() || def.HasPublicURL() || def.ListenAddr() != "127.0.0.1:8765" {
		t.Fatalf("unexpected default WebAppConfig: enabled=%v hasPub=%v listen=%q", def.ServerEnabled(), def.HasPublicURL(), def.ListenAddr())
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("empty WebAppConfig should be valid: %v", err)
	}
	if got := def.BotURL("dev"); got != "" {
		t.Fatalf("BotURL without publicUrl = %q, want empty", got)
	}

	falseVal := false
	for _, disabled := range []WebAppConfig{
		{Enabled: &falseVal, Listen: "invalid-addr", PublicURL: "http://example.com"},
		{Listen: "off"},
		{Listen: "none"},
	} {
		if disabled.ServerEnabled() {
			t.Errorf("expected disabled for %+v", disabled)
		}
		if err := disabled.Validate(); err != nil {
			t.Errorf("disabled config should skip validation for %+v: %v", disabled, err)
		}
	}

	for _, bad := range []WebAppConfig{
		{Listen: "invalid-addr"},
		{PublicURL: "http://example.com"},
		{PublicURL: "https://example.com?foo=bar"},
		{PublicURL: "https://example.com#frag"},
		{PublicURL: "https://example.com", Listen: "invalid-addr"},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected validation failure for %+v", bad)
		}
	}
	cfg := WebAppConfig{PublicURL: "https://tg.example.com/", Listen: "127.0.0.1:9999"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid WebAppConfig rejected: %v", err)
	}
	if !cfg.HasPublicURL() {
		t.Fatal("expected HasPublicURL to be true")
	}
	if got := cfg.BotURL("my bot"); got != "https://tg.example.com/?bot=my+bot" {
		t.Fatalf("BotURL = %q", got)
	}

	// Verify TGBOT_WEBAPP_ENABLED=0 disables the server in Load().
	root := t.TempDir()
	t.Setenv("TGBOT_PROFILE_DIR", "")
	t.Setenv("TGBOT_WEBAPP_ENABLED", "0")
	path := filepath.Join(root, "bots.json")
	if err := os.WriteFile(path, []byte(`{"dataDir":"`+filepath.Join(root, "data")+`","bots":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load with TGBOT_WEBAPP_ENABLED=0 failed: %v", err)
	}
	if loaded.WebApp.ServerEnabled() {
		t.Fatal("expected TGBOT_WEBAPP_ENABLED=0 to disable webApp server")
	}
	t.Setenv("TGBOT_WEBAPP_ENABLED", "maybe")
	if _, err := Load(path); err == nil {
		t.Fatal("expected invalid TGBOT_WEBAPP_ENABLED to fail Load")
	}
}

func TestLoopGuardAndUsageCapsValidationAndEnv(t *testing.T) {
	t.Setenv("TGBOT_WEBAPP_ENABLED", "")
	t.Setenv("TGBOT_LOOP_GUARD", "")
	t.Setenv("TGBOT_DAILY_USD_CAP", "")
	t.Setenv("TGBOT_MONTHLY_USD_CAP", "")
	t.Setenv("TGBOT_DAILY_TOKENS_CAP", "")
	t.Setenv("TGBOT_MONTHLY_TOKENS_CAP", "")
	t.Setenv("TGBOT_USAGE_CAP_STOPS", "")

	effLG := (LoopGuardConfig{}).Effective(LoopGuardConfig{})
	if effLG.Disabled || effLG.SteerAt != 5 || effLG.StopAt != 0 || effLG.UnattendedStopAt != 20 {
		t.Fatalf("default loop guard = %+v", effLG)
	}
	effLG = (LoopGuardConfig{SteerAt: 3, UnattendedStopAt: 10}).Effective(LoopGuardConfig{StopAt: 8})
	if effLG.SteerAt != 3 || effLG.StopAt != 8 || effLG.UnattendedStopAt != 10 {
		t.Fatalf("overridden loop guard = %+v", effLG)
	}
	if err := (LoopGuardConfig{SteerAt: -1}).Validate(); err == nil {
		t.Fatal("expected negative steerAt to fail")
	}

	effCaps := (UsageCapsConfig{DailyUSD: 5, Stops: "unattended"}).Effective(UsageCapsConfig{MonthlyTokens: 10000, Stops: "all"})
	if effCaps.DailyUSD != 5 || effCaps.MonthlyTokens != 10000 || effCaps.Stops != "all" || !effCaps.Enabled() {
		t.Fatalf("overridden usage caps = %+v", effCaps)
	}
	for _, bad := range []UsageCapsConfig{{DailyUSD: -1}, {MonthlyTokens: -5}, {Stops: "invalid"}} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected invalid usage caps %+v to fail", bad)
		}
	}

	root := t.TempDir()
	t.Setenv("TGBOT_PROFILE_DIR", "")
	t.Setenv("TGBOT_LOOP_GUARD", "off")
	t.Setenv("TGBOT_DAILY_USD_CAP", "2.5")
	t.Setenv("TGBOT_USAGE_CAP_STOPS", "all")
	path := filepath.Join(root, "bots.json")
	if err := os.WriteFile(path, []byte(`{"dataDir":"`+filepath.Join(root, "data")+`","bots":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !loaded.LoopGuard.Disabled || loaded.UsageCaps.DailyUSD != 2.5 || loaded.UsageCaps.Stops != "all" {
		t.Fatalf("env overrides not applied: lg=%+v caps=%+v", loaded.LoopGuard, loaded.UsageCaps)
	}
	t.Setenv("TGBOT_USAGE_CAP_STOPS", "bad")
	if _, err := Load(path); err == nil {
		t.Fatal("expected invalid TGBOT_USAGE_CAP_STOPS to fail")
	}
}
