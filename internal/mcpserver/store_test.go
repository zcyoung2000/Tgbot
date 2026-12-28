package mcpserver

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoreAddListDeleteAndPrivatePermissions(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	server := Server{Name: "filesystem", Command: "npx", Args: []string{"-y", "server-filesystem", "/tmp"}, Env: map[string]string{"API_KEY": "$TEST_MCP_KEY"}}
	if err := store.Add(server); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(server); err == nil {
		t.Fatal("duplicate MCP server unexpectedly succeeded")
	}
	servers, err := store.List()
	if err != nil || len(servers) != 1 || servers[0].Name != server.Name {
		t.Fatalf("servers = %#v, error = %v", servers, err)
	}
	info, err := os.Stat(filepath.Join(root, "mcp-servers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("MCP config permissions = %v", info.Mode().Perm())
	}
	if err := store.Delete(server.Name); err != nil {
		t.Fatal(err)
	}
	if servers, err := store.List(); err != nil || len(servers) != 0 {
		t.Fatalf("servers after delete = %#v, error = %v", servers, err)
	}
}

func TestResolveEnvironmentReferencesWithoutChangingStoredConfig(t *testing.T) {
	t.Setenv("TEST_MCP_KEY", "secret-value")
	servers := []Server{{Name: "service", Command: "server", Env: map[string]string{"API_KEY": "$TEST_MCP_KEY", "MODE": "read-only"}}}
	resolved, err := Resolve(servers)
	if err != nil {
		t.Fatal(err)
	}
	if resolved[0].Env["API_KEY"] != "secret-value" || resolved[0].Env["MODE"] != "read-only" {
		t.Fatalf("resolved env = %#v", resolved[0].Env)
	}
	if servers[0].Env["API_KEY"] != "$TEST_MCP_KEY" {
		t.Fatalf("stored reference changed to %q", servers[0].Env["API_KEY"])
	}
	if _, err := Resolve([]Server{{Name: "service", Command: "server", Env: map[string]string{"API_KEY": "$MISSING_TEST_MCP_KEY"}}}); err == nil {
		t.Fatal("missing environment variable unexpectedly resolved")
	}
}

func TestMCPValidationAndMalformedConfiguration(t *testing.T) {
	store := NewStore(t.TempDir())
	for _, server := range []Server{
		{Name: "bad name", Command: "server"},
		{Name: "server", Command: "   "},
		{Name: "server", Command: "server\x00"},
		{Name: "server", Command: "server", Args: []string{"bad\x00arg"}},
		{Name: "server", Command: "server", Env: map[string]string{"BAD-NAME": "value"}},
		{Name: "server", Command: "server", Env: map[string]string{"GOOD": "bad\x00value"}},
	} {
		if err := store.Add(server); err == nil {
			t.Errorf("accepted invalid MCP server %#v", server)
		}
	}
	if err := store.Delete("missing"); err == nil {
		t.Fatal("deleted missing MCP server")
	}
	root := t.TempDir()
	path := filepath.Join(root, "mcp-servers.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(root).List(); err == nil {
		t.Fatal("accepted malformed MCP configuration")
	}
}

func TestStoreRejectsUnreadableConfigAndCannotCreateParent(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "mcp-servers.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(root).List(); err == nil {
		t.Fatal("read directory as MCP config")
	}
	blockedRoot := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedRoot, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewStore(filepath.Join(blockedRoot, "nested"))
	if err := store.Add(Server{Name: "files", Command: "server"}); err == nil {
		t.Fatal("wrote MCP config below a regular file")
	}
}

func TestStoreCannotReplaceDirectoryWithConfigFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "mcp-servers.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := NewStore(root).Add(Server{Name: "files", Command: "server"}); err == nil {
		t.Fatal("replaced a directory with an MCP configuration file")
	}
}

func TestResolveSupportsAtEnvAndDollarReferencesAndRejectsInvalidReferences(t *testing.T) {
	t.Setenv("MCP_SECRET", "secret")
	resolved, err := Resolve([]Server{{Name: "service", Command: "server", Env: map[string]string{"A": "@env:MCP_SECRET", "B": "$MCP_SECRET", "C": "literal"}}})
	if err != nil || resolved[0].Env["A"] != "secret" || resolved[0].Env["B"] != "secret" || resolved[0].Env["C"] != "literal" {
		t.Fatalf("resolved = %#v, error = %v", resolved, err)
	}
	for _, value := range []string{"@env:BAD-NAME", "@env:MISSING_MCP_SECRET"} {
		if _, err := Resolve([]Server{{Name: "service", Command: "server", Env: map[string]string{"A": value}}}); err == nil {
			t.Errorf("accepted invalid env reference %q", value)
		}
	}
	withoutEnv, err := Resolve([]Server{{Name: "service", Command: "server"}})
	if err != nil || withoutEnv[0].Env != nil {
		t.Fatalf("nil env changed: %#v, %v", withoutEnv, err)
	}
}

func TestResolveAllowsLiteralDollarSecretsAndBlocksInternalTgbotEnvVars(t *testing.T) {
	t.Setenv("TGBOT_API_HASH", "top-secret-hash")
	resolved, err := Resolve([]Server{{Name: "service", Command: "server", Env: map[string]string{
		"HASH":    "$2a$10$abcdefghijklmnopqrstuv",
		"ESCAPED": "$$LITERAL_VAR",
	}}})
	if err != nil {
		t.Fatalf("literal $ values failed: %v", err)
	}
	if resolved[0].Env["HASH"] != "$2a$10$abcdefghijklmnopqrstuv" || resolved[0].Env["ESCAPED"] != "$LITERAL_VAR" {
		t.Fatalf("resolved = %#v", resolved[0].Env)
	}
	for _, ref := range []string{"@env:TGBOT_API_HASH", "$TGBOT_API_HASH"} {
		if _, err := Resolve([]Server{{Name: "service", Command: "server", Env: map[string]string{"LEAK": ref}}}); err == nil {
			t.Errorf("allowed blocked internal env var reference %q", ref)
		}
	}
}
