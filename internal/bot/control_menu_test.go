package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"tgbot/internal/config"
	"tgbot/internal/provider"
	"tgbot/internal/provider/antigravity"
	"tgbot/internal/store"
)

type menuTestRuntime struct {
	runtime              *Runtime
	sent                 *[]string
	markups              *[]string
	disableNotifications *[]string
	answers              *[]string
	deleted              *[]string
	close                func()
}

func newMenuTestRuntime(t *testing.T) *menuTestRuntime {
	t.Helper()
	dataDir := t.TempDir()
	persistence, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	var markups []string
	var disableNotifications []string
	var answers []string
	var deleted []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		method := filepath.Base(request.URL.Path)
		switch method {
		case "sendRichMessage", "editMessageText":
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sent = append(sent, readRichText(t, request))
			markups = append(markups, request.FormValue("reply_markup"))
			disableNotifications = append(disableNotifications, request.FormValue("disable_notification"))
			writeRichResponse(w, len(sent), 42)
		case "answerCallbackQuery":
			_ = request.ParseMultipartForm(1 << 20)
			answers = append(answers, request.FormValue("text"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		case "deleteMessage":
			_ = request.ParseMultipartForm(1 << 20)
			deleted = append(deleted, request.FormValue("message_id"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			http.Error(w, "unexpected method "+method, http.StatusNotFound)
		}
	}))
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{
		config:         config.BotConfig{ID: "menu-test", Name: "Menu Test", OwnerID: 42, Provider: "codex", Workspace: t.TempDir()},
		dataDir:        dataDir,
		serviceDataDir: dataDir,
		store:          persistence,
		telegram:       telegram,
	}
	closeFn := func() { api.Close(); _ = persistence.Close() }
	t.Cleanup(closeFn)
	return &menuTestRuntime{runtime: runtime, sent: &sent, markups: &markups, disableNotifications: &disableNotifications, answers: &answers, deleted: &deleted, close: closeFn}
}

func TestMainInlineKeyboardLayout(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	keyboard := fixture.runtime.mainKeyboard(context.Background())
	if len(keyboard.InlineKeyboard) != 3 {
		t.Fatalf("main inline keyboard rows = %#v", keyboard.InlineKeyboard)
	}
	if keyboard.InlineKeyboard[0][0].Text != "Provider · codex" || keyboard.InlineKeyboard[0][0].CallbackData != cbProvider {
		t.Fatalf("provider button = %+v", keyboard.InlineKeyboard[0][0])
	}
	if keyboard.InlineKeyboard[0][1].Text != "Model · default" || keyboard.InlineKeyboard[0][1].CallbackData != cbModelsPage+"0" {
		t.Fatalf("model button = %+v", keyboard.InlineKeyboard[0][1])
	}
	if len(keyboard.InlineKeyboard[1]) != 3 || keyboard.InlineKeyboard[2][0].CallbackData != cbClose {
		t.Fatalf("control rows = %#v", keyboard.InlineKeyboard[1:])
	}
}

func TestInlineCallbacksSwitchProvidersPaginateModelsAndClose(t *testing.T) {
	binDir := t.TempDir()
	codexCLI := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\nif [ \"$1\" = debug ] && [ \"$2\" = models ]; then echo '{\"models\":[{\"slug\":\"dynamic-model-id\",\"display_name\":\"Dynamic Model\",\"visibility\":\"list\",\"supported_in_api\":true},{\"slug\":\"second-model-id\",\"display_name\":\"Second Model\",\"visibility\":\"list\",\"supported_in_api\":true},{\"slug\":\"third-model-id\",\"display_name\":\"Third Model\",\"visibility\":\"list\",\"supported_in_api\":true}]}' ; exit 0; fi\necho unsupported >&2\nexit 1\n"
	if err := os.WriteFile(codexCLI, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	ctx := context.Background()

	cbUpdate := func(id int64, data string) {
		runtime.handleUpdate(ctx, runtime.telegram, &models.Update{
			ID: id,
			CallbackQuery: &models.CallbackQuery{
				ID:   "cb-" + data,
				From: models.User{ID: 42},
				Data: data,
				Message: models.MaybeInaccessibleMessage{
					Type: models.MaybeInaccessibleMessageTypeMessage,
					Message: &models.Message{
						ID:   10,
						Chat: models.Chat{ID: 42, Type: "private"},
					},
				},
			},
		})
	}

	// Non-owner callback is ignored.
	runtime.handleUpdate(ctx, runtime.telegram, &models.Update{
		ID: 1,
		CallbackQuery: &models.CallbackQuery{
			ID:   "ignored",
			From: models.User{ID: 999},
			Data: cbProvider,
			Message: models.MaybeInaccessibleMessage{
				Type:    models.MaybeInaccessibleMessageTypeMessage,
				Message: &models.Message{ID: 10, Chat: models.Chat{ID: 42, Type: "private"}},
			},
		},
	})
	if len(*fixture.sent) != 0 {
		t.Fatalf("non-owner callback produced output: %#v", *fixture.sent)
	}

	// Open provider selector.
	cbUpdate(2, cbProvider)
	lastMarkup := (*fixture.markups)[len(*fixture.markups)-1]
	if !strings.Contains(lastMarkup, cbSetProvider+"codex") || strings.Contains(lastMarkup, cbSetProvider+"claude") {
		t.Fatalf("provider inline markup = %s", lastMarkup)
	}

	// Open model selector.
	cbUpdate(3, cbModelsPage+"0")
	var modelMarkup models.InlineKeyboardMarkup
	if err := json.Unmarshal([]byte((*fixture.markups)[len(*fixture.markups)-1]), &modelMarkup); err != nil {
		t.Fatal(err)
	}
	if modelMarkup.InlineKeyboard[0][0].CallbackData != cbSetModel+"dynamic-model-id" {
		t.Fatalf("first model button = %+v", modelMarkup.InlineKeyboard[0][0])
	}

	// Select model via stateless callback.
	cbUpdate(4, cbSetModel+"dynamic-model-id")
	var selected string
	found, err := runtime.store.GetState(ctx, "selected_model_codex", &selected)
	if err != nil || !found || selected != "dynamic-model-id" {
		t.Fatalf("selected model = %q, found=%v, err=%v", selected, found, err)
	}

	// Close menu.
	cbUpdate(5, cbClose)
	if !strings.Contains((*fixture.sent)[len(*fixture.sent)-1], "Menu closed") {
		t.Fatalf("close reply = %q", (*fixture.sent)[len(*fixture.sent)-1])
	}

	// Test custom model text input.
	cbUpdate(6, cbCustomMod)
	if !runtime.handleControlText(ctx, 42, "  custom/model  ") {
		t.Fatal("custom model text was not handled")
	}
	if found, err := runtime.store.GetState(ctx, "selected_model_codex", &selected); err != nil || !found || selected != "custom/model" {
		t.Fatalf("custom model = %q, found=%v, err=%v", selected, found, err)
	}

	// Queue and Usage callbacks succeed.
	cbUpdate(7, cbQueue)
	if !strings.Contains((*fixture.sent)[len(*fixture.sent)-1], "Queued:") {
		t.Fatalf("queue reply = %q", (*fixture.sent)[len(*fixture.sent)-1])
	}
	cbUpdate(8, cbUsage)
	if !strings.Contains((*fixture.sent)[len(*fixture.sent)-1], "All time:") {
		t.Fatalf("usage reply = %q", (*fixture.sent)[len(*fixture.sent)-1])
	}
}

func TestAntigravityDisplayNameAndAccountFallback(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	ctx := context.Background()
	account, err := antigravity.AddAccount(runtime.serviceDataDir, "work")
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.store.SwitchAntigravityAccount(ctx, account.ID); err != nil {
		t.Fatal(err)
	}
	if got := runtime.providerDisplayName(ctx, "antigravity"); got != "agy · work" {
		t.Fatalf("selected Antigravity provider label = %q", got)
	}
	// Removing the account should cause safeAntigravityAccount to fall back to CLI default.
	if _, err := antigravity.RemoveAccount(runtime.serviceDataDir, account.ID); err != nil {
		t.Fatal(err)
	}
	if got := runtime.safeAntigravityAccount(ctx); got != "" {
		t.Fatalf("expected fallback to CLI default, got %q", got)
	}
}

func TestApplyMenuModelValidatesPersistsAndClearsModel(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	ctx := context.Background()
	runtime.applyMenuModel(ctx, 42, "codex", "", "gpt-dynamic")
	var model string
	if found, err := runtime.store.GetState(ctx, "selected_model_codex", &model); err != nil || !found || model != "gpt-dynamic" {
		t.Fatalf("model = %q, %v, %v", model, found, err)
	}
	runtime.applyMenuModel(ctx, 42, "codex", "", strings.Repeat("界", 129))
	if !strings.Contains((*fixture.sent)[1], "at most 128") {
		t.Fatalf("invalid model response = %#v", *fixture.sent)
	}
	runtime.applyMenuModel(ctx, 42, "codex", "", "line\nbreak")
	if !strings.Contains((*fixture.sent)[2], "one line") {
		t.Fatalf("newline model response = %#v", *fixture.sent)
	}
	runtime.applyMenuModel(ctx, 42, "codex", "", "")
	if found, err := runtime.store.GetState(ctx, "selected_model_codex", &model); err != nil || found {
		t.Fatalf("model not cleared = %q, %v, %v", model, found, err)
	}
}

func TestApplyMenuProviderSwitchesToCodexWithGatewayConfig(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	runtime.config.Provider = "pi"
	runtime.provider = &trackingProvider{name: "pi"}
	runtime.providerKey = "pi"
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	if err := os.Mkdir(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	configFile := `model_provider = "magpie"
model = "group/gpt-6.3-astra"
[model_providers.magpie]
name = "Magpie"
base_url = "http://127.0.0.1:3425/v1"
wire_api = "responses"
env_key = "TGBOT_TEST_GATEWAY_KEY"
`
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(configFile), 0o600); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	script := `#!/bin/sh
if [ "$*" = 'login status' ]; then
    echo 'Not logged in' >&2
    exit 1
fi
[ "$1" = exec ] && [ -r "$HOME/.codex/config.toml" ] && [ "$TGBOT_TEST_GATEWAY_KEY" = sample ] || exit 2
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"gateway reply"}}'
`
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("TGBOT_TEST_GATEWAY_KEY", "sample")
	ctx := context.Background()
	runtime.applyMenuProvider(ctx, 42, "codex", "")
	var selected string
	if found, err := runtime.store.GetState(ctx, "selected_provider", &selected); err != nil || !found || selected != "codex" {
		t.Fatalf("provider = %q, %v, %v, Telegram replies = %v", selected, found, err, *fixture.sent)
	}
	if err := runtime.ensureProvider(selected, ""); err != nil {
		t.Fatal(err)
	}
	result, err := runtime.provider.Turn(ctx, provider.TurnInput{Prompt: "ping", CWD: runtime.config.Workspace}, nil)
	if err != nil || result.Text != "gateway reply" {
		t.Fatalf("Codex turn = %q, %v", result.Text, err)
	}
}

func TestStopProgressCallbackTargetsMatchingActiveJob(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	cancelled := false
	runtime.activeJob = 77
	runtime.activeStop = func() { cancelled = true }
	if runtime.requestStopJob(99) || cancelled {
		t.Fatal("stopped wrong job ID")
	}
	if !runtime.requestStopJob(77) || !cancelled {
		t.Fatal("failed to stop matching job ID")
	}
}

func TestLegacyReplyKeyboardButtonsRemoveKeyboardAndNeverTriggerAgent(t *testing.T) {
	ctx := context.Background()

	// 1. Hide menu removes legacy reply keyboard, persists cleared flag, and queues nothing.
	hideFixture := newMenuTestRuntime(t)
	hideFixture.runtime.handleUpdate(ctx, hideFixture.runtime.telegram, &models.Update{
		ID: 1,
		Message: &models.Message{
			ID:   1,
			From: &models.User{ID: 42},
			Chat: models.Chat{ID: 42, Type: "private"},
			Text: "Hide menu",
		},
	})
	if len(*hideFixture.sent) != 1 || !strings.Contains((*hideFixture.sent)[0], "Menu hidden") {
		t.Fatalf("Hide menu sent = %#v", *hideFixture.sent)
	}
	if !strings.Contains((*hideFixture.markups)[0], `"remove_keyboard":true`) {
		t.Fatalf("Hide menu markup = %s", (*hideFixture.markups)[0])
	}
	if jobs, err := hideFixture.runtime.store.QueuedJobs(ctx); err != nil || len(jobs) != 0 {
		t.Fatalf("Hide menu queued jobs = %#v, err=%v", jobs, err)
	}
	var cleared bool
	if found, err := hideFixture.runtime.store.GetState(ctx, legacyReplyKeyboardClearedKey, &cleared); err != nil || !found || !cleared {
		t.Fatalf("cleared flag = %v, found=%v, err=%v", cleared, found, err)
	}

	// Hide menu should also win over custom-model mode.
	hideFixture.runtime.control = controlMenuState{mode: "custom-model", modelProvider: "codex"}
	hideFixture.runtime.handleUpdate(ctx, hideFixture.runtime.telegram, &models.Update{
		ID: 2,
		Message: &models.Message{
			ID:   2,
			From: &models.User{ID: 42},
			Chat: models.Chat{ID: 42, Type: "private"},
			Text: "Hide menu",
		},
	})
	var model string
	if found, err := hideFixture.runtime.store.GetState(ctx, "selected_model_codex", &model); err != nil || found {
		t.Fatalf("Hide menu should not set model, got %q (found=%v, err=%v)", model, found, err)
	}

	// 2. Remaining legacy ReplyKeyboard buttons remove keyboard, show inline controls, and queue nothing.
	labels := []string{
		"Provider · codex",
		"Model · default",
		"← Back",
		"Use provider default",
		"Enter model ID",
	}
	for i, label := range labels {
		f := newMenuTestRuntime(t)
		f.runtime.handleUpdate(ctx, f.runtime.telegram, &models.Update{
			ID: int64(i + 1),
			Message: &models.Message{
				ID:   i + 1,
				From: &models.User{ID: 42},
				Chat: models.Chat{ID: 42, Type: "private"},
				Text: label,
			},
		})
		if len(*f.markups) < 2 || !strings.Contains((*f.markups)[0], `"remove_keyboard":true`) {
			t.Fatalf("%q did not remove legacy keyboard first: markups=%#v", label, *f.markups)
		}
		if len(*f.deleted) != 1 {
			t.Fatalf("%q did not delete helper keyboard-removal message: deleted=%#v", label, *f.deleted)
		}
		if !strings.Contains((*f.markups)[len(*f.markups)-1], `"inline_keyboard"`) {
			t.Fatalf("%q did not send inline controls: markups=%#v", label, *f.markups)
		}
		if jobs, err := f.runtime.store.QueuedJobs(ctx); err != nil || len(jobs) != 0 {
			t.Fatalf("%q queued jobs = %#v, err=%v", label, jobs, err)
		}
	}

	// 3. /menu sends ReplyKeyboardRemove exactly once per Bot (and deletes helper message).
	menuFixture := newMenuTestRuntime(t)
	menuFixture.runtime.handleUpdate(ctx, menuFixture.runtime.telegram, &models.Update{
		ID: 1,
		Message: &models.Message{
			ID:   1,
			From: &models.User{ID: 42},
			Chat: models.Chat{ID: 42, Type: "private"},
			Text: "/menu",
		},
	})
	if len(*menuFixture.markups) != 2 || !strings.Contains((*menuFixture.markups)[0], `"remove_keyboard":true`) || !strings.Contains((*menuFixture.markups)[1], `"inline_keyboard"`) {
		t.Fatalf("first /menu markups = %#v", *menuFixture.markups)
	}
	if len(*menuFixture.deleted) != 1 {
		t.Fatalf("first /menu deleted = %#v, want 1", *menuFixture.deleted)
	}
	menuFixture.runtime.handleUpdate(ctx, menuFixture.runtime.telegram, &models.Update{
		ID: 2,
		Message: &models.Message{
			ID:   2,
			From: &models.User{ID: 42},
			Chat: models.Chat{ID: 42, Type: "private"},
			Text: "/menu",
		},
	})
	if len(*menuFixture.markups) != 3 || !strings.Contains((*menuFixture.markups)[2], `"inline_keyboard"`) || strings.Contains((*menuFixture.markups)[2], `"remove_keyboard"`) {
		t.Fatalf("second /menu should not send remove_keyboard again: markups=%#v", *menuFixture.markups)
	}
}

func TestLegacyReplyKeyboardSilentCleanupOnModelOverrideAndFirstReply(t *testing.T) {
	ctx := context.Background()

	// 1. SetModelOverride triggers silent remove_keyboard + deleteMessage once.
	modelFixture := newMenuTestRuntime(t)
	if err := modelFixture.runtime.SetModelOverride(ctx, "codex", "", "model-a"); err != nil {
		t.Fatal(err)
	}
	if len(*modelFixture.markups) != 1 || !strings.Contains((*modelFixture.markups)[0], `"remove_keyboard":true`) {
		t.Fatalf("SetModelOverride markups = %#v", *modelFixture.markups)
	}
	if len(*modelFixture.disableNotifications) != 1 || (*modelFixture.disableNotifications)[0] != "true" {
		t.Fatalf("expected silent disable_notification=true, got %#v", *modelFixture.disableNotifications)
	}
	if len(*modelFixture.deleted) != 1 {
		t.Fatalf("expected helper message deleted once, got %#v", *modelFixture.deleted)
	}
	if err := modelFixture.runtime.SetModelOverride(ctx, "codex", "", "model-b"); err != nil {
		t.Fatal(err)
	}
	if len(*modelFixture.markups) != 1 {
		t.Fatalf("second SetModelOverride should send zero Telegram messages, got %#v", *modelFixture.markups)
	}

	// 2. deliverRichReply attaches remove_keyboard on first reply without extra messages or deletes.
	replyFixture := newMenuTestRuntime(t)
	job1, inserted, err := replyFixture.runtime.store.Enqueue(ctx, 100, 42, 100, "hi")
	if err != nil || !inserted {
		t.Fatalf("enqueue job1: %v, inserted=%v", err, inserted)
	}
	if err := replyFixture.runtime.deliverRichReply(ctx, job1, "first reply", false); err != nil {
		t.Fatal(err)
	}
	if len(*replyFixture.markups) != 1 || !strings.Contains((*replyFixture.markups)[0], `"remove_keyboard":true`) {
		t.Fatalf("first deliverRichReply markups = %#v", *replyFixture.markups)
	}
	if len(*replyFixture.deleted) != 0 {
		t.Fatalf("deliverRichReply should not delete any message, got %#v", *replyFixture.deleted)
	}
	if !replyFixture.runtime.isLegacyReplyKeyboardCleared(ctx) {
		t.Fatal("expected legacy_reply_keyboard_cleared flag after first reply")
	}

	job2, inserted, err := replyFixture.runtime.store.Enqueue(ctx, 101, 42, 101, "hi2")
	if err != nil || !inserted {
		t.Fatalf("enqueue job2: %v, inserted=%v", err, inserted)
	}
	if err := replyFixture.runtime.deliverRichReply(ctx, job2, "second reply", false); err != nil {
		t.Fatal(err)
	}
	if len(*replyFixture.markups) != 2 || (*replyFixture.markups)[1] != "" {
		t.Fatalf("second deliverRichReply should not include reply_markup, got %#v", *replyFixture.markups)
	}
}
