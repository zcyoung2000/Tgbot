package tgbotmcp

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultWaitSeconds = 30
	maxWaitSeconds     = 600
	maxMessageRunes    = 4096
)

// TelegramAPI is the subset of Telegram's MTProto client used by this MCP
// server. It deliberately uses the user API. Bot API tokens cannot list the
// bots owned by a Telegram account or send a user message to another Bot.
type TelegramAPI interface {
	BotsGetAdminedBots(context.Context) ([]tg.UserClass, error)
	MessagesGetHistory(context.Context, *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error)
	MessagesSendMessage(context.Context, *tg.MessagesSendMessageRequest) (tg.UpdatesClass, error)
}

type Service struct {
	api TelegramAPI
}

func NewService(api TelegramAPI) (*Service, error) {
	if api == nil {
		return nil, errors.New("Telegram client is required")
	}
	return &Service{api: api}, nil
}

type Bot struct {
	ID       int64  `json:"id"`
	Username string `json:"username,omitempty"`
	Name     string `json:"name"`
}

type Reply struct {
	MessageID int    `json:"message_id"`
	Text      string `json:"text"`
	Date      int    `json:"date"`
}

type SendResult struct {
	Bot           Bot     `json:"bot"`
	SentMessageID int     `json:"sent_message_id"`
	Replies       []Reply `json:"replies,omitempty"`
	TimedOut      bool    `json:"timed_out"`
}

type WaitResult struct {
	Bot            Bot     `json:"bot"`
	AfterMessageID int     `json:"after_message_id"`
	Replies        []Reply `json:"replies,omitempty"`
	TimedOut       bool    `json:"timed_out"`
}

func (s *Service) ListBots(ctx context.Context) ([]Bot, error) {
	bots, err := s.ownedBots(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]Bot, 0, len(bots))
	for _, bot := range bots {
		result = append(result, botInfo(bot))
	}
	sort.Slice(result, func(i, j int) bool {
		left := strings.ToLower(result[i].Username)
		right := strings.ToLower(result[j].Username)
		if left == right {
			return result[i].ID < result[j].ID
		}
		return left < right
	})
	return result, nil
}

func (s *Service) SendMessage(ctx context.Context, identifier, text string) (SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return SendResult{}, errors.New("message must not be empty")
	}
	if utf8.RuneCountInString(text) > maxMessageRunes {
		return SendResult{}, fmt.Errorf("message exceeds Telegram's %d-character limit", maxMessageRunes)
	}
	bot, err := s.findBot(ctx, identifier)
	if err != nil {
		return SendResult{}, err
	}
	peer := bot.AsInputPeer()
	if peer == nil || peer.AccessHash == 0 {
		return SendResult{}, fmt.Errorf("Telegram did not provide an access hash for Bot %q", botIdentifier(bot))
	}
	randomID, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return SendResult{}, fmt.Errorf("create Telegram message ID: %w", err)
	}
	updates, err := s.api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer:     peer,
		Message:  text,
		RandomID: randomID.Int64(),
	})
	if err != nil {
		return SendResult{}, fmt.Errorf("send Telegram message to %q: %w", botIdentifier(bot), err)
	}
	sentID := sentMessageID(updates)
	if sentID == 0 {
		return SendResult{}, errors.New("Telegram accepted the message but returned no message ID")
	}
	return SendResult{Bot: botInfo(bot), SentMessageID: sentID}, nil
}

func (s *Service) SendMessageAndWait(ctx context.Context, identifier, text string, waitSeconds int) (SendResult, error) {
	wait, err := normalizeWaitSeconds(waitSeconds)
	if err != nil {
		return SendResult{}, err
	}
	result, err := s.SendMessage(ctx, identifier, text)
	if err != nil || wait == 0 {
		return result, err
	}
	waitResult, err := s.WaitForReplies(ctx, identifier, result.SentMessageID, wait)
	if err != nil {
		return SendResult{}, err
	}
	result.Replies, result.TimedOut = waitResult.Replies, waitResult.TimedOut
	return result, nil
}

