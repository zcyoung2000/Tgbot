package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/store"
)

type fakeRuntime struct {
	id       int64
	started  chan struct{}
	stopped  chan struct{}
	once     sync.Once
	stopOnce sync.Once
}

func (r *fakeRuntime) Run(ctx context.Context) {
	r.once.Do(func() { close(r.started) })
	<-ctx.Done()
	r.stopOnce.Do(func() { close(r.stopped) })
}
func (r *fakeRuntime) Close()            { r.stopOnce.Do(func() { close(r.stopped) }) }
func (r *fakeRuntime) TelegramID() int64 { return r.id }

func TestControlSocketListsIsolatedBotFailure(t *testing.T) {
	// Keep both the isolated HOME and the socket below Darwin's path limit.
	root, err := os.MkdirTemp("/tmp", "tgbot-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("TGBOT_PROFILE_DIR", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := config.Config{
		DataDir: filepath.Join(root, "data"),
		WebApp:  config.WebAppConfig{Listen: "127.0.0.1:0"},
	}
	configPath := filepath.Join(root, "bots.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	v, err := credentials.Open(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Save("account-owner", 7); err != nil {
		t.Fatal(err)
	}
	// Simulate a confirmed creation awaiting its first token fetch.
	project := config.Project{Profile: config.BotConfig{ID: "dev", Name: "Dev", TelegramID: 9, OwnerID: 7, Provider: "codex", Workspace: filepath.Join(root, "workspace")}, Username: "dev_bot", ManagerID: 8}
	if err := config.SaveProjects(v, []config.Project{project}); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := New(ctx, configPath, cfg)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx, cfg) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(manager.socketPath); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("supervisor stopped before creating socket: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("control socket did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	result, err := Control(cfg.DataDir, "list", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if len(result.Bots) != 1 || result.Bots[0].ID != "dev" || result.Bots[0].State != "failed" {
		cancel()
		t.Fatalf("unexpected bot status: %+v", result.Bots)
	}
	project.Profile.Name = "Updated Dev"
	if err := config.SaveProjects(v, []config.Project{project}); err != nil {
		t.Fatal(err)
	}
	result, err = Control(cfg.DataDir, "reload", "")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if len(result.Bots) != 1 || result.Bots[0].Name != "Updated Dev" {
		cancel()
		t.Fatalf("reload did not apply profile: %+v", result.Bots)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSupervisorPureControlBranchesAndSocketPathFallback(t *testing.T) {
	short, err := controlSocketPath("/tmp/tgbot-data")
	if err != nil || short != "/tmp/tgbot-data/tgbot.sock" {
		t.Fatalf("short socket path = %q, %v", short, err)
	}
	longData := filepath.Join("/tmp", strings.Repeat("long/", 20)+"data")
	long, err := controlSocketPath(longData)
	cache, cacheErr := os.UserCacheDir()
	if err != nil || cacheErr != nil || len(long) >= 90 || filepath.Dir(long) != filepath.Join(cache, "tgbot", "control") {
		t.Fatalf("long socket path = %q, %v, cache=%v", long, err, cacheErr)
	}
	manager := &Manager{ctx: context.Background(), bots: map[string]*managedBot{
		"z": {config: config.BotConfig{ID: "z", Name: "Z"}, state: "failed", errText: "failed"},
		"a": {config: config.BotConfig{ID: "a", Name: "A"}, state: "stopped"},
	}}
	statuses := manager.statuses()
	if len(statuses) != 2 || statuses[0].ID != "a" || statuses[1].ID != "z" {
		t.Fatalf("statuses = %#v", statuses)
	}
	for _, command := range []string{"stop", "restart"} {
		if result := manager.handle(request{Command: command, BotID: "missing"}); result.OK || result.Message == "" {
			t.Errorf("unknown %s result = %#v", command, result)
		}
	}
	if result := manager.handle(request{Command: "stop", BotID: "z"}); !result.OK || result.Message != "bot stopped" {
		t.Fatalf("stop failed bot = %#v", result)
	}
	if result := manager.handle(request{Command: "unknown"}); result.OK || result.Message == "" {
		t.Fatalf("unknown command result = %#v", result)
	}
	if result := manager.handle(request{Command: "list"}); !result.OK || len(result.Bots) != 2 {
		t.Fatalf("list result = %#v", result)
	}
}

func TestSupervisorHandleConnectionRejectsInvalidJSONAndControlReportsConnectionError(t *testing.T) {
	manager := &Manager{bots: map[string]*managedBot{}}
	left, right := net.Pipe()
	done := make(chan struct{})
	go func() { manager.handleConnection(left); close(done) }()
	_, _ = right.Write([]byte("not-json\n"))
	var result response
	if err := json.NewDecoder(right).Decode(&result); err != nil || result.Message != "invalid request" {
		t.Fatalf("invalid request response = %#v, %v", result, err)
	}
	_ = right.Close()
	<-done
	if _, err := Control(t.TempDir(), "list", ""); err == nil {
		t.Fatal("Control connected without a supervisor")
	}
}

func TestListenRejectsOccupiedPathAndRecoversStaleSocket(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "tgbot-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	socketPath := filepath.Join(root, "tgbot.sock")
	manager := &Manager{socketPath: socketPath, bots: map[string]*managedBot{}}
	if err := os.WriteFile(socketPath, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.listen(); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("occupied control path error = %v", err)
	}
	if err := os.Remove(socketPath); err != nil {
		t.Fatal(err)
	}

	stale, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	listener, err := manager.listen()
	if err != nil {
		t.Fatalf("listen did not replace stale socket: %v", err)
	}
	defer listener.Close()
	info, err := os.Stat(socketPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("control socket mode = %v, %v", info, err)
	}
	if _, err := (&Manager{socketPath: socketPath}).listen(); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("live control socket error = %v", err)
	}
}

func TestNewAndListenReturnFilesystemSetupErrors(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "data-file")
	if err := os.WriteFile(blocked, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), filepath.Join(root, "bots.json"), config.Config{DataDir: filepath.Join(blocked, "data")}); err == nil {
		t.Fatal("New created data beneath a regular file")
	}
	manager := &Manager{socketPath: filepath.Join(blocked, "nested", "tgbot.sock")}
	if _, err := manager.listen(); err == nil {
		t.Fatal("listen succeeded when the socket parent was blocked")
	}
}

