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
