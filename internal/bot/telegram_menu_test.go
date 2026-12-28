package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func TestConfigureTelegramMenuRegistersCommandsButton(t *testing.T) {
	var calls []string
	var commands []models.BotCommand
	var menuButton map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		defer request.Body.Close()
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch request.URL.Path {
		case "/bottest-token/setMyCommands":
			calls = append(calls, "commands")
			if err := json.Unmarshal([]byte(request.FormValue("commands")), &commands); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		case "/bottest-token/setChatMenuButton":
			calls = append(calls, "menu")
			if err := json.Unmarshal([]byte(request.FormValue("menu_button")), &menuButton); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		default:
			http.NotFound(w, request)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()

	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(server.URL), tg.WithHTTPClient(time.Minute, server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	if err := configureTelegramMenu(context.Background(), telegram, 0, "", false); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, []string{"commands", "menu"}) {
		t.Fatalf("Telegram calls = %v", calls)
	}
	if len(commands) == 0 || commands[0].Command != "menu" {
		t.Fatalf("commands = %+v", commands)
	}
	if models.MenuButtonType(menuButton["type"].(string)) != models.MenuButtonTypeCommands {
		t.Fatalf("menu button = %v", menuButton)
	}
	if err := configureTelegramMenu(context.Background(), telegram, 0, "https://tg.example.com/?bot=dev", true); err != nil {
		t.Fatal(err)
	}
	if models.MenuButtonType(menuButton["type"].(string)) != models.MenuButtonTypeWebApp {
		t.Fatalf("expected web_app menu button, got %v", menuButton)
	}
}
