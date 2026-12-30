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
	"time"

	"tgbot/internal/provider"
)

type Provider struct {
	mu          sync.Mutex
	current     *exec.Cmd
	cancelTurn  context.CancelFunc
	idleTimeout time.Duration
	activeTurn  *activeAppTurn
}

type codexItem struct {
	Arguments        json.RawMessage
	Args             json.RawMessage
	Input            json.RawMessage
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	Name             string          `json:"name"`
	Tool             string          `json:"tool"`
	Text             string          `json:"text"`
	Command          string          `json:"command"`
	AggregatedOutput json.RawMessage `json:"aggregated_output"`
	Output           json.RawMessage `json:"output"`
	Result           json.RawMessage `json:"result"`
	Content          json.RawMessage `json:"content"`
	Summary          json.RawMessage `json:"summary"`
	Status           string          `json:"status"`
	ExitCode         *int            `json:"exit_code"`
}

func New() *Provider           { return &Provider{idleTimeout: warmIdle} }
func (*Provider) Name() string { return "codex" }

func (p *Provider) Stop() error {
	p.mu.Lock()
	if p.cancelTurn != nil {
		p.cancelTurn()
	}
	idle := p.takeWarm()
	err := provider.KillCommand(p.current)
	p.mu.Unlock()
	if idle != nil {
		idle.stop()
	}
	return err
}

