package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tgbot/internal/provider"
)

type Provider struct {
	mu     sync.Mutex
	cancel context.CancelFunc
}

func New() *Provider           { return &Provider{} }
func (*Provider) Name() string { return "claude" }

func (p *Provider) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
	}
	return nil
}

func (p *Provider) Turn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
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
	if len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &session)
	}
	result, err := run(ctx, in, session, onEvent)
	if errors.Is(err, errMissingSession) {
		return run(ctx, in, "", onEvent)
	}
	return result, err
}

var errMissingSession = errors.New("Claude Code session unavailable")

func run(ctx context.Context, in provider.TurnInput, session string, onEvent provider.EventHandler) (provider.TurnResult, error) {
	prompt := in.Prompt
	resuming := session != ""
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--permission-mode", "bypassPermissions"}
	if session != "" {
		args = append(args, "--resume", session)
	} else if in.History != "" {
		prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + prompt
	}
	if in.System != "" {
		// MEMORY.md can change between turns, including on a native resume.
		args = append(args, "--append-system-prompt", in.System, "--system-prompt-snapshot", "off")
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
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = in.CWD
	cmd.Env = in.CommandEnv()
	cmd.Stdin = strings.NewReader(prompt)
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return provider.TurnResult{}, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return provider.TurnResult{}, fmt.Errorf("start Claude Code: %w", err)
	}
	var answer strings.Builder
	var usage *provider.Usage
	var final *frame
	var started bool
	turns := 0
	toolNames := make(map[string]string)
	toolIDsByIndex := make(map[int]string)
	var streamedText strings.Builder
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32*1024), 8*1024*1024)
	for scanner.Scan() {
		var event frame
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			continue
		}
		if event.SessionID != "" && event.ParentToolUseID == "" {
			session = event.SessionID
		}
		switch event.Type {
		case "assistant":
			started = true
			nested := event.ParentToolUseID != ""
			if !nested {
				turns++
				if onEvent != nil {
					onEvent(provider.Event{Kind: "turn", Turn: turns})
				}
				usage = addUsage(usage, event.Message.Usage)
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
						if onEvent != nil && streamedText.Len() == 0 {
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
			streamedText.Reset()
		case "user":
			for _, block := range event.Message.Content {
				if block.Type != "tool_result" {
					continue
				}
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
					PartialJSON string
				}
				ContentBlock struct {
					Type  string
					ID    string
					Name  string
					Index int
				}
			}
			if json.Unmarshal(event.Event, &stream) == nil {
				var raw map[string]json.RawMessage
				if json.Unmarshal(event.Event, &raw) == nil {
					var delta map[string]json.RawMessage
					if json.Unmarshal(raw["delta"], &delta) == nil {
						_ = json.Unmarshal(delta["partial_json"], &stream.Delta.PartialJSON)
					}
				}
				switch stream.Type {
				case "content_block_start":
					if stream.ContentBlock.Type == "tool_use" && stream.ContentBlock.ID != "" {
						if _, exists := toolNames[stream.ContentBlock.ID]; !exists && onEvent != nil {
							onEvent(provider.Event{Kind: "tool", Tool: stream.ContentBlock.Name})
						}
						toolNames[stream.ContentBlock.ID] = stream.ContentBlock.Name
						toolIDsByIndex[stream.Index] = stream.ContentBlock.ID
					}
				case "content_block_delta":
					if stream.Delta.Type == "thinking_delta" && stream.Delta.Thinking != "" {
						if onEvent != nil {
							onEvent(provider.Event{Kind: "thinking", Text: stream.Delta.Thinking})
						}
					}
					if stream.Delta.Type == "text_delta" && stream.Delta.Text != "" {
						streamedText.WriteString(stream.Delta.Text)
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
			}
		case "result":
			final = &event
		}
	}
	if err := scanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return provider.TurnResult{}, err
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
		// Never replay a prompt after Claude has started working on it.
		if resuming && !started && sessionUnavailable(message) {
			return provider.TurnResult{}, errMissingSession
		}
		if message == "" {
			message = "missing final result"
		}
		if onEvent != nil {
			onEvent(provider.Event{Kind: "error", Text: message})
		}
		return provider.TurnResult{}, fmt.Errorf("Claude Code failed: %s", message)
	}
	text := final.Result
	if strings.TrimSpace(text) == "" {
		text = answer.String()
	}
	if strings.TrimSpace(text) == "" {
		return provider.TurnResult{}, errors.New("Claude Code returned no assistant text")
	}
	// The result contains totals for the whole turn, including tool calls.
	if final.Usage != nil {
		usage = addUsage(nil, final.Usage)
	}
	if final.Cost != nil {
		if usage == nil {
			usage = &provider.Usage{}
		}
		usage.Cost, usage.Currency = *final.Cost, "USD"
	}
	cursor, _ := json.Marshal(session)
	return provider.TurnResult{Text: text, Cursor: cursor, Usage: usage}, nil
}

func writeMCPConfig(servers []provider.MCPServer) (string, func(), error) {
	configuration := struct {
		Servers map[string]any `json:"mcpServers"`
	}{Servers: make(map[string]any, len(servers))}
	for _, server := range servers {
		configuration.Servers[server.Name] = map[string]any{"type": "stdio", "command": server.Command, "args": server.Args, "env": server.Env}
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
	Type            string
	Subtype         string
	Event           json.RawMessage `json:"event"`
	SessionID       string          `json:"session_id"`
	ParentToolUseID string          `json:"parent_tool_use_id"`
	IsError         bool            `json:"is_error"`
	Errors          []string
	Result          string
	Cost            *float64 `json:"total_cost_usd"`
	Usage           *tokenUsage
	Message         struct {
		Content []claudeContentBlock
		Usage   *tokenUsage
	}
}

type claudeContentBlock struct {
	Type      string
	Text      string
	Thinking  string
	Name      string
	ID        string
	ToolUseID string
	Input     json.RawMessage
	Content   json.RawMessage
	IsError   bool
}

func (block *claudeContentBlock) UnmarshalJSON(data []byte) error {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	for key, target := range map[string]any{
		"type": &block.Type, "text": &block.Text, "thinking": &block.Thinking, "name": &block.Name, "id": &block.ID,
		"tool_use_id": &block.ToolUseID, "input": &block.Input, "content": &block.Content, "is_error": &block.IsError,
	} {
		if raw := values[key]; len(raw) > 0 {
			if err := json.Unmarshal(raw, target); err != nil {
				return err
			}
		}
	}
	return nil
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
	if u.Write == 0 {
		u.Write = u.Cache.Short + u.Cache.Long
	}
	total.CacheWriteTokens += u.Write
	return total
}

func sessionUnavailable(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "no conversation found with session id") || strings.Contains(message, "session not found") || strings.Contains(message, "conversation not found") || strings.Contains(message, "invalid session id")
}
