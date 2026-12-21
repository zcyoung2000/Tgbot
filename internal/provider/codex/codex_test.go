package codex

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
	answer, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, func(event provider.Event) {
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
	if turnCount != 2 {
		t.Fatalf("turn count = %d", turnCount)
	}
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
	arguments := appendMCPConfig([]string{"exec"}, []provider.MCPServer{{Name: "filesystem", Command: "npx", Args: []string{"-y", "server-filesystem", "/tmp"}, Env: map[string]string{"Z_KEY": "z", "A_KEY": "a"}}})
	joined := strings.Join(arguments, " ")
	for _, expected := range []string{
		"mcp_servers.filesystem.command=\"npx\"",
		"mcp_servers.filesystem.args=[\"-y\",\"server-filesystem\",\"/tmp\"]",
		"mcp_servers.filesystem.env.A_KEY=\"a\"",
		"mcp_servers.filesystem.env.Z_KEY=\"z\"",
	} {
		if !strings.Contains(joined, expected) {
			t.Errorf("MCP config args %q do not contain %q", joined, expected)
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
