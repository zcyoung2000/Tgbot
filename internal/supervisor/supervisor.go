package supervisor

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tgbot/internal/bot"
	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/store"
	"tgbot/internal/webapp"
)

type Status struct{ ID, Name, State, Error string }
type request struct{ Command, BotID string }
type response struct {
	OK      bool
	Message string
	Bots    []Status
}
type managedBot struct {
	config         config.BotConfig
	runtime        botRuntime
	cancel         context.CancelFunc
	done           chan struct{}
	state, errText string
}

type botRuntime interface {
	Run(context.Context)
	Close()
	TelegramID() int64
}

type runtimeFactory func(config.BotConfig, string, string) (botRuntime, error)

type Manager struct {
	ctx                             context.Context
	configPath, dataDir, socketPath string
	webAppCfg                       config.WebAppConfig
	loopGuardCfg                    config.LoopGuardConfig
	usageCapsCfg                    config.UsageCapsConfig
	webAppAddr                      string
	newRuntime                      runtimeFactory
	mu                              sync.Mutex
	operationMu                     sync.Mutex
	connections                     sync.WaitGroup
	bots                            map[string]*managedBot
	wg                              sync.WaitGroup
}

func New(ctx context.Context, configPath string, cfg config.Config) (*Manager, error) {
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	socketPath, err := controlSocketPath(dataDir)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		ctx:        ctx,
		configPath: configPath,
		dataDir:    dataDir,
		socketPath: socketPath,
		webAppCfg:    cfg.WebApp,
		loopGuardCfg: cfg.LoopGuard,
		usageCapsCfg: cfg.UsageCaps,
		bots:         make(map[string]*managedBot),
	}
	m.newRuntime = func(bcfg config.BotConfig, dataDir, configPath string) (botRuntime, error) {
		m.mu.Lock()
		wa := m.webAppCfg
		lg := m.loopGuardCfg
		uc := m.usageCapsCfg
		m.mu.Unlock()
		opts := []bot.RuntimeOption{
			bot.WithLoopGuard(lg),
			bot.WithUsageCaps(uc),
		}
		if wa.HasPublicURL() {
			opts = append(opts, bot.WithWebApp(wa.BotURL(bcfg.ID), wa.MenuButton))
		}
		return bot.NewRuntime(bcfg, dataDir, configPath, opts...)
	}
	return m, nil
}

func controlSocketPath(dataDir string) (string, error) {
	localPath := filepath.Join(dataDir, "tgbot.sock")
	if len(localPath) < 90 {
		return localPath, nil
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	directory := filepath.Join(cacheDir, "tgbot", "control")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(dataDir))
	return filepath.Join(directory, hex.EncodeToString(digest[:12])+".sock"), nil
}

func (m *Manager) Run(ctx context.Context, cfg config.Config) error {
	listener, err := m.listen()
	if err != nil {
		return err
	}
	defer func() {
		_ = listener.Close()
		m.connections.Wait()
		_ = os.Remove(m.socketPath)
		m.stopAll()
	}()
	for _, item := range cfg.Bots {
		m.start(item)
	}
	var httpServer *http.Server
	var httpDone chan struct{}
	if cfg.WebApp.ServerEnabled() {
		addr := cfg.WebApp.ListenAddr()
		host, _, _ := net.SplitHostPort(addr)
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			slog.Warn("WebApp dashboard listening on non-loopback address; prefer 127.0.0.1 behind an HTTPS proxy", "addr", addr)
		}
		webListener, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen webapp %s: %w", addr, err)
		}
		boundAddr := webListener.Addr().String()
		m.mu.Lock()
		m.webAppAddr = boundAddr
		m.mu.Unlock()
		httpServer = &http.Server{
			Handler:           webapp.NewServer(m).Handler(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			IdleTimeout:       120 * time.Second,
			// WriteTimeout intentionally 0 so SSE streams stay open.
		}
		httpDone = make(chan struct{})
		logArgs := []any{"listen", boundAddr}
		if pub := strings.TrimSpace(cfg.WebApp.PublicURL); pub != "" {
			logArgs = append(logArgs, "publicUrl", pub)
		}
		slog.Info("WebApp dashboard started", logArgs...)
		go func() {
			defer close(httpDone)
			defer func() {
				m.mu.Lock()
				m.webAppAddr = ""
				m.mu.Unlock()
			}()
			if serveErr := httpServer.Serve(webListener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				slog.Error("WebApp server error", "error", serveErr)
			}
		}()
	}
	go func() {
		<-ctx.Done()
		_ = listener.Close()
		if httpServer != nil {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = httpServer.Shutdown(shutdownCtx)
			cancel()
		}
	}()
	if httpDone != nil {
		defer func() { <-httpDone }()
	}
	for {
		connection, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		m.connections.Add(1)
		go func() {
			defer m.connections.Done()
			m.handleConnection(connection)
		}()
	}
}

