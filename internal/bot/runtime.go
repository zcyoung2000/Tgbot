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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"golang.org/x/time/rate"
	"tgbot/internal/config"
	"tgbot/internal/managerbot"
	"tgbot/internal/mcpserver"
	"tgbot/internal/provider"
	"tgbot/internal/provider/antigravity"
	"tgbot/internal/provider/claude"
	"tgbot/internal/provider/codebuddy"
	"tgbot/internal/provider/codex"
	"tgbot/internal/provider/pi"
	"tgbot/internal/scheduletool"
	"tgbot/internal/sendfile"
	"tgbot/internal/skill"
	"tgbot/internal/store"
	"tgbot/internal/transcribe"
	"tgbot/internal/tts"
)

type Runtime struct {
	config              config.BotConfig
	dataDir             string
	serviceDataDir      string
	configPath          string
	toolPath            string
	skillStore          *skill.Store
	globalSkills        *skill.Store
	transcriber         transcribe.Transcriber
	synthesizer         tts.Synthesizer
	globalUsageCaps     config.UsageCapsConfig
	globalLoopGuard     config.LoopGuardConfig
	staggerMu           sync.Mutex
	staggerUntil        map[string]time.Time
	catchUpStagger      time.Duration
	bgWg                sync.WaitGroup
	queue               chan store.Job
	scheduleWake        chan struct{}
	provider            provider.Provider
	providerKey         string
	providerMu          sync.Mutex
	controlMu           sync.Mutex
	control             controlMenuState
	laneMu              sync.Mutex
	activeMu            sync.Mutex
	activeJob           int64
	activeStartedAt     time.Time
	activeAction        string
	activeSteps         int64
	activeStop          context.CancelFunc
	activeStopReq       *atomic.Bool
	activeDone          chan struct{}
	activeSteerer       provider.Steerer
	webAppURL           string
	webAppMenuButton    bool
	eventsMu            sync.Mutex
	eventsClosed        bool
	eventSubs           map[chan LiveEvent]struct{}
	deliveryMu          sync.Mutex
	progressInterval    time.Duration
	turnTimeoutDur      time.Duration
	telegramRateMu      sync.Mutex
	telegramRate        map[int64]*chatRateState
	globalRateMu        sync.Mutex
	globalLimiter       *rate.Limiter
	privateRateInterval time.Duration
	groupRateInterval   time.Duration
	globalRateInterval  time.Duration
	langMu              sync.Mutex
	detectedLang        string
	mediaGroupMu        sync.Mutex
	mediaGroups         map[string]*mediaGroupBatch
	mediaGroupWindow    time.Duration
	queueReceiptsMu     sync.Mutex
	queueReceipts       map[int64]int
	jobDurMu            sync.Mutex
	jobDurationMs       map[int64]int64
	store               *store.Store
	telegram            *tg.Bot
	telegramID          int64
	httpClient          *http.Client
}

type mediaGroupItem struct {
	updateID    int64
	messageID   int
	chatID      int64
	caption     string
	filePath    string
	imgMime     string
	replyPrefix string
	replyImages []store.ImageAttachment
}

type mediaGroupBatch struct {
	timer *time.Timer
	items []mediaGroupItem
}

type chatRateState struct {
	mu           sync.Mutex
	limiter      *rate.Limiter
	blockedUntil time.Time
	finalWaiting atomic.Int64
}

var errProgressSuperseded = errors.New("progress update superseded by final delivery")

var createTelegramBot = func(token string, options ...tg.Option) (*tg.Bot, error) {
	return tg.New(token, options...)
}

const telegramDeliveryTimeout = 2 * time.Minute

