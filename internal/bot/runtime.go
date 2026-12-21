package bot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"tgbot/internal/config"
	"tgbot/internal/managerbot"
	"tgbot/internal/mcpserver"
	"tgbot/internal/provider"
	"tgbot/internal/provider/antigravity"
	"tgbot/internal/provider/claude"
	"tgbot/internal/provider/codex"
	"tgbot/internal/provider/pi"
	"tgbot/internal/sendfile"
	"tgbot/internal/skill"
	"tgbot/internal/store"
)

type Runtime struct {
	config         config.BotConfig
	dataDir        string
	serviceDataDir string
	configPath     string
	toolPath       string
	skillStore     *skill.Store
	queue          chan store.Job
	provider       provider.Provider
	providerKey    string
	providerMu     sync.Mutex
	controlMu      sync.Mutex
	control        controlMenuState
	laneMu         sync.Mutex
	activeMu       sync.Mutex
	activeJob      int64
	activeStop     context.CancelFunc
	activeDone     chan struct{}
	store          *store.Store
	telegram       *tg.Bot
	telegramID     int64
}

const telegramDeliveryTimeout = 2 * time.Minute

func NewRuntime(cfg config.BotConfig, dataRoot, configPath string) (*Runtime, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	workspace, err := filepath.Abs(cfg.Workspace)
	if err != nil {
		return nil, err
	}
	cfg.Workspace = workspace
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		return nil, fmt.Errorf("create workspace: %w", err)
	}
	if err := verifyWorkspaceAccess(workspace); err != nil {
		return nil, fmt.Errorf("workspace is not readable and writable: %w", err)
	}
	root := cfg.DataPath(dataRoot)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	toolPath, err := installTool(root, "tgbot-send")
	if err != nil {
		return nil, fmt.Errorf("install file-send tool: %w", err)
	}
	if _, err := installTool(root, "tgbot-skill"); err != nil {
		return nil, fmt.Errorf("install Skill management tool: %w", err)
	}
	if cfg.Manager {
		if _, err := installTool(root, "tgbot-manager"); err != nil {
			return nil, fmt.Errorf("install Bot management tool: %w", err)
		}
	} else if err := removeTool(root, "tgbot-manager"); err != nil {
		return nil, fmt.Errorf("remove disabled Bot management tool: %w", err)
	}
	skillStore, err := skill.NewStore(filepath.Join(root, "skills"))
	if err != nil {
		return nil, fmt.Errorf("initialize Bot skills: %w", err)
	}
	memoryPath := filepath.Join(root, "MEMORY.md")
	if _, err := os.Stat(memoryPath); os.IsNotExist(err) {
		if err := os.WriteFile(memoryPath, []byte("# Long-term memory\n\nDurable facts and preferences for this Bot.\n"), 0o600); err != nil {
			return nil, fmt.Errorf("create Bot memory: %w", err)
		}
	}
	s, err := store.Open(root)
	if err != nil {
		return nil, err
	}
	serviceDataDir, err := filepath.Abs(dataRoot)
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	selected := cfg.Provider
	var persisted string
	if found, stateErr := s.GetState(context.Background(), "selected_provider", &persisted); stateErr != nil {
		_ = s.Close()
		return nil, stateErr
	} else if found && persisted != "" {
		selected = persisted
	}
	agyAccountID := ""
	if selected == "antigravity" {
		agyAccountID = selectedAntigravityAccount(context.Background(), s)
	}
	providerInstance, err := newProviderForAccount(selected, root, serviceDataDir, agyAccountID)
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	agyHome, err := antigravity.ProfileDirectory(serviceDataDir, agyAccountID)
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	selectedModel := ""
	modelFound, stateErr := s.GetState(context.Background(), modelStateKey(selected, agyAccountID), &selectedModel)
	if stateErr != nil {
		_ = s.Close()
		return nil, stateErr
	}
	if !modelFound && selected == cfg.Provider {
		selectedModel = cfg.Model
	}
	if err := checkProviderAuthentication(selected, selectedModel, agyHome); err != nil {
		_ = s.Close()
		return nil, err
	}
	r := &Runtime{config: cfg, dataDir: root, serviceDataDir: serviceDataDir, configPath: configPath, toolPath: toolPath, skillStore: skillStore, queue: make(chan store.Job, 128), provider: providerInstance, providerKey: runtimeProviderKey(selected, agyAccountID), store: s}
	telegram, err := tg.New(cfg.Token(), tg.WithSkipGetMe(), tg.WithHTTPClient(time.Minute, &http.Client{Timeout: telegramDeliveryTimeout}), tg.WithWorkers(1), tg.WithDefaultHandler(r.handleUpdate), tg.WithErrorsHandler(func(err error) {
		slog.Error("Telegram client error", "bot", cfg.ID, "error", r.redact(err.Error()))
	}))
	if err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("initialize Telegram bot %s: %w", cfg.ID, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	telegramUser, err := telegram.GetMe(ctx)
	if err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("identify Telegram bot %s: %s", cfg.ID, r.redact(err.Error()))
	}
	if telegramUser == nil || !telegramUser.IsBot || (cfg.TelegramID > 0 && telegramUser.ID != cfg.TelegramID) {
		_ = s.Close()
		return nil, errors.New("Telegram bot identity mismatch")
	}
	r.telegram = telegram
	r.telegramID = telegramUser.ID
	if err := configureTelegramMenu(ctx, telegram, cfg.OwnerID); err != nil {
		slog.Warn("configure Telegram menu", "bot", cfg.ID, "error", r.redact(err.Error()))
	}
	return r, nil
}

func (r *Runtime) TelegramID() int64 { return r.telegramID }

