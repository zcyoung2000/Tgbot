package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"

	"tgbot/internal/provider"
)

type Provider struct {
	mu      sync.Mutex
	current *exec.Cmd
}

func New() *Provider           { return &Provider{} }
func (*Provider) Name() string { return "codex" }

func (p *Provider) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == nil || p.current.Process == nil {
		return nil
	}
	return p.current.Process.Kill()
}

func (p *Provider) Turn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	var previousCursor string
	if len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &previousCursor)
	}
	prompt := in.Prompt
	if in.System != "" {
		prompt = in.System + "\n\n" + prompt
	}
	if in.History != "" && previousCursor == "" {
		prompt = "Conversation so far:\n" + in.History + "\n\nUser: " + prompt
	}
	args := []string{"exec"}
	if previousCursor != "" {
		args = append(args, "resume")
	}
	args = append(args, "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox")
	if previousCursor == "" {
		args = append(args, "-C", in.CWD)
	}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	args = appendMCPConfig(args, in.MCPServers)
	if previousCursor != "" {
		args = append(args, previousCursor)
	}
	args = append(args, "-")
	cmd := exec.CommandContext(ctx, "codex", args...)
	cmd.Dir = in.CWD
	cmd.Env = in.CommandEnv()
	// Use the documented stdin prompt form for both exec and resume. Passing a
	// prompt argument alongside piped stdin makes Codex wait for extra input.
	cmd.Stdin = strings.NewReader(prompt)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return provider.TurnResult{}, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	p.mu.Lock()
	p.current = cmd
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.current == cmd {
			p.current = nil
		}
		p.mu.Unlock()
	}()
	if err := cmd.Start(); err != nil {
		return provider.TurnResult{}, fmt.Errorf("start codex: %w", err)
	}
	var answer strings.Builder
	cursor := in.Cursor
	var usage *provider.Usage
	turns := 0
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32*1024), 4*1024*1024)
	for scanner.Scan() {
		var event struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		if event.Type == "turn.started" {
			turns++
			if onEvent != nil {
				onEvent(provider.Event{Kind: "turn", Turn: turns})
			}
		}
		if event.Type == "thread.started" {
			var values map[string]json.RawMessage
			if json.Unmarshal(scanner.Bytes(), &values) == nil && len(values["thread_id"]) > 0 {
				var id string
				if json.Unmarshal(values["thread_id"], &id) == nil {
					cursor, _ = json.Marshal(id)
				}
			}
		}
		if event.Type == "turn.completed" {
			var frame map[string]any
			if json.Unmarshal(scanner.Bytes(), &frame) == nil {
				if values, ok := frame["usage"].(map[string]any); ok {
					usage = &provider.Usage{
						InputTokens:       usageValue(values, "input_tokens"),
						CachedInputTokens: usageValue(values, "cached_input_tokens"),
						OutputTokens:      usageValue(values, "output_tokens"),
						ReasoningTokens:   usageValue(values, "reasoning_output_tokens"),
					}
				}
			}
		}
		if event.Type == "item.completed" && event.Item.Type == "agent_message" {
			answer.WriteString(event.Item.Text)
			if onEvent != nil {
				onEvent(provider.Event{Kind: "text", Text: event.Item.Text})
			}
		}
		if event.Type == "item.started" && onEvent != nil {
			onEvent(provider.Event{Kind: "tool", Tool: event.Item.Type})
		}
	}
	if err := scanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return provider.TurnResult{}, err
	}
	if err := cmd.Wait(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if previousCursor != "" && cursorUnavailable(message) {
			fallback := in
			fallback.Cursor = nil
			return p.Turn(ctx, fallback, onEvent)
		}
		return provider.TurnResult{}, fmt.Errorf("codex failed: %w: %s", err, message)
	}
	if strings.TrimSpace(answer.String()) == "" {
		return provider.TurnResult{}, errors.New("codex returned no assistant text")
	}
	return provider.TurnResult{Text: answer.String(), Cursor: cursor, Usage: usage}, nil
}

func appendMCPConfig(arguments []string, servers []provider.MCPServer) []string {
	for _, server := range servers {
		prefix := "mcp_servers." + server.Name + "."
		arguments = append(arguments, "--config", prefix+"command="+strconv.Quote(server.Command))
		args := make([]string, len(server.Args))
		for index, arg := range server.Args {
			args[index] = strconv.Quote(arg)
		}
		arguments = append(arguments, "--config", prefix+"args=["+strings.Join(args, ",")+"]")
		environment := make([]string, 0, len(server.Env))
		for key := range server.Env {
			environment = append(environment, key)
		}
		sort.Strings(environment)
		for _, key := range environment {
			arguments = append(arguments, "--config", prefix+"env."+key+"="+strconv.Quote(server.Env[key]))
		}
	}
	return arguments
}

func cursorUnavailable(stderr string) bool {
	message := strings.ToLower(stderr)
	return strings.Contains(message, "no conversation found") || strings.Contains(message, "thread not found") || strings.Contains(message, "session not found")
}

func usageValue(values map[string]any, key string) int64 {
	value, ok := values[key].(float64)
	if !ok {
		return 0
	}
	return int64(value)
}
