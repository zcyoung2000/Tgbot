package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/user"
	"github.com/gotd/td/tg"
	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/supervisor"
	"tgbot/internal/telegram/account"
	"tgbot/internal/telegram/managedbot"
)

type adminSession struct{ id int64 }

func createRetryAfter(err error) time.Duration {
	var createErr *managedbot.CreateError
	if !errors.As(err, &createErr) {
		return 0
	}
	return createErr.RetryAfter
}

func (s adminSession) ID() int64     { return s.id }
func (adminSession) API() *tg.Client { return nil }
func (adminSession) Close() error    { return nil }

func TestAdminLoginAndReadOnlyProjectListingBranches(t *testing.T) {
	previousOpen, previousAuthenticator := openTelegramAccount, createTelegramAuthenticator
	t.Cleanup(func() { openTelegramAccount, createTelegramAuthenticator = previousOpen, previousAuthenticator })
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("TGBOT_PROFILE_DIR", root)
	configPath := filepath.Join(root, "bots.json")
	if err := config.Init(configPath); err != nil {
		t.Fatal(err)
	}
	if err := admin("list", []string{"--config", configPath}); err != nil {
		t.Fatalf("empty list: %v", err)
	}
	if err := admin("show", []string{"--config", configPath, "--bot", "missing"}); err == nil {
		t.Fatal("show accepted unknown Bot")
	}

	createTelegramAuthenticator = func(bool) (user.Authenticator, error) {
		return user.QR(user.QROptions{Show: func(context.Context, qrlogin.Token) error { return nil }}), nil
	}
	openTelegramAccount = func(_ context.Context, _ *credentials.Vault, app account.App, login user.Authenticator) (account.Session, error) {
		if app.ID != 123 || app.Hash != "0123456789abcdef0123456789abcdef" || login == nil {
			t.Fatalf("login arguments = %#v, %v", app, login)
		}
		return adminSession{id: 7}, nil
	}
	t.Setenv("TGBOT_API_ID", "123")
	t.Setenv("TGBOT_API_HASH", "0123456789abcdef0123456789abcdef")
	if err := admin("login", []string{"--config", configPath}); err != nil {
		t.Fatalf("mocked login: %v", err)
	}

	openTelegramAccount = func(context.Context, *credentials.Vault, account.App, user.Authenticator) (account.Session, error) {
		return nil, errors.New("mock account unavailable")
	}
	if err := admin("login", []string{"--config", configPath}); err == nil || err.Error() != "mock account unavailable" {
		t.Fatalf("account error = %v", err)
	}
	createTelegramAuthenticator = func(bool) (user.Authenticator, error) { return nil, errors.New("terminal unavailable") }
	if err := admin("login", []string{"--config", configPath}); err == nil || err.Error() != "terminal unavailable" {
		t.Fatalf("authenticator error = %v", err)
	}

	badConfig := filepath.Join(root, "broken.json")
	if err := os.WriteFile(badConfig, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := admin("list", []string{"--config", badConfig}); err == nil {
		t.Fatal("admin listed a malformed config")
	}
}

func TestManagedBotCreationReservationPersistsAndEnforcesWindow(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	manager := managedbot.Manager{ID: 9, OwnerID: 7, Token: "9:token"}
	for index := range 5 {
		manager, err = reserveManagedBotCreation(vault, manager, now.Add(time.Duration(index)*10*time.Minute))
		if err != nil {
			t.Fatalf("creation reservation %d: %v", index+1, err)
		}
	}
	var persisted managedbot.Manager
	if err := vault.Load("manager", &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.CreateAttempts) != 5 || !persisted.CreateNotBefore.IsZero() {
		t.Fatalf("attempts = %d, cooldown = %s", len(persisted.CreateAttempts), persisted.CreateNotBefore)
	}
	// The first slot opens at 16:00, four hours after the first request.
	_, err = reserveManagedBotCreation(vault, persisted, now.Add(40*time.Minute))
	if err == nil || !strings.Contains(err.Error(), "16:00:00Z") || createRetryAfter(err) != 200*time.Minute {
		t.Fatalf("sixth creation at 12:40 should wait until 16:00, got %v", err)
	}
	manager, err = reserveManagedBotCreation(vault, persisted, now.Add(4*time.Hour))
	if err != nil {
		t.Fatalf("creation after the oldest attempt expired was rejected: %v", err)
	}
	if len(manager.CreateAttempts) != 5 || !manager.CreateAttempts[0].Equal(now.Add(10*time.Minute)) {
		t.Fatalf("unexpected sliding window: %v", manager.CreateAttempts)
	}
	if err := manager.CheckCreateLimit(now.Add(4 * time.Hour)); createRetryAfter(err) != 10*time.Minute {
		t.Fatalf("next slot should open at 16:10, got %v", err)
	}
}

func TestRegisterPersistsCreationOutcomesAndHonorsCooldown(t *testing.T) {
	previous := createRemoteProjectBot
	t.Cleanup(func() { createRemoteProjectBot = previous })
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("TGBOT_PROFILE_DIR", root)
	path := filepath.Join(root, "bots.json")
	if err := config.Init(path); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: filepath.Join(root, "data")}
	vault, err := credentials.Open(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	readManager := func() managedbot.Manager {
		t.Helper()
		var saved managedbot.Manager
		if err := vault.Load("manager", &saved); err != nil {
			t.Fatal(err)
		}
		return saved
	}
	prior := time.Now().UTC().Add(-time.Minute)
	if err := vault.Save("manager", managedbot.Manager{OwnerID: 7, ID: 9, CreateAttempts: []time.Time{prior}}); err != nil {
		t.Fatal(err)
	}
	create := options{profile: config.BotConfig{ID: "new", Name: "New", Provider: "codex"}, username: "new_bot"}
	for _, test := range []struct {
		result    error
		wantSlots int
	}{
		{&managedbot.CreateError{Message: "username occupied", Rejected: true}, 1},
		{context.DeadlineExceeded, 2},
		{&managedbot.CreateError{Message: "flood wait", Rejected: true, RetryAfter: time.Hour}, 2},
	} {
		before := readManager()
		createRemoteProjectBot = func(_ context.Context, _ managedbot.Manager, _ managedbot.API, _ []*tg.User, _ int64, _, _ string, reserve func() error) (*tg.User, error) {
			if err := reserve(); err != nil {
				t.Fatal(err)
			}
			if got := len(readManager().CreateAttempts); got != len(before.CreateAttempts)+1 {
				t.Fatalf("reservations before Telegram call = %d", got)
			}
			return nil, test.result
		}
		started := time.Now()
		err := create.register(context.Background(), vault, cfg, adminSession{id: 7}, nil, nil, -1)
		if !errors.Is(err, test.result) {
			t.Fatalf("register error = %v, want %v", err, test.result)
		}
		saved := readManager()
		if len(saved.CreateAttempts) != test.wantSlots || !saved.CreateAttempts[0].Equal(prior) {
			t.Fatalf("reservations after %v = %v", err, saved.CreateAttempts)
		}
		if delay := createRetryAfter(err); delay > 0 {
			if saved.CreateNotBefore.Before(started.Add(delay+time.Second)) || saved.CreateNotBefore.After(time.Now().Add(delay+time.Second)) {
				t.Fatalf("incorrect Telegram deadline %s", saved.CreateNotBefore)
			}
			if !strings.Contains(err.Error(), saved.CreateNotBefore.Format(time.RFC3339Nano)) {
				t.Fatalf("missing persisted retry time in %v", err)
			}
		}
	}
	deadline := readManager().CreateNotBefore
	// The CLI should reject repeated attempts locally, before Telegram login.
	for range 2 {
		err := admin("create", []string{"--config", path, "--username", "new_bot", "--provider", "codex"})
		if err == nil || !strings.Contains(err.Error(), deadline.Format(time.RFC3339Nano)) {
			t.Fatalf("expected local cooldown until %s, got %v", deadline, err)
		}
	}
	if saved := readManager(); !saved.CreateNotBefore.Equal(deadline) || len(saved.CreateAttempts) != 2 {
		t.Fatalf("blocked retries changed the cooldown or reservations: %v, %v", saved.CreateNotBefore, saved.CreateAttempts)
	}
}

func TestAdminCreateUpdateAndDeleteWithMockedTelegramBoundaries(t *testing.T) {
	previousOpen := openTelegramAccount
	previousOwned := ownedTelegramBots
	previousCreate := createRemoteProjectBot
	previousRefresh := refreshRemoteProjectBot
	previousUpdate := updateRemoteBotInfo
	previousDelete := deleteRemoteTelegramBot
	t.Cleanup(func() {
		openTelegramAccount = previousOpen
		ownedTelegramBots = previousOwned
		createRemoteProjectBot = previousCreate
		refreshRemoteProjectBot = previousRefresh
		updateRemoteBotInfo = previousUpdate
		deleteRemoteTelegramBot = previousDelete
	})

	root, err := os.MkdirTemp("/tmp", "tgbot-admin-crud-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("TGBOT_PROFILE_DIR", "")
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "bots.json")
	data, err := json.Marshal(config.Config{DataDir: dataDir})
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
	if err := vault.Save("application", account.App{ID: 123, Hash: "0123456789abcdef0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	manager := managedbot.Manager{OwnerID: 7, ID: 999}
	if err := vault.Save("manager", manager); err != nil {
		t.Fatal(err)
	}
	openTelegramAccount = func(context.Context, *credentials.Vault, account.App, user.Authenticator) (account.Session, error) {
		return adminSession{id: 7}, nil
	}
	ownedTelegramBots = func(context.Context, managedbot.API) ([]*tg.User, error) { return nil, nil }
	target := &tg.User{ID: 101, Bot: true, Username: "child_bot", AccessHash: 123}
	ownedCalls := 0
	ownedTelegramBots = func(context.Context, managedbot.API) ([]*tg.User, error) {
		ownedCalls++
		if ownedCalls == 2 || ownedCalls == 3 {
			return []*tg.User{target}, nil
		}
		return nil, nil
	}
	created := false
	createRemoteProjectBot = func(_ context.Context, gotManager managedbot.Manager, _ managedbot.API, _ []*tg.User, owner int64, name, username string, reserve func() error) (*tg.User, error) {
		created = true
		if reserve == nil {
			t.Fatal("creation reservation was not provided")
		}
		if err := reserve(); err != nil {
			t.Fatal(err)
		}
		if gotManager.ID != 999 || owner != 7 || name != "Child" || username != "child_bot" {
			t.Fatalf("create args manager=%+v owner=%d name=%q username=%q", gotManager, owner, name, username)
		}
		return &tg.User{ID: 101, Bot: true, Username: "child_bot"}, nil
	}
	refreshRemoteProjectBot = func(_ context.Context, gotManager managedbot.Manager, bots []*tg.User, owner, id int64) (string, error) {
		if gotManager.ID != 999 || owner != 7 || id != 101 || len(bots) != 1 || bots[0].ID != 101 {
			t.Fatalf("refresh args manager=%+v bots=%+v owner=%d id=%d", gotManager, bots, owner, id)
		}
		return "101:child-token", nil
	}
	if err := admin("create", []string{"--config", configPath, "--bot", "child", "--name", "Child", "--username", "child_bot", "--provider", "codex"}); err != nil {
		t.Fatalf("mocked create: %v", err)
	}
	if !created {
		t.Fatal("admin create did not call the remote creation boundary")
	}
	projects, err := config.Projects(vault)
	if err != nil || len(projects) != 1 || projects[0].Profile.TelegramID != 101 || projects[0].Token != "101:child-token" {
		t.Fatalf("created project = %#v, %v", projects, err)
	}

	if err := admin("update", []string{"--config", configPath, "--bot", "child", "--name", "Renamed", "--manager"}); err != nil {
		t.Fatalf("mocked update: %v", err)
	}
	projects, err = config.Projects(vault)
	if err != nil || len(projects) != 1 || projects[0].Profile.Name != "Renamed" || !projects[0].Profile.Manager {
		t.Fatalf("updated project = %#v, %v", projects, err)
	}

	var remoteName, remoteAbout, remoteDescription string
	updateRemoteBotInfo = func(_ context.Context, _ interface {
		BotsSetBotInfo(context.Context, *tg.BotsSetBotInfoRequest) (bool, error)
	}, bots []*tg.User, id int64, name, about, description string, changed map[string]bool) error {
		if len(bots) != 1 || bots[0].ID != target.ID || id != target.ID || !changed["telegram-name"] {
			t.Fatalf("remote update target=%+v id=%d changed=%+v", bots, id, changed)
		}
		remoteName, remoteAbout, remoteDescription = name, about, description
		return nil
	}
	if err := admin("update", []string{"--config", configPath, "--bot", "child", "--telegram-name", "Telegram Child"}); err != nil {
		t.Fatalf("mocked Telegram profile update: %v", err)
	}
	if remoteName != "Telegram Child" || remoteAbout != "" || remoteDescription != "" {
		t.Fatalf("remote update values = %q, %q, %q", remoteName, remoteAbout, remoteDescription)
	}

	deleted := ""
	deleteRemoteTelegramBot = func(_ context.Context, _ *tg.Client, username string) error { deleted = username; return nil }
	if err := admin("delete", []string{"--config", configPath, "--bot", "child", "--telegram", "--confirm", "@child_bot"}); err != nil {
		t.Fatalf("mocked Telegram delete: %v", err)
	}
	if deleted != "child_bot" {
		t.Fatalf("deleted username = %q", deleted)
	}
	projects, err = config.Projects(vault)
	if err != nil || len(projects) != 0 {
		t.Fatalf("projects after deletion = %#v, %v", projects, err)
	}
}

func TestSaveHandlesSupervisorOutcomesAndRegistryValidation(t *testing.T) {
	previous := controlBotSupervisor
	t.Cleanup(func() { controlBotSupervisor = previous })
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	project := config.Project{Profile: config.BotConfig{ID: "child", Name: "Child", TelegramID: 101, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "workspace")}, Username: "child_bot", ManagerID: 99, Token: "101:child-token"}
	for _, test := range []struct {
		name    string
		result  controlResult
		err     error
		wantErr string
	}{
		{name: "service absent", err: os.ErrNotExist},
		{name: "running", result: controlResult{Bots: []supervisor.Status{{ID: "child", State: "running"}}}},
		{name: "failed runtime", result: controlResult{Bots: []supervisor.Status{{ID: "child", State: "failed", Error: "bad config"}}}, wantErr: "状态 failed"},
		{name: "missing status", result: controlResult{Bots: []supervisor.Status{{ID: "other", State: "running"}}}, wantErr: "核对服务配置路径"},
		{name: "control failure", err: errors.New("socket failure"), wantErr: "重载失败"},
	} {
		t.Run(test.name, func(t *testing.T) {
			controlBotSupervisor = func(string, string, string) (controlResult, error) { return test.result, test.err }
			err := save(vault, filepath.Join(root, test.name), []config.Project{project}, "child")
			if test.wantErr == "" && err != nil {
				t.Fatalf("save error = %v", err)
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("save error = %v, want %q", err, test.wantErr)
			}
		})
	}
	if err := save(vault, filepath.Join(root, "invalid"), []config.Project{{Profile: config.BotConfig{ID: "invalid"}}}, "invalid"); err == nil {
		t.Fatal("saved an invalid project registry")
	}
}

func TestParseDeleteRequiresProjectAndRemoteConfirmation(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{name: "local removal", args: []string{"--bot", "sample"}},
		{name: "remote removal requires username confirmation", args: []string{"--bot", "sample", "--telegram"}, wantErr: true},
		{name: "remote removal with confirmation", args: []string{"--bot", "sample", "--telegram", "--confirm", "@sample_bot"}},
		{name: "confirmation is remote only", args: []string{"--bot", "sample", "--confirm", "@sample_bot"}, wantErr: true},
		{name: "project is required", args: nil, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parse("delete", test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parse(delete, %v) error = %v, wantErr %v", test.args, err, test.wantErr)
			}
		})
	}
}