func installTool(dataDir, name string) (string, error) {
	directory := filepath.Join(dataDir, "tools")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	path := filepath.Join(directory, name)
	if target, err := os.Readlink(path); err == nil && target == executable {
		return path, nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Symlink(executable, path); err != nil {
		return "", err
	}
	return path, nil
}

func removeTool(dataDir, name string) error {
	path := filepath.Join(dataDir, "tools", name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	target, err := os.Readlink(path)
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if target == executable {
		return os.Remove(path)
	}
	return nil
}

func (r *Runtime) Close() {
	r.providerMu.Lock()
	_ = r.provider.Stop()
	r.providerMu.Unlock()
	_ = r.store.Close()
}

func newProvider(name, dataDir string) (provider.Provider, error) {
	return newProviderForAccount(name, dataDir, dataDir, "")
}

func newProviderForAccount(name, botDataDir, serviceDataDir, agyAccountID string) (provider.Provider, error) {
	name = provider.CanonicalName(name)
	command := map[string]string{"codex": "codex", "claude": "claude", "pi": "pi", "antigravity": "agy"}[name]
	if command == "" {
		return nil, fmt.Errorf("unsupported provider %q", name)
	}
	if _, err := exec.LookPath(command); err != nil {
		return nil, fmt.Errorf("provider %s requires %s on PATH: %w", name, command, err)
	}
	switch name {
	case "codex":
		return codex.New(), nil
	case "claude":
		return claude.New(), nil
	case "pi":
		return pi.New(botDataDir), nil
	case "antigravity":
		profile, err := antigravity.ProfileDirectory(serviceDataDir, agyAccountID)
		if err != nil {
			return nil, err
		}
		return antigravity.New(profile), nil
	}
	panic("validated provider missing factory")
}

func checkProviderAuthentication(name, model string, geminiHome ...string) error {
	var args []string
	name = provider.CanonicalName(name)
	command := name
	switch name {
	case "codex":
		args = []string{"login", "status"}
	case "claude":
		args = []string{"auth", "status"}
	case "antigravity":
		command = "agy"
		args = []string{"login", "--status"}
	case "pi":
		if model == "" {
			return nil
		}
		args = []string{"auth", "check", "--model", model, "--no-refresh"}
	default:
		return fmt.Errorf("unsupported provider %q", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	commandContext := exec.CommandContext(ctx, command, args...)
	if name == "antigravity" && len(geminiHome) > 0 && geminiHome[0] != "" {
		commandContext.Env = antigravity.WithGeminiHome(os.Environ(), geminiHome[0])
	}
	output, err := commandContext.Output()
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("check %s authentication: %w", name, ctx.Err())
		}
		if name == "pi" && model == "" {
			return nil
		}
		if name == "antigravity" {
			return errors.New("the selected Antigravity profile is not signed in")
		}
		return fmt.Errorf("%s is not authenticated. Complete its login for the Tgbot service account", name)
	}
	if name == "claude" {
		var status struct {
			LoggedIn bool
		}
		if err := json.Unmarshal(output, &status); err != nil || !status.LoggedIn {
			return errors.New("Claude Code is not authenticated. Complete claude auth login for the Tgbot service account")
		}
	}
	return nil
}

func verifyWorkspaceAccess(workspace string) error {
	if _, err := os.ReadDir(workspace); err != nil {
		return err
	}
	probe, err := os.CreateTemp(workspace, ".tgbot-access-check-*")
	if err != nil {
		return err
	}
	path := probe.Name()
	if err := probe.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return os.Remove(path)
}

func (r *Runtime) Run(ctx context.Context) {
	defer r.Close()
	interrupted, err := r.store.MarkInterrupted(ctx)
	if err != nil {
		slog.Error("recover interrupted turns", "bot", r.config.ID, "error", err)
	}
	for _, job := range interrupted {
		if job.ProgressMessageID > 0 {
			_, _ = r.telegram.DeleteMessage(ctx, &tg.DeleteMessageParams{ChatID: job.ChatID, MessageID: job.ProgressMessageID})
		}
		_, sendErr := r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: job.ChatID, Text: "The previous task was interrupted by a service restart. It was not replayed. Send a new message if you want to retry it."})
		if sendErr != nil {
			slog.Warn("notify interrupted turn", "bot", r.config.ID, "job", job.ID, "error", r.redact(sendErr.Error()))
		}
	}
	undelivered, err := r.store.UndeliveredJobs(ctx)
	if err != nil {
		slog.Error("load undelivered replies", "bot", r.config.ID, "error", err)
	} else {
		for _, job := range undelivered {
			if err := r.deliverJob(ctx, job); err != nil {
				slog.Error("redeliver persisted reply", "bot", r.config.ID, "job", job.ID, "error", r.redact(err.Error()))
			}
		}
	}
	queued, err := r.store.QueuedJobs(ctx)
	if err != nil {
		slog.Error("recover queued turns", "bot", r.config.ID, "error", err)
	}
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); r.processQueue(ctx) }()
	for _, job := range queued {
		select {
		case r.queue <- job:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	slog.Info("Telegram bot started", "id", r.config.ID, "name", r.config.Name)
	r.telegram.Start(ctx)
	<-workerDone
	slog.Info("Telegram bot stopped", "id", r.config.ID)
}

func (r *Runtime) handleUpdate(ctx context.Context, _ *tg.Bot, update *models.Update) {
	if update.Message == nil || update.Message.From == nil {
		return
	}
	m := update.Message
	if m.From.ID != r.config.OwnerID {
		return
	}
	if m.Chat.Type != "private" {
		return
	}
	text := strings.TrimSpace(m.Text)
	if text == "" {
		text = strings.TrimSpace(m.Caption)
	}
	if m.Document != nil || len(m.Photo) > 0 {
		path, fileErr := r.receiveFile(ctx, m, update.ID)
		if fileErr != nil {
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "I could not receive that file: " + r.redact(fileErr.Error())})
			return
		}
		if text != "" {
			text += "\n\n"
		}
		text += "Please inspect this file and use it as context: " + path
	}
	if text == "" {
		if m.Audio != nil || m.Video != nil || m.Voice != nil || m.Animation != nil || m.Sticker != nil || m.VideoNote != nil || m.PaidMedia != nil {
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "This media type is not supported yet. Send a document, photo, or text message."})
			return
		} else {
			return
		}
	}
	if r.handleControlText(ctx, m.Chat.ID, text) {
		return
	}
	if strings.HasPrefix(text, "/") {
		r.clearControlState()
		switch strings.Fields(text)[0] {
		case "/start", "/help":
			selected, model := r.selection(ctx)
			text := fmt.Sprintf("Ready. Provider: %s\nModel: %s\nSend a task, or use the buttons below to change them.", r.providerDisplayName(ctx, selected), modelLabel(model))
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: text, ReplyMarkup: r.mainKeyboard(ctx)})
			return
		case "/menu":
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Provider and model controls.", ReplyMarkup: r.mainKeyboard(ctx)})
			return
		case "/status":
			selected, model := r.selection(ctx)
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: fmt.Sprintf("Bot: %s\nProvider: %s\nModel: %s\nWorkspace: %s", r.config.Name, r.providerDisplayName(ctx, selected), modelLabel(model), r.config.Workspace), ReplyMarkup: r.mainKeyboard(ctx)})
			return
		case "/stop":
			r.activeMu.Lock()
			stop := r.activeStop
			r.activeMu.Unlock()
			if stop == nil {
				_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "No task is currently running."})
				return
			}
			stop()
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Stop requested for the active task."})
			return
		case "/provider":
			fields := strings.Fields(text)
			if len(fields) == 1 {
				r.showProviderMenu(ctx, m.Chat.ID)
				return
			}
			targetProvider := provider.CanonicalName(fields[1])
			if targetProvider == "" {
				_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Unsupported provider. Use /provider to view installed providers.", ReplyMarkup: r.mainKeyboard(ctx)})
				return
			}
			agyAccountID := ""
			if targetProvider == "antigravity" {
				if len(fields) > 2 {
					account, err := antigravity.FindAccount(r.serviceDataDir, strings.Join(fields[2:], " "))
					if err != nil {
						r.sendProviderError(ctx, m.Chat.ID, err.Error())
						return
					}
					agyAccountID = account.ID
				} else {
					accounts, err := antigravity.Accounts(r.serviceDataDir)
					if err != nil {
						r.sendProviderError(ctx, m.Chat.ID, "Could not load Antigravity accounts: "+err.Error())
						return
					}
					if len(accounts) > 1 {
						r.showProviderMenu(ctx, m.Chat.ID)
						return
					}
				}
			}
			r.applyMenuProvider(ctx, m.Chat.ID, targetProvider, agyAccountID)
			return
		case "/model":
			fields := strings.Fields(text)
			if len(fields) < 2 {
				r.showModelMenu(ctx, m.Chat.ID)
				return
			}
			selected, _ := r.selection(ctx)
			accountID := ""
			if selected == "antigravity" {
				accountID = selectedAntigravityAccount(ctx, r.store)
			}
			if len(fields) == 2 && fields[1] == "default" {
				if err := r.store.DeleteState(ctx, modelStateKey(selected, accountID)); err != nil {
					_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Could not reset model selection."})
					return
				}
				_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Using the provider's default model.", ReplyMarkup: r.mainKeyboard(ctx)})
				return
			}
			if err := r.store.SetState(ctx, modelStateKey(selected, accountID), strings.Join(fields[1:], " ")); err != nil {
				_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Could not save model selection."})
				return
			}
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Model updated for the next turn.", ReplyMarkup: r.mainKeyboard(ctx)})
			return
		case "/clear", "/reset":
			reset := strings.Fields(text)[0] == "/reset"
			response, err := r.clearConversation(ctx, reset)
			if err != nil {
				_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Could not clear conversation state."})
				return
			}
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: response})
			return
		case "/memory":
			fields := strings.Fields(text)
			if len(fields) > 1 && fields[1] == "add" {
				entry := strings.TrimSpace(strings.TrimPrefix(text, "/memory add"))
				if entry == "" || len([]rune(entry)) > 4000 {
					_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Usage: /memory add <durable fact or preference, up to 4000 characters>"})
					return
				}
				file, err := os.OpenFile(filepath.Join(r.dataDir, "MEMORY.md"), os.O_APPEND|os.O_WRONLY, 0o600)
				if err == nil {
					_, err = fmt.Fprintf(file, "\n- %s\n", strings.ReplaceAll(entry, "\n", " "))
					closeErr := file.Close()
					if err == nil {
						err = closeErr
					}
				}
				if err != nil {
					_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Could not update memory: " + err.Error()})
				} else {
					_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Memory updated."})
				}
				return
			}
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "Long-term memory file: " + filepath.Join(r.dataDir, "MEMORY.md") + "\nAdd an entry with /memory add <text>."})
			return
		}
	}
	job, inserted, err := r.store.Enqueue(ctx, update.ID, m.Chat.ID, m.ID, text)
	if err != nil {
		slog.Error("persist incoming message", "bot", r.config.ID, "error", err)
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: m.Chat.ID, Text: "I could not save this message. Please try again."})
		return
	}
	if !inserted {
		return
	}
	select {
	case r.queue <- job:
	case <-ctx.Done():
	}
}

