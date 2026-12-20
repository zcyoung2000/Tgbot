package managedbot

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
)

func TestCreateRejectsExistingBotBeforeTokenLookup(t *testing.T) {
	manager := Manager{ID: 1, OwnerID: 7}
	bots := []*tg.User{
		{ID: 1, Bot: true, Username: "manager_bot", BotCanManageBots: true, AccessHash: 42},
		{ID: 2, Bot: true, Username: "other_bot"},
	}
	for _, username := range []string{"MANAGER_bot", "Other_Bot"} {
		created, err := manager.Create(context.Background(), nil, bots, 7, "Test", username)
		if created != nil || err == nil || !strings.Contains(err.Error(), "已存在") {
			t.Errorf("expected rejection of existing username %q, got %v", username, err)
		}
	}
}

type creationAPI struct {
	API
	resultID int64
}

func (a creationAPI) BotsCheckUsername(context.Context, *tg.BotsCheckUsernameRequest) (bool, error) {
	return true, nil
}

func (a creationAPI) BotsCreateBot(_ context.Context, req *tg.BotsCreateBotRequest) (tg.UserClass, error) {
	return &tg.User{ID: a.resultID, Username: req.Username, Bot: true}, nil
}

type botTransport func(*http.Request) (*http.Response, error)

func (f botTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCreateAndRefreshOnlyNewIdentity(t *testing.T) {
	ctx := context.Background()
	manager := Manager{ID: 1, OwnerID: 7, Token: "1:fake"}
	bots := []*tg.User{{ID: 1, Bot: true, Username: "manager_bot", AccessHash: 42}, {ID: 2, Bot: true, Username: "other_bot"}}
	previous := client
	t.Cleanup(func() { client = previous })
	client = &http.Client{Transport: botTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var result string
		switch r.URL.Path {
		case "/bot1:fake/getMe":
			result = `{"id":1,"is_bot":true,"can_manage_bots":true}`
		case "/bot1:fake/getManagedBotToken":
			if r.FormValue("user_id") != "3" {
				t.Fatal("token requested for an unexpected ID")
			}
			result = `"3:fake"`
		case "/bot3:fake/getMe":
			result = `{"id":3,"is_bot":true,"username":"new_bot"}`
		default:
			t.Fatal("unexpected Bot API method")
		}
		body := strings.NewReader(`{"ok":true,"result":` + result + "}")
		return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
	})}
	if _, err := manager.Create(ctx, creationAPI{resultID: 2}, bots, 7, "New", "new_bot"); err == nil {
		t.Fatal("accepted an existing ID under a new username")
	}
	created, err := manager.Create(ctx, creationAPI{resultID: 3}, bots, 7, "New", "new_bot")
	if err != nil {
		t.Fatal(err)
	}
	token, err := manager.Refresh(ctx, append(bots, created), 7, created.ID)
	if err != nil || token != "3:fake" {
		t.Fatalf("failed to fetch the new bot's token: %v", err)
	}
}
