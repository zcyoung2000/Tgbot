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

func TestStoreUpdateUpsertLibraryAndHelpers(t *testing.T) {
	globalDir := t.TempDir()
	localDir := t.TempDir()
	globalStore := NewStore(globalDir)
	localStore := NewStore(localDir)
	disabledStore := NewDisabledStore(localDir)

	if err := globalStore.Add(Server{Name: "shared", Command: "npx", Args: []string{"-y", "shared"}}); err != nil {
		t.Fatal(err)
	}
	if err := globalStore.Add(Server{Name: "remote", Transport: TransportHTTP, URL: "https://example.com/mcp", Headers: map[string]string{"Authorization": "Bearer @env:MCP_REMOTE_TOK"}}); err != nil {
		t.Fatal(err)
	}
	if err := localStore.Add(Server{Name: "shared", Command: "node", Args: []string{"local.js"}, Env: map[string]string{"SECRET": "raw-literal", "REF": "@env:MCP_OPT_KEY"}}); err != nil {
		t.Fatal(err)
	}
	if err := localStore.Update("shared", Server{Name: "shared", Command: "node", Args: []string{"local-v2.js"}, Env: map[string]string{"SECRET": "raw-literal", "REF": "@env:MCP_OPT_KEY"}}); err != nil {
		t.Fatal(err)
	}
	if created, err := localStore.Upsert(Server{Name: "shared", Command: "node", Args: []string{"local-v3.js"}, Env: map[string]string{"SECRET": "raw-literal", "REF": "@env:MCP_OPT_KEY"}}); err != nil || created {
		t.Fatalf("expected update on upsert: created=%v err=%v", created, err)
	}
	if err := disabledStore.SetEnabled("remote", false); err != nil {
		t.Fatal(err)
	}
	disabled, _ := disabledStore.Load()
	lib := NewLibrary(globalStore, localStore, disabled)
	entries, err := lib.List()
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %+v, err = %v", entries, err)
	}
	var sawRemote, sawShared bool
	for _, e := range entries {
		if e.Name == "remote" {
			sawRemote = true
			if e.Source != "global" || !e.Disabled {
				t.Fatalf("unexpected remote entry: %+v", e)
			}
		}
		if e.Name == "shared" {
			sawShared = true
			if e.Source != "bot" || !e.OverridesGlobal || e.Args[0] != "local-v3.js" {
				t.Fatalf("unexpected shared entry: %+v", e)
			}
		}
	}
	if !sawRemote || !sawShared {
		t.Fatalf("missing expected entries: %+v", entries)
	}
	enabled, err := lib.ListEnabled()
	if err != nil || len(enabled) != 1 || enabled[0].Name != "shared" {
		t.Fatalf("enabled = %+v, err = %v", enabled, err)
	}

	// MaskSecrets and MergePreservedSecrets.
	masked := MaskSecrets(Server{Name: "shared", Command: "node", Env: map[string]string{"SECRET": "raw-literal", "REF": "@env:MCP_OPT_KEY"}})
	if masked.Env["SECRET"] != MaskedValue || masked.Env["REF"] != "@env:MCP_OPT_KEY" {
		t.Fatalf("masked env = %+v", masked.Env)
	}
	prev := Server{Name: "shared", Command: "node", Env: map[string]string{"SECRET": "raw-literal"}}
	merged := MergePreservedSecrets(prev, Server{Name: "shared", Command: "node", Env: map[string]string{"SECRET": MaskedValue}})
	if merged.Env["SECRET"] != "raw-literal" {
		t.Fatalf("expected preserved secret, got %+v", merged.Env)
	}

	// CheckEnvRefs & Resolve inline header @env.
	t.Setenv("MCP_REMOTE_TOK", "tok-123")
	checks := CheckEnvRefs(Server{Name: "remote", Transport: TransportHTTP, URL: "https://example.com/mcp", Headers: map[string]string{"Authorization": "Bearer @env:MCP_REMOTE_TOK", "X-Miss": "@env:MISSING_XYZ", "X-Blk": "@env:TGBOT_API_HASH"}})
	if len(checks) != 3 {
		t.Fatalf("expected 3 env checks, got %+v", checks)
	}
	resolved, err := Resolve([]Server{{Name: "remote", Transport: TransportHTTP, URL: "https://example.com/mcp", Headers: map[string]string{"Authorization": "Bearer @env:MCP_REMOTE_TOK"}}})
	if err != nil || resolved[0].Headers["Authorization"] != "Bearer tok-123" {
		t.Fatalf("resolved header = %+v, err = %v", resolved, err)
	}
}

func TestParseImportJSONFormats(t *testing.T) {
	claudeJSON := `{"mcpServers":{"fs":{"command":"npx","args":["-y","@modelcontextprotocol/server-filesystem","/tmp"]},"ctx":{"type":"streamable-http","url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer @env:CTX_TOK"}}}}`
	servers, err := ParseImportJSON(claudeJSON)
	if err != nil || len(servers) != 2 {
		t.Fatalf("claude import = %+v, err = %v", servers, err)
	}
	if servers[0].Name != "ctx" || servers[0].Transport != TransportHTTP {
		t.Fatalf("unexpected remote server: %+v", servers[0])
	}
	vscodeJSON := `{"servers":{"events":{"url":"https://mcp.example.com/sse"}}}`
	servers, err = ParseImportJSON(vscodeJSON)
	if err != nil || len(servers) != 1 || servers[0].Transport != TransportSSE {
		t.Fatalf("vscode import = %+v, err = %v", servers, err)
	}
	arrayJSON := `[{"name":"one","command":"echo"}]`
	servers, err = ParseImportJSON(arrayJSON)
	if err != nil || len(servers) != 1 || servers[0].Name != "one" {
		t.Fatalf("array import = %+v, err = %v", servers, err)
	}
	singleJSON := `{"name":"solo","url":"https://example.com/api","http_headers":{"X-Key":"v"}}`
	servers, err = ParseImportJSON(singleJSON)
	if err != nil || len(servers) != 1 || servers[0].Headers["X-Key"] != "v" {
		t.Fatalf("single import = %+v, err = %v", servers, err)
	}
}
