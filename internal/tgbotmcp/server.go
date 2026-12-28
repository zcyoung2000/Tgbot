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
	"unicode/utf8"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultHistoryLimit = 20
	maxHistoryLimit     = 100
	maxMessageRunes     = 4096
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

type ChatMessage struct {
	MessageID int    `json:"message_id"`
	Text      string `json:"text"`
	Date      int    `json:"date"`
	Direction string `json:"direction"`
}

type SendResult struct {
	Bot           Bot `json:"bot"`
	SentMessageID int `json:"sent_message_id"`
}

type ChatHistory struct {
	Bot          Bot           `json:"bot"`
	Messages     []ChatMessage `json:"messages"`
	NextBeforeID int           `json:"next_before_message_id,omitempty"`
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

func (s *Service) GetChatHistory(ctx context.Context, identifier string, limit, beforeID int) (ChatHistory, error) {
	if limit == 0 {
		limit = defaultHistoryLimit
	}
	if limit < 1 || limit > maxHistoryLimit {
		return ChatHistory{}, fmt.Errorf("limit must be between 1 and %d", maxHistoryLimit)
	}
	if beforeID < 0 {
		return ChatHistory{}, errors.New("before_message_id must not be negative")
	}
	bot, err := s.findBot(ctx, identifier)
	if err != nil {
		return ChatHistory{}, err
	}
	messages, err := s.history(ctx, bot, limit, beforeID)
	if err != nil {
		return ChatHistory{}, err
	}
	result := ChatHistory{Bot: botInfo(bot), Messages: make([]ChatMessage, 0, len(messages))}
	for _, message := range messages {
		if strings.TrimSpace(message.Message) == "" {
			continue
		}
		direction := "incoming"
		if message.Out {
			direction = "outgoing"
		}
		result.Messages = append(result.Messages, ChatMessage{MessageID: message.ID, Text: message.Message, Date: message.Date, Direction: direction})
	}
	if len(messages) == limit {
		result.NextBeforeID = messages[len(messages)-1].ID
	}
	return result, nil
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

func (s *Service) history(ctx context.Context, bot *tg.User, limit, beforeID int) ([]*tg.Message, error) {
	peer := bot.AsInputPeer()
	if peer == nil || peer.AccessHash == 0 {
		return nil, fmt.Errorf("Telegram did not provide an access hash for Bot %q", botIdentifier(bot))
	}
	request := &tg.MessagesGetHistoryRequest{Peer: peer, Limit: limit}
	if beforeID > 0 {
		request.MaxID = beforeID
	}
	result, err := s.api.MessagesGetHistory(ctx, request)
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

type listBotsInput struct{}

type ListBotsResult struct {
	Bots []Bot `json:"bots"`
}

type sendMessageInput struct {
	BotID   string `json:"bot_id" jsonschema:"Bot ID or username returned by list_bots"`
	Message string `json:"message" jsonschema:"Text to send directly to the selected Telegram Bot"`
}

type chatHistoryInput struct {
	BotID           string `json:"bot_id" jsonschema:"Bot ID or username returned by list_bots"`
	Limit           int    `json:"limit,omitempty" jsonschema:"Number of messages to return, from 1 to 100. Defaults to 20"`
	BeforeMessageID int    `json:"before_message_id,omitempty" jsonschema:"Return messages older than this message ID to retrieve an earlier page"`
}

func NewServer(service *Service) (*mcp.Server, error) {
	if service == nil {
		return nil, errors.New("Telegram MCP service is required")
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "tgbot-telegram", Version: "1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_bots",
		Description: "List all Telegram Bots managed by the logged-in Telegram account.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ listBotsInput) (*mcp.CallToolResult, ListBotsResult, error) {
		bots, err := service.ListBots(ctx)
		if err != nil {
			return nil, ListBotsResult{}, err
		}
		if bots == nil {
			bots = []Bot{}
		}
		return nil, ListBotsResult{Bots: bots}, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "send_message",
		Description: "Send a text message directly to one of the listed Telegram Bots and return immediately with the sent message ID.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input sendMessageInput) (*mcp.CallToolResult, SendResult, error) {
		result, err := service.SendMessage(ctx, input.BotID, input.Message)
		return nil, result, err
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_chat_history",
		Description: "Read recent incoming and outgoing text messages from a listed Telegram Bot chat. Use before_message_id with next_before_message_id to retrieve older pages.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input chatHistoryInput) (*mcp.CallToolResult, ChatHistory, error) {
		result, err := service.GetChatHistory(ctx, input.BotID, input.Limit, input.BeforeMessageID)
		return nil, result, err
	})
	return server, nil
}
