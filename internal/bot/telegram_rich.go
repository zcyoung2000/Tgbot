package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"tgbot/internal/provider"
	"tgbot/internal/store"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const turnSummaryStateKey = "turn_summary_enabled"

func (r *Runtime) turnSummaryEnabled(ctx context.Context) bool {
	if r.store == nil {
		return false
	}
	var enabled bool
	found, err := r.store.GetState(ctx, turnSummaryStateKey, &enabled)
	return err == nil && found && enabled
}

func (r *Runtime) SetTurnSummary(ctx context.Context, enabled bool) error {
	if r.store == nil {
		return fmt.Errorf("store unavailable")
	}
	return r.store.SetState(ctx, turnSummaryStateKey, enabled)
}

func (r *Runtime) sendRichMessage(ctx context.Context, chatID int64, message models.InputRichMessage, markup models.ReplyMarkup, documents ...linkedWorkspaceFile) (*models.Message, error) {
	return r.sendRichMessageWithOptions(ctx, chatID, false, 0, false, message, markup, documents...)
}

func (r *Runtime) sendRichMessageWithReply(ctx context.Context, chatID int64, replyToMsgID int, disableNotify bool, message models.InputRichMessage, markup models.ReplyMarkup) (*models.Message, error) {
	return r.sendRichMessageWithOptions(ctx, chatID, false, replyToMsgID, disableNotify, message, markup)
}

func (r *Runtime) sendProgressMessage(ctx context.Context, chatID int64, message models.InputRichMessage, markup ...models.ReplyMarkup) (*models.Message, error) {
	var replyMarkup models.ReplyMarkup
	if len(markup) > 0 {
		replyMarkup = markup[0]
	}
	return r.sendRichMessageWithOptions(ctx, chatID, true, 0, false, message, replyMarkup)
}

func (r *Runtime) sendRichMessageWithOptions(ctx context.Context, chatID int64, progress bool, replyToMsgID int, disableNotify bool, message models.InputRichMessage, markup models.ReplyMarkup, documents ...linkedWorkspaceFile) (*models.Message, error) {
	usedNames := make(map[string]struct{}, len(documents))
	for _, document := range documents {
		file, err := os.Open(document.Path)
		if err != nil {
			return nil, fmt.Errorf("open referenced file %q: %w", document.Path, err)
		}
		defer file.Close()
		attachmentName := filepath.Base(document.Path)
		extension := filepath.Ext(attachmentName)
		base := strings.TrimSuffix(attachmentName, extension)
		for duplicate := 2; ; duplicate++ {
			if _, exists := usedNames[attachmentName]; !exists {
				break
			}
			attachmentName = fmt.Sprintf("%s (%d)%s", base, duplicate, extension)
		}
		usedNames[attachmentName] = struct{}{}
		media := models.InputMediaDocument{
			Media:           "attach://" + attachmentName,
			MediaAttachment: file,
		}
		if message.Markdown == "" {
			// Standalone document blocks follow split replies and legacy text deliveries.
			message.Blocks = append(message.Blocks, models.InputRichBlock{
				Type:                   models.RichBlockTypeDocument,
				InputRichBlockDocument: &models.InputRichBlockDocument{Document: media},
			})
		} else {
			message.Media = append(message.Media, models.InputRichMessageMedia{ID: document.ID, Media: &media})
		}
	}
	var sent *models.Message
	request := r.telegramRequest
	if progress {
		request = r.telegramProgressRequest
	}
	var replyParams *models.ReplyParameters
	if replyToMsgID > 0 {
		replyParams = &models.ReplyParameters{
			MessageID:                replyToMsgID,
			AllowSendingWithoutReply: true,
		}
	}
	err := request(ctx, chatID, func(requestCtx context.Context) error {
		var sendErr error
		sent, sendErr = r.telegram.SendRichMessage(requestCtx, &tg.SendRichMessageParams{
			ChatID:              chatID,
			RichMessage:         message,
			ReplyMarkup:         markup,
			ReplyParameters:     replyParams,
			DisableNotification: disableNotify,
		})
		return sendErr
	})
	return sent, err
}

// Keep commands, file paths and provider errors literal, including Markdown punctuation.
func plainRichMessage(text string) models.InputRichMessage {
	return models.InputRichMessage{Blocks: []models.InputRichBlock{{
		Type: models.RichBlockTypeParagraph,
		InputRichBlockParagraph: &models.InputRichBlockParagraph{
			Text: models.RichText{PlainText: text},
		},
	}}}
}

