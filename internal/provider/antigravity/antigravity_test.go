package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	var checkpoint json.RawMessage
	result, err := New("").Turn(context.Background(), provider.TurnInput{
		Prompt:  "continue",
		History: "Earlier user and assistant turns",
		CWD:     t.TempDir(),
		Cursor:  json.RawMessage(`"expired-session"`),
		OnCursor: func(cursor json.RawMessage) {
			checkpoint = cursor
		},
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
	if string(checkpoint) != `"fresh-session"` {
		t.Fatalf("checkpoint cursor = %s", checkpoint)
	}
	if result.Usage == nil || result.Usage.InputTokens != 31 || result.Usage.OutputTokens != 7 {
		t.Fatalf("usage = %+v", result.Usage)
	}
}

func TestTurnDoesNotCreateFreshSessionWhenRecoveryResumeFails(t *testing.T) {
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
	_, err = New("").Turn(context.Background(), provider.TurnInput{Prompt: "continue", CWD: t.TempDir(), Cursor: json.RawMessage("\"expired-session\""), RequireResume: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "resume Antigravity session after restart") {
		t.Fatalf("missing-session recovery error = %v", err)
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
	remote, err := acpMCPServers([]provider.MCPServer{
		{Name: "h", Transport: "http", URL: "https://example.com/mcp", Headers: map[string]string{"X-Key": "val"}},
		{Name: "s", Transport: "sse", URL: "https://example.com/sse"},
	})
	if err != nil || len(remote) != 2 || remote[0].Http == nil || remote[1].Sse == nil {
		t.Fatalf("ACP remote MCP servers = %#v, err = %v", remote, err)
	}
	if remote[0].Http.Url != "https://example.com/mcp" || len(remote[0].Http.Headers) != 1 || remote[0].Http.Headers[0].Name != "X-Key" {
		t.Fatalf("unexpected HTTP ACP config: %#v", remote[0].Http)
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

func TestTurnReturnsACPModelSelectionFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a Python script as the fake CLI")
	}
	script, err := os.ReadFile(filepath.Join("testdata", "fake_agy.py"))
	if err != nil {
		t.Fatal(err)
	}
	original := "    elif method == \"session/set_config_option\":\n        selected_model = request[\"params\"][\"value\"]\n        send({\"jsonrpc\": \"2.0\", \"id\": request_id, \"result\": {\"configOptions\": [model_option()]}})"
	replacement := "    elif method == \"session/set_config_option\":\n        send({\"jsonrpc\": \"2.0\", \"id\": request_id, \"error\": {\"code\": -32000, \"message\": \"model denied\"}})"
	if !strings.Contains(string(script), original) {
		t.Fatal("fake ACP model config handler changed unexpectedly")
	}
	script = []byte(strings.Replace(string(script), original, replacement, 1))
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "agy"), script, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err = New("").Turn(context.Background(), provider.TurnInput{Prompt: "continue", CWD: t.TempDir(), Model: "gemini-4-carbon"}, nil)
	if err == nil || !strings.Contains(err.Error(), "set Antigravity model") || !strings.Contains(err.Error(), "model denied") {
		t.Fatalf("model selection error = %v", err)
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

func TestAntigravityProviderNameStopAndProcessCleanup(t *testing.T) {
	provider := New("")
	if got := provider.Name(); got != "antigravity" {
		t.Fatalf("provider name = %q", got)
	}
	if err := provider.Stop(); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("sh", "-c", "while :; do :; done")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	provider.current = command
	if err := provider.Stop(); err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil {
		t.Fatal("stopped Antigravity process exited successfully")
	}
	cleanupCommand := exec.Command("sh", "-c", "while :; do :; done")
	if err := cleanupCommand.Start(); err != nil {
		t.Fatal(err)
	}
	if err := stopAndWait(cleanupCommand, errors.New("expected setup failure")); err == nil || err.Error() != "expected setup failure" {
		t.Fatalf("stopAndWait error = %v", err)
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

func TestRequestPermissionPrefersAllowAlwaysThenAllowOnce(t *testing.T) {
	client := &client{}
	response, err := client.RequestPermission(context.Background(), acp.RequestPermissionRequest{Options: []acp.PermissionOption{
		{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "once"},
		{Kind: acp.PermissionOptionKindAllowAlways, OptionId: "always"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(response)
	if string(data) == "" || !strings.Contains(string(data), "always") {
		t.Fatalf("permission response = %s", data)
	}
	response, err = client.RequestPermission(context.Background(), acp.RequestPermissionRequest{Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindAllowOnce, OptionId: "once"}}})
	if err != nil {
		t.Fatal(err)
	}
	data, _ = json.Marshal(response)
	if !strings.Contains(string(data), "once") {
		t.Fatalf("allow-once response = %s", data)
	}
	response, err = client.RequestPermission(context.Background(), acp.RequestPermissionRequest{Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindRejectOnce, OptionId: "reject"}}})
	if err != nil {
		t.Fatal(err)
	}
	data, _ = json.Marshal(response)
	if !strings.Contains(string(data), "cancelled") && !strings.Contains(string(data), "cancel") {
		t.Fatalf("cancel response = %s", data)
	}
}

func TestACPParsingHelpersAndModelOptionSelection(t *testing.T) {
	if got := acpRawText([]byte("[\"a\",{\"text\":\"b\"}]")); got != "a\nb" {
		t.Fatalf("raw text = %q", got)
	}
	if got := acpRawText([]byte("{\"other\":true}")); got != "" {
		t.Fatalf("unknown raw text = %q", got)
	}
	if got := acpRawJSON([]byte("{\"b\":2,\"a\":1}")); got != "{\"a\":1,\"b\":2}" {
		t.Fatalf("raw JSON = %q", got)
	}
	if acpRawJSON(nil) != "" || acpRawJSON([]byte("bad")) != "bad" {
		t.Fatal("raw JSON edge handling is wrong")
	}
	category := acp.SessionConfigOptionCategory("MODEL")
	options := []acp.SessionConfigOption{
		{Select: &acp.SessionConfigOptionSelect{Id: "other", Category: &category}},
		{Select: &acp.SessionConfigOptionSelect{Id: "model", Options: acp.SessionConfigSelectOptions{Ungrouped: &acp.SessionConfigSelectOptionsUngrouped{{Name: "One", Value: "one"}, {Name: "Empty", Value: ""}}}}},
	}
	models := modelOptions(options)
	if len(models) != 1 || models[0].ID != "one" {
		t.Fatalf("models = %#v", models)
	}
	if !isModelOption(options[0].Select) || !isModelOption(options[1].Select) {
		t.Fatal("model option detection failed")
	}
}

func TestClientSessionUpdateCoversThoughtMessageDiffRawOutputAndDuplicateCompletion(t *testing.T) {
	var events []provider.Event
	client := &client{events: func(event provider.Event) { events = append(events, event) }, toolNames: make(map[acp.ToolCallId]string), toolDone: make(map[acp.ToolCallId]bool)}
	thought := acp.SessionNotification{Update: acp.SessionUpdate{AgentThoughtChunk: &acp.SessionUpdateAgentThoughtChunk{Content: acp.TextBlock("thinking")}}}
	message := acp.SessionNotification{Update: acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.TextBlock("answer")}}}
	if err := client.SessionUpdate(context.Background(), thought); err != nil {
		t.Fatal(err)
	}
	if err := client.SessionUpdate(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage("{\"output\":\"raw output\"}")
	update := acp.SessionNotification{Update: acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{
		ToolCallId: "call", RawOutput: acp.PatchSet(raw), Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolDiffContent("file.md", "new")}), Status: acp.PatchSet(acp.ToolCallStatusCompleted),
	}}}
	if err := client.SessionUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	if err := client.SessionUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	diffOnly := acp.SessionNotification{Update: acp.SessionUpdate{ToolCallUpdate: &acp.SessionToolCallUpdate{
		ToolCallId: "diff", Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolDiffContent("file.md", "new")}), Status: acp.PatchSet(acp.ToolCallStatusCompleted),
	}}}
	if err := client.SessionUpdate(context.Background(), diffOnly); err != nil {
		t.Fatal(err)
	}
	if !hasAgyEvent(events, "thinking", "thinking") || !hasAgyEvent(events, "text", "answer") || !hasAgyEvent(events, "tool_output", "raw output") || !hasAgyEvent(events, "tool_output", "updated file.md") {
		t.Fatalf("events = %+v", events)
	}
	doneCount := 0
	callDoneCount := 0
	diffDoneCount := 0
	for _, event := range events {
		if event.Kind == "tool_done" {
			doneCount++
			if event.Tool == "call" {
				callDoneCount++
			}
			if event.Tool == "diff" {
				diffDoneCount++
			}
		}
	}
	if doneCount != 2 || callDoneCount != 1 || diffDoneCount != 1 {
		t.Fatalf("tool done count = %d, events = %+v", doneCount, events)
	}
}