func (r *Runtime) processQueue(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-r.queue:
			if ctx.Err() != nil {
				return
			}
			r.laneMu.Lock()
			started, err := r.store.StartJob(ctx, job.ID)
			if err != nil {
				r.laneMu.Unlock()
				slog.Error("mark turn running", "bot", r.config.ID, "job", job.ID, "error", err)
				continue
			}
			if !started {
				r.laneMu.Unlock()
				continue
			}
			turnCtx, turnCancel := context.WithCancel(ctx)
			r.activeMu.Lock()
			r.activeJob, r.activeStop, r.activeDone = job.ID, turnCancel, make(chan struct{})
			r.activeMu.Unlock()
			r.laneMu.Unlock()
			selected, model := r.selection(ctx)
			agyAccountID := ""
			if selected == "antigravity" {
				agyAccountID = selectedAntigravityAccount(ctx, r.store)
			}
			slog.Info("turn started", "bot", r.config.ID, "job", job.ID, "update", job.UpdateID, "provider", selected)
			if err := r.ensureProvider(selected, agyAccountID); err != nil {
				safeError := r.redact(err.Error())
				slog.Error("select provider", "bot", r.config.ID, "error", safeError)
				turnCancel()
				r.finishJob(ctx, job, "Error: "+safeError, nil, nil, "failed", safeError, "", nil)
				r.clearActive(job.ID)
				continue
			}
			progressState := &turnProgress{startedAt: time.Now()}
			progressState.steps.Store(1)
			progress, progressErr := r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: job.ChatID, Text: r.progressText(progressState.message(0))})
			var stopProgress chan struct{}
			var progressStopped chan struct{}
			if progressErr == nil {
				job.ProgressMessageID = progress.ID
				if err := r.store.SetProgressMessage(ctx, job.ID, progress.ID); err != nil {
					slog.Warn("persist progress message id", "bot", r.config.ID, "job", job.ID, "error", err)
				}
				stopProgress = make(chan struct{})
				progressStopped = make(chan struct{})
				go r.refreshProgress(turnCtx, job.ChatID, progress.ID, progressState, stopProgress, progressStopped)
			} else {
				slog.Warn("send progress message", "bot", r.config.ID, "job", job.ID, "error", r.redact(progressErr.Error()))
			}
			answer, cursor, usage, turnErr := r.handleMessage(turnCtx, job, selected, model, agyAccountID, func(event provider.Event) {
				progressState.observe(event)
			})
			if stopProgress != nil {
				close(stopProgress)
				<-progressStopped
			}
			if ctx.Err() != nil {
				turnCancel()
				r.clearActive(job.ID)
				return
			}
			status, failure := "completed", ""
			files := []string(nil)
			if turnCtx.Err() != nil {
				status, failure, answer = "cancelled", "stopped by owner", "Task stopped by owner."
			} else if turnErr != nil {
				failure = r.redact(turnErr.Error())
				status, answer = "failed", "Error: "+failure
			} else {
				answer, files = extractFileMarkers(answer)
			}
			cursorKey := ""
			if turnErr == nil && turnCtx.Err() == nil {
				cursorKey = providerCursorKey(selected, agyAccountID)
			}
			turnCancel()
			r.finishJob(ctx, job, answer, files, usage, status, failure, cursorKey, cursor)
			r.clearActive(job.ID)
		}
	}
}