func NewRuntime(cfg config.BotConfig, dataRoot, configPath string, opts ...RuntimeOption) (*Runtime, error) {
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
	if _, err := installTool(root, "tgbot-schedule"); err != nil {
		return nil, fmt.Errorf("install schedule management tool: %w", err)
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
	globalSkills, err := skill.NewStore(filepath.Join(dataRoot, "skills"))
	if err != nil {
		return nil, fmt.Errorf("initialize global Skills: %w", err)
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
	agyHome := ""
	if selected == "antigravity" {
		agyAccountID = selectedAntigravityAccount(context.Background(), s)
		if agyAccountID != "" {
			resolvedHome, homeErr := antigravity.ProfileDirectory(serviceDataDir, agyAccountID)
			if homeErr != nil {
				slog.Warn("selected Antigravity account unavailable; falling back to CLI default", "bot", cfg.ID, "account", agyAccountID, "error", homeErr)
				_ = s.DeleteState(context.Background(), "selected_antigravity_account")
				agyAccountID = ""
			} else {
				agyHome = resolvedHome
			}
		}
	}
	providerInstance, err := newProviderForAccount(selected, root, serviceDataDir, agyAccountID)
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
	r := &Runtime{
		config:              cfg,
		dataDir:             root,
		serviceDataDir:      serviceDataDir,
		configPath:          configPath,
		toolPath:            toolPath,
		skillStore:          skillStore,
		globalSkills:        globalSkills,
		transcriber:         transcribe.FromEnv(),
		synthesizer:         tts.FromEnv(),
		catchUpStagger:      15 * time.Second,
		queue:               make(chan store.Job, 128),
		scheduleWake:        make(chan struct{}, 1),
		provider:            providerInstance,
		providerKey:         runtimeProviderKey(selected, agyAccountID),
		store:               s,
		privateRateInterval: 1100 * time.Millisecond,
		groupRateInterval:   3100 * time.Millisecond,
		globalRateInterval:  35 * time.Millisecond,
		globalLimiter:       rate.NewLimiter(rate.Every(35*time.Millisecond), 1),
		httpClient:          &http.Client{Timeout: telegramDeliveryTimeout},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	telegram, err := createTelegramBot(cfg.Token(), tg.WithSkipGetMe(), tg.WithHTTPClient(time.Minute, &http.Client{Timeout: telegramDeliveryTimeout}), tg.WithWorkers(4), tg.WithDefaultHandler(r.handleUpdate), tg.WithErrorsHandler(func(err error) {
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
	if err := configureTelegramMenu(ctx, telegram, cfg.OwnerID, r.webAppURL, r.webAppMenuButton); err != nil {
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
	r.mediaGroupMu.Lock()
	for k, batch := range r.mediaGroups {
		if batch.timer != nil {
			batch.timer.Stop()
		}
		delete(r.mediaGroups, k)
	}
	r.mediaGroupMu.Unlock()
	r.eventsMu.Lock()
	r.eventsClosed = true
	for ch := range r.eventSubs {
		close(ch)
	}
	r.eventSubs = nil
	r.eventsMu.Unlock()
	r.providerMu.Lock()
	_ = r.provider.Stop()
	r.providerMu.Unlock()
	r.bgWg.Wait()
	_ = r.store.Close()
}

func newProviderForAccount(name, botDataDir, serviceDataDir, agyAccountID string) (provider.Provider, error) {
	name = provider.CanonicalName(name)
	command := map[string]string{"codex": "codex", "claude": "claude", "codebuddy": "codebuddy", "pi": "pi", "antigravity": "agy"}[name]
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
	case "codebuddy":
		return codebuddy.New(), nil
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
	case "codebuddy":
		// CodeBuddy has no non-interactive authentication-status command.
		// Its headless turn reports login errors without blocking runtime setup.
		return nil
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
		var exitErr *exec.ExitError
		if name == "codex" && errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && codex.HasAPIConfiguration() {
			return nil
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
	_, interrupted, err := r.store.RecoverInterrupted(ctx)
	if err != nil {
		slog.Error("recover interrupted turns", "bot", r.config.ID, "error", err)
	}
	for _, job := range interrupted {
		if job.ProgressMessageID > 0 {
			_ = r.telegramRequest(ctx, job.ChatID, func(requestCtx context.Context) error {
				_, err := r.telegram.DeleteMessage(requestCtx, &tg.DeleteMessageParams{ChatID: job.ChatID, MessageID: job.ProgressMessageID})
				return err
			})
		}
		message := "The previous task was interrupted by a service restart and could not be resumed safely. Send a new message if you want to retry it."
		if job.RecoveryCount >= store.MaxAutomaticRecoveries {
			message = "The previous task was interrupted repeatedly and reached the automatic resume limit. Send a new message if you want to retry it."
		}
		_, sendErr := r.sendRichMessage(ctx, job.ChatID, plainRichMessage(message), nil)
		if sendErr != nil {
			slog.Warn("notify interrupted turn", "bot", r.config.ID, "job", job.ID, "error", r.redact(sendErr.Error()))
		}
	}
	r.retryUndeliveredJobs(ctx)
	queued, err := r.store.QueuedJobs(ctx)
	if err != nil {
		slog.Error("recover queued turns", "bot", r.config.ID, "error", err)
	}
	undelivered, _ := r.store.UndeliveredJobs(ctx)
	r.cleanupOldUploads(queued, undelivered)
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); r.processQueue(ctx) }()
	deliveryDone := make(chan struct{})
	go r.runDeliveryRecovery(ctx, deliveryDone)
	schedulerDone := make(chan struct{})
	go r.runScheduler(ctx, schedulerDone)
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
	<-schedulerDone
	<-workerDone
	<-deliveryDone
	slog.Info("Telegram bot stopped", "id", r.config.ID)
}

func (r *Runtime) handleUpdate(ctx context.Context, _ *tg.Bot, update *models.Update) {
	if update.CallbackQuery != nil {
		r.handleCallbackQuery(ctx, update.CallbackQuery)
		return
	}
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
	r.observeUserLang(ctx, m.From.LanguageCode)
	lang := r.chatLang(ctx)
	text := strings.TrimSpace(m.Text)
	if text == "" {
		text = strings.TrimSpace(m.Caption)
	}
	hasMedia := m.Document != nil || len(m.Photo) > 0
	var images []store.ImageAttachment
	var singleFilePath, singleImgMime string
	if hasMedia {
		path, imgMime, fileErr := r.receiveFileWithMime(ctx, m, update.ID)
		if fileErr != nil {
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("I could not receive that file: "+r.redact(fileErr.Error())), nil)
			return
		}
		singleFilePath, singleImgMime = path, imgMime
		if imgMime != "" {
			images = append(images, store.ImageAttachment{Path: path, MimeType: imgMime})
		}
		if text != "" {
			text += "\n\n"
		}
		text += "Please inspect this file and use it as context: " + path
	}
	if !hasMedia && (m.Voice != nil || m.Audio != nil) {
		if r.transcriber == nil {
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Voice/audio transcription is not configured. Set TGBOT_STT_PROVIDER (or OPENAI_API_KEY / local whisper-cli / mlx_whisper) to enable it."), nil)
			return
		}
		audioPath, audioErr := r.receiveAudioFile(ctx, m, update.ID)
		if audioErr != nil {
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("I could not receive that audio file: "+r.redact(audioErr.Error())), nil)
			return
		}
		transcribeCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		transcript, trErr := r.transcriber.Transcribe(transcribeCtx, audioPath)
		cancel()
		if trErr != nil {
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Could not transcribe audio: "+r.redact(trErr.Error())), nil)
			return
		}
		transcript = strings.TrimSpace(transcript)
		if transcript == "" {
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("The audio transcript was empty."), nil)
			return
		}
		_, _ = r.sendRichMessageWithReply(ctx, m.Chat.ID, m.ID, true, plainRichMessage(chatText(lang, "voice.transcript", shortLabel(transcript, 400))), nil)
		if text != "" {
			text += "\n\n"
		}
		text += "[Voice transcript]: " + transcript
		hasMedia = true
	}
	if hasMedia && m.MediaGroupID != "" && singleFilePath != "" {
		replyPrefix, replyImages := r.extractQuotedContext(ctx, m)
		r.bufferMediaGroupItem(m.Chat.ID, m.MediaGroupID, mediaGroupItem{
			updateID:    update.ID,
			messageID:   m.ID,
			chatID:      m.Chat.ID,
			caption:     strings.TrimSpace(m.Caption),
			filePath:    singleFilePath,
			imgMime:     singleImgMime,
			replyPrefix: replyPrefix,
			replyImages: replyImages,
		})
		return
	}
	if text == "" {
		if m.Video != nil || m.Animation != nil || m.Sticker != nil || m.VideoNote != nil || m.PaidMedia != nil {
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("This media type is not supported yet. Send a document, photo, voice/audio message, or text message."), nil)
			return
		}
		return
	}
	if !hasMedia && r.handleControlText(ctx, m.Chat.ID, text) {
		return
	}
	if !hasMedia && strings.HasPrefix(text, "/") {
		r.clearControlState()
		fields := strings.Fields(text)
		command := normalizeSlashCommand(fields[0])
		switch command {
		case "/start", "/help":
			r.clearLegacyReplyKeyboardOnce(ctx, m.Chat.ID)
			selected, model := r.selection(ctx)
			reply := chatText(lang, "menu.ready", r.providerDisplayName(ctx, selected), modelLabel(model))
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(reply), r.mainKeyboard(ctx))
			return
		case "/menu":
			r.clearLegacyReplyKeyboardOnce(ctx, m.Chat.ID)
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "menu.controls")), r.mainKeyboard(ctx))
			return
		case "/panel":
			if r.webAppURL == "" {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Dashboard public URL is not configured. Set webApp.publicUrl (HTTPS) in bots.json to open the Telegram Mini App."), nil)
				return
			}
			markup := models.InlineKeyboardMarkup{
				InlineKeyboard: [][]models.InlineKeyboardButton{
					{{Text: "Open Dashboard", WebApp: &models.WebAppInfo{URL: r.webAppURL}}},
				},
			}
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Open the Bot dashboard:"), markup)
			return
		case "/status":
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(r.formatStatus(ctx)), r.mainKeyboard(ctx))
			return
		case "/queue":
			if len(fields) == 3 && strings.EqualFold(fields[1], "cancel") {
				var jobID int64
				if _, scanErr := fmt.Sscanf(fields[2], "%d", &jobID); scanErr != nil || jobID <= 0 {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Usage: /queue cancel <job-id>"), nil)
					return
				}
				cancelled, cancelErr := r.store.CancelQueuedJob(ctx, jobID)
				if cancelErr != nil {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Could not cancel job."), nil)
					return
				}
				if !cancelled {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(fmt.Sprintf("Job #%d is not queued.", jobID)), nil)
					return
				}
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(fmt.Sprintf("Cancelled queued job #%d.", jobID)), nil)
				return
			}
			view, markup := r.queueView(ctx)
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(view), markup)
			return
		case "/usage":
			period := ""
			if len(fields) > 1 {
				period = fields[1]
			}
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(r.formatUsage(ctx, period)), r.mainKeyboard(ctx))
			return
		case "/schedule":
			r.handleScheduleCommand(ctx, m.Chat.ID, text)
			return
		case "/stop":
			if !r.requestStopJob(0) {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "task.stop_none")), nil)
				return
			}
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "task.stop_req")), nil)
			return
		case "/provider":
			if len(fields) == 1 {
				r.showProviderMenu(ctx, m.Chat.ID)
				return
			}
			targetProvider := provider.CanonicalName(fields[1])
			if targetProvider == "" {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Unsupported provider. Use /provider to view installed providers."), r.mainKeyboard(ctx))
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
			if len(fields) < 2 {
				r.showModelMenu(ctx, m.Chat.ID)
				return
			}
			selected, _ := r.selection(ctx)
			accountID := ""
			if selected == "antigravity" {
				accountID = r.safeAntigravityAccount(ctx)
			}
			if len(fields) == 2 && fields[1] == "default" {
				if err := r.store.DeleteState(ctx, modelStateKey(selected, accountID)); err != nil {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Could not reset model selection."), nil)
					return
				}
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Using the provider's default model."), r.mainKeyboard(ctx))
				return
			}
			targetModel := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
			if len([]rune(targetModel)) > 128 || strings.ContainsAny(targetModel, "\r\n") {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Model ID must be at most 128 characters on one line. Try again."), r.mainKeyboard(ctx))
				return
			}
			if err := r.store.SetState(ctx, modelStateKey(selected, accountID), targetModel); err != nil {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Could not save model selection."), nil)
				return
			}
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Model updated for the next turn."), r.mainKeyboard(ctx))
			return
		case "/clear", "/reset":
			reset := command == "/reset"
			if len(fields) > 1 && strings.EqualFold(fields[1], "confirm") {
				response, err := r.clearConversation(ctx, reset)
				if err != nil {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Could not clear conversation state."), nil)
					return
				}
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(response), nil)
				return
			}
			promptKey := "clear.confirm"
			btnKey := "btn.confirm_clear"
			cbData := cbClearConfirm
			if reset {
				promptKey = "reset.confirm"
				btnKey = "btn.confirm_reset"
				cbData = cbResetConfirm
			}
			markup := models.InlineKeyboardMarkup{
				InlineKeyboard: [][]models.InlineKeyboardButton{
					{
						{Text: chatText(lang, btnKey), CallbackData: cbData},
						{Text: chatText(lang, "btn.cancel"), CallbackData: cbCancelConfirm},
					},
				},
			}
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, promptKey)), markup)
			return
		case "/skills":
			r.showSkillsMenu(ctx, m.Chat.ID)
			return
		case "/skill":
			if len(fields) < 2 {
				r.showSkillsMenu(ctx, m.Chat.ID)
				return
			}
			skillName := fields[1]
			lib, libErr := r.skillLibrary(ctx)
			if libErr != nil {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Could not load skills: "+libErr.Error()), nil)
				return
			}
			doc, getErr := lib.Get(skillName)
			if getErr != nil {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "skills.not_found", skillName)), nil)
				return
			}
			if lib.Disabled[skillName] {
				markup := models.InlineKeyboardMarkup{
					InlineKeyboard: [][]models.InlineKeyboardButton{
						{{Text: chatText(lang, "btn.enable_skill", skillName), CallbackData: cbSkillEnable + skillName}},
					},
				}
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "skills.disabled", skillName)), markup)
				return
			}
			rest := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
			skillPrompt := strings.TrimSpace(strings.TrimPrefix(rest, skillName))
			if skillPrompt == "" {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "skills.hint", doc.Name, doc.Source, doc.Description, doc.Name)), nil)
				return
			}
			skillDir := r.serviceDataDir
			if doc.Source == "bot" {
				skillDir = r.dataDir
			}
			skillPath := filepath.Join(skillDir, "skills", doc.Name, "SKILL.md")
			replyPrefix, replyImages := r.extractQuotedContext(ctx, m)
			combined := fmt.Sprintf("[Explicit Skill Request: Prioritize and follow skill %q (%s).]\n\n%s%s", doc.Name, skillPath, replyPrefix, skillPrompt)
			r.enqueueOrSteerTurn(ctx, update.ID, m.Chat.ID, m.ID, combined, replyImages)
			return
		case "/summary":
			if len(fields) == 1 || strings.EqualFold(fields[1], "status") {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "summary.status", r.turnSummaryEnabled(ctx))), nil)
				return
			}
			switch strings.ToLower(fields[1]) {
			case "on", "true", "1":
				_ = r.SetTurnSummary(ctx, true)
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "summary.on")), nil)
			case "off", "false", "0":
				_ = r.SetTurnSummary(ctx, false)
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "summary.off")), nil)
			default:
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "summary.status", r.turnSummaryEnabled(ctx))), nil)
			}
			return
		case "/lang":
			if len(fields) == 1 {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(lang, "lang.status", r.ChatLangMode(ctx), lang)), nil)
				return
			}
			targetLang := strings.ToLower(strings.TrimSpace(fields[1]))
			if err := r.SetChatLang(ctx, targetLang); err != nil {
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Usage: /lang auto|zh|en"), nil)
				return
			}
			newLang := r.chatLang(ctx)
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(chatText(newLang, "lang.updated", targetLang)), nil)
			return
		case "/memory":
			if len(fields) >= 3 && strings.EqualFold(fields[1], "auto") {
				switch strings.ToLower(fields[2]) {
				case "on", "true", "1":
					_ = r.SetAutoMemory(ctx, true)
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Auto memory capture enabled."), nil)
				case "off", "false", "0":
					_ = r.SetAutoMemory(ctx, false)
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Auto memory capture disabled."), nil)
				default:
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Usage: /memory auto on|off"), nil)
				}
				return
			}
			if len(fields) > 1 && fields[1] == "add" {
				rest := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
				entry := strings.TrimSpace(strings.TrimPrefix(rest, "add"))
				if entry == "" || len([]rune(entry)) > 4000 {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Usage: /memory add <durable fact or preference, up to 4000 characters>"), nil)
					return
				}
				r.saveMemoryRevision(ctx, "telegram")
				file, err := os.OpenFile(filepath.Join(r.dataDir, "MEMORY.md"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
				if err == nil {
					_, err = fmt.Fprintf(file, "\n- %s\n", strings.ReplaceAll(entry, "\n", " "))
					closeErr := file.Close()
					if err == nil {
						err = closeErr
					}
				}
				if err != nil {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Could not update memory: "+err.Error()), nil)
				} else {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Memory updated."), nil)
				}
				return
			}
			_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(fmt.Sprintf("Long-term memory file: %s\nAuto capture: %t\nCommands: /memory add <text>, /memory auto on|off", filepath.Join(r.dataDir, "MEMORY.md"), r.autoMemoryEnabled(ctx))), nil)
			return
		case "/voice":
			if len(fields) == 1 || strings.EqualFold(fields[1], "status") {
				backend := "disabled (set TGBOT_TTS_PROVIDER)"
				if r.synthesizer != nil {
					backend = r.synthesizer.Name()
				}
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage(fmt.Sprintf("Voice reply: %t\nTTS backend: %s\nUsage: /voice on|off", r.voiceReplyEnabled(ctx), backend)), nil)
				return
			}
			switch strings.ToLower(fields[1]) {
			case "on", "true", "1":
				if r.synthesizer == nil {
					_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("TTS is not configured. Set TGBOT_TTS_PROVIDER (openai, fish, or macos) first."), nil)
					return
				}
				_ = r.SetVoiceReply(ctx, true)
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Voice replies enabled ("+r.synthesizer.Name()+")."), nil)
			case "off", "false", "0":
				_ = r.SetVoiceReply(ctx, false)
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Voice replies disabled."), nil)
			default:
				_, _ = r.sendRichMessage(ctx, m.Chat.ID, plainRichMessage("Usage: /voice [on|off|status]"), nil)
			}
			return
		}
	}
	replyPrefix, replyImages := r.extractQuotedContext(ctx, m)
	if replyPrefix != "" {
		text = replyPrefix + text
	}
	if len(replyImages) > 0 {
		images = append(replyImages, images...)
	}
	r.enqueueOrSteerTurn(ctx, update.ID, m.Chat.ID, m.ID, text, images)
}

