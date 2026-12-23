package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"tgbot/internal/config"
	"tgbot/internal/provider"
	"tgbot/internal/provider/antigravity"
	"tgbot/internal/store"
)

type menuTestRuntime struct {
	runtime *Runtime
	sent    *[]string
	close   func()
}

func newMenuTestRuntime(t *testing.T) *menuTestRuntime {
	t.Helper()
	dataDir := t.TempDir()
	persistence, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "sendMessage" {
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sent = append(sent, request.FormValue("text"))
		w.Header().Set("Content-Type", "application/json")
		body, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"message_id": len(sent), "date": 1, "chat": map[string]any{"id": 42, "type": "private"}, "text": request.FormValue("text")}})
		_, _ = fmt.Fprintln(w, string(body))
	}))
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{ID: "menu-test", Name: "Menu Test", OwnerID: 42, Provider: "codex", Workspace: t.TempDir()}, dataDir: dataDir, serviceDataDir: dataDir, store: persistence, telegram: telegram}
	closeFn := func() { api.Close(); _ = persistence.Close() }
	t.Cleanup(closeFn)
	return &menuTestRuntime{runtime: runtime, sent: &sent, close: closeFn}
}

func TestMainKeyboardKeepsUsefulButtonsWithoutEmoji(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	keyboard := fixture.runtime.mainKeyboard(context.Background())
	if len(keyboard.Keyboard) != 2 || len(keyboard.Keyboard[0]) != 2 || len(keyboard.Keyboard[1]) != 1 {
		t.Fatalf("main keyboard layout = %#v", keyboard.Keyboard)
	}
	want := [][]string{{"Provider · codex", "Model · default"}, {"Hide menu"}}
	for rowIndex, row := range keyboard.Keyboard {
		for buttonIndex, button := range row {
			if button.Text != want[rowIndex][buttonIndex] {
				t.Errorf("button[%d][%d] = %q, want %q", rowIndex, buttonIndex, button.Text, want[rowIndex][buttonIndex])
			}
			for _, emoji := range []string{"🤖", "🧠", "📊", "⌨️"} {
				if strings.Contains(button.Text, emoji) {
					t.Errorf("button %q still contains emoji %q", button.Text, emoji)
				}
			}
		}
	}
}