func (r *Runtime) handleMessage(ctx context.Context, item store.Job, selected, model, agyAccountID string, onEvent func(provider.Event)) (string, json.RawMessage, *provider.Usage, error) {
	startedAt := time.Now()
	summary, history, err := r.store.ContextBeforeUpdate(ctx, item.UpdateID, 20)
	if err != nil {
		return "", nil, nil, err
	}
	var contextText strings.Builder
	if summary != "" {
		fmt.Fprintf(&contextText, "Earlier conversation summary:\n%s\n", summary)
	}
	for _, message := range history {
		fmt.Fprintf(&contextText, "%s: %s\n", message.Role, truncateText(message.Content, 3000))
	}
	memory, err := os.ReadFile(filepath.Join(r.dataDir, "MEMORY.md"))
	if err != nil {
		return "", nil, nil, fmt.Errorf("read Bot memory: %w", err)
	}
	boundedMemory := truncateText(string(memory), 6000)
	boundedHistory := truncateText(contextText.String(), 18000)
	var cursor json.RawMessage
	_, err = r.store.GetState(ctx, providerCursorKey(selected, agyAccountID), &cursor)
	if err != nil {
		return "", nil, nil, fmt.Errorf("read provider cursor: %w", err)
	}
	r.providerMu.Lock()
	activeProvider := r.provider
	r.providerMu.Unlock()
	system := strings.TrimSpace(r.config.Soul + "\n\n" + boundedMemory)
	socket, stopSendTool, err := sendfile.Start(ctx, func(sendCtx context.Context, path string) error {
		return r.sendWorkspaceFile(sendCtx, item.ChatID, path)
	})
	if err != nil {
		return "", nil, nil, fmt.Errorf("start file-send tool: %w", err)
	}
	defer stopSendTool()
	if err := r.ensureSkillStore(); err != nil {
		return "", nil, nil, err
	}
	if err := r.skillStore.SyncWorkspaceLinks(r.config.Workspace); err != nil {
		slog.Warn("sync native Skill links", "bot", r.config.ID, "error", r.redact(err.Error()))
	}
	skillSocket, stopSkillTool, err := skill.Start(ctx, r.skillStore)
	if err != nil {
		return "", nil, nil, fmt.Errorf("start Skill management tool: %w", err)
	}
	defer stopSkillTool()
	skillPrompt, err := r.skillPrompt(selected)
	if err != nil {
		return "", nil, nil, err
	}
	system += "\n\n" + skillPrompt
	var managerSocket string
	if r.config.Manager {
		var stopManagerTool func()
		managerSocket, stopManagerTool, err = managerbot.Start(ctx, r.configPath, r.serviceDataDir, r.config.ID)
		if err != nil {
			return "", nil, nil, fmt.Errorf("start Bot management tool: %w", err)
		}
		defer stopManagerTool()
		system += "\n\nThis Bot is a Tgbot Manager. Use tgbot-manager list to inspect other Bots, create --id ID --name NAME --username USERNAME --provider PROVIDER to create one, and delete <bot-id> to delete it from Tgbot and Telegram through BotFather. Use tgbot-manager mcp list <bot-id>, mcp add <bot-id> --name NAME --command COMMAND [--arg ARG ...] [--env KEY=VALUE ...], and mcp delete <bot-id> <name> to manage that Bot's private MCP servers. Use tgbot-manager skill list <bot-id>, skill add <bot-id> <name>, skill update <bot-id> <name>, and skill delete <bot-id> <name> to manage that Bot's private Skills. Skill add and update read a complete SKILL.md document from stdin. Use @env:VARIABLE_NAME for MCP environment values that should come from the Tgbot service environment. Only create, delete, or modify other Bots when the owner explicitly asks. MCP server and Skill definitions are private to the target Bot and take effect on its next turn.\n"
	}
	configuredMCPServers, err := mcpserver.NewStore(r.dataDir).List()
	if err != nil {
		return "", nil, nil, fmt.Errorf("read Bot MCP configuration: %w", err)
	}
	data, err := json.Marshal(configuredMCPServers)
	if err != nil {
		return "", nil, nil, err
	}
	digest := sha256.Sum256(data)
	mcpConfigHash := hex.EncodeToString(digest[:])
	configuredMCPServers, err = mcpserver.Resolve(configuredMCPServers)
	if err != nil {
		return "", nil, nil, err
	}
	mcpServers := make([]provider.MCPServer, 0, len(configuredMCPServers))
	for _, item := range configuredMCPServers {
		mcpServers = append(mcpServers, provider.MCPServer{Name: item.Name, Command: item.Command, Args: item.Args, Env: item.Env})
	}
	if selected == "antigravity" {
		mcpStateKey := antigravityMCPConfigKey(agyAccountID)
		var previousMCPHash string
		found, stateErr := r.store.GetState(ctx, mcpStateKey, &previousMCPHash)
		if stateErr != nil {
			return "", nil, nil, stateErr
		}
		if (found && previousMCPHash != mcpConfigHash) || (!found && len(mcpServers) > 0) {
			cursor = nil
		}
		if err := r.store.SetState(ctx, mcpStateKey, mcpConfigHash); err != nil {
			return "", nil, nil, err
		}
	}
	agentDir := ""
	if selected == "pi" {
		agentDir, err = preparePiAgentDir(r.dataDir, mcpServers)
		if err != nil {
			return "", nil, nil, fmt.Errorf("prepare Pi MCP configuration: %w", err)
		}
	}
	system += "\n\nWhen referring to a local file in your reply, use a Markdown link with the file path as its destination, such as [report.pdf](reports/report.pdf). Relative paths are resolved inside the configured workspace. Absolute local paths are allowed for files elsewhere on this machine. Wrap destinations containing spaces in angle brackets. Tgbot replaces valid local-file links with their labels and attaches the files as Telegram rich-message document blocks after the reply. Only link files that you verified are readable and present. Do not show raw local paths or put linked file paths in code spans. Use tgbot-send only when the owner asks you to send a file as a separate Telegram attachment."
	result, runErr := activeProvider.Turn(ctx, provider.TurnInput{Prompt: item.Text, System: system, History: boundedHistory, Model: model, CWD: r.config.Workspace, Cursor: cursor, ToolPath: filepath.Dir(r.toolPath), SendSocket: socket, SkillSocket: skillSocket, ManagerSocket: managerSocket, MCPServers: mcpServers, AgentDir: agentDir}, func(event provider.Event) {
		if event.Kind == "tool" {
			slog.Info("provider activity", "bot", r.config.ID, "job", item.ID, "tool", event.Tool)
		}
		if onEvent != nil {
			onEvent(event)
		}
	})
	usageReported := result.Usage != nil
	var inputTokens, cachedInputTokens, cacheWriteTokens, outputTokens, reasoningTokens int64
	var reportedCost float64
	var currency string
	var cumulativeCost bool
	if result.Usage != nil {
		inputTokens, cachedInputTokens, cacheWriteTokens = result.Usage.InputTokens, result.Usage.CachedInputTokens, result.Usage.CacheWriteTokens
		outputTokens, reasoningTokens = result.Usage.OutputTokens, result.Usage.ReasoningTokens
		reportedCost, currency, cumulativeCost = result.Usage.Cost, result.Usage.Currency, result.Usage.CostIsCumulative
	}
	slog.Info("provider turn finished", "bot", r.config.ID, "job", item.ID, "update", item.UpdateID, "provider", selected, "model", model, "duration", time.Since(startedAt), "failed", runErr != nil, "usage_reported", usageReported, "input_tokens", inputTokens, "cached_input_tokens", cachedInputTokens, "cache_write_tokens", cacheWriteTokens, "output_tokens", outputTokens, "reasoning_tokens", reasoningTokens, "reported_cost", reportedCost, "cost_currency", currency, "cost_is_cumulative", cumulativeCost)
	if runErr != nil {
		return result.Text, result.Cursor, result.Usage, runErr
	}
	if strings.TrimSpace(result.Text) == "" {
		return "", result.Cursor, result.Usage, errors.New("provider returned an empty reply")
	}
	return result.Text, result.Cursor, result.Usage, nil
}

