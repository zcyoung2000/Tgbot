package provider

import (
	"os/exec"
	"strings"
)

// CanonicalName accepts CLI aliases and keeps persisted state stable.
func CanonicalName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "codex":
		return "codex"
	case "claude", "claude-code", "claudecode":
		return "claude"
	case "codebuddy", "code-buddy", "codebuddy-code":
		return "codebuddy"
	case "pi":
		return "pi"
	case "agy", "antigravity", "antigravity-cli":
		return "antigravity"
	default:
		return ""
	}
}

// CommandName returns the CLI executable name for a provider name or alias.
func CommandName(name string) string {
	switch CanonicalName(name) {
	case "codex":
		return "codex"
	case "claude":
		return "claude"
	case "codebuddy":
		return "codebuddy"
	case "pi":
		return "pi"
	case "antigravity":
		return "agy"
	default:
		return ""
	}
}

// Available reports whether the provider's CLI binary is present on PATH.
func Available(name string) bool {
	command := CommandName(name)
	if command == "" {
		return false
	}
	_, err := exec.LookPath(command)
	return err == nil
}

func SupportedNames() []string {
	return []string{"codex", "claude", "codebuddy", "pi", "agy"}
}
