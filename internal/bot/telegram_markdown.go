package bot

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

var telegramMarkdown = goldmark.New(goldmark.WithExtensions(extension.Strikethrough))

func renderTelegramMarkdown(text string) (string, bool) {
	var rendered bytes.Buffer
	if err := telegramMarkdown.Convert([]byte(text), &rendered); err != nil {
		return text, false
	}
	formatted := rendered.String()
	for _, replacement := range []struct {
		from string
		to   string
	}{
		{"<strong>", "<b>"},
		{"</strong>", "</b>"},
		{"<em>", "<i>"},
		{"</em>", "</i>"},
		{"<del>", "<s>"},
		{"</del>", "</s>"},

		// Goldmark emits a newline after each structural HTML tag. Consume
		// the list-specific newlines together with their tags so loose lists
		// do not turn every item into several visual paragraphs.
		{"<ul>\n", ""},
		{"</ul>\n", ""},
		{"<ol>\n", ""},
		{"</ol>\n", ""},
		{"<li>\n<p>", "• "},
		{"</p>\n</li>\n", "\n"},
		{"<li>", "• "},
		{"</li>\n", "\n"},

		{"<p>", ""},
		{"</p>\n", "\n\n"},
		{"<h1>", "<b>"},
		{"</h1>\n", "</b>\n\n"},
		{"<h2>", "<b>"},
		{"</h2>\n", "</b>\n\n"},
		{"<h3>", "<b>"},
		{"</h3>\n", "</b>\n\n"},
		{"<h4>", "<b>"},
		{"</h4>\n", "</b>\n\n"},
		{"<h5>", "<b>"},
		{"</h5>\n", "</b>\n\n"},
		{"<h6>", "<b>"},
		{"</h6>\n", "</b>\n\n"},
		{"\n\n</blockquote>", "\n</blockquote>"},
		{"<hr>\n", "────────\n\n"},
		{"<hr />\n", "────────\n\n"},
	} {
		formatted = strings.ReplaceAll(formatted, replacement.from, replacement.to)
	}
	formatted = normalizeTelegramBlankLines(formatted)
	formatted = compactTelegramListSpacing(formatted)
	return strings.TrimSpace(formatted), true
}

func normalizeTelegramBlankLines(text string) string {
	lines := strings.Split(text, "\n")
	normalized := make([]string, 0, len(lines))
	inPreformatted := false
	pendingBlankLines := 0
	flushBlankLines := func() {
		for count := 0; count < min(pendingBlankLines, 2); count++ {
			normalized = append(normalized, "")
		}
		pendingBlankLines = 0
	}
	for _, line := range lines {
		if inPreformatted {
			normalized = append(normalized, line)
			if strings.Contains(line, "</pre>") {
				inPreformatted = false
			}
			continue
		}
		if line == "" {
			pendingBlankLines++
			continue
		}
		flushBlankLines()
		normalized = append(normalized, line)
		if strings.Contains(line, "<pre>") && !strings.Contains(line, "</pre>") {
			inPreformatted = true
		}
	}
	flushBlankLines()
	return strings.Join(normalized, "\n")
}

func compactTelegramListSpacing(text string) string {
	lines := strings.Split(text, "\n")
	compacted := make([]string, 0, len(lines))
	inPreformatted := false
	for index, line := range lines {
		if line == "" && !inPreformatted && len(compacted) > 0 && index+1 < len(lines) &&
			isTelegramListLine(compacted[len(compacted)-1]) && isTelegramListLine(lines[index+1]) {
			continue
		}
		compacted = append(compacted, line)
		if strings.Contains(line, "<pre>") {
			inPreformatted = true
		}
		if strings.Contains(line, "</pre>") {
			inPreformatted = false
		}
	}
	return strings.Join(compacted, "\n")
}

func isTelegramListLine(line string) bool {
	return strings.HasPrefix(strings.TrimLeft(line, " \t"), "• ")
}
