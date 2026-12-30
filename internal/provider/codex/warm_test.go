package codex

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"tgbot/internal/provider"
)

func installWarmFake(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake app-server uses a shell script")
	}
	binDir := t.TempDir()
	spawnLog := filepath.Join(t.TempDir(), "spawns")
	cli := filepath.Join(binDir, "codex")
	script := `#!/bin/sh
echo spawn >> "$TGBOT_TEST_SPAWNS"
turn=0
while IFS= read -r line; do
 id=$(printf '%s\n' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
 case "$line" in
  *'"method":"initialize"'*) printf '%s\n' "{\"jsonrpc\":\"2.0\",\"id\":$id,\"result\":{}}" ;;
  *'"method":"thread/start"'*) printf '%s\n' "{\"jsonrpc\":\"2.0\",\"id\":$id,\"result\":{\"thread\":{\"id\":\"thread-1\"}}}" ;;
  *'"method":"thread/resume"'*) printf '%s\n' "{\"jsonrpc\":\"2.0\",\"id\":$id,\"result\":{\"thread\":{\"id\":\"thread-1\"}}}" ;;
  *'"method":"turn/start"'*)
   turn=$((turn + 1))
   printf '%s\n' "{\"jsonrpc\":\"2.0\",\"id\":$id,\"result\":{\"turn\":{\"id\":\"turn-$turn\"}}}"
   case "$line" in
    *'"text":"fail"'*) printf '%s\n' '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"failed","error":{"message":"fake failure"}}}}' ;;
    *'"text":"wait"'*) ;;
    *) printf '%s\n' "{\"jsonrpc\":\"2.0\",\"method\":\"turn/completed\",\"params\":{\"threadId\":\"thread-1\",\"turn\":{\"id\":\"turn-$turn\",\"status\":\"completed\"}}}" ;;
   esac
   ;;
 esac
done
`
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TGBOT_TEST_SPAWNS", spawnLog)
	t.Cleanup(clearWarmPool)
	return spawnLog
}

func clearWarmPool() {
	warmServers.Lock()
	servers := make([]*appServer, 0, len(warmServers.idle))
	for len(warmServers.idle) > 0 {
		servers = append(servers, removeIdleLocked(0))
	}
	warmServers.Unlock()
	for _, server := range servers {
		server.stop()
	}
}

func warmSpawnCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(data) == 0 {
		return 0
	}
	return strings.Count(strings.TrimSpace(string(data)), "spawn")
}

var warmTestWorkspaces sync.Map

func runWarmTurn(t *testing.T, p *Provider, cursor json.RawMessage, model, prompt string) (provider.TurnResult, error) {
	t.Helper()
	workspace, ok := warmTestWorkspaces.Load(p)
	if !ok {
		workspace, _ = warmTestWorkspaces.LoadOrStore(p, t.TempDir())
		t.Cleanup(func() { warmTestWorkspaces.Delete(p) })
	}
	return p.Turn(context.Background(), provider.TurnInput{
		Prompt: prompt,
		Model:  model,
		CWD:    workspace.(string),
		Cursor: cursor,
	}, nil)
}

func TestWarmAppServerReusesProcessForSecondTurn(t *testing.T) {
	spawnLog := installWarmFake(t)
	p := New()
	first, err := runWarmTurn(t, p, nil, "model-a", "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := runWarmTurn(t, p, first.Cursor, "model-a", "second")
	if err != nil {
		t.Fatal(err)
	}
	if string(second.Cursor) != string(first.Cursor) {
		t.Fatalf("cursor changed from %s to %s", first.Cursor, second.Cursor)
	}
	if got := warmSpawnCount(t, spawnLog); got != 1 {
		t.Fatalf("spawn count = %d, want 1", got)
	}
}

func TestWarmFingerprintIgnoresTurnScopedSocketPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("warm tool sockets use Unix-domain sockets")
	}
	base := provider.TurnInput{CWD: "/workspace", Model: "model-a", System: "instructions"}
	first := base
	first.SendSocket = "/tmp/send-first.sock"
	second := base
	second.SendSocket = "/tmp/send-second.sock"
	if launchFor(first).fingerprint != launchFor(second).fingerprint {
		t.Fatal("turn-scoped socket paths changed the process fingerprint")
	}

	directory, err := os.MkdirTemp("", "codex-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	targetDir, err := os.MkdirTemp("/tmp", "c-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(targetDir)
	target := filepath.Join(targetDir, "send.sock")
	listener, err := net.Listen("unix", target)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	server := &appServer{socketDir: directory}
	if err := server.bindSockets(map[string]string{"TGBOT_SEND_SOCKET": target}); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "send")
	if linkedTarget, err := os.Readlink(link); err != nil || linkedTarget != target {
		t.Fatalf("bound socket target = %q, %v", linkedTarget, err)
	}
	connection, err := net.Dial("unix", link)
	if err != nil {
		t.Fatalf("connect through stable socket link: %v", err)
	}
	_ = connection.Close()
	if !server.unbindSockets(map[string]string{"TGBOT_SEND_SOCKET": target}) {
		t.Fatal("failed to detach the turn-scoped socket")
	}
	if err := server.bindSockets(map[string]string{"TGBOT_SEND_SOCKET": second.SendSocket}); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(link); err != nil || target != second.SendSocket {
		t.Fatalf("rebound socket target = %q, %v", target, err)
	}
}