func TestParseUpdateRequiresMutableField(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{name: "missing project", args: []string{"--name", "New name"}, wantErr: true},
		{name: "no fields", args: []string{"--bot", "sample"}, wantErr: true},
		{name: "provider update", args: []string{"--bot", "sample", "--provider", "pi"}},
		{name: "explicitly clear model", args: []string{"--bot", "sample", "--model="}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parse("update", test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parse(update, %v) error = %v, wantErr %v", test.args, err, test.wantErr)
			}
		})
	}
}

func TestParseManagerBotToggle(t *testing.T) {
	manager, err := parse("update", []string{"--bot", "sample", "--manager"})
	if err != nil || !manager.profile.Manager {
		t.Fatalf("enable manager = %+v, error = %v", manager.profile.Manager, err)
	}
	disabled, err := parse("update", []string{"--bot", "sample", "--no-manager"})
	if err != nil || !disabled.disableManager || !disabled.changed["no-manager"] {
		t.Fatalf("disable manager = %+v, error = %v", disabled, err)
	}
	if _, err := parse("update", []string{"--bot", "sample", "--manager", "--no-manager"}); err == nil {
		t.Fatal("conflicting manager flags unexpectedly succeeded")
	}
}

func TestExternalBotIsRejectedBeforeAccountAccess(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("TGBOT_PROFILE_DIR", root)
	path := filepath.Join(root, "bots.json")
	if err := config.Init(path); err != nil {
		t.Fatal(err)
	}
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := config.Project{Profile: config.BotConfig{ID: "external", TelegramID: 123, OwnerID: 7}, Username: "external_bot", ManagerID: 456}
	if err := vault.Save("projects", []config.Project{legacy}); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"owned", "list"} {
		if err := admin(command, []string{"--config", path}); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"show"}, {"update", "--telegram-name", "Other"}, {"refresh"}, {"delete"}, {"delete", "--telegram", "--confirm", "@external_bot"},
	} {
		err := admin(args[0], append([]string{"--config", path, "--bot", "external"}, args[1:]...))
		if err == nil || !strings.Contains(err.Error(), "external") {
			t.Errorf("%s should reject the target locally, got %v", args[0], err)
		}
	}
	for _, command := range []string{"import", "manager"} {
		if _, err := parse(command, []string{"--bot", "@external_bot"}); err == nil {
			t.Errorf("accepted %s --bot for an external bot", command)
		}
	}
}