func (m *Manager) listen() (net.Listener, error) {
	if existing, err := os.Lstat(m.socketPath); err == nil {
		if existing.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("control path exists and is not a socket: %s", m.socketPath)
		}
		if connection, dialErr := net.DialTimeout("unix", m.socketPath, 200*time.Millisecond); dialErr == nil {
			_ = connection.Close()
			return nil, errors.New("Tgbot is already running for this data directory")
		}
		if err := os.Remove(m.socketPath); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	listener, err := net.Listen("unix", m.socketPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(m.socketPath, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

func (m *Manager) handleConnection(connection net.Conn) {
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(2 * time.Minute))
	var input request
	if err := json.NewDecoder(bufio.NewReader(io.LimitReader(connection, 64*1024))).Decode(&input); err != nil {
		_ = json.NewEncoder(connection).Encode(response{Message: "invalid request"})
		return
	}
	_ = json.NewEncoder(connection).Encode(m.handle(input))
}

func (m *Manager) handle(input request) response {
	switch input.Command {
	case "list", "status":
		return response{OK: true, Bots: m.statuses()}
	}
	m.operationMu.Lock()
	defer m.operationMu.Unlock()
	switch input.Command {
	case "stop":
		if err := m.stop(input.BotID); err != nil {
			return response{Message: err.Error()}
		}
		return response{OK: true, Message: "bot stopped"}
	case "restart":
		if err := m.restart(input.BotID); err != nil {
			return response{Message: err.Error()}
		}
		return response{OK: true, Message: "bot restarted"}
	case "reload":
		if err := m.reload(); err != nil {
			return response{Message: err.Error()}
		}
		return response{OK: true, Message: "configuration reloaded", Bots: m.statuses()}
	case "wake-schedule":
		m.mu.Lock()
		entry := m.bots[input.BotID]
		var rt botRuntime
		if entry != nil && entry.state == "running" {
			rt = entry.runtime
		}
		m.mu.Unlock()
		if rt == nil {
			return response{Message: fmt.Sprintf("bot %q is not running", input.BotID)}
		}
		if waker, ok := rt.(interface{ WakeScheduler() }); ok {
			waker.WakeScheduler()
		}
		return response{OK: true, Message: "scheduler awakened"}
	default:
		return response{Message: "commands: list, status, stop, restart, reload, wake-schedule"}
	}
}

func (m *Manager) start(cfg config.BotConfig) {
	if err := cfg.Validate(); err != nil {
		m.setFailure(cfg, err)
		return
	}
	m.mu.Lock()
	for id, other := range m.bots {
		if id != cfg.ID && other.state == "running" && other.config.Token() == cfg.Token() {
			m.mu.Unlock()
			m.setFailure(cfg, fmt.Errorf("Telegram token is already assigned to bot %s", id))
			return
		}
	}
	m.mu.Unlock()
	factory := m.newRuntime
	if factory == nil {
		factory = func(cfg config.BotConfig, dataDir, configPath string) (botRuntime, error) {
			return bot.NewRuntime(cfg, dataDir, configPath)
		}
	}
	runtime, err := factory(cfg, m.dataDir, m.configPath)
	if err != nil {
		m.setFailure(cfg, err)
		return
	}
	m.mu.Lock()
	for id, other := range m.bots {
		if id != cfg.ID && other.state == "running" && other.runtime.TelegramID() == runtime.TelegramID() {
			m.mu.Unlock()
			runtime.Close()
			m.setFailure(cfg, fmt.Errorf("Telegram identity is already assigned to bot %s", id))
			return
		}
	}
	child, cancel := context.WithCancel(m.ctx)
	entry := &managedBot{config: cfg, runtime: runtime, cancel: cancel, done: make(chan struct{}), state: "running"}
	m.bots[cfg.ID] = entry
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		runtime.Run(child)
		close(entry.done)
		m.mu.Lock()
		if m.bots[cfg.ID] == entry && entry.state == "running" {
			entry.state = "stopped"
		}
		m.mu.Unlock()
	}()
}

func (m *Manager) setFailure(cfg config.BotConfig, err error) {
	m.mu.Lock()
	message := err.Error()
	if token := cfg.Token(); token != "" {
		message = strings.ReplaceAll(message, token, "[redacted]")
	}
	m.bots[cfg.ID] = &managedBot{config: cfg, state: "failed", errText: message}
	m.mu.Unlock()
	slog.Error("initialize bot", "id", cfg.ID, "error", message)
}

func (m *Manager) stop(id string) error {
	m.mu.Lock()
	entry := m.bots[id]
	if entry == nil {
		m.mu.Unlock()
		return fmt.Errorf("unknown bot %q", id)
	}
	if entry.state != "running" {
		entry.state, entry.errText = "stopped", ""
		m.mu.Unlock()
		return nil
	}
	entry.state = "stopping"
	entry.cancel()
	done := entry.done
	m.mu.Unlock()
	<-done
	m.mu.Lock()
	if m.bots[id] == entry {
		entry.runtime, entry.cancel, entry.done, entry.state = nil, nil, nil, "stopped"
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) restart(id string) error {
	m.mu.Lock()
	entry := m.bots[id]
	if entry == nil {
		m.mu.Unlock()
		return fmt.Errorf("unknown bot %q", id)
	}
	cfg := entry.config
	m.mu.Unlock()
	if err := m.stop(id); err != nil {
		return err
	}
	m.start(cfg)
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry := m.bots[id]; entry.state != "running" {
		return errors.New(entry.errText)
	}
	return nil
}

func (m *Manager) reload() error {
	cfg, err := config.Load(m.configPath)
	if err != nil {
		return err
	}
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return err
	}
	if dataDir != m.dataDir {
		return errors.New("changing dataDir requires a full service restart")
	}
	updated := make(map[string]config.BotConfig, len(cfg.Bots))
	for _, item := range cfg.Bots {
		updated[item.ID] = item
	}
	m.mu.Lock()
	prevWebApp := m.webAppCfg
	webAppBotChanged := cfg.WebApp.HasPublicURL() != prevWebApp.HasPublicURL() ||
		strings.TrimSpace(cfg.WebApp.PublicURL) != strings.TrimSpace(prevWebApp.PublicURL) ||
		cfg.WebApp.MenuButton != prevWebApp.MenuButton
	if cfg.WebApp.ServerEnabled() != prevWebApp.ServerEnabled() || cfg.WebApp.ListenAddr() != prevWebApp.ListenAddr() {
		slog.Warn("changing webApp.enabled or webApp.listen requires a full service restart")
	}
	if webAppBotChanged {
		m.webAppCfg.PublicURL = cfg.WebApp.PublicURL
		m.webAppCfg.MenuButton = cfg.WebApp.MenuButton
	}
	globalsChanged := cfg.LoopGuard != m.loopGuardCfg || cfg.UsageCaps != m.usageCapsCfg
	if globalsChanged {
		m.loopGuardCfg = cfg.LoopGuard
		m.usageCapsCfg = cfg.UsageCaps
	}
	old := make(map[string]*managedBot, len(m.bots))
	for id, item := range m.bots {
		old[id] = item
	}
	m.mu.Unlock()
	var reloadErrors []error
	for id, prior := range old {
		item, exists := updated[id]
		if !exists {
			_ = m.stop(id)
			m.mu.Lock()
			delete(m.bots, id)
			m.mu.Unlock()
			continue
		}
		if !webAppBotChanged && !globalsChanged && item == prior.config && (prior.state == "running" || prior.state == "stopped") {
			delete(updated, id)
			continue
		}
		providerDefaultsChanged := item.Provider != prior.config.Provider || item.Model != prior.config.Model
		workspaceChanged := item.Workspace != prior.config.Workspace
		_ = m.stop(id)
		if providerDefaultsChanged || workspaceChanged {
			var prepErr error
			persistence, openErr := store.Open(item.DataPath(m.dataDir))
			if openErr != nil {
				prepErr = fmt.Errorf("open bot %s to apply provider defaults: %w", id, openErr)
			} else {
				var clearErr error
				if providerDefaultsChanged {
					clearErr = persistence.ClearProviderSelection(context.Background())
				} else {
					clearErr = persistence.ClearProviderSessions(context.Background())
				}
				_ = persistence.Close()
				if clearErr != nil {
					prepErr = fmt.Errorf("apply provider defaults for bot %s: %w", id, clearErr)
				} else if err := os.RemoveAll(filepath.Join(item.DataPath(m.dataDir), "sessions")); err != nil {
					prepErr = fmt.Errorf("clear provider sessions for bot %s: %w", id, err)
				}
			}
			if prepErr != nil {
				m.setFailure(item, prepErr)
				reloadErrors = append(reloadErrors, prepErr)
				delete(updated, id)
				continue
			}
		}
		m.mu.Lock()
		delete(m.bots, id)
		m.mu.Unlock()
		m.start(item)
		delete(updated, id)
	}
	for _, item := range updated {
		m.start(item)
	}
	return errors.Join(reloadErrors...)
}

func (m *Manager) statuses() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]Status, 0, len(m.bots))
	for id, item := range m.bots {
		result = append(result, Status{ID: id, Name: item.config.Name, State: item.state, Error: item.errText})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (m *Manager) stopAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.bots))
	for id, item := range m.bots {
		if item.state == "running" {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		_ = m.stop(id)
	}
	m.wg.Wait()
}

