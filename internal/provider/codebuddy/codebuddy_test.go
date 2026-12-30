package codebuddy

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
	"tgbot/internal/provider/warm"
)

func TestTurnParsesStreamUsageAndToolEvents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	argsPath := filepath.Join(t.TempDir(), "args")
	t.Setenv("TGBOT_ARGS", argsPath)
	snapshot := map[string]any{"scope": "turn", "kind": "snapshot", "total": map[string]any{"usage": map[string]int{"input_tokens": 40, "output_tokens": 8, "cache_read_input_tokens": 12}}}
	frames := []any{
		map[string]any{"type": "system", "subtype": "init", "session_id": "cb-session"},
		map[string]any{"type": "assistant", "session_id": "cb-session", "message": map[string]any{"id": "message-1", "content": []any{map[string]any{"type": "tool_use", "id": "tool-1", "name": "Bash", "input": map[string]string{"command": "printf ok"}}}}},
		map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tool-1", "content": []any{map[string]string{"type": "text", "text": "ok"}}}}}},
		map[string]any{"type": "stream_event", "event": map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]string{"type": "text_delta", "text": "partial "}}},
		map[string]any{"type": "assistant", "session_id": "cb-session", "message": map[string]any{"id": "message-1", "content": []any{map[string]string{"type": "text", "text": "final answer"}}}},
		map[string]any{"type": "system", "subtype": "usage_update", "_meta": map[string]any{"codebuddy.ai/turnUsage": snapshot}},
		map[string]any{"type": "result", "subtype": "success", "session_id": "cb-session", "result": "final answer", "usage": map[string]int{"input_tokens": 900}, "total_cost_usd": 0, "_meta": map[string]any{"codebuddy.ai/turnUsage": snapshot}},
	}
	var script strings.Builder
	script.WriteString("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$TGBOT_ARGS\"\nIFS= read -r _\n")
	for _, frame := range frames {
		data, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		script.WriteString("printf '%s\\n' '")
		script.Write(data)
		script.WriteString("'\n")
	}
	if err := os.WriteFile(filepath.Join(binDir, "codebuddy"), []byte(script.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var events []provider.Event
	result, err := New().Turn(context.Background(), provider.TurnInput{Prompt: "run", System: "system", Model: "hy4flash-free", CWD: t.TempDir()}, func(event provider.Event) { events = append(events, event) })
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "final answer" || string(result.Cursor) != "\"cb-session\"" || result.Usage == nil || result.Usage.InputTokens != 40 || result.Usage.OutputTokens != 8 || result.Usage.CachedInputTokens != 12 {
		t.Fatalf("turn result = %+v", result)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"--permission-mode", "bypassPermissions", "-y", "--append-system-prompt", "--model", "hy4flash-free"} {
		if !strings.Contains(string(args), expected) {
			t.Errorf("CLI arguments omit %q", expected)
		}
	}
	var tool, output, text bool
	turns := 0
	for _, event := range events {
		tool = tool || event.Kind == "tool" && event.Tool == "Bash"
		output = output || event.Kind == "tool_output" && event.Text == "ok"
		text = text || event.Kind == "text" && event.Text == "partial "
		if event.Kind == "turn" {
			turns = event.Turn
		}
	}
	if !tool || !output || !text || turns != 1 {
		t.Fatalf("events = %+v", events)
	}
}

func TestModelsHonorsProjectModelsAndAllowlist(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	user := filepath.Join(root, "user")
	workspace := filepath.Join(root, "workspace")
	for _, directory := range []string{bin, user, filepath.Join(workspace, ".codebuddy")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cli := "#!/bin/sh\n[ \"$CODEBUDDY_TUI_LANGUAGE\" = en ] || exit 2\necho '  --model <model> Currently supported: (built-in, second)'\n"
	if err := os.WriteFile(filepath.Join(bin, "codebuddy"), []byte(cli), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("CODEBUDDY_CONFIG_DIR", user)
	t.Setenv("CODEBUDDY_TUI_LANGUAGE", "zh")
	if err := os.WriteFile(filepath.Join(user, "models.json"), []byte("{\"models\":[{\"id\":\"built-in\",\"name\":\"user label\"}],\"availableModels\":[\"second\"]}"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := "{\"models\":[{\"id\":\"built-in\",\"name\":\"project label\"},{\"id\":\"custom\"}],\"availableModels\":[\"custom\",\"built-in\"]}"
	if err := os.WriteFile(filepath.Join(workspace, ".codebuddy", "models.json"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	models, err := New().Models(context.Background(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Model{{ID: "custom", Name: "custom"}, {ID: "built-in", Name: "project label"}}
	if len(models) != len(want) || models[0] != want[0] || models[1] != want[1] {
		t.Fatalf("models = %#v, want %#v", models, want)
	}
	t.Setenv("CODEBUDDY_MODEL", "from-env")
	project = "{\"models\":[{\"id\":\"built-in\",\"name\":\"project label\"},{\"id\":\"custom\"}],\"availableModels\":[]}"
	if err := os.WriteFile(filepath.Join(workspace, ".codebuddy", "models.json"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	models, err = New().Models(context.Background(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	want = []provider.Model{{ID: "built-in", Name: "project label"}, {ID: "second", Name: "second"}, {ID: "custom", Name: "custom"}, {ID: "from-env", Name: "from-env"}}
	if len(models) != len(want) {
		t.Fatalf("empty project allowlist models = %#v", models)
	}
	for index := range want {
		if models[index] != want[index] {
			t.Fatalf("empty project allowlist model %d = %#v, want %#v", index, models[index], want[index])
		}
	}
}

func TestLiveAuthenticatedTurn(t *testing.T) {
	if os.Getenv("TGBOT_LIVE_CODEBUDDY_TEST") != "1" {
		t.Skip("set TGBOT_LIVE_CODEBUDDY_TEST=1 for an authenticated CodeBuddy session, tool and resume test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	workspace := t.TempDir()
	const codeword = "maple-842"
	var sawToolEvent bool
	first, err := New().Turn(ctx, provider.TurnInput{
		CWD: workspace, Prompt: "Use Bash once to write exactly maple-842 to probe.txt here, then reply only READY.",
	}, func(event provider.Event) {
		sawToolEvent = sawToolEvent || event.Kind == "tool" && event.Tool == "Bash"
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "probe.txt"))
	if err != nil || strings.TrimSpace(string(data)) != codeword || len(first.Cursor) <= 2 || !sawToolEvent {
		t.Fatalf("tool result or native session missing: %q %s %v", first.Text, first.Cursor, err)
	}
	second, err := New().Turn(ctx, provider.TurnInput{CWD: workspace, Cursor: first.Cursor, Prompt: "What exact string did I ask you to store? Reply only with it."}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(second.Cursor) != string(first.Cursor) || !strings.Contains(second.Text, codeword) {
		t.Fatalf("native session did not resume: %q", second.Text)
	}
}

func TestWarmCodeBuddyReusesStreamCLIProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake CodeBuddy CLI uses a shell script")
	}
	warm.Shared.Clear()
	defer warm.Shared.Clear()
	binDir := t.TempDir()
	spawnLog := filepath.Join(t.TempDir(), "spawns")
	argsLog := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\n" +
		"echo spawn >> \"$TGBOT_TEST_CODEBUDDY_SPAWNS\"\n" +
		"printf '%s\\n' \"$*\" >> \"$TGBOT_TEST_CODEBUDDY_ARGS\"\n" +
		"while IFS= read -r line; do\n" +
		" case \"$line\" in\n" +
		"  *'\"type\":\"user\"'*) printf '%s\\n' '{\"type\":\"assistant\",\"session_id\":\"cb-session\",\"message\":{\"id\":\"message\",\"content\":[{\"type\":\"text\",\"text\":\"codebuddy answer\"}]}}' '{\"type\":\"result\",\"subtype\":\"success\",\"session_id\":\"cb-session\",\"result\":\"codebuddy answer\"}' ;;\n" +
		" esac\n" +
		"done\n"
	if err := os.WriteFile(filepath.Join(binDir, "codebuddy"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TGBOT_TEST_CODEBUDDY_SPAWNS", spawnLog)
	t.Setenv("TGBOT_TEST_CODEBUDDY_ARGS", argsLog)
	instance := New()
	input := provider.TurnInput{Model: "hy4.1-flash", System: "memory", CWD: os.TempDir()}
	input.Prompt = "first"
	first, err := instance.Turn(context.Background(), input, nil)
	if err != nil {
		t.Fatal(err)
	}
	input.Cursor = first.Cursor
	input.Prompt = "second"
	if _, err := instance.Turn(context.Background(), input, nil); err != nil {
		t.Fatal(err)
	}
	spawns, err := os.ReadFile(spawnLog)
	if err != nil || strings.Count(string(spawns), "spawn") != 1 {
		t.Fatalf("CodeBuddy spawn log = %q, %v", spawns, err)
	}
	args, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), "--resume") {
		t.Fatalf("CodeBuddy warm reuse repeated --resume: %s", args)
	}
}
