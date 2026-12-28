package managedbot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func createRetryAfter(err error) time.Duration {
	var createErr *CreateError
	if !errors.As(err, &createErr) {
		return 0
	}
	return createErr.RetryAfter
}

func TestCreateRejectsExistingBotBeforeTokenLookup(t *testing.T) {
	manager := Manager{ID: 1, OwnerID: 7}
	bots := []*tg.User{
		{ID: 1, Bot: true, Username: "manager_bot", BotCanManageBots: true, AccessHash: 42},
		{ID: 2, Bot: true, Username: "other_bot"},
	}
	for _, username := range []string{"MANAGER_bot", "Other_Bot"} {
		created, err := manager.CreateWithReservation(context.Background(), nil, bots, 7, "Test", username, nil)
		if created != nil || err == nil || !strings.Contains(err.Error(), "已存在") {
			t.Errorf("expected rejection of existing username %q, got %v", username, err)
		}
	}
}

func TestCreateHonorsPersistedCooldown(t *testing.T) {
	manager := Manager{CreateNotBefore: time.Now().Add(time.Hour)}
	if _, err := manager.CreateWithReservation(context.Background(), nil, nil, 0, "New", "new_bot", nil); err == nil || !strings.Contains(err.Error(), "创建冷却") || createRetryAfter(err) <= 0 {
		t.Fatalf("creation reservation was not enforced: %v", err)
	}
}

