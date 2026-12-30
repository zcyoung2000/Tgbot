package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/mcpserver"
	"tgbot/internal/provider"
	"tgbot/internal/skill"
	"tgbot/internal/store"
)

type testProvider struct {
	turn func(context.Context, provider.TurnInput, provider.EventHandler) (provider.TurnResult, error)
}

type steerTestProvider struct {
	outcome provider.SteerOutcome
	text    string
}

func (p *steerTestProvider) Steer(_ context.Context, text string) provider.SteerOutcome {
	p.text = text
	return p.outcome
}

func TestRuntimeSteerReservationAndFallbackOutcomes(t *testing.T) {
	for _, test := range []struct {
		outcome         provider.SteerOutcome
		expectedOutcome provider.SteerOutcome
		steered         bool
		runnable        bool
	}{
		{outcome: provider.SteerAccepted, expectedOutcome: provider.SteerAccepted, steered: true},
		{outcome: provider.SteerRefused, expectedOutcome: provider.SteerRefused, runnable: true},
		{outcome: provider.SteerIndeterminate, expectedOutcome: provider.SteerIndeterminate, steered: true},
		{outcome: "unexpected", expectedOutcome: provider.SteerIndeterminate, steered: true},
	} {
		t.Run(string(test.outcome), func(t *testing.T) {
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			job, inserted, err := db.Enqueue(context.Background(), 500, 42, 9, "change the background")
			if err != nil || !inserted {
				t.Fatalf("enqueue = %v, %v", inserted, err)
			}
			steerer := &steerTestProvider{outcome: test.outcome}
			runtime := &Runtime{config: config.BotConfig{ID: "steer-test"}, store: db, activeJob: 123, activeSteerer: steerer}
			steered, outcome := runtime.trySteer(context.Background(), job)
			if steered != test.steered || outcome != test.expectedOutcome || steerer.text != job.Text {
				t.Fatalf("trySteer = %v, %q, text=%q", steered, outcome, steerer.text)
			}
			started, err := db.StartJob(context.Background(), job.ID)
			if err != nil || started != test.runnable {
				t.Fatalf("queued fallback runnable=%v, error=%v", started, err)
			}
		})
	}
}

func TestRecoveryPromptPreservesOriginalTaskAndChecksExistingSideEffects(t *testing.T) {
	original := "Create the remaining Bots and migrate their Skills"
	if got := recoveryPrompt(store.Job{Text: original}); got != original {
		t.Fatalf("fresh task prompt changed to %q", got)
	}
	got := recoveryPrompt(store.Job{Text: original, RecoveryCount: 1})
	for _, expected := range []string{"service restart", "current provider session", "inspect the current workspace/state", "avoid repeating side effects", original} {
		if !strings.Contains(got, expected) {
			t.Errorf("recovery prompt does not contain %q: %s", expected, got)
		}
	}
}