func (r *Runtime) skillPrompt(providerName string) (string, error) {
	documents, err := r.skillStore.List()
	if err != nil {
		return "", fmt.Errorf("list Bot skills: %w", err)
	}
	var prompt strings.Builder
	nativeDirectory := ".agents/skills"
	discovery := "This Bot's Skill folders are linked into %s in the project workspace for native Skill discovery. For a matching task, read the exact Bot-owned SKILL.md path listed below. The Provider may also surface the same Skill through its native mechanism."
	if providerName == "claude" {
		nativeDirectory = ".claude/skills"
	}
	if providerName == "antigravity" {
		discovery = "This Bot's Skill folders are linked into %s in the project workspace. ACP Skill discovery depends on the runtime, so read the exact Bot-owned SKILL.md path listed below when a task matches."
	}
	fmt.Fprintf(&prompt, "This Bot has a private Skill library. %s Use tgbot-skill list, create <name>, update <name>, and delete <name> to manage this Bot's private library. Read Skill content directly from its SKILL.md file. create and update read a complete SKILL.md document from stdin. A document begins with YAML frontmatter containing name and description, followed by Markdown instructions.\n", fmt.Sprintf(discovery, nativeDirectory))
	if len(documents) == 0 {
		prompt.WriteString("Current skills: none.\n")
		return prompt.String(), nil
	}
	prompt.WriteString("Current skills for this Bot:\n")
	for _, document := range documents {
		path := filepath.Join(r.dataDir, "skills", document.Name, "SKILL.md")
		fmt.Fprintf(&prompt, "- %s: %s — %q\n", document.Name, document.Description, path)
	}
	return prompt.String(), nil
}

