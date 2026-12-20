package main

import (
	"path/filepath"
	"strings"
	"testing"

	"tgbot/internal/config"
	"tgbot/internal/credentials"
)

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