func TestCreateLimitUsesLaterDeadline(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var manager Manager
	for range 5 {
		var err error
		manager, err = manager.ReserveCreation(now)
		if err != nil {
			t.Fatal(err)
		}
	}
	manager.CreateNotBefore = now.Add(time.Hour)
	if err := manager.CheckCreateLimit(now); createRetryAfter(err) != 4*time.Hour {
		t.Fatalf("short server wait should respect the local window: %v", err)
	}
	manager.CreateNotBefore = now.Add(6 * time.Hour)
	if err := manager.CheckCreateLimit(now); createRetryAfter(err) != 6*time.Hour {
		t.Fatalf("long server wait should override the local window: %v", err)
	}
	if err := manager.CheckCreateLimit(manager.CreateNotBefore); err != nil {
		t.Fatalf("expired cooldown: %v", err)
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
	if _, err := manager.CreateWithReservation(ctx, creationAPI{resultID: 2}, bots, 7, "New", "new_bot", nil); err == nil {
		t.Fatal("accepted an existing ID under a new username")
	}
	created, err := manager.CreateWithReservation(ctx, creationAPI{resultID: 3}, bots, 7, "New", "new_bot", nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := manager.Refresh(ctx, append(bots, created), 7, created.ID)
	if err != nil || token != "3:fake" {
		t.Fatalf("failed to fetch the new bot's token: %v", err)
	}
}

type managedAPI struct {
	API
	owned         []tg.UserClass
	available     bool
	checkErr      error
	createResult  tg.UserClass
	createErr     error
	updated       bool
	updateErr     error
	updateRequest *tg.BotsSetBotInfoRequest
}

func (a managedAPI) BotsGetAdminedBots(context.Context) ([]tg.UserClass, error) {
	return a.owned, nil
}
func (a managedAPI) BotsCheckUsername(context.Context, *tg.BotsCheckUsernameRequest) (bool, error) {
	return a.available, a.checkErr
}
func (a managedAPI) BotsCreateBot(context.Context, *tg.BotsCreateBotRequest) (tg.UserClass, error) {
	return a.createResult, a.createErr
}
func (a *managedAPI) BotsSetBotInfo(_ context.Context, request *tg.BotsSetBotInfoRequest) (bool, error) {
	a.updateRequest = request
	return a.updated, a.updateErr
}

func TestValidateCoversNameAndUsernameBoundaries(t *testing.T) {
	longName := strings.Repeat("字", 65)
	for _, test := range []struct {
		name, username string
		wantErr        bool
	}{
		{"CEO", "ceo_bot", false},
		{"  CEO  ", "ceo_bot", false},
		{"", "ceo_bot", true},
		{"   ", "ceo_bot", true},
		{longName, "ceo_bot", true},
		{"CEO", "a-bot", true},
		{"CEO", "ceo-bot", true},
		{"CEO", "abob", true},
		{"CEO", "ceo_BOT", false},
	} {
		if err := Validate(test.name, test.username); (err != nil) != test.wantErr {
			t.Errorf("Validate(%q, %q) error = %v, wantErr=%v", test.name, test.username, err, test.wantErr)
		}
	}
}

type ownedErrorAPI struct{ API }

func (ownedErrorAPI) BotsGetAdminedBots(context.Context) ([]tg.UserClass, error) {
	return nil, errors.New("network")
}

func TestOwnedFiltersOnlyAccountOwnedBots(t *testing.T) {
	api := managedAPI{owned: []tg.UserClass{
		&tg.User{ID: 10, Bot: true, Username: "first_bot"},
		&tg.User{ID: 11, Bot: false, Username: "human"},
		&tg.User{ID: 0, Bot: true, Username: "invalid_bot"},
		nil,
		&tg.UserEmpty{ID: 12},
	}}
	bots, err := Owned(context.Background(), api)
	if err != nil || len(bots) != 1 || bots[0].ID != 10 {
		t.Fatalf("Owned = %#v, error = %v", bots, err)
	}
	if _, err := Owned(context.Background(), ownedErrorAPI{}); err == nil {
		t.Fatal("Owned accepted API failure")
	}
}

func TestUpdateBotInfoValidatesLengthsAndBuildsRequest(t *testing.T) {
	bot := &tg.User{ID: 9, Bot: true, AccessHash: 77, Username: "child_bot"}
	api := &managedAPI{updated: true}
	changed := map[string]bool{"telegram-name": true, "about": true, "description": true}
	if err := UpdateBotInfo(context.Background(), api, []*tg.User{bot}, 9, "New Name", "about", "description", changed); err != nil {
		t.Fatal(err)
	}
	if api.updateRequest == nil {
		t.Fatal("update request was not captured")
	}
	if _, ok := api.updateRequest.GetName(); !ok {
		t.Fatal("name was not set")
	}
	for _, test := range []struct {
		name, about, description string
		changed                  map[string]bool
	}{
		{strings.Repeat("x", 65), "", "", map[string]bool{"telegram-name": true}},
		{"valid", strings.Repeat("x", 121), "", map[string]bool{"about": true}},
		{"valid", "", strings.Repeat("x", 513), map[string]bool{"description": true}},
	} {
		if err := UpdateBotInfo(context.Background(), api, []*tg.User{bot}, 9, test.name, test.about, test.description, test.changed); err == nil {
			t.Errorf("accepted oversized update: %#v", test)
		}
	}
	if err := UpdateBotInfo(context.Background(), api, []*tg.User{{ID: 9}}, 9, "name", "", "", map[string]bool{"telegram-name": true}); err == nil {
		t.Fatal("updated bot without access hash")
	}
	api.updated = false
	if err := UpdateBotInfo(context.Background(), api, []*tg.User{bot}, 9, "name", "", "", map[string]bool{"telegram-name": true}); err == nil {
		t.Fatal("accepted Telegram false update result")
	}
	api.updated = true
	api.updateErr = errors.New("rpc")
	if err := UpdateBotInfo(context.Background(), api, []*tg.User{bot}, 9, "name", "", "", map[string]bool{"telegram-name": true}); err == nil {
		t.Fatal("accepted Telegram update error")
	}
}

func TestConfigureAndCreateRejectManagerAndTelegramFailures(t *testing.T) {
	previous := client
	t.Cleanup(func() { client = previous })
	client = &http.Client{Transport: botTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var result string
		switch r.URL.Path {
		case "/bot1:manager/getMe":
			result = "{\"id\":1,\"is_bot\":true,\"can_manage_bots\":true}"
		case "/bot2:no-permission/getMe":
			result = "{\"id\":2,\"is_bot\":true,\"can_manage_bots\":false}"
		default:
			return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader("{\"ok\":false}"))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{\"ok\":true,\"result\":" + result + "}"))}, nil
	})}
	bots := []*tg.User{{ID: 1, Bot: true, Username: "manager_bot", AccessHash: 1, BotCanManageBots: true}, {ID: 2, Bot: true, Username: "child_bot", AccessHash: 2}}
	if _, err := Configure(context.Background(), bots, 7, "2:no-permission"); err == nil {
		t.Fatal("configured manager without management permission")
	}
	manager, err := Configure(context.Background(), bots, 7, "1:manager")
	if err != nil || manager.ID != 1 {
		t.Fatalf("Configure = %#v, %v", manager, err)
	}
	for _, test := range []struct {
		manager Manager
		owner   int64
		bots    []*tg.User
		want    string
	}{
		{manager, 8, bots, "请先为当前账号运行"},
		{manager, 7, []*tg.User{{ID: 8, Bot: true, AccessHash: 1}}, "请先为当前账号运行"},
		{manager, 7, []*tg.User{{ID: 1, Bot: true, AccessHash: 0}}, "请先为当前账号运行"},
	} {
		if _, err := test.manager.CreateWithReservation(context.Background(), managedAPI{}, test.bots, test.owner, "New", "new_bot", nil); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("Create failure = %v, want %q", err, test.want)
		}
	}
	api := managedAPI{available: false}
	reserveErr := errors.New("cannot persist reservation")
	reservations := 0
	create := func() error {
		_, err := manager.CreateWithReservation(context.Background(), api, bots, 7, "New", "new_bot", func() error {
			reservations++
			return reserveErr
		})
		return err
	}
	if err := create(); err == nil || !strings.Contains(err.Error(), "已被占用或不可用") {
		t.Fatalf("unavailable username error = %v", err)
	}
	api.available = true
	api.checkErr = errors.New("rpc")
	if err := create(); err == nil {
		t.Fatal("accepted username check error")
	}
	api.checkErr = tgerr.New(420, "FLOOD_PREMIUM_WAIT_3601")
	if err := create(); createRetryAfter(err) != 3601*time.Second || !strings.Contains(err.Error(), "3601 秒") || reservations != 0 {
		t.Fatalf("username check flood wait = %v, reservations = %d", err, reservations)
	}
	api.checkErr = nil
	if err := create(); !errors.Is(err, reserveErr) || reservations != 1 {
		t.Fatalf("reservation failure = %v, reservations = %d", err, reservations)
	}
	api.createErr = tgerr.New(400, "USERNAME_OCCUPIED")
	var rejected *CreateError
	if _, err := manager.CreateWithReservation(context.Background(), api, bots, 7, "New", "new_bot", nil); !errors.As(err, &rejected) || !rejected.Rejected || !strings.Contains(err.Error(), "用户名已被占用") {
		t.Fatalf("classified create error = %v", err)
	}
	api.createErr = tgerr.New(420, "FLOOD_WAIT_3600")
	if _, err := manager.CreateWithReservation(context.Background(), api, bots, 7, "New", "new_bot", nil); err == nil || !strings.Contains(err.Error(), "1 小时") || createRetryAfter(err) != time.Hour {
		t.Fatalf("classified frequency limit = %v, retry=%s", err, createRetryAfter(err))
	}
	api.createErr = tgerr.New(400, "BOT_CREATE_LIMIT_EXCEEDED")
	if _, err := manager.CreateWithReservation(context.Background(), api, bots, 7, "New", "new_bot", nil); err == nil || !strings.Contains(err.Error(), "数量已达到") {
		t.Fatalf("classified bot count limit = %v", err)
	}
	api.createErr = tgerr.New(500, "INTERNAL")
	if _, err := manager.CreateWithReservation(context.Background(), api, bots, 7, "New", "new_bot", nil); err == nil || !strings.Contains(err.Error(), "可能已创建") {
		t.Fatalf("uncertain server error = %v", err)
	}
	api.createErr = errors.New("unknown")
	if _, err := manager.CreateWithReservation(context.Background(), api, bots, 7, "New", "new_bot", nil); err == nil || !strings.Contains(err.Error(), "可能已创建") {
		t.Fatalf("unknown create error = %v", err)
	}
}