func escapeProgressMD(s string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`*`, `\*`,
		`_`, `\_`,
		"`", "\\`",
		`[`, `\[`,
		`]`, `\]`,
		`<`, `\<`,
		`>`, `\>`,
	)
	return replacer.Replace(s)
}

func inlineCodeSpan(s string) string {
	clean := strings.ReplaceAll(s, "\n", " ")
	fence := "`"
	for strings.Contains(clean, fence) {
		fence += "`"
	}
	if strings.HasPrefix(clean, "`") || strings.HasSuffix(clean, "`") {
		return fence + " " + clean + " " + fence
	}
	return fence + clean + fence
}

// progressRichMessage uses Markdown so Telegram Desktop lays out progress bubbles
// compactly and tucks the timestamp beside the last line without a blank bottom row.
func progressRichMessage(sanitized string) models.InputRichMessage {
	trimmed := strings.TrimRight(sanitized, "\n\r\t ")
	if trimmed == "" {
		return models.InputRichMessage{Markdown: "Working 0s · 0 steps"}
	}
	if !strings.Contains(trimmed, "\n") {
		return models.InputRichMessage{Markdown: trimmed}
	}
	lines := strings.Split(trimmed, "\n")
	var out []string
	out = append(out, escapeProgressMD(lines[0]))
	inDraft := false
	for _, rawLine := range lines[1:] {
		line := strings.TrimRight(rawLine, "\r\t ")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !inDraft && (strings.HasPrefix(line, "• ") || strings.HasPrefix(line, "✓ ") || strings.HasPrefix(line, "✗ ")) {
			prefix := line[:len("• ")]
			if strings.HasPrefix(line, "✓ ") {
				prefix = "✓ "
			} else if strings.HasPrefix(line, "✗ ") {
				prefix = "✗ "
			}
			body := strings.TrimPrefix(line, prefix)
			if verb, detail, hasDetail := strings.Cut(body, ": "); hasDetail && detail != "" {
				suffix := ""
				if strings.HasPrefix(prefix, "✗ ") {
					if strings.HasSuffix(detail, " failed") {
						detail = strings.TrimSuffix(detail, " failed")
						suffix = " failed"
					} else if strings.HasSuffix(detail, " 失败") {
						detail = strings.TrimSuffix(detail, " 失败")
						suffix = " 失败"
					}
				}
				out = append(out, "- "+prefix+escapeProgressMD(verb)+": "+inlineCodeSpan(detail)+escapeProgressMD(suffix))
			} else {
				out = append(out, "- "+prefix+escapeProgressMD(body))
			}
		} else {
			inDraft = true
			out = append(out, escapeProgressMD(line))
		}
	}
	var b strings.Builder
	for i, line := range out {
		b.WriteString(line)
		if i < len(out)-1 {
			if strings.HasPrefix(line, "- ") && strings.HasPrefix(out[i+1], "- ") {
				b.WriteByte('\n')
			} else if strings.HasPrefix(line, "- ") || strings.HasPrefix(out[i+1], "- ") {
				b.WriteByte('\n')
			} else {
				b.WriteString("  \n")
			}
		}
	}
	return models.InputRichMessage{Markdown: b.String()}
}