func (p *Provider) turnExecLegacy(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	var previousCursor string
	if !in.Ephemeral && len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &previousCursor)
	}
	prompt := in.Prompt
	if in.System != "" {
		prompt = in.System + "\n\n" + prompt
	}
	if !in.Ephemeral && in.History != "" && previousCursor == "" {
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
	env := in.CommandEnv()
	args, env = appendMCPConfig(args, env, in.MCPServers)
	if previousCursor != "" {
		args = append(args, previousCursor)
	}
	args = append(args, "-")
	cmd := exec.CommandContext(ctx, "codex", args...)
	provider.ConfigureCommand(cmd)
	cmd.Dir = in.CWD
	cmd.Env = env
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
	started := false
	turns := 0
	toolOutputs := make(map[string]string)
	toolInputs := make(map[string]string)
	startedTools := make(map[string]bool)
	completedTools := make(map[string]bool)
	agentText := make(map[string]string)
	streamedAnswer := make(map[string]string)
	reasoningText := make(map[string]string)
	var lastError string
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32*1024), 4*1024*1024)
	for scanner.Scan() {
		var event struct {
			Error   string
			Message string
			Type    string    `json:"type"`
			Item    codexItem `json:"item"`
			ItemID  string    `json:"item_id"`
			Delta   string    `json:"delta"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		if event.Type == "error" || strings.HasSuffix(event.Type, ".failed") {
			lastError = strings.TrimSpace(event.Error)
			if lastError == "" {
				lastError = strings.TrimSpace(event.Message)
			}
			if lastError == "" {
				lastError = "Codex reported an error"
			}
			if onEvent != nil {
				onEvent(provider.Event{Kind: "error", Text: lastError})
			}
		}
		if event.Type == "turn.started" {
			turns++
			if onEvent != nil {
				onEvent(provider.Event{Kind: "turn", Turn: turns})
			}
		}
		if event.Type == "thread.started" {
			var values map[string]json.RawMessage
			if !in.Ephemeral && json.Unmarshal(scanner.Bytes(), &values) == nil && len(values["thread_id"]) > 0 {
				var id string
				if json.Unmarshal(values["thread_id"], &id) == nil {
					cursor, _ = json.Marshal(id)
					in.CheckpointCursor(cursor)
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
		if (strings.Contains(event.Type, "output_delta") || event.Type == "item.output") && !codexNonToolItem(event.Item.Type) {
			started = true
			id := event.Item.ID
			if id == "" {
				id = event.ItemID
			}
			kind := event.Item.Type
			if kind == "" && strings.Contains(event.Type, "command_execution") {
				kind = "command_execution"
			}
			name := event.Item.Name
			if name == "" {
				name = event.Item.Tool
			}
			tool := codexToolName(kind, name)
			if !startedTools[id] {
				startedTools[id] = true
				if onEvent != nil {
					onEvent(provider.Event{Kind: "tool", Tool: tool})
				}
			}
			if event.Delta != "" && onEvent != nil {
				onEvent(provider.Event{Kind: "tool_output", Tool: tool, Text: event.Delta})
			}
			continue
		}
		if strings.Contains(event.Type, "reasoning") && strings.Contains(event.Type, "delta") && event.Delta != "" {
			id := event.Item.ID
			if id == "" {
				id = event.ItemID
			}
			reasoningText[id] += event.Delta
			if onEvent != nil {
				onEvent(provider.Event{Kind: "thinking", Text: event.Delta})
			}
			continue
		}
		if strings.Contains(event.Type, "agent_message") && strings.Contains(event.Type, "delta") && event.Delta != "" {
			started = true
			id := event.Item.ID
			if id == "" {
				id = event.ItemID
			}
			delta := event.Delta
			agentText[id] += delta
			streamedAnswer[id] += delta
			answer.WriteString(delta)
			if onEvent != nil {
				onEvent(provider.Event{Kind: "text", Text: delta})
			}
			continue
		}
		if event.Item.Type == "agent_message" {
			started = true
			text := event.Item.Text
			if text == "" {
				text = codexRawText(event.Item.Content)
			}
			if event.Type == "item.output" && event.Delta != "" {
				delta := event.Delta
				agentText[event.Item.ID] += delta
				streamedAnswer[event.Item.ID] += delta
				answer.WriteString(delta)
				if onEvent != nil && delta != "" {
					onEvent(provider.Event{Kind: "text", Text: delta})
				}
				continue
			}
			if event.Type == "item.updated" || event.Type == "item.completed" {
				if event.Type == "item.completed" {
					if streamed := streamedAnswer[event.Item.ID]; streamed != "" {
						if strings.HasPrefix(text, streamed) {
							answer.WriteString(strings.TrimPrefix(text, streamed))
						} else if text != streamed {
							answer.WriteString(text)
						}
					} else {
						answer.WriteString(text)
					}
					streamedAnswer[event.Item.ID] = text
				}
				if onEvent != nil {
					if delta := codexTextDelta(agentText, event.Item.ID, text); delta != "" {
						onEvent(provider.Event{Kind: "text", Text: delta})
					}
				}
			}
			continue
		}
		if event.Item.Type == "reasoning" {
			if event.Type == "item.updated" || event.Type == "item.completed" {
				if onEvent != nil {
					if delta := codexTextDelta(reasoningText, event.Item.ID, codexItemThinking(event.Item)); delta != "" {
						onEvent(provider.Event{Kind: "thinking", Text: delta})
					}
				}
			}
			continue
		}
		if !codexToolItem(event.Item.Type) {
			continue
		}
		started = true
		tool := codexItemToolName(event.Item)
		if !startedTools[event.Item.ID] {
			startedTools[event.Item.ID] = true
			if onEvent != nil {
				onEvent(provider.Event{Kind: "tool", Tool: tool, Input: codexItemInput(event.Item)})
			}
		}
		if input := codexItemInput(event.Item); input != "" && input != toolInputs[event.Item.ID] {
			toolInputs[event.Item.ID] = input
			if onEvent != nil {
				onEvent(provider.Event{Kind: "tool_input", Tool: tool, Input: input, Replace: true})
			}
		}
		if event.Type == "item.updated" || event.Type == "item.completed" {
			output := codexItemOutput(event.Item)
			previous := toolOutputs[event.Item.ID]
			if output != "" && output != previous {
				toolOutputs[event.Item.ID] = output
				if onEvent != nil {
					onEvent(provider.Event{Kind: "tool_output", Tool: tool, Text: output, Replace: true})
				}
			}
		}
		if event.Type == "item.completed" && !completedTools[event.Item.ID] {
			completedTools[event.Item.ID] = true
			if onEvent != nil {
				onEvent(provider.Event{Kind: "tool_done", Tool: tool, Failed: codexItemFailed(event.Item)})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		_ = provider.KillCommand(cmd)
		_ = cmd.Wait()
		return provider.TurnResult{}, err
	}
	if err := cmd.Wait(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if previousCursor != "" && !started && cursorUnavailable(message) {
			if in.RequireResume {
				return provider.TurnResult{}, fmt.Errorf("resume Codex session after restart: %s", message)
			}
			fallback := in
			fallback.Cursor = nil
			return p.Turn(ctx, fallback, onEvent)
		}
		if lastError != "" {
			message = strings.TrimSpace(lastError + "; " + message)
		}
		if onEvent != nil && message != "" {
			onEvent(provider.Event{Kind: "error", Text: message})
		}
		if classified := classifyCodexError(message, "", !started); classified != nil {
			return provider.TurnResult{}, classified
		}
		return provider.TurnResult{}, fmt.Errorf("codex failed: %w: %s", err, message)
	}
	if strings.TrimSpace(answer.String()) == "" {
		if onEvent != nil && lastError != "" {
			onEvent(provider.Event{Kind: "error", Text: lastError})
		}
		if lastError != "" {
			if classified := classifyCodexError(lastError, "", !started); classified != nil {
				return provider.TurnResult{}, classified
			}
			return provider.TurnResult{}, fmt.Errorf("codex failed: %s", lastError)
		}
		return provider.TurnResult{}, errors.New("codex returned no assistant text")
	}
	if in.Ephemeral {
		cursor = nil
	}
	return provider.TurnResult{Text: answer.String(), Cursor: cursor, Usage: usage}, nil
}

func codexToolName(kind, name string) string {
	if name != "" {
		return name
	}
	if kind == "command_execution" {
		return "shell"
	}
	if kind == "file_change" {
		return "file change"
	}
	if kind == "" {
		return "tool"
	}
	return strings.ReplaceAll(kind, "_", " ")
}

func codexItemToolName(item codexItem) string {
	name := item.Name
	if name == "" {
		name = item.Tool
	}
	return codexToolName(item.Type, name)
}

func codexItemInput(item codexItem) string {
	if item.Command != "" {
		return item.Command
	}
	for _, raw := range []json.RawMessage{item.Arguments, item.Args, item.Input} {
		if input := codexRawJSON(raw); input != "" {
			return input
		}
	}
	return ""
}

func isReservedCodexEnvKey(key string) bool {
	if key == "PATH" || key == "HOME" || key == "USER" || key == "SHELL" || key == "TMPDIR" || key == "LANG" {
		return true
	}
	return strings.HasPrefix(key, "CODEX_") || strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "TGBOT_")
}

func appendMCPConfig(arguments, env []string, servers []provider.MCPServer) ([]string, []string) {
	existingEnv := make(map[string]string, len(env))
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok {
			existingEnv[key] = value
		}
	}
	mcpValues := make(map[string]string)
	mcpConflicts := make(map[string]bool)
	for _, server := range servers {
		for key, value := range server.Env {
			if prev, exists := mcpValues[key]; exists && prev != value {
				mcpConflicts[key] = true
			} else {
				mcpValues[key] = value
			}
		}
	}
	addedEnv := make(map[string]bool)
	for _, server := range servers {
		prefix := "mcp_servers." + server.Name + "."
		if server.Transport == "http" || server.Transport == "sse" {
			arguments = append(arguments, "--config", prefix+"url="+strconv.Quote(server.URL))
			headerKeys := make([]string, 0, len(server.Headers))
			for key := range server.Headers {
				headerKeys = append(headerKeys, key)
			}
			sort.Strings(headerKeys)
			for _, key := range headerKeys {
				arguments = append(arguments, "--config", prefix+"http_headers."+key+"="+strconv.Quote(server.Headers[key]))
			}
			continue
		}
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
		var envVars []string
		for _, key := range environment {
			value := server.Env[key]
			existing, hasExisting := existingEnv[key]
			canForward := !mcpConflicts[key] && (hasExisting && existing == value || (!hasExisting && !isReservedCodexEnvKey(key)))
			if canForward {
				if !hasExisting && !addedEnv[key] {
					env = append(env, key+"="+value)
					addedEnv[key] = true
				}
				envVars = append(envVars, strconv.Quote(key))
			} else {
				arguments = append(arguments, "--config", prefix+"env."+key+"="+strconv.Quote(value))
			}
		}
		if len(envVars) > 0 {
			arguments = append(arguments, "--config", prefix+"env_vars=["+strings.Join(envVars, ",")+"]")
		}
	}
	return arguments, env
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

func codexToolItem(kind string) bool {
	switch kind {
	case "", "agent_message", "reasoning", "user_message", "system_message":
		return false
	default:
		return true
	}
}

func codexNonToolItem(kind string) bool {
	switch kind {
	case "agent_message", "reasoning", "user_message", "system_message":
		return true
	default:
		return false
	}
}

func codexTextDelta(seen map[string]string, id, current string) string {
	previous := seen[id]
	seen[id] = current
	if previous == "" {
		return current
	}
	if strings.HasPrefix(current, previous) {
		return strings.TrimPrefix(current, previous)
	}
	return current
}

func codexItemOutput(item codexItem) string {
	if item.Text != "" {
		return item.Text
	}
	for _, raw := range []json.RawMessage{item.AggregatedOutput, item.Output, item.Result, item.Content} {
		if output := codexRawText(raw); output != "" {
			return output
		}
	}
	return ""
}

func codexItemThinking(item codexItem) string {
	if item.Text != "" {
		return item.Text
	}
	return codexRawText(item.Summary)
}

func codexRawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return codexValueText(value)
}

func codexRawJSON(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return string(raw)
	}
	if text, ok := value.(string); ok {
		return text
	}
	return string(raw)
}

func codexValueText(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case []any:
		var parts []string
		for _, item := range value {
			if text := codexValueText(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		for _, key := range []string{"output", "text", "content", "result", "aggregated_output", "summary"} {
			if item, ok := value[key]; ok {
				if text := codexValueText(item); text != "" {
					return text
				}
			}
		}
	}
	return ""
}

func codexItemFailed(item codexItem) bool {
	if strings.EqualFold(item.Status, "failed") || strings.EqualFold(item.Status, "error") {
		return true
	}
	return item.ExitCode != nil && *item.ExitCode != 0
}