func TestTelegramDeliveryRetriesPersistentlyAfterRetryAfter(t *testing.T) {
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "sendRichMessage" {
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`))
			return
		}
		writeRichResponse(w, 51, 42)
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	job, _, err := db.Enqueue(ctx, 712, 42, 8, "finish and reply")
	if err != nil {
		t.Fatal(err)
	}
	if started, err := db.StartJob(ctx, job.ID); err != nil || !started {
		t.Fatalf("start job = %v, %v", started, err)
	}
	if err := db.CompleteJob(ctx, job.ID, "the answer", nil, nil, "completed", "", "", nil); err != nil {
		t.Fatal(err)
	}
	job.Answer, job.Status = "the answer", "completed"
	runtime := &Runtime{telegram: telegram, store: db, config: config.BotConfig{ID: "delivery-retry"}}
	if err := runtime.deliverJob(ctx, job); err == nil {
		t.Fatalf("expected Telegram rate limit, calls=%d", calls.Load())
	}
	progressCalled := false
	if err := runtime.telegramProgressRequest(ctx, job.ChatID, func(context.Context) error {
		progressCalled = true
		return nil
	}); !errors.Is(err, errProgressSuperseded) || progressCalled {
		t.Fatalf("pending final delivery did not suppress progress: err=%v called=%t", err, progressCalled)
	}
	pending, err := db.UndeliveredJobs(ctx)
	if err != nil || len(pending) != 1 || pending[0].DeliveryAttempts != 1 {
		t.Fatalf("failed delivery was not persisted: %+v, %v", pending, err)
	}
	due, err := db.DueUndeliveredJobs(ctx, time.Now())
	if err != nil || len(due) != 0 {
		t.Fatalf("429 retry was not delayed: %+v, %v", due, err)
	}
	time.Sleep(2100 * time.Millisecond)
	runtime.retryUndeliveredJobs(ctx)
	if pending, err := db.UndeliveredJobs(ctx); err != nil || len(pending) != 0 || calls.Load() != 2 {
		t.Fatalf("scheduled retry did not deliver reply: pending=%+v calls=%d error=%v", pending, calls.Load(), err)
	}
	if err := runtime.telegramProgressRequest(ctx, job.ChatID, func(context.Context) error {
		progressCalled = true
		return nil
	}); err != nil || !progressCalled {
		t.Fatalf("successful final delivery did not release progress: err=%v called=%t", err, progressCalled)
	}
}

func TestTelegramRequestEnforcesChatSpacingAnd429Cooldown(t *testing.T) {
	runtime := &Runtime{
		config:              config.BotConfig{OwnerID: 42},
		privateRateInterval: 20 * time.Millisecond,
		globalRateInterval:  time.Millisecond,
	}
	ctx := context.Background()
	if err := runtime.telegramRequest(ctx, 42, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err := runtime.telegramRequest(ctx, 42, func(context.Context) error {
		return &tg.TooManyRequestsError{Message: "rate limited", RetryAfter: 1}
	})
	if telegramRetryAfter(err) != time.Second {
		t.Fatalf("rate limit error = %v", err)
	}
	if elapsed := time.Since(started); elapsed < 15*time.Millisecond {
		t.Fatalf("private chat requests were not spaced: %s", elapsed)
	}
	started = time.Now()
	if err := runtime.telegramRequest(ctx, 42, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed < time.Second {
		t.Fatalf("429 cooldown did not block the chat: %s", elapsed)
	}
}

func TestTelegramFinalDeliverySupersedesProgressRequests(t *testing.T) {
	runtime := &Runtime{config: config.BotConfig{ID: "priority-test"}}
	state := runtime.rateState(42)
	state.finalWaiting.Add(1)
	called := false
	err := runtime.telegramProgressRequest(context.Background(), 42, func(context.Context) error {
		called = true
		return nil
	})
	if !errors.Is(err, errProgressSuperseded) || called {
		t.Fatalf("progress request while final is pending = %v, called=%t", err, called)
	}
}

func TestProgressRefreshIntervalStepsUpForLongTurns(t *testing.T) {
	for _, test := range []struct {
		elapsed time.Duration
		want    time.Duration
	}{
		{elapsed: 0, want: 5 * time.Second},
		{elapsed: 2 * time.Minute, want: 10 * time.Second},
		{elapsed: 10 * time.Minute, want: 20 * time.Second},
	} {
		if got := progressRefreshInterval(0, test.elapsed); got != test.want {
			t.Errorf("progress interval after %s = %s, want %s", test.elapsed, got, test.want)
		}
	}
}

func (p testProvider) Name() string { return "test" }
func (testProvider) Stop() error    { return nil }
func (p testProvider) Turn(ctx context.Context, input provider.TurnInput, events provider.EventHandler) (provider.TurnResult, error) {
	if p.turn != nil {
		return p.turn(ctx, input, events)
	}
	return provider.TurnResult{Text: "test reply"}, nil
}

type trackingProvider struct {
	name  string
	stops int
}

func (p *trackingProvider) Name() string { return p.name }
func (p *trackingProvider) Stop() error  { p.stops++; return nil }
func (*trackingProvider) Turn(context.Context, provider.TurnInput, provider.EventHandler) (provider.TurnResult, error) {
	return provider.TurnResult{}, nil
}

func TestNewRuntimeRejectsInvalidConfigAndFilesystemFailures(t *testing.T) {
	t.Setenv("TGBOT_PROFILE_DIR", "")
	if _, err := NewRuntime(config.BotConfig{}, t.TempDir(), ""); err == nil {
		t.Fatal("NewRuntime accepted an invalid Bot configuration")
	}

	cfg, profile := runtimeConfigForInitializationTest(t)
	blockedWorkspace := filepath.Join(t.TempDir(), "workspace-file")
	if err := os.WriteFile(blockedWorkspace, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile.Workspace = blockedWorkspace
	if _, err := NewRuntime(profile, cfg.DataDir, ""); err == nil || !strings.Contains(err.Error(), "create workspace") {
		t.Fatalf("workspace creation error = %v", err)
	}

	blockedDataDir := t.TempDir()
	profile.Workspace = t.TempDir()
	botDataDir := profile.DataPath(blockedDataDir)
	if err := os.MkdirAll(botDataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(botDataDir, "tools"), []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRuntime(profile, blockedDataDir, ""); err == nil || !strings.Contains(err.Error(), "install file-send tool") {
		t.Fatalf("tool install error = %v", err)
	}
}

func TestNewRuntimeRejectsMissingProviderBeforeTelegramStartup(t *testing.T) {
	t.Setenv("TGBOT_PROFILE_DIR", "")
	cfg, profile := runtimeConfigForInitializationTest(t)
	profile.Workspace = t.TempDir()
	t.Setenv("PATH", t.TempDir())
	_, err := NewRuntime(profile, cfg.DataDir, "")
	if err == nil || !strings.Contains(err.Error(), "requires codex on PATH") {
		t.Fatalf("missing Codex CLI error = %v", err)
	}
}

func TestNewRuntimeTelegramIdentityAndMenuConfiguration(t *testing.T) {
	previousFactory := createTelegramBot
	t.Cleanup(func() { createTelegramBot = previousFactory })
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	previousPath := os.Getenv("PATH")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+previousPath)
	t.Setenv("TGBOT_PROFILE_DIR", "")

	for _, test := range []struct {
		name      string
		userID    int64
		failGetMe bool
		want      string
	}{
		{name: "success", userID: 101},
		{name: "identity mismatch", userID: 202, want: "identity mismatch"},
		{name: "getMe error", failGetMe: true, want: "identify Telegram bot"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg, profile := runtimeConfigForInitializationTest(t)
			profile.Workspace = filepath.Join(t.TempDir(), "workspace")
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				paths = append(paths, filepath.Base(request.URL.Path))
				w.Header().Set("Content-Type", "application/json")
				if filepath.Base(request.URL.Path) == "getMe" {
					if test.failGetMe {
						_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "description": "offline"})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"id": test.userID, "is_bot": true, "first_name": "Runtime Bot", "username": "runtime_test_bot"}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": true})
			}))
			t.Cleanup(server.Close)
			createTelegramBot = func(token string, options ...tg.Option) (*tg.Bot, error) {
				return tg.New(token, append([]tg.Option{tg.WithServerURL(server.URL)}, options...)...)
			}
			runtime, err := NewRuntime(profile, cfg.DataDir, filepath.Join(t.TempDir(), "bots.json"))
			if test.want != "" {
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("NewRuntime error = %v, want %q", err, test.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer runtime.Close()
			if runtime.TelegramID() != test.userID {
				t.Fatalf("Telegram ID = %d", runtime.TelegramID())
			}
			if len(paths) != 4 || paths[0] != "getMe" || paths[1] != "setMyCommands" || paths[2] != "setChatMenuButton" || paths[3] != "setChatMenuButton" {
				t.Fatalf("Telegram setup API calls = %#v", paths)
			}
		})
	}
}

func TestConfigureTelegramMenuHandlesTelegramFailuresAndFalseResponses(t *testing.T) {
	ctx := context.Background()
	setCommands := func(context.Context, *tg.SetMyCommandsParams) (bool, error) { return true, nil }
	setMenu := func(context.Context, *tg.SetChatMenuButtonParams) (bool, error) { return true, nil }
	if err := configureTelegramMenuWithAPI(ctx, setCommands, setMenu, 7, "", false); err != nil {
		t.Fatal(err)
	}
	if err := configureTelegramMenuWithAPI(ctx, func(context.Context, *tg.SetMyCommandsParams) (bool, error) { return false, nil }, setMenu, 0, "", false); err == nil || !strings.Contains(err.Error(), "did not accept bot commands") {
		t.Fatalf("false command result = %v", err)
	}
	if err := configureTelegramMenuWithAPI(ctx, func(context.Context, *tg.SetMyCommandsParams) (bool, error) { return false, errors.New("network") }, setMenu, 0, "", false); err == nil || err.Error() != "network" {
		t.Fatalf("command API error = %v", err)
	}
	if err := configureTelegramMenuWithAPI(ctx, setCommands, func(context.Context, *tg.SetChatMenuButtonParams) (bool, error) { return false, nil }, 0, "", false); err == nil || !strings.Contains(err.Error(), "menu button") {
		t.Fatalf("false menu result = %v", err)
	}
	calls := 0
	err := configureTelegramMenuWithAPI(ctx, setCommands, func(context.Context, *tg.SetChatMenuButtonParams) (bool, error) {
		calls++
		if calls == 2 {
			return false, nil
		}
		return true, nil
	}, 7, "", false)
	if err == nil || !strings.Contains(err.Error(), "owner chat") {
		t.Fatalf("false owner menu result = %v", err)
	}
	if err := configureTelegramMenuWithAPI(ctx, setCommands, func(_ context.Context, params *tg.SetChatMenuButtonParams) (bool, error) {
		if params.ChatID != 0 {
			return false, errors.New("owner denied")
		}
		return true, nil
	}, 7, "", false); err == nil || err.Error() != "owner denied" {
		t.Fatalf("owner API error = %v", err)
	}
}

func TestProviderConstructionAndRuntimeSwitchBranches(t *testing.T) {
	if _, err := newProviderForAccount("unknown", t.TempDir(), t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), "unsupported provider") {
		t.Fatalf("unknown provider error = %v", err)
	}
	missingPath := t.TempDir()
	t.Setenv("PATH", missingPath)
	if _, err := newProviderForAccount("codex", t.TempDir(), t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), "requires codex on PATH") {
		t.Fatalf("missing CLI error = %v", err)
	}
	binDir := t.TempDir()
	for _, name := range []string{"codex", "claude", "codebuddy", "pi", "agy"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)
	for _, test := range []struct{ name, expected string }{{"codex", "codex"}, {"claude", "claude"}, {"codebuddy", "codebuddy"}, {"pi", "pi"}, {"antigravity", "antigravity"}} {
		instance, err := newProviderForAccount(test.name, t.TempDir(), t.TempDir(), "")
		if err != nil || instance.Name() != test.expected {
			t.Errorf("provider %s = %v, %v", test.name, instance, err)
		}
	}
	if _, err := newProviderForAccount("antigravity", t.TempDir(), t.TempDir(), "missing-account"); err == nil || !strings.Contains(err.Error(), "unknown Antigravity account") {
		t.Fatalf("unknown Antigravity account error = %v", err)
	}

	old := &trackingProvider{name: "codex"}
	runtime := &Runtime{dataDir: t.TempDir(), serviceDataDir: t.TempDir(), provider: old, providerKey: "codex"}
	if err := runtime.ensureProvider("codex", ""); err != nil || old.stops != 0 {
		t.Fatalf("unchanged provider: stop=%d err=%v", old.stops, err)
	}
	runtime.providerKey = ""
	if err := runtime.ensureProvider("codex", ""); err != nil || runtime.providerKey != "codex" || old.stops != 0 {
		t.Fatalf("adopt existing provider key = %q stop=%d err=%v", runtime.providerKey, old.stops, err)
	}
	if err := runtime.ensureProvider("claude", ""); err != nil || runtime.providerKey != "claude" || old.stops != 1 {
		t.Fatalf("switch provider key = %q stop=%d err=%v", runtime.providerKey, old.stops, err)
	}
	current := runtime.provider
	t.Setenv("PATH", missingPath)
	if err := runtime.ensureProvider("pi", ""); err == nil || runtime.provider != current {
		t.Fatalf("failed switch changed provider: %v", err)
	}
}

func TestCodeBuddyAuthenticationIsCheckedWhenItsHeadlessTurnRuns(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := checkProviderAuthentication("codebuddy", ""); err != nil {
		t.Fatalf("CodeBuddy has no non-interactive authentication check: %v", err)
	}
}

func TestRuntimeTelegramIDReturnsConfiguredIdentity(t *testing.T) {
	runtime := &Runtime{telegramID: 987654321}
	if got := runtime.TelegramID(); got != 987654321 {
		t.Fatalf("TelegramID = %d", got)
	}
}

func runtimeConfigForInitializationTest(t *testing.T) (config.Config, config.BotConfig) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	dataDir := filepath.Join(root, "data")
	vault, err := credentials.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(7)); err != nil {
		t.Fatal(err)
	}
	project := config.Project{
		Profile:  config.BotConfig{ID: "runtime-test", Name: "Runtime test", TelegramID: 101, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "workspace")},
		Username: "runtime_test_bot", ManagerID: 202, Token: "101:test-token",
	}
	if err := config.SaveProjects(vault, []config.Project{project}); err != nil {
		t.Fatal(err)
	}
	configuration := config.Config{DataDir: dataDir}
	configPath := filepath.Join(root, "bots.json")
	encoded, err := json.Marshal(configuration)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(configPath)
	if err != nil || len(loaded.Bots) != 1 {
		t.Fatalf("load runtime test config = %#v, %v", loaded, err)
	}
	return loaded, loaded.Bots[0]
}

func TestProgressTextShowsElapsedTimeAndSteps(t *testing.T) {
	if got := progressText(4*time.Second, 2); got != "Working 4s · 2 steps" {
		t.Fatalf("active progress text = %q", got)
	}
	if got := progressText(0, 1); got != "Working 0s · 1 step" {
		t.Fatalf("initial progress text = %q", got)
	}
}

func TestRuntimeFormattingAndSecurityHelpersCoverBoundaries(t *testing.T) {
	for _, test := range []struct{ tool, want string }{
		{"bash", "Running command"}, {"shell", "Running command"}, {"exec", "Running command"},
		{"read_file", "Reading files"}, {"grep", "Reading files"}, {"find", "Reading files"},
		{"write_file", "Updating files"}, {"edit", "Updating files"}, {"patch", "Updating files"},
		{"send_document", "Sending file"}, {"custom", "Running custom"}, {"", "Working"},
	} {
		if got := progressAction(test.tool); got != test.want {
			t.Errorf("progressAction(%q) = %q, want %q", test.tool, got, test.want)
		}
	}
	if progressStatus("retrying after failure") != "Retrying turn" || progressStatus("compact context") != "Compacting context" || progressStatus("normal") != "" {
		t.Fatal("progressStatus boundary failed")
	}
	if progressOneLine("  many\tspaces\n here ") != "many spaces here" {
		t.Fatal("progressOneLine did not normalize whitespace")
	}
	if truncateProgressTail("abcdef", 0) != "" || truncateProgressTail("abcdef", 2) != "…f" || truncateProgressTail("abc", 10) != "abc" {
		t.Fatal("progress tail truncation failed")
	}
	if truncateText("😀abcdef", 4) != "cdef" || truncateText("abc", 5) != "abc" {
		t.Fatal("text truncation failed")
	}
	runtime := &Runtime{config: config.BotConfig{}}
	redacted := runtime.progressText("Bearer abcdefghijklmnop and 123456789:abcdefghijklmnopqrstuvwxyz1234")
	if strings.Contains(redacted, "abcdefghijklmnopqrstuvwxyz") || strings.Contains(redacted, "Bearer abcdef") {
		t.Fatalf("progress secret was not redacted: %q", redacted)
	}
	parts := telegramRichMessageParts("one")
	if len(parts) != 1 || parts[0] != "one" {
		t.Fatalf("text parts = %#v", parts)
	}
	if telegramRichMessageParts("   ") != nil {
		t.Fatal("blank text produced a part")
	}
	if first, rest := splitTelegramRichText("abc", 0); first != "" || rest != "abc" {
		t.Fatalf("zero limit split = %q, %q", first, rest)
	}
}

func TestRuntimeFileResolutionAndToolLifecycle(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(workspace, "file.md")
	if err := os.WriteFile(file, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	if _, err := runtime.resolveWorkspaceFile("missing"); err == nil {
		t.Fatal("resolved missing workspace file")
	}
	if _, err := runtime.resolveWorkspaceFile("."); err == nil {
		t.Fatal("resolved workspace directory as file")
	}
	if _, err := runtime.resolveLinkedFile("relative.md"); err == nil {
		t.Fatal("resolved missing relative linked file")
	}
	large := filepath.Join(workspace, "large.bin")
	fileHandle, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	if err := fileHandle.Truncate(49<<20 + 1); err != nil {
		t.Fatal(err)
	}
	if err := fileHandle.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.resolveWorkspaceFile("large.bin"); err == nil {
		t.Fatal("accepted oversized workspace file")
	}
	toolPath, err := installTool(filepath.Join(root, "bot-data"), "send")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(toolPath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("installed tool = %v, %v", info, err)
	}
	if err := removeTool(filepath.Dir(filepath.Dir(toolPath)), "send"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(toolPath); !os.IsNotExist(err) {
		t.Fatalf("tool was not removed: %v", err)
	}
	if err := removeTool(filepath.Dir(filepath.Dir(toolPath)), "missing"); err != nil {
		t.Fatal(err)
	}
}

func TestTurnProgressShowsOnlyNecessaryActivity(t *testing.T) {
	progress := &turnProgress{startedAt: time.Now()}
	progress.observe(provider.Event{Kind: "tool", Tool: "shell", Input: "printf report"})
	progress.observe(provider.Event{Kind: "tool_output", Tool: "shell", Text: "created report.md", Replace: true})
	progress.observe(provider.Event{Kind: "tool_done", Tool: "shell", Failed: true})
	progress.observe(provider.Event{Kind: "thinking", Text: "checking the next step"})
	message := progress.message(3 * time.Second)
	for _, expected := range []string{"Working 3s · 1 step", "Running command: printf report failed"} {
		if !strings.Contains(message, expected) {
			t.Fatalf("progress message %q does not contain %q", message, expected)
		}
	}
	if strings.Contains(message, "\n\n") {
		t.Fatalf("progress message should be compact without blank lines: %q", message)
	}
	for _, hidden := range []string{"Thinking", "Input", "Result", "created report.md"} {
		if strings.Contains(message, hidden) {
			t.Fatalf("progress message %q exposes unnecessary %q", message, hidden)
		}
	}
}

func TestTurnProgressShowsOnlyCurrentStepAndCountsAllSteps(t *testing.T) {
	progress := &turnProgress{lang: "en", modelLabel: "hy4.1-flash"}
	for _, command := range []string{"first command", "second command", "third command"} {
		progress.observe(provider.Event{Kind: "tool", Tool: "shell", Input: command})
		progress.observe(provider.Event{Kind: "tool_done", Tool: "shell"})
	}
	progress.observe(provider.Event{Kind: "tool", Tool: "shell", Input: "current command"})

	message := progress.message(25 * time.Second)
	want := "Working 25s · 4 steps · hy4.1-flash\n• Running command: current command"
	if message != want {
		t.Fatalf("active progress = %q, want %q", message, want)
	}
	for _, previous := range []string{"first command", "second command", "third command"} {
		if strings.Contains(message, previous) {
			t.Errorf("progress included completed step %q: %q", previous, message)
		}
	}

	progress.observe(provider.Event{Kind: "tool_done", Tool: "shell"})
	message = progress.message(26 * time.Second)
	if want := "Working 26s · 4 steps · hy4.1-flash\n✓ Running command: current command"; message != want {
		t.Fatalf("completed progress = %q, want %q", message, want)
	}

	progress.observe(provider.Event{Kind: "tool", Tool: "shell", Input: "failing command"})
	progress.observe(provider.Event{Kind: "tool_done", Tool: "shell", Failed: true})
	message = progress.message(27 * time.Second)
	if want := "Working 27s · 5 steps · hy4.1-flash\n✗ Running command: failing command failed"; message != want {
		t.Fatalf("failed progress = %q, want %q", message, want)
	}
	if strings.Contains(message, "current command") {
		t.Fatalf("failed progress retained a previous step: %q", message)
	}
}

func TestTurnProgressIgnoresNonDisplayEventsAndTracksProviderErrors(t *testing.T) {
	progress := &turnProgress{}
	progress.observe(provider.Event{Kind: "thinking", Text: "private reasoning"})
	progress.observe(provider.Event{Kind: "status", Text: "ordinary status"})
	progress.observe(provider.Event{Kind: "tool_done", Failed: true})
	if got := progress.message(time.Second); strings.Contains(got, "private reasoning") || strings.Contains(got, "failed") {
		t.Fatalf("ignored events changed progress: %q", got)
	}
	progress.observe(provider.Event{Kind: "status", Text: "retry after backoff"})
	if got := progress.message(time.Second); !strings.Contains(got, "Retrying turn") {
		t.Fatalf("retry progress = %q", got)
	}
	progress.observe(provider.Event{Kind: "error", Text: "private provider error detail"})
	if got := progress.message(time.Second); !strings.Contains(got, "Provider error failed") || strings.Contains(got, "private provider error detail") {
		t.Fatalf("error progress = %q", got)
	}
	withLastStep := &turnProgress{}
	withLastStep.observe(provider.Event{Kind: "tool", Tool: "shell", Input: "last command"})
	withLastStep.observe(provider.Event{Kind: "tool_done", Tool: "shell"})
	withLastStep.observe(provider.Event{Kind: "error", Text: "private provider error detail"})
	if got := withLastStep.message(time.Second); got != "Working 1s · 1 step\nProvider error failed · ✓ Running command: last command" {
		t.Fatalf("provider failure with last step = %q", got)
	}
}

func TestSkillPromptUsesNativeDiscoveryAndListsGlobalAndBotSkills(t *testing.T) {
	dataDir := t.TempDir()
	workspace := t.TempDir()
	skills, err := skill.NewStore(filepath.Join(dataDir, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if err := skills.Create("summarize", "---\nname: summarize\ndescription: Summarize decisions\n---\n\n# Summarize"); err != nil {
		t.Fatal(err)
	}
	global, err := skill.NewStore(filepath.Join(t.TempDir(), "global-skills"))
	if err != nil {
		t.Fatal(err)
	}
	if err := global.Create("shared", "---\nname: shared\ndescription: Shared guidance\n---\n\n# Shared"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{dataDir: dataDir, config: config.BotConfig{Workspace: workspace}, skillStore: skills, globalSkills: global}
	codexPrompt, err := runtime.skillPrompt("codex")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(codexPrompt, "summarize [bot]") || !strings.Contains(codexPrompt, "shared [global]") || !strings.Contains(codexPrompt, ".agents/skills") || !strings.Contains(codexPrompt, "tgbot-skill show <name>") {
		t.Fatalf("Codex Skill prompt = %q", codexPrompt)
	}
}

func TestPreparePiAgentDirKeepsMCPConfigPrivateAndProviderLoginAvailable(t *testing.T) {
	root := t.TempDir()
	globalAgentDir := filepath.Join(root, "global-pi")
	if err := os.MkdirAll(globalAgentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalAgentDir, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", globalAgentDir)
	servers := []provider.MCPServer{{Name: "filesystem", Command: "npx", Args: []string{"-y", "server-filesystem"}, Env: map[string]string{"MODE": "read-only"}}}
	agentDir, err := preparePiAgentDir(filepath.Join(root, "bot"), servers)
	if err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(agentDir, "auth.json")); err != nil || target != filepath.Join(globalAgentDir, "auth.json") {
		t.Fatalf("Pi auth link = %q, error = %v", target, err)
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "filesystem") || !strings.Contains(string(data), "server-filesystem") {
		t.Fatalf("Pi MCP config = %s", data)
	}
	info, err := os.Stat(filepath.Join(agentDir, "mcp.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("Pi MCP config mode = %v, error = %v", info.Mode().Perm(), err)
	}
	if _, err := mcpserver.NewStore(filepath.Join(root, "bot")).List(); err != nil {
		t.Fatal(err)
	}
}

func TestPreparePiAgentDirReconcilesProviderLinksAndRemovesOldMCPConfig(t *testing.T) {
	root := t.TempDir()
	globalAgentDir := filepath.Join(root, "global-pi")
	botDataDir := filepath.Join(root, "bot")
	if err := os.MkdirAll(globalAgentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"auth.json", "models.json", "settings.json"} {
		if err := os.WriteFile(filepath.Join(globalAgentDir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PI_CODING_AGENT_DIR", globalAgentDir)
	agentDir := filepath.Join(botDataDir, "pi-agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldSource := filepath.Join(root, "old-auth.json")
	if err := os.WriteFile(oldSource, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(oldSource, filepath.Join(agentDir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte("bot-owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	servers := []provider.MCPServer{{Name: "filesystem", Command: "npx"}}
	if _, err := preparePiAgentDir(botDataDir, servers); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(agentDir, "auth.json")); err != nil || target != filepath.Join(globalAgentDir, "auth.json") {
		t.Fatalf("reconciled auth link = %q, %v", target, err)
	}
	if data, err := os.ReadFile(filepath.Join(agentDir, "models.json")); err != nil || string(data) != "bot-owned" {
		t.Fatalf("existing bot model config changed to %q, %v", data, err)
	}
	if target, err := os.Readlink(filepath.Join(agentDir, "settings.json")); err != nil || target != filepath.Join(globalAgentDir, "settings.json") {
		t.Fatalf("settings link = %q, %v", target, err)
	}
	if _, err := preparePiAgentDir(botDataDir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(agentDir, "mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("empty MCP config remained: %v", err)
	}
}

func TestPreparePiAgentDirRejectsBlockedAndNonRegularPaths(t *testing.T) {
	root := t.TempDir()
	blockedBotData := filepath.Join(root, "blocked-bot-data")
	if err := os.WriteFile(blockedBotData, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := preparePiAgentDir(blockedBotData, nil); err == nil {
		t.Fatal("accepted a file as the Pi agent directory parent")
	}

	botDataDir := filepath.Join(root, "bot")
	agentDir := filepath.Join(botDataDir, "pi-agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(agentDir, "mcp.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := preparePiAgentDir(botDataDir, []provider.MCPServer{{Name: "filesystem", Command: "npx"}}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("non-regular Pi MCP path error = %v", err)
	}

	blockedAgentHome := filepath.Join(root, "agent-home-file")
	if err := os.WriteFile(blockedAgentHome, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", blockedAgentHome)
	if _, err := preparePiAgentDir(filepath.Join(root, "other-bot"), nil); err == nil {
		t.Fatal("accepted a non-directory Pi agent home")
	}
}

func TestExtractWorkspaceFileReferencesCreatesRichDocumentAttachments(t *testing.T) {
	workspace := t.TempDir()
	firstPath := filepath.Join(workspace, "reports", "summary.md")
	secondPath := filepath.Join(workspace, "notes.txt")
	if err := os.MkdirAll(filepath.Dir(firstPath), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{firstPath, secondPath} {
		if err := os.WriteFile(path, []byte("private test file"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	answer, documents := runtime.extractWorkspaceFileReferences("See [the summary](reports/summary.md), [same file](reports/summary.md), and [notes](notes.txt). Keep [the website](https://example.com) as a link. [Old link](tg://document?id=probe_doc)")
	if strings.Contains(answer, "reports/summary.md") || strings.Contains(answer, "notes.txt") || strings.Contains(answer, "tg://document") {
		t.Fatalf("reply retained local file destinations or tg://document: %q", answer)
	}
	if !strings.Contains(answer, "the summary") || !strings.Contains(answer, "same file") || !strings.Contains(answer, "notes") || !strings.Contains(answer, "https://example.com") || !strings.Contains(answer, "Old link") {
		t.Fatalf("reply lost link labels or external link: %q", answer)
	}
	if len(documents) != 2 {
		t.Fatalf("document attachments = %#v, want two unique files", documents)
	}
	canonicalFirstPath, err := filepath.EvalSymlinks(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	canonicalSecondPath, err := filepath.EvalSymlinks(secondPath)
	if err != nil {
		t.Fatal(err)
	}
	if documents[0].Path != canonicalFirstPath {
		t.Fatalf("first document = %#v", documents[0])
	}
	if documents[1].Path != canonicalSecondPath {
		t.Fatalf("second document = %#v", documents[1])
	}
}

func TestExtractWorkspaceFileReferencesCapsAtTenWithNotice(t *testing.T) {
	workspace := t.TempDir()
	var answer strings.Builder
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	for index := 1; index <= maxRichMessageDocuments+1; index++ {
		name := fmt.Sprintf("report-%d.md", index)
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&answer, "[%s](%s) ", name, name)
	}
	text, documents := runtime.extractWorkspaceFileReferences(answer.String())
	if !strings.Contains(text, "Only the first 10 referenced files were attached.") || len(documents) != maxRichMessageDocuments {
		t.Fatalf("extracted %d documents and text %q", len(documents), text)
	}
}

func TestUnresolvedWorkspaceFileReferenceIsVisibleInReply(t *testing.T) {
	runtime := &Runtime{config: config.BotConfig{ID: "test", Workspace: t.TempDir()}}
	answer, documents := runtime.extractWorkspaceFileReferences("Open [report](missing/report.md)")
	if answer != "Open report (attachment unavailable)" {
		t.Fatalf("unresolved reference reply = %q", answer)
	}
	if len(documents) != 0 {
		t.Fatalf("unresolved reference produced attachments: %#v", documents)
	}
}

func TestSendRichDocumentsUploadsMultipleDocumentBlocks(t *testing.T) {
	type testDocument struct {
		path, name, content string
	}
	documents := make([]testDocument, 0, maxRichMessageDocuments)
	linkedDocuments := make([]linkedWorkspaceFile, 0, maxRichMessageDocuments)
	for index := 1; index <= maxRichMessageDocuments; index++ {
		name := fmt.Sprintf("document-%d.md", index)
		path := filepath.Join(t.TempDir(), name)
		content := fmt.Sprintf("document %d contents", index)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		documents = append(documents, testDocument{path: path, name: name, content: content})
		linkedDocuments = append(linkedDocuments, linkedWorkspaceFile{ID: fmt.Sprintf("document_%d", index), Path: path})
	}
	requestResult := make(chan error, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "sendRichMessage" {
			requestResult <- fmt.Errorf("unexpected Telegram method %q", request.URL.Path)
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			requestResult <- err
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var payload struct {
			Blocks []struct {
				Type     string `json:"type"`
				Document struct {
					Media string `json:"media"`
				} `json:"document"`
			} `json:"blocks"`
		}
		if err := json.Unmarshal([]byte(request.FormValue("rich_message")), &payload); err != nil {
			requestResult <- err
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(payload.Blocks) != len(documents) {
			requestResult <- fmt.Errorf("rich message has %d blocks", len(payload.Blocks))
			http.Error(w, "unexpected document count", http.StatusBadRequest)
			return
		}
		for index, block := range payload.Blocks {
			expected := documents[index]
			attachmentName := expected.name
			if block.Type != "document" || block.Document.Media != "attach://"+attachmentName {
				requestResult <- fmt.Errorf("document block %d = %#v", index, block)
				http.Error(w, "unexpected document block", http.StatusBadRequest)
				return
			}
			file, _, err := request.FormFile(attachmentName)
			if err != nil {
				requestResult <- err
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			data, err := io.ReadAll(file)
			file.Close()
			if err != nil || string(data) != expected.content {
				requestResult <- fmt.Errorf("uploaded %s content = %q, error = %v", attachmentName, data, err)
				http.Error(w, "unexpected uploaded file", http.StatusBadRequest)
				return
			}
		}
		requestResult <- nil
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42,"type":"private"},"rich_message":{"blocks":[]}}}`))
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram}
	_, err = runtime.sendRichMessage(context.Background(), 42, models.InputRichMessage{}, nil, linkedDocuments...)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-requestResult; err != nil {
		t.Fatal(err)
	}
}

