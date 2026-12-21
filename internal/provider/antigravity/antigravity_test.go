package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"tgbot/internal/provider"
)

func TestTurnFallsBackToFreshSessionWhenResumeIsRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a Python script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "agy")
	scriptPath := filepath.Join("testdata", "fake_agy.py")
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, script, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := New("").Turn(context.Background(), provider.TurnInput{
		Prompt:  "continue",
		History: "Earlier user and assistant turns",
		CWD:     t.TempDir(),
		Cursor:  json.RawMessage(`"expired-session"`),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "ACP recovered with history" {
		t.Fatalf("text = %q", result.Text)
	}
	if string(result.Cursor) != `"fresh-session"` {
		t.Fatalf("cursor = %s", result.Cursor)
	}
	if result.Usage == nil || result.Usage.InputTokens != 31 || result.Usage.OutputTokens != 7 {
		t.Fatalf("usage = %+v", result.Usage)
	}
}

func TestACPMCPServersUseRequiredStdioShape(t *testing.T) {
	servers, err := acpMCPServers([]provider.MCPServer{{Name: "filesystem", Command: os.Args[0], Args: []string{"--serve"}, Env: map[string]string{"MODE": "read-only"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].Stdio == nil {
		t.Fatalf("ACP MCP servers = %#v", servers)
	}
	if servers[0].Stdio.Name != "filesystem" || servers[0].Stdio.Args[0] != "--serve" || servers[0].Stdio.Env[0].Name != "MODE" {
		t.Fatalf("ACP stdio config = %#v", servers[0].Stdio)
	}
}

func TestTurnSetsRequestedModelThroughACP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a Python script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "agy")
	script, err := os.ReadFile(filepath.Join("testdata", "fake_agy.py"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, script, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := New("").Turn(context.Background(), provider.TurnInput{
		Prompt: "continue",
		CWD:    t.TempDir(),
		Model:  "gemini-4-carbon",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "ACP recovered with history" {
		t.Fatalf("text = %q", result.Text)
	}
}

func TestModelsReadsACPModelConfiguration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a Python script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "agy")
	script, err := os.ReadFile(filepath.Join("testdata", "fake_agy.py"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, script, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	models, err := New("").Models(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "default-model" || models[1].ID != "gemini-4-carbon" {
		t.Fatalf("models = %#v", models)
	}
}

func TestLiveAuthenticatedTurn(t *testing.T) {
	if os.Getenv("TGBOT_LIVE_ANTIGRAVITY_TEST") != "1" {
		t.Skip("set TGBOT_LIVE_ANTIGRAVITY_TEST=1 to run an authenticated Antigravity smoke test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	result, err := New("").Turn(ctx, provider.TurnInput{Prompt: "Reply with the single word READY. Do not use tools or modify files.", CWD: t.TempDir(), Model: os.Getenv("TGBOT_LIVE_AGY_MODEL")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text == "" {
		t.Fatal("Antigravity returned an empty reply")
	}
}

func TestLiveModelCatalog(t *testing.T) {
	if os.Getenv("TGBOT_LIVE_ANTIGRAVITY_TEST") != "1" {
		t.Skip("set TGBOT_LIVE_ANTIGRAVITY_TEST=1 to query Antigravity ACP model options")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	models, err := New("").Models(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) == 0 {
		t.Fatal("Antigravity ACP returned an empty model catalog")
	}
}

func TestClientRecordsACPReportedSessionCost(t *testing.T) {
	client := &client{}
	notification := acp.SessionNotification{Update: acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{Cost: &acp.Cost{Amount: 1.23, Currency: "USD"}}}}
	if err := client.SessionUpdate(context.Background(), notification); err != nil {
		t.Fatal(err)
	}
	if client.usage == nil || client.usage.Cost != 1.23 || client.usage.Currency != "USD" || !client.usage.CostIsCumulative {
		t.Fatalf("usage = %+v", client.usage)
	}
}

func TestClientReportsACPToolLifecycle(t *testing.T) {
	var events []provider.Event
	client := &client{events: func(event provider.Event) { events = append(events, event) }, toolNames: make(map[acp.ToolCallId]string)}
	start := acp.SessionNotification{Update: acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "call-1", Title: "Read file", Name: ptr("read_file"), Status: acp.ToolCallStatusPending}}}
	if err := client.SessionUpdate(context.Background(), start); err != nil {
		t.Fatal(err)
	}
	update := acp.SessionNotification{Update: acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{ToolCallId: "call-1", Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock("file contents"))}), Status: acp.PatchSet(acp.ToolCallStatusCompleted)}}}
	if err := client.SessionUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[0].Kind != "tool" || events[0].Tool != "read_file" || events[1].Kind != "tool_output" || events[1].Text != "file contents" || events[2].Kind != "tool_done" || events[2].Failed {
		t.Fatalf("events = %+v", events)
	}
}