func preparePiAgentDir(botDataDir string, servers []provider.MCPServer) (string, error) {
	userAgentDir := os.Getenv("PI_CODING_AGENT_DIR")
	if userAgentDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		userAgentDir = filepath.Join(home, ".pi", "agent")
	}
	userAgentDir, err := filepath.Abs(userAgentDir)
	if err != nil {
		return "", err
	}
	agentDir := filepath.Join(botDataDir, "pi-agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(agentDir, 0o700); err != nil {
		return "", err
	}
	for _, name := range []string{"auth.json", "models.json", "settings.json"} {
		source := filepath.Join(userAgentDir, name)
		if info, err := os.Lstat(source); err == nil && info.Mode().IsRegular() {
			target := filepath.Join(agentDir, name)
			targetInfo, targetErr := os.Lstat(target)
			if errors.Is(targetErr, os.ErrNotExist) {
				if err := os.Symlink(source, target); err != nil {
					return "", err
				}
			} else if targetErr != nil {
				return "", targetErr
			} else if targetInfo.Mode()&os.ModeSymlink != 0 {
				current, err := os.Readlink(target)
				if err != nil {
					return "", err
				}
				if current != source {
					if err := os.Remove(target); err != nil {
						return "", err
					}
					if err := os.Symlink(source, target); err != nil {
						return "", err
					}
				}
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	configuration := struct {
		Servers map[string]any `json:"mcpServers"`
	}{Servers: make(map[string]any, len(servers))}
	for _, server := range servers {
		configuration.Servers[server.Name] = map[string]any{"command": server.Command, "args": server.Args, "env": server.Env}
	}
	data, err := json.Marshal(configuration)
	if err != nil {
		return "", err
	}
	configPath := filepath.Join(agentDir, "mcp.json")
	info, statErr := os.Lstat(configPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", statErr
	}
	if statErr == nil && !info.Mode().IsRegular() {
		return "", fmt.Errorf("Pi MCP config path %s is not a regular file", configPath)
	}
	if len(servers) == 0 {
		if statErr == nil {
			if err := os.Remove(configPath); err != nil {
				return "", err
			}
		}
	} else {
		temporary, err := os.CreateTemp(agentDir, ".mcp-config-*")
		if err != nil {
			return "", err
		}
		temporaryPath := temporary.Name()
		defer os.Remove(temporaryPath)
		if err := temporary.Chmod(0o600); err != nil {
			_ = temporary.Close()
			return "", err
		}
		if _, err := temporary.Write(data); err != nil {
			_ = temporary.Close()
			return "", err
		}
		if err := temporary.Close(); err != nil {
			return "", err
		}
		if err := os.Rename(temporaryPath, configPath); err != nil {
			return "", err
		}
	}
	return agentDir, nil
}

func (r *Runtime) ensureSkillStore() error {
	if r.skillStore != nil {
		return nil
	}
	store, err := skill.NewStore(filepath.Join(r.dataDir, "skills"))
	if err != nil {
		return fmt.Errorf("initialize Bot skills: %w", err)
	}
	r.skillStore = store
	return nil
}

func truncateText(value string, runeLimit int) string {
	runes := []rune(value)
	if len(runes) <= runeLimit {
		return value
	}
	return string(runes[len(runes)-runeLimit:])
}

func (r *Runtime) selection(ctx context.Context) (string, string) {
	providerName := r.config.Provider
	_, _ = r.store.GetState(ctx, "selected_provider", &providerName)
	agyAccountID := ""
	if providerName == "antigravity" {
		agyAccountID = selectedAntigravityAccount(ctx, r.store)
	}
	model, _ := r.modelForProvider(ctx, providerName, agyAccountID)
	return providerName, model
}

func (r *Runtime) modelForProvider(ctx context.Context, providerName string, accountIDs ...string) (string, error) {
	model := ""
	accountID := ""
	if len(accountIDs) > 0 {
		accountID = accountIDs[0]
	}
	found, err := r.store.GetState(ctx, modelStateKey(providerName, accountID), &model)
	if err != nil {
		return "", err
	}
	if found {
		return model, nil
	}
	if providerName == r.config.Provider {
		return r.config.Model, nil
	}
	return "", nil
}

func (r *Runtime) redact(value string) string {
	if token := r.config.Token(); token != "" {
		value = strings.ReplaceAll(value, token, "[redacted]")
	}
	return value
}

func (r *Runtime) ensureProvider(name, agyAccountID string) error {
	r.providerMu.Lock()
	defer r.providerMu.Unlock()
	key := runtimeProviderKey(name, agyAccountID)
	if r.providerKey == key {
		return nil
	}
	if r.providerKey == "" && r.provider.Name() == name {
		r.providerKey = key
		return nil
	}
	next, err := newProviderForAccount(name, r.dataDir, r.serviceDataDir, agyAccountID)
	if err != nil {
		return err
	}
	_ = r.provider.Stop()
	r.provider = next
	r.providerKey = key
	return nil
}

func selectedAntigravityAccount(ctx context.Context, persistence *store.Store) string {
	var accountID string
	_, _ = persistence.GetState(ctx, "selected_antigravity_account", &accountID)
	return accountID
}

func runtimeProviderKey(name, accountID string) string {
	if name == "antigravity" && accountID != "" {
		return name + ":" + accountID
	}
	return name
}

func providerCursorKey(name, accountID string) string {
	if name == "antigravity" && accountID != "" {
		return "provider_cursor_antigravity_" + accountID
	}
	return "provider_cursor_" + name
}

func modelStateKey(name, accountID string) string {
	if name == "antigravity" && accountID != "" {
		return "selected_model_antigravity_" + accountID
	}
	return "selected_model_" + name
}

func antigravityMCPConfigKey(accountID string) string {
	if accountID == "" {
		return "mcp_config_hash_antigravity"
	}
	return "mcp_config_hash_antigravity_" + accountID
}

func (r *Runtime) clearActive(jobID int64) {
	r.activeMu.Lock()
	if r.activeJob == jobID {
		done := r.activeDone
		r.activeJob, r.activeStop, r.activeDone = 0, nil, nil
		if done != nil {
			close(done)
		}
	}
	r.activeMu.Unlock()
}

func (r *Runtime) clearConversation(ctx context.Context, reset bool) (string, error) {
	r.laneMu.Lock()
	defer r.laneMu.Unlock()
	r.activeMu.Lock()
	stop, done := r.activeStop, r.activeDone
	r.activeMu.Unlock()
	if stop != nil {
		stop()
		select {
		case <-done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if err := r.store.ClearConversation(ctx); err != nil {
		return "", err
	}
	if err := os.RemoveAll(filepath.Join(r.dataDir, "sessions")); err != nil {
		return "", err
	}
	if reset {
		memory := []byte("# Long-term memory\n\nDurable facts and preferences for this Bot.\n")
		if err := os.WriteFile(filepath.Join(r.dataDir, "MEMORY.md"), memory, 0o600); err != nil {
			return "", err
		}
		return "Conversation, summary, provider sessions, and MEMORY.md reset. Project files were kept.", nil
	}
	return "Conversation transcript, summary, and provider sessions cleared. Project files and MEMORY.md were kept.", nil
}

func (r *Runtime) finishJob(ctx context.Context, job store.Job, answer string, files []string, usage *provider.Usage, status, failure, cursorKey string, cursor json.RawMessage) {
	var usageJSON json.RawMessage
	if usage != nil {
		usageJSON, _ = json.Marshal(usage)
	}
	finishCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := r.store.CompleteJob(finishCtx, job.ID, answer, files, usageJSON, status, failure, cursorKey, cursor)
	cancel()
	if err != nil {
		slog.Error("persist turn result", "bot", r.config.ID, "job", job.ID, "update", job.UpdateID, "error", err)
		return
	}
	job.Answer, job.Files, job.Usage = answer, files, usageJSON
	if err := r.deliverJob(ctx, job); err != nil {
		slog.Error("deliver turn result", "bot", r.config.ID, "job", job.ID, "update", job.UpdateID, "error", r.redact(err.Error()))
	}
}

type turnProgress struct {
	startedAt  time.Time
	steps      atomic.Int64
	mu         sync.RWMutex
	tool       string
	toolState  string
	toolOutput string
	answer     string
	thinking   string
	toolInput  string
	activity   string
}

func (p *turnProgress) observe(event provider.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch event.Kind {
	case "tool":
		p.flushThinking()
		p.flushTool()
		p.steps.Add(1)
		p.tool = progressOneLine(event.Tool)
		p.toolState = "running"
		p.toolOutput = ""
		p.thinking = ""
		p.toolInput = truncateProgressTail(event.Input, 1000)
	case "tool_input":
		if event.Tool != "" {
			p.tool = progressOneLine(event.Tool)
		}
		if event.Replace {
			p.toolInput = truncateProgressTail(event.Input, 1000)
		} else {
			p.toolInput = appendProgressTail(p.toolInput, event.Input, 1000)
		}
	case "tool_output":
		if event.Tool != "" {
			p.tool = progressOneLine(event.Tool)
		}
		if event.Replace {
			p.toolOutput = truncateProgressTail(event.Text, 1000)
		} else {
			p.toolOutput = appendProgressTail(p.toolOutput, event.Text, 1000)
		}
	case "tool_done":
		if event.Tool != "" {
			p.tool = progressOneLine(event.Tool)
		}
		if event.Text != "" {
			p.toolOutput = truncateProgressTail(event.Text, 1000)
		}
		p.toolState = "finished"
		if event.Failed {
			p.toolState = "failed"
		}
	case "text":
		p.flushThinking()
		p.answer = appendProgressTail(p.answer, event.Text, 2200)
		p.thinking = ""
	case "thinking":
		if event.Replace {
			p.thinking = truncateProgressTail(event.Text, 1600)
		} else {
			p.thinking = appendProgressTail(p.thinking, event.Text, 1600)
		}
	case "turn":
		if event.Turn > 0 && int64(event.Turn) > p.steps.Load() {
			p.steps.Store(int64(event.Turn))
		}
	case "status":
		p.flushThinking()
		p.flushTool()
		if event.Text != "" {
			p.activity = appendProgressActivity(p.activity, progressOneLine(event.Text), 2400)
		}
	case "error":
		p.flushThinking()
		p.flushTool()
		if event.Text != "" {
			p.activity = appendProgressActivity(p.activity, "Error · "+progressOneLine(event.Text), 2400)
		}
	}
}

func (p *turnProgress) message(elapsed time.Duration) string {
	p.mu.RLock()
	tool, toolState, toolOutput, answer, thinking, toolInput, activity := p.tool, p.toolState, p.toolOutput, p.answer, p.thinking, p.toolInput, p.activity
	p.mu.RUnlock()

	var message strings.Builder
	message.WriteString(progressText(elapsed, p.steps.Load()))
	if activity != "" {
		fmt.Fprintf(&message, "%c%cActivity%c%s", 10, 10, 10, activity)
	}
	if thinking != "" {
		fmt.Fprintf(&message, "%c%cThinking · %s", 10, 10, thinking)
	}
	if tool != "" {
		fmt.Fprintf(&message, "%c%cTool · %s", 10, 10, tool)
		if toolState != "" {
			message.WriteString(" · " + toolState)
		}
		if toolInput != "" {
			fmt.Fprintf(&message, "%cInput · %s", 10, toolInput)
		}
	}
	if toolOutput != "" {
		fmt.Fprintf(&message, "%cResult · ", 10)
		message.WriteString(toolOutput)
	}
	if answer != "" {
		fmt.Fprintf(&message, "%c%c%s", 10, 10, answer)
	}
	return truncateProgressTail(message.String(), 3800)
}

func (p *turnProgress) flushThinking() {
	if p.thinking == "" {
		return
	}
	p.activity = appendProgressActivity(p.activity, "Thinking · "+p.thinking, 2400)
	p.thinking = ""
}

func (p *turnProgress) flushTool() {
	if p.tool == "" {
		return
	}
	var entry strings.Builder
	fmt.Fprintf(&entry, "Tool · %s", p.tool)
	if p.toolState != "" {
		entry.WriteString(" · " + p.toolState)
	}
	if p.toolInput != "" {
		fmt.Fprintf(&entry, "\nInput · %s", p.toolInput)
	}
	if p.toolOutput != "" {
		fmt.Fprintf(&entry, "\nResult · %s", p.toolOutput)
	}
	p.activity = appendProgressActivity(p.activity, entry.String(), 2400)
	p.tool = ""
	p.toolState = ""
	p.toolInput = ""
	p.toolOutput = ""
}

var progressSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/-]+=*`),
	regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]{20,}|[0-9]{8,10}:[A-Za-z0-9_-]{30,})\b`),
}

func (r *Runtime) progressText(value string) string {
	value = strings.Map(func(character rune) rune {
		if unicode.IsControl(character) && character != 10 && character != 9 {
			return -1
		}
		return character
	}, strings.ToValidUTF8(value, "�"))
	value = r.redact(value)
	for _, pattern := range progressSecretPatterns {
		value = pattern.ReplaceAllString(value, "[redacted]")
	}
	return value
}

func progressOneLine(value string) string {
	return truncateProgressTail(strings.Join(strings.Fields(value), " "), 100)
}

func appendProgressTail(current, value string, limit int) string {
	return truncateProgressTail(current+value, limit)
}

func appendProgressActivity(current, value string, limit int) string {
	if current == "" {
		return truncateProgressTail(value, limit)
	}
	return truncateProgressTail(current+"\n\n"+value, limit)
}

func truncateProgressTail(value string, limit int) string {
	if limit <= 0 || value == "" {
		return ""
	}
	budget := limit - 1
	units := 0
	start := len(value)
	for start > 0 {
		character, width := utf8.DecodeLastRuneInString(value[:start])
		characterUnits := 1
		if character > 0xFFFF {
			characterUnits = 2
		}
		if units+characterUnits > budget {
			break
		}
		units += characterUnits
		start -= width
	}
	if start == 0 {
		return value
	}
	return "…" + value[start:]
}

func progressText(elapsed time.Duration, steps int64) string {
	unit := "steps"
	if steps == 1 {
		unit = "step"
	}
	return fmt.Sprintf("Working %ds · %d %s", int64(elapsed.Seconds()), steps, unit)
}

func (r *Runtime) refreshProgress(ctx context.Context, chatID int64, messageID int, progress *turnProgress, stop <-chan struct{}, stopped chan<- struct{}) {
	defer close(stopped)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			editCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := r.telegram.EditMessageText(editCtx, &tg.EditMessageTextParams{ChatID: chatID, MessageID: messageID, Text: r.progressText(progress.message(time.Since(progress.startedAt)))})
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Warn("update progress message", "bot", r.config.ID, "message", messageID, "error", r.redact(err.Error()))
			}
		}
	}
}

