package pi

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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
	script := "#!/bin/sh\nIFS= read -r request\nprintf '%s\\n' '{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true}' '{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"hello from fake pi\"}}' '{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input\":40,\"output\":8,\"cacheRead\":10,\"cacheWrite\":3,\"cost\":{\"total\":0.025}}}}' '{\"type\":\"agent_settled\"}'\n"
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

func TestHandledRPCPromptCompletesWithoutAgentSettled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs a shell script as the fake CLI")
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nIFS= read -r request\nprintf '%s\\n' '{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true,\"data\":{\"disposition\":\"handled\"}}' '{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"handled response\"}}'\nwhile IFS= read -r line; do :; done\n"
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
	script := "#!/bin/sh\nIFS= read -r request\nprintf '%s\\n' '{\"id\":\"turn-1\",\"type\":\"response\",\"success\":true}'\nprintf started > \"$TGBOT_TEST_PI_STARTED_PATH\"\nwhile IFS= read -r line; do :; done\n"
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
