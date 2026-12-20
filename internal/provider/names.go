package provider

import "strings"

// CanonicalName accepts CLI aliases and keeps persisted state stable.
func CanonicalName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "codex":
		return "codex"
	case "claude", "claude-code", "claudecode":
		return "claude"
	case "pi":
		return "pi"
	case "agy", "antigravity", "antigravity-cli":
		return "antigravity"
	default:
		return ""
	}
}

func SupportedNames() []string {
	return []string{"codex", "claude", "pi", "agy"}
}