func TestReplyKeyboardDynamicallyListsProvidersAndModels(t *testing.T) {
	binDir := t.TempDir()
	codexCLI := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\nif [ \"$1\" = debug ] && [ \"$2\" = models ]; then echo '{\"models\":[{\"slug\":\"dynamic-model-id\",\"display_name\":\"Dynamic Model\",\"visibility\":\"list\",\"supported_in_api\":true},{\"slug\":\"second-model-id\",\"display_name\":\"Second Model\",\"visibility\":\"list\",\"supported_in_api\":true},{\"slug\":\"third-model-id\",\"display_name\":\"Third Model\",\"visibility\":\"list\",\"supported_in_api\":true}]}' ; exit 0; fi\necho unsupported >&2\nexit 1\n"
	if err := os.WriteFile(codexCLI, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	var sent []map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		defer request.Body.Close()
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		item := map[string]string{"text": request.FormValue("text"), "markup": request.FormValue("reply_markup")}
		sent = append(sent, item)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": len(sent), "date": 1, "chat": map[string]any{"id": 42, "type": "private"}, "text": item["text"]}})
	}))
	defer server.Close()

	dataDir := t.TempDir()
	workspace := t.TempDir()
	persistence, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(server.URL), tg.WithHTTPClient(time.Minute, server.Client()), tg.WithWorkers(1))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{ID: "menu-test", Name: "Menu Test", OwnerID: 42, Provider: "codex", Workspace: workspace}, dataDir: dataDir, store: persistence, telegram: telegram}
	ctx := context.Background()
	update := func(id int, text string) {
		runtime.handleUpdate(ctx, telegram, &models.Update{ID: int64(id), Message: &models.Message{ID: id, From: &models.User{ID: 42}, Chat: models.Chat{ID: 42, Type: "private"}, Text: text}})
	}
	update(1, "/start")
	if len(sent) != 1 || !strings.Contains(sent[0]["markup"], "one_time_keyboard") || !strings.Contains(sent[0]["text"], "codex") {
		t.Fatalf("start response = %#v", sent)
	}
	update(2, providerButtonPrefix+"codex")
	if len(sent) != 2 || !strings.Contains(sent[1]["markup"], "codex") || strings.Contains(sent[1]["markup"], "claude") {
		t.Fatalf("available provider keyboard = %#v", sent[1])
	}
	update(3, backButton)
	update(4, modelButtonPrefix+"default")
	if len(sent) != 4 || !strings.Contains(sent[3]["markup"], "1 · Dynamic Model") {
		t.Fatalf("dynamic model keyboard = %#v", sent[3])
	}
	var modelKeyboard struct {
		Keyboard [][]models.KeyboardButton `json:"keyboard"`
	}
	if err := json.Unmarshal([]byte(sent[3]["markup"]), &modelKeyboard); err != nil {
		t.Fatalf("decode model keyboard: %v", err)
	}
	if len(modelKeyboard.Keyboard) != 6 {
		t.Fatalf("model keyboard rows = %d, want three models and three controls: %#v", len(modelKeyboard.Keyboard), modelKeyboard.Keyboard)
	}
	for index, row := range modelKeyboard.Keyboard {
		if len(row) != 1 {
			t.Fatalf("model keyboard row %d has %d buttons, want one: %#v", index, len(row), row)
		}
	}
	for index, want := range []string{"1 · Dynamic Model", "2 · Second Model", "3 · Third Model"} {
		if modelKeyboard.Keyboard[index][0].Text != want {
			t.Fatalf("model row %d = %q, want %q", index, modelKeyboard.Keyboard[index][0].Text, want)
		}
	}
	update(5, "1 · Dynamic Model")
	var selected string
	found, err := persistence.GetState(ctx, "selected_model_codex", &selected)
	if err != nil || !found || selected != "dynamic-model-id" {
		t.Fatalf("selected model = %q, found=%v, err=%v", selected, found, err)
	}
	update(6, hideMenuButton)
	var removedKeyboard models.ReplyKeyboardRemove
	if err := json.Unmarshal([]byte(sent[5]["markup"]), &removedKeyboard); err != nil || !removedKeyboard.RemoveKeyboard {
		t.Fatalf("hide-menu markup = %q, decoded = %+v, error = %v", sent[5]["markup"], removedKeyboard, err)
	}
	update(7, "/menu")
	if len(sent) != 7 || !strings.Contains(sent[6]["markup"], "one_time_keyboard") {
		t.Fatalf("menu response = %#v", sent)
	}
}