func TestSendRichReplyCombinesMarkdownAndMultipleLinkedFiles(t *testing.T) {
	var first, second string
	for index, target := range []*string{&first, &second} {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("file-%d.md", index+1))
		if err := os.WriteFile(path, []byte("document contents"), 0o600); err != nil {
			t.Fatal(err)
		}
		*target = path
	}
	requestResult := make(chan error, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "sendRichMessage" {
			requestResult <- fmt.Errorf("unexpected Telegram method %q", request.URL.Path)
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			requestResult <- err
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var payload struct {
			Markdown string `json:"markdown"`
			Media    []struct {
				ID  string `json:"id"`
				Doc struct {
					Media string `json:"media"`
				} `json:"media"`
			} `json:"media"`
		}
		if err := json.Unmarshal([]byte(request.FormValue("rich_message")), &payload); err != nil {
			requestResult <- err
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !strings.Contains(payload.Markdown, "![first](tg://document?id=document_1)") || !strings.Contains(payload.Markdown, "![second](tg://document?id=document_2)") || len(payload.Media) != 2 {
			requestResult <- fmt.Errorf("rich reply payload = %#v", payload)
			http.Error(w, "rich reply omitted links or media", http.StatusBadRequest)
			return
		}
		for index, entry := range payload.Media {
			name := filepath.Base([]string{first, second}[index])
			if entry.ID != fmt.Sprintf("document_%d", index+1) || entry.Doc.Media != "attach://"+name {
				requestResult <- fmt.Errorf("media binding %d = %#v", index, entry)
				http.Error(w, "invalid media binding", http.StatusBadRequest)
				return
			}
			if _, _, err := request.FormFile(name); err != nil {
				requestResult <- err
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		requestResult <- nil
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42,"type":"private"},"rich_message":{"blocks":[]}}}`))
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram}
	documents := []linkedWorkspaceFile{{ID: "document_1", Path: first}, {ID: "document_2", Path: second}}
	_, err = runtime.sendRichMessage(context.Background(), 42, models.InputRichMessage{Markdown: "Open ![first](tg://document?id=document_1) and ![second](tg://document?id=document_2)."}, nil, documents...)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-requestResult; err != nil {
		t.Fatal(err)
	}
}

func TestDeliverTelegramTable(t *testing.T) {
	const table = "## 表格\n\n| 功能 | Markdown | 效果检查 |\n|---|---|---|\n" +
		"| 粗体 | **文字** | 重点 |\n| 代码 | `code` | 等宽 |"
	for _, test := range []struct {
		name      string
		answer    string
		richError int
		wantRetry bool
	}{
		{name: "TestBot", answer: table},
		{name: "Muse comparison", answer: "## 一、官方方法\n\n| 方式 | 能力 | 限制 |\n|---|---|---|\n" +
			"| **Custom connector（自定义连接器）** | 连接远程 MCP server / OpenAPI / CLI | 只能由 Muse 主动发起调用 |\n" +
			"| **Muse Connector Platform** (`muse.ai/platform`) | 提交 HTTPS MCP 端点 | 面向公开发布的服务 |\n\n本地文档也印证了边界。"},
		{name: "table across text boundary", answer: strings.Repeat("中", 3985) + "\n\n" + table + "\n\n结论"},
		{name: "alignment without outer pipes", answer: "方式 | 能力\n:--- | ---:\nMuse | MCP"},
		{name: "fenced example", answer: "```markdown\n" + table + "\n```"},
		{name: "ordinary pipe", answer: "执行 `echo x | cat`"},
		{name: "rich message rejected", answer: table, richError: 400, wantRetry: false},
		{name: "temporary failure", answer: table, richError: 500, wantRetry: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			var calls []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				method := filepath.Base(req.URL.Path)
				calls = append(calls, method)
				if err := req.ParseMultipartForm(1 << 20); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				if method == "sendRichMessage" {
					var payload models.InputRichMessage
					if err := json.Unmarshal([]byte(req.FormValue("rich_message")), &payload); err != nil {
						t.Error(err)
					}
					if len(payload.Media) != 0 {
						t.Error("expected no media in rich message")
					}
					if test.richError != 400 && payload.Markdown != test.answer {
						t.Error("expected the entire original Markdown")
					}
					if test.richError != 0 {
						w.WriteHeader(test.richError)
						fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"rich message rejected"}`, test.richError)
						return
					}
				}
				if method == "sendMessage" {
					if req.FormValue("text") != test.answer || req.FormValue("parse_mode") != "" {
						t.Errorf("unexpected fallback sendMessage text=%q parse_mode=%q", req.FormValue("text"), req.FormValue("parse_mode"))
					}
					_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42,"type":"private"}}}`))
					return
				}
				writeRichResponse(w, 1, 42)
			}))
			defer api.Close()
			telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			job, _, err := db.Enqueue(ctx, 73, 42, 1, "table")
			if err != nil {
				t.Fatal(err)
			}
			job.Answer = test.answer
			if err := db.CompleteJob(ctx, job.ID, job.Answer, nil, nil, "completed", "", "", nil); err != nil {
				t.Fatal(err)
			}
			runtime := &Runtime{telegram: telegram, store: db, config: config.BotConfig{Provider: "codex"}}
			err = runtime.deliverJob(ctx, job)
			wantCalls := "sendRichMessage"
			if test.richError == 400 {
				wantCalls = "sendRichMessage sendRichMessage sendMessage"
			}
			if (err != nil) != test.wantRetry || strings.Join(calls, " ") != wantCalls {
				t.Fatalf("delivery calls = %v (want %q), error = %v", calls, wantCalls, err)
			}
			pending, err := db.UndeliveredJobs(ctx)
			if err != nil || (len(pending) > 0) != test.wantRetry {
				t.Fatalf("pending jobs = %d, error = %v", len(pending), err)
			}
			if test.wantRetry && (pending[0].DeliveryRichParts != 0 || pending[0].DeliveryRichDocumentsSent) {
				t.Fatal("failed table delivery advanced the outbox")
			}
		})
	}
}

func TestRichDeliveryResumesLegacyTextAndRetriesDocuments(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "report.md"), []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	accepted := strings.Repeat("a", 4000)
	table := "| 方式 | 能力 | 限制 |\n|---|---|---|\n| **Muse** | MCP | API |\n\n"
	answer := accepted + table + "[报告](report.md)"
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE jobs (id INTEGER PRIMARY KEY, update_id INTEGER, chat_id INTEGER,
        message_id INTEGER, text TEXT, status TEXT, answer TEXT, delivery_text_parts INTEGER, updated_at TEXT);
        INSERT INTO jobs VALUES (1, 22, 42, 5, 'task', 'completed', ?, 1, '')`, answer)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()

	var calls int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls++
		method := filepath.Base(req.URL.Path)
		switch calls {
		case 1:
			if method != "sendRichMessage" {
				t.Errorf("call 1 method = %q, want sendRichMessage", method)
			}
			if got := readRichText(t, req); got != table+"报告" {
				t.Errorf("expected a complete table followed by the document label, got %q", got)
			}
		case 2, 3:
			if method != "sendDocument" {
				t.Errorf("call %d method = %q, want sendDocument", calls, method)
			}
			if err := req.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
			}
			if _, _, err := req.FormFile("document"); err != nil {
				t.Errorf("expected uploaded document file: %v", err)
			}
		default:
			t.Errorf("unexpected request %d", calls)
		}
		if calls == 2 {
			http.Error(w, "temporary failure", http.StatusInternalServerError)
			return
		}
		if method == "sendDocument" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":2,"date":1,"chat":{"id":42,"type":"private"}}}`))
			return
		}
		writeRichResponse(w, calls, 42)
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram, store: persistence, config: config.BotConfig{Workspace: root, Provider: "codex"}}
	pending, err := persistence.UndeliveredJobs(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("outbox before first attempt: %d jobs, %v", len(pending), err)
	}
	if err := runtime.deliverJob(ctx, pending[0]); err == nil {
		t.Fatal("attachment failure unexpectedly succeeded")
	}
	pending, err = persistence.UndeliveredJobs(ctx)
	if err != nil || len(pending) != 1 || pending[0].DeliveryTextParts != 1 || pending[0].DeliveryRichParts != 1 || pending[0].DeliveryRichDocumentsSent {
		t.Fatalf("legacy delivery progress after attachment failure = %+v, %v", pending, err)
	}
	if err := runtime.deliverJob(ctx, pending[0]); err != nil {
		t.Fatalf("retrying legacy attachment delivery: %v", err)
	}
	if pending, err := persistence.UndeliveredJobs(ctx); err != nil || len(pending) != 0 || calls != 3 {
		t.Fatalf("after retry: calls=%d pending=%d, %v", calls, len(pending), err)
	}
}