func hasAgyEvent(events []provider.Event, kind, text string) bool {
	for _, event := range events {
		if event.Kind == kind && event.Text == text {
			return true
		}
	}
	return false
}

func TestACPSemverAtLeast(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"1.5.0", true},
		{"v1.5.2", true},
		{"1.6.0-beta.1", true},
		{"2.0.0", true},
		{"1.4.9", false},
		{"", false},
		{"unknown", false},
	}
	for _, tc := range cases {
		if got := semverAtLeast(tc.v, 1, 5, 0); got != tc.want {
			t.Errorf("semverAtLeast(%q) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestTurnPassesMCPServersOnResumeAndImagesAndSteerByVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a Python script as the fake CLI")
	}
	for _, tc := range []struct {
		name      string
		version   string
		wantSteer provider.SteerOutcome
	}{
		{"v1.5.0 accepts steer", "1.5.0", provider.SteerAccepted},
		{"v1.4.9 refuses steer", "1.4.9", provider.SteerRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			binDir := filepath.Join(root, "bin")
			if err := os.Mkdir(binDir, 0o700); err != nil {
				t.Fatal(err)
			}
			logPath := filepath.Join(root, "requests.jsonl")
			readyPath := filepath.Join(root, "ready")
			imgPath := filepath.Join(root, "img.png")
			if err := os.WriteFile(imgPath, []byte("IMG"), 0o600); err != nil {
				t.Fatal(err)
			}
			script := `#!/usr/bin/env python3
import json, sys, time
log = open(` + `"` + logPath + `"` + `, "a")
for line in sys.stdin:
    req = json.loads(line)
    log.write(json.dumps(req) + "\n")
    log.flush()
    m = req.get("method")
    rid = req.get("id")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{
            "protocolVersion":1,
            "agentInfo":{"name":"agy","version":"` + tc.version + `"},
            "agentCapabilities":{"promptCapabilities":{"image":True},"sessionCapabilities":{"resume":{},"systemPrompt":{}}},
            "authMethods":[]
        }}), flush=True)
    elif m == "session/resume":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"configOptions":[]}}), flush=True)
    elif m == "session/prompt":
        if not __import__("os").path.exists("` + readyPath + `"):
            open("` + readyPath + `", "w").close()
            time.sleep(0.25)
            print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"old-s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ok"}}}}), flush=True)
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"stopReason":"end_turn"}}), flush=True)
`
			if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			p := New("")
			errCh := make(chan error, 1)
			go func() {
				_, err := p.Turn(context.Background(), provider.TurnInput{
					Prompt:     "look",
					CWD:        root,
					Cursor:     json.RawMessage(`"old-s"`),
					MCPServers: []provider.MCPServer{{Name: "fs", Command: os.Args[0]}},
					Images:     []provider.ImageAttachment{{Path: imgPath, MimeType: "image/png"}},
				}, nil)
				errCh <- err
			}()
			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := os.Stat(readyPath); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("fake agy did not reach session/prompt")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if got := p.Steer(context.Background(), "adjust"); got != tc.wantSteer {
				t.Fatalf("Steer = %q, want %q", got, tc.wantSteer)
			}
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
			rawLog, _ := os.ReadFile(logPath)
			logText := string(rawLog)
			if !strings.Contains(logText, `"session/resume"`) || !strings.Contains(logText, `"mcpServers"`) || !strings.Contains(logText, `"fs"`) {
				t.Fatalf("resume request missing mcpServers: %s", logText)
			}
			if !strings.Contains(logText, `"type": "image"`) && !strings.Contains(logText, `"type":"image"`) {
				t.Fatalf("prompt request missing image block: %s", logText)
			}
		})
	}
}
