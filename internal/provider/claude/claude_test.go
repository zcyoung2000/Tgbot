package claude

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"tgbot/internal/provider"
	"tgbot/internal/provider/warm"
)

func TestTurnParsesStreamJSONAndUsage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "claude")
	script := "#!/bin/sh\nIFS= read -r prompt || exit 2\nprintf '%s\\n' '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"session-123\"}' '{\"type\":\"assistant\",\"session_id\":\"session-123\",\"message\":{\"content\":[{\"type\":\"tool_use\",\"name\":\"Bash\",\"input\":{}},{\"type\":\"text\",\"text\":\"partial answer\"}],\"usage\":{\"input_tokens\":120,\"cache_read_input_tokens\":30,\"cache_creation_input_tokens\":20,\"output_tokens\":12}}}' '{\"type\":\"result\",\"subtype\":\"success\",\"session_id\":\"session-123\",\"result\":\"final answer\",\"usage\":{\"input_tokens\":120,\"cache_read_input_tokens\":30,\"cache_creation_input_tokens\":20,\"output_tokens\":12},\"total_cost_usd\":0.125}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	var checkpoint json.RawMessage
	result, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", Model: "sonnet", System: "be concise", CWD: t.TempDir(), OnCursor: func(cursor json.RawMessage) { checkpoint = cursor }}, func(event provider.Event) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "final answer" || string(result.Cursor) != "\"session-123\"" {
		t.Fatalf("result = %+v", result)
	}
	if string(checkpoint) != `"session-123"` {
		t.Fatalf("checkpoint cursor = %s", checkpoint)
	}
	if result.Usage == nil || result.Usage.InputTokens != 120 || result.Usage.CachedInputTokens != 30 || result.Usage.CacheWriteTokens != 20 || result.Usage.OutputTokens != 12 || result.Usage.Cost != 0.125 {
		t.Fatalf("usage = %+v", result.Usage)
	}
	var sawTool, sawText bool
	for _, event := range events {
		sawTool = sawTool || event.Kind == "tool" && event.Tool == "Bash"
		sawText = sawText || event.Kind == "text" && event.Text == "partial answer"
	}
	if !sawTool || !sawText {
		t.Fatalf("events = %+v", events)
	}
}

func TestTurnEmitsPartialTextAndToolResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "claude")
	script := `#!/bin/sh
IFS= read -r prompt || exit 2
case " $* " in *" --include-partial-messages "*) ;; *) echo missing-partial-option >&2; exit 2 ;; esac
printf '%s\n' '{"type":"system","subtype":"init","session_id":"session-123"}' '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial "}}}' '{"type":"assistant","session_id":"session-123","message":{"content":[{"type":"tool_use","id":"tool-1","name":"Bash","input":{}},{"type":"text","text":"partial answer"}]}}' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool-1","content":[{"type":"text","text":"tool output"}],"is_error":false}]}}' '{"type":"result","subtype":"success","session_id":"session-123","result":"final answer"}'
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	_, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, func(event provider.Event) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	var sawText, sawTool, sawOutput, sawDone bool
	for _, event := range events {
		sawText = sawText || event.Kind == "text" && event.Text == "partial "
		sawTool = sawTool || event.Kind == "tool" && event.Tool == "Bash"
		sawOutput = sawOutput || event.Kind == "tool_output" && event.Text == "tool output"
		sawDone = sawDone || event.Kind == "tool_done" && event.Tool == "Bash" && !event.Failed
	}
	if !sawText || !sawTool || !sawOutput || !sawDone {
		t.Fatalf("events = %+v", events)
	}
}

func TestSteerWritesASecondStreamInputIntoActiveTurn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(root, "ready")
	cli := filepath.Join(binDir, "claude")
	script := "#!/bin/sh\nIFS= read -r first || exit 2\ntouch " + ready + "\nprintf '%s\\n' '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"session-steer\"}'\nIFS= read -r second || exit 3\nprintf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"session_id\":\"session-steer\",\"result\":\"updated drawing\"}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	instance := New()
	result := make(chan provider.TurnResult, 1)
	errResult := make(chan error, 1)
	go func() {
		answer, err := instance.Turn(context.Background(), provider.TurnInput{Prompt: "draw a house"}, nil)
		result <- answer
		errResult <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("CLI did not accept initial stream input")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := instance.Steer(context.Background(), "make the roof blue"); got != provider.SteerAccepted {
		t.Fatalf("steer outcome = %q", got)
	}
	if err := <-errResult; err != nil {
		t.Fatal(err)
	}
	if answer := <-result; answer.Text != "updated drawing" {
		t.Fatalf("answer = %+v", answer)
	}
}

func TestTurnFallsBackWhenSessionIsUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "claude")
	script := "#!/bin/sh\nIFS= read -r prompt || exit 2\ncase \" $* \" in\n  *\" --resume old-session \"*) echo 'Error: session not found' >&2; exit 1 ;;\nesac\nprintf '%s\\n' '{\"type\":\"system\",\"session_id\":\"fresh-session\"}' '{\"type\":\"result\",\"result\":\"recovered\"}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "continue", History: "earlier context", Cursor: []byte("\"old-session\""), CWD: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "recovered" || string(result.Cursor) != "\"fresh-session\"" {
		t.Fatalf("result = %+v", result)
	}
}

func TestTurnDoesNotRestartMissingSessionDuringRecovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "claude")
	script := "#!/bin/sh\nIFS= read -r prompt || exit 2\necho 'Error: session not found' >&2\nexit 1\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "continue", Cursor: []byte("\"old-session\""), CWD: t.TempDir(), RequireResume: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "resume Claude Code session after restart") {
		t.Fatalf("missing-session recovery error = %v", err)
	}
}

func TestSessionUnavailableRecognizesClaudeErrors(t *testing.T) {
	for _, message := range []string{"session not found", "conversation not found", "invalid session id", "No conversation found with session ID: abc"} {
		if !sessionUnavailable(strings.ToUpper(message)) {
			t.Errorf("did not recognize %q", message)
		}
	}
}

func TestClaudeParsingHelpersCoverContentAndUsageShapes(t *testing.T) {
	var block claudeContentBlock
	if err := json.Unmarshal([]byte("{\"type\":\"tool_use\",\"name\":\"Bash\",\"id\":\"tool-1\",\"input\":{\"command\":\"ls\"}}"), &block); err != nil {
		t.Fatal(err)
	}
	if block.Type != "tool_use" || block.Name != "Bash" || block.ID != "tool-1" || string(block.Input) != "{\"command\":\"ls\"}" {
		t.Fatalf("content block = %+v", block)
	}
	if err := json.Unmarshal([]byte("not-json"), &block); err == nil {
		t.Fatal("accepted malformed Claude content block")
	}
	if got := claudeToolResultText([]byte("\"plain\"")); got != "plain" {
		t.Fatalf("plain tool result = %q", got)
	}
	if got := claudeToolResultText([]byte("[{\"type\":\"text\",\"text\":\"a\"},{\"type\":\"image\",\"text\":\"ignored\"},{\"type\":\"text\",\"text\":\"b\"}]")); got != "ab" {
		t.Fatalf("block tool result = %q", got)
	}
	if got := claudeToolResultText([]byte("{\"invalid\":true}")); got != "" {
		t.Fatalf("invalid tool result = %q", got)
	}
	if got := claudeRawJSON([]byte("{\"b\":2,\"a\":1}")); got != "{\"a\":1,\"b\":2}" {
		t.Fatalf("normalized raw JSON = %q", got)
	}
	if claudeRawJSON(nil) != "" || claudeRawJSON([]byte("null")) != "" || claudeRawJSON([]byte("bad")) != "bad" {
		t.Fatal("raw JSON edge handling is wrong")
	}
	u := &tokenUsage{Input: 3, Output: 4, Read: 5}
	u.Cache.Short, u.Cache.Long = 6, 7
	usage := addUsage(nil, u)
	if usage.InputTokens != 3 || usage.OutputTokens != 4 || usage.CachedInputTokens != 5 || usage.CacheWriteTokens != 13 {
		t.Fatalf("usage = %+v", usage)
	}
	if addUsage(usage, nil) != usage {
		t.Fatal("nil usage changed total")
	}
}

func TestClaudeTurnReportsFinalErrorsEmptyTextAndMissingFinal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	for _, test := range []struct{ name, output, want string }{
		{"final error", "{\"type\":\"result\",\"is_error\":true,\"errors\":[\"denied\"]}", "denied"},
		{"missing final", "{\"type\":\"assistant\",\"message\":{\"content\":[]}}", "missing final result"},
		{"empty text", "{\"type\":\"result\",\"subtype\":\"success\",\"result\":\" \"}", "no assistant text"},
	} {
		t.Run(test.name, func(t *testing.T) {
			binDir := t.TempDir()
			cli := filepath.Join(binDir, "claude")
			script := "#!/bin/sh\nIFS= read -r prompt || exit 2\nprintf '%s\\n' '" + test.output + "'\n"
			if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			_, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(test.want)) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestClaudeStopCancelsRunningTurn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "claude")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nwhile :; do :; done\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	p := New()
	result := make(chan error, 1)
	go func() {
		_, err := p.Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
		result <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("stopped Claude turn returned success")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stopped Claude turn did not exit")
	}
}

func TestClaudeProviderName(t *testing.T) {
	if got := New().Name(); got != "claude" {
		t.Fatalf("provider name = %q", got)
	}
}

func TestWriteMCPConfigUsesClaudeSchemaAndPrivateFile(t *testing.T) {
	path, cleanup, err := writeMCPConfig([]provider.MCPServer{{Name: "filesystem", Command: "npx", Args: []string{"-y", "server-filesystem"}, Env: map[string]string{"MODE": "read-only"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"mcpServers", "filesystem", "stdio", "server-filesystem", "read-only"} {
		if !strings.Contains(string(data), expected) {
			t.Errorf("MCP config %s does not contain %q", data, expected)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("MCP config permissions = %v, error = %v", info.Mode().Perm(), err)
	}
}

func TestWriteMCPConfigSupportsHTTPAndSSE(t *testing.T) {
	path, cleanup, err := writeMCPConfig([]provider.MCPServer{
		{Name: "remote_http", Transport: "http", URL: "https://example.com/mcp", Headers: map[string]string{"Authorization": "Bearer tok"}},
		{Name: "remote_sse", Transport: "sse", URL: "https://example.com/sse"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"remote_http"`, `"http"`, `"https://example.com/mcp"`, `"Authorization"`, `"remote_sse"`, `"sse"`, `"https://example.com/sse"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("MCP config %s missing %s", data, want)
		}
	}
}

func TestLiveAuthenticatedTurn(t *testing.T) {
	if os.Getenv("TGBOT_LIVE_CLAUDE_TEST") != "1" {
		t.Skip("set TGBOT_LIVE_CLAUDE_TEST=1 for a two-turn Claude Code test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	in := provider.TurnInput{CWD: t.TempDir(), Model: "sonnet", System: "Do not use tools or modify files.", Prompt: "Remember cedar-731 and reply only READY."}
	first, err := New().Turn(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Cursor) <= 2 || first.Usage == nil {
		t.Fatal("missing Claude session or usage")
	}
	in.Cursor = first.Cursor
	in.Prompt = "What word and number did I ask you to remember? Reply only with that codeword."
	second, err := New().Turn(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(second.Cursor) != string(first.Cursor) || !strings.Contains(strings.ToLower(second.Text), "cedar-731") {
		t.Fatal("Claude did not retain the native session")
	}
}

func TestClaudeSyntheticRefusalsAndImageBlocks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	for _, tc := range []struct {
		name      string
		frames    []string
		wantKind  provider.ErrorKind
		preActive bool
	}{
		{
			name: "synthetic auth after preamble",
			frames: []string{
				`{"type":"system","subtype":"init","session_id":"s1"}`,
				`{"type":"system","subtype":"status","status":"requesting"}`,
				`{"type":"assistant","error":"authentication_failed","is_api_error_message":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"Invalid API key"}]}}`,
				`{"type":"result","is_error":true,"result":"Invalid API key","total_cost_usd":0}`,
			},
			wantKind:  provider.ErrorAuth,
			preActive: true,
		},
		{
			name: "synthetic usage limit after rate_limit_event",
			frames: []string{
				`{"type":"rate_limit_event","rate_limit_info":{}}`,
				`{"type":"assistant","api_error":"usage_limit_reached","error":"rate_limit","is_api_error_message":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"Usage limit reached"}]}}`,
				`{"type":"result","is_error":true,"result":"Usage limit reached","total_cost_usd":0}`,
			},
			wantKind:  provider.ErrorUsageLimit,
			preActive: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			cli := filepath.Join(binDir, "claude")
			var b strings.Builder
			b.WriteString("#!/bin/sh\nIFS= read -r prompt || exit 2\n")
			for _, f := range tc.frames {
				b.WriteString("printf '%s\\n' '" + f + "'\n")
			}
			b.WriteString("exit 1\n")
			if err := os.WriteFile(cli, []byte(b.String()), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			_, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
			var pe *provider.ProviderError
			if !errors.As(err, &pe) || pe.Kind != tc.wantKind || pe.PreActivity != tc.preActive {
				t.Fatalf("got err=%v (pe=%+v), want kind=%s preActivity=%v", err, pe, tc.wantKind, tc.preActive)
			}
		})
	}

	root := t.TempDir()
	imgPath := filepath.Join(root, "shot.jpg")
	if err := os.WriteFile(imgPath, []byte("JPEG"), 0o600); err != nil {
		t.Fatal(err)
	}
	content := buildUserContent("describe", []provider.ImageAttachment{{Path: imgPath, MimeType: "image/jpeg"}}, true)
	encoded, _ := json.Marshal(content)
	if !strings.Contains(string(encoded), "image/jpeg") || !strings.Contains(string(encoded), base64.StdEncoding.EncodeToString([]byte("JPEG"))) {
		t.Fatalf("expected base64 image block, got %s", encoded)
	}
}

func installWarmStreamFake(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake stream CLI uses a shell script")
	}
	warm.Shared.Clear()
	binDir := t.TempDir()
	spawnLog := filepath.Join(t.TempDir(), "spawns")
	argsLog := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\n" +
		"echo spawn >> \"$TGBOT_TEST_STREAM_SPAWNS\"\n" +
		"printf '%s\\n' \"$*\" >> \"$TGBOT_TEST_STREAM_ARGS\"\n" +
		"while IFS= read -r line; do\n" +
		" case \"$line\" in\n" +
		"  *'\"type\":\"user\"'*)\n" +
		"   case \"$line\" in\n" +
		"    *'fail'*) printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"error\",\"is_error\":true,\"session_id\":\"stream-session\",\"errors\":[\"fake failure\"]}' ;;\n" +
		"    *) printf '%s\\n' '{\"type\":\"assistant\",\"session_id\":\"stream-session\",\"message\":{\"id\":\"message\",\"content\":[{\"type\":\"text\",\"text\":\"warm answer\"}]}}' '{\"type\":\"result\",\"subtype\":\"success\",\"session_id\":\"stream-session\",\"result\":\"warm answer\"}' ;;\n" +
		"   esac\n" +
		"   ;;\n" +
		" esac\n" +
		"done\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TGBOT_TEST_STREAM_SPAWNS", spawnLog)
	t.Setenv("TGBOT_TEST_STREAM_ARGS", argsLog)
	t.Cleanup(warm.Shared.Clear)
	return spawnLog, argsLog
}

func runWarmStreamTurn(t *testing.T, instance *StreamCLI, cursor json.RawMessage, system, prompt string) (provider.TurnResult, error) {
	t.Helper()
	return instance.Turn(context.Background(), provider.TurnInput{
		Prompt: prompt,
		System: system,
		Model:  "sonnet",
		CWD:    os.TempDir(),
		Cursor: cursor,
	}, nil)
}

func streamSpawnCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "spawn")
}

func TestWarmStreamCLIReusesProcessAndDoesNotRepeatResume(t *testing.T) {
	spawnLog, argsLog := installWarmStreamFake(t)
	instance := New()
	first, err := runWarmStreamTurn(t, &instance.StreamCLI, nil, "memory v1", "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := runWarmStreamTurn(t, &instance.StreamCLI, first.Cursor, "memory v1", "second")
	if err != nil {
		t.Fatal(err)
	}
	if second.Text != "warm answer" || string(second.Cursor) != string(first.Cursor) {
		t.Fatalf("second warm turn = %+v", second)
	}
	if got := streamSpawnCount(t, spawnLog); got != 1 {
		t.Fatalf("spawn count after second stream turn = %d, want 1", got)
	}
	args, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), "--resume") {
		t.Fatalf("warm reuse launched a second process with --resume: %s", args)
	}
}

func TestWarmStreamCLIRestartsForFingerprintAndProcessChanges(t *testing.T) {
	spawnLog, argsLog := installWarmStreamFake(t)
	instance := New()
	first, err := runWarmStreamTurn(t, &instance.StreamCLI, nil, "memory v1", "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := runWarmStreamTurn(t, &instance.StreamCLI, first.Cursor, "memory v2", "memory changed")
	if err != nil {
		t.Fatal(err)
	}
	if got := streamSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after system prompt change = %d, want 2", got)
	}
	args, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--resume stream-session") {
		t.Fatalf("cold restart did not resume the existing session: %s", args)
	}
	process, ok := warm.Shared.Take(&instance.StreamCLI).(*streamProcess)
	if !ok || process == nil {
		t.Fatal("successful stream turn did not retain its process")
	}
	process.Stop()
	if _, err := runWarmStreamTurn(t, &instance.StreamCLI, second.Cursor, "memory v2", "after process death"); err != nil {
		t.Fatal(err)
	}
	if got := streamSpawnCount(t, spawnLog); got != 3 {
		t.Fatalf("spawn count after stream process death = %d, want 3", got)
	}
}

func TestWarmStreamCLIDoesNotRetainAbnormalTurnAndStopClearsIdle(t *testing.T) {
	spawnLog, _ := installWarmStreamFake(t)
	instance := New()
	if _, err := runWarmStreamTurn(t, &instance.StreamCLI, nil, "memory", "fail"); err == nil || !strings.Contains(err.Error(), "fake failure") {
		t.Fatalf("abnormal stream turn error = %v", err)
	}
	if warm.Shared.HasOwner(&instance.StreamCLI) {
		t.Fatal("abnormal stream turn entered the warm pool")
	}
	result, err := runWarmStreamTurn(t, &instance.StreamCLI, nil, "memory", "success")
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Stop(); err != nil {
		t.Fatal(err)
	}
	if warm.Shared.HasOwner(&instance.StreamCLI) {
		t.Fatal("Stop left the stream process in the warm pool")
	}
	if got := streamSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after abnormal turn and Stop = %d, want 2 (cursor %s)", got, result.Cursor)
	}
}

func TestWarmStreamCLIExpiresIdleProcess(t *testing.T) {
	spawnLog, _ := installWarmStreamFake(t)
	instance := New()
	instance.idleTimeout = 40 * time.Millisecond
	first, err := runWarmStreamTurn(t, &instance.StreamCLI, nil, "memory", "first")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for warm.Shared.HasOwner(&instance.StreamCLI) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if warm.Shared.HasOwner(&instance.StreamCLI) {
		t.Fatal("StreamCLI process remained warm past its idle timeout")
	}
	if _, err := runWarmStreamTurn(t, &instance.StreamCLI, first.Cursor, "memory", "after idle"); err != nil {
		t.Fatal(err)
	}
	if got := streamSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after idle expiry = %d, want 2", got)
	}
}

func TestWarmStreamCLIFailureFallsBackToColdResumeProcess(t *testing.T) {
	spawnLog, _ := installWarmStreamFake(t)
	instance := New()
	first, err := runWarmStreamTurn(t, &instance.StreamCLI, nil, "memory", "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runWarmStreamTurn(t, &instance.StreamCLI, first.Cursor, "memory", "fail"); err == nil || !strings.Contains(err.Error(), "fake failure") {
		t.Fatalf("warm stream failure = %v", err)
	}
	if got := streamSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after warm failure fallback = %d, want 2", got)
	}
}

func TestStreamFingerprintCoversLaunchConfiguration(t *testing.T) {
	instance := New()
	base := provider.TurnInput{
		CWD:        "/workspace",
		Model:      "model-a",
		System:     "system-a",
		MCPServers: []provider.MCPServer{{Name: "docs", Command: "mcp", Args: []string{"--safe"}}},
		ToolPath:   "/tools-a",
	}
	fingerprint := streamFingerprint(&instance.StreamCLI, base)
	cwdChanged := base
	cwdChanged.CWD = "/workspace-b"
	modelChanged := base
	modelChanged.Model = "model-b"
	systemChanged := base
	systemChanged.System = "system-b"
	mcpChanged := base
	mcpChanged.MCPServers = []provider.MCPServer{{Name: "docs", Command: "mcp", Args: []string{"--changed"}}}
	envChanged := base
	envChanged.ToolPath = "/tools-b"
	variations := []struct {
		name  string
		input provider.TurnInput
	}{
		{name: "cwd", input: cwdChanged},
		{name: "model", input: modelChanged},
		{name: "system", input: systemChanged},
		{name: "mcp", input: mcpChanged},
		{name: "env", input: envChanged},
	}
	for _, variation := range variations {
		t.Run(variation.name, func(t *testing.T) {
			if got := streamFingerprint(&instance.StreamCLI, variation.input); got == fingerprint {
				t.Fatal("launch fingerprint did not change")
			}
		})
	}
}