func TestStopWaitsForRunningBotAndRestartReportsStartFailure(t *testing.T) {
	cancelled := false
	done := make(chan struct{})
	close(done)
	manager := &Manager{ctx: context.Background(), bots: map[string]*managedBot{
		"running": {config: config.BotConfig{ID: "running"}, state: "running", done: done, cancel: func() { cancelled = true }},
		"invalid": {config: config.BotConfig{ID: "invalid"}, state: "failed", errText: "prior failure"},
	}}
	if err := manager.stop("running"); err != nil {
		t.Fatal(err)
	}
	if !cancelled || manager.bots["running"].state != "stopped" || manager.bots["running"].done != nil {
		t.Fatalf("running bot stop state = %#v, cancel called %v", manager.bots["running"], cancelled)
	}
	if err := manager.stop("missing"); err == nil {
		t.Fatal("stopped unknown Bot")
	}
	if err := manager.restart("invalid"); err == nil || !strings.Contains(err.Error(), "registered Telegram ID is required") {
		t.Fatalf("restart failure = %v", err)
	}
	if got := manager.bots["invalid"].state; got != "failed" {
		t.Fatalf("invalid Bot state after restart = %q", got)
	}
}

func TestReloadReportsConfigErrorsAndRemovesMissingStoppedBot(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "bots.json")
	manager := &Manager{ctx: context.Background(), configPath: configPath, dataDir: filepath.Join(root, "data"), bots: map[string]*managedBot{
		"removed": {config: config.BotConfig{ID: "removed"}, state: "stopped"},
	}}
	if err := manager.reload(); err == nil {
		t.Fatal("reload accepted a missing configuration file")
	}
	writeConfig := func(dataDir string, bots []config.BotConfig) {
		t.Helper()
		data, err := json.Marshal(config.Config{DataDir: dataDir, Bots: bots})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(filepath.Join(root, "different-data"), nil)
	if err := manager.reload(); err == nil || !strings.Contains(err.Error(), "full service restart") {
		t.Fatalf("changed data directory error = %v", err)
	}
	writeConfig(manager.dataDir, nil)
	if err := manager.reload(); err != nil {
		t.Fatal(err)
	}
	if _, exists := manager.bots["removed"]; exists {
		t.Fatal("reload kept a Bot removed from configuration")
	}
}