func TestLocalUpdateRemoveRegisterAndSaveMethods(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "tgbot-admin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("TGBOT_PROFILE_DIR", "")
	cfg := config.Config{DataDir: filepath.Join(root, "data")}
	configPath := filepath.Join(root, "bots.json")
	if err := config.Init(configPath); err != nil {
		t.Fatal(err)
	}
	vault, err := credentials.Open(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	project := config.Project{Profile: config.BotConfig{ID: "child", Name: "Child", TelegramID: 101, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "workspace")}, Username: "child_bot", ManagerID: 99, Token: "101:token"}
	projects := []config.Project{project}
	if err := config.SaveProjects(vault, projects); err != nil {
		t.Fatal(err)
	}
	o := options{profile: config.BotConfig{ID: "child", Name: "Renamed", Soul: "new instructions", Provider: "pi", Model: "pi-model", Workspace: filepath.Join(root, "new-workspace")}, changed: map[string]bool{"name": true, "soul": true, "provider": true, "model": true, "workspace": true}}
	if err := o.update(context.Background(), vault, cfg, nil, nil, projects, 0); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Projects(vault)
	if err != nil || len(saved) != 1 {
		t.Fatalf("saved project = %#v, %v", saved, err)
	}
	profile := saved[0].Profile
	if profile.Name != "Renamed" || profile.Soul != "new instructions" || profile.Provider != "pi" || profile.Model != "pi-model" || profile.Workspace != o.profile.Workspace {
		t.Fatalf("updated profile = %#v", profile)
	}
	if err := (&options{profile: config.BotConfig{ID: "child", Name: "  "}, changed: map[string]bool{"name": true}}).update(context.Background(), vault, cfg, nil, nil, saved, 0); err == nil || !strings.Contains(err.Error(), "名称") {
		t.Fatalf("blank local name update = %v", err)
	}
	if err := (&options{profile: config.BotConfig{ID: "child"}, changed: map[string]bool{"workspace": true}}).update(context.Background(), vault, cfg, nil, nil, saved, 0); err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Fatalf("blank workspace update = %v", err)
	}
	if err := (&options{profile: config.BotConfig{ID: "child"}}).remove(context.Background(), vault, cfg, nil, nil, saved, 0); err != nil {
		t.Fatal(err)
	}
	if projects, err := config.Projects(vault); err != nil || len(projects) != 0 {
		t.Fatalf("projects after local remove = %#v, %v", projects, err)
	}
	if err := (&options{profile: config.BotConfig{ID: "missing"}}).register(context.Background(), vault, cfg, nil, nil, nil, -1); err == nil || !strings.Contains(err.Error(), "tgbot manager") {
		t.Fatalf("missing manager error = %v", err)
	}
	if err := save(vault, cfg.DataDir, []config.Project{project}, "child"); err != nil {
		t.Fatal(err)
	}
	registered, err := config.Projects(vault)
	if err != nil || len(registered) != 1 {
		t.Fatalf("restored project = %#v, %v", registered, err)
	}
	remoteRemoval := options{profile: config.BotConfig{ID: "child"}, telegram: true, username: "wrong_bot"}
	if err := remoteRemoval.remove(context.Background(), vault, cfg, nil, nil, registered, 0); err == nil || !strings.Contains(err.Error(), "confirm must exactly match") {
		t.Fatalf("remote removal accepted a different confirmation: %v", err)
	}
	if err := vault.Save("manager", managedbot.Manager{OwnerID: 7, ID: 999, Token: "999:manager-token"}); err != nil {
		t.Fatal(err)
	}
	invalidProfile := config.BotConfig{ID: "new-child", Name: "New child", Provider: "unknown", Workspace: filepath.Join(root, "new-workspace")}
	if err := (&options{profile: invalidProfile}).register(context.Background(), vault, cfg, adminSession{id: 7}, nil, nil, -1); err == nil || !strings.Contains(err.Error(), "unsupported provider") {
		t.Fatalf("registration accepted unsupported provider: %v", err)
	}
	if err := (&options{profile: config.BotConfig{ID: "child"}}).register(context.Background(), vault, cfg, nil, nil, registered, 0); err == nil || !strings.Contains(err.Error(), "Manager") {
		t.Fatalf("registration accepted mismatched Manager record: %v", err)
	}
	remoteRemoval.username = "@child_bot"
	if err := remoteRemoval.remove(context.Background(), vault, cfg, nil, nil, registered, 0); err != nil {
		t.Fatalf("remote cleanup for missing Telegram Bot: %v", err)
	}
	if remaining, err := config.Projects(vault); err != nil || len(remaining) != 0 {
		t.Fatalf("project cleanup after missing Telegram Bot = %#v, %v", remaining, err)
	}
	if err := reportProjects(nil, cfg, "list", ""); err != nil {
		t.Fatal(err)
	}
	if err := reportProjects([]config.Project{project}, cfg, "show", "child"); err != nil {
		t.Fatal(err)
	}
	if err := reportProjects(nil, cfg, "show", "missing"); err == nil {
		t.Fatal("show accepted unknown project")
	}
}

