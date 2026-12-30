package pi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"tgbot/internal/provider"
	"tgbot/internal/provider/warm"
)

func TestTurnConsumesRPCTextAndPersistsSessionPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nIFS= read -r request\nprintf '%s\n' '{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true}' '{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"hello from fake pi\"}}' '{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input\":40,\"output\":8,\"cacheRead\":10,\"cacheWrite\":3,\"cost\":{\"total\":0.025}}}}' '{\"type\":\"agent_settled\"}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dataDir := t.TempDir()
	var checkpoint json.RawMessage
	result, err := New(dataDir).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir(), OnCursor: func(cursor json.RawMessage) { checkpoint = cursor }}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "hello from fake pi" {
		t.Fatalf("text = %q", result.Text)
	}
	expectedCursor := "\"" + filepath.Join(dataDir, "sessions", "pi.jsonl") + "\""
	if string(result.Cursor) != expectedCursor {
		t.Fatalf("cursor = %s", result.Cursor)
	}
	if string(checkpoint) != expectedCursor {
		t.Fatalf("checkpoint cursor = %s", checkpoint)
	}
	if result.Usage == nil || result.Usage.InputTokens != 40 || result.Usage.OutputTokens != 8 || result.Usage.CachedInputTokens != 10 || result.Usage.CacheWriteTokens != 3 || result.Usage.Cost < 0.024 {
		t.Fatalf("usage = %+v", result.Usage)
	}
}

func TestSteerUsesPiRPCWhileTurnIsActive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(root, "ready")
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nIFS= read -r prompt\nprintf '%s\\n' '{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true}'\ntouch " + ready + "\nIFS= read -r steer\nprintf '%s\\n' '{\"id\":\"steer-1\",\"type\":\"response\",\"success\":true}' '{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"updated\"}}' '{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"stopReason\":\"stop\"}}' '{\"type\":\"agent_settled\",\"aborted\":false}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	instance := New(filepath.Join(root, "data"))
	result := make(chan provider.TurnResult, 1)
	turnErr := make(chan error, 1)
	go func() {
		answer, err := instance.Turn(context.Background(), provider.TurnInput{Prompt: "draw a house"}, nil)
		result <- answer
		turnErr <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Pi RPC did not accept initial prompt")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if outcome := instance.Steer(context.Background(), "make the roof blue"); outcome != provider.SteerAccepted {
		t.Fatalf("steer outcome = %q", outcome)
	}
	if err := <-turnErr; err != nil {
		t.Fatal(err)
	}
	if answer := <-result; answer.Text != "updated" {
		t.Fatalf("answer = %+v", answer)
	}
}

func TestTurnEmitsToolOutputLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := `#!/bin/sh
IFS= read -r request
printf '%s\n' '{"id":"turn-1","type":"response","success":true}' '{"type":"tool_execution_start","toolCallId":"call-1","toolName":"bash"}' '{"type":"tool_execution_update","toolCallId":"call-1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"partial output"}]}}' '{"type":"tool_execution_end","toolCallId":"call-1","toolName":"bash","result":{"content":[{"type":"text","text":"complete output"}]},"isError":false}' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"reply"}}' '{"type":"message_end","message":{"role":"assistant"}}' '{"type":"agent_settled"}'
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	result, err := New(t.TempDir()).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, func(event provider.Event) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "reply" {
		t.Fatalf("text = %q", result.Text)
	}
	var sawTool, sawOutput, sawDone bool
	for _, event := range events {
		sawTool = sawTool || event.Kind == "tool" && event.Tool == "bash"
		sawOutput = sawOutput || event.Kind == "tool_output" && event.Text == "complete output"
		sawDone = sawDone || event.Kind == "tool_done" && event.Tool == "bash" && !event.Failed
	}
	if !sawTool || !sawOutput || !sawDone {
		t.Fatalf("events = %+v", events)
	}
}

func TestTurnConsumesPiLifecycleAndToolArgumentEvents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := `#!/bin/sh
	IFS= read -r request
	printf '%s\n' '{"id":"turn-1","type":"response","success":true}' '{"type":"agent_start"}' '{"type":"turn_start"}' '{"type":"message_start","message":{"role":"assistant","content":[]}}' '{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"inspect first"}}' '{"type":"message_update","assistantMessageEvent":{"type":"toolcall_start","contentIndex":1,"id":"call-1","toolName":"bash"}}' '{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","contentIndex":1,"delta":"{\\"command\\":"}}' '{"type":"message_update","assistantMessageEvent":{"type":"toolcall_end","contentIndex":1,"toolCall":{"id":"call-1","toolName":"bash","arguments":{"command":"ls"}}}}' '{"type":"tool_execution_start","toolCallId":"call-1","toolName":"bash","args":{"command":"ls"}}' '{"type":"tool_execution_update","toolCallId":"call-1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"partial"}]}}' '{"type":"tool_execution_end","toolCallId":"call-1","toolName":"bash","result":{"content":[{"type":"text","text":"complete"}]},"isError":false}' '{"type":"message_start","message":{"role":"assistant","content":[]}}' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"reply"}}' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"reply"}],"usage":{"input":5,"output":3,"cacheRead":1,"cacheWrite":0,"cost":{"total":0.01}}}}' '{"type":"turn_end","message":{"role":"assistant","stopReason":"stop"},"toolResults":[]}' '{"type":"agent_end","willRetry":false}' '{"type":"agent_settled","aborted":false}'
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	result, err := New(t.TempDir()).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, func(event provider.Event) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "reply" {
		t.Fatalf("text = %q", result.Text)
	}
	var sawTurn, sawThinking, sawTool, sawInput, sawOutput, sawDone bool
	for _, event := range events {
		sawTurn = sawTurn || event.Kind == "turn" && event.Turn == 1
		sawThinking = sawThinking || event.Kind == "thinking" && event.Text == "inspect first"
		sawTool = sawTool || event.Kind == "tool" && event.Tool == "bash"
		sawInput = sawInput || event.Kind == "tool_input" && strings.Contains(event.Input, "ls")
		sawOutput = sawOutput || event.Kind == "tool_output" && event.Text == "complete"
		sawDone = sawDone || event.Kind == "tool_done" && event.Tool == "bash" && !event.Failed
	}
	if !sawTurn || !sawThinking || !sawTool || !sawInput || !sawOutput || !sawDone {
		t.Fatalf("events = %+v", events)
	}
}

func TestTurnUsesFinalMessageSnapshotWhenNoTextDeltaArrives(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := `#!/bin/sh
	IFS= read -r request
	printf '%s\n' '{"id":"turn-1","type":"response","success":true}' '{"type":"turn_start"}' '{"type":"message_start","message":{"role":"assistant","content":[]}}' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"snapshot reply"}]}}' '{"type":"turn_end","message":{"role":"assistant","stopReason":"stop"}}' '{"type":"agent_settled","aborted":false}'
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	result, err := New(t.TempDir()).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, func(event provider.Event) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "snapshot reply" {
		t.Fatalf("text = %q", result.Text)
	}
	if !hasPiEvent(events, "text", "snapshot reply") {
		t.Fatalf("events = %+v", events)
	}
}

func TestTurnReportsPiTurnError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := `#!/bin/sh
	IFS= read -r request
	printf '%s\n' '{"id":"turn-1","type":"response","success":true}' '{"type":"turn_start"}' '{"type":"turn_end","message":{"role":"assistant","stopReason":"error","errorMessage":"provider unavailable"}}' '{"type":"agent_settled","aborted":false}'
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	_, err := New(t.TempDir()).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, func(event provider.Event) {
		events = append(events, event)
	})
	if err == nil || !strings.Contains(err.Error(), "provider unavailable") {
		t.Fatalf("error = %v", err)
	}
	if !hasPiEvent(events, "error", "provider unavailable") {
		t.Fatalf("events = %+v", events)
	}
}

func hasPiEvent(events []provider.Event, kind, text string) bool {
	for _, event := range events {
		if event.Kind == kind && event.Text == text {
			return true
		}
	}
	return false
}

func TestHandledRPCPromptCompletesWithoutAgentSettled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nIFS= read -r request\nprintf '%s\n' '{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true,\"data\":{\"disposition\":\"handled\"}}' '{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"handled response\"}}'\nwhile IFS= read -r line; do :; done\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := New(t.TempDir()).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "handled response" {
		t.Fatalf("text = %q", result.Text)
	}
}

func TestTurnStopsPromptProcessWhenContextIsCancelled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	startedPath := filepath.Join(t.TempDir(), "pi-started")
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nIFS= read -r request\nprintf '%s\n' '{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true}'\nprintf started > \"$TGBOT_TEST_PI_STARTED_PATH\"\nwhile IFS= read -r line; do :; done\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TGBOT_TEST_PI_STARTED_PATH", startedPath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := New(t.TempDir()).Turn(ctx, provider.TurnInput{Prompt: "wait", CWD: t.TempDir()}, nil)
		result <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(startedPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake Pi RPC did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("cancelled turn returned no error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Pi RPC process remained running after cancellation")
	}
}

