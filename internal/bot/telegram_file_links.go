package bot

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
)

const maxRichMessageDocuments = 10

var (
	markdownFileLink   = regexp.MustCompile(`(!?)\[([^\]]+)\]\((?:<([^>]+)>|([^\s)]+))(?:\s+"[^"]*")?\)`)
	richDocumentMarker = regexp.MustCompile(`!\[([^\]]+)\]\(tg://document\?id=[^)]+\)`)
)

type linkedWorkspaceFile struct {
	ID   string
	Path string
}

type textRange struct {
	start int
	end   int
}

func isLocalFileDestination(destination string) bool {
	trimmed := strings.TrimSpace(destination)
	return trimmed != "" && !strings.Contains(trimmed, "://") && !strings.HasPrefix(trimmed, "mailto:") && !strings.HasPrefix(trimmed, "#")
}

// markdownCodeRanges returns byte spans covered by fenced code blocks and
// inline code spans so link rewriting never mutates literal code examples.
func markdownCodeRanges(text string) []textRange {
	var ranges []textRange
	i := 0
	for i < len(text) {
		atLineStart := i == 0 || text[i-1] == '\n'
		if atLineStart {
			j := i
			for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
				j++
			}
			if j < len(text) && (text[j] == '`' || text[j] == '~') {
				fenceChar := text[j]
				k := j
				for k < len(text) && text[k] == fenceChar {
					k++
				}
				fenceLen := k - j
				if fenceLen >= 3 {
					lineEnd := strings.IndexByte(text[k:], '\n')
					if lineEnd < 0 {
						ranges = append(ranges, textRange{start: i, end: len(text)})
						return ranges
					}
					pos := k + lineEnd + 1
					end := len(text)
					for pos < len(text) {
						nextNL := strings.IndexByte(text[pos:], '\n')
						lineStop := len(text)
						if nextNL >= 0 {
							lineStop = pos + nextNL
						}
						trimmed := strings.TrimLeft(text[pos:lineStop], " \t")
						closeCount := 0
						for closeCount < len(trimmed) && trimmed[closeCount] == fenceChar {
							closeCount++
						}
						if closeCount >= fenceLen && strings.TrimSpace(trimmed[closeCount:]) == "" {
							end = lineStop
							if nextNL >= 0 {
								end++
							}
							break
						}
						if nextNL < 0 {
							break
						}
						pos = lineStop + 1
					}
					ranges = append(ranges, textRange{start: i, end: end})
					i = end
					continue
				}
			}
		}
		if text[i] == '`' {
			k := i
			for k < len(text) && text[k] == '`' {
				k++
			}
			tickLen := k - i
			closeNeedle := strings.Repeat("`", tickLen)
			search := k
			found := -1
			for search < len(text) {
				idx := strings.Index(text[search:], closeNeedle)
				if idx < 0 {
					break
				}
				candidate := search + idx
				after := candidate + tickLen
				if (candidate == k || text[candidate-1] != '`') && (after == len(text) || text[after] != '`') {
					found = after
					break
				}
				search = candidate + 1
			}
			if found > 0 {
				ranges = append(ranges, textRange{start: i, end: found})
				i = found
				continue
			}
			i = k
			continue
		}
		i++
	}
	return ranges
}

func inRanges(pos int, ranges []textRange) bool {
	for _, r := range ranges {
		if pos >= r.start && pos < r.end {
			return true
		}
		if pos < r.start {
			return false
		}
	}
	return false
}

func stripRichDocumentMarkers(text string) string {
	return richDocumentMarker.ReplaceAllString(text, "$1")
}

func (r *Runtime) extractWorkspaceFileReferences(answer string) (string, []linkedWorkspaceFile) {
	matches := markdownFileLink.FindAllStringSubmatchIndex(answer, -1)
	if len(matches) == 0 {
		return answer, nil
	}
	codeSpans := markdownCodeRanges(answer)
	var output strings.Builder
	files := make([]linkedWorkspaceFile, 0, len(matches))
	seen := make(map[string]string, len(matches))
	last := 0
	omitted := false
	for _, match := range matches {
		if inRanges(match[0], codeSpans) {
			continue
		}
		destination := ""
		if match[6] >= 0 {
			destination = answer[match[6]:match[7]]
		} else {
			destination = answer[match[8]:match[9]]
		}
		if !isLocalFileDestination(destination) && !strings.HasPrefix(strings.ToLower(destination), "tg://document?") {
			continue
		}
		label := answer[match[4]:match[5]]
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
