package webapp

import (
	"context"

	"tgbot/internal/bot"
	"tgbot/internal/config"
	"tgbot/internal/provider"
	"tgbot/internal/store"
)

// BotSummary is the manager-level status record for one Bot.
type BotSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Workspace string `json:"workspace"`
	Manager   bool   `json:"manager"`
	OwnerID   int64  `json:"ownerId"`
}

// BotHandle is the subset of *bot.Runtime used by the Mini App API server.
type BotHandle interface {
	Snapshot(ctx context.Context) bot.BotSnapshot
	ModelsCatalog(ctx context.Context, providerName, accountID string) ([]provider.Model, error)
	SwitchProviderAndAccount(ctx context.Context, target, accountID string) (string, error)
	SetModelOverride(ctx context.Context, providerName, accountID, model string) error
	StopActiveJob() bool
	SendWorkspaceFileToOwner(ctx context.Context, relPath string) error
	RetryUndeliveredNow(ctx context.Context)
	ClearConversationState(ctx context.Context, reset bool) (string, error)
	WakeScheduler()
	RunScheduledTaskNow(ctx context.Context, taskID string) (store.ScheduledRun, error)
	UsageCapStatus(ctx context.Context) bot.UsageCapStatus
	PreviewSystemPrompt(ctx context.Context) bot.PromptPreview
	EnqueueWebhookJob(ctx context.Context, hook store.Webhook, sourceKey, prompt string) (store.Job, error)
	SetAutoMemory(ctx context.Context, enabled bool) error
	SetVoiceReply(ctx context.Context, enabled bool) error
	SetTurnSummary(ctx context.Context, enabled bool) error
	SetChatLang(ctx context.Context, lang string) error
	SubscribeEvents() (<-chan bot.LiveEvent, func())
	Store() *store.Store
	DataDir() string
	ServiceDataDir() string
	Workspace() string
	Config() config.BotConfig
}

// Backend bridges the Mini App HTTP server to the running Supervisor.
type Backend interface {
	DataDir() string
	ConfigPath() string
	BotAuthInfo(botID string) (token string, ownerID int64, isManager bool, exists bool)
	BotHandle(botID string) (BotHandle, bool)
	ListBots() []BotSummary
	StopBot(botID string) error
	RestartBot(botID string) error
	Reload() error
	UpdateBotSoul(botID, soul string) error
}