func TestPiParsingHelpersCoverNestedValuesAndErrorVariants(t *testing.T) {
	if got := piValueText([]any{"a", map[string]any{"text": "b"}, map[string]any{"content": []any{"c"}}}); got != "a\nb\nc" {
		t.Fatalf("value text = %q", got)
	}
	if got := piValueText(map[string]any{"message": "message"}); got != "message" {
		t.Fatalf("message value = %q", got)
	}
	if got := piFrameJSONText(map[string]any{"args": map[string]any{"x": float64(1)}}, "args"); got != "{\"x\":1}" {
		t.Fatalf("frame JSON = %q", got)
	}
	if got := piFrameJSONText(map[string]any{"args": "raw"}, "args"); got != "raw" {
		t.Fatalf("string frame JSON = %q", got)
	}
	if got := piToolCompletionText(map[string]any{"result": map[string]any{"content": []any{map[string]any{"text": "result"}}}}); got != "result" {
		t.Fatalf("completion text = %q", got)
	}
	if got := piMessageError(map[string]any{"error_message": "message error"}); got != "message error" {
		t.Fatalf("message error = %q", got)
	}
	if got := piResponseError(map[string]any{}); got != "Pi rejected the prompt" {
		t.Fatalf("response fallback = %q", got)
	}
	if got := piFrameError(map[string]any{}); got != "Pi reported an error" {
		t.Fatalf("frame fallback = %q", got)
	}
	if got := piUpdateError(map[string]any{}); got != "Pi reported an error while streaming" {
		t.Fatalf("update fallback = %q", got)
	}
	if got := piRetryError(map[string]any{}); got != "Pi exhausted automatic retries" {
		t.Fatalf("retry fallback = %q", got)
	}
	if got := piToolCallID(map[string]any{"toolCall": map[string]any{"id": "nested"}}, map[int]string{}); got != "nested" {
		t.Fatalf("nested tool ID = %q", got)
	}
	if got := piToolCallID(map[string]any{"contentIndex": float64(2)}, map[int]string{2: "indexed"}); got != "indexed" {
		t.Fatalf("indexed tool ID = %q", got)
	}
	if got := piToolCallArguments(map[string]any{"toolCall": map[string]any{"input": map[string]any{"x": true}}}); got != "{\"x\":true}" {
		t.Fatalf("tool arguments = %q", got)
	}
	if !piToolResultFailed(map[string]any{"result": map[string]any{"is_error": true}}) || piToolResultFailed(map[string]any{"result": "ok"}) {
		t.Fatal("tool failure detection is wrong")
	}
	if pluralSuffix(1) != "" || pluralSuffix(2) != "s" {
		t.Fatal("plural suffix is wrong")
	}
}