func TestWarmAppServerExpiresAfterIdleTimeout(t *testing.T) {
	installWarmFake(t)
	p := New()
	p.idleTimeout = 20 * time.Millisecond
	result, err := runWarmTurn(t, p, nil, "model-a", "first")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		warmServers.Lock()
		idle := len(warmServers.idle)
		warmServers.Unlock()
		if idle == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("idle process for cursor %s was not reclaimed", result.Cursor)
}

func TestWarmAppServerLRUEvictsOldestProcess(t *testing.T) {
	spawnLog := installWarmFake(t)
	first, second, third := New(), New(), New()
	firstResult, err := runWarmTurn(t, first, nil, "model-a", "first")
	if err != nil {
		t.Fatal(err)
	}
	secondResult, err := runWarmTurn(t, second, nil, "model-a", "second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runWarmTurn(t, first, firstResult.Cursor, "model-a", "reuse first"); err != nil {
		t.Fatal(err)
	}
	if _, err := runWarmTurn(t, third, nil, "model-a", "third"); err != nil {
		t.Fatal(err)
	}
	if got := warmSpawnCount(t, spawnLog); got != 3 {
		t.Fatalf("spawn count before reusing evicted process = %d, want 3", got)
	}
	if _, err := runWarmTurn(t, second, secondResult.Cursor, "model-a", "second again"); err != nil {
		t.Fatal(err)
	}
	if got := warmSpawnCount(t, spawnLog); got != 4 {
		t.Fatalf("spawn count after LRU eviction = %d, want 4", got)
	}
}

func TestWarmAppServerRestartsWhenFingerprintChanges(t *testing.T) {
	spawnLog := installWarmFake(t)
	p := New()
	first, err := runWarmTurn(t, p, nil, "model-a", "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runWarmTurn(t, p, first.Cursor, "model-b", "second"); err != nil {
		t.Fatal(err)
	}
	if got := warmSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after fingerprint change = %d, want 2", got)
	}
}

func TestWarmAppServerRestartsAfterCachedProcessDies(t *testing.T) {
	spawnLog := installWarmFake(t)
	p := New()
	first, err := runWarmTurn(t, p, nil, "model-a", "first")
	if err != nil {
		t.Fatal(err)
	}
	warmServers.Lock()
	var cached *appServer
	for _, entry := range warmServers.idle {
		if entry.owner == p {
			cached = entry.server
		}
	}
	warmServers.Unlock()
	if cached == nil {
		t.Fatal("successful turn did not retain its process")
	}
	cached.cancel()
	<-cached.done
	if _, err := runWarmTurn(t, p, first.Cursor, "model-a", "second"); err != nil {
		t.Fatal(err)
	}
	if got := warmSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after process exit = %d, want 2", got)
	}
}

func TestWarmAppServerDoesNotCacheFailedTurn(t *testing.T) {
	spawnLog := installWarmFake(t)
	p := New()
	_, err := runWarmTurn(t, p, nil, "model-a", "fail")
	if err == nil || !strings.Contains(err.Error(), "fake failure") {
		t.Fatalf("failed turn error = %v", err)
	}
	if _, err := runWarmTurn(t, p, nil, "model-a", "success"); err != nil {
		t.Fatal(err)
	}
	if got := warmSpawnCount(t, spawnLog); got != 2 {
		t.Fatalf("spawn count after failed turn = %d, want 2", got)
	}
}

func TestWarmAppServerStopKillsActiveProcess(t *testing.T) {
	installWarmFake(t)
	p := New()
	turnDone := make(chan error, 1)
	go func() {
		_, err := p.Turn(context.Background(), provider.TurnInput{Prompt: "wait", CWD: t.TempDir()}, nil)
		turnDone <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		active := p.activeTurn
		p.mu.Unlock()
		if active != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-turnDone:
		if err == nil {
			t.Fatal("stopped turn returned success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stopped turn did not exit")
	}
	warmServers.Lock()
	defer warmServers.Unlock()
	for _, entry := range warmServers.idle {
		if entry.owner == p {
			t.Fatal("stopped process remained in the warm pool")
		}
	}
}
