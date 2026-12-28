package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-telegram/bot/models"
)

const (
	autoMemoryStateKey = "auto_memory_enabled"
	cbMemUndo          = "ctl:memundo:"
)

func (r *Runtime) autoMemoryEnabled(ctx context.Context) bool {
	if r.store != nil {
		var enabled bool
		if found, err := r.store.GetState(ctx, autoMemoryStateKey, &enabled); err == nil && found {
			return enabled
		}
	}
	return r.config.AutoMemory
}

func (r *Runtime) SetAutoMemory(ctx context.Context, enabled bool) error {
	if r.store == nil {
		return fmt.Errorf("store unavailable")
	}
	return r.store.SetState(ctx, autoMemoryStateKey, enabled)
}

func (r *Runtime) saveMemoryRevision(ctx context.Context, actor string) int64 {
	if r.store == nil {
		return 0
	}
	path := filepath.Join(r.dataDir, "MEMORY.md")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	id, err := r.store.SaveProfileRevision(ctx, "memory", string(data), actor)
	if err != nil {
		return 0
	}
	return id
}

func (r *Runtime) maybeCaptureMemory(parentCtx context.Context, chatID int64, userText, assistantText string) {
	if !r.autoMemoryEnabled(parentCtx) {
		return
	}
	userText = strings.TrimSpace(userText)
	if userText == "" || strings.HasPrefix(userText, "/") {
		return
	}
	r.bgWg.Add(1)
	go func() {
		defer r.bgWg.Done()
		ctx, cancel := context.WithTimeout(parentCtx, 20*time.Second)
		defer cancel()
		items := extractMemoryFacts(ctx, userText, assistantText)
		if len(items) == 0 {
			return
		}
		path := filepath.Join(r.dataDir, "MEMORY.md")
		existingBytes, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return
		}
		existing := string(existingBytes)
		existingLower := strings.ToLower(existing)
		var added []string
		for _, item := range items {
			clean := strings.TrimSpace(strings.TrimPrefix(strings.ReplaceAll(item, "\n", " "), "- "))
			if clean == "" || len([]rune(clean)) > 300 {
				continue
			}
			if strings.Contains(existingLower, strings.ToLower(clean)) {
				continue
			}
			added = append(added, clean)
		}
		if len(added) == 0 {
			return
		}
		revID := r.saveMemoryRevision(ctx, "auto-memory")
		var b strings.Builder
		b.WriteString(existing)
		if existing != "" && !strings.HasSuffix(existing, "\n") {
			b.WriteByte('\n')
		}
		for _, line := range added {
			fmt.Fprintf(&b, "- %s\n", line)
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
			slog.Warn("auto-memory write failed", "bot", r.config.ID, "error", err)
			return
		}
		if r.telegram != nil && chatID > 0 {
			var note strings.Builder
			note.WriteString("Saved to memory:")
			for _, line := range added {
				fmt.Fprintf(&note, "\n- %s", line)
			}
			var markup models.ReplyMarkup
			if revID > 0 {
				markup = models.InlineKeyboardMarkup{
					InlineKeyboard: [][]models.InlineKeyboardButton{
						{{Text: "Undo", CallbackData: cbMemUndo + strconv.FormatInt(revID, 10)}},
					},
				}
			}
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(note.String()), markup)
		}
	}()
}

var explicitMemoryPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:remember that|from now on|please always|always prefer|my preference is|i prefer|don't forget that)\s+(.+)`),
	regexp.MustCompile(`(?:请记住|记住|以后|从现在起|我偏好|默认使用)\s*[:：]?\s*(.+)`),
}

func extractMemoryFacts(ctx context.Context, userText, assistantText string) []string {
	apiKey := strings.TrimSpace(os.Getenv("TGBOT_MEMORY_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("TGBOT_MEMORY_MODE")))
	if apiKey != "" && mode != "heuristic" {
		if facts, err := extractMemoryFactsLLM(ctx, apiKey, userText, assistantText); err == nil {
			return facts
		}
	}
	return extractMemoryFactsHeuristic(userText)
}

func extractMemoryFactsHeuristic(userText string) []string {
	var facts []string
	seen := make(map[string]bool)
	for _, line := range strings.Split(userText, "\n") {
		line = strings.TrimSpace(line)
		for _, pat := range explicitMemoryPatterns {
			if m := pat.FindStringSubmatch(line); len(m) >= 2 {
				fact := strings.TrimSpace(strings.TrimRight(m[1], "。.!！"))
				if len([]rune(fact)) >= 4 && len([]rune(fact)) <= 240 && !seen[strings.ToLower(fact)] {
					seen[strings.ToLower(fact)] = true
					facts = append(facts, fact)
				}
				break
			}
		}
	}
	return facts
}

func extractMemoryFactsLLM(ctx context.Context, apiKey, userText, assistantText string) ([]string, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("TGBOT_MEMORY_BASE_URL")), "/")
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	model := strings.TrimSpace(os.Getenv("TGBOT_MEMORY_MODEL"))
	if model == "" {
		model = "gpt-4o-mini"
	}
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": "Extract 0 to 3 durable user preferences, decisions, or facts worth remembering across future conversations. Return a JSON array of short strings only. Return [] if nothing durable was stated."},
			{"role": "user", "content": "User: " + truncateHead(userText, 1200) + "\nAssistant: " + truncateHead(assistantText, 800)},
		},
		"temperature": 0,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("memory LLM returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, err
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out.Choices) == 0 {
		return nil, fmt.Errorf("invalid memory LLM response")
	}
	raw := strings.TrimSpace(out.Choices[0].Message.Content)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	var facts []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &facts); err != nil {
		return nil, err
	}
	return facts, nil
}
