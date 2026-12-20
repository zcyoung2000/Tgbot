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
	formatted := strings.NewReplacer(
		"<strong>", "<b>", "</strong>", "</b>",
		"<em>", "<i>", "</em>", "</i>",
		"<del>", "<s>", "</del>", "</s>",
		"<p>", "", "</p>", "\n",
		"<h1>", "<b>", "</h1>", "</b>\n",
		"<h2>", "<b>", "</h2>", "</b>\n",
		"<h3>", "<b>", "</h3>", "</b>\n",
		"<h4>", "<b>", "</h4>", "</b>\n",
		"<h5>", "<b>", "</h5>", "</b>\n",
		"<h6>", "<b>", "</h6>", "</b>\n",
		"<ul>", "", "</ul>", "\n",
		"<ol>", "", "</ol>", "\n",
		"<li>", "• ", "</li>", "\n",
		"<hr />", "────────\n",
	).Replace(rendered.String())
	return strings.TrimSpace(formatted), true
}