func TestRegisterCanRefreshCreatedBotAfterInitialTokenLookupFailure(t *testing.T) {
	previousCreate, previousRefresh, previousControl := createRemoteProjectBot, refreshRemoteProjectBot, controlBotSupervisor
	t.Cleanup(func() {
		createRemoteProjectBot, refreshRemoteProjectBot, controlBotSupervisor = previousCreate, previousRefresh, previousControl
	})
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	manager := managedbot.Manager{OwnerID: 7, ID: 999}
	if err := vault.Save("manager", manager); err != nil {
		t.Fatal(err)
	}
	createCalls, refreshCalls := 0, 0
	createRemoteProjectBot = func(_ context.Context, got managedbot.Manager, _ managedbot.API, _ []*tg.User, owner int64, _, _ string, reserve func() error) (*tg.User, error) {
		createCalls++
		if reserve == nil {
			t.Fatal("creation reservation was not provided")
		}
		if err := reserve(); err != nil {
			t.Fatal(err)
		}
		if got.ID != manager.ID || owner != manager.OwnerID {
			t.Fatalf("create manager/owner = %+v/%d", got, owner)
		}
		return &tg.User{ID: 101, Bot: true, Username: "child_bot"}, nil
	}
	refreshRemoteProjectBot = func(_ context.Context, got managedbot.Manager, bots []*tg.User, owner, id int64) (string, error) {
		refreshCalls++
		if got.ID != manager.ID || owner != manager.OwnerID || id != 101 {
			t.Fatalf("refresh manager/owner/id = %+v/%d/%d", got, owner, id)
		}
		if refreshCalls == 1 {
			return "", errors.New("temporary token lookup failure")
		}
		if len(bots) != 1 || bots[0].ID != id {
			t.Fatalf("retry Bot list = %+v", bots)
		}
		return "101:child-token", nil
	}
	controlBotSupervisor = func(string, string, string) (controlResult, error) { return controlResult{}, os.ErrNotExist }
	cfg := config.Config{DataDir: filepath.Join(root, "data")}
	profile := config.BotConfig{ID: "child", Name: "Child", Provider: "codex", Workspace: filepath.Join(root, "workspace")}
	create := options{profile: profile, username: "child_bot"}
	if err := create.register(context.Background(), vault, cfg, adminSession{id: 7}, nil, nil, -1); err == nil || !strings.Contains(err.Error(), "temporary token lookup failure") {
		t.Fatalf("initial create error = %v", err)
	}
	projects, err := config.Projects(vault)
	if err != nil || len(projects) != 1 || projects[0].Profile.TelegramID != 101 || projects[0].Token != "" {
		t.Fatalf("creation receipt after token failure = %#v, %v", projects, err)
	}
	refresh := options{profile: projects[0].Profile}
	if err := refresh.register(context.Background(), vault, cfg, adminSession{id: 7}, []*tg.User{{ID: 101, Bot: true, Username: "child_bot"}}, projects, 0); err != nil {
		t.Fatalf("refresh retry = %v", err)
	}
	projects, err = config.Projects(vault)
	if err != nil || len(projects) != 1 || projects[0].Token != "101:child-token" {
		t.Fatalf("refreshed project = %#v, %v", projects, err)
	}
	if createCalls != 1 || refreshCalls != 2 {
		t.Fatalf("create calls = %d, refresh calls = %d", createCalls, refreshCalls)
	}
	var saved managedbot.Manager
	if err := vault.Load("manager", &saved); err != nil || len(saved.CreateAttempts) != 1 {
		t.Fatalf("creation followed by token refresh used %d slots, error = %v", len(saved.CreateAttempts), err)
	}
}

