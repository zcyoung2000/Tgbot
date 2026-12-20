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
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "bypassPermissions"}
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
			if event.ParentToolUseID != "" {
				continue
			}
			turns++
			if onEvent != nil {
				onEvent(provider.Event{Kind: "turn", Turn: turns})
			}
			usage = addUsage(usage, event.Message.Usage)
			for _, block := range event.Message.Content {
				switch block.Type {
				case "text":
					answer.WriteString(block.Text)
					if onEvent != nil {
						onEvent(provider.Event{Kind: "text", Text: block.Text})
					}
				case "tool_use":
					if onEvent != nil {
						onEvent(provider.Event{Kind: "tool", Tool: block.Name})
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
	SessionID       string `json:"session_id"`
	ParentToolUseID string `json:"parent_tool_use_id"`
	IsError         bool   `json:"is_error"`
	Errors          []string
	Result          string
	Cost            *float64 `json:"total_cost_usd"`
	Usage           *tokenUsage
	Message         struct {
		Content []struct{ Type, Text, Name string }
		Usage   *tokenUsage
	}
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