func TestRichDeliveryResumesAfterLaterPartFailure(t *testing.T) {
	ctx := context.Background()
	intro := strings.Repeat("正文", 16380) + "\n\n"
	table := "| 方式 | 能力 | 限制 |\n|---|---|---|\n| **Muse** | MCP | API |"
	answer := intro + table
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	job, _, err := persistence.Enqueue(ctx, 23, 42, 1, "table")
	if err != nil {
		t.Fatal(err)
	}
	if err := persistence.CompleteJob(ctx, job.ID, answer, nil, nil, "completed", "", "", nil); err != nil {
		t.Fatal(err)
	}
	var calls int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls++
		want := table
		if calls == 1 {
			want = intro
		}
		if got := readRichText(t, req); got != want {
			t.Errorf("unexpected content on attempt %d (%d bytes)", calls, len(got))
		}
		if calls == 2 {
			http.Error(w, "temporary failure", http.StatusInternalServerError)
			return
		}
		writeRichResponse(w, calls, 42)
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram, store: persistence, config: config.BotConfig{Provider: "codex"}}
	pending, err := persistence.UndeliveredJobs(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("outbox = %+v, %v", pending, err)
	}
	if err := runtime.deliverJob(ctx, pending[0]); err == nil {
		t.Fatal("second-part failure unexpectedly succeeded")
	}
	pending, err = persistence.UndeliveredJobs(ctx)
	if err != nil || len(pending) != 1 || pending[0].DeliveryRichParts != 1 {
		t.Fatalf("rich progress after second-part failure = %+v, %v", pending, err)
	}
	if err := runtime.deliverJob(ctx, pending[0]); err != nil {
		t.Fatalf("retry second rich part: %v", err)
	}
	if calls != 3 {
		t.Fatalf("sent %d Rich Messages, want first part and two attempts for the second", calls)
	}
}

