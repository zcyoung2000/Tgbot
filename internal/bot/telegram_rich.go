package bot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"tgbot/internal/store"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func (r *Runtime) sendRichMessage(ctx context.Context, chatID int64, message models.InputRichMessage, markup models.ReplyMarkup, documents ...linkedWorkspaceFile) (*models.Message, error) {
	return r.sendRichMessageWithPriority(ctx, chatID, false, message, markup, documents...)
}

func (r *Runtime) sendProgressMessage(ctx context.Context, chatID int64, message models.InputRichMessage, markup ...models.ReplyMarkup) (*models.Message, error) {
	var replyMarkup models.ReplyMarkup
	if len(markup) > 0 {
		replyMarkup = markup[0]
	}
	return r.sendRichMessageWithPriority(ctx, chatID, true, message, replyMarkup)
}

func (r *Runtime) sendRichMessageWithPriority(ctx context.Context, chatID int64, progress bool, message models.InputRichMessage, markup models.ReplyMarkup, documents ...linkedWorkspaceFile) (*models.Message, error) {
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
	err := request(ctx, chatID, func(requestCtx context.Context) error {
		var sendErr error
		sent, sendErr = r.telegram.SendRichMessage(requestCtx, &tg.SendRichMessageParams{
			ChatID:      chatID,
			RichMessage: message,
			ReplyMarkup: markup,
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

const telegramRichMessageLimit = 32768

var richDocumentLink = regexp.MustCompile(`!\[([^\]]+)\]\(tg://document\?id=document_\d+\)`)

func (r *Runtime) deliverRichReply(ctx context.Context, job store.Job, answer string, hasGeneratedFiles bool) error {
	var documents []linkedWorkspaceFile
	plain := job.Status == "failed" || job.Status == "cancelled"
	if !plain {
		answer, documents = r.extractWorkspaceFileReferences(answer)
	}
	// The old sender counted chunks after expanding file references. Skip those
	// once, then use rich-message progress for every delivery of the suffix.
	answer, err := remainingLegacyText(answer, job.DeliveryTextParts)
	if err != nil {
		return err
	}
	// Media IDs are local to a single message. Split replies display the labels
	// and send one group of documents after the text.
	var trailingDocuments []linkedWorkspaceFile
	if len(documents) > 0 && (job.DeliveryRichDocumentsSent || job.DeliveryTextParts > 0 || utf8.RuneCountInString(answer) > telegramRichMessageLimit) {
		answer = richDocumentLink.ReplaceAllString(answer, "$1")
		if !job.DeliveryRichDocumentsSent {
			trailingDocuments = documents
		}
		documents = nil
	}
	parts := telegramRichMessageParts(answer)
	progress := job.DeliveryRichParts
	if progress < 0 || progress > len(parts) {
		return fmt.Errorf("delivery rich progress %d outside reply range 0..%d", progress, len(parts))
	}
	clearLegacy := !r.isLegacyReplyKeyboardCleared(ctx)
	for index := progress; index < len(parts); index++ {
		message := models.InputRichMessage{Markdown: parts[index]}
		if plain {
			message = plainRichMessage(parts[index])
		}
		var markup models.ReplyMarkup
		if clearLegacy && index == progress {
			markup = models.ReplyKeyboardRemove{RemoveKeyboard: true}
		}
		requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
		_, err := r.sendRichMessage(requestCtx, job.ChatID, message, markup, documents...)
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
		requestCtx, cancel := context.WithTimeout(ctx, telegramDeliveryTimeout)
		defer cancel()
		if _, err := r.sendRichMessage(requestCtx, job.ChatID, models.InputRichMessage{}, nil, trailingDocuments...); err != nil {
			return fmt.Errorf("send referenced files: %w", err)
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
