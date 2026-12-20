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
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"tgbot/internal/config"
	"tgbot/internal/store"
)

func TestReplyKeyboardDynamicallyListsProvidersAndModels(t *testing.T) {
	binDir := t.TempDir()
	codexCLI := filepath.Join(binDir, "codex")
	script := "#!/bin/sh\nif [ \"$1\" = debug ] && [ \"$2\" = models ]; then echo '{\"models\":[{\"slug\":\"dynamic-model-id\",\"display_name\":\"Dynamic Model\",\"visibility\":\"list\",\"supported_in_api\":true}]}' ; exit 0; fi\necho unsupported >&2\nexit 1\n"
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
	update(5, "1 · Dynamic Model")
	var selected string
	found, err := persistence.GetState(ctx, "selected_model_codex", &selected)
	if err != nil || !found || selected != "dynamic-model-id" {
		t.Fatalf("selected model = %q, found=%v, err=%v", selected, found, err)
	}
	update(6, hideMenuButton)
	update(7, "/menu")
	if len(sent) != 7 || !strings.Contains(sent[6]["markup"], "one_time_keyboard") {
		t.Fatalf("menu response = %#v", sent)
	}
}