func TestStartRejectsDuplicateIdentityAndRedactsRuntimeErrors(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	profiles := []config.Project{
		{Profile: config.BotConfig{ID: "first", Name: "First", TelegramID: 777, OwnerID: 9, Provider: "codex", Workspace: filepath.Join(root, "first-workspace")}, Username: "first_bot", ManagerID: 999, Token: "111:first-token"},
		{Profile: config.BotConfig{ID: "second", Name: "Second", TelegramID: 888, OwnerID: 9, Provider: "codex", Workspace: filepath.Join(root, "second-workspace")}, Username: "second_bot", ManagerID: 999, Token: "222:second-token"},
		{Profile: config.BotConfig{ID: "broken", Name: "Broken", TelegramID: 333, OwnerID: 9, Provider: "codex", Workspace: filepath.Join(root, "broken-workspace")}, Username: "broken_bot", ManagerID: 999, Token: "333:secret-token"},
	}
	bots := saveAndLoadTestBots(t, root, profiles...)
	created := make(chan *fakeRuntime, 4)
	manager := &Manager{ctx: context.Background(), dataDir: filepath.Join(root, "data"), bots: map[string]*managedBot{}, newRuntime: func(cfg config.BotConfig, _, _ string) (botRuntime, error) {
		runtime := &fakeRuntime{id: 777, started: make(chan struct{}), stopped: make(chan struct{})}
		created <- runtime
		if cfg.ID == "broken" {
			return nil, errors.New("startup failed for " + cfg.Token())
		}
		return runtime, nil
	}}
	manager.start(bots[0])
	runtime := <-created
	select {
	case <-runtime.started:
	case <-time.After(time.Second):
		t.Fatal("fake Bot runtime did not start")
	}
	manager.start(bots[1])
	duplicate := <-created
	select {
	case <-duplicate.stopped:
	case <-time.After(time.Second):
		t.Fatal("duplicate Telegram identity runtime was not closed")
	}
	if got := manager.bots["second"].state; got != "failed" || !strings.Contains(manager.bots["second"].errText, "already assigned") {
		t.Fatalf("duplicate identity status = %#v", manager.bots["second"])
	}
	manager.start(bots[2])
	if got := manager.bots["broken"].errText; strings.Contains(got, "secret-token") || !strings.Contains(got, "[redacted]") {
		t.Fatalf("runtime failure leaked token: %q", got)
	}
	if err := manager.stop("first"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runtime.stopped:
	case <-time.After(time.Second):
		t.Fatal("stopped Bot runtime did not exit")
	}
	manager.stopAll()
}

func TestStartRejectsDuplicateTokenAndRestartCanStartStoppedBot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	profiles := []config.Project{
		{Profile: config.BotConfig{ID: "first", Name: "First", TelegramID: 101, OwnerID: 9, Provider: "codex", Workspace: filepath.Join(root, "first-workspace")}, Username: "first_bot", ManagerID: 999, Token: "111:same-token"},
		{Profile: config.BotConfig{ID: "second", Name: "Second", TelegramID: 202, OwnerID: 9, Provider: "codex", Workspace: filepath.Join(root, "second-workspace")}, Username: "second_bot", ManagerID: 999, Token: "111:same-token"},
	}
	bots := saveAndLoadTestBots(t, root, profiles...)
	created := make(chan *fakeRuntime, 4)
	manager := &Manager{ctx: context.Background(), dataDir: filepath.Join(root, "data"), bots: map[string]*managedBot{}, newRuntime: func(cfg config.BotConfig, _, _ string) (botRuntime, error) {
		runtime := &fakeRuntime{id: cfg.TelegramID, started: make(chan struct{}), stopped: make(chan struct{})}
		created <- runtime
		return runtime, nil
	}}
	manager.start(bots[0])
	runtime := <-created
	select {
	case <-runtime.started:
	case <-time.After(time.Second):
		t.Fatal("first Bot did not start")
	}
	manager.start(bots[1])
	if got := manager.bots["second"].state; got != "failed" || !strings.Contains(manager.bots["second"].errText, "already assigned") {
		t.Fatalf("duplicate token state = %#v", manager.bots["second"])
	}
	if err := manager.restart("first"); err != nil {
		t.Fatal(err)
	}
	newRuntime := <-created
	select {
	case <-newRuntime.started:
	case <-time.After(time.Second):
		t.Fatal("restarted Bot did not start")
	}
	manager.stopAll()
}

