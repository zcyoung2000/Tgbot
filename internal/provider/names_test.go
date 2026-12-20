package provider

import "testing"

func TestCanonicalName(t *testing.T) {
	for input, expected := range map[string]string{
		"codex": "codex", "claude-code": "claude", "claude": "claude",
		"pi": "pi", "agy": "antigravity", "antigravity": "antigravity",
	} {
		if got := CanonicalName(input); got != expected {
			t.Errorf("CanonicalName(%q) = %q, want %q", input, got, expected)
		}
	}
	if CanonicalName("unknown") != "" {
		t.Fatal("unknown provider was accepted")
	}
}