func TestPiTurnReportsPromptRejectionNoTextAndAbort(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	for _, test := range []struct{ name, output, want string }{
		{"rejected", "{\"id\":\"turn-1\",\"type\":\"response\",\"success\":false,\"error\":\"not allowed\"}", "not allowed"},
		{"no text", "{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true}\n{\"type\":\"agent_settled\"}", "no assistant text"},
		{"aborted", "{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true}\n{\"type\":\"agent_settled\",\"aborted\":true}", "aborted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			binDir := t.TempDir()
			cli := filepath.Join(binDir, "pi")
			script := "#!/bin/sh\nIFS= read -r request\nprintf '%s\\n' '" + strings.ReplaceAll(test.output, "\n", "'\nprintf '%s\\n' '") + "'\n"
			if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			_, err := New(t.TempDir()).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(test.want)) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestPiStopWithoutTurnIsSafe(t *testing.T) {
	if err := New(t.TempDir()).Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestPiProviderNameAndStopRunningProcess(t *testing.T) {
	provider := New(t.TempDir())
	if got := provider.Name(); got != "pi" {
		t.Fatalf("provider name = %q", got)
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
		t.Fatal("stopped Pi process exited successfully")
	}
}

func TestLiveAuthenticatedTurn(t *testing.T) {
	if os.Getenv("TGBOT_LIVE_PI_TEST") != "1" {
		t.Skip("set TGBOT_LIVE_PI_TEST=1 to run an authenticated Pi smoke test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	result, err := New(t.TempDir()).Turn(ctx, provider.TurnInput{
		Prompt: "Reply with the single word READY. Do not use tools or modify files.",
		Model:  "openrouter/recursive/flint-v1.1:free",
		CWD:    t.TempDir(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text == "" {
		t.Fatal("Pi returned an empty reply")
	}
}

func TestPiTurnDoesNotDoubleCountUsageAcrossMessageEndAndTurnEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := `#!/bin/sh
IFS= read -r request
printf '%s\n' \
  '{"id":"turn-1","type":"response","success":true}' \
  '{"type":"turn_start"}' \
  '{"type":"message_start","message":{"role":"assistant","content":[]}}' \
  '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"ok"}}' \
  '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input":100,"output":20,"cost":{"total":0.05}}}}' \
  '{"type":"turn_end","message":{"role":"assistant","stopReason":"stop","usage":{"input":100,"output":20,"cost":{"total":0.05}}}}' \
  '{"type":"agent_settled","aborted":false}'
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := New(t.TempDir()).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Usage == nil || result.Usage.InputTokens != 100 || result.Usage.OutputTokens != 20 || result.Usage.Cost > 0.051 {
		t.Fatalf("usage was double-counted: %+v", result.Usage)
	}
}

func TestPiRPCChunkReassemblyAndInvalidSequenceReset(t *testing.T) {
	chunks := &piRPCChunks{}
	payload := []byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"reassembled"}}`)
	half := len(payload) / 2
	p1 := base64.StdEncoding.EncodeToString(payload[:half])
	p2 := base64.StdEncoding.EncodeToString(payload[half:])
	if got := chunks.accept(map[string]any{"chunkId": "c1", "index": float64(0), "count": float64(2), "byteLength": float64(len(payload)), "data": p1}); got != nil {
		t.Fatalf("expected nil before final chunk, got %+v", got)
	}
	// Mismatched index resets state.
	if got := chunks.accept(map[string]any{"chunkId": "c1", "index": float64(5), "count": float64(2), "byteLength": float64(len(payload)), "data": p2}); got != nil {
		t.Fatalf("expected nil on bad chunk index, got %+v", got)
	}
	if got := chunks.accept(map[string]any{"chunkId": "c2", "index": float64(0), "count": float64(2), "byteLength": float64(len(payload)), "data": p1}); got != nil {
		t.Fatalf("expected nil on first chunk of c2, got %+v", got)
	}
	assembled := chunks.accept(map[string]any{"chunkId": "c2", "index": float64(1), "count": float64(2), "byteLength": float64(len(payload)), "data": p2})
	if assembled == nil || assembled["type"] != "message_update" {
		t.Fatalf("assembled frame = %+v", assembled)
	}
}

func TestPiTurnWiresFallbackMCPDirEphemeralAndImages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logArgs := filepath.Join(root, "args.txt")
	logReq := filepath.Join(root, "req.json")
	logMCP := filepath.Join(root, "mcp.json")
	imgPath := filepath.Join(root, "pic.png")
	if err := os.WriteFile(imgPath, []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" > \"" + logArgs + "\"\n" +
		"if [ -n \"$PI_CODING_AGENT_DIR\" ] && [ -f \"$PI_CODING_AGENT_DIR/mcp.json\" ]; then cp \"$PI_CODING_AGENT_DIR/mcp.json\" \"" + logMCP + "\"; fi\n" +
		"IFS= read -r req\n" +
		"printf '%s\\n' \"$req\" > \"" + logReq + "\"\n" +
		"printf '%s\\n' '{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true}' '{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"ok\"}}' '{\"type\":\"agent_settled\"}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dataDir := filepath.Join(root, "data")
	sessionFile := filepath.Join(dataDir, "sessions", "pi.jsonl")
	if err := os.MkdirAll(filepath.Dir(sessionFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionFile, []byte("keep-main"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := New(dataDir).Turn(context.Background(), provider.TurnInput{
		Prompt:     "inspect",
		CWD:        root,
		Ephemeral:  true,
		MCPServers: []provider.MCPServer{{Name: "docs", Command: "npx", Args: []string{"-y", "docs"}}},
		Images:     []provider.ImageAttachment{{Path: imgPath, MimeType: "image/png"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Cursor) != 0 {
		t.Fatalf("ephemeral turn returned cursor: %s", res.Cursor)
	}
	if saved, err := os.ReadFile(sessionFile); err != nil || string(saved) != "keep-main" {
		t.Fatalf("ephemeral turn modified main session: %q %v", saved, err)
	}
	argsData, _ := os.ReadFile(logArgs)
	if !strings.Contains(string(argsData), "--no-session") || !strings.Contains(string(argsData), "--agent-dir") {
		t.Fatalf("missing --no-session/--agent-dir: %s", argsData)
	}
	mcpData, _ := os.ReadFile(logMCP)
	if !strings.Contains(string(mcpData), `"docs"`) {
		t.Fatalf("fallback mcp.json missing server: %s", mcpData)
	}
	reqData, _ := os.ReadFile(logReq)
	if !strings.Contains(string(reqData), `"image/png"`) || !strings.Contains(string(reqData), base64.StdEncoding.EncodeToString([]byte("PNGDATA"))) {
		t.Fatalf("prompt frame missing image attachment: %s", reqData)
	}
}

func installWarmPiFake(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake Pi RPC uses a shell script")
	}
	warm.Shared.Clear()
	binDir := t.TempDir()
	spawnLog := filepath.Join(t.TempDir(), "spawns")
	argsLog := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\n" +
		"echo spawn >> \"$TGBOT_TEST_PI_SPAWNS\"\n" +
		"printf '%s\\n' \"$*\" >> \"$TGBOT_TEST_PI_ARGS\"\n" +
		"while IFS= read -r line; do\n" +
		" case \"$line\" in\n" +
		"  *'\"type\":\"prompt\"'*)\n" +
		"   id=$(printf '%s\\n' \"$line\" | sed -E 's/.*\"id\":\"([^\"]+)\".*/\\1/')\n" +
		"   printf '{\"id\":\"%s\",\"type\":\"response\",\"success\":true}\\n' \"$id\"\n" +
		"   case \"$line\" in\n" +
		"    *'\"message\":\"fail\"'*) printf '%s\\n' '{\"type\":\"agent_settled\",\"aborted\":true}' ;;\n" +
		"    *) printf '%s\\n' '{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"warm answer\"}}' '{\"type\":\"agent_settled\",\"aborted\":false}' ;;\n" +
		"   esac\n" +
		"   ;;\n" +
		"  *'\"type\":\"steer\"'*)\n" +
		"   id=$(printf '%s\\n' \"$line\" | sed -E 's/.*\"id\":\"([^\"]+)\".*/\\1/')\n" +
		"   printf '{\"id\":\"%s\",\"type\":\"response\",\"success\":true}\\n' \"$id\"\n" +
		"   ;;\n" +
		" esac\n" +
		"done\n"
	if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TGBOT_TEST_PI_SPAWNS", spawnLog)
	t.Setenv("TGBOT_TEST_PI_ARGS", argsLog)
	t.Cleanup(warm.Shared.Clear)
	return spawnLog
}

func runWarmPiTurn(t *testing.T, instance *Provider, cursor json.RawMessage, model, system, prompt string) (provider.TurnResult, error) {
	t.Helper()
	return instance.Turn(context.Background(), provider.TurnInput{
		Prompt: prompt,
		Model:  model,
		System: system,
		CWD:    filepath.Dir(filepath.Dir(instance.sessionFile)),
		Cursor: cursor,
	}, nil)
}

func piSpawnCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "spawn")
}

func TestWarmPiReusesProcessAndExpiresIdle(t *testing.T) {
	spawnLog := installWarmPiFake(t)
	instance := New(t.TempDir())
	instance.idleTimeout = 40 * time.Millisecond
	first, err := runWarmPiTurn(t, instance, nil, "model-a", "system", "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runWarmPiTurn(t, instance, first.Cursor, "model-a", "system", "second"); err != nil {
		t.Fatal(err)
	}
	if got := piSpawnCount(t, spawnLog); got != 1 {
		t.Fatalf("spawn count after second Pi turn = %d, want 1", got)
	}
	deadline := time.Now().Add(time.Second)
	for warm.Shared.HasOwner(instance) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if warm.Shared.HasOwner(instance) {
		t.Fatal("Pi process remained in the warm pool past its idle timeout")
	}
	if _, err := runWarmPiTurn(t, instance, first.Cursor, "model-a", "system", "after idle"); err != nil {
		t.Fatal(err)
	}
	if got := piSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after idle expiry = %d, want 2", got)
	}
}

func TestWarmPiRestartsForFingerprintAndProcessChanges(t *testing.T) {
	spawnLog := installWarmPiFake(t)
	instance := New(t.TempDir())
	first, err := runWarmPiTurn(t, instance, nil, "model-a", "system", "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := runWarmPiTurn(t, instance, first.Cursor, "model-b", "system", "model changed")
	if err != nil {
		t.Fatal(err)
	}
	if got := piSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after fingerprint change = %d, want 2", got)
	}
	args, err := os.ReadFile(os.Getenv("TGBOT_TEST_PI_ARGS"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--session "+instance.sessionFile) {
		t.Fatalf("cold Pi restart did not open the existing session file: %s", args)
	}
	process, ok := warm.Shared.Take(instance).(*rpcProcess)
	if !ok || process == nil {
		t.Fatal("successful Pi turn did not retain its process")
	}
	process.Stop()
	if _, err := runWarmPiTurn(t, instance, second.Cursor, "model-b", "system", "after death"); err != nil {
		t.Fatal(err)
	}
	if got := piSpawnCount(t, spawnLog); got != 3 {
		t.Fatalf("spawn count after process death = %d, want 3", got)
	}
}

func TestWarmPiDoesNotRetainAbnormalTurnAndStopClearsIdle(t *testing.T) {
	spawnLog := installWarmPiFake(t)
	instance := New(t.TempDir())
	_, err := runWarmPiTurn(t, instance, nil, "model-a", "system", "fail")
	if err == nil || !strings.Contains(err.Error(), "aborted") {
		t.Fatalf("abnormal Pi turn error = %v", err)
	}
	if warm.Shared.HasOwner(instance) {
		t.Fatal("abnormal Pi turn entered the warm pool")
	}
	result, err := runWarmPiTurn(t, instance, nil, "model-a", "system", "success")
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Stop(); err != nil {
		t.Fatal(err)
	}
	if warm.Shared.HasOwner(instance) {
		t.Fatal("Stop left the Pi process in the warm pool")
	}
	if got := piSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after abnormal turn and Stop = %d, want 2 (cursor %s)", got, result.Cursor)
	}
}

func TestWarmPiFailureFallsBackToColdResumeProcess(t *testing.T) {
	spawnLog := installWarmPiFake(t)
	instance := New(t.TempDir())
	first, err := runWarmPiTurn(t, instance, nil, "model-a", "system", "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runWarmPiTurn(t, instance, first.Cursor, "model-a", "system", "fail"); err == nil {
		t.Fatal("warm Pi failure returned no error")
	}
	if got := piSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after warm failure fallback = %d, want 2", got)
	}
}

func TestPiFingerprintCoversLaunchConfiguration(t *testing.T) {
	base := provider.TurnInput{
		CWD:        "/workspace",
		Model:      "model-a",
		System:     "system-a",
		AgentDir:   "/agent",
		MCPServers: []provider.MCPServer{{Name: "docs", Command: "mcp", Args: []string{"--safe"}}},
		ToolPath:   "/tools-a",
	}
	fingerprint := piFingerprint(base, "/session-a")
	cwdChanged := base
	cwdChanged.CWD = "/workspace-b"
	modelChanged := base
	modelChanged.Model = "model-b"
	systemChanged := base
	systemChanged.System = "system-b"
	agentDirChanged := base
	agentDirChanged.AgentDir = "/agent-b"
	mcpChanged := base
	mcpChanged.MCPServers = []provider.MCPServer{{Name: "docs", Command: "mcp", Args: []string{"--changed"}}}
	envChanged := base
	envChanged.ToolPath = "/tools-b"
	variations := []struct {
		name  string
		input provider.TurnInput
		file  string
	}{
		{name: "cwd", input: cwdChanged, file: "/session-a"},
		{name: "model", input: modelChanged, file: "/session-a"},
		{name: "system", input: systemChanged, file: "/session-a"},
		{name: "agent dir", input: agentDirChanged, file: "/session-a"},
		{name: "mcp", input: mcpChanged, file: "/session-a"},
		{name: "env", input: envChanged, file: "/session-a"},
		{name: "session", input: base, file: "/session-b"},
	}
	for _, variation := range variations {
		t.Run(variation.name, func(t *testing.T) {
			if got := piFingerprint(variation.input, variation.file); got == fingerprint {
				t.Fatal("launch fingerprint did not change")
			}
		})
	}
}
