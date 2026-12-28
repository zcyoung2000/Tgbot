package claude

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"tgbot/internal/provider"
)

type Provider struct {
	StreamCLI
}

// StreamCLI runs a headless CLI speaking the Claude stream-json protocol.
type StreamCLI struct {
	Command          string
	DisplayName      string
	PermissionArgs   []string
	SystemPromptArgs []string
	TurnUsageKey     string // Metadata key for CLIs whose result.usage spans the whole session.
	SupportsImages   bool

	mu     sync.Mutex
	cancel context.CancelFunc
	active *streamTurn
}

type streamTurn struct {
	mu      sync.Mutex
	stdin   io.WriteCloser
	ready   bool
	settled bool
}

func New() *Provider {
	return &Provider{StreamCLI{
		Command:          "claude",
		DisplayName:      "Claude Code",
		PermissionArgs:   []string{"--permission-mode", "bypassPermissions"},
		SystemPromptArgs: []string{"--system-prompt-snapshot", "off"},
		SupportsImages:   true,
	}}
}

func (p *StreamCLI) Name() string { return p.Command }

func (p *StreamCLI) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
	}
	return nil
}

func (p *StreamCLI) Steer(ctx context.Context, text string) provider.SteerOutcome {
	p.mu.Lock()
	active := p.active
	p.mu.Unlock()
	if active == nil {
		return provider.SteerRefused
	}
	message, err := json.Marshal(map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]string{{"type": "text", "text": text}},
		},
	})
	if err != nil {
		return provider.SteerRefused
	}
	active.mu.Lock()
	defer active.mu.Unlock()
	if !active.ready || active.settled {
		return provider.SteerRefused
	}
	frame := append(message, '\n')
	n, err := active.stdin.Write(frame)
	if err == nil && n == len(frame) {
		return provider.SteerAccepted
	}
	if n > 0 {
		return provider.SteerIndeterminate
	}
	return provider.SteerRefused
}

func (p *StreamCLI) Turn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p.mu.Lock()
	p.cancel = cancel
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.cancel = nil
		p.mu.Unlock()
	}()

	var session string
	if !in.Ephemeral && len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &session)
	}
	result, err := p.run(ctx, in, session, onEvent)
	if errors.Is(err, errMissingSession) {
		if in.RequireResume {
			return provider.TurnResult{}, fmt.Errorf("resume %s session after restart: %w", p.DisplayName, err)
		}
		return p.run(ctx, in, "", onEvent)
	}
	return result, err
}

var errMissingSession = errors.New("native session unavailable")

