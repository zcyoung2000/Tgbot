package managedbot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/gotd/td/tg"
)

const (
	botFatherStepTimeout = 45 * time.Second
	botFatherMaxPages    = 20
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
	matchTarget := func(text string) bool {
		return strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(text), "@"), username)
	}
	stepCtx, stepCancel := context.WithTimeout(ctx, botFatherStepTimeout)
	message, button, err := findBotFatherButton(stepCtx, api, peer, botFather.ID, latestID, matchTarget)
	stepCancel()
	if err != nil {
		return errors.New("BotFather 未返回目标 Bot 的选择项")
	}
	if err := pressOrSend(ctx, api, peer, message, button); err != nil {
		return errors.New("无法在 BotFather 中选择目标 Bot")
	}
	stepCtx, stepCancel = context.WithTimeout(ctx, botFatherStepTimeout)
	confirmation, err := waitForTextMatching(stepCtx, api, peer, botFather.ID, message.ID, len(button.data) > 0, func(text string) bool {
		text = strings.ToLower(text)
		return strings.Contains(text, "are you sure") || strings.Contains(text, "delete this bot")
	})
	stepCancel()
	if err != nil {
		return errors.New("BotFather 未返回针对目标 Bot 的删除确认")
	}
	if err := sendBotFather(ctx, api, peer, "Yes, I am totally sure."); err != nil {
		return errors.New("无法确认 BotFather 删除请求")
	}
	stepCtx, stepCancel = context.WithTimeout(ctx, botFatherStepTimeout)
	_, err = waitForTextMatching(stepCtx, api, peer, botFather.ID, confirmation.ID, false, func(text string) bool {
		return strings.Contains(strings.ToLower(text), "bot is gone")
	})
	stepCancel()
	if err != nil {
		return errors.New("BotFather 未确认删除完成，请检查 BotFather 对话")
	}
	return nil
}

func isBotFatherNextPageButton(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed == "»" || trimmed == ">" || trimmed == "→" || strings.HasPrefix(trimmed, "»") || strings.EqualFold(trimmed, "next")
}

func findBotFatherButton(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass, botFatherID int64, afterID int, matchTarget func(string) bool) (*tg.Message, menuButton, error) {
	inclusive := false
	skipID := 0
	skipFP := ""
	for page := 0; page < botFatherMaxPages; page++ {
		message, err := waitForButtonAfter(ctx, api, peer, botFatherID, afterID, inclusive, skipID, skipFP, func(text string) bool {
			return matchTarget(text) || isBotFatherNextPageButton(text)
		})
		if err != nil {
			return nil, menuButton{}, err
		}
		if button, err := matchingButton(message, matchTarget); err == nil {
			return message, button, nil
		}
		nextButton, err := matchingButton(message, isBotFatherNextPageButton)
		if err != nil {
			return nil, menuButton{}, err
		}
		skipID = message.ID
		skipFP = buttonFingerprint(message)
		if err := pressOrSend(ctx, api, peer, message, nextButton); err != nil {
			return nil, menuButton{}, err
		}
		afterID = message.ID
		inclusive = len(nextButton.data) > 0
		if err := waitTick(ctx, 500*time.Millisecond); err != nil {
			return nil, menuButton{}, err
		}
	}
	return nil, menuButton{}, errors.New("target bot button not found across BotFather pages")
}

func buttonFingerprint(message *tg.Message) string {
	var b strings.Builder
	switch markup := message.ReplyMarkup.(type) {
	case *tg.ReplyInlineMarkup:
		for _, row := range markup.Rows {
			for _, button := range row.Buttons {
				b.WriteString(button.Text)
				b.WriteByte('|')
				if callback, ok := button.Type.(*tg.InlineButtonTypeCallback); ok {
					b.WriteString(hex.EncodeToString(callback.Data))
				}
				b.WriteByte(';')
			}
		}
	case *tg.ReplyKeyboardMarkup:
		for _, row := range markup.Rows {
			for _, button := range row.Buttons {
				b.WriteString(button.Text)
				b.WriteByte(';')
			}
		}
	}
	return b.String()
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
	return waitForButtonAfter(ctx, api, peer, botFatherID, afterID, inclusive, 0, "", matches)
}

func waitForButtonAfter(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass, botFatherID int64, afterID int, inclusive bool, skipID int, skipFP string, matches func(string) bool) (*tg.Message, error) {
	delay := 500 * time.Millisecond
	for {
		messages, err := history(ctx, api, peer)
		if err != nil {
			return nil, err
		}
		for _, message := range messages {
			if message.ID < afterID || (!inclusive && message.ID == afterID) || senderID(message) != botFatherID {
				continue
			}
			if skipID > 0 && message.ID == skipID && buttonFingerprint(message) == skipFP {
				continue
			}
			if _, err := matchingButton(message, matches); err == nil {
				return message, nil
			}
		}
		if err := waitTick(ctx, delay); err != nil {
			return nil, err
		}
		delay = min(delay*2, 2*time.Second)
	}
}

func waitForTextMatching(ctx context.Context, api botFatherAPI, peer tg.InputPeerClass, botFatherID int64, afterID int, inclusive bool, matches func(string) bool) (*tg.Message, error) {
	delay := 500 * time.Millisecond
	for {
		messages, err := history(ctx, api, peer)
		if err != nil {
			return nil, err
		}
		for _, message := range messages {
			if message.ID < afterID || (!inclusive && message.ID == afterID) || senderID(message) != botFatherID {
				continue
			}
			if matches(message.Message) {
				return message, nil
			}
		}
		if err := waitTick(ctx, delay); err != nil {
			return nil, err
		}
		delay = min(delay*2, 2*time.Second)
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

func waitTick(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