func TestReloadAppliesChangedProviderDefaultsAndStartsAddedBot(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "tgbot-reload-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "bots.json")
	data, err := json.Marshal(config.Config{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	vault, err := credentials.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(9)); err != nil {
		t.Fatal(err)
	}
	first := config.Project{Profile: config.BotConfig{ID: "first", Name: "First", TelegramID: 101, OwnerID: 9, Provider: "pi", Model: "old-model", Workspace: filepath.Join(root, "first-workspace")}, Username: "first_bot", ManagerID: 999, Token: "111:first-token"}
	if err := config.SaveProjects(vault, []config.Project{first}); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(configPath)
	if err != nil || len(loaded.Bots) != 1 {
		t.Fatalf("initial runtime config = %#v, %v", loaded, err)
	}
	botData := first.Profile.DataPath(dataDir)
	persistence, err := store.Open(botData)
	if err != nil {
		t.Fatal(err)
	}
	if err := persistence.SetState(context.Background(), "selected_provider", "codex"); err != nil {
		t.Fatal(err)
	}
	if err := persistence.SetState(context.Background(), "provider_cursor_pi", "old-session"); err != nil {
		t.Fatal(err)
	}
	if err := persistence.Close(); err != nil {
		t.Fatal(err)
	}
	sessions := filepath.Join(botData, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessions, "pi.jsonl"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	started := make(chan *fakeRuntime, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	manager, err := New(ctx, configPath, loaded)
	if err != nil {
		t.Fatal(err)
	}
	manager.newRuntime = func(cfg config.BotConfig, _, _ string) (botRuntime, error) {
		runtime := &fakeRuntime{id: cfg.TelegramID, started: make(chan struct{}), stopped: make(chan struct{})}
		started <- runtime
		return runtime, nil
	}
	manager.bots["first"] = &managedBot{config: loaded.Bots[0], state: "stopped"}

	first.Profile.Provider, first.Profile.Model = "codex", "new-model"
	second := config.Project{Profile: config.BotConfig{ID: "second", Name: "Second", TelegramID: 202, OwnerID: 9, Provider: "claude", Workspace: filepath.Join(root, "second-workspace")}, Username: "second_bot", ManagerID: 999, Token: "222:second-token"}
	if err := config.SaveProjects(vault, []config.Project{first, second}); err != nil {
		t.Fatal(err)
	}
	if err := manager.reload(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		runtime := <-started
		select {
		case <-runtime.started:
		case <-time.After(time.Second):
			t.Fatal("reloaded Bot did not start")
		}
	}
	var selected, cursor string
	persistence, err = store.Open(botData)
	if err != nil {
		t.Fatal(err)
	}
	selectedFound, selectedErr := persistence.GetState(context.Background(), "selected_provider", &selected)
	cursorFound, cursorErr := persistence.GetState(context.Background(), "provider_cursor_pi", &cursor)
	if err := persistence.Close(); err != nil {
		t.Fatal(err)
	}
	if selectedErr != nil || cursorErr != nil || selectedFound || cursorFound {
		t.Fatalf("provider state survived changed defaults: selected=%q/%v cursor=%q/%v errors=%v/%v", selected, selectedFound, cursor, cursorFound, selectedErr, cursorErr)
	}
	if _, err := os.Stat(sessions); !os.IsNotExist(err) {
		t.Fatalf("provider sessions survived reload: %v", err)
	}
	manager.stopAll()
}

func TestSupervisorWebAppDefaultEnabledAndOptOut(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "tgbot-wa-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("TGBOT_PROFILE_DIR", "")

	startManager := func(wa config.WebAppConfig, subdir string) (*Manager, context.CancelFunc, <-chan error) {
		t.Helper()
		dir := filepath.Join(root, subdir)
		cfg := config.Config{DataDir: filepath.Join(dir, "data"), WebApp: wa}
		cfgPath := filepath.Join(dir, "bots.json")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		m, err := New(ctx, cfgPath, cfg)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- m.Run(ctx, cfg) }()
		deadline := time.Now().Add(2 * time.Second)
		for {
			if _, err := os.Stat(m.socketPath); err == nil {
				break
			}
			select {
			case runErr := <-done:
				t.Fatalf("supervisor stopped early: %v", runErr)
			default:
			}
			if time.Now().After(deadline) {
				cancel()
				t.Fatal("control socket did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		return m, cancel, done
	}

	// Enabled by default without publicUrl.
	m, cancel, done := startManager(config.WebAppConfig{Listen: "127.0.0.1:0"}, "enabled")
	addr := m.WebAppAddr()
	if addr == "" {
		cancel()
		t.Fatal("expected WebApp server to listen by default without publicUrl")
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/")
	if err != nil {
		cancel()
		t.Fatalf("GET http://%s/: %v", addr, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		cancel()
		t.Fatalf("unexpected WebApp response: status=%d content-type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("enabled supervisor shutdown: %v", err)
	}
	if m.WebAppAddr() != "" {
		t.Fatalf("expected WebAppAddr to clear after shutdown, got %q", m.WebAppAddr())
	}

	// Explicit opt-out via enabled: false.
	falseVal := false
	mOff, cancelOff, doneOff := startManager(config.WebAppConfig{Enabled: &falseVal}, "disabled")
	if got := mOff.WebAppAddr(); got != "" {
		cancelOff()
		t.Fatalf("expected no WebApp listener when disabled, got %q", got)
	}
	cancelOff()
	if err := <-doneOff; err != nil {
		t.Fatalf("disabled supervisor shutdown: %v", err)
	}
}

func saveAndLoadTestBots(t *testing.T, root string, projects ...config.Project) []config.BotConfig {
	t.Helper()
	dataDir := filepath.Join(root, "data")
	vault, err := credentials.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(9)); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveProjects(vault, projects); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "bots.json")
	data, err := json.Marshal(config.Config{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Bots
}