func (p *StreamCLI) run(ctx context.Context, in provider.TurnInput, session string, onEvent provider.EventHandler) (provider.TurnResult, error) {
	prompt := in.Prompt
	resuming := session != ""
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages"}
	args = append(args, p.PermissionArgs...)
	if session != "" {
		args = append(args, "--resume", session)
	} else if in.History != "" && !in.Ephemeral {
		prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + prompt
	}
	if in.System != "" {
		// MEMORY.md can change between turns, including on a native resume.
		args = append(args, "--append-system-prompt", in.System)
		args = append(args, p.SystemPromptArgs...)
	}
	if len(in.MCPServers) > 0 {
		configPath, cleanup, err := writeMCPConfig(in.MCPServers)
		if err != nil {
			return provider.TurnResult{}, err
		}
		defer cleanup()
		args = append(args, "--mcp-config", configPath)
	}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	cmd := exec.CommandContext(ctx, p.Command, args...)
	provider.ConfigureCommand(cmd)
	cmd.Dir = in.CWD
	cmd.Env = in.CommandEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return provider.TurnResult{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return provider.TurnResult{}, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return provider.TurnResult{}, fmt.Errorf("start %s: %w", p.DisplayName, err)
	}
	active := &streamTurn{stdin: stdin}
	p.mu.Lock()
	p.active = active
	p.mu.Unlock()
	defer func() {
		active.mu.Lock()
		active.settled = true
		_ = stdin.Close()
		active.mu.Unlock()
		p.mu.Lock()
		if p.active == active {
			p.active = nil
		}
		p.mu.Unlock()
	}()
	content := buildUserContent(prompt, in.Images, p.SupportsImages)
	initial, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	if err != nil {
		_ = provider.KillCommand(cmd)
		_ = cmd.Wait()
		return provider.TurnResult{}, err
	}
	if _, err := stdin.Write(append(initial, '\n')); err != nil {
		_ = provider.KillCommand(cmd)
		_ = cmd.Wait()
		return provider.TurnResult{}, fmt.Errorf("send %s prompt: %w", p.DisplayName, err)
	}
	active.mu.Lock()
	active.ready = true
	active.mu.Unlock()
	var answer strings.Builder
	var usage *provider.Usage
	var messageUsage *tokenUsage
	var turnUsage *tokenUsage
	var final *frame
	var started bool
	var refusal *provider.ProviderError
	turns := 0
	toolNames := make(map[string]string)
	toolIDsByIndex := make(map[int]string)
	var lastMessageID string
	var streamedText bool
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32*1024), 8*1024*1024)
scanLoop:
	for scanner.Scan() {
		var event frame
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			continue
		}
		nested := event.ParentToolUseID != ""
		if event.SessionID != "" && !nested && !in.Ephemeral {
			session = event.SessionID
			cursor, _ := json.Marshal(session)
			in.CheckpointCursor(cursor)
		}
		if !nested && p.TurnUsageKey != "" && (event.Subtype == "usage_update" || event.Type == "result") {
			if snapshot := turnUsageSnapshot(event.Meta[p.TurnUsageKey]); snapshot != nil {
				turnUsage = snapshot
			}
		}
		if !nested && isPreambleFrame(event) {
			continue
		}
		switch event.Type {
		case "assistant":
			if !nested {
				if syn := detectSyntheticRefusal(event, !started); syn != nil {
					refusal = syn
					continue
				}
			}
			started = true
			if !nested {
				// Some CLIs emit multiple blocks with the same message ID. The
				// last usage for that call supersedes earlier estimates.
				if event.Message.ID == "" || event.Message.ID != lastMessageID {
					usage = addUsage(usage, messageUsage)
					messageUsage = nil
					lastMessageID = event.Message.ID
					turns++
					if onEvent != nil {
						onEvent(provider.Event{Kind: "turn", Turn: turns})
					}
				}
				if event.Message.Usage != nil {
					messageUsage = event.Message.Usage
				}
			}
			for _, block := range event.Message.Content {
				switch block.Type {
				case "thinking":
					thinking := block.Thinking
					if thinking == "" {
						thinking = block.Text
					}
					if thinking != "" && onEvent != nil {
						onEvent(provider.Event{Kind: "thinking", Text: thinking, Replace: true})
					}
				case "text":
					if !nested {
						answer.WriteString(block.Text)
						if onEvent != nil && !streamedText {
							onEvent(provider.Event{Kind: "text", Text: block.Text})
						}
					}
				case "tool_use":
					if block.ID == "" {
						if onEvent != nil {
							onEvent(provider.Event{Kind: "tool", Tool: block.Name})
						}
						continue
					}
					eventKind := "tool"
					if _, exists := toolNames[block.ID]; exists {
						eventKind = "tool_input"
					}
					if onEvent != nil {
						onEvent(provider.Event{Kind: eventKind, Tool: block.Name, Input: claudeRawJSON(block.Input), Replace: true})
					}
					toolNames[block.ID] = block.Name
				}
			}
			if !nested && event.Message.ID == "" {
				streamedText = false
			}
		case "user":
			for _, block := range event.Message.Content {
				if block.Type != "tool_result" {
					continue
				}
				started = true
				tool := toolNames[block.ToolUseID]
				if output := claudeToolResultText(block.Content); output != "" && onEvent != nil {
					onEvent(provider.Event{Kind: "tool_output", Tool: tool, Text: output, Replace: true})
				}
				if onEvent != nil {
					onEvent(provider.Event{Kind: "tool_done", Tool: tool, Failed: block.IsError})
				}
			}
		case "stream_event":
			var stream struct {
				Type  string
				Index int
				Delta struct {
					Type        string
					Text        string
					Thinking    string
					PartialJSON string `json:"partial_json"`
				}
				ContentBlock struct {
					Type string
					ID   string
					Name string
				} `json:"content_block"`
			}
			if json.Unmarshal(event.Event, &stream) != nil {
				continue
			}
			switch stream.Type {
			case "message_start":
				if !nested {
					streamedText = false
				}
			case "content_block_start":
				started = true
				if stream.ContentBlock.Type == "tool_use" && stream.ContentBlock.ID != "" {
					if _, exists := toolNames[stream.ContentBlock.ID]; !exists && onEvent != nil {
						onEvent(provider.Event{Kind: "tool", Tool: stream.ContentBlock.Name})
					}
					toolNames[stream.ContentBlock.ID] = stream.ContentBlock.Name
					toolIDsByIndex[stream.Index] = stream.ContentBlock.ID
				}
			case "content_block_delta":
				started = true
				if stream.Delta.Type == "thinking_delta" && stream.Delta.Thinking != "" {
					if onEvent != nil {
						onEvent(provider.Event{Kind: "thinking", Text: stream.Delta.Thinking})
					}
				}
				if !nested && stream.Delta.Type == "text_delta" && stream.Delta.Text != "" {
					streamedText = true
					if onEvent != nil {
						onEvent(provider.Event{Kind: "text", Text: stream.Delta.Text})
					}
				}
				if stream.Delta.Type == "input_json_delta" && stream.Delta.PartialJSON != "" {
					tool := toolNames[toolIDsByIndex[stream.Index]]
					if onEvent != nil {
						onEvent(provider.Event{Kind: "tool_input", Tool: tool, Input: stream.Delta.PartialJSON})
					}
				}
			}
		case "result":
			if !nested {
				final = &event
				active.mu.Lock()
				active.settled = true
				_ = stdin.Close()
				active.mu.Unlock()
				if event.Subtype == "success" {
					break scanLoop
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		_ = provider.KillCommand(cmd)
		_ = cmd.Wait()
		return provider.TurnResult{}, err
	}
	if final != nil && final.Subtype == "success" {
		_, _ = io.Copy(io.Discard, stdout)
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return provider.TurnResult{}, ctx.Err()
	}
	if waitErr != nil || final == nil || final.IsError || (final.Subtype != "" && final.Subtype != "success") {
		message := strings.TrimSpace(stderr.String())
		if final != nil {
			message = strings.TrimSpace(strings.Join(final.Errors, "\n") + "\n" + final.Result + "\n" + message)
			if message == "" {
				message = final.Subtype
			}
		}
		// A partial tool call may already have side effects before the assistant frame.
		if resuming && !started && sessionUnavailable(message) {
			return provider.TurnResult{}, errMissingSession
		}
		if message == "" {
			message = "missing final result"
		}
		if onEvent != nil {
			onEvent(provider.Event{Kind: "error", Text: message})
		}
		if refusal != nil {
			if refusal.Message == "" {
				refusal.Message = message
			}
			return provider.TurnResult{}, refusal
		}
		if classified := classifyClaudeFailure(message, !started); classified != nil {
			return provider.TurnResult{}, classified
		}
		return provider.TurnResult{}, fmt.Errorf("%s failed: %s", p.DisplayName, message)
	}
	text := final.Result
	if strings.TrimSpace(text) == "" {
		text = answer.String()
	}
	if strings.TrimSpace(text) == "" {
		return provider.TurnResult{}, fmt.Errorf("%s returned no assistant text", p.DisplayName)
	}
	// A snapshot replaces all per-call estimates. Older CLIs may only supply
	// individual assistant usage or, on a new session, the first result total.
	if turnUsage != nil {
		usage = addUsage(nil, turnUsage)
	} else if final.Usage != nil && (p.TurnUsageKey == "" || !resuming) {
		usage = addUsage(nil, final.Usage)
	} else {
		usage = addUsage(usage, messageUsage)
	}
	if final.Cost != nil {
		if usage == nil {
			usage = &provider.Usage{}
		}
		usage.Cost, usage.Currency = *final.Cost, "USD"
	}
	var cursor json.RawMessage
	if !in.Ephemeral {
		cursor, _ = json.Marshal(session)
	}
	return provider.TurnResult{Text: text, Cursor: cursor, Usage: usage}, nil
}

func turnUsageSnapshot(raw json.RawMessage) *tokenUsage {
	var snapshot struct {
		Scope string `json:"scope"`
		Kind  string `json:"kind"`
		Total struct {
			Usage *tokenUsage `json:"usage"`
		} `json:"total"`
	}
	if json.Unmarshal(raw, &snapshot) != nil || snapshot.Scope != "turn" || snapshot.Kind != "snapshot" {
		return nil
	}
	return snapshot.Total.Usage
}

func writeMCPConfig(servers []provider.MCPServer) (string, func(), error) {
	configuration := struct {
		Servers map[string]any `json:"mcpServers"`
	}{Servers: make(map[string]any, len(servers))}
	for _, server := range servers {
		if server.Transport == "http" || server.Transport == "sse" {
			entry := map[string]any{"type": server.Transport, "url": server.URL}
			if len(server.Headers) > 0 {
				entry["headers"] = server.Headers
			}
			configuration.Servers[server.Name] = entry
			continue
		}
		entry := map[string]any{"type": "stdio", "command": server.Command}
		if len(server.Args) > 0 {
			entry["args"] = server.Args
		}
		if len(server.Env) > 0 {
			entry["env"] = server.Env
		}
		configuration.Servers[server.Name] = entry
	}
	data, err := json.Marshal(configuration)
	if err != nil {
		return "", nil, err
	}
	directory, err := os.MkdirTemp("", "tgbot-claude-mcp-")
	if err != nil {
		return "", nil, err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	path := filepath.Join(directory, "mcp.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	return path, func() { _ = os.RemoveAll(directory) }, nil
}

type frame struct {
	Type              string
	Subtype           string
	Error             string                     `json:"error"`
	APIError          string                     `json:"api_error"`
	IsAPIErrorMessage bool                       `json:"is_api_error_message"`
	IsReplay          bool                       `json:"isReplay"`
	Event             json.RawMessage            `json:"event"`
	SessionID         string                     `json:"session_id"`
	ParentToolUseID   string                     `json:"parent_tool_use_id"`
	IsError           bool                       `json:"is_error"`
	Errors            []string
	Result            string
	Cost              *float64 `json:"total_cost_usd"`
	Usage             *tokenUsage
	Meta              map[string]json.RawMessage `json:"_meta"`
	Message           struct {
		ID      string
		Model   string
		Content []claudeContentBlock
		Usage   *tokenUsage
	}
}

type claudeContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"input"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func claudeToolResultText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string
		Text string
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var result strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			result.WriteString(block.Text)
		}
	}
	return result.String()
}

