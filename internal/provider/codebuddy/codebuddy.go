package codebuddy

import "tgbot/internal/provider/claude"

type Provider struct {
	claude.StreamCLI
}

func New() *Provider {
	return &Provider{claude.StreamCLI{
		Command:        "codebuddy",
		DisplayName:    "CodeBuddy",
		PermissionArgs: []string{"--permission-mode", "bypassPermissions", "-y"},
		TurnUsageKey:   "codebuddy.ai/turnUsage",
	}}
}