func (s *Service) WaitForReplies(ctx context.Context, identifier string, afterID, waitSeconds int) (WaitResult, error) {
	if afterID <= 0 {
		return WaitResult{}, errors.New("after_message_id must be positive")
	}
	wait, err := normalizeWaitSeconds(waitSeconds)
	if err != nil {
		return WaitResult{}, err
	}
	bot, err := s.findBot(ctx, identifier)
	if err != nil {
		return WaitResult{}, err
	}
	replies, err, found := s.pollReplies(ctx, bot, afterID, wait)
	if err != nil {
		return WaitResult{}, err
	}
	return WaitResult{Bot: botInfo(bot), AfterMessageID: afterID, Replies: replies, TimedOut: !found}, nil
}

func (s *Service) ownedBots(ctx context.Context) ([]*tg.User, error) {
	users, err := s.api.BotsGetAdminedBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("list Telegram Bots: %w", err)
	}
	bots := make([]*tg.User, 0, len(users))
	for _, item := range users {
		bot, ok := item.(*tg.User)
		if ok && bot != nil && bot.Bot && bot.ID > 0 {
			bots = append(bots, bot)
		}
	}
	return bots, nil
}

func (s *Service) findBot(ctx context.Context, identifier string) (*tg.User, error) {
	identifier = strings.TrimPrefix(strings.TrimSpace(identifier), "@")
	if identifier == "" {
		return nil, errors.New("bot_id is required")
	}
	bots, err := s.ownedBots(ctx)
	if err != nil {
		return nil, err
	}
	for _, bot := range bots {
		if identifier == strconv.FormatInt(bot.ID, 10) || strings.EqualFold(identifier, bot.Username) {
			return bot, nil
		}
	}
	return nil, fmt.Errorf("Bot %q is not in the Telegram account's managed Bot list", identifier)
}

func (s *Service) pollReplies(ctx context.Context, bot *tg.User, afterID, waitSeconds int) ([]Reply, error, bool) {
	deadline := time.NewTimer(time.Duration(waitSeconds) * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		replies, err := s.repliesAfter(ctx, bot, afterID)
		if err != nil {
			return nil, err, false
		}
		if len(replies) > 0 {
			return replies, nil, true
		}
		if waitSeconds == 0 {
			return nil, nil, false
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err(), false
		case <-deadline.C:
			return nil, nil, false
		case <-ticker.C:
		}
	}
}

func (s *Service) repliesAfter(ctx context.Context, bot *tg.User, afterID int) ([]Reply, error) {
	messages, err := s.history(ctx, bot, afterID)
	if err != nil {
		return nil, err
	}
	replies := make([]Reply, 0, len(messages))
	for _, message := range messages {
		if message.ID <= afterID || message.Out || strings.TrimSpace(message.Message) == "" {
			continue
		}
		replies = append(replies, Reply{MessageID: message.ID, Text: message.Message, Date: message.Date})
	}
	sort.Slice(replies, func(i, j int) bool { return replies[i].MessageID < replies[j].MessageID })
	return replies, nil
}

func (s *Service) history(ctx context.Context, bot *tg.User, afterID int) ([]*tg.Message, error) {
	peer := bot.AsInputPeer()
	if peer == nil || peer.AccessHash == 0 {
		return nil, fmt.Errorf("Telegram did not provide an access hash for Bot %q", botIdentifier(bot))
	}
	result, err := s.api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 100, MinID: afterID})
	if err != nil {
		return nil, fmt.Errorf("read Telegram replies from %q: %w", botIdentifier(bot), err)
	}
	switch result := result.(type) {
	case *tg.MessagesMessages:
		return messagePointers(result.Messages), nil
	case *tg.MessagesMessagesSlice:
		return messagePointers(result.Messages), nil
	case *tg.MessagesMessagesNotModified:
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected Telegram history response %T", result)
	}
}