func claudeRawJSON(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return string(raw)
	}
	data, err := json.Marshal(value)
	if err != nil {
		return string(raw)
	}
	return string(data)
}

type tokenUsage struct {
	Input  int64 `json:"input_tokens"`
	Output int64 `json:"output_tokens"`
	Read   int64 `json:"cache_read_input_tokens"`
	Write  int64 `json:"cache_creation_input_tokens"`
	Cache  struct {
		Short int64 `json:"ephemeral_5m_input_tokens"`
		Long  int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

func addUsage(total *provider.Usage, u *tokenUsage) *provider.Usage {
	if u == nil {
		return total
	}
	if total == nil {
		total = &provider.Usage{}
	}
	total.InputTokens += u.Input
	total.OutputTokens += u.Output
	total.CachedInputTokens += u.Read
	writeTokens := u.Write
	if writeTokens == 0 {
		writeTokens = u.Cache.Short + u.Cache.Long
	}
	total.CacheWriteTokens += writeTokens
	return total
}

var (
	claudeOAuthExpiredPattern = regexp.MustCompile(`(?i)\boauth\b.{0,40}\b(?:expired|revoked)\b`)
	claudeUsageLimitPattern   = regexp.MustCompile(`(?i)(?:usage[\s_-]*limit|rate[\s_-]*limit|hit your limit|quota exceeded|too many requests)`)
)

func isPreambleFrame(f frame) bool {
	if f.Type == "system" && (f.Subtype == "init" || f.Subtype == "status") {
		return true
	}
	if f.Type == "user" && f.IsReplay {
		return true
	}
	if f.Type == "rate_limit_event" {
		return true
	}
	return false
}

func detectSyntheticRefusal(f frame, preActivity bool) *provider.ProviderError {
	if f.Type != "assistant" || f.Message.Model != "<synthetic>" || !f.IsAPIErrorMessage || len(f.Message.Content) == 0 {
		return nil
	}
	var text strings.Builder
	for _, block := range f.Message.Content {
		if block.Type != "text" {
			return nil
		}
		text.WriteString(block.Text)
	}
	msg := strings.TrimSpace(text.String())
	if f.Error == "authentication_failed" || claudeOAuthExpiredPattern.MatchString(msg) {
		return &provider.ProviderError{
			Kind:        provider.ErrorAuth,
			Scope:       "engine",
			PreActivity: preActivity,
			Message:     msg,
		}
	}
	if f.APIError == "usage_limit_reached" || (f.Error == "rate_limit" && claudeUsageLimitPattern.MatchString(msg)) {
		return &provider.ProviderError{
			Kind:        provider.ErrorUsageLimit,
			Scope:       "engine",
			PreActivity: preActivity,
			Message:     msg,
		}
	}
	return nil
}

func classifyClaudeFailure(message string, preActivity bool) *provider.ProviderError {
	lower := strings.ToLower(message)
	if strings.Contains(lower, "authentication_failed") || strings.Contains(lower, "not logged in") ||
		strings.Contains(lower, "please run /login") || claudeOAuthExpiredPattern.MatchString(message) {
		return &provider.ProviderError{
			Kind:        provider.ErrorAuth,
			Scope:       "engine",
			PreActivity: preActivity,
			Message:     message,
		}
	}
	if strings.Contains(lower, "usage_limit_reached") || claudeUsageLimitPattern.MatchString(message) {
		return &provider.ProviderError{
			Kind:        provider.ErrorUsageLimit,
			Scope:       "engine",
			PreActivity: preActivity,
			Message:     message,
		}
	}
	return nil
}

func buildUserContent(prompt string, images []provider.ImageAttachment, includeImages bool) []map[string]any {
	blocks := []map[string]any{{"type": "text", "text": prompt}}
	if !includeImages || len(images) == 0 {
		return blocks
	}
	const maxImageBytes = 10 * 1024 * 1024
	for _, img := range images {
		if img.Path == "" || img.MimeType == "" {
			continue
		}
		info, err := os.Stat(img.Path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxImageBytes {
			continue
		}
		data, err := os.ReadFile(img.Path)
		if err != nil {
			continue
		}
		blocks = append(blocks, map[string]any{
			"type": "image",
			"source": map[string]string{
				"type":       "base64",
				"media_type": img.MimeType,
				"data":       base64.StdEncoding.EncodeToString(data),
			},
		})
	}
	return blocks
}

func sessionUnavailable(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "no conversation found with session id") || strings.Contains(message, "session not found") || strings.Contains(message, "conversation not found") || strings.Contains(message, "invalid session id")
}
