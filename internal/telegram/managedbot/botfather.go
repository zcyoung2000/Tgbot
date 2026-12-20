package managedbot

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/gotd/td/tg"
)

// DeleteBot deletes a bot through BotFather after matching its account-owned
// username and completing BotFather's explicit confirmation prompt.
func DeleteBot(ctx context.Context, api botFatherAPI, username string) error {
	resolved, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: "BotFather"})
	if err != nil {
		return errors.New("无法连接 Telegram BotFather")
	}
	var botFather *tg.User
	for _, item := range resolved.Users {
		if user, ok := item.(*tg.User); ok && user != nil && strings.EqualFold(user.Username, "BotFather") {
			botFather = user
			break
		}
	}
	if botFather == nil || botFather.AccessHash == 0 {
		return errors.New("无法确认官方 BotFather 账号")
	}
	peer := &tg.InputPeerUser{UserID: botFather.ID, AccessHash: botFather.AccessHash}
	latestID, err := latestMessageID(ctx, api, peer)
	if err != nil {
		return errors.New("无法读取 BotFather 对话")
	}
	if err := sendBotFather(ctx, api, peer, "/deletebot"); err != nil {
		return errors.New("无法向 BotFather 发起删除")
	}
	message, err := waitForButton(ctx, api, peer, botFather.ID, latestID, false, func(text string) bool {
		return strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(text), "@"), username)
	})
	if err != nil {
		return errors.New("BotFather 未返回目标 Bot 的选择项")
	}
	button, err := matchingButton(message, func(text string) bool {
		return strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(text), "@"), username)
	})
	if err != nil {
		return errors.New("无法匹配 BotFather 中的目标 Bot")
	}
	if err := pressOrSend(ctx, api, peer, message, button); err != nil {
		return errors.New("无法在 BotFather 中选择目标 Bot")
	}
	confirmation, err := waitForText(ctx, api, peer, botFather.ID, message.ID, func(text string) bool {
		text = strings.ToLower(text)
		return strings.Contains(text, "are you sure") || strings.Contains(text, "delete this bot")
	})
	if err != nil {
		return errors.New("BotFather 未返回针对目标 Bot 的删除确认")
	}
	if err := sendBotFather(ctx, api, peer, "Yes, I am totally sure."); err != nil {
		return errors.New("无法确认 BotFather 删除请求")
	}
	_, err = waitForText(ctx, api, peer, botFather.ID, confirmation.ID, func(text string) bool {
		return strings.Contains(strings.ToLower(text), "bot is gone")
	})
	if err != nil {
		return errors.New("BotFather 未确认删除完成，请检查 BotFather 对话")
	}
	return nil
}

type menuButton struct {
	text string
	data []byte
}

func matchingButton(message *tg.Message, matches func(string) bool) (menuButton, error) {
	switch markup := message.ReplyMarkup.(type) {
	case *tg.ReplyInlineMarkup:
		for _, row := range markup.Rows {
			for _, button := range row.Buttons {
				if !matches(button.Text) {
					continue
				}
				callback, ok := button.Type.(*tg.InlineButtonTypeCallback)
				if !ok || len(callback.Data) == 0 {
					return menuButton{}, errors.New("button does not have callback data")
				}
				return menuButton{text: button.Text, data: callback.Data}, nil
			}
		}
	case *tg.ReplyKeyboardMarkup:
		for _, row := range markup.Rows {
			for _, button := range row.Buttons {
				if matches(button.Text) {
					return menuButton{text: button.Text}, nil
				}
			}
		}
	}
	return menuButton{}, errors.New("button not found")
}

func pressOrSend(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass, message *tg.Message, button menuButton) error {
	if len(button.data) == 0 {
		return sendBotFather(ctx, api, peer, button.text)
	}
	_, err := api.MessagesGetBotCallbackAnswer(ctx, &tg.MessagesGetBotCallbackAnswerRequest{Peer: peer, MsgID: message.ID, Data: button.data})
	return err
}

func waitForButton(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass, botFatherID int64, afterID int, inclusive bool, matches func(string) bool) (*tg.Message, error) {
	for {
		messages, err := history(ctx, api, peer)
		if err != nil {
			return nil, err
		}
		for _, message := range messages {
			if message.ID < afterID || (!inclusive && message.ID == afterID) || senderID(message) != botFatherID {
				continue
			}
			if _, err := matchingButton(message, matches); err == nil {
				return message, nil
			}
		}
		if err := waitTick(ctx); err != nil {
			return nil, err
		}
	}
}

func waitForText(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass, botFatherID int64, afterID int, matches func(string) bool) (*tg.Message, error) {
	for {
		messages, err := history(ctx, api, peer)
		if err != nil {
			return nil, err
		}
		for _, message := range messages {
			if message.ID > afterID && senderID(message) == botFatherID && matches(message.Message) {
				return message, nil
			}
		}
		if err := waitTick(ctx); err != nil {
			return nil, err
		}
	}
}

func senderID(message *tg.Message) int64 {
	from, ok := message.GetFromID()
	if ok {
		if user, ok := from.(*tg.PeerUser); ok {
			return user.UserID
		}
	}
	peer, ok := message.PeerID.(*tg.PeerUser)
	if !ok || message.Out {
		return 0
	}
	return peer.UserID
}

func latestMessageID(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass) (int, error) {
	messages, err := history(ctx, api, peer)
	if err != nil {
		return 0, err
	}
	var latest int
	for _, message := range messages {
		if message.ID > latest {
			latest = message.ID
		}
	}
	return latest, nil
}

func history(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass) ([]*tg.Message, error) {
	result, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 20})
	if err != nil {
		return nil, err
	}
	var messages []tg.MessageClass
	switch result := result.(type) {
	case *tg.MessagesMessages:
		messages = result.Messages
	case *tg.MessagesMessagesSlice:
		messages = result.Messages
	default:
		return nil, errors.New("unexpected BotFather history response")
	}
	var out []*tg.Message
	for _, item := range messages {
		if message, ok := item.(*tg.Message); ok && message != nil {
			out = append(out, message)
		}
	}
	return out, nil
}

func sendBotFather(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass, text string) error {
	randomID, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return err
	}
	request := &tg.MessagesSendMessageRequest{Peer: peer, Message: text, RandomID: randomID.Int64()}
	request.SetFlags()
	_, err = api.MessagesSendMessage(ctx, request)
	return err
}

func waitTick(ctx context.Context) error {
	timer := time.NewTimer(400 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