func messagePointers(messages []tg.MessageClass) []*tg.Message {
	result := make([]*tg.Message, 0, len(messages))
	for _, item := range messages {
		if message, ok := item.(*tg.Message); ok && message != nil {
			result = append(result, message)
		}
	}
	return result
}

func botInfo(bot *tg.User) Bot {
	return Bot{ID: bot.ID, Username: bot.Username, Name: strings.TrimSpace(strings.TrimSpace(bot.FirstName) + " " + strings.TrimSpace(bot.LastName))}
}

func botIdentifier(bot *tg.User) string {
	if bot.Username != "" {
		return "@" + bot.Username
	}
	return strconv.FormatInt(bot.ID, 10)
}

func sentMessageID(updates tg.UpdatesClass) int {
	switch updates := updates.(type) {
	case *tg.UpdateShortSentMessage:
		return updates.ID
	case *tg.UpdateShortMessage:
		if updates.Out {
			return updates.ID
		}
	case *tg.UpdateShortChatMessage:
		if updates.Out {
			return updates.ID
		}
	case *tg.Updates:
		return sentMessageIDFromUpdates(updates.Updates)
	case *tg.UpdatesCombined:
		return sentMessageIDFromUpdates(updates.Updates)
	}
	return 0
}

func sentMessageIDFromUpdates(updates []tg.UpdateClass) int {
	for _, item := range updates {
		if update, ok := item.(*tg.UpdateNewMessage); ok {
			if message, ok := update.Message.(*tg.Message); ok && message != nil && message.Out {
				return message.ID
			}
		}
	}
	return 0
}

func normalizeWaitSeconds(value int) (int, error) {
	if value == 0 {
		return 0, nil
	}
	if value < 0 || value > maxWaitSeconds {
		return 0, fmt.Errorf("wait_seconds must be between 0 and %d", maxWaitSeconds)
	}
	return value, nil
}

type listBotsInput struct{}

type sendMessageInput struct {
	BotID       string `json:"bot_id" jsonschema:"Bot ID or username returned by list_bots"`
	Message     string `json:"message" jsonschema:"Text to send directly to the selected Telegram Bot"`
	WaitSeconds *int   `json:"wait_seconds,omitempty" jsonschema:"Seconds to wait for a Bot reply, from 0 to 600. The default is 30. Use 0 to send without waiting"`
}

type waitForRepliesInput struct {
	BotID          string `json:"bot_id" jsonschema:"Bot ID or username returned by list_bots"`
	AfterMessageID int    `json:"after_message_id" jsonschema:"The sent_message_id returned by send_message"`
	WaitSeconds    *int   `json:"wait_seconds,omitempty" jsonschema:"Seconds to wait for replies, from 0 to 600. The default is 30"`
}

func NewServer(service *Service) (*mcp.Server, error) {
	if service == nil {
		return nil, errors.New("Telegram MCP service is required")
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "tgbot-telegram", Version: "1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_bots",
		Description: "List all Telegram Bots managed by the logged-in Telegram account.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ listBotsInput) (*mcp.CallToolResult, []Bot, error) {
		bots, err := service.ListBots(ctx)
		return nil, bots, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "send_message",
		Description: "Send a text message directly to one of the listed Telegram Bots. Optionally wait for its reply.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input sendMessageInput) (*mcp.CallToolResult, SendResult, error) {
		wait := defaultWaitSeconds
		if input.WaitSeconds != nil {
			wait = *input.WaitSeconds
		}
		result, err := service.SendMessageAndWait(ctx, input.BotID, input.Message, wait)
		return nil, result, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "wait_for_replies",
		Description: "Wait for replies from a Telegram Bot after a sent message.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input waitForRepliesInput) (*mcp.CallToolResult, WaitResult, error) {
		wait := defaultWaitSeconds
		if input.WaitSeconds != nil {
			wait = *input.WaitSeconds
		}
		result, err := service.WaitForReplies(ctx, input.BotID, input.AfterMessageID, wait)
		return nil, result, err
	})
	return server, nil
}
