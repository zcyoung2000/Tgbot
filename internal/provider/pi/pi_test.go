package pi

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"tgbot/internal/provider"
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
	result, err := New(dataDir).Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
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
	if result.Usage == nil || result.Usage.InputTokens != 40 || result.Usage.OutputTokens != 8 || result.Usage.CachedInputTokens != 10 || result.Usage.CacheWriteTokens != 3 || result.Usage.Cost < 0.024 {
		t.Fatalf("usage = %+v", result.Usage)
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