func (r *Runtime) isTurnActive() bool {
	r.activeMu.Lock()
	active := r.activeJob != 0
	r.activeMu.Unlock()
	return active
}

func (r *Runtime) extractQuotedContext(ctx context.Context, m *models.Message) (string, []store.ImageAttachment) {
	if m == nil || m.ReplyToMessage == nil {
		return "", nil
	}
	rm := m.ReplyToMessage
	role := "user"
	if rm.From != nil && ((r.telegramID > 0 && rm.From.ID == r.telegramID) || rm.From.IsBot) {
		role = "assistant"
	}
	quoted := strings.TrimSpace(rm.Text)
	if quoted == "" {
		quoted = strings.TrimSpace(rm.Caption)
	}
	var quotedImages []store.ImageAttachment
	var fileNote string
	if rm.Document != nil || len(rm.Photo) > 0 {
		if path, imgMime, err := r.receiveFileWithMime(ctx, rm, -int64(rm.ID)); err == nil {
			if imgMime != "" {
				quotedImages = append(quotedImages, store.ImageAttachment{Path: path, MimeType: imgMime})
			}
			fileNote = "Attached file: " + path
		}
	}
	if quoted == "" && fileNote == "" {
		return "", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Quoted %s message]:\n", role)
	if quoted != "" {
		b.WriteString(truncateHead(quoted, 2000))
		b.WriteByte('\n')
	}
	if fileNote != "" {
		b.WriteString(fileNote)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.String(), quotedImages
}

func (r *Runtime) bufferMediaGroupItem(chatID int64, groupID string, item mediaGroupItem) {
	key := fmt.Sprintf("%d:%s", chatID, groupID)
	window := r.mediaGroupWindow
	if window <= 0 {
		window = 700 * time.Millisecond
	}
	r.mediaGroupMu.Lock()
	if r.mediaGroups == nil {
		r.mediaGroups = make(map[string]*mediaGroupBatch)
	}
	batch := r.mediaGroups[key]
	if batch == nil {
		batch = &mediaGroupBatch{}
		r.mediaGroups[key] = batch
	}
	batch.items = append(batch.items, item)
	if batch.timer != nil {
		batch.timer.Stop()
	}
	batch.timer = time.AfterFunc(window, func() {
		r.bgWg.Add(1)
		defer r.bgWg.Done()
		r.flushMediaGroup(key)
	})
	r.mediaGroupMu.Unlock()
}

func (r *Runtime) flushMediaGroup(key string) {
	r.mediaGroupMu.Lock()
	batch := r.mediaGroups[key]
	delete(r.mediaGroups, key)
	r.mediaGroupMu.Unlock()
	if batch == nil || len(batch.items) == 0 {
		return
	}
	sort.Slice(batch.items, func(i, j int) bool {
		return batch.items[i].messageID < batch.items[j].messageID
	})
	first := batch.items[0]
	var captions []string
	var paths []string
	var images []store.ImageAttachment
	var replyPrefix string
	for _, it := range batch.items {
		if replyPrefix == "" && it.replyPrefix != "" {
			replyPrefix = it.replyPrefix
			images = append(images, it.replyImages...)
		}
		if it.caption != "" {
			captions = append(captions, it.caption)
		}
		if it.filePath != "" {
			paths = append(paths, it.filePath)
		}
		if it.imgMime != "" {
			images = append(images, store.ImageAttachment{Path: it.filePath, MimeType: it.imgMime})
		}
	}
	var text strings.Builder
	if replyPrefix != "" {
		text.WriteString(replyPrefix)
	}
	if len(captions) > 0 {
		text.WriteString(strings.Join(captions, "\n"))
		text.WriteString("\n\n")
	}
	if len(paths) == 1 {
		text.WriteString("Please inspect this file and use it as context: " + paths[0])
	} else {
		fmt.Fprintf(&text, "Please inspect these %d attached files and use them as context:\n", len(paths))
		for _, p := range paths {
			text.WriteString("- " + p + "\n")
		}
	}
	r.enqueueOrSteerTurn(context.Background(), first.updateID, first.chatID, first.messageID, strings.TrimSpace(text.String()), images)
}

func (r *Runtime) enqueueOrSteerTurn(ctx context.Context, updateID int64, chatID int64, messageID int, text string, images []store.ImageAttachment) {
	lang := r.chatLang(ctx)
	job, inserted, err := r.store.EnqueueWithImages(ctx, updateID, chatID, messageID, text, images)
	if err != nil {
		slog.Error("persist incoming message", "bot", r.config.ID, "error", err)
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("I could not save this message. Please try again."), nil)
		return
	}
	if !inserted {
		return
	}
	if steered, outcome := r.trySteer(ctx, job); steered {
		message := chatText(lang, "steer.accepted")
		if outcome == provider.SteerIndeterminate {
			message = chatText(lang, "steer.indeterminate")
		}
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(message), nil)
		return
	}
	busy := r.isTurnActive() || len(r.queue) > 0
	select {
	case r.queue <- job:
		r.publishEvent(LiveEvent{Type: "queue_update", JobID: job.ID, Message: "Task queued"})
		if busy && r.telegram != nil {
			pos := 1
			if metrics, mErr := r.store.Metrics(ctx); mErr == nil && metrics.QueuedCount > 0 {
				pos = metrics.QueuedCount
			}
			markup := models.InlineKeyboardMarkup{
				InlineKeyboard: [][]models.InlineKeyboardButton{
					{{Text: chatText(lang, "btn.cancel"), CallbackData: cbQueueCancel + strconv.FormatInt(job.ID, 10)}},
				},
			}
			if sent, sErr := r.sendRichMessage(ctx, chatID, plainRichMessage(chatText(lang, "queue.receipt", pos)), markup); sErr == nil && sent != nil && sent.ID > 0 {
				r.queueReceiptsMu.Lock()
				if r.queueReceipts == nil {
					r.queueReceipts = make(map[int64]int)
				}
				r.queueReceipts[job.ID] = sent.ID
				r.queueReceiptsMu.Unlock()
			}
		}
	case <-ctx.Done():
	}
}