func TestRichDeliveryReplacesAlreadySentDocumentLinksOnRetry(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	filePath := filepath.Join(workspace, "reference.md")
	if err := os.WriteFile(filePath, []byte("reference"), 0o600); err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	job, _, err := persistence.Enqueue(ctx, 72, 42, 1, "show file")
	if err != nil {
		t.Fatal(err)
	}
	answer := "Reply [reference](" + filePath + ")"
	if err := persistence.CompleteJob(ctx, job.ID, answer, nil, nil, "completed", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := persistence.MarkRichReplyDelivered(ctx, job.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	var got string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "sendRichMessage" {
			t.Errorf("unexpected method %q", request.URL.Path)
		}
		got = readRichText(t, request)
		if strings.Contains(got, "tg://document") {
			t.Errorf("already sent document link remained in retry: %q", got)
		}
		writeRichResponse(w, 1, 42)
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram, store: persistence, config: config.BotConfig{Workspace: workspace, Provider: "codex"}}
	pending, err := persistence.UndeliveredJobs(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending jobs = %+v, %v", pending, err)
	}
	if err := runtime.deliverJob(ctx, pending[0]); err != nil {
		t.Fatal(err)
	}
	if got != "Reply reference" {
		t.Fatalf("retry text = %q, want %q", got, "Reply reference")
	}
}

func TestDeliveryRetryResendsRejectedReplyWithDocument(t *testing.T) {
	workspace := t.TempDir()
	filePath := filepath.Join(workspace, "reference.md")
	if err := os.WriteFile(filePath, []byte("private reference"), 0o600); err != nil {
		t.Fatal(err)
	}
	var richMessages, docMessages int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch filepath.Base(request.URL.Path) {
		case "sendRichMessage":
			richMessages++
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if richMessages == 1 {
				http.Error(w, "temporary failure", http.StatusInternalServerError)
				return
			}
			var payload struct {
				Markdown string `json:"markdown"`
				Media    []struct {
					ID string `json:"id"`
				} `json:"media"`
			}
			if err := json.Unmarshal([]byte(request.FormValue("rich_message")), &payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if payload.Markdown != "Reply reference" || strings.Contains(payload.Markdown, "tg://document") || len(payload.Media) != 0 {
				http.Error(w, "rich reply must send plain label without tg://document or media", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":{\"message_id\":2,\"date\":1,\"chat\":{\"id\":42,\"type\":\"private\"},\"rich_message\":{\"blocks\":[]}}}"))
		case "sendDocument":
			docMessages++
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":{\"message_id\":3,\"date\":1,\"chat\":{\"id\":42,\"type\":\"private\"}}}"))
		default:
			http.Error(w, "unexpected method", http.StatusNotFound)
		}
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	job, _, err := persistence.Enqueue(context.Background(), 71, 42, 1, "show file")
	if err != nil {
		t.Fatal(err)
	}
	if err := persistence.CompleteJob(context.Background(), job.ID, "Reply [reference]("+filePath+")", nil, nil, "completed", "", "", nil); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram, store: persistence, config: config.BotConfig{ID: "delivery-test", Provider: "codex", Workspace: workspace}}
	undelivered, err := persistence.UndeliveredJobs(context.Background())
	if err != nil || len(undelivered) != 1 {
		t.Fatalf("load outbox before first attempt = %+v, %v", undelivered, err)
	}
	if err := runtime.deliverJob(context.Background(), undelivered[0]); err == nil {
		t.Fatal("first attachment attempt unexpectedly succeeded")
	}
	undelivered, err = persistence.UndeliveredJobs(context.Background())
	if err != nil || len(undelivered) != 1 || undelivered[0].DeliveryRichParts != 0 {
		t.Fatalf("text progress after first attempt = %+v, %v", undelivered, err)
	}
	if err := runtime.deliverJob(context.Background(), undelivered[0]); err != nil {
		t.Fatalf("retry delivery: %v", err)
	}
	if richMessages != 2 || docMessages != 1 {
		t.Fatalf("sendRichMessage=%d sendDocument=%d, want 2 and 1", richMessages, docMessages)
	}
	undelivered, err = persistence.UndeliveredJobs(context.Background())
	if err != nil || len(undelivered) != 0 {
		t.Fatalf("completed delivery remains in outbox: %+v, %v", undelivered, err)
	}
}

func TestDeliveryProgressBoundsAndGeneratedAttachment(t *testing.T) {
	workspace := t.TempDir()
	filePath := filepath.Join(workspace, "result.md")
	if err := os.WriteFile(filePath, []byte("# Generated result"), 0o600); err != nil {
		t.Fatal(err)
	}
	var richCalls, documentCalls, deleteCalls int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch filepath.Base(request.URL.Path) {
		case "sendRichMessage":
			richCalls++
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":{\"message_id\":2,\"date\":1,\"chat\":{\"id\":42,\"type\":\"private\"},\"rich_message\":{\"blocks\":[]}}}"))
		case "sendDocument":
			documentCalls++
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":{\"message_id\":3,\"date\":1,\"chat\":{\"id\":42,\"type\":\"private\"}}}"))
		case "deleteMessage":
			deleteCalls++
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":true}"))
		default:
			t.Errorf("unexpected delivery method %q", request.URL.Path)
			http.NotFound(w, request)
		}
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	job, _, err := persistence.Enqueue(context.Background(), 88, 42, 5, "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := persistence.CompleteJob(context.Background(), job.ID, "**Generated**", []string{"result.md"}, nil, "completed", "", "", nil); err != nil {
		t.Fatal(err)
	}
	job.Answer, job.Files, job.ProgressMessageID = "**Generated**", []string{"result.md"}, 17
	runtime := &Runtime{telegram: telegram, store: persistence, config: config.BotConfig{ID: "delivery-branches", Provider: "codex", Workspace: workspace}}
	if err := runtime.deliverJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if richCalls != 1 || documentCalls != 1 || deleteCalls != 1 {
		t.Fatalf("delivery calls rich=%d document=%d delete=%d", richCalls, documentCalls, deleteCalls)
	}
	badTextProgress := job
	badTextProgress.DeliveryTextParts = 2
	if err := runtime.deliverJob(context.Background(), badTextProgress); err == nil || !strings.Contains(err.Error(), "exceeds reply parts") {
		t.Fatalf("invalid text progress error = %v", err)
	}
	badFileProgress := job
	badFileProgress.DeliveryRichDocumentsSent = true
	badFileProgress.DeliveryFilesSent = 2
	if err := runtime.deliverJob(context.Background(), badFileProgress); err == nil || !strings.Contains(err.Error(), "exceeds file count") {
		t.Fatalf("invalid file progress error = %v", err)
	}
}

func TestResolveLinkedFileAllowsAbsoluteLocalFilesOutsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	outside := filepath.Join(t.TempDir(), "owner-document.md")
	if err := os.WriteFile(outside, []byte("document"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	resolved, err := runtime.resolveLinkedFile(outside)
	if err != nil {
		t.Fatalf("resolve absolute linked file: %v", err)
	}
	want, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}
	if resolved != want {
		t.Fatalf("resolved path = %q, want %q", resolved, want)
	}
}

type recordingTelegramClient struct {
	client *http.Client
	path   string
	status int
	body   string
}

func (c *recordingTelegramClient) Do(request *http.Request) (*http.Response, error) {
	c.path = request.URL.String()
	response, err := c.client.Do(request)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		response.Body.Close()
		return nil, err
	}
	response.Body.Close()
	c.status, c.body = response.StatusCode, string(data)
	response.Body = io.NopCloser(strings.NewReader(c.body))
	return response, nil
}

func TestExtractFileMarkersRemovesOnlySafeWorkspacePaths(t *testing.T) {
	text, files := extractFileMarkers("Done.\nTGBOT_FILE: reports/result.md\nTGBOT_FILE: ../secret.txt\nTGBOT_FILE: /tmp/absolute.txt")
	if text != "Done." {
		t.Fatalf("reply text = %q", text)
	}
	if len(files) != 1 || files[0] != "reports/result.md" {
		t.Fatalf("file paths = %#v", files)
	}
}

func TestConfiguredModelDoesNotCarryAcrossProviderSwitch(t *testing.T) {
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	if err := persistence.SwitchProvider(context.Background(), "pi"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Provider: "codex", Model: "codex-model"}, store: persistence}
	providerName, model := runtime.selection(context.Background())
	if providerName != "pi" || model != "" {
		t.Fatalf("selection = %q, %q", providerName, model)
	}
	if err := persistence.SetState(context.Background(), "selected_model_pi", "pi-model"); err != nil {
		t.Fatal(err)
	}
	providerName, model = runtime.selection(context.Background())
	if providerName != "pi" || model != "pi-model" {
		t.Fatalf("provider-specific selection = %q, %q", providerName, model)
	}
}

func TestAntigravityAccountSelectionKeepsModelsSeparate(t *testing.T) {
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	ctx := context.Background()
	accountID := "9e1c31aedc7444b4a98f15236f90c736"
	if err := persistence.SwitchAntigravityAccount(ctx, accountID); err != nil {
		t.Fatal(err)
	}
	if err := persistence.SetState(ctx, "selected_model_antigravity", "default-account-model"); err != nil {
		t.Fatal(err)
	}
	if err := persistence.SetState(ctx, modelStateKey("antigravity", accountID), "work-account-model"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Provider: "antigravity"}, store: persistence}
	providerName, model := runtime.selection(ctx)
	if providerName != "antigravity" || model != "work-account-model" {
		t.Fatalf("work account selection = %q, %q", providerName, model)
	}
	if err := persistence.SwitchAntigravityAccount(ctx, ""); err != nil {
		t.Fatal(err)
	}
	providerName, model = runtime.selection(ctx)
	if providerName != "antigravity" || model != "default-account-model" {
		t.Fatalf("default account selection = %q, %q", providerName, model)
	}
}

func TestAntigravityMCPConfigStateIsIsolatedByAccount(t *testing.T) {
	first := antigravityMCPConfigKey("first-account")
	second := antigravityMCPConfigKey("second-account")
	defaultAccount := antigravityMCPConfigKey("")
	if first == second || first == defaultAccount || second == defaultAccount {
		t.Fatalf("Antigravity MCP state keys are not isolated: %q, %q, %q", first, second, defaultAccount)
	}
}

func TestAntigravityAuthenticationUsesSelectedGeminiHome(t *testing.T) {
	binDir := t.TempDir()
	resultPath := filepath.Join(t.TempDir(), "result")
	cli := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\nprintf '%s\\n' \"$GEMINI_HOME|$*\" > \"$TGBOT_AUTH_RESULT_PATH\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GEMINI_HOME", "/wrong/account")
	t.Setenv("TGBOT_AUTH_RESULT_PATH", resultPath)
	if err := checkProviderAuthentication("agy", "", "/profiles/work"); err != nil {
		t.Fatal(err)
	}
	result, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(result), "/profiles/work|login --status\n"; got != want {
		t.Fatalf("Antigravity authentication command = %q, want %q", got, want)
	}
}

func TestProviderSwitchChecksTargetProvidersOwnModel(t *testing.T) {
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	if err := persistence.SetState(context.Background(), "selected_model_codex", "codex-model"); err != nil {
		t.Fatal(err)
	}
	if err := persistence.SetState(context.Background(), "selected_model_pi", "pi-model"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Provider: "codex", Model: "codex-default"}, store: persistence}
	model, err := runtime.modelForProvider(context.Background(), "pi")
	if err != nil || model != "pi-model" {
		t.Fatalf("Pi model = %q, %v", model, err)
	}
	model, err = runtime.modelForProvider(context.Background(), "antigravity")
	if err != nil || model != "" {
		t.Fatalf("Antigravity model = %q, %v", model, err)
	}
	model, err = runtime.modelForProvider(context.Background(), "codex")
	if err != nil || model != "codex-model" {
		t.Fatalf("Codex model override = %q, %v", model, err)
	}
}

func TestSplitTelegramRichTextKeepsRichMessageLengthWithinLimit(t *testing.T) {
	message := strings.Repeat("😀", telegramRichMessageLimit+1) + "tail"
	first, rest := splitTelegramRichText(message, telegramRichMessageLimit)
	if got := utf8.RuneCountInString(first); got != telegramRichMessageLimit {
		t.Fatalf("first chunk uses %d rich-message characters", got)
	}
	if first+rest != message {
		t.Fatal("split changed the input text")
	}
	if !strings.HasPrefix(rest, "😀") {
		t.Fatalf("split a surrogate pair: remainder=%q", rest)
	}
	legacyBoundary := strings.Repeat("a", 3999) + "😀tail"
	remaining, err := remainingLegacyText(legacyBoundary, 1)
	if err != nil || remaining != "😀tail" {
		t.Fatalf("legacy remainder = %q, error = %v", remaining, err)
	}
}

