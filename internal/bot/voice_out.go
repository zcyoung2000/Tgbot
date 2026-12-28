package bot

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"tgbot/internal/tts"
)

const voiceReplyStateKey = "voice_reply_enabled"

func (r *Runtime) voiceReplyEnabled(ctx context.Context) bool {
	if r.store == nil || r.synthesizer == nil {
		return false
	}
	var enabled bool
	found, err := r.store.GetState(ctx, voiceReplyStateKey, &enabled)
	return err == nil && found && enabled
}

func (r *Runtime) SetVoiceReply(ctx context.Context, enabled bool) error {
	if r.store == nil {
		return fmt.Errorf("store unavailable")
	}
	return r.store.SetState(ctx, voiceReplyStateKey, enabled)
}

func (r *Runtime) maybeSendVoiceReply(ctx context.Context, chatID int64, answer string) {
	if r.synthesizer == nil || r.telegram == nil || chatID == 0 || !r.voiceReplyEnabled(ctx) {
		return
	}
	speech := tts.PrepareSpeechText(answer, tts.DefaultMaxRunes)
	if speech == "" {
		return
	}
	synthCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	audio, filename, err := r.synthesizer.Synthesize(synthCtx, speech)
	cancel()
	if err != nil {
		slog.Warn("tts synthesize failed", "bot", r.config.ID, "provider", r.synthesizer.Name(), "error", err)
		return
	}
	caption := shortLabel(speech, 900)
	_ = r.telegramRequest(ctx, chatID, func(requestCtx context.Context) error {
		_, sendErr := r.telegram.SendVoice(requestCtx, &tg.SendVoiceParams{
			ChatID:  chatID,
			Voice:   &models.InputFileUpload{Filename: filename, Data: bytes.NewReader(audio)},
			Caption: caption,
		})
		return sendErr
	})
}