func (r *Runtime) deliverJob(ctx context.Context, job store.Job) error {
	if job.ProgressMessageID > 0 {
		requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
		_, err := r.telegram.DeleteMessage(requestCtx, &tg.DeleteMessageParams{ChatID: job.ChatID, MessageID: job.ProgressMessageID})
		cancel()
		if err != nil {
			slog.Warn("remove completed progress message", "bot", r.config.ID, "message", job.ProgressMessageID, "error", r.redact(err.Error()))
		}
	}
	validFiles := make([]bool, len(job.Files))
	answer := job.Answer
	for index, path := range job.Files {
		if _, err := r.resolveWorkspaceFile(path); err != nil {
			slog.Warn("skip generated file attachment", "bot", r.config.ID, "job", job.ID, "file", filepath.Base(path), "error", r.redact(err.Error()))
			answer += "\n\nCould not attach " + path + ". " + err.Error()
			continue
		}
		validFiles[index] = true
	}
	answer, documents := r.extractWorkspaceFileReferences(answer)
	textParts := telegramTextParts(answer)
	hasGeneratedFiles := false
	for _, valid := range validFiles {
		hasGeneratedFiles = hasGeneratedFiles || valid
	}
	if job.DeliveryTextParts > len(textParts) {
		return fmt.Errorf("delivery text progress %d exceeds reply parts %d", job.DeliveryTextParts, len(textParts))
	}
	if len(documents) > 0 {
		if !job.DeliveryRichDocumentsSent {
			requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
			var err error
			if job.DeliveryTextParts == 0 {
				err = r.sendRichReply(requestCtx, job.ChatID, answer, documents, r.mainKeyboard(ctx))
			} else {
				// Finish jobs that began delivery before file links and attachments
				// were combined into one Rich Message.
				err = r.sendRichDocuments(requestCtx, job.ChatID, documents, r.mainKeyboard(ctx))
			}
			cancel()
			if err != nil {
				return fmt.Errorf("send referenced files and reply: %w", err)
			}
			if job.DeliveryTextParts == 0 {
				if err := r.store.MarkRichReplyDelivered(ctx, job.ID, len(textParts)); err != nil {
					return fmt.Errorf("persist rich reply delivery: %w", err)
				}
			} else if err := r.store.MarkRichDocumentsDelivered(ctx, job.ID); err != nil {
				return fmt.Errorf("persist referenced files delivery: %w", err)
			}
		}
	} else {
		for index := job.DeliveryTextParts; index < len(textParts); index++ {
			params := telegramTextParams(ctx, r, job.ChatID, textParts[index], index == len(textParts)-1 && !hasGeneratedFiles)
			requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
			_, err := r.telegram.SendMessage(requestCtx, params)
			cancel()
			if err != nil {
				if params.ParseMode != "" && telegramParseError(err) {
					params.Text = textParts[index]
					params.ParseMode = ""
					requestCtx, cancel = context.WithTimeout(ctx, telegramDeliveryTimeout)
					_, retryErr := r.telegram.SendMessage(requestCtx, params)
					cancel()
					if retryErr == nil {
						err = nil
					} else {
						err = retryErr
					}
				}
				if err != nil {
					return fmt.Errorf("send reply text part %d: %w", index+1, err)
				}
			}
			if err := r.store.AdvanceDeliveryText(ctx, job.ID); err != nil {
				return fmt.Errorf("persist sent reply text part %d: %w", index+1, err)
			}
		}
		if !job.DeliveryRichDocumentsSent {
			if err := r.store.MarkRichDocumentsDelivered(ctx, job.ID); err != nil {
				return fmt.Errorf("persist referenced files delivery: %w", err)
			}
		}
	}
	if job.DeliveryFilesSent > len(job.Files) {
		return fmt.Errorf("delivery file progress %d exceeds file count %d", job.DeliveryFilesSent, len(job.Files))
	}
	for index := job.DeliveryFilesSent; index < len(job.Files); index++ {
		if validFiles[index] {
			requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
			err := r.sendWorkspaceFile(requestCtx, job.ChatID, job.Files[index])
			cancel()
			if err != nil {
				return fmt.Errorf("send generated file %q: %w", job.Files[index], err)
			}
		}
		if err := r.store.AdvanceDeliveryFiles(ctx, job.ID); err != nil {
			return fmt.Errorf("persist generated file delivery: %w", err)
		}
	}
	return r.store.MarkDelivered(ctx, job.ID)
}

