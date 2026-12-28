package tgbotmcp

import (
	"context"
	"sync"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeTelegram struct {
	mu              sync.Mutex
	bots            []tg.UserClass
	history         []tg.MessageClass
	sentText        string
	sentPeer        tg.InputPeerClass
	historyRequests []*tg.MessagesGetHistoryRequest
	listErr         error
	sendErr         error
}

func testBot(id int64, username string, accessHash int64) *tg.User {
	bot := &tg.User{ID: id, Bot: true, Username: username, FirstName: username}
	bot.SetAccessHash(accessHash)
	bot.SetUsername(username)
	bot.SetFirstName(username)
	return bot
}

func (f *fakeTelegram) BotsGetAdminedBots(context.Context) ([]tg.UserClass, error) {
	return f.bots, f.listErr
}

func (f *fakeTelegram) MessagesGetHistory(_ context.Context, request *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.historyRequests = append(f.historyRequests, request)
	var messages []tg.MessageClass
	for _, item := range f.history {
		message, ok := item.(*tg.Message)
		if !ok || message == nil || (request.MaxID > 0 && message.ID >= request.MaxID) {
			continue
		}
		messages = append(messages, item)
		if len(messages) == request.Limit {
			break
		}
	}
	return &tg.MessagesMessages{Messages: messages}, nil
}

func (f *fakeTelegram) MessagesSendMessage(_ context.Context, request *tg.MessagesSendMessageRequest) (tg.UpdatesClass, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentText, f.sentPeer = request.Message, request.Peer
	if f.sendErr != nil {
		return nil, f.sendErr
	}
	return &tg.UpdateShortSentMessage{ID: 20}, nil
}

func TestListBotsReturnsOnlyBotsInTelegramAccountList(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{
		func() *tg.User { bot := testBot(30, "zulu_bot", 1); bot.SetFirstName("Zulu"); return bot }(),
		func() *tg.User {
			bot := testBot(20, "alpha_bot", 2)
			bot.SetFirstName("Alpha")
			bot.SetLastName("Assistant")
			return bot
		}(),
		&tg.User{ID: 10, Bot: false, Username: "human"},
		&tg.UserEmpty{ID: 40},
		nil,
	}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	bots, err := service.ListBots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(bots) != 2 || bots[0].ID != 20 || bots[0].Name != "Alpha Assistant" || bots[1].ID != 30 {
		t.Fatalf("listed bots = %#v", bots)
	}
}

func TestSendMessageTargetsListedBotAndReturnsWithoutPolling(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.SendMessage(context.Background(), "@HELPER_BOT", "  do the task  ")
	if err != nil {
		t.Fatal(err)
	}
	if result.Bot.ID != 30 || result.SentMessageID != 20 {
		t.Fatalf("send result = %#v", result)
	}
	if len(api.historyRequests) != 0 {
		t.Fatalf("send_message polled chat history: %#v", api.historyRequests)
	}
	if api.sentText != "do the task" {
		t.Fatalf("sent message = %q", api.sentText)
	}
	peer, ok := api.sentPeer.(*tg.InputPeerUser)
	if !ok || peer.UserID != 30 || peer.AccessHash != 91 {
		t.Fatalf("message peer = %#v", api.sentPeer)
	}
}

func TestSendMessageRejectsUnknownBotBeforeSending(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SendMessage(context.Background(), "not_owned_bot", "hello"); err == nil {
		t.Fatal("sent a message to a Bot not returned by Telegram's managed list")
	}
	if api.sentText != "" {
		t.Fatalf("sent before validating wait duration: %q", api.sentText)
	}
}

func TestGetChatHistoryReturnsBothDirectionsAndSupportsOlderPages(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}, history: []tg.MessageClass{
		&tg.Message{ID: 40, Out: true, Message: "latest request", Date: 140},
		&tg.Message{ID: 39, Message: "latest reply", Date: 139},
		&tg.Message{ID: 38, Out: true, Message: "older request", Date: 138},
	}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := service.GetChatHistory(context.Background(), "helper_bot", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest.Messages) != 2 || latest.Messages[0].MessageID != 40 || latest.Messages[0].Direction != "outgoing" || latest.Messages[1].Direction != "incoming" || latest.NextBeforeID != 39 {
		t.Fatalf("latest page = %#v", latest)
	}
	older, err := service.GetChatHistory(context.Background(), "helper_bot", 2, latest.NextBeforeID)
	if err != nil {
		t.Fatal(err)
	}
	if len(older.Messages) != 1 || older.Messages[0].MessageID != 38 || older.NextBeforeID != 0 {
		t.Fatalf("older page = %#v", older)
	}
	if api.historyRequests[1].MaxID != 39 || api.historyRequests[0].Limit != 2 {
		t.Fatalf("history requests = %#v", api.historyRequests)
	}
}

func TestGetChatHistoryRejectsInvalidPageArguments(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ limit, before int }{{limit: -1}, {limit: maxHistoryLimit + 1}, {limit: 1, before: -1}} {
		if _, err := service.GetChatHistory(context.Background(), "helper_bot", test.limit, test.before); err == nil {
			t.Errorf("accepted invalid history page %#v", test)
		}
	}
}

func TestMCPServerExposesDirectTelegramTools(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(service)
	if err != nil {
		t.Fatal(err)
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1.0.0"}, nil)
	clientSession, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	tools, err := clientSession.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 3 {
		t.Fatalf("MCP tools = %#v", tools.Tools)
	}
	listed, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_bots"})
	if err != nil || listed.GetError() != nil || listed.StructuredContent == nil {
		t.Fatalf("list_bots result = %#v, %v", listed, err)
	}
	if _, ok := listed.StructuredContent.(map[string]any); !ok {
		t.Fatalf("list_bots structuredContent = %T (%#v), want JSON object", listed.StructuredContent, listed.StructuredContent)
	}
	sent, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"bot_id": "helper_bot", "message": "hello"}})
	if err != nil || sent.IsError {
		t.Fatalf("send_message result = %#v, %v", sent, err)
	}
	if api.sentText != "hello" {
		t.Fatalf("MCP did not send the message through Telegram: %q", api.sentText)
	}
	history, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_chat_history", Arguments: map[string]any{"bot_id": "helper_bot", "limit": 10}})
	if err != nil || history.IsError {
		t.Fatalf("get_chat_history failed: %#v, %v", history, err)
	}
}
