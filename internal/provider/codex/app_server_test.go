package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"tgbot/internal/provider"
)

func TestAppServerCrashReturnsErrorInsteadOfHanging(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	script := `#!/bin/sh
IFS= read -r init_line
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"capabilities":{}}}'
IFS= read -r initialized_line
IFS= read -r start_line
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-crash"}}}'
IFS= read -r turn_line
printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-crash"}}}'
echo "app-server crashed violently" >&2
exit 42
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := New().Turn(ctx, provider.TurnInput{Prompt: "hi", CWD: t.TempDir()}, nil)
	if err == nil || !strings.Contains(err.Error(), "app-server crashed violently") {
		t.Fatalf("expected crash error with stderr, got %v", err)
	}
}

func TestAppServerEmitsToolEventsAndOmitsEmptyResumeModel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "rpc.log")
	cli := filepath.Join(binDir, "codex")
	script := `#!/bin/sh
IFS= read -r init_line
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"capabilities":{}}}'
IFS= read -r initialized_line
IFS= read -r resume_line
printf '%s\n' "$resume_line" > "` + logPath + `"
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thread-1"}}}'
IFS= read -r turn_line
printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-1"}}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"item/started","params":{"item":{"id":"cmd-1","type":"commandExecution","command":"echo hi"}}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"item/commandExecution/outputDelta","params":{"itemId":"cmd-1","delta":"hi\n"}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"item/completed","params":{"item":{"id":"cmd-1","type":"commandExecution","aggregated_output":"hi\n","exit_code":0}}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"delta":"done"}}'
printf '%s\n' '{"jsonrpc":"2.0","method":"turn/completed","params":{"turn":{"status":"completed","usage":{"input_tokens":10,"output_tokens":5}}}}'
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	result, err := New().Turn(context.Background(), provider.TurnInput{
		Prompt: "hi",
		CWD:    t.TempDir(),
		Cursor: json.RawMessage(`"thread-1"`),
	}, func(event provider.Event) {
		events = append(events, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "done" {
		t.Fatalf("result.Text = %q, want done", result.Text)
	}
	resumeLine, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(resumeLine), `"model"`) {
		t.Fatalf("thread/resume unexpectedly sent empty model: %s", resumeLine)
	}
	var sawTool, sawOutput, sawDone bool
	for _, ev := range events {
		switch ev.Kind {
		case "tool":
			if ev.Tool == "shell" {
				sawTool = true
			}
		case "tool_output":
			if strings.Contains(ev.Text, "hi") {
				sawOutput = true
			}
		case "tool_done":
			if ev.Tool == "shell" && !ev.Failed {
				sawDone = true
			}
		}
	}
	if !sawTool || !sawOutput || !sawDone {
		t.Fatalf("missing tool events: tool=%v output=%v done=%v events=%+v", sawTool, sawOutput, sawDone, events)
	}
}
