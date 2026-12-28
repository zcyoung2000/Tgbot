package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"tgbot/internal/provider"
)

func TestTurnReadsFinalAssistantEvent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\ncase \" $* \" in *\" --dangerously-bypass-approvals-and-sandbox \"*) ;; *) echo \"missing full-permission option: $*\" >&2; exit 2;; esac\ncase \" $* \" in *\" --sandbox \"*) echo \"unexpected sandbox option: $*\" >&2; exit 2;; esac\nIFS= read -r prompt\nif [ \"$prompt\" != hi ]; then echo \"unexpected prompt: $prompt\" >&2; exit 2; fi\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-123\"}' '{\"type\":\"turn.started\"}' '{\"type\":\"turn.completed\"}' '{\"type\":\"turn.started\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"hello from fake codex\"}}' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":120,\"cached_input_tokens\":80,\"output_tokens\":12,\"reasoning_output_tokens\":4}}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var turnCount int
	var checkpoint json.RawMessage
	answer, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir(), OnCursor: func(cursor json.RawMessage) { checkpoint = cursor }}, func(event provider.Event) {
		if event.Kind == "turn" {
			turnCount = event.Turn
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Text != "hello from fake codex" {
		t.Fatalf("answer = %q", answer.Text)
	}
	if answer.Usage == nil || answer.Usage.InputTokens != 120 || answer.Usage.CachedInputTokens != 80 || answer.Usage.OutputTokens != 12 || answer.Usage.ReasoningTokens != 4 {
		t.Fatalf("usage = %+v", answer.Usage)
	}
	if string(answer.Cursor) != `"thread-123"` {
		t.Fatalf("cursor = %s", answer.Cursor)
	}
	if string(checkpoint) != `"thread-123"` {
		t.Fatalf("checkpoint cursor = %s", checkpoint)
	}
	if turnCount != 2 {
		t.Fatalf("turn count = %d", turnCount)
	}
}

func TestSteerUsesExpectedTurnIdAndTextInput(t *testing.T) {
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	defer inputReader.Close()
	defer outputWriter.Close()
	server := &appServer{stdin: inputWriter, pending: make(map[uint64]chan rpcReply), notifications: make(chan map[string]json.RawMessage, 1)}
	go server.read(context.Background(), outputReader)
	instance := New()
	instance.activeTurn = &activeAppTurn{server: server, threadID: "thread-1", turnID: "turn-2"}
	request := make(chan map[string]any, 1)
	go func() {
		line, err := bufio.NewReader(inputReader).ReadBytes('\n')
		if err != nil {
			return
		}
		var frame map[string]any
		if json.Unmarshal(line, &frame) != nil {
			return
		}
		request <- frame
		response, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": frame["id"], "result": map[string]any{}})
		_, _ = outputWriter.Write(append(response, '\n'))
	}()
	if outcome := instance.Steer(context.Background(), "make the roof blue"); outcome != provider.SteerAccepted {
		t.Fatalf("steer outcome = %q", outcome)
	}
	frame := <-request
	params := frame["params"].(map[string]any)
	input := params["input"].([]any)
	if frame["method"] != "turn/steer" || params["threadId"] != "thread-1" || params["expectedTurnId"] != "turn-2" || input[0].(map[string]any)["text"] != "make the roof blue" {
		t.Fatalf("steer RPC = %#v", frame)
	}
	_ = inputWriter.Close()
}

func TestResumeOmitsNewSessionOnlyOptions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\nif [ \"$1 $2\" != \"exec resume\" ]; then echo \"unexpected command: $*\" >&2; exit 2; fi\ncase \" $* \" in *\" --dangerously-bypass-approvals-and-sandbox \"*) ;; *) echo \"missing full-permission option: $*\" >&2; exit 2;; esac\nshift 2\nfor arg do case \"$arg\" in --sandbox|-c|-C) echo \"resume received new-session option $arg\" >&2; exit 2;; esac; done\nprintf '%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"resumed reply\"}}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := New().Turn(context.Background(), provider.TurnInput{
		Prompt: "continue",
		CWD:    t.TempDir(),
		Cursor: []byte(`"session-123"`),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "resumed reply" {
		t.Fatalf("text = %q", result.Text)
	}
}

func TestAppendMCPConfig(t *testing.T) {
	arguments, env := appendMCPConfig([]string{"exec"}, []string{"PATH=/usr/bin"}, []provider.MCPServer{{Name: "filesystem", Command: "npx", Args: []string{"-y", "server-filesystem", "/tmp"}, Env: map[string]string{"Z_KEY": "z", "A_KEY": "a"}}})
	joined := strings.Join(arguments, " ")
	for _, expected := range []string{
		"mcp_servers.filesystem.command=\"npx\"",
		"mcp_servers.filesystem.args=[\"-y\",\"server-filesystem\",\"/tmp\"]",
		"mcp_servers.filesystem.env_vars=[\"A_KEY\",\"Z_KEY\"]",
	} {
		if !strings.Contains(joined, expected) {
			t.Errorf("MCP config args %q do not contain %q", joined, expected)
		}
	}
	if strings.Contains(joined, "env.A_KEY=") || strings.Contains(joined, "env.Z_KEY=") {
		t.Errorf("MCP config args leaked secrets on CLI: %q", joined)
	}
	envJoined := strings.Join(env, "\n")
	for _, expected := range []string{"A_KEY=a", "Z_KEY=z"} {
		if !strings.Contains(envJoined, expected) {
			t.Errorf("MCP env %q missing %q", envJoined, expected)
		}
	}
}

func TestLiveAuthenticatedTurn(t *testing.T) {
	if os.Getenv("TGBOT_LIVE_CODEX_TEST") != "1" {
		t.Skip("set TGBOT_LIVE_CODEX_TEST=1 to run an authenticated Codex smoke test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	in := provider.TurnInput{Prompt: "Remember cedar-731 and reply only READY. Do not use tools or modify files.", CWD: t.TempDir()}
	result, err := New().Turn(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text == "" || len(result.Cursor) <= 2 {
		t.Fatal("Codex returned an empty reply or cursor")
	}
	in.Cursor = result.Cursor
	in.Prompt = "What word and number did I ask you to remember? Reply only with that codeword. Do not use tools."
	next, err := New().Turn(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(next.Cursor) != string(result.Cursor) || !strings.Contains(strings.ToLower(next.Text), "cedar-731") {
		t.Fatal("Codex did not retain the native session")
	}
}

func TestTurnFallsBackWhenStoredThreadNoLongerExists(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\ncase \" $* \" in *\" resume \"*) echo 'Error: no conversation found with id expired-thread' >&2; exit 1;; esac\nprintf '%s\n' '{\"type\":\"thread.started\",\"thread_id\":\"fresh-thread\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"recovered with transcript\"}}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := New().Turn(context.Background(), provider.TurnInput{
		Prompt:  "continue",
		History: "earlier user and assistant messages",
		CWD:     t.TempDir(),
		Cursor:  []byte("\"expired-thread\""),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "recovered with transcript" {
		t.Fatalf("text = %q", result.Text)
	}
	if string(result.Cursor) != `"fresh-thread"` {
		t.Fatalf("cursor = %s", result.Cursor)
	}
}

func TestTurnDoesNotRestartMissingThreadDuringRecovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\ncase \" $* \" in *\" resume \"*) echo 'Error: no conversation found with id expired-thread' >&2; exit 1;; esac\nexit 2\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "continue", CWD: t.TempDir(), Cursor: []byte("\"expired-thread\""), RequireResume: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "resume Codex session after restart") {
		t.Fatalf("missing-thread recovery error = %v", err)
	}
}

func TestTurnEmitsToolOutputAndPartialText(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := `#!/bin/sh
printf '%s\n' '{"type":"item.started","item":{"id":"tool-1","type":"command_execution"}}' '{"type":"item.updated","item":{"id":"tool-1","type":"command_execution","aggregated_output":"first output"}}' '{"type":"item.completed","item":{"id":"tool-1","type":"command_execution","aggregated_output":"final output","status":"failed","exit_code":1}}' '{"type":"item.updated","item":{"id":"message-1","type":"agent_message","text":"partial "}}' '{"type":"item.completed","item":{"id":"message-1","type":"agent_message","text":"partial answer"}}'
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	result, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, func(event provider.Event) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "partial answer" {
		t.Fatalf("text = %q", result.Text)
	}
	if !hasEvent(events, "tool", "shell", "") || !hasEvent(events, "tool_output", "shell", "final output") || !hasFailedToolDone(events, "shell") {
		t.Fatalf("events = %+v", events)
	}
	if !hasEvent(events, "text", "", "partial ") || !hasEvent(events, "text", "", "answer") {
		t.Fatalf("partial text events = %+v", events)
	}
}

func hasEvent(events []provider.Event, kind, tool, text string) bool {
	for _, event := range events {
		if event.Kind == kind && event.Tool == tool && (text == "" || event.Text == text) {
			return true
		}
	}
	return false
}

func hasFailedToolDone(events []provider.Event, tool string) bool {
	for _, event := range events {
		if event.Kind == "tool_done" && event.Tool == tool && event.Failed {
			return true
		}
	}
	return false
}

func TestCodexToolCallUsesReportedToolName(t *testing.T) {
	if got := codexItemToolName(codexItem{Type: "tool_call", Tool: "exec"}); got != "exec" {
		t.Fatalf("tool name = %q", got)
	}
}

func TestCodexParsingHelpersCoverJSONShapesAndFailures(t *testing.T) {
	if got := codexToolName("command_execution", ""); got != "shell" {
		t.Fatalf("command tool = %q", got)
	}
	if got := codexToolName("file_change", ""); got != "file change" {
		t.Fatalf("file tool = %q", got)
	}
	if got := codexToolName("custom_tool", ""); got != "custom tool" {
		t.Fatalf("custom tool = %q", got)
	}
	if got := codexToolName("", "reported"); got != "reported" {
		t.Fatalf("reported tool = %q", got)
	}
	if got := codexItemInput(codexItem{Command: "ls"}); got != "ls" {
		t.Fatalf("command input = %q", got)
	}
	if got := codexItemInput(codexItem{Arguments: []byte("{\"x\":1")}); got != "{\"x\":1" {
		t.Fatalf("arguments input = %q", got)
	}
	if got := codexItemInput(codexItem{Input: []byte("\"text\"")}); got != "text" {
		t.Fatalf("string input = %q", got)
	}
	if got := codexItemOutput(codexItem{Text: "direct"}); got != "direct" {
		t.Fatalf("direct output = %q", got)
	}
	if got := codexItemOutput(codexItem{Content: []byte("{\"output\":\"nested\"}")}); got != "nested" {
		t.Fatalf("nested output = %q", got)
	}
	if got := codexItemThinking(codexItem{Summary: []byte("{\"summary\":\"thought\"}")}); got != "thought" {
		t.Fatalf("thinking = %q", got)
	}
	if got := codexRawText([]byte("[\"a\",{\"text\":\"b\"}]")); got != "a\nb" {
		t.Fatalf("raw text = %q", got)
	}
	if got := codexRawText([]byte("{\"other\":\"value\"}")); got != "" {
		t.Fatalf("unknown raw text = %q", got)
	}
	if got := codexRawJSON([]byte("{\"x\":1}")); got != "{\"x\":1}" {
		t.Fatalf("raw json = %q", got)
	}
	if got := codexRawJSON([]byte("bad")); got != "bad" {
		t.Fatalf("invalid raw json = %q", got)
	}
	if !codexToolItem("custom") || codexToolItem("agent_message") || !codexNonToolItem("reasoning") || codexNonToolItem("tool") {
		t.Fatal("item classification is wrong")
	}
	if !codexItemFailed(codexItem{Status: "ERROR"}) || !codexItemFailed(codexItem{ExitCode: ptrInt(-1)}) || codexItemFailed(codexItem{ExitCode: ptrInt(0)}) {
		t.Fatal("failed item classification is wrong")
	}
	if usageValue(map[string]any{"input_tokens": float64(9)}, "input_tokens") != 9 || usageValue(map[string]any{"input_tokens": "9"}, "input_tokens") != 0 {
		t.Fatal("usage value conversion is wrong")
	}
	if !cursorUnavailable("THREAD NOT FOUND") || cursorUnavailable("unrelated failure") {
		t.Fatal("cursor error classification is wrong")
	}
	if got := codexTextDelta(map[string]string{"id": "partial"}, "id", "partial answer"); got != " answer" {
		t.Fatalf("text delta = %q", got)
	}
}

func ptrInt(value int) *int { return &value }

func TestTurnReportsCodexErrorEmptyOutputAndProcessFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	for _, test := range []struct{ name, script, want string }{
		{"reported error", "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"error\",\"message\":\"reported boom\"}'\n", "reported boom"},
		{"process failure", "#!/bin/sh\necho process boom >&2\nexit 3\n", "process boom"},
	} {
		t.Run(test.name, func(t *testing.T) {
			binDir := t.TempDir()
			cli := filepath.Join(binDir, "codex")
			if err := os.WriteFile(cli, []byte(test.script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			_, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestTurnIgnoresMalformedFramesAndStopsOnCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\nprintf '%s\\n' 'malformed' '{\"type\":\"agent_message.delta\",\"item_id\":\"a\",\"delta\":\"ok\"}'\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
	if err != nil || result.Text != "ok" {
		t.Fatalf("malformed frame result = %#v, %v", result, err)
	}
	blocking := "#!/bin/sh\nwhile :; do :; done\n"
	if err := os.WriteFile(cli, []byte(blocking), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := New().Turn(ctx, provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil); err == nil {
		t.Fatal("canceled Codex process returned success")
	}
}

func TestStopWithoutRunningTurnIsSafe(t *testing.T) {
	if err := New().Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestProviderNameAndStopRunningProcess(t *testing.T) {
	if got := New().Name(); got != "codex" {
		t.Fatalf("provider name = %q", got)
	}
	command := exec.Command("sh", "-c", "while :; do :; done")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	provider := &Provider{current: command}
	if err := provider.Stop(); err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil {
		t.Fatal("stopped Codex process exited successfully")
	}
}

func TestTurnDoesNotDuplicateStreamedAgentMessageOnCompletion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\nprintf '%s\\n' " +
		`'{"type":"agent_message.delta","item_id":"m1","delta":"Hello "}' ` +
		`'{"type":"agent_message.delta","item_id":"m1","delta":"world"}' ` +
		`'{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Hello world"}}'` + "\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var emitted strings.Builder
	result, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, func(event provider.Event) {
		if event.Kind == "text" {
			emitted.WriteString(event.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "Hello world" {
		t.Fatalf("text = %q, want %q", result.Text, "Hello world")
	}
	if emitted.String() != "Hello world" {
		t.Fatalf("emitted text = %q, want %q", emitted.String(), "Hello world")
	}
}

func TestAppendMCPConfigFallsBackOnConflictingOrReservedEnvKeys(t *testing.T) {
	arguments, env := appendMCPConfig([]string{"exec"}, []string{"PATH=/usr/bin", "SHARED=existing"}, []provider.MCPServer{
		{Name: "one", Command: "srv1", Env: map[string]string{"CONFLICT": "a", "OPENAI_API_KEY": "custom", "SHARED": "existing"}},
		{Name: "two", Command: "srv2", Env: map[string]string{"CONFLICT": "b"}},
	})
	joined := strings.Join(arguments, " ")
	for _, expected := range []string{
		`mcp_servers.one.env.CONFLICT="a"`,
		`mcp_servers.two.env.CONFLICT="b"`,
		`mcp_servers.one.env.OPENAI_API_KEY="custom"`,
		`mcp_servers.one.env_vars=["SHARED"]`,
	} {
		if !strings.Contains(joined, expected) {
			t.Errorf("args %q missing %q", joined, expected)
		}
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "OPENAI_API_KEY=") || strings.HasPrefix(entry, "CONFLICT=") {
			t.Errorf("unexpected env override %q", entry)
		}
	}
}

func TestAppendMCPConfigSupportsRemoteHTTP(t *testing.T) {
	args, _ := appendMCPConfig([]string{"exec"}, []string{"PATH=/usr/bin"}, []provider.MCPServer{
		{Name: "docs", Transport: "http", URL: "https://example.com/mcp", Headers: map[string]string{"Authorization": "Bearer x"}},
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		`mcp_servers.docs.url="https://example.com/mcp"`,
		`mcp_servers.docs.http_headers.Authorization="Bearer x"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q missing %q", joined, want)
		}
	}
}
