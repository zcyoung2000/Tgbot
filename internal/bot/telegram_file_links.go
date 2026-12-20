package bot

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const maxRichMessageDocuments = 10

var markdownFileLink = regexp.MustCompile(`\[([^\]]+)\]\((?:<([^>]+)>|([^\s)]+))(?:\s+"[^"]*")?\)`)

type linkedWorkspaceFile struct {
	ID   string
	Path string
}

func isLocalFileDestination(destination string) bool {
	trimmed := strings.TrimSpace(destination)
	return trimmed != "" && !strings.Contains(trimmed, "://") && !strings.HasPrefix(trimmed, "mailto:") && !strings.HasPrefix(trimmed, "#")
}

func (r *Runtime) extractWorkspaceFileReferences(answer string) (string, []linkedWorkspaceFile) {
	matches := markdownFileLink.FindAllStringSubmatchIndex(answer, -1)
	if len(matches) == 0 {
		return answer, nil
	}
	var output strings.Builder
	files := make([]linkedWorkspaceFile, 0, len(matches))
	seen := make(map[string]string, len(matches))
	last := 0
	omitted := false
	for _, match := range matches {
		destination := ""
		if match[4] >= 0 {
			destination = answer[match[4]:match[5]]
		} else {
			destination = answer[match[6]:match[7]]
		}
		if !isLocalFileDestination(destination) && !strings.HasPrefix(strings.ToLower(destination), "tg://document?") {
			continue
		}
		label := answer[match[2]:match[3]]
		if !isLocalFileDestination(destination) {
			output.WriteString(answer[last:match[0]])
			output.WriteString(label)
			last = match[1]
			continue
		}
		path, err := r.resolveLinkedFile(destination)
		output.WriteString(answer[last:match[0]])
		if err != nil {
			output.WriteString(label)
			slog.Warn("skip unresolved file reference", "bot", r.config.ID, "file", filepath.Base(destination), "error", r.redact(err.Error()))
			output.WriteString(" (attachment unavailable)")
			last = match[1]
			continue
		}
		id, exists := seen[path]
		if !exists && len(files) >= maxRichMessageDocuments {
			omitted = true
			output.WriteString(label)
			last = match[1]
			continue
		}
		if !exists {
			id = fmt.Sprintf("document_%d", len(files)+1)
			seen[path] = id
			files = append(files, linkedWorkspaceFile{ID: id, Path: path})
		}
		output.WriteString("![" + label + "](tg://document?id=" + id + ")")
		last = match[1]
	}
	if last == 0 {
		return answer, nil
	}
	output.WriteString(answer[last:])
	if omitted {
		fmt.Fprintf(&output, "\n\nOnly the first %d referenced files were attached.", maxRichMessageDocuments)
	}
	return output.String(), files
}

func (r *Runtime) sendRichReply(ctx context.Context, chatID int64, answer string, documents []linkedWorkspaceFile, replyMarkup models.ReplyMarkup) error {
	media := make([]models.InputRichMessageMedia, 0, len(documents))
	files := make([]*os.File, 0, len(documents))
	usedNames := make(map[string]struct{}, len(documents))
	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
	for _, document := range documents {
		slog.Info("open referenced file for Telegram upload", "file", filepath.Base(document.Path))
		file, err := os.Open(document.Path)
		if err != nil {
			return fmt.Errorf("open referenced file %q: %w", document.Path, err)
		}
		files = append(files, file)
		attachmentName := filepath.Base(document.Path)
		if _, exists := usedNames[attachmentName]; exists {
			extension := filepath.Ext(attachmentName)
			base := strings.TrimSuffix(attachmentName, extension)
			for duplicate := 2; ; duplicate++ {
				attachmentName = fmt.Sprintf("%s (%d)%s", base, duplicate, extension)
				if _, exists := usedNames[attachmentName]; !exists {
					break
				}
			}
		}
		usedNames[attachmentName] = struct{}{}
		media = append(media, models.InputRichMessageMedia{
			ID: document.ID,
			Media: &models.InputMediaDocument{
				Media:           "attach://" + attachmentName,
				MediaAttachment: file,
			},
		})
	}
	_, err := r.telegram.SendRichMessage(ctx, &tg.SendRichMessageParams{
		ChatID: chatID,
		RichMessage: models.InputRichMessage{
			Markdown: answer,
			Media:    media,
		},
		ReplyMarkup: replyMarkup,
	})
	return err
}

func (r *Runtime) sendRichDocuments(ctx context.Context, chatID int64, documents []linkedWorkspaceFile, replyMarkup models.ReplyMarkup) error {
	blocks := make([]models.InputRichBlock, 0, len(documents))
	files := make([]*os.File, 0, len(documents))
	usedNames := make(map[string]struct{}, len(documents))
	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
	for _, document := range documents {
		slog.Info("open referenced file for Telegram upload", "file", filepath.Base(document.Path))
		file, err := os.Open(document.Path)
		if err != nil {
			return fmt.Errorf("open referenced file %q: %w", document.Path, err)
		}
		files = append(files, file)
		slog.Info("referenced file opened for Telegram upload", "file", filepath.Base(document.Path))
		attachmentName := filepath.Base(document.Path)
		if _, exists := usedNames[attachmentName]; exists {
			extension := filepath.Ext(attachmentName)
			base := strings.TrimSuffix(attachmentName, extension)
			for duplicate := 2; ; duplicate++ {
				attachmentName = fmt.Sprintf("%s (%d)%s", base, duplicate, extension)
				if _, exists := usedNames[attachmentName]; !exists {
					break
				}
			}
		}
		usedNames[attachmentName] = struct{}{}
		blocks = append(blocks, models.InputRichBlock{
			Type: models.RichBlockTypeDocument,
			InputRichBlockDocument: &models.InputRichBlockDocument{
				Document: models.InputMediaDocument{
					Media:           "attach://" + attachmentName,
					MediaAttachment: file,
				},
			},
		})
	}
	_, err := r.telegram.SendRichMessage(ctx, &tg.SendRichMessageParams{
		ChatID: chatID,
		RichMessage: models.InputRichMessage{
			Blocks: blocks,
		},
		ReplyMarkup: replyMarkup,
	})
	return err
}