func TestWorkspaceFileResolutionRejectsEscapingSymlink(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(workspace, "result.txt")
	if err := os.WriteFile(inside, []byte("result"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(workspace, "escape.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	resolved, err := runtime.resolveWorkspaceFile("result.txt")
	canonicalInside, canonicalErr := filepath.EvalSymlinks(inside)
	if err != nil || canonicalErr != nil || resolved != canonicalInside {
		t.Fatalf("inside path = %q, %v", resolved, err)
	}
	if _, err := runtime.resolveWorkspaceFile("escape.txt"); err == nil {
		t.Fatal("workspace symlink escape was accepted")
	}
}

func TestVerifyWorkspaceAccessRemovesProbeFile(t *testing.T) {
	workspace := t.TempDir()
	if err := verifyWorkspaceAccess(workspace); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("workspace probe left files behind: %v", entries)
	}
}

func TestVerifyWorkspaceAccessRejectsMissingAndNonDirectoryPaths(t *testing.T) {
	if err := verifyWorkspaceAccess(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("workspace access accepted a missing directory")
	}
	file := filepath.Join(t.TempDir(), "workspace-file")
	if err := os.WriteFile(file, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyWorkspaceAccess(file); err == nil {
		t.Fatal("workspace access accepted a regular file")
	}
}

func TestHandleMessageReturnsErrorsBeforeProviderExecution(t *testing.T) {
	for _, test := range []struct{ name, want string }{
		{name: "missing memory", want: "read Bot memory"},
		{name: "corrupt cursor", want: "read provider cursor"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dataDir, workspace := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(dataDir, "MEMORY.md"), []byte("memory"), 0o600); err != nil {
				t.Fatal(err)
			}
			persistence, err := store.Open(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			defer persistence.Close()
			job, _, err := persistence.Enqueue(context.Background(), 5, 42, 1, "task")
			if err != nil {
				t.Fatal(err)
			}
			runtime := &Runtime{config: config.BotConfig{ID: "handle-message-test", Provider: "codex", Workspace: workspace}, dataDir: dataDir, serviceDataDir: dataDir, provider: testProvider{}, providerKey: "codex", store: persistence}
			if test.name == "corrupt cursor" {
				db, err := sql.Open("sqlite", filepath.Join(dataDir, "conversation.sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec("INSERT INTO state(key,value) VALUES('provider_cursor_codex','not-json')"); err != nil {
					_ = db.Close()
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(filepath.Join(runtime.dataDir, "MEMORY.md")); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, _, err := runtime.handleMessage(context.Background(), job, "codex", "", "", nil); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("handleMessage error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestHandleMessageBuildsProviderInputAndValidatesProviderOutput(t *testing.T) {
	for _, test := range []struct {
		name    string
		result  provider.TurnResult
		turnErr error
		wantErr string
	}{
		{name: "success", result: provider.TurnResult{Text: "answer", Cursor: json.RawMessage(`"session"`), Usage: &provider.Usage{InputTokens: 3}}},
		{name: "provider failure", result: provider.TurnResult{Text: "partial"}, turnErr: errors.New("provider down"), wantErr: "provider down"},
		{name: "empty reply", result: provider.TurnResult{Cursor: json.RawMessage(`"session"`)}, wantErr: "empty reply"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dataDir, workspace := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(dataDir, "MEMORY.md"), []byte("durable preference"), 0o600); err != nil {
				t.Fatal(err)
			}
			persistence, err := store.Open(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			defer persistence.Close()
			job, _, err := persistence.Enqueue(context.Background(), 51, 42, 2, "current task")
			if err != nil {
				t.Fatal(err)
			}
			if err := persistence.SetState(context.Background(), "provider_cursor_codex", json.RawMessage(`"prior-session"`)); err != nil {
				t.Fatal(err)
			}
			skills, err := skill.NewStore(filepath.Join(dataDir, "skills"))
			if err != nil {
				t.Fatal(err)
			}
			var received provider.TurnInput
			var eventCount int
			runtime := &Runtime{config: config.BotConfig{ID: "handle-message", Provider: "codex", Soul: "concise", Workspace: workspace}, dataDir: dataDir, serviceDataDir: dataDir, provider: testProvider{turn: func(_ context.Context, input provider.TurnInput, handler provider.EventHandler) (provider.TurnResult, error) {
				received = input
				if handler != nil {
					handler(provider.Event{Kind: "tool", Tool: "read_file"})
					eventCount++
				}
				return test.result, test.turnErr
			}}, providerKey: "codex", store: persistence, skillStore: skills}
			answer, cursor, usage, err := runtime.handleMessage(context.Background(), job, "codex", "model-x", "", func(provider.Event) { eventCount++ })
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("handleMessage error = %v, want %q", err, test.wantErr)
				}
				if test.name == "provider failure" && answer != "partial" {
					t.Fatalf("partial answer = %q", answer)
				}
				return
			}
			if err != nil || answer != "answer" || string(cursor) != `"session"` || usage == nil || usage.InputTokens != 3 {
				t.Fatalf("handleMessage = %q, %s, %+v, %v", answer, cursor, usage, err)
			}
			if received.Prompt != job.Text || received.Model != "model-x" || received.CWD != workspace || received.System == "" || !strings.Contains(received.System, "durable preference") || received.SendSocket == "" || received.SkillSocket == "" || eventCount != 2 {
				t.Fatalf("provider input = %+v, event count=%d", received, eventCount)
			}
		})
	}
}

func TestPiAuthenticationCheckUsesSelectedModelAndNeverRefreshesCredentials(t *testing.T) {
	binDir := t.TempDir()
	argsPath := filepath.Join(t.TempDir(), "args")
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$TGBOT_AUTH_ARGS_PATH\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TGBOT_AUTH_ARGS_PATH", argsPath)
	if err := checkProviderAuthentication("pi", "openai/gpt-4.1"); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(args), "auth check --model openai/gpt-4.1 --no-refresh\n"; got != want {
		t.Fatalf("Pi auth check args = %q, want %q", got, want)
	}
}

func TestPiAuthenticationCheckWithoutSelectedModelDoesNotGuessProvider(t *testing.T) {
	if err := checkProviderAuthentication("pi", ""); err != nil {
		t.Fatal(err)
	}
}

func TestCodexAuthenticationFailureIsActionable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := checkProviderAuthentication("codex", ""); err == nil || !strings.Contains(err.Error(), "not authenticated") {
		t.Fatalf("authentication error = %v", err)
	}
}

func TestClearConversationRetainsMemoryAndProjectFiles(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	dataDir := filepath.Join(root, "bot-data")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	projectFile := filepath.Join(workspace, "keep.txt")
	if err := os.WriteFile(projectFile, []byte("project"), 0o600); err != nil {
		t.Fatal(err)
	}
	memoryPath := filepath.Join(dataDir, "MEMORY.md")
	if err := os.WriteFile(memoryPath, []byte("keep this memory"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(dataDir, "sessions", "pi.jsonl")
	if err := os.WriteFile(sessionPath, []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	if err := persistence.AddMessage(context.Background(), "user", "old conversation"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := persistence.Enqueue(context.Background(), 8, 7, 1, "queued work"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}, dataDir: dataDir, store: persistence}
	message, err := runtime.clearConversation(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if message == "" {
		t.Fatal("clear confirmation is empty")
	}
	if _, err := os.Stat(projectFile); err != nil {
		t.Fatalf("project file was removed: %v", err)
	}
	if data, err := os.ReadFile(memoryPath); err != nil || string(data) != "keep this memory" {
		t.Fatalf("memory = %q, %v", data, err)
	}
	if _, err := os.Stat(sessionPath); !os.IsNotExist(err) {
		t.Fatalf("provider session still exists: %v", err)
	}
	messages, err := persistence.RecentMessages(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 0 {
		t.Fatalf("conversation messages remain: %+v", messages)
	}
	_, err = runtime.clearConversation(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	resetMemory, err := os.ReadFile(memoryPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(resetMemory) != "# Long-term memory\n\nDurable facts and preferences for this Bot.\n" {
		t.Fatalf("reset memory = %q", resetMemory)
	}
}

func TestOwnerPrivateMessageRunsThroughQueueAndTelegramDelivery(t *testing.T) {
	var mu sync.Mutex
	var sentTexts []string
	var sentMarkups []string
	var editedTexts []string
	var deletedMessages int
	messageID := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		defer request.Body.Close()
		method := filepath.Base(request.URL.Path)
		switch method {
		case "sendRichMessage":
			text := readRichText(t, request)
			mu.Lock()
			sentTexts = append(sentTexts, text)
			sentMarkups = append(sentMarkups, request.FormValue("reply_markup"))
			messageID++
			currentID := messageID
			mu.Unlock()
			writeRichResponse(w, currentID, 77)
		case "editMessageText":
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			editedTexts = append(editedTexts, readRichText(t, request))
			mu.Unlock()
			writeRichResponse(w, 1, 77)
		case "deleteMessage":
			mu.Lock()
			deletedMessages++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		case "sendChatAction":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			t.Errorf("unexpected Telegram method path=%q method=%q", request.URL.Path, request.Method)
			http.Error(w, "unexpected Telegram method", http.StatusNotFound)
		}
	}))
	defer api.Close()
	dataDir := t.TempDir()
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "MEMORY.md"), []byte("test memory"), 0o600); err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	cfg := config.BotConfig{ID: "test-bot", Name: "Test Bot", OwnerID: 42, Provider: "test", Workspace: workspace}
	runtime := &Runtime{config: cfg, dataDir: dataDir, queue: make(chan store.Job, 4), provider: testProvider{}, store: persistence}
	httpClient := &recordingTelegramClient{client: api.Client()}
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL), tg.WithHTTPClient(time.Minute, httpClient), tg.WithWorkers(1), tg.WithDefaultHandler(runtime.handleUpdate))
	if err != nil {
		t.Fatal(err)
	}
	runtime.telegram = telegram
	ctx, cancel := context.WithCancel(context.Background())
	workerDone := make(chan struct{})
	runtime.handleUpdate(ctx, telegram, &models.Update{ID: 9, Message: &models.Message{ID: 3, From: &models.User{ID: 7}, Chat: models.Chat{ID: 77, Type: "private"}, Text: "unauthorized"}})
	runtime.handleUpdate(ctx, telegram, &models.Update{ID: 10, Message: &models.Message{ID: 4, From: &models.User{ID: 42}, Chat: models.Chat{ID: -99, Type: "group"}, Text: "group message"}})
	runtime.handleUpdate(ctx, telegram, &models.Update{ID: 11, Message: &models.Message{ID: 6, From: &models.User{ID: 42}, Chat: models.Chat{ID: 77, Type: "private"}, Text: "do task"}})
	runtime.handleUpdate(ctx, telegram, &models.Update{ID: 11, Message: &models.Message{ID: 6, From: &models.User{ID: 42}, Chat: models.Chat{ID: 77, Type: "private"}, Text: "do task"}})
	go func() { defer close(workerDone); runtime.processQueue(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		gotAnswer := false
		for _, sent := range sentTexts {
			if sent == "test reply" {
				gotAnswer = true
			}
		}
		mu.Unlock()
		if gotAnswer {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-workerDone
			t.Fatalf("Telegram reply was not sent, last request %s returned %d %q", httpClient.path, httpClient.status, httpClient.body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-workerDone
	mu.Lock()
	defer mu.Unlock()
	if len(sentTexts) < 2 || sentTexts[0] != "Working 0s · 0 steps" || sentTexts[len(sentTexts)-1] != "test reply" {
		t.Fatalf("sent messages = %#v", sentTexts)
	}
	if !strings.Contains(sentMarkups[0], cbStopJob) {
		t.Fatalf("progress message did not include Stop inline button: %#v", sentMarkups)
	}
	if deletedMessages != 1 {
		t.Fatalf("progress message deletion count = %d", deletedMessages)
	}
	messages, err := persistence.RecentMessages(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].Role != "user" || messages[0].Content != "do task" || messages[1].Role != "assistant" || messages[1].Content != "test reply" {
		t.Fatalf("transcript = %+v", messages)
	}
}

func TestProcessQueuePersistsProviderFailureAndOwnerCancellation(t *testing.T) {
	for _, test := range []struct {
		name       string
		cancelTurn bool
		wantStatus string
		wantAnswer string
	}{
		{name: "provider failure", wantStatus: "failed", wantAnswer: "Error: injected provider failure"},
		{name: "owner cancellation", cancelTurn: true, wantStatus: "cancelled", wantAnswer: "Task stopped by owner."},
	} {
		t.Run(test.name, func(t *testing.T) {
			providerStarted := make(chan struct{})
			fakeProvider := testProvider{turn: func(ctx context.Context, _ provider.TurnInput, _ provider.EventHandler) (provider.TurnResult, error) {
				close(providerStarted)
				if test.cancelTurn {
					<-ctx.Done()
					return provider.TurnResult{}, ctx.Err()
				}
				return provider.TurnResult{}, errors.New("injected provider failure")
			}}
			var mu sync.Mutex
			var sentFinal string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				method := filepath.Base(request.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				switch method {
				case "sendRichMessage":
					if err := request.ParseMultipartForm(1 << 20); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					text := readRichText(t, request)
					if strings.Contains(text, "injected provider failure") || strings.Contains(text, "Task stopped by owner.") {
						mu.Lock()
						sentFinal = text
						mu.Unlock()
						_, _ = w.Write([]byte(`{"ok":false,"description":"simulated Telegram delivery failure"}`))
						return
					}
					writeRichResponse(w, 1, 77)
				case "deleteMessage":
					_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
				case "sendChatAction":
					_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
				default:
					http.Error(w, "unexpected Telegram method", http.StatusNotFound)
				}
			}))
			defer api.Close()
			telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL), tg.WithWorkers(1))
			if err != nil {
				t.Fatal(err)
			}
			dataDir := t.TempDir()
			workspace := t.TempDir()
			if err := os.WriteFile(filepath.Join(dataDir, "MEMORY.md"), []byte("# memory"), 0o600); err != nil {
				t.Fatal(err)
			}
			persistence, err := store.Open(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = persistence.Close() })
			job, inserted, err := persistence.Enqueue(context.Background(), 91, 77, 3, "run this")
			if err != nil || !inserted {
				t.Fatalf("enqueue job = %+v, inserted=%v, err=%v", job, inserted, err)
			}
			runtime := &Runtime{
				config:  config.BotConfig{ID: "queue-test", Name: "Queue Test", Provider: "test", Workspace: workspace},
				dataDir: dataDir, serviceDataDir: dataDir, queue: make(chan store.Job, 1), provider: fakeProvider, store: persistence, telegram: telegram,
			}
			runtime.queue <- job
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { runtime.processQueue(ctx); close(done) }()
			select {
			case <-providerStarted:
			case <-time.After(3 * time.Second):
				cancel()
				<-done
				t.Fatal("provider turn did not start")
			}
			if test.cancelTurn {
				runtime.activeMu.Lock()
				stop := runtime.activeStop
				runtime.activeMu.Unlock()
				if stop == nil {
					cancel()
					<-done
					t.Fatal("active task did not expose its cancellation function")
				}
				stop()
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				undelivered, err := persistence.UndeliveredJobs(context.Background())
				if err != nil {
					cancel()
					<-done
					t.Fatal(err)
				}
				if len(undelivered) == 1 {
					if undelivered[0].Status != test.wantStatus || undelivered[0].Answer != test.wantAnswer {
						cancel()
						<-done
						t.Fatalf("persisted job = %+v, want status %q and answer %q", undelivered[0], test.wantStatus, test.wantAnswer)
					}
					break
				}
				if time.Now().After(deadline) {
					cancel()
					<-done
					mu.Lock()
					lastReply := sentFinal
					mu.Unlock()
					t.Fatalf("failed or cancelled job was not persisted for retry, last reply=%q", lastReply)
				}
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("queue worker did not stop after context cancellation")
			}
		})
	}
}

func readRichText(t *testing.T, request *http.Request) string {
	t.Helper()
	if method := filepath.Base(request.URL.Path); method != "sendRichMessage" && method != "editMessageText" {
		t.Errorf("unexpected rich message method %q", method)
	}
	if request.FormValue("text") != "" || request.FormValue("parse_mode") != "" {
		t.Error("unexpected legacy text or parse mode in rich message request")
	}
	var message models.InputRichMessage
	if err := json.Unmarshal([]byte(request.FormValue("rich_message")), &message); err != nil {
		t.Errorf("decode rich message: %v", err)
		return ""
	}
	if len(message.Blocks) == 1 && message.Blocks[0].InputRichBlockParagraph != nil {
		return message.Blocks[0].InputRichBlockParagraph.Text.PlainText
	}
	if message.Markdown == "" {
		t.Errorf("expected a literal paragraph or Markdown, got %+v", message)
	}
	return message.Markdown
}

func writeRichResponse(w http.ResponseWriter, messageID int, chatID int64) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"date":1,"chat":{"id":%d,"type":"private"},"rich_message":{"blocks":[]}}}`, messageID, chatID)
}

type commandCapture struct {
	mu          sync.Mutex
	texts       []string
	replyParams []string
}

func newCommandRuntime(t *testing.T) (*Runtime, *commandCapture) {
	t.Helper()
	dataDir := t.TempDir()
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "MEMORY.md"), []byte("# memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	capture := &commandCapture{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if strings.Contains(request.URL.Path, "/file/bot") {
			if strings.HasSuffix(request.URL.Path, "oversize.bin") {
				_, _ = io.Copy(w, strings.NewReader(strings.Repeat("x", 20<<20+1)))
			} else {
				_, _ = io.WriteString(w, "downloaded file")
			}
			return
		}
		method := filepath.Base(request.URL.Path)
		if method == "sendRichMessage" {
			_ = request.ParseMultipartForm(1 << 20)
			capture.mu.Lock()
			capture.texts = append(capture.texts, readRichText(t, request))
			capture.replyParams = append(capture.replyParams, request.FormValue("reply_parameters"))
			capture.mu.Unlock()
			writeRichResponse(w, 1, 42)
			return
		}
		if method == "deleteMessage" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":true}"))
			return
		}
		if method == "getFile" {
			_ = request.ParseMultipartForm(1 << 20)
			filePath := "download.md"
			if request.FormValue("file_id") == "oversize" {
				filePath = "oversize.bin"
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":{\"file_id\":\"file\",\"file_unique_id\":\"unique\",\"file_path\":\"" + filePath + "\"}}"))
			return
		}
		http.Error(w, "unexpected Telegram method", http.StatusNotFound)
	}))
	t.Cleanup(func() { api.Close(); persistence.Close() })
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{
		config:  config.BotConfig{ID: "command-test", Name: "Command Test", OwnerID: 42, Provider: "codex", Workspace: workspace},
		dataDir: dataDir, serviceDataDir: dataDir, queue: make(chan store.Job, 8), store: persistence, telegram: telegram,
	}
	return runtime, capture
}

func sendOwnerUpdate(runtime *Runtime, text string, id int64) {
	runtime.handleUpdate(context.Background(), runtime.telegram, &models.Update{ID: id, Message: &models.Message{
		ID: int(id), From: &models.User{ID: 42}, Chat: models.Chat{ID: 42, Type: "private"}, Text: text,
	}})
}

func TestHandleUpdateOwnerCommandsMemoryAndAccessControl(t *testing.T) {
	runtime, capture := newCommandRuntime(t)
	ctx := context.Background()
	runtime.handleUpdate(ctx, runtime.telegram, &models.Update{ID: 1, Message: &models.Message{ID: 1, From: &models.User{ID: 9}, Chat: models.Chat{ID: 42, Type: "private"}, Text: "/status"}})
	runtime.handleUpdate(ctx, runtime.telegram, &models.Update{ID: 2, Message: &models.Message{ID: 2, From: &models.User{ID: 42}, Chat: models.Chat{ID: -1, Type: "group"}, Text: "/status"}})
	sendOwnerUpdate(runtime, "/start", 3)
	sendOwnerUpdate(runtime, "/status", 4)
	sendOwnerUpdate(runtime, "/stop", 5)
	sendOwnerUpdate(runtime, "/provider unsupported", 6)
	sendOwnerUpdate(runtime, "/model custom-model", 7)
	var selectedModel string
	if found, err := runtime.store.GetState(ctx, "selected_model_codex", &selectedModel); err != nil || !found || selectedModel != "custom-model" {
		t.Fatalf("selected model = %q, %v, %v", selectedModel, found, err)
	}
	sendOwnerUpdate(runtime, "/model default", 8)
	if found, err := runtime.store.GetState(ctx, "selected_model_codex", &selectedModel); err != nil || found {
		t.Fatalf("default model state remains: %q, %v", selectedModel, found)
	}
	sendOwnerUpdate(runtime, "/memory", 9)
	sendOwnerUpdate(runtime, "/memory add durable\nfact", 10)
	data, err := os.ReadFile(filepath.Join(runtime.dataDir, "MEMORY.md"))
	if err != nil || !strings.Contains(string(data), "durable fact") || strings.Contains(string(data), "durable\nfact") {
		t.Fatalf("memory = %q, error = %v", data, err)
	}
	sendOwnerUpdate(runtime, "/memory add", 11)
	sendOwnerUpdate(runtime, "/clear", 12)
	runtime.handleCallbackQuery(ctx, &models.CallbackQuery{
		ID:      "cb-clear",
		From:    models.User{ID: 42},
		Data:    cbClearConfirm,
		Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 99, Chat: models.Chat{ID: 42, Type: "private"}}},
	})
	capture.mu.Lock()
	texts := append([]string(nil), capture.texts...)
	capture.mu.Unlock()
	for _, want := range []string{"Ready.", "Bot: Command Test", "No task is currently running.", "Unsupported provider.", "Model updated", "Using the provider's default model.", "Long-term memory file:", "Memory updated.", "Usage: /memory add", "Clear conversation transcript", "Conversation transcript"} {
		found := false
		for _, text := range texts {
			if strings.Contains(text, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("command reply missing %q in %#v", want, texts)
		}
	}
}

func TestHandleUpdateReceivesMediaAndRejectsUnsupportedOrOversizedFiles(t *testing.T) {
	runtime, capture := newCommandRuntime(t)
	ctx := context.Background()
	runtime.handleUpdate(ctx, runtime.telegram, &models.Update{ID: 20, Message: &models.Message{ID: 20, From: &models.User{ID: 42}, Chat: models.Chat{ID: 42, Type: "private"}, Audio: &models.Audio{FileID: "audio"}}})
	runtime.handleUpdate(ctx, runtime.telegram, &models.Update{ID: 21, Message: &models.Message{ID: 21, From: &models.User{ID: 42}, Chat: models.Chat{ID: 42, Type: "private"}, Document: &models.Document{FileID: "doc", FileName: "large.md", FileSize: 20<<20 + 1}}})
	photo := models.PhotoSize{FileID: "photo", FileSize: len("downloaded file")}
	if err := os.MkdirAll(filepath.Join(runtime.dataDir, "uploads"), 0o700); err != nil {
		t.Fatal(err)
	}
	cached := filepath.Join(runtime.dataDir, "uploads", "22-cached.md")
	if err := os.WriteFile(cached, []byte("cached"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := runtime.receiveFile(ctx, &models.Message{Document: &models.Document{FileID: "not-called", FileName: "cached.md", FileSize: 6}}, 22)
	if err != nil || path != cached {
		t.Fatalf("cached file = %q, %v", path, err)
	}
	path, err = runtime.receiveFile(ctx, &models.Message{Document: &models.Document{FileID: "doc", FileName: "download.md", FileSize: int64(len("downloaded file"))}}, 24)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "downloaded file" {
		t.Fatalf("downloaded file = %q, error = %v", data, err)
	}
	if _, err := runtime.receiveFile(ctx, &models.Message{Document: &models.Document{FileID: "oversize", FileName: "oversize.md", FileSize: 1}}, 25); err == nil {
		t.Fatal("accepted oversized downloaded file")
	}
	path, err = runtime.receiveFile(ctx, &models.Message{Photo: []models.PhotoSize{photo}}, 23)
	if err != nil || path == "" {
		t.Fatalf("photo download = %q, %v", path, err)
	}
	capture.mu.Lock()
	texts := append([]string(nil), capture.texts...)
	capture.mu.Unlock()
	for _, want := range []string{"not configured", "20 MiB input limit"} {
		found := false
		for _, text := range texts {
			if strings.Contains(text, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("media reply missing %q in %#v", want, texts)
		}
	}
}

func TestHandleUpdatePersistsCaptionedDocumentAndDeduplicatesUpdate(t *testing.T) {
	runtime, _ := newCommandRuntime(t)
	update := &models.Update{ID: 40, Message: &models.Message{
		ID: 40, From: &models.User{ID: 42}, Chat: models.Chat{ID: 42, Type: "private"}, Caption: "Review this document",
		Document: &models.Document{FileID: "doc", FileName: "spec.md", FileSize: int64(len("downloaded file"))},
	}}
	runtime.handleUpdate(context.Background(), runtime.telegram, update)
	job := <-runtime.queue
	wantPath := filepath.Join(runtime.dataDir, "uploads", "40-spec.md")
	if !strings.Contains(job.Text, "Review this document") || !strings.Contains(job.Text, wantPath) {
		t.Fatalf("captioned file job = %+v", job)
	}
	if data, err := os.ReadFile(wantPath); err != nil || string(data) != "downloaded file" {
		t.Fatalf("received document = %q, error = %v", data, err)
	}
	runtime.handleUpdate(context.Background(), runtime.telegram, update)
	if len(runtime.queue) != 0 {
		t.Fatalf("duplicate update queued %d additional jobs", len(runtime.queue))
	}
	unauthorized := *update
	unauthorized.ID = 41
	unauthorized.Message = &models.Message{ID: 41, From: &models.User{ID: 9}, Chat: models.Chat{ID: 9, Type: "private"}, Document: update.Message.Document}
	runtime.handleUpdate(context.Background(), runtime.telegram, &unauthorized)
	groupMessage := *update
	groupMessage.ID = 42
	groupMessage.Message = &models.Message{ID: 42, From: &models.User{ID: 42}, Chat: models.Chat{ID: -42, Type: "group"}, Document: update.Message.Document}
	runtime.handleUpdate(context.Background(), runtime.telegram, &groupMessage)
	if len(runtime.queue) != 0 {
		t.Fatalf("unauthorized or group file queued %d jobs", len(runtime.queue))
	}
	messages, err := runtime.store.RecentMessages(context.Background(), 10)
	if err != nil || len(messages) != 1 || !strings.Contains(messages[0].Content, wantPath) {
		t.Fatalf("persisted user messages = %+v, %v", messages, err)
	}
}

func TestReceiveFileReplacesIncompleteCachedDownloadAtomically(t *testing.T) {
	dataDir := t.TempDir()
	uploadDir := filepath.Join(dataDir, "uploads")
	if err := os.MkdirAll(uploadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const complete = "complete payload"
	stalePath := filepath.Join(uploadDir, "88-report.md")
	if err := os.WriteFile(stalePath, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	var getFileCalls, downloadCalls int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case filepath.Base(request.URL.Path) == "getFile":
			getFileCalls++
			_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"file","file_unique_id":"unique","file_path":"report.md"}}`))
		case strings.Contains(request.URL.Path, "/file/bot"):
			downloadCalls++
			_, _ = io.WriteString(w, complete)
		default:
			http.Error(w, "unexpected Telegram method", http.StatusNotFound)
		}
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{dataDir: dataDir, telegram: telegram}
	message := &models.Message{Document: &models.Document{FileID: "file", FileName: "report.md", FileSize: int64(len(complete))}}
	path, err := runtime.receiveFile(context.Background(), message, 88)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != complete {
		t.Fatalf("retried upload = %q, %v", data, err)
	}
	if getFileCalls != 1 || downloadCalls != 1 {
		t.Fatalf("first receive calls getFile=%d download=%d", getFileCalls, downloadCalls)
	}
	if _, err := runtime.receiveFile(context.Background(), message, 88); err != nil {
		t.Fatalf("reuse verified upload: %v", err)
	}
	if getFileCalls != 1 || downloadCalls != 1 {
		t.Fatalf("verified upload was downloaded again: getFile=%d download=%d", getFileCalls, downloadCalls)
	}
	wrongSize := &models.Message{Document: &models.Document{FileID: "file", FileName: "wrong-size.md", FileSize: int64(len(complete) + 1)}}
	if _, err := runtime.receiveFile(context.Background(), wrongSize, 90); err == nil || !strings.Contains(err.Error(), "file size mismatch") {
		t.Fatalf("mismatched Telegram size error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(uploadDir, "90-wrong-size.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mismatched file was published, stat error = %v", err)
	}
}