func TestAdminLocalUpdateAndDeleteWorkWithoutTelegramConnection(t *testing.T) {
	previousOpen, previousControl := openTelegramAccount, controlBotSupervisor
	t.Cleanup(func() {
		openTelegramAccount = previousOpen
		controlBotSupervisor = previousControl
	})
	openTelegramAccount = func(context.Context, *credentials.Vault, account.App, user.Authenticator) (account.Session, error) {
		return nil, errors.New("telegram offline")
	}
	controlBotSupervisor = func(string, string, string) (controlResult, error) {
		return controlResult{}, os.ErrNotExist
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("TGBOT_PROFILE_DIR", "")
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "bots.json")
	raw, _ := json.Marshal(config.Config{DataDir: dataDir})
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	vault, err := credentials.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	project := config.Project{
		Profile:  config.BotConfig{ID: "offline", Name: "Offline", TelegramID: 101, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "ws")},
		Username: "offline_bot", ManagerID: 99, Token: "101:token",
	}
	if err := config.SaveProjects(vault, []config.Project{project}); err != nil {
		t.Fatal(err)
	}
	if err := admin("update", []string{"--config", configPath, "--bot", "offline", "--model", "gpt-5", "--manager"}); err != nil {
		t.Fatalf("local-only update failed offline: %v", err)
	}
	if err := admin("delete", []string{"--config", configPath, "--bot", "offline"}); err != nil {
		t.Fatalf("local-only delete failed offline: %v", err)
	}
	projects, err := config.Projects(vault)
	if err != nil || len(projects) != 0 {
		t.Fatalf("projects after local offline delete = %#v, %v", projects, err)
	}
}
