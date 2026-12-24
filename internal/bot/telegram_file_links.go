package bot

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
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