func TestReceiveFileRemovesPartialDownloadOnTransportFailure(t *testing.T) {
	dataDir := t.TempDir()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) == "getFile" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"file","file_unique_id":"unique","file_path":"partial.md"}}`))
			return
		}
		if strings.Contains(request.URL.Path, "/file/bot") {
			w.Header().Set("Content-Length", "20")
			_, _ = io.WriteString(w, "truncated")
			return
		}
		http.Error(w, "unexpected Telegram method", http.StatusNotFound)
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{dataDir: dataDir, telegram: telegram}
	message := &models.Message{Document: &models.Document{FileID: "file", FileName: "partial.md", FileSize: 20}}
	if _, err := runtime.receiveFile(context.Background(), message, 89); err == nil {
		t.Fatal("accepted a truncated Telegram download")
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "uploads"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("partial upload artifacts remain: %#v", entries)
	}
}

func TestReceiveFileReportsTelegramLookupAndDownloadFailures(t *testing.T) {
	for _, test := range []struct {
		name        string
		lookupFails bool
		want        string
	}{
		{name: "Telegram rejected getFile", lookupFails: true, want: "request Telegram file"},
		{name: "download returned HTTP error", want: "HTTP 503"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dataDir := t.TempDir()
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if filepath.Base(request.URL.Path) == "getFile" {
					w.Header().Set("Content-Type", "application/json")
					if test.lookupFails {
						_, _ = w.Write([]byte(`{"ok":false,"description":"file unavailable"}`))
					} else {
						_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"file","file_unique_id":"unique","file_path":"report.md"}}`))
					}
					return
				}
				if strings.Contains(request.URL.Path, "/file/bot") {
					http.Error(w, "temporary Telegram failure", http.StatusServiceUnavailable)
					return
				}
				http.Error(w, "unexpected Telegram method", http.StatusNotFound)
			}))
			defer api.Close()
			telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
			if err != nil {
				t.Fatal(err)
			}
			runtime := &Runtime{dataDir: dataDir, telegram: telegram}
			message := &models.Message{Document: &models.Document{FileID: "file", FileName: "report.md", FileSize: 5}}
			if _, err := runtime.receiveFile(context.Background(), message, 91); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("receive error = %v, want %q", err, test.want)
			}
			entries, err := os.ReadDir(filepath.Join(dataDir, "uploads"))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("failed receive left upload artifacts: %#v", entries)
			}
		})
	}
}