type botFatherFake struct {
	resolveErr  error
	resolved    []tg.UserClass
	history     [][]*tg.Message
	historyErr  error
	sent        []string
	sendErr     error
	callback    []byte
	callbackErr error
	step        int
}

func (f *botFatherFake) ContactsResolveUsername(context.Context, *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error) {
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	users := f.resolved
	if users == nil {
		users = []tg.UserClass{&tg.User{ID: 99, Username: "BotFather", AccessHash: 123}}
	}
	return &tg.ContactsResolvedPeer{Users: users}, nil
}
func (f *botFatherFake) MessagesGetHistory(context.Context, *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	index := f.step
	if index >= len(f.history) {
		index = len(f.history) - 1
	}
	f.step++
	return &tg.MessagesMessages{Messages: messageClasses(f.history[index])}, nil
}
func (f *botFatherFake) MessagesSendMessage(_ context.Context, request *tg.MessagesSendMessageRequest) (tg.UpdatesClass, error) {
	f.sent = append(f.sent, request.Message)
	return &tg.Updates{}, f.sendErr
}
func (f *botFatherFake) MessagesGetBotCallbackAnswer(_ context.Context, request *tg.MessagesGetBotCallbackAnswerRequest) (*tg.MessagesBotCallbackAnswer, error) {
	f.callback = append([]byte(nil), request.Data...)
	return &tg.MessagesBotCallbackAnswer{}, f.callbackErr
}
func messageClasses(messages []*tg.Message) []tg.MessageClass {
	result := make([]tg.MessageClass, len(messages))
	for i, message := range messages {
		result[i] = message
	}
	return result
}