func (m *Manager) DataDir() string    { return m.dataDir }
func (m *Manager) ConfigPath() string { return m.configPath }
func (m *Manager) WebAppAddr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.webAppAddr
}

func (m *Manager) BotAuthInfo(botID string) (token string, ownerID int64, isManager bool, exists bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.bots[botID]
	if !ok {
		return "", 0, false, false
	}
	return entry.config.Token(), entry.config.OwnerID, entry.config.Manager, true
}

func (m *Manager) BotHandle(botID string) (webapp.BotHandle, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.bots[botID]
	if entry == nil || entry.state != "running" || entry.runtime == nil {
		return nil, false
	}
	handle, ok := entry.runtime.(webapp.BotHandle)
	return handle, ok
}

func (m *Manager) ListBots() []webapp.BotSummary {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]webapp.BotSummary, 0, len(m.bots))
	for _, entry := range m.bots {
		out = append(out, webapp.BotSummary{
			ID:        entry.config.ID,
			Name:      entry.config.Name,
			State:     entry.state,
			Error:     entry.errText,
			Provider:  entry.config.Provider,
			Model:     entry.config.Model,
			Workspace: entry.config.Workspace,
			Manager:   entry.config.Manager,
			OwnerID:   entry.config.OwnerID,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *Manager) StopBot(botID string) error {
	m.operationMu.Lock()
	defer m.operationMu.Unlock()
	return m.stop(botID)
}

func (m *Manager) RestartBot(botID string) error {
	m.operationMu.Lock()
	defer m.operationMu.Unlock()
	return m.restart(botID)
}

func (m *Manager) Reload() error {
	m.operationMu.Lock()
	defer m.operationMu.Unlock()
	return m.reload()
}

func (m *Manager) UpdateBotSoul(botID, soul string) error {
	m.operationMu.Lock()
	defer m.operationMu.Unlock()
	vault, err := credentials.Open(m.dataDir)
	if err != nil {
		return err
	}
	lock, err := vault.Lock()
	if err != nil {
		return err
	}
	projects, err := config.Projects(vault)
	if err != nil {
		_ = lock.Close()
		return err
	}
	found := false
	for i := range projects {
		if projects[i].Profile.ID == botID {
			projects[i].Profile.Soul = soul
			found = true
			break
		}
	}
	if !found {
		_ = lock.Close()
		return fmt.Errorf("unknown bot %q", botID)
	}
	var prevSoul string
	for i := range projects {
		if projects[i].Profile.ID == botID {
			prevSoul = projects[i].Profile.Soul
			break
		}
	}
	if prevSoul != soul {
		if st, openErr := store.Open(filepath.Join(m.dataDir, "bots", botID)); openErr == nil {
			_, _ = st.SaveProfileRevision(context.Background(), "soul", prevSoul, "webapp")
			_ = st.Close()
		}
	}
	if err := config.SaveProjects(vault, projects); err != nil {
		_ = lock.Close()
		return err
	}
	_ = lock.Close()
	return m.reload()
}

func Control(dataDir, command, botID string) (response, error) {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return response{}, err
	}
	socketPath, err := controlSocketPath(dataDir)
	if err != nil {
		return response{}, err
	}
	connection, err := net.DialTimeout("unix", socketPath, 5*time.Second)
	if err != nil {
		return response{}, fmt.Errorf("connect to Tgbot control socket: %w", err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(2 * time.Minute))
	if err := json.NewEncoder(connection).Encode(request{Command: command, BotID: botID}); err != nil {
		return response{}, err
	}
	var result response
	if err := json.NewDecoder(connection).Decode(&result); err != nil {
		return response{}, err
	}
	if !result.OK {
		return result, errors.New(result.Message)
	}
	return result, nil
}