func extractFileMarkers(answer string) (string, []string) {
	const prefix = "TGBOT_FILE:"
	lines := strings.Split(answer, "\n")
	kept := make([]string, 0, len(lines))
	files := make([]string, 0, 4)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, prefix) {
			kept = append(kept, line)
			continue
		}
		path := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		if path == "" || filepath.IsAbs(path) || path == "." || path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) {
			continue
		}
		if len(files) < 5 {
			files = append(files, path)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n")), files
}

func (r *Runtime) receiveFile(ctx context.Context, message *models.Message, updateID int64) (string, error) {
	const maxInputBytes = 20 << 20
	fileID := ""
	fileName := ""
	fileSize := int64(0)
	if message.Document != nil {
		fileID = message.Document.FileID
		fileName = filepath.Base(message.Document.FileName)
		fileSize = message.Document.FileSize
	} else if len(message.Photo) > 0 {
		photo := message.Photo[len(message.Photo)-1]
		fileID = photo.FileID
		fileName = fmt.Sprintf("photo-%d.jpg", updateID)
		fileSize = int64(photo.FileSize)
	}
	if fileID == "" {
		return "", errors.New("missing Telegram file identifier")
	}
	if fileSize > maxInputBytes {
		return "", errors.New("file exceeds the 20 MiB input limit")
	}
	if fileName == "" || fileName == "." || fileName == string(filepath.Separator) {
		fileName = fmt.Sprintf("upload-%d", updateID)
	}
	directory := filepath.Join(r.dataDir, "uploads")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	fileName = fmt.Sprintf("%d-%s", updateID, fileName)
	destination := filepath.Join(directory, fileName)
	if existing, err := os.Stat(destination); err == nil && existing.Size() <= maxInputBytes {
		return destination, nil
	}
	file, err := r.telegram.GetFile(ctx, &tg.GetFileParams{FileID: fileID})
	if err != nil {
		return "", fmt.Errorf("request Telegram file: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.telegram.FileDownloadLink(file), nil)
	if err != nil {
		return "", err
	}
	response, err := (&http.Client{Timeout: 2 * time.Minute}).Do(request)
	if err != nil {
		return "", fmt.Errorf("download Telegram file: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Telegram file download returned HTTP %d", response.StatusCode)
	}
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	written, copyErr := io.Copy(output, io.LimitReader(response.Body, maxInputBytes+1))
	closeErr := output.Close()
	if copyErr != nil {
		_ = os.Remove(destination)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(destination)
		return "", closeErr
	}
	if written > maxInputBytes {
		_ = os.Remove(destination)
		return "", errors.New("download exceeds the 20 MiB input limit")
	}
	return destination, nil
}

func (r *Runtime) sendWorkspaceFile(ctx context.Context, chatID int64, requested string) error {
	path, err := r.resolveWorkspaceFile(requested)
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = r.telegram.SendDocument(ctx, &tg.SendDocumentParams{ChatID: chatID, Document: &models.InputFileUpload{Filename: filepath.Base(path), Data: file}})
	return err
}

func (r *Runtime) resolveLinkedFile(requested string) (string, error) {
	if !filepath.IsAbs(requested) {
		return r.resolveWorkspaceFile(requested)
	}
	path, err := filepath.EvalSymlinks(requested)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("path must be a regular file")
	}
	if info.Size() > 49<<20 {
		return "", errors.New("file exceeds the 49 MiB Telegram limit")
	}
	return path, nil
}

func (r *Runtime) resolveWorkspaceFile(requested string) (string, error) {
	root, err := filepath.EvalSymlinks(r.config.Workspace)
	if err != nil {
		return "", err
	}
	path := requested
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("file must be inside the configured workspace")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("path must be a regular file")
	}
	if info.Size() > 49<<20 {
		return "", errors.New("file exceeds the 49 MiB Telegram limit")
	}
	return path, nil
}

func telegramTextParts(answer string) []string {
	if strings.TrimSpace(answer) == "" {
		return nil
	}
	parts := make([]string, 0, 1)
	for len(answer) > 0 {
		part, rest := splitTelegramText(answer, 4000)
		parts = append(parts, part)
		answer = rest
	}
	return parts
}

func telegramTextParams(ctx context.Context, runtime *Runtime, chatID int64, part string, showKeyboard bool) *tg.SendMessageParams {
	formatted, rendered := renderTelegramMarkdown(part)
	params := &tg.SendMessageParams{ChatID: chatID, Text: formatted}
	if rendered {
		params.ParseMode = models.ParseModeHTML
	}
	if showKeyboard {
		params.ReplyMarkup = runtime.mainKeyboard(ctx)
	}
	return params
}

func telegramParseError(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "can't parse entities") || strings.Contains(message, "unsupported start tag")
}

func splitTelegramText(text string, limit int) (string, string) {
	if limit <= 0 {
		return "", text
	}
	units := 0
	end := 0
	for offset := 0; offset < len(text); {
		char, width := utf8.DecodeRuneInString(text[offset:])
		charUnits := 1
		if char > 0xFFFF {
			charUnits = 2
		}
		if units+charUnits > limit {
			break
		}
		units += charUnits
		end = offset + width
		offset = end
	}
	if end == len(text) {
		return text, ""
	}
	if end == 0 {
		return "", text
	}
	return text[:end], text[end:]
}