func TestDeleteBotFollowsBotFatherConfirmationFlow(t *testing.T) {
	buttonMessage := &tg.Message{
		ID: 11, Message: "Choose @child_bot", PeerID: &tg.PeerUser{UserID: 99},
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{
			Text: "@child_bot", Type: &tg.InlineButtonTypeCallback{Data: []byte("select")},
		}}}}},
	}
	confirmation := &tg.Message{ID: 12, Message: "Are you sure you want to delete this bot?", PeerID: &tg.PeerUser{UserID: 99}}
	gone := &tg.Message{ID: 13, Message: "Bot is gone", PeerID: &tg.PeerUser{UserID: 99}}
	fake := &botFatherFake{history: [][]*tg.Message{{{ID: 10}}, {buttonMessage}, {confirmation}, {gone}}}
	if err := DeleteBot(context.Background(), fake, "child_bot"); err != nil {
		t.Fatal(err)
	}
	if len(fake.sent) != 2 || fake.sent[0] != "/deletebot" || fake.sent[1] != "Yes, I am totally sure." || string(fake.callback) != "select" {
		t.Fatalf("BotFather flow = sent %#v callback %q", fake.sent, fake.callback)
	}
}

type unexpectedHistoryAPI struct{ botFatherAPI }

func (unexpectedHistoryAPI) MessagesGetHistory(context.Context, *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	return &tg.MessagesMessagesNotModified{}, nil
}

func TestBotFatherHelpersHandleMarkupSendersHistoryAndFailures(t *testing.T) {
	callback, err := matchingButton(&tg.Message{ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{Text: "Target", Type: &tg.InlineButtonTypeCallback{Data: []byte("x")}}}}}}}, func(text string) bool { return text == "Target" })
	if err != nil || string(callback.data) != "x" {
		t.Fatalf("matching callback = %#v, %v", callback, err)
	}
	keyboard, err := matchingButton(&tg.Message{ReplyMarkup: &tg.ReplyKeyboardMarkup{Rows: []tg.KeyboardButtonRow{{Buttons: []tg.KeyboardButton{{Text: "Target"}}}}}}, func(text string) bool { return text == "Target" })
	if err != nil || keyboard.data != nil {
		t.Fatalf("matching keyboard = %#v, %v", keyboard, err)
	}
	for _, message := range []*tg.Message{
		{ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{Text: "Target", Type: &tg.InlineButtonTypeURL{URL: "https://example.com"}}}}}}},
		{ReplyMarkup: &tg.ReplyInlineMarkup{}},
		{ReplyMarkup: &tg.ReplyKeyboardMarkup{}},
	} {
		if _, err := matchingButton(message, func(string) bool { return true }); err == nil {
			t.Fatal("accepted invalid or missing button")
		}
	}
	fromMessage := &tg.Message{}
	fromMessage.SetFromID(&tg.PeerUser{UserID: 7})
	if got := senderID(fromMessage); got != 7 {
		t.Fatalf("sender from ID = %d", got)
	}
	if got := senderID(&tg.Message{PeerID: &tg.PeerUser{UserID: 8}}); got != 8 {
		t.Fatalf("sender peer ID = %d", got)
	}
	if got := senderID(&tg.Message{Out: true, PeerID: &tg.PeerUser{UserID: 8}}); got != 0 {
		t.Fatalf("outgoing sender = %d", got)
	}
	fake := &botFatherFake{history: [][]*tg.Message{{{ID: 4}, {ID: 12}}}}
	latest, err := latestMessageID(context.Background(), fake, &tg.InputPeerUser{})
	if err != nil || latest != 12 {
		t.Fatalf("latest message = %d, %v", latest, err)
	}
	fake.historyErr = errors.New("history")
	if _, err := history(context.Background(), fake, &tg.InputPeerUser{}); err == nil {
		t.Fatal("history accepted API error")
	}
	if _, err := history(context.Background(), unexpectedHistoryAPI{}, &tg.InputPeerUser{}); err == nil {
		t.Fatal("history accepted unexpected response")
	}
}

