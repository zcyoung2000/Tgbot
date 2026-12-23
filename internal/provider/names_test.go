package provider

import "testing"

func TestCanonicalName(t *testing.T) {
	for input, expected := range map[string]string{
		"codex": "codex", "claude-code": "claude", "claude": "claude",
		"codebuddy": "codebuddy", "code-buddy": "codebuddy",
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

func TestSupportedNamesAreCanonicalAndIndependent(t *testing.T) {
	names := SupportedNames()
	if len(names) != 5 {
		t.Fatalf("supported names = %#v", names)
	}
	for _, name := range names {
		if CanonicalName(name) == "" {
			t.Errorf("unsupported name listed: %q", name)
		}
	}
	names[0] = "changed"
	if SupportedNames()[0] != "codex" {
		t.Fatal("SupportedNames returned shared mutable storage")
	}
}
