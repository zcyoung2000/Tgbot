package bot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/provider"
	"tgbot/internal/provider/antigravity"
	"tgbot/internal/skill"
	"tgbot/internal/store"
)

// RuntimeOption customizes a Runtime during construction.
type RuntimeOption func(*Runtime)

// WithWebApp enables Telegram Mini App links and optionally sets the chat
// menu button to open the dashboard directly.
func WithWebApp(botURL string, menuButton bool) RuntimeOption {
	return func(r *Runtime) {
		r.webAppURL = botURL
		r.webAppMenuButton = menuButton
	}
}

// WithUsageCaps configures global usage cap defaults for the runtime.
func WithUsageCaps(caps config.UsageCapsConfig) RuntimeOption {
	return func(r *Runtime) {
		r.globalUsageCaps = caps
	}
}

// WithLoopGuard configures global loop guard defaults for the runtime.
func WithLoopGuard(lg config.LoopGuardConfig) RuntimeOption {
	return func(r *Runtime) {
		r.globalLoopGuard = lg
	}
}

// LiveEvent represents a real-time runtime state update streamed over SSE.
type LiveEvent struct {
	Type       string `json:"type"`
	Timestamp  string `json:"timestamp"`
	JobID      int64  `json:"jobId,omitempty"`
	Status     string `json:"status,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Action     string `json:"action,omitempty"`
	Steps      int64  `json:"steps,omitempty"`
	ElapsedSec int64  `json:"elapsedSec,omitempty"`
	Failed     bool   `json:"failed,omitempty"`
	Message    string `json:"message,omitempty"`
}

// BotSnapshot is the structured overview served to the Mini App dashboard.
type BotSnapshot struct {
	ID                  string                `json:"id"`
	Name                string                `json:"name"`
	Soul                string                `json:"soul"`
	Workspace           string                `json:"workspace"`
	Provider            string                `json:"provider"`
	ProviderDisplay     string                `json:"providerDisplay"`
	Model               string                `json:"model"`
	AccountID           string                `json:"accountId,omitempty"`
	Manager             bool                  `json:"manager"`
	Timezone            string                `json:"timezone"`
	TurnTimeout         string                `json:"turnTimeout"`
	ActiveJobID         int64                 `json:"activeJobId"`
	ActiveElapsedSec    int64                 `json:"activeElapsedSec"`
	ActiveAction        string                `json:"activeAction,omitempty"`
	ActiveSteps         int64                 `json:"activeSteps"`
	QueuedCount         int                   `json:"queuedCount"`
	UndeliveredCount    int                   `json:"undeliveredCount"`
	EnabledSchedules    int                   `json:"enabledSchedules"`
	InstalledProviders  []string              `json:"installedProviders"`
	AntigravityAccounts []antigravity.Account `json:"antigravityAccounts"`
	AutoMemory          bool                  `json:"autoMemory"`
	VoiceReply          bool                  `json:"voiceReply"`
	TurnSummary         bool                  `json:"turnSummary"`
	ChatLang            string                `json:"chatLang"`
	TTSAvailable        bool                  `json:"ttsAvailable"`
	TTSProvider         string                `json:"ttsProvider,omitempty"`
}

type PromptPreviewSection struct {
	Name  string `json:"name"`
	Bytes int    `json:"bytes"`
}

type PromptPreview struct {
	TotalBytes int                    `json:"totalBytes"`
	Sections   []PromptPreviewSection `json:"sections"`
	Content    string                 `json:"content"`
}

func (r *Runtime) publishEvent(ev LiveEvent) {
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	r.eventsMu.Lock()
	if r.eventsClosed || len(r.eventSubs) == 0 {
		r.eventsMu.Unlock()
		return
	}
	for ch := range r.eventSubs {
		select {
		case ch <- ev:
		default:
		}
	}
	r.eventsMu.Unlock()
}

// SubscribeEvents subscribes to live runtime events until unsubscribe is called.
func (r *Runtime) SubscribeEvents() (<-chan LiveEvent, func()) {
	ch := make(chan LiveEvent, 64)
	r.eventsMu.Lock()
	if r.eventsClosed {
		r.eventsMu.Unlock()
		close(ch)
		return ch, func() {}
	}
	if r.eventSubs == nil {
		r.eventSubs = make(map[chan LiveEvent]struct{})
	}
	r.eventSubs[ch] = struct{}{}
	r.eventsMu.Unlock()
	unsubscribe := func() {
		r.eventsMu.Lock()
		if _, ok := r.eventSubs[ch]; ok {
			delete(r.eventSubs, ch)
			close(ch)
		}
		r.eventsMu.Unlock()
	}
	return ch, unsubscribe
}

func (r *Runtime) Snapshot(ctx context.Context) BotSnapshot {
	selected, model := r.selection(ctx)
	accountID := ""
	if selected == "antigravity" {
		accountID = r.safeAntigravityAccount(ctx)
	}
	r.activeMu.Lock()
	activeID := r.activeJob
	startedAt := r.activeStartedAt
	action := r.activeAction
	steps := r.activeSteps
	r.activeMu.Unlock()
	elapsed := int64(0)
	if activeID != 0 && !startedAt.IsZero() {
		elapsed = max(int64(time.Since(startedAt).Seconds()), 0)
	}
	metrics, _ := r.store.Metrics(ctx)
	installed := make([]string, 0, len(provider.SupportedNames()))
	for _, name := range provider.SupportedNames() {
		canonical := provider.CanonicalName(name)
		if canonical == "antigravity" {
			continue
		}
		if provider.Available(name) {
			installed = append(installed, canonical)
		}
	}
	var agyAccounts []antigravity.Account
	if provider.Available("agy") {
		if accts, err := antigravity.Accounts(r.serviceDataDir); err == nil {
			agyAccounts = accts
		}
	}
	if agyAccounts == nil {
		agyAccounts = []antigravity.Account{}
	}
	ttsProvider := ""
	if r.synthesizer != nil {
		ttsProvider = r.synthesizer.Name()
	}
	return BotSnapshot{
		ID:                  r.config.ID,
		Name:                r.config.Name,
		Soul:                r.config.Soul,
		Workspace:           r.config.Workspace,
		Provider:            selected,
		ProviderDisplay:     r.providerDisplayNameForAccount(selected, accountID),
		Model:               model,
		AccountID:           accountID,
		Manager:             r.config.Manager,
		Timezone:            r.botTimezone(),
		TurnTimeout:         r.turnTimeout().String(),
		ActiveJobID:         activeID,
		ActiveElapsedSec:    elapsed,
		ActiveAction:        action,
		ActiveSteps:         steps,
		QueuedCount:         metrics.QueuedCount,
		UndeliveredCount:    metrics.UndeliveredCount,
		EnabledSchedules:    metrics.EnabledSchedulesCount,
		InstalledProviders:  installed,
		AntigravityAccounts: agyAccounts,
		AutoMemory:          r.autoMemoryEnabled(ctx),
		VoiceReply:          r.voiceReplyEnabled(ctx),
		TurnSummary:         r.turnSummaryEnabled(ctx),
		ChatLang:            r.ChatLangMode(ctx),
		TTSAvailable:        r.synthesizer != nil,
		TTSProvider:         ttsProvider,
	}
}

func (r *Runtime) PreviewSystemPrompt(ctx context.Context) PromptPreview {
	selected, _ := r.selection(ctx)
	soul := strings.TrimSpace(r.config.Soul)
	memoryBytes, _ := os.ReadFile(filepath.Join(r.dataDir, "MEMORY.md"))
	boundedMemory := truncateText(string(memoryBytes), 6000)
	disabledSkills, _ := skill.NewDisabledStore(r.dataDir).Load()
	skillText, err := r.skillPrompt(selected, disabledSkills)
	if err != nil {
		skillText = ""
	}
	toolsText := "Use tgbot-schedule list|show|create|pause|resume|delete|run|runs to manage this Bot's own scheduled reminders and agent tasks."
	if r.config.Manager {
		toolsText += "\n\nThis Bot is a Tgbot Manager with tgbot-manager tools enabled."
	}
	fileText := "When referring to a local file in your reply, use a Markdown link with the file path as its destination."

	sections := []PromptPreviewSection{
		{Name: "soul", Bytes: len(soul)},
		{Name: "memory", Bytes: len(boundedMemory)},
		{Name: "skills", Bytes: len(skillText)},
		{Name: "tools", Bytes: len(toolsText)},
		{Name: "files", Bytes: len(fileText)},
	}
	var parts []string
	if soul != "" {
		parts = append(parts, soul)
	}
	if boundedMemory != "" {
		parts = append(parts, boundedMemory)
	}
	if skillText != "" {
		parts = append(parts, skillText)
	}
	parts = append(parts, toolsText, fileText)
	assembled := strings.Join(parts, "\n\n")
	return PromptPreview{
		TotalBytes: len(assembled),
		Sections:   sections,
		Content:    assembled,
	}
}

func (r *Runtime) EnqueueWebhookJob(ctx context.Context, hook store.Webhook, sourceKey, prompt string) (store.Job, error) {
	job, err := r.store.EnqueueWebhookJob(ctx, hook, r.config.OwnerID, sourceKey, prompt)
	if err != nil {
		return store.Job{}, err
	}
	select {
	case r.queue <- job:
		r.publishEvent(LiveEvent{Type: "queue_update", JobID: job.ID, Message: "Webhook: " + hook.Name})
	default:
		return job, errors.New("bot queue is full")
	}
	return job, nil
}

func (r *Runtime) ModelsCatalog(ctx context.Context, providerName, accountID string) ([]provider.Model, error) {
	selected, _ := r.selection(ctx)
	if providerName != "" {
		selected = provider.CanonicalName(providerName)
		if selected == "" {
			return nil, errors.New("unsupported provider")
		}
	}
	if selected == "antigravity" && accountID == "" && providerName == "" {
		accountID = r.safeAntigravityAccount(ctx)
	}
	return r.loadModelCatalog(ctx, selected, accountID)
}

func (r *Runtime) SwitchProviderAndAccount(ctx context.Context, target, accountID string) (string, error) {
	canonical := provider.CanonicalName(target)
	if canonical == "" {
		return "", errors.New("unsupported provider")
	}
	current, _ := r.selection(ctx)
	currentAccountID := ""
	if current == "antigravity" {
		currentAccountID = r.safeAntigravityAccount(ctx)
	}
	if current == canonical && currentAccountID == accountID {
		return "Provider is already " + r.providerDisplayNameForAccount(current, currentAccountID) + ".", nil
	}
	if _, err := newProviderForAccount(canonical, r.dataDir, r.serviceDataDir, accountID); err != nil {
		return "", err
	}
	model, err := r.modelForProvider(ctx, canonical, accountID)
	if err != nil {
		return "", err
	}
	agyHome := ""
	if canonical == "antigravity" {
		agyHome, err = antigravity.ProfileDirectory(r.serviceDataDir, accountID)
		if err != nil {
			return "", err
		}
	}
	if err := checkProviderAuthentication(canonical, model, agyHome); err != nil {
		return "", err
	}
	if canonical == "pi" && !r.isProviderTurnActive("pi") {
		if err := removePiSession(r.dataDir); err != nil {
			return "", err
		}
	}
	if canonical == "antigravity" {
		err = r.store.SwitchAntigravityAccount(ctx, accountID)
	} else {
		err = r.store.SwitchProvider(ctx, canonical)
	}
	if err != nil {
		return "", err
	}
	r.clearLegacyReplyKeyboardOnce(ctx, r.config.OwnerID)
	msg := "Provider switched to " + r.providerDisplayNameForAccount(canonical, accountID) + "."
	r.publishEvent(LiveEvent{Type: "queue_update", Message: msg})
	return msg, nil
}

func (r *Runtime) SetModelOverride(ctx context.Context, providerName, accountID, model string) error {
	selected, _ := r.selection(ctx)
	if providerName != "" {
		selected = provider.CanonicalName(providerName)
		if selected == "" {
			return errors.New("unsupported provider")
		}
	}
	if selected == "antigravity" && accountID == "" && providerName == "" {
		accountID = r.safeAntigravityAccount(ctx)
	}
	if len([]rune(model)) > 128 {
		return errors.New("model ID must be at most 128 characters")
	}
	for _, ch := range model {
		if ch == '\r' || ch == '\n' {
			return errors.New("model ID must be a single line")
		}
	}
	key := modelStateKey(selected, accountID)
	var err error
	if model == "" {
		err = r.store.DeleteState(ctx, key)
	} else {
		err = r.store.SetState(ctx, key, model)
	}
	if err == nil {
		r.clearLegacyReplyKeyboardOnce(ctx, r.config.OwnerID)
		r.publishEvent(LiveEvent{Type: "queue_update", Message: "Model updated"})
	}
	return err
}

func (r *Runtime) StopActiveJob() bool {
	return r.requestStopJob(0)
}

func (r *Runtime) SendWorkspaceFileToOwner(ctx context.Context, relPath string) error {
	return r.sendWorkspaceFile(ctx, r.config.OwnerID, relPath)
}

func (r *Runtime) RetryUndeliveredNow(ctx context.Context) {
	r.retryUndeliveredJobs(ctx)
}

func (r *Runtime) ClearConversationState(ctx context.Context, reset bool) (string, error) {
	msg, err := r.clearConversation(ctx, reset)
	if err == nil {
		r.publishEvent(LiveEvent{Type: "queue_update", Message: msg})
	}
	return msg, err
}

func (r *Runtime) Store() *store.Store      { return r.store }
func (r *Runtime) DataDir() string          { return r.dataDir }
func (r *Runtime) ServiceDataDir() string   { return r.serviceDataDir }
func (r *Runtime) Workspace() string        { return r.config.Workspace }
func (r *Runtime) Config() config.BotConfig { return r.config }