func TestDeleteBotReportsBotFatherAndContextFailures(t *testing.T) {
	callbackMessage := &tg.Message{ID: 2, PeerID: &tg.PeerUser{UserID: 99}, ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{Text: "@child_bot", Type: &tg.InlineButtonTypeCallback{Data: []byte("select")}}}}}}}
	cases := []struct {
		name string
		fake *botFatherFake
	}{
		{"resolve", &botFatherFake{resolveErr: errors.New("offline")}},
		{"missing official account", &botFatherFake{resolved: []tg.UserClass{&tg.User{ID: 1, Username: "not-botfather", AccessHash: 1}}}},
		{"history", &botFatherFake{historyErr: errors.New("history")}},
		{"send", &botFatherFake{history: [][]*tg.Message{{{ID: 1}}}, sendErr: errors.New("send")}},
		{"callback", &botFatherFake{history: [][]*tg.Message{[]*tg.Message{{ID: 1}}, []*tg.Message{callbackMessage}}, callbackErr: errors.New("callback")}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if err := DeleteBot(context.Background(), test.fake, "child_bot"); err == nil {
				t.Fatal("DeleteBot accepted BotFather failure")
			}
		})
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	fake := &botFatherFake{history: [][]*tg.Message{{}}}
	if _, err := waitForButton(cancelled, fake, &tg.InputPeerUser{}, 99, 0, false, func(string) bool { return true }); err == nil {
		t.Fatal("waitForButton ignored cancellation")
	}
	if _, err := waitForTextMatching(cancelled, fake, &tg.InputPeerUser{}, 99, 0, false, func(string) bool { return true }); err == nil {
		t.Fatal("waitForTextMatching ignored cancellation")
	}
}

func TestDeleteBotPaginationWaitsForStalePageUpdate(t *testing.T) {
	page1 := &tg.Message{
		ID: 11, Message: "Choose a bot (page 1)", PeerID: &tg.PeerUser{UserID: 99},
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{
			Text: "»", Type: &tg.InlineButtonTypeCallback{Data: []byte("next-page")},
		}}}}},
	}
	page2 := &tg.Message{
		ID: 11, Message: "Choose a bot (page 2)", PeerID: &tg.PeerUser{UserID: 99},
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{
			Text: "@child_bot", Type: &tg.InlineButtonTypeCallback{Data: []byte("select-child")},
		}}}}},
	}
	editedConfirmation := &tg.Message{ID: 11, Message: "Are you sure you want to delete this bot?", PeerID: &tg.PeerUser{UserID: 99}}
	gone := &tg.Message{ID: 12, Message: "Bot is gone", PeerID: &tg.PeerUser{UserID: 99}}
	// Return page1 twice after clicking next page to simulate a slow BotFather edit.
	fake := &botFatherFake{history: [][]*tg.Message{{{ID: 10}}, {page1}, {page1}, {page1}, {page2}, {editedConfirmation}, {gone}}}
	if err := DeleteBot(context.Background(), fake, "child_bot"); err != nil {
		t.Fatalf("DeleteBot with stale page edit failed: %v", err)
	}
	if string(fake.callback) != "select-child" {
		t.Fatalf("last callback = %q, want select-child", fake.callback)
	}
}

func TestDeleteBotHandlesInPlaceEditedConfirmationAndPagination(t *testing.T) {
	page1 := &tg.Message{
		ID: 11, Message: "Choose a bot (page 1)", PeerID: &tg.PeerUser{UserID: 99},
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{
			Text: "»", Type: &tg.InlineButtonTypeCallback{Data: []byte("next-page")},
		}}}}},
	}
	page2 := &tg.Message{
		ID: 11, Message: "Choose a bot (page 2)", PeerID: &tg.PeerUser{UserID: 99},
		ReplyMarkup: &tg.ReplyInlineMarkup{Rows: []tg.KeyboardInlineButtonRow{{Buttons: []tg.KeyboardInlineButton{{
			Text: "@child_bot", Type: &tg.InlineButtonTypeCallback{Data: []byte("select-child")},
		}}}}},
	}
	// BotFather edits message ID 11 in place with the confirmation prompt.
	editedConfirmation := &tg.Message{ID: 11, Message: "Are you sure you want to delete this bot?", PeerID: &tg.PeerUser{UserID: 99}}
	gone := &tg.Message{ID: 12, Message: "Bot is gone", PeerID: &tg.PeerUser{UserID: 99}}
	fake := &botFatherFake{history: [][]*tg.Message{{{ID: 10}}, {page1}, {page2}, {editedConfirmation}, {gone}}}
	if err := DeleteBot(context.Background(), fake, "child_bot"); err != nil {
		t.Fatalf("DeleteBot with pagination + in-place edit failed: %v", err)
	}
	if string(fake.callback) != "select-child" {
		t.Fatalf("last callback = %q, want select-child", fake.callback)
	}
}