func TestReceiveFileRejectsSymlinkedUploadDestination(t *testing.T) {
	dataDir := t.TempDir()
	uploadDir := filepath.Join(dataDir, "uploads")
	if err := os.MkdirAll(uploadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	privateFile := filepath.Join(t.TempDir(), "private.md")
	if err := os.WriteFile(privateFile, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(uploadDir, "92-report.md")
	if err := os.Symlink(privateFile, link); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{dataDir: dataDir}
	message := &models.Message{Document: &models.Document{FileID: "file", FileName: "report.md", FileSize: int64(len("private"))}}
	if _, err := runtime.receiveFile(context.Background(), message, 92); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("symlink destination error = %v", err)
	}
	if data, err := os.ReadFile(privateFile); err != nil || string(data) != "private" {
		t.Fatalf("symlink target changed to %q, error = %v", data, err)
	}
}

func TestSendWorkspaceFileUploadsOnlyResolvedWorkspaceFile(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "report.md")
	if err := os.WriteFile(path, []byte("private report"), 0o600); err != nil {
		t.Fatal(err)
	}
	var uploaded string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "sendDocument" {
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		file, _, err := request.FormFile("document")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data, readErr := io.ReadAll(file)
		_ = file.Close()
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusBadRequest)
			return
		}
		uploaded = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"ok\":true,\"result\":{\"message_id\":1,\"date\":1,\"chat\":{\"id\":42,\"type\":\"private\"},\"document\":{\"file_id\":\"id\",\"file_unique_id\":\"unique\"}}}"))
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}, telegram: telegram}
	if err := runtime.sendWorkspaceFile(context.Background(), 42, "report.md"); err != nil {
		t.Fatal(err)
	}
	if uploaded != "private report" {
		t.Fatalf("uploaded content = %q", uploaded)
	}
	if err := runtime.sendWorkspaceFile(context.Background(), 42, "missing.md"); err == nil {
		t.Fatal("sent missing workspace file")
	}
	directory := filepath.Join(workspace, "directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := runtime.sendWorkspaceFile(context.Background(), 42, "directory"); err == nil {
		t.Fatal("sent workspace directory")
	}
}

func TestRuntimeRunRecoversInterruptedJobAndStopsTelegramPolling(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "tgbot-run-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	persistence, err := store.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	job, _, err := persistence.Enqueue(context.Background(), 501, 42, 10, "unfinished")
	if err != nil {
		t.Fatal(err)
	}
	if started, err := persistence.StartJob(context.Background(), job.ID); err != nil || !started {
		t.Fatalf("start job = %v, %v", started, err)
	}
	if err := persistence.SetProgressMessage(context.Background(), job.ID, 77); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var methods []string
	polling := make(chan struct{}, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		method := filepath.Base(request.URL.Path)
		mu.Lock()
		methods = append(methods, method)
		mu.Unlock()
		if method == "getUpdates" {
			select {
			case polling <- struct{}{}:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if method == "deleteMessage" {
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":true}"))
			return
		}
		if method == "sendRichMessage" {
			writeRichResponse(w, 1, 42)
			return
		}
		if method == "getUpdates" {
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":[]}"))
			return
		}
		http.Error(w, "unexpected method", http.StatusNotFound)
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL), tg.WithWorkers(1))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{ID: "run-test", Name: "Run Test"}, dataDir: filepath.Join(root, "data", "bots", "run-test"), store: persistence, telegram: telegram, provider: testProvider{}, queue: make(chan store.Job, 2)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { runtime.Run(ctx); close(done) }()
	select {
	case <-polling:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatal("Telegram polling did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Runtime.Run did not stop after cancellation")
	}
	mu.Lock()
	gotMethods := append([]string(nil), methods...)
	mu.Unlock()
	for _, expected := range []string{"deleteMessage", "sendRichMessage", "getUpdates"} {
		found := false
		for _, method := range gotMethods {
			if method == expected {
				found = true
			}
		}
		if !found {
			t.Errorf("Run did not invoke %s, got %v", expected, gotMethods)
		}
	}
}

func TestRefreshProgressEditsTelegramMessageAndStops(t *testing.T) {
	edited := make(chan string, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "editMessageText" {
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case edited <- readRichText(t, request):
		default:
		}
		writeRichResponse(w, 9, 42)
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram, progressInterval: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	done := make(chan struct{})
	go runtime.refreshProgress(ctx, 1, 42, 9, &turnProgress{startedAt: time.Now()}, stop, done)
	var message string
	select {
	case message = <-edited:
	case <-time.After(time.Second):
		close(stop)
		<-done
		t.Fatal("progress message was not edited")
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("progress refresher did not stop")
	}
	if !strings.HasPrefix(message, "Working ") {
		t.Fatalf("edited progress = %q", message)
	}
}

func TestRefreshProgressCoalescesActivitiesAndSkipsUnchangedContent(t *testing.T) {
	var edits atomic.Int64
	var latest atomic.Value
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "editMessageText" {
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		latest.Store(readRichText(t, request))
		edits.Add(1)
		writeRichResponse(w, 9, 42)
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram, progressInterval: 20 * time.Millisecond, globalRateInterval: time.Millisecond}
	progress := &turnProgress{startedAt: time.Now()}
	progress.observe(provider.Event{Kind: "tool", Tool: "read_file"})
	progress.observe(provider.Event{Kind: "tool", Tool: "grep"})
	progress.observe(provider.Event{Kind: "tool", Tool: "write_file"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop, done := make(chan struct{}), make(chan struct{})
	go runtime.refreshProgress(ctx, 1, 42, 9, progress, stop, done)
	deadline := time.After(time.Second)
	for edits.Load() == 0 {
		select {
		case <-deadline:
			close(stop)
			<-done
			t.Fatal("progress edit did not arrive")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	if got := latest.Load().(string); !strings.Contains(got, "Updating files") {
		t.Fatalf("coalesced progress did not retain latest activity: %q", got)
	}
	time.Sleep(30 * time.Millisecond)
	close(stop)
	<-done
	if got := edits.Load(); got != 1 {
		t.Fatalf("unchanged coalesced progress sent %d edits, want 1", got)
	}
}