func (r *Runtime) trySteer(ctx context.Context, job store.Job) (bool, provider.SteerOutcome) {
	r.activeMu.Lock()
	steerer := r.activeSteerer
	active := r.activeJob != 0
	r.activeMu.Unlock()
	if !active || steerer == nil {
		return false, provider.SteerRefused
	}
	started, err := r.store.BeginSteer(ctx, job.ID)
	if err != nil {
		slog.Error("reserve incoming steer", "bot", r.config.ID, "job", job.ID, "error", err)
		return false, provider.SteerRefused
	}
	if !started {
		return false, provider.SteerRefused
	}
	steerCtx, steerCancel := context.WithTimeout(ctx, 5*time.Second)
	outcome := steerer.Steer(steerCtx, job.Text)
	steerCancel()
	if outcome != provider.SteerAccepted && outcome != provider.SteerRefused && outcome != provider.SteerIndeterminate {
		slog.Error("provider returned invalid steer outcome", "bot", r.config.ID, "job", job.ID, "outcome", outcome)
		outcome = provider.SteerIndeterminate
	}
	resolveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = r.store.ResolveSteer(resolveCtx, job.ID, string(outcome))
	cancel()
	if err != nil {
		slog.Error("resolve incoming steer", "bot", r.config.ID, "job", job.ID, "outcome", outcome, "error", err)
		return true, provider.SteerIndeterminate
	}
	return outcome != provider.SteerRefused, outcome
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
			if job.RecoveryCount > 0 {
				delay := time.Duration(1<<job.RecoveryCount) * time.Second
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
			selected, model := r.selection(ctx)
			agyAccountID := ""
			if job.RecoveryCount > 0 {
				selected, model, agyAccountID = job.RecoveryProvider, job.RecoveryModel, job.RecoveryAccountID
				if selected == "antigravity" && agyAccountID != "" {
					if _, err := antigravity.ProfileDirectory(r.serviceDataDir, agyAccountID); err != nil {
						slog.Warn("recovery Antigravity account unavailable; falling back to CLI default", "bot", r.config.ID, "account", agyAccountID, "error", err)
						agyAccountID = ""
					}
				}
			} else if selected == "antigravity" {
				agyAccountID = r.safeAntigravityAccount(ctx)
			}
			if job.ModelOverride != "" && job.RecoveryCount == 0 {
				model = job.ModelOverride
			}
			if blocked, capMsg := r.checkUsageCapBeforeTurn(ctx, job); blocked {
				r.laneMu.Lock()
				started, startErr := r.store.StartJobWithRecovery(ctx, job.ID, selected, model, agyAccountID, nil)
				r.laneMu.Unlock()
				if startErr == nil && started {
					r.finishJob(ctx, job, "Usage cap reached: "+capMsg, nil, nil, "failed", capMsg, "", nil)
				}
				continue
			}
			var recoveryCursor json.RawMessage
			if job.Isolated {
				recoveryCursor = nil
			} else if job.RecoveryCount > 0 {
				recoveryCursor = job.RecoveryCursor
			} else if found, stateErr := r.store.GetState(ctx, providerCursorKey(selected, agyAccountID), &recoveryCursor); stateErr != nil {
				slog.Warn("read provider cursor before turn", "bot", r.config.ID, "provider", selected, "error", stateErr)
			} else if !found {
				recoveryCursor = nil
			}
			r.laneMu.Lock()
			started, err := r.store.StartJobWithRecovery(ctx, job.ID, selected, model, agyAccountID, recoveryCursor)
			if err != nil {
				r.laneMu.Unlock()
				slog.Error("mark turn running", "bot", r.config.ID, "job", job.ID, "error", err)
				continue
			}
			if !started {
				r.laneMu.Unlock()
				continue
			}
			turnTimeout := r.turnTimeout()
			turnCtx, turnCancel := context.WithTimeout(ctx, turnTimeout)
			stopReq := &atomic.Bool{}
			r.activeMu.Lock()
			r.activeJob, r.activeStartedAt, r.activeAction, r.activeSteps, r.activeStop, r.activeStopReq, r.activeDone = job.ID, time.Now(), "Starting", 0, turnCancel, stopReq, make(chan struct{})
			r.activeMu.Unlock()
			r.laneMu.Unlock()
			r.publishEvent(LiveEvent{Type: "turn_start", JobID: job.ID, Status: "running", Message: shortLabel(job.Text, 80)})
			if receiptID := r.popQueueReceipt(job.ID); receiptID > 0 && r.telegram != nil {
				_ = r.telegramRequest(ctx, job.ChatID, func(requestCtx context.Context) error {
					_, delErr := r.telegram.DeleteMessage(requestCtx, &tg.DeleteMessageParams{ChatID: job.ChatID, MessageID: receiptID})
					return delErr
				})
			}
			turnStartedAt := time.Now()
			r.sendTypingAction(turnCtx, job.ChatID)
			job.RecoveryProvider, job.RecoveryModel, job.RecoveryAccountID, job.RecoveryCursor = selected, model, agyAccountID, recoveryCursor
			slog.Info("turn started", "bot", r.config.ID, "job", job.ID, "update", job.UpdateID, "provider", selected)
			if err := r.ensureProvider(selected, agyAccountID); err != nil {
				safeError := r.redact(err.Error())
				slog.Error("select provider", "bot", r.config.ID, "error", safeError)
				turnCancel()
				r.finishJob(ctx, job, "Error: "+safeError, nil, nil, "failed", safeError, "", nil)
				r.clearActive(job.ID)
				continue
			}
			r.providerMu.Lock()
			steerer, _ := r.provider.(provider.Steerer)
			r.providerMu.Unlock()
			r.activeMu.Lock()
			if r.activeJob == job.ID {
				r.activeSteerer = steerer
			}
			r.activeMu.Unlock()
			lang := r.chatLang(ctx)
			progressState := &turnProgress{startedAt: turnStartedAt, lang: lang, modelLabel: model}
			initialText := r.progressText(progressState.message(0))
			progressMessage := progressRichMessage(initialText)
			progressMarkup := stopProgressMarkup(job.ID, chatText(lang, "btn.stop"))
			progressMessageID := job.ProgressMessageID
			var progressErr error
			if job.RecoveryCount > 0 && progressMessageID > 0 {
				progressErr = r.telegramProgressRequest(ctx, job.ChatID, func(requestCtx context.Context) error {
					_, editErr := r.telegram.EditMessageText(requestCtx, &tg.EditMessageTextParams{ChatID: job.ChatID, MessageID: progressMessageID, RichMessage: &progressMessage, ReplyMarkup: progressMarkup})
					return editErr
				})
				if progressErr != nil && errors.Is(progressErr, tg.ErrorBadRequest) {
					plainMsg := plainRichMessage(initialText)
					progressErr = r.telegramProgressRequest(ctx, job.ChatID, func(requestCtx context.Context) error {
						_, editErr := r.telegram.EditMessageText(requestCtx, &tg.EditMessageTextParams{ChatID: job.ChatID, MessageID: progressMessageID, RichMessage: &plainMsg, ReplyMarkup: progressMarkup})
						return editErr
					})
				}
			}
			if progressMessageID == 0 || progressErr != nil {
				progress, sendErr := r.sendProgressMessage(ctx, job.ChatID, progressMessage, progressMarkup)
				if sendErr != nil && errors.Is(sendErr, tg.ErrorBadRequest) {
					progress, sendErr = r.sendProgressMessage(ctx, job.ChatID, plainRichMessage(initialText), progressMarkup)
				}
				progressErr = sendErr
				if sendErr == nil {
					progressMessageID = progress.ID
					if job.RecoveryCount > 0 && job.ProgressMessageID > 0 {
						_ = r.telegramRequest(ctx, job.ChatID, func(requestCtx context.Context) error {
							_, deleteErr := r.telegram.DeleteMessage(requestCtx, &tg.DeleteMessageParams{ChatID: job.ChatID, MessageID: job.ProgressMessageID})
							return deleteErr
						})
					}
				}
			}
			var stopProgress chan struct{}
			var progressStopped chan struct{}
			if progressErr == nil {
				job.ProgressMessageID = progressMessageID
				if err := r.store.SetProgressMessage(ctx, job.ID, progressMessageID); err != nil {
					slog.Warn("persist progress message id", "bot", r.config.ID, "job", job.ID, "error", err)
				}
				stopProgress = make(chan struct{})
				progressStopped = make(chan struct{})
				go r.refreshProgress(turnCtx, job.ID, job.ChatID, progressMessageID, progressState, stopProgress, progressStopped)
			} else {
				slog.Warn("send progress message", "bot", r.config.ID, "job", job.ID, "error", r.redact(progressErr.Error()))
			}
			unattended := job.Source == "schedule" || job.Source == "webhook"
			var loopReason atomic.Value
			guard := newLoopGuard(r.effectiveLoopGuard(), unattended, func(note string) {
				r.activeMu.Lock()
				st := r.activeSteerer
				r.activeMu.Unlock()
				if st != nil {
					steerCtx, steerCancel := context.WithTimeout(turnCtx, 5*time.Second)
					_ = st.Steer(steerCtx, note)
					steerCancel()
				}
				r.publishEvent(LiveEvent{Type: "status", JobID: job.ID, Action: "Loop guard steer", Message: note})
			}, func(reason string) {
				loopReason.Store(reason)
				turnCancel()
			})
			answer, cursor, usage, turnErr := r.handleMessage(turnCtx, job, selected, model, agyAccountID, func(event provider.Event) {
				progressState.observe(event)
				guard.observe(event)
				action := progressAction(event.Tool)
				if event.Kind == "status" {
					if st := progressStatus(event.Text); st != "" {
						action = st
					}
				}
				steps := progressState.steps.Load()
				r.activeMu.Lock()
				if r.activeJob == job.ID {
					if event.Kind == "tool" || event.Kind == "tool_done" || event.Kind == "status" {
						r.activeAction = action
					}
					r.activeSteps = steps
				}
				r.activeMu.Unlock()
				if event.Kind == "tool" || event.Kind == "tool_done" || event.Kind == "status" {
					r.publishEvent(LiveEvent{
						Type:       event.Kind,
						JobID:      job.ID,
						Tool:       event.Tool,
						Action:     action,
						Steps:      steps,
						ElapsedSec: max(int64(time.Since(progressState.startedAt).Seconds()), 0),
						Failed:     event.Failed,
					})
				}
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
			r.jobDurMu.Lock()
			if r.jobDurationMs == nil {
				r.jobDurationMs = make(map[int64]int64)
			}
			r.jobDurationMs[job.ID] = time.Since(turnStartedAt).Milliseconds()
			r.jobDurMu.Unlock()
			status, failure := "completed", ""
			files := []string(nil)
			if guard.wasStopped() {
				reason, _ := loopReason.Load().(string)
				if reason == "" {
					reason = "stopped by loop guard"
				}
				status, failure, answer = "failed", reason, "Error: "+reason
			} else if stopReq.Load() {
				status, failure, answer = "cancelled", "stopped by owner", chatText(lang, "task.stopped")
			} else if errors.Is(turnCtx.Err(), context.DeadlineExceeded) {
				failure = fmt.Sprintf("task timed out after %s", turnTimeout)
				status, answer = "failed", chatText(lang, "task.timed_out", turnTimeout)
			} else if turnCtx.Err() != nil {
				status, failure, answer = "cancelled", "stopped by owner", chatText(lang, "task.stopped")
			} else if turnErr != nil {
				var pe *provider.ProviderError
				if errors.As(turnErr, &pe) {
					failure = r.redact(pe.FriendlyMessage(selected))
				} else {
					failure = r.redact(turnErr.Error())
				}
				status, answer = "failed", "Error: "+failure
			} else {
				answer, files = extractFileMarkers(answer)
			}
			cursorKey := ""
			if turnErr == nil && turnCtx.Err() == nil && !job.Isolated {
				cursorKey = providerCursorKey(selected, agyAccountID)
			}
			turnCancel()
			if status == "completed" && job.SilentIfEmpty && isSilentReply(answer) {
				var usageJSON json.RawMessage
				if usage != nil {
					usageJSON, _ = json.Marshal(usage)
				}
				_ = r.store.MarkJobSilent(ctx, job.ID, job.TaskID, answer, usageJSON)
				if job.ProgressMessageID > 0 {
					_ = r.telegramRequest(ctx, job.ChatID, func(requestCtx context.Context) error {
						_, deleteErr := r.telegram.DeleteMessage(requestCtx, &tg.DeleteMessageParams{ChatID: job.ChatID, MessageID: job.ProgressMessageID})
						return deleteErr
					})
				}
				r.clearActive(job.ID)
				r.publishEvent(LiveEvent{Type: "turn_end", JobID: job.ID, Status: "silent", Message: job.TaskName})
				r.checkUsageCapAfterTurn(ctx)
				continue
			}
			deliveredAnswer := answer
			if status == "completed" && job.Isolated {
				if job.Source == "schedule" && job.TaskName != "" {
					deliveredAnswer = "[Schedule: " + job.TaskName + "]\n\n" + answer
				} else if job.Source == "webhook" && job.TaskName != "" {
					deliveredAnswer = "[Webhook: " + job.TaskName + "]\n\n" + answer
				}
			}
			r.finishJob(ctx, job, deliveredAnswer, files, usage, status, failure, cursorKey, cursor)
			r.clearActive(job.ID)
			if job.Source == "schedule" && job.TaskID != "" {
				n, until, shouldAlert, outcomeErr := r.store.RecordScheduledTaskOutcome(ctx, job.TaskID, status == "completed", answer, time.Now().UTC())
				if outcomeErr == nil && shouldAlert && r.telegram != nil && r.config.OwnerID > 0 {
					alertMsg := fmt.Sprintf("Schedule %q (%s) failed %d consecutive times and entered backoff until %s. Pause, fix, or resume it in /schedule or the Dashboard.", job.TaskName, job.TaskID, n, until)
					_, _ = r.sendRichMessage(ctx, r.config.OwnerID, plainRichMessage(alertMsg), nil)
				}
			}
			r.checkUsageCapAfterTurn(ctx)
			if status == "completed" && job.Source == "telegram" && !job.Isolated {
				r.maybeSendVoiceReply(ctx, job.ChatID, answer)
				r.maybeCaptureMemory(ctx, job.ChatID, job.Text, answer)
			}
			r.publishEvent(LiveEvent{Type: "turn_end", JobID: job.ID, Status: status, Message: shortLabel(failure, 120)})
		}
	}
}

func (r *Runtime) handleMessage(ctx context.Context, item store.Job, selected, model, agyAccountID string, onEvent func(provider.Event)) (string, json.RawMessage, *provider.Usage, error) {
	startedAt := time.Now()
	var boundedHistory string
	var cursor json.RawMessage
	if !item.Isolated {
		summary, history, err := r.store.ContextForJob(ctx, item, 20)
		if err != nil {
			return "", nil, nil, err
		}
		var contextText strings.Builder
		if summary != "" {
			fmt.Fprintf(&contextText, "Earlier conversation summary:\n%s\n", summary)
		}
		for _, message := range history {
			fmt.Fprintf(&contextText, "%s: %s\n", message.Role, truncateHead(message.Content, 3000))
		}
		boundedHistory = truncateText(contextText.String(), 18000)
		if item.RecoveryCount > 0 {
			cursor = item.RecoveryCursor
		} else {
			_, err = r.store.GetState(ctx, providerCursorKey(selected, agyAccountID), &cursor)
			if err != nil {
				return "", nil, nil, fmt.Errorf("read provider cursor: %w", err)
			}
		}
	}
	memory, err := os.ReadFile(filepath.Join(r.dataDir, "MEMORY.md"))
	if err != nil {
		return "", nil, nil, fmt.Errorf("read Bot memory: %w", err)
	}
	boundedMemory := truncateText(string(memory), 6000)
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
	disabledSkills, _ := skill.NewDisabledStore(r.dataDir).Load()
	skillLib := skill.NewLibraryWithDisabled(r.globalSkills, r.skillStore, disabledSkills)
	if err := skillLib.SyncWorkspaceLinks(r.config.Workspace); err != nil {
		slog.Warn("sync native Skill links", "bot", r.config.ID, "error", r.redact(err.Error()))
	}
	skillSocket, stopSkillTool, err := skill.StartLibrary(ctx, skillLib)
	if err != nil {
		return "", nil, nil, fmt.Errorf("start Skill management tool: %w", err)
	}
	defer stopSkillTool()
	scheduleSocket, stopScheduleTool, err := scheduletool.Start(ctx, r.store, r.botTimezone(), r.WakeScheduler, func(runCtx context.Context, taskID string) (store.ScheduledRun, error) {
		return r.RunScheduledTaskNow(runCtx, taskID)
	})
	if err != nil {
		return "", nil, nil, fmt.Errorf("start schedule management tool: %w", err)
	}
	defer stopScheduleTool()
	skillPrompt, err := r.skillPrompt(selected, disabledSkills)
	if err != nil {
		return "", nil, nil, err
	}
	system += "\n\n" + skillPrompt
	system += "\n\nUse tgbot-schedule list|show|create|pause|resume|delete|run|runs to manage this Bot's own scheduled reminders and agent tasks."
	var managerSocket string
	if r.config.Manager {
		var stopManagerTool func()
		managerSocket, stopManagerTool, err = managerbot.Start(ctx, r.configPath, r.config.ID)
		if err != nil {
			return "", nil, nil, fmt.Errorf("start Bot management tool: %w", err)
		}
		defer stopManagerTool()
		system += "\n\nThis Bot is a Tgbot Manager. Use tgbot-manager list to inspect other Bots, create --id ID --name NAME --username USERNAME --provider PROVIDER to create one, and delete <bot-id> to delete it from Tgbot and Telegram through BotFather. Use tgbot-manager mcp list <bot-id>, mcp add <bot-id> --name NAME --command COMMAND [--arg ARG ...] [--env KEY=VALUE ...], and mcp delete <bot-id> <name> to manage that Bot's private MCP servers. Use tgbot-manager skill global list|add|update|delete to manage shared Skills, and skill list|add|update|delete <bot-id> to manage a Bot's private Skills. Skill add and update read a complete SKILL.md document from stdin. Use tgbot-manager schedule list|create|pause|resume|delete|runs <bot-id> to manage another Bot's scheduled reminders and agent tasks. Use @env:VARIABLE_NAME for MCP environment values that should come from the Tgbot service environment. Only create, delete, or modify Bots, Skills, or schedules when the owner explicitly asks. MCP server and Skill changes take effect on the next turn.\n"
	}
	disabledMCP, _ := mcpserver.NewDisabledStore(r.dataDir).Load()
	var globalMCPStore *mcpserver.Store
	if r.serviceDataDir != "" {
		globalMCPStore = mcpserver.NewStore(r.serviceDataDir)
	}
	mcpLib := mcpserver.NewLibrary(globalMCPStore, mcpserver.NewStore(r.dataDir), disabledMCP)
	configuredMCPServers, err := mcpLib.ListEnabled()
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
	healthStore := mcpserver.NewHealthStore(r.dataDir)
	activeMCPServers, newlyIsolated, _ := healthStore.EvaluateForTurn(ctx, configuredMCPServers)
	if len(newlyIsolated) > 0 && r.telegram != nil && r.config.OwnerID > 0 {
		for _, iso := range newlyIsolated {
			msg := fmt.Sprintf("MCP server %q failed health check (%s: %s) and was temporarily isolated so future turns keep working. Use the Dashboard MCP tab to test or remove it.", iso.Name, iso.Status, iso.Error)
			_, _ = r.sendRichMessage(ctx, r.config.OwnerID, plainRichMessage(msg), nil)
		}
	}
	mcpServers := make([]provider.MCPServer, 0, len(activeMCPServers))
	for _, srv := range activeMCPServers {
		mcpServers = append(mcpServers, provider.MCPServer{
			Name:      srv.Name,
			Transport: srv.NormalizedTransport(),
			Command:   srv.Command,
			Args:      srv.Args,
			Env:       srv.Env,
			URL:       srv.URL,
			Headers:   srv.Headers,
		})
	}
	if selected == "antigravity" && !item.Isolated {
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
	system += "\n\nWhen referring to a local file in your reply, use a Markdown link with the file path as its destination, such as [report.pdf](reports/report.pdf). Relative paths are resolved inside the configured workspace. Absolute local paths are allowed for files elsewhere on this machine. Wrap destinations containing spaces in angle brackets. Tgbot replaces valid local-file links with their labels and sends the files as Telegram document attachments right after the reply. Only link files that you verified are readable and present. Do not show raw local paths or put linked file paths in code spans. Use tgbot-send only when the owner asks you to send a file as a separate Telegram attachment."
	if item.SilentIfEmpty {
		system += "\n\nIf there is nothing new or actionable to report, reply with exactly [SILENT] and nothing else."
	}
	prompt := recoveryPrompt(item)
	if item.RememberLastRun && item.TaskID != "" {
		if task, found, taskErr := r.store.GetScheduledTask(ctx, item.TaskID); taskErr == nil && found && strings.TrimSpace(task.LastReport) != "" {
			prompt = "[Previous run summary]:\n" + truncateHead(task.LastReport, 2000) + "\n\n" + prompt
		}
	}
	var turnImages []provider.ImageAttachment
	for _, img := range item.Images {
		turnImages = append(turnImages, provider.ImageAttachment{Path: img.Path, MimeType: img.MimeType})
	}
	result, runErr := activeProvider.Turn(ctx, provider.TurnInput{Prompt: prompt, System: system, History: boundedHistory, Model: model, CWD: r.config.Workspace, Cursor: cursor, ToolPath: filepath.Dir(r.toolPath), SendSocket: socket, SkillSocket: skillSocket, ManagerSocket: managerSocket, ScheduleSocket: scheduleSocket, MCPServers: mcpServers, Images: turnImages, AgentDir: agentDir, RequireResume: item.RecoveryCount > 0, Ephemeral: item.Isolated, OnCursor: func(cursor json.RawMessage) {
		if item.Isolated {
			return
		}
		checkpointCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := r.store.CheckpointJobCursor(checkpointCtx, item.ID, cursor); err != nil {
			slog.Warn("checkpoint provider recovery cursor", "bot", r.config.ID, "job", item.ID, "provider", selected, "error", err)
		}
	}}, func(event provider.Event) {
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

func recoveryPrompt(job store.Job) string {
	if job.RecoveryCount == 0 {
		return job.Text
	}
	return fmt.Sprintf("This task was interrupted by a Tgbot service restart. Resume the existing task from the current provider session and inspect the current workspace/state before taking action. Preserve and verify completed work, avoid repeating side effects such as creating resources or copying files that already exist, and continue only the unfinished steps. If the prior action's outcome is uncertain, inspect its result before retrying.\n\nOriginal request:\n%s", job.Text)
}

const (
	maxSkillPromptItems = 100
	maxSkillPromptBytes = 32000
)

func (r *Runtime) skillPrompt(providerName string, disabled ...map[string]bool) (string, error) {
	var disabledMap map[string]bool
	if len(disabled) > 0 {
		disabledMap = disabled[0]
	}
	documents, err := skill.NewLibraryWithDisabled(r.globalSkills, r.skillStore, disabledMap).ListEnabled()
	if err != nil {
		return "", fmt.Errorf("list Bot skills: %w", err)
	}
	var prompt strings.Builder
	nativeDirectory := ".agents/skills"
	if providerName == "claude" {
		nativeDirectory = ".claude/skills"
	}
	if providerName == "codebuddy" {
		nativeDirectory = ".codebuddy/skills"
	}
	fmt.Fprintf(&prompt, "Use Tgbot's merged Skill library through the Provider's native Skill discovery in %s. Global Skills are shared by all Bots; Bot Skills override Global Skills with the same name. When a matching Skill is surfaced, follow its SKILL.md instructions. Use tgbot-skill list to inspect the managed inventory and tgbot-skill show <name> as a direct-read fallback. Use tgbot-skill create/update/delete to manage this Bot's private Skills; these changes never modify Global Skills. Create and update read a complete SKILL.md document from stdin.\n", nativeDirectory)
	if len(documents) == 0 {
		prompt.WriteString("Current skills: none.\n")
		return prompt.String(), nil
	}
	prompt.WriteString("Current skills for this Bot:\n")
	included := 0
	for _, document := range documents {
		storeDir := r.serviceDataDir
		if document.Source == "bot" {
			storeDir = r.dataDir
		}
		path := filepath.Join(storeDir, "skills", document.Name, "SKILL.md")
		line := fmt.Sprintf("- %s [%s]: %s — %s\n", document.Name, document.Source, document.Description, path)
		if included >= maxSkillPromptItems || prompt.Len()+len(line) > maxSkillPromptBytes {
			omitted := len(documents) - included
			slog.Warn("skill prompt index truncated", "bot", r.config.ID, "included", included, "omitted", omitted, "bytes", prompt.Len())
			fmt.Fprintf(&prompt, "[Truncated: %d additional skills omitted; use tgbot-skill list to inspect all]\n", omitted)
			break
		}
		prompt.WriteString(line)
		included++
	}
	return prompt.String(), nil
}

func isSilentReply(answer string) bool {
	trimmed := strings.TrimSpace(answer)
	if trimmed == "" {
		return true
	}
	upper := strings.ToUpper(trimmed)
	return upper == "[SILENT]" || upper == "NOTHING_NEW" || upper == "NOTHING NEW"
}

func preparePiAgentProfile(botDataDir string) (string, error) {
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
	return agentDir, nil
}

func preparePiAgentDir(botDataDir string, servers []provider.MCPServer) (string, error) {
	agentDir, err := preparePiAgentProfile(botDataDir)
	if err != nil {
		return "", err
	}
	configuration := struct {
		Servers map[string]any `json:"mcpServers"`
	}{Servers: make(map[string]any, len(servers))}
	for _, server := range servers {
		if server.Transport == "http" || server.Transport == "sse" {
			entry := map[string]any{"type": server.Transport, "url": server.URL}
			if len(server.Headers) > 0 {
				entry["headers"] = server.Headers
			}
			configuration.Servers[server.Name] = entry
			continue
		}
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
	if r.skillStore == nil {
		store, err := skill.NewStore(filepath.Join(r.dataDir, "skills"))
		if err != nil {
			return fmt.Errorf("initialize Bot skills: %w", err)
		}
		r.skillStore = store
	}
	if r.globalSkills == nil {
		global, err := skill.NewStore(filepath.Join(r.serviceDataDir, "skills"))
		if err != nil {
			return fmt.Errorf("initialize global Skills: %w", err)
		}
		r.globalSkills = global
	}
	return nil
}

func truncateText(value string, runeLimit int) string {
	runes := []rune(value)
	if len(runes) <= runeLimit {
		return value
	}
	return string(runes[len(runes)-runeLimit:])
}

func truncateHead(value string, runeLimit int) string {
	runes := []rune(value)
	if len(runes) <= runeLimit {
		return value
	}
	if runeLimit <= 1 {
		return string(runes[:runeLimit])
	}
	return string(runes[:runeLimit-1]) + "…"
}

func normalizeSlashCommand(token string) string {
	command, _, _ := strings.Cut(token, "@")
	return strings.ToLower(command)
}

func (r *Runtime) isProviderTurnActive(providerName string) bool {
	r.activeMu.Lock()
	active := r.activeStop != nil
	r.activeMu.Unlock()
	if !active {
		return false
	}
	r.providerMu.Lock()
	currentKey := r.providerKey
	currentName := ""
	if r.provider != nil {
		currentName = r.provider.Name()
	}
	r.providerMu.Unlock()
	return currentKey == providerName || currentName == providerName
}

func (r *Runtime) selection(ctx context.Context) (string, string) {
	providerName := r.config.Provider
	_, _ = r.store.GetState(ctx, "selected_provider", &providerName)
	agyAccountID := ""
	if providerName == "antigravity" {
		agyAccountID = r.safeAntigravityAccount(ctx)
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

func (r *Runtime) safeAntigravityAccount(ctx context.Context) string {
	accountID := selectedAntigravityAccount(ctx, r.store)
	if accountID == "" || r.serviceDataDir == "" {
		return accountID
	}
	if _, err := antigravity.ProfileDirectory(r.serviceDataDir, accountID); err != nil {
		slog.Warn("selected Antigravity account unavailable; falling back to CLI default", "bot", r.config.ID, "account", accountID, "error", err)
		_ = r.store.DeleteState(ctx, "selected_antigravity_account")
		return ""
	}
	return accountID
}

func (r *Runtime) turnTimeout() time.Duration {
	if r.turnTimeoutDur > 0 {
		return r.turnTimeoutDur
	}
	if raw := strings.TrimSpace(r.config.TurnTimeout); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return 30 * time.Minute
}

func (r *Runtime) requestStopJob(jobID int64) bool {
	r.activeMu.Lock()
	activeID := r.activeJob
	stop := r.activeStop
	stopReq := r.activeStopReq
	r.activeMu.Unlock()
	if stop == nil || (jobID != 0 && activeID != jobID) {
		return false
	}
	if stopReq != nil {
		stopReq.Store(true)
	}
	stop()
	return true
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
		r.activeJob, r.activeStartedAt, r.activeAction, r.activeSteps, r.activeStop, r.activeStopReq, r.activeDone = 0, time.Time{}, "", 0, nil, nil, nil
		r.activeSteerer = nil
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
	stop, stopReq, done := r.activeStop, r.activeStopReq, r.activeDone
	r.activeMu.Unlock()
	if stop != nil {
		if stopReq != nil {
			stopReq.Store(true)
		}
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
	r.providerMu.Lock()
	if r.provider != nil {
		_ = r.provider.Stop()
	}
	r.providerMu.Unlock()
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
	job.Answer, job.Files, job.Usage, job.Status = answer, files, usageJSON, status
	if err := r.deliverJob(ctx, job); err != nil {
		slog.Error("deliver turn result", "bot", r.config.ID, "job", job.ID, "update", job.UpdateID, "error", r.redact(err.Error()))
	}
}

type progressStep struct {
	verb   string
	detail string
	state  string // "running" | "done" | "failed"
}

const (
	maxProgressTrail = 4
	maxProgressDraft = 2000
	draftPreviewCap  = 360
)

type turnProgress struct {
	startedAt  time.Time
	lang       string
	modelLabel string
	steps      atomic.Int64
	mu         sync.RWMutex
	action     string
	state      string
	trail      []progressStep
	draft      strings.Builder
}

func summarizeToolInput(rawInput string) string {
	trimmed := strings.TrimSpace(rawInput)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil && len(obj) > 0 {
			for _, key := range []string{"command", "cmd", "file_path", "path", "filepath", "pattern", "query", "url", "target", "name"} {
				if val, ok := obj[key].(string); ok {
					val = strings.Join(strings.Fields(val), " ")
					if val != "" {
						return truncateHeadRunes(val, 64)
					}
				}
			}
			return ""
		}
	}
	clean := strings.Join(strings.Fields(trimmed), " ")
	if clean == "" {
		return ""
	}
	return truncateHeadRunes(clean, 64)
}

func truncateHeadRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	if limit == 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}

func (p *turnProgress) observe(event provider.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch event.Kind {
	case "tool":
		p.steps.Add(1)
		p.draft.Reset()
		verb := progressActionLang(p.lang, event.Tool)
		detail := summarizeToolInput(event.Input)
		p.action = verb
		p.state = "running"
		p.trail = append(p.trail, progressStep{verb: verb, detail: detail, state: "running"})
		if len(p.trail) > maxProgressTrail {
			p.trail = p.trail[len(p.trail)-maxProgressTrail:]
		}
	case "tool_input":
		if len(p.trail) == 0 {
			return
		}
		last := &p.trail[len(p.trail)-1]
		if last.state == "running" && (event.Replace || last.detail == "") {
			if detail := summarizeToolInput(event.Input); detail != "" {
				last.detail = detail
			}
		}
	case "tool_done":
		if len(p.trail) > 0 {
			last := &p.trail[len(p.trail)-1]
			if event.Failed {
				last.state = "failed"
			} else {
				last.state = "done"
			}
		}
		if event.Tool != "" {
			p.action = progressActionLang(p.lang, event.Tool)
		}
		if event.Failed {
			p.state = "failed"
		} else {
			p.state = "completed"
		}
	case "text":
		if event.Replace {
			p.draft.Reset()
		}
		if event.Text != "" {
			p.draft.WriteString(event.Text)
			if p.draft.Len() > maxProgressDraft*4 {
				tail := truncateProgressTail(p.draft.String(), maxProgressDraft)
				p.draft.Reset()
				p.draft.WriteString(tail)
			}
		}
	case "status":
		if action := progressStatusLang(p.lang, event.Text); action != "" {
			p.action = action
			p.state = "running"
		}
	case "error":
		p.action = chatText(p.lang, "progress.error")
		p.state = "failed"
	}
}

func (p *turnProgress) message(elapsed time.Duration) string {
	p.mu.RLock()
	action, state := p.action, p.state
	trail := append([]progressStep(nil), p.trail...)
	draftRaw := p.draft.String()
	lang, model := p.lang, p.modelLabel
	p.mu.RUnlock()

	var b strings.Builder
	b.WriteString(progressTextLang(lang, int64(elapsed.Seconds()), p.steps.Load()))
	if model != "" {
		b.WriteString(" · ")
		b.WriteString(shortLabel(model, 32))
	}
	failedWord := chatText(lang, "progress.failed")
	if len(trail) > 0 {
		for _, step := range trail {
			b.WriteByte('\n')
			switch step.state {
			case "done":
				b.WriteString("✓ ")
			case "failed":
				b.WriteString("✗ ")
			default:
				b.WriteString("• ")
			}
			b.WriteString(step.verb)
			if step.detail != "" {
				b.WriteString(": ")
				b.WriteString(step.detail)
			}
			if step.state == "failed" {
				b.WriteByte(' ')
				b.WriteString(failedWord)
			}
		}
	} else if action != "" {
		b.WriteByte('\n')
		b.WriteString(action)
		if state == "failed" {
			b.WriteByte(' ')
			b.WriteString(failedWord)
		}
	}
	if draft := strings.TrimSpace(draftRaw); draft != "" {
		lines := strings.Split(draft, "\n")
		var compact []string
		for _, ln := range lines {
			if t := strings.TrimSpace(ln); t != "" {
				compact = append(compact, t)
			}
		}
		if len(compact) > 0 {
			joined := truncateProgressTail(strings.Join(compact, "\n"), draftPreviewCap)
			b.WriteByte('\n')
			b.WriteString(joined)
		}
	}
	return strings.TrimRight(b.String(), "\n\r\t ")
}

func progressAction(tool string) string {
	tool = strings.ToLower(strings.TrimSpace(tool))
	switch {
	case strings.Contains(tool, "bash"), strings.Contains(tool, "shell"), strings.Contains(tool, "exec"), strings.Contains(tool, "command"):
		return "Running command"
	case strings.Contains(tool, "read"), strings.Contains(tool, "grep"), strings.Contains(tool, "find"), strings.Contains(tool, "ls"), strings.Contains(tool, "search"):
		return "Reading files"
	case strings.Contains(tool, "write"), strings.Contains(tool, "edit"), strings.Contains(tool, "patch"), strings.Contains(tool, "file"):
		return "Updating files"
	case strings.Contains(tool, "send"):
		return "Sending file"
	case tool != "":
		return "Running " + progressOneLine(tool)
	default:
		return "Working"
	}
}

func progressStatus(value string) string {
	value = strings.ToLower(value)
	switch {
	case strings.Contains(value, "retry"):
		return "Retrying turn"
	case strings.Contains(value, "compact"):
		return "Compacting context"
	default:
		return ""
	}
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

func (r *Runtime) refreshProgress(ctx context.Context, jobID int64, chatID int64, messageID int, progress *turnProgress, stop <-chan struct{}, stopped chan<- struct{}) {
	defer close(stopped)
	interval := progressRefreshInterval(r.progressInterval, 0)
	timer := time.NewTimer(interval)
	defer timer.Stop()
	typingTicker := time.NewTicker(4500 * time.Millisecond)
	defer typingTicker.Stop()
	var blockedUntil time.Time
	lastMessage := ""
	markup := stopProgressMarkup(jobID, chatText(progress.lang, "btn.stop"))
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-typingTicker.C:
			if !time.Now().Before(blockedUntil) && r.rateState(chatID).finalWaiting.Load() == 0 {
				r.sendTypingAction(ctx, chatID)
			}
		case <-timer.C:
			elapsed := time.Since(progress.startedAt)
			interval = progressRefreshInterval(r.progressInterval, elapsed)
			timer.Reset(interval)
			if time.Now().Before(blockedUntil) {
				continue
			}
			editCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			text := r.progressText(progress.message(elapsed))
			if text == lastMessage || r.rateState(chatID).finalWaiting.Load() > 0 {
				cancel()
				continue
			}
			message := progressRichMessage(text)
			err := r.telegramProgressRequest(editCtx, chatID, func(requestCtx context.Context) error {
				_, editErr := r.telegram.EditMessageText(requestCtx, &tg.EditMessageTextParams{
					ChatID: chatID, MessageID: messageID, RichMessage: &message, ReplyMarkup: markup,
				})
				return editErr
			})
			if err != nil && errors.Is(err, tg.ErrorBadRequest) {
				plainMsg := plainRichMessage(text)
				err = r.telegramProgressRequest(editCtx, chatID, func(requestCtx context.Context) error {
					_, editErr := r.telegram.EditMessageText(requestCtx, &tg.EditMessageTextParams{
						ChatID: chatID, MessageID: messageID, RichMessage: &plainMsg, ReplyMarkup: markup,
					})
					return editErr
				})
			}
			cancel()
			if err == nil {
				lastMessage = text
			} else if errors.Is(err, errProgressSuperseded) {
				continue
			} else if ctx.Err() == nil {
				if retryAfter := telegramRetryAfter(err); retryAfter > 0 {
					blockedUntil = time.Now().Add(retryAfter + time.Second)
					slog.Warn("Telegram rate-limited progress updates", "bot", r.config.ID, "message", messageID, "retry_after", retryAfter)
				} else {
					slog.Warn("update progress message", "bot", r.config.ID, "message", messageID, "error", r.redact(err.Error()))
				}
			}
		}
	}
}

func progressRefreshInterval(configured time.Duration, elapsed time.Duration) time.Duration {
	if configured > 0 {
		return configured
	}
	switch {
	case elapsed < 2*time.Minute:
		return 5 * time.Second
	case elapsed < 10*time.Minute:
		return 10 * time.Second
	default:
		return 20 * time.Second
	}
}

func (r *Runtime) deliverJob(ctx context.Context, job store.Job) error {
	r.deliveryMu.Lock()
	defer r.deliveryMu.Unlock()
	return r.deliverJobLocked(ctx, job)
}

func (r *Runtime) retryUndeliveredJobs(ctx context.Context) {
	r.deliveryMu.Lock()
	defer r.deliveryMu.Unlock()
	jobs, err := r.store.DueUndeliveredJobs(ctx, time.Now())
	if err != nil {
		slog.Error("load due Telegram deliveries", "bot", r.config.ID, "error", err)
		return
	}
	for _, job := range jobs {
		if err := r.deliverJobLocked(ctx, job); err != nil {
			slog.Warn("retry persisted Telegram delivery", "bot", r.config.ID, "job", job.ID, "error", r.redact(err.Error()))
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (r *Runtime) runDeliveryRecovery(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.retryUndeliveredJobs(ctx)
		}
	}
}

func telegramRetryAfter(err error) time.Duration {
	var rateLimit *tg.TooManyRequestsError
	if !errors.As(err, &rateLimit) || rateLimit.RetryAfter <= 0 {
		return 0
	}
	return time.Duration(rateLimit.RetryAfter) * time.Second
}

func (r *Runtime) telegramRequest(ctx context.Context, chatID int64, request func(context.Context) error) error {
	return r.telegramRequestWithPriority(ctx, chatID, false, request)
}

func (r *Runtime) telegramProgressRequest(ctx context.Context, chatID int64, request func(context.Context) error) error {
	return r.telegramRequestWithPriority(ctx, chatID, true, request)
}

func (r *Runtime) telegramRequestWithPriority(ctx context.Context, chatID int64, progress bool, request func(context.Context) error) error {
	state := r.rateState(chatID)
	if progress && state.finalWaiting.Load() > 0 {
		return errProgressSuperseded
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if progress && (state.finalWaiting.Load() > 0 || time.Now().Before(state.blockedUntil)) {
		return errProgressSuperseded
	}
	if remaining := time.Until(state.blockedUntil); remaining > 0 {
		timer := time.NewTimer(remaining)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			seconds := int((time.Until(state.blockedUntil) + time.Second - 1) / time.Second)
			if seconds > 0 {
				return &tg.TooManyRequestsError{Message: "chat is cooling down after Telegram rate limit", RetryAfter: seconds}
			}
			return ctx.Err()
		}
	}
	if err := state.limiter.Wait(ctx); err != nil {
		return err
	}
	if err := r.waitGlobalTelegramSlot(ctx); err != nil {
		return err
	}
	err := request(ctx)
	if retryAfter := telegramRetryAfter(err); retryAfter > 0 {
		state.blockedUntil = time.Now().Add(retryAfter + time.Second)
	}
	return err
}

func (r *Runtime) rateState(chatID int64) *chatRateState {
	r.telegramRateMu.Lock()
	defer r.telegramRateMu.Unlock()
	if r.telegramRate == nil {
		r.telegramRate = make(map[int64]*chatRateState)
	}
	state := r.telegramRate[chatID]
	if state == nil {
		interval := r.privateRateInterval
		if r.config.OwnerID != 0 && chatID != r.config.OwnerID {
			interval = r.groupRateInterval
		}
		limit := rate.Inf
		if interval > 0 {
			limit = rate.Every(interval)
		}
		state = &chatRateState{limiter: rate.NewLimiter(limit, 1)}
		r.telegramRate[chatID] = state
	}
	return state
}

func (r *Runtime) waitGlobalTelegramSlot(ctx context.Context) error {
	r.globalRateMu.Lock()
	if r.globalLimiter == nil {
		limit := rate.Inf
		if r.globalRateInterval > 0 {
			limit = rate.Every(r.globalRateInterval)
		}
		r.globalLimiter = rate.NewLimiter(limit, 1)
	}
	limiter := r.globalLimiter
	r.globalRateMu.Unlock()
	return limiter.Wait(ctx)
}

func (r *Runtime) deliverJobLocked(ctx context.Context, job store.Job) (deliveryErr error) {
	state := r.rateState(job.ChatID)
	state.finalWaiting.Add(1)
	defer func() {
		state.finalWaiting.Add(-1)
		if deliveryErr == nil {
			return
		}
		recordCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.store.RecordDeliveryFailure(recordCtx, job.ID, telegramRetryAfter(deliveryErr), r.redact(deliveryErr.Error())); err != nil {
			slog.Error("persist Telegram delivery retry", "bot", r.config.ID, "job", job.ID, "error", r.redact(err.Error()))
		}
	}()
	if job.Kind == "reminder_delivery" {
		if err := r.deliverRichReply(ctx, job, job.Answer, false); err != nil {
			return err
		}
		return r.store.MarkDelivered(ctx, job.ID)
	}
	if job.ProgressMessageID > 0 {
		requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
		err := r.telegramRequest(requestCtx, job.ChatID, func(telegramCtx context.Context) error {
			_, deleteErr := r.telegram.DeleteMessage(telegramCtx, &tg.DeleteMessageParams{ChatID: job.ChatID, MessageID: job.ProgressMessageID})
			return deleteErr
		})
		cancel()
		if err != nil {
			slog.Warn("remove completed progress message", "bot", r.config.ID, "message", job.ProgressMessageID, "error", r.redact(err.Error()))
		}
	}
	if job.DeliveryFilesSent > len(job.Files) {
		return fmt.Errorf("delivery file progress %d exceeds file count %d", job.DeliveryFilesSent, len(job.Files))
	}
	validFiles := make([]bool, len(job.Files))
	hasGeneratedFiles := false
	answer := job.Answer
	for index, path := range job.Files {
		if _, err := r.resolveWorkspaceFile(path); err != nil {
			slog.Warn("skip generated file attachment", "bot", r.config.ID, "job", job.ID, "file", filepath.Base(path), "error", r.redact(err.Error()))
			answer += "\n\nCould not attach " + path + ". " + err.Error()
			continue
		}
		validFiles[index] = true
		hasGeneratedFiles = true
	}
	if err := r.deliverRichReply(ctx, job, answer, hasGeneratedFiles); err != nil {
		return err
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
	if err := r.store.MarkDelivered(ctx, job.ID); err != nil {
		return err
	}
	r.jobDurMu.Lock()
	delete(r.jobDurationMs, job.ID)
	r.jobDurMu.Unlock()
	return nil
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

func (r *Runtime) receiveAudioFile(ctx context.Context, message *models.Message, updateID int64) (string, error) {
	var fileID, fileName string
	var fileSize int64
	if message.Voice != nil {
		fileID = message.Voice.FileID
		fileSize = message.Voice.FileSize
		ext := ".ogg"
		if strings.Contains(message.Voice.MimeType, "mp4") || strings.Contains(message.Voice.MimeType, "m4a") {
			ext = ".m4a"
		} else if strings.Contains(message.Voice.MimeType, "mpeg") || strings.Contains(message.Voice.MimeType, "mp3") {
			ext = ".mp3"
		}
		fileName = fmt.Sprintf("voice-%d%s", updateID, ext)
	} else if message.Audio != nil {
		fileID = message.Audio.FileID
		fileSize = message.Audio.FileSize
		fileName = filepath.Base(message.Audio.FileName)
		if fileName == "" || fileName == "." || fileName == string(filepath.Separator) {
			fileName = fmt.Sprintf("audio-%d.mp3", updateID)
		}
	}
	return r.downloadTelegramUpload(ctx, fileID, fileName, fileSize, updateID)
}

func (r *Runtime) receiveFile(ctx context.Context, message *models.Message, updateID int64) (string, error) {
	path, _, err := r.receiveFileWithMime(ctx, message, updateID)
	return path, err
}

func (r *Runtime) receiveFileWithMime(ctx context.Context, message *models.Message, updateID int64) (string, string, error) {
	fileID := ""
	fileName := ""
	fileSize := int64(0)
	imgMime := ""
	if message.Document != nil {
		fileID = message.Document.FileID
		fileName = filepath.Base(message.Document.FileName)
		fileSize = message.Document.FileSize
		switch strings.ToLower(strings.TrimSpace(message.Document.MimeType)) {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
			imgMime = strings.ToLower(strings.TrimSpace(message.Document.MimeType))
		}
	} else if len(message.Photo) > 0 {
		photo := message.Photo[len(message.Photo)-1]
		fileID = photo.FileID
		fileName = fmt.Sprintf("photo-%d.jpg", updateID)
		fileSize = int64(photo.FileSize)
		imgMime = "image/jpeg"
	}
	path, err := r.downloadTelegramUpload(ctx, fileID, fileName, fileSize, updateID)
	if err != nil {
		return "", "", err
	}
	return path, imgMime, nil
}

func (r *Runtime) downloadTelegramUpload(ctx context.Context, fileID, fileName string, fileSize, updateID int64) (string, error) {
	const maxInputBytes = 20 << 20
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
	if existing, err := os.Lstat(destination); err == nil {
		if !existing.Mode().IsRegular() {
			return "", errors.New("existing upload destination is not a regular file")
		}
		if fileSize > 0 && existing.Size() == fileSize && existing.Size() <= maxInputBytes {
			return destination, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	file, err := r.telegram.GetFile(ctx, &tg.GetFileParams{FileID: fileID})
	if err != nil {
		return "", fmt.Errorf("request Telegram file: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.telegram.FileDownloadLink(file), nil)
	if err != nil {
		return "", err
	}
	response, err := r.downloadClient().Do(request)
	if err != nil {
		return "", fmt.Errorf("download Telegram file: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Telegram file download returned HTTP %d", response.StatusCode)
	}
	output, err := os.CreateTemp(directory, ".tgbot-upload-*")
	if err != nil {
		return "", err
	}
	temporaryPath := output.Name()
	defer os.Remove(temporaryPath)
	written, copyErr := io.Copy(output, io.LimitReader(response.Body, maxInputBytes+1))
	closeErr := output.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if written > maxInputBytes {
		return "", errors.New("download exceeds the 20 MiB input limit")
	}
	if fileSize > 0 && written != fileSize {
		return "", fmt.Errorf("downloaded file size mismatch: Telegram reported %d bytes but returned %d", fileSize, written)
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return "", err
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
	return r.telegramRequest(ctx, chatID, func(requestCtx context.Context) error {
		_, sendErr := r.telegram.SendDocument(requestCtx, &tg.SendDocumentParams{ChatID: chatID, Document: &models.InputFileUpload{Filename: filepath.Base(path), Data: file}})
		return sendErr
	})
}

func (r *Runtime) downloadClient() *http.Client {
	if r.httpClient != nil {
		return r.httpClient
	}
	return &http.Client{Timeout: telegramDeliveryTimeout}
}

func (r *Runtime) cleanupOldUploads(queued, undelivered []store.Job) {
	if r.dataDir == "" {
		return
	}
	directory := filepath.Join(r.dataDir, "uploads")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
			continue
		}
		fullPath := filepath.Join(directory, entry.Name())
		referenced := false
		for _, job := range queued {
			if strings.Contains(job.Text, fullPath) {
				referenced = true
				break
			}
		}
		if !referenced {
			for _, job := range undelivered {
				if strings.Contains(job.Answer, fullPath) {
					referenced = true
					break
				}
			}
		}
		if !referenced {
			_ = os.Remove(fullPath)
		}
	}
}

func (r *Runtime) resolveLinkedFile(requested string) (string, error) {
	if !filepath.IsAbs(requested) {
		return r.resolveWorkspaceFile(requested)
	}
	path, err := filepath.EvalSymlinks(requested)
	if err != nil {
		return "", err
	}
	if r.isSensitiveInternalPath(path) {
		return "", errors.New("access to Tgbot internal credentials is not allowed")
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

func (r *Runtime) isSensitiveInternalPath(resolvedPath string) bool {
	resolvedPath = filepath.Clean(resolvedPath)
	var blocked []string
	if r.configPath != "" {
		blocked = append(blocked, r.configPath)
	}
	if r.serviceDataDir != "" {
		blocked = append(blocked,
			filepath.Join(r.serviceDataDir, "credentials"),
			filepath.Join(r.serviceDataDir, "mcp-servers.json"),
			filepath.Join(r.serviceDataDir, "providers", "antigravity", "accounts"),
		)
	}
	if r.dataDir != "" {
		blocked = append(blocked,
			filepath.Join(r.dataDir, "mcp-servers.json"),
			filepath.Join(r.dataDir, "conversation.sqlite"),
		)
	}
	if configDir, err := os.UserConfigDir(); err == nil && configDir != "" {
		blocked = append(blocked, filepath.Join(configDir, "tgbot"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, rel := range []string{".ssh", ".aws", ".codex", ".claude", ".codebuddy", ".pi"} {
			blocked = append(blocked, filepath.Join(home, rel))
		}
	}
	// Block other Bots' private directories under serviceDataDir/bots.
	if r.serviceDataDir != "" {
		botsRoot := filepath.Join(r.serviceDataDir, "bots")
		if canonical, err := filepath.EvalSymlinks(botsRoot); err == nil {
			botsRoot = filepath.Clean(canonical)
		}
		ownData := filepath.Clean(r.dataDir)
		if canonical, err := filepath.EvalSymlinks(ownData); err == nil {
			ownData = filepath.Clean(canonical)
		}
		if strings.HasPrefix(resolvedPath, botsRoot+string(filepath.Separator)) &&
			resolvedPath != ownData && !strings.HasPrefix(resolvedPath, ownData+string(filepath.Separator)) {
			return true
		}
	}
	for _, candidate := range blocked {
		base := filepath.Clean(candidate)
		if canonical, err := filepath.EvalSymlinks(base); err == nil {
			base = filepath.Clean(canonical)
		}
		if resolvedPath == base || strings.HasPrefix(resolvedPath, base+string(filepath.Separator)) {
			return true
		}
	}
	return false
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
