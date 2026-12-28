package bot

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

const maxRichMessageDocuments = 10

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

// markdownCodeRanges uses goldmark's CommonMark parser to return byte spans
// covered by fenced code blocks, indented code blocks, and inline code spans
// so link rewriting and message splitting never break literal code blocks.
func markdownCodeRanges(src string) []textRange {
	data := []byte(src)
	doc := goldmark.DefaultParser().Parse(text.NewReader(data))
	var ranges []textRange
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.FencedCodeBlock:
			lines := n.Lines()
			start, end := -1, -1
			if lines.Len() > 0 {
				start = lines.At(0).Start
				end = lines.At(lines.Len() - 1).Stop
			} else if n.Info != nil {
				start = n.Info.Segment.Start
				end = n.Info.Segment.Stop
			}
			if start < 0 {
				return ast.WalkContinue, nil
			}
			// Expand backward to include the opening fence line.
			openStart := start
			if openStart > 0 {
				prevNL := strings.LastIndexByte(src[:openStart-1], '\n')
				if prevNL >= 0 {
					openStart = prevNL + 1
				} else {
					openStart = 0
				}
			}
			// Expand forward to include the closing fence line when present.
			closeEnd := end
			if closeEnd < len(src) {
				nextNL := strings.IndexByte(src[closeEnd:], '\n')
				if nextNL >= 0 {
					closeEnd += nextNL + 1
				} else {
					closeEnd = len(src)
				}
			}
			ranges = append(ranges, textRange{start: openStart, end: closeEnd})
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock:
			lines := n.Lines()
			if lines.Len() > 0 {
				ranges = append(ranges, textRange{
					start: lines.At(0).Start,
					end:   lines.At(lines.Len() - 1).Stop,
				})
			}
			return ast.WalkSkipChildren, nil
		case *ast.CodeSpan:
			if n.ChildCount() == 0 {
				return ast.WalkContinue, nil
			}
			first, ok1 := n.FirstChild().(*ast.Text)
			last, ok2 := n.LastChild().(*ast.Text)
			if !ok1 || !ok2 {
				return ast.WalkContinue, nil
			}
			start := first.Segment.Start
			end := last.Segment.Stop
			for start > 0 && src[start-1] == '`' {
				start--
			}
			for end < len(src) && src[end] == '`' {
				end++
			}
			ranges = append(ranges, textRange{start: start, end: end})
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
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

type parsedMarkdownLink struct {
	start       int
	end         int
	label       string
	destination string
}

// findInlineMarkdownLinks parses inline [label](dest) and ![label](dest) links
// outside code ranges while supporting balanced parentheses in filenames
// (e.g. report (1).pdf) and angle-bracketed destinations (<my file.pdf>).
func findInlineMarkdownLinks(src string, codeRanges []textRange) []parsedMarkdownLink {
	var links []parsedMarkdownLink
	i := 0
	for i < len(src) {
		if inRanges(i, codeRanges) {
			i++
			continue
		}
		start := i
		if src[i] == '!' && i+1 < len(src) && src[i+1] == '[' {
			i++
		}
		if src[i] != '[' {
			i++
			continue
		}
		labelStart := i + 1
		bracketClose := -1
		for j := labelStart; j < len(src); j++ {
			if src[j] == '\n' {
				break
			}
			if src[j] == '\\' && j+1 < len(src) {
				j++
				continue
			}
			if src[j] == ']' {
				bracketClose = j
				break
			}
		}
		if bracketClose < 0 || bracketClose+1 >= len(src) || src[bracketClose+1] != '(' {
			i = labelStart
			continue
		}
		destStart := bracketClose + 2
		pos := destStart
		for pos < len(src) && (src[pos] == ' ' || src[pos] == '\t') {
			pos++
		}
		if pos >= len(src) {
			break
		}
		var dest string
		if src[pos] == '<' {
			closeAngle := strings.IndexByte(src[pos+1:], '>')
			if closeAngle < 0 {
				i = labelStart
				continue
			}
			dest = src[pos+1 : pos+1+closeAngle]
			pos = pos + 1 + closeAngle + 1
		} else {
			rawStart := pos
			parenDepth := 0
			for pos < len(src) {
				ch := src[pos]
				if ch == '\\' && pos+1 < len(src) {
					pos += 2
					continue
				}
				if ch == '(' {
					parenDepth++
				} else if ch == ')' {
					if parenDepth == 0 {
						break
					}
					parenDepth--
				} else if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
					break
				}
				pos++
			}
			dest = src[rawStart:pos]
		}
		if dest == "" {
			i = labelStart
			continue
		}
		for pos < len(src) && (src[pos] == ' ' || src[pos] == '\t') {
			pos++
		}
		// Skip optional "title" inside the link destination.
		if pos < len(src) && src[pos] == '"' {
			pos++
			for pos < len(src) && src[pos] != '"' && src[pos] != '\n' {
				if src[pos] == '\\' && pos+1 < len(src) {
					pos += 2
					continue
				}
				pos++
			}
			if pos < len(src) && src[pos] == '"' {
				pos++
			}
			for pos < len(src) && (src[pos] == ' ' || src[pos] == '\t') {
				pos++
			}
		}
		if pos >= len(src) || src[pos] != ')' {
			i = labelStart
			continue
		}
		links = append(links, parsedMarkdownLink{
			start:       start,
			end:         pos + 1,
			label:       src[labelStart:bracketClose],
			destination: dest,
		})
		i = pos + 1
	}
	return links
}

func (r *Runtime) extractWorkspaceFileReferences(answer string) (string, []linkedWorkspaceFile) {
	codeSpans := markdownCodeRanges(answer)
	matches := findInlineMarkdownLinks(answer, codeSpans)
	if len(matches) == 0 {
		return answer, nil
	}
	var output strings.Builder
	files := make([]linkedWorkspaceFile, 0, len(matches))
	seen := make(map[string]string, len(matches))
	last := 0
	omitted := false
	for _, match := range matches {
		destination := match.destination
		if !isLocalFileDestination(destination) && !strings.HasPrefix(strings.ToLower(destination), "tg://document?") {
			continue
		}
		label := match.label
		if !isLocalFileDestination(destination) {
			output.WriteString(answer[last:match.start])
			output.WriteString(label)
			last = match.end
			continue
		}
		path, err := r.resolveLinkedFile(destination)
		output.WriteString(answer[last:match.start])
		if err != nil {
			output.WriteString(label)
			slog.Warn("skip unresolved file reference", "bot", r.config.ID, "file", filepath.Base(destination), "error", r.redact(err.Error()))
			output.WriteString(" (attachment unavailable)")
			last = match.end
			continue
		}
		id, exists := seen[path]
		if !exists && len(files) >= maxRichMessageDocuments {
			omitted = true
			output.WriteString(label)
			last = match.end
			continue
		}
		if !exists {
			id = fmt.Sprintf("document_%d", len(files)+1)
			seen[path] = id
			files = append(files, linkedWorkspaceFile{ID: id, Path: path})
		}
		output.WriteString("![" + label + "](tg://document?id=" + id + ")")
		last = match.end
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