func (r *Runtime) sendTypingAction(ctx context.Context, chatID int64) {
	if r.telegram == nil || chatID == 0 {
		return
	}
	if r.rateState(chatID).finalWaiting.Load() > 0 {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, _ = r.telegram.SendChatAction(reqCtx, &tg.SendChatActionParams{
		ChatID: chatID,
		Action: models.ChatActionTyping,
	})
}

const telegramRichMessageLimit = 32768

var richDocumentLink = regexp.MustCompile(`!\[([^\]]+)\]\(tg://document\?id=document_\d+\)`)

func formatTokenCount(n int64) string {
	if n >= 1000000 {
		return fmt.Sprintf("%.1fm tok", float64(n)/1000000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk tok", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d tok", n)
}

func (r *Runtime) formatTurnSummaryFooter(job store.Job) string {
	var parts []string
	if job.RecoveryProvider != "" {
		parts = append(parts, displayProviderName(job.RecoveryProvider))
	}
	if job.RecoveryModel != "" {
		parts = append(parts, shortLabel(job.RecoveryModel, 28))
	}
	r.jobDurMu.Lock()
	durMs, ok := r.jobDurationMs[job.ID]
	r.jobDurMu.Unlock()
	if ok && durMs >= 0 {
		sec := int64((durMs + 500) / 1000)
		parts = append(parts, fmt.Sprintf("%ds", sec))
	}
	if len(job.Usage) > 0 && string(job.Usage) != "null" {
		var u provider.Usage
		if json.Unmarshal(job.Usage, &u) == nil {
			totalTok := u.InputTokens + u.OutputTokens + u.ReasoningTokens
			if totalTok > 0 {
				parts = append(parts, formatTokenCount(totalTok))
			}
			if u.Cost > 0 {
				parts = append(parts, fmt.Sprintf("$%.4f", u.Cost))
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " · ")
}

func (r *Runtime) sendPlainMessageFallback(ctx context.Context, chatID int64, text string, markup models.ReplyMarkup) error {
	chunks := splitPlainTelegramChunks(text, 4000)
	for i, chunk := range chunks {
		var chunkMarkup models.ReplyMarkup
		if i == len(chunks)-1 {
			chunkMarkup = markup
		}
		err := r.telegramRequest(ctx, chatID, func(requestCtx context.Context) error {
			_, sendErr := r.telegram.SendMessage(requestCtx, &tg.SendMessageParams{
				ChatID:      chatID,
				Text:        chunk,
				ReplyMarkup: chunkMarkup,
			})
			return sendErr
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func splitPlainTelegramChunks(text string, maxUTF16 int) []string {
	if maxUTF16 <= 0 {
		maxUTF16 = 4000
	}
	var chunks []string
	for text != "" {
		units := 0
		end := len(text)
		for offset, ch := range text {
			w := utf16.RuneLen(ch)
			if units+w > maxUTF16 {
				end = offset
				break
			}
			units += w
		}
		if end == 0 {
			_, size := utf8.DecodeRuneInString(text)
			end = size
		}
		chunks = append(chunks, text[:end])
		text = text[end:]
	}
	return chunks
}

func (r *Runtime) sendLinkedDocument(ctx context.Context, chatID int64, path string) error {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			slog.Warn("skip vanished linked document", "bot", r.config.ID, "file", filepath.Base(path))
			return nil
		}
		return fmt.Errorf("open linked file %q: %w", path, err)
	}
	defer file.Close()
	return r.telegramRequest(ctx, chatID, func(requestCtx context.Context) error {
		_, sendErr := r.telegram.SendDocument(requestCtx, &tg.SendDocumentParams{
			ChatID:   chatID,
			Document: &models.InputFileUpload{Filename: filepath.Base(path), Data: file},
		})
		return sendErr
	})
}

func (r *Runtime) deliverRichReply(ctx context.Context, job store.Job, answer string, hasGeneratedFiles bool) error {
	var documents []linkedWorkspaceFile
	plain := job.Status == "failed" || job.Status == "cancelled"
	if !plain {
		answer, documents = r.extractWorkspaceFileReferences(answer)
	}
	if job.Status == "completed" && job.Source == "telegram" && !job.Isolated && r.turnSummaryEnabled(ctx) {
		if footer := r.formatTurnSummaryFooter(job); footer != "" {
			answer += "\n\n`" + footer + "`"
		}
	}
	// The old sender counted chunks after expanding file references. Skip those
	// once, then use rich-message progress for every delivery of the suffix.
	answer, err := remainingLegacyText(answer, job.DeliveryTextParts)
	if err != nil {
		return err
	}
	// Strip any literal tg://document links that may remain in pre-existing outbox rows or model output.
	answer = richDocumentLink.ReplaceAllString(answer, "$1")
	var trailingDocuments []linkedWorkspaceFile
	if len(documents) > 0 && !job.DeliveryRichDocumentsSent {
		trailingDocuments = documents
	}
	parts := telegramRichMessageParts(answer)
	progress := job.DeliveryRichParts
	if progress < 0 || progress > len(parts) {
		return fmt.Errorf("delivery rich progress %d outside reply range 0..%d", progress, len(parts))
	}
	showRecovery := plain && job.Source == "telegram" && job.ID > 0
	clearLegacy := !r.isLegacyReplyKeyboardCleared(ctx)
	if showRecovery && clearLegacy {
		r.clearLegacyReplyKeyboardOnce(ctx, job.ChatID)
		clearLegacy = false
	}
	for index := progress; index < len(parts); index++ {
		message := models.InputRichMessage{Markdown: parts[index]}
		if plain {
			message = plainRichMessage(parts[index])
		}
		var markup models.ReplyMarkup
		if showRecovery && index == len(parts)-1 {
			markup = r.failureRecoveryMarkup(ctx, job)
		} else if clearLegacy && index == progress {
			markup = models.ReplyKeyboardRemove{RemoveKeyboard: true}
		}
		requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
		_, err := r.sendRichMessage(requestCtx, job.ChatID, message, markup)
		if err != nil && errors.Is(err, tg.ErrorBadRequest) && !plain {
			slog.Warn("rich markdown rejected by Telegram; retrying as plain rich message", "bot", r.config.ID, "job", job.ID, "part", index+1, "error", r.redact(err.Error()))
			_, err = r.sendRichMessage(requestCtx, job.ChatID, plainRichMessage(parts[index]), markup)
		}
		if err != nil && errors.Is(err, tg.ErrorBadRequest) {
			slog.Warn("rich message rejected by Telegram; falling back to plain sendMessage", "bot", r.config.ID, "job", job.ID, "part", index+1, "error", r.redact(err.Error()))
			err = r.sendPlainMessageFallback(requestCtx, job.ChatID, parts[index], markup)
		}
		cancel()
		if err != nil {
			return fmt.Errorf("send rich reply part %d: %w", index+1, err)
		}
		if clearLegacy && index == progress && r.store != nil {
			_ = r.store.SetState(ctx, legacyReplyKeyboardClearedKey, true)
			clearLegacy = false
		}
		if err := r.store.MarkRichReplyDelivered(ctx, job.ID, index+1, len(trailingDocuments) == 0); err != nil {
			return fmt.Errorf("persist rich reply part %d: %w", index+1, err)
		}
	}
	if len(trailingDocuments) > 0 {
		for _, doc := range trailingDocuments {
			requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
			err := r.sendLinkedDocument(requestCtx, job.ChatID, doc.Path)
			cancel()
			if err != nil {
				return fmt.Errorf("send referenced file %q: %w", filepath.Base(doc.Path), err)
			}
		}
		return r.store.MarkRichReplyDelivered(ctx, job.ID, len(parts), true)
	}
	_ = hasGeneratedFiles
	return nil
}

// Only pre-upgrade outbox entries count accepted text in 4,000 UTF-16 unit chunks.
// New progress counts rich messages in the remaining suffix independently.
func remainingLegacyText(text string, parts int) (string, error) {
	for skipped := 0; skipped < parts; skipped++ {
		if text == "" {
			return "", fmt.Errorf("delivery text progress %d exceeds reply parts %d", parts, skipped)
		}
		units, end := 0, len(text)
		for offset, char := range text {
			units += utf16.RuneLen(char)
			if units > 4000 {
				end = offset
				break
			}
		}
		text = text[end:]
	}
	return text, nil
}

func telegramRichMessageParts(answer string) []string {
	var parts []string
	for answer != "" {
		part, rest := splitTelegramRichText(answer, telegramRichMessageLimit)
		if strings.TrimSpace(part) != "" {
			parts = append(parts, part)
		}
		answer = rest
	}
	return parts
}

func splitTelegramRichText(text string, limit int) (string, string) {
	if limit <= 0 {
		return "", text
	}
	for end := range text {
		if limit == 0 {
			// Prefer a paragraph or line boundary outside fenced code blocks.
			codeRanges := markdownCodeRanges(text)
			minSplit := end / 2
			for _, needle := range []string{"\n\n", "\n"} {
				searchEnd := end
				for searchEnd > minSplit {
					idx := strings.LastIndex(text[:searchEnd], needle)
					if idx < minSplit {
						break
					}
					candidate := idx + len(needle)
					if !inRanges(candidate, codeRanges) {
						return text[:candidate], text[candidate:]
					}
					searchEnd = idx
				}
			}
			if i := strings.LastIndex(text[:end], "\n\n"); i >= 0 {
				end = i + 2
			} else if i := strings.LastIndexByte(text[:end], '\n'); i >= 0 {
				end = i + 1
			}
			return text[:end], text[end:]
		}
		limit--
	}
	return text, ""
}
