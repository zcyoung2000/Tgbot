package tgbotmcp

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeTelegram struct {
	mu       sync.Mutex
	bots     []tg.UserClass
	history  []tg.MessageClass
	sentText string
	sentPeer tg.InputPeerClass
	listErr  error
	sendErr  error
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
	if request.MinID != 0 {
		return &tg.MessagesMessages{Messages: f.history}, nil
	}
	return &tg.MessagesMessages{}, nil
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

func TestSendMessageTargetsListedBotAndWaitsForIncomingReply(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}}
	api.history = []tg.MessageClass{
		&tg.Message{ID: 20, Out: true, Message: "request"},
		&tg.Message{ID: 21, Out: false, Message: "first answer", Date: 123},
		&tg.Message{ID: 22, Out: false, Message: "second answer", Date: 124},
	}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.SendMessageAndWait(context.Background(), "@HELPER_BOT", "  do the task  ", 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.Bot.ID != 30 || result.SentMessageID != 20 || result.TimedOut || len(result.Replies) != 2 {
		t.Fatalf("send result = %#v", result)
	}
	if result.Replies[0].MessageID != 21 || result.Replies[0].Text != "first answer" || result.Replies[1].MessageID != 22 {
		t.Fatalf("replies = %#v", result.Replies)
	}
	if api.sentText != "do the task" {
		t.Fatalf("sent message = %q", api.sentText)
	}
	peer, ok := api.sentPeer.(*tg.InputPeerUser)
	if !ok || peer.UserID != 30 || peer.AccessHash != 91 {
		t.Fatalf("message peer = %#v", api.sentPeer)
	}
}

func TestSendMessageRejectsUnknownBotAndInvalidWaitBeforeSending(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SendMessage(context.Background(), "not_owned_bot", "hello"); err == nil {
		t.Fatal("sent a message to a Bot not returned by Telegram's managed list")
	}
	if _, err := service.SendMessageAndWait(context.Background(), "helper_bot", "hello", maxWaitSeconds+1); err == nil {
		t.Fatal("accepted an invalid wait duration")
	}
	if api.sentText != "" {
		t.Fatalf("sent before validating wait duration: %q", api.sentText)
	}
}

func TestWaitForRepliesHonorsTimeoutAndCancellation(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.WaitForReplies(context.Background(), "helper_bot", 20, 0)
	if err != nil || !result.TimedOut || len(result.Replies) != 0 {
		t.Fatalf("zero-wait result = %#v, %v", result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.WaitForReplies(ctx, "helper_bot", 20, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait error = %v", err)
	}
	if _, err := service.WaitForReplies(context.Background(), "helper_bot", 0, 1); err == nil {
		t.Fatal("accepted a zero sent-message ID")
	}
	if _, err := service.WaitForReplies(context.Background(), "helper_bot", 20, maxWaitSeconds+1); err == nil {
		t.Fatal("accepted an excessive wait duration")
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
	if err != nil || listed.GetError() != nil {
		t.Fatalf("list_bots result = %#v, %v", listed, err)
	}
	zero := 0
	sent, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"bot_id": "helper_bot", "message": "hello", "wait_seconds": zero}})
	if err != nil || sent.IsError {
		t.Fatalf("send_message result = %#v, %v", sent, err)
	}
	if api.sentText != "hello" {
		t.Fatalf("MCP did not send the message through Telegram: %q", api.sentText)
	}
	invalidWait, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"bot_id": "helper_bot", "message": "hello", "wait_seconds": 601}})
	if err != nil {
		t.Fatal(err)
	}
	if !invalidWait.IsError {
		t.Fatalf("invalid wait was accepted: %#v", invalidWait)
	}
}

func TestPollingReturnsPromptlyAfterReply(t *testing.T) {
	api := &fakeTelegram{bots: []tg.UserClass{testBot(30, "helper_bot", 91)}, history: []tg.MessageClass{&tg.Message{ID: 21, Message: "reply"}}}
	service, err := NewService(api)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result, err := service.WaitForReplies(context.Background(), "helper_bot", 20, 5)
	if err != nil || result.TimedOut || len(result.Replies) != 1 || time.Since(started) > time.Second {
		t.Fatalf("reply wait = %#v, %v, elapsed=%v", result, err, time.Since(started))
	}
}