func TestCustomModelMenuAndProviderErrorResponses(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	runtime.showCustomModelInput(context.Background(), 42, "codex", "", "catalog unavailable")
	if len(*fixture.sent) != 1 || (*fixture.sent)[0] != "catalog unavailable" {
		t.Fatalf("custom input reply = %#v", *fixture.sent)
	}
	if runtime.control.mode != "models" || runtime.control.modelProvider != "codex" {
		t.Fatalf("model control state = %#v", runtime.control)
	}
	runtime.sendProviderError(context.Background(), 42, "provider failed")
	if len(*fixture.sent) != 2 || (*fixture.sent)[1] != "provider failed" {
		t.Fatalf("error reply = %#v", *fixture.sent)
	}
	if runtime.providerDisplayName(context.Background(), "codex") != "codex" || runtime.providerDisplayNameForAccount("antigravity", "missing") != "agy" {
		t.Fatal("provider display fallback failed")
	}
	account, err := antigravity.AddAccount(runtime.serviceDataDir, "work")
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.store.SwitchAntigravityAccount(context.Background(), account.ID); err != nil {
		t.Fatal(err)
	}
	if got := runtime.providerDisplayName(context.Background(), "antigravity"); got != "agy · work" {
		t.Fatalf("selected Antigravity provider label = %q", got)
	}
	if err := os.WriteFile(filepath.Join(runtime.serviceDataDir, "providers", "antigravity", "accounts.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runtime.providerDisplayNameForAccount("antigravity", account.ID); got != "agy" {
		t.Fatalf("corrupt Antigravity registry label fallback = %q", got)
	}
	if modelLabel("") != "provider default" || modelLabel("model") != "model" || displayProviderName("antigravity") != "agy" || displayProviderName("pi") != "pi" {
		t.Fatal("provider/model labels failed")
	}
}

func TestControlTextHandlesProviderCustomModelAndPaging(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	ctx := context.Background()

	runtime.control = controlMenuState{mode: "provider", providerChoices: map[string]providerChoice{"codex": {name: "codex"}}}
	if !runtime.handleControlText(ctx, 42, "codex") {
		t.Fatal("provider selection was not handled")
	}
	if !strings.Contains((*fixture.sent)[0], "already") {
		t.Fatalf("same-provider result = %#v", *fixture.sent)
	}

	runtime.control = controlMenuState{mode: "models", modelProvider: "codex", modelChoices: map[string]string{"Model A": "model-a"}}
	if !runtime.handleControlText(ctx, 42, "Model A") {
		t.Fatal("model selection was not handled")
	}
	var selected string
	if found, err := runtime.store.GetState(ctx, "selected_model_codex", &selected); err != nil || !found || selected != "model-a" {
		t.Fatalf("selected model = %q, found=%v, err=%v", selected, found, err)
	}

	runtime.control = controlMenuState{mode: "models", modelProvider: "codex", modelChoices: map[string]string{defaultModelButton: ""}}
	if !runtime.handleControlText(ctx, 42, defaultModelButton) {
		t.Fatal("provider default was not handled")
	}
	if found, err := runtime.store.GetState(ctx, "selected_model_codex", &selected); err != nil || found {
		t.Fatalf("provider default left a stored model: %q, %v, %v", selected, found, err)
	}

	runtime.control = controlMenuState{mode: "models", modelProvider: "codex"}
	if !runtime.handleControlText(ctx, 42, enterModelButton) || runtime.control.mode != "custom-model" {
		t.Fatalf("custom model input state = %#v", runtime.control)
	}
	if !runtime.handleControlText(ctx, 42, "  custom/model  ") {
		t.Fatal("custom model text was not handled")
	}
	if found, err := runtime.store.GetState(ctx, "selected_model_codex", &selected); err != nil || !found || selected != "custom/model" {
		t.Fatalf("custom model = %q, found=%v, err=%v", selected, found, err)
	}

	models := make([]provider.Model, 11)
	for index := range models {
		models[index] = provider.Model{ID: fmt.Sprintf("model-%02d", index)}
	}
	runtime.control = controlMenuState{mode: "models", modelProvider: "codex", models: models}
	if !runtime.handleControlText(ctx, 42, nextPageButton) || runtime.control.modelPage != 1 {
		t.Fatalf("next model page = %#v", runtime.control)
	}
	if !runtime.handleControlText(ctx, 42, previousPageButton) || runtime.control.modelPage != 0 {
		t.Fatalf("previous model page = %#v", runtime.control)
	}

	runtime.control = controlMenuState{mode: "custom-model", modelProvider: "codex"}
	if runtime.handleControlText(ctx, 42, "/start") || runtime.control.mode != "" {
		t.Fatalf("slash command state = %#v", runtime.control)
	}
	runtime.control = controlMenuState{mode: "models"}
	if runtime.handleControlText(ctx, 42, "unrecognized button") || runtime.control.mode != "" {
		t.Fatalf("stale model choice state = %#v", runtime.control)
	}
}

func TestShowModelMenuFallsBackWhenProviderOrCatalogIsUnavailable(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	ctx := context.Background()

	runtime.config.Provider = "unknown"
	runtime.showModelMenu(ctx, 42)
	if len(*fixture.sent) != 1 || !strings.Contains((*fixture.sent)[0], "selected provider is unavailable") {
		t.Fatalf("unavailable provider fallback = %#v", *fixture.sent)
	}

	runtime.config.Provider = "codex"
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte("#!/bin/sh\necho unavailable >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	runtime.showModelMenu(ctx, 42)
	if len(*fixture.sent) != 2 || !strings.Contains((*fixture.sent)[1], "Could not load the provider model catalog") {
		t.Fatalf("catalog error fallback = %#v", *fixture.sent)
	}
}

func TestProviderMenuShowsInstalledProvidersAndHandlesAccountErrors(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	binDir := t.TempDir()
	for _, name := range []string{"codex", "claude", "codebuddy", "pi", "agy"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh"+string(rune(10))+"exit 0"+string(rune(10))), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)
	account, err := antigravity.AddAccount(runtime.serviceDataDir, "work")
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.store.SwitchAntigravityAccount(context.Background(), account.ID); err != nil {
		t.Fatal(err)
	}
	runtime.showProviderMenu(context.Background(), 42)
	if len(*fixture.sent) != 1 || !strings.Contains((*fixture.sent)[0], "Choose a provider") || runtime.control.mode != "provider" {
		t.Fatalf("installed provider menu = %#v", *fixture.sent)
	}
	var foundSelectedAccount, foundClaude, foundCodeBuddy, foundPi bool
	for _, choice := range runtime.control.providerChoices {
		foundSelectedAccount = foundSelectedAccount || choice.name == "antigravity" && choice.accountID == account.ID
		foundClaude = foundClaude || choice.name == "claude"
		foundCodeBuddy = foundCodeBuddy || choice.name == "codebuddy"
		foundPi = foundPi || choice.name == "pi"
	}
	if !foundSelectedAccount || !foundClaude || !foundCodeBuddy || !foundPi {
		t.Fatalf("provider choices = %#v", runtime.control.providerChoices)
	}
	if runtime.providerDisplayNameForAccount("antigravity", account.ID) != "agy · work" {
		t.Fatal("selected Antigravity account name was not shown")
	}

	if err := os.WriteFile(filepath.Join(runtime.serviceDataDir, "providers", "antigravity", "accounts.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime.showProviderMenu(context.Background(), 42)
	if len(*fixture.sent) != 2 || !strings.Contains((*fixture.sent)[1], "Could not load Antigravity accounts") {
		t.Fatalf("broken account registry response = %#v", *fixture.sent)
	}

	noProviderDir := t.TempDir()
	t.Setenv("PATH", noProviderDir)
	if err := os.Remove(filepath.Join(runtime.serviceDataDir, "providers", "antigravity", "accounts.json")); err != nil {
		t.Fatal(err)
	}
	runtime.showProviderMenu(context.Background(), 42)
	if len(*fixture.sent) != 3 || !strings.Contains((*fixture.sent)[2], "No supported provider CLI") {
		t.Fatalf("empty provider menu response = %#v", *fixture.sent)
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
	if len(*fixture.sent) < 2 || !strings.Contains((*fixture.sent)[1], "at most 128") {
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
	if !strings.Contains((*fixture.sent)[3], "provider default") {
		t.Fatalf("default response = %#v", *fixture.sent)
	}
}

func TestApplyMenuProviderSwitchesPiAndHandlesUnavailableOrInvalidSelection(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	binDir := t.TempDir()
	for _, name := range []string{"pi", "codex"} {
		path := filepath.Join(binDir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)
	sessions := filepath.Join(runtime.dataDir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessions, "pi.jsonl"), []byte("old session"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime.applyMenuProvider(context.Background(), 42, "pi", "")
	var selected string
	if found, err := runtime.store.GetState(context.Background(), "selected_provider", &selected); err != nil || !found || selected != "pi" {
		t.Fatalf("provider = %q, %v, %v", selected, found, err)
	}
	if _, err := os.Stat(filepath.Join(sessions, "pi.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("Pi session was not reset: %v", err)
	}
	runtime.applyMenuProvider(context.Background(), 42, "pi", "")
	if !strings.Contains((*fixture.sent)[1], "already") {
		t.Fatalf("same provider response = %#v", *fixture.sent)
	}
	runtime.applyMenuProvider(context.Background(), 42, "missing-provider", "")
	if !strings.Contains((*fixture.sent)[2], "unavailable") {
		t.Fatalf("unavailable provider response = %#v", *fixture.sent)
	}
	db, err := sql.Open("sqlite", filepath.Join(runtime.dataDir, "conversation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO state(key,value) VALUES('selected_model_codex','{') ON CONFLICT(key) DO UPDATE SET value='{' "); err != nil {
		t.Fatal(err)
	}
	runtime.applyMenuProvider(context.Background(), 42, "codex", "")
	if !strings.Contains((*fixture.sent)[3], "Could not load model selection") {
		t.Fatalf("bad state response = %#v", *fixture.sent)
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
	if len(*fixture.sent) != 1 || !strings.Contains((*fixture.sent)[0], "Provider switched to codex") {
		t.Fatalf("Telegram replies = %v", *fixture.sent)
	}
	if err := runtime.ensureProvider(selected, ""); err != nil {
		t.Fatal(err)
	}
	result, err := runtime.provider.Turn(ctx, provider.TurnInput{Prompt: "ping", CWD: runtime.config.Workspace}, nil)
	if err != nil || result.Text != "gateway reply" {
		t.Fatalf("Codex turn = %q, %v", result.Text, err)
	}
}

func TestRemovePiSessionHandlesMissingFile(t *testing.T) {
	if err := removePiSession(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
