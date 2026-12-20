package pi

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

	"tgbot/internal/provider"
)

type Provider struct {
	mu          sync.Mutex
	current     *exec.Cmd
	sessionFile string
}

func New(dataDir string) *Provider {
	return &Provider{sessionFile: filepath.Join(dataDir, "sessions", "pi.jsonl")}
}
func (*Provider) Name() string { return "pi" }

func (p *Provider) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == nil || p.current.Process == nil {
		return nil
	}
	return p.current.Process.Kill()
}

func (p *Provider) Turn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	if err := os.MkdirAll(filepath.Dir(p.sessionFile), 0o700); err != nil {
		return provider.TurnResult{}, err
	}
	_, statErr := os.Stat(p.sessionFile)
	if statErr != nil && !os.IsNotExist(statErr) {
		return provider.TurnResult{}, statErr
	}
	freshSession := os.IsNotExist(statErr)
	args := []string{"--mode", "rpc", "--session", p.sessionFile, "--no-extensions"}
	if in.AgentDir != "" {
		args = append(args, "--agent-dir", in.AgentDir)
	}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.System != "" {
		args = append(args, "--append-system-prompt", in.System)
	}
	cmd := exec.CommandContext(ctx, "pi", args...)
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
		return provider.TurnResult{}, fmt.Errorf("start Pi RPC: %w", err)
	}
	prompt := in.Prompt
	if in.History != "" && freshSession {
		prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + prompt
	}
	request, err := json.Marshal(map[string]any{"id": "turn-1", "type": "prompt", "message": prompt})
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return provider.TurnResult{}, err
	}
	if _, err = stdin.Write(append(request, '\n')); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return provider.TurnResult{}, fmt.Errorf("send Pi prompt: %w", err)
	}
	var answer strings.Builder
	accepted := false
	settled := false
	handled := false
	var usage *provider.Usage
	aborted := false
	turns := 0
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32*1024), 8*1024*1024)
	for scanner.Scan() {
		var frame map[string]any
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			continue
		}
		kind, _ := frame["type"].(string)
		if kind == "response" && frame["id"] == "turn-1" {
			if success, _ := frame["success"].(bool); !success {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return provider.TurnResult{}, fmt.Errorf("Pi rejected prompt: %v", frame["error"])
			}
			accepted = true
			if data, ok := frame["data"].(map[string]any); ok {
				if disposition, _ := data["disposition"].(string); disposition == "handled" {
					handled = true
					_ = stdin.Close()
				}
			}
			continue
		}
		if kind == "message_update" {
			update, _ := frame["assistantMessageEvent"].(map[string]any)
			if update == nil {
				continue
			}
			if typ, _ := update["type"].(string); typ == "text_delta" {
				delta, _ := update["delta"].(string)
				answer.WriteString(delta)
				if onEvent != nil && delta != "" {
					onEvent(provider.Event{Kind: "text", Text: delta})
				}
			}
		}
		if kind == "message_end" {
			message, _ := frame["message"].(map[string]any)
			if role, _ := message["role"].(string); role == "assistant" {
				turns++
				if onEvent != nil {
					onEvent(provider.Event{Kind: "turn", Turn: turns})
				}
				usage = addMessageUsage(usage, message)
			}
		}
		if kind == "tool_execution_start" && onEvent != nil {
			tool, _ := frame["toolName"].(string)
			onEvent(provider.Event{Kind: "tool", Tool: tool})
		}
		if kind == "agent_settled" {
			settled = true
			aborted, _ = frame["aborted"].(bool)
			break
		}
	}
	if err := scanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return provider.TurnResult{}, err
	}
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return provider.TurnResult{}, ctx.Err()
	}
	if aborted {
		return provider.TurnResult{}, errors.New("Pi agent aborted the turn")
	}
	if !accepted {
		return provider.TurnResult{}, fmt.Errorf("Pi exited before accepting prompt: %s", strings.TrimSpace(stderr.String()))
	}
	if !settled && !handled {
		return provider.TurnResult{}, fmt.Errorf("Pi exited before settling: %s (%w)", strings.TrimSpace(stderr.String()), errors.New("incomplete RPC turn"))
	}
	if waitErr != nil {
		return provider.TurnResult{}, fmt.Errorf("Pi exited: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	if strings.TrimSpace(answer.String()) == "" {
		return provider.TurnResult{}, errors.New("Pi returned no assistant text")
	}
	cursor, _ := json.Marshal(p.sessionFile)
	return provider.TurnResult{Text: answer.String(), Cursor: cursor, Usage: usage}, nil
}

func addMessageUsage(current *provider.Usage, message map[string]any) *provider.Usage {
	values, ok := message["usage"].(map[string]any)
	if !ok {
		return current
	}
	if current == nil {
		current = &provider.Usage{}
	}
	current.InputTokens += piUsageValue(values, "input")
	current.OutputTokens += piUsageValue(values, "output")
	current.CachedInputTokens += piUsageValue(values, "cacheRead")
	current.CacheWriteTokens += piUsageValue(values, "cacheWrite")
	cost, _ := values["cost"].(map[string]any)
	current.Cost += piUsageFloat(cost, "total")
	if current.Cost > 0 {
		current.Currency = "USD"
	}
	return current
}

func piUsageValue(values map[string]any, key string) int64 {
	value, ok := values[key].(float64)
	if !ok {
		return 0
	}
	return int64(value)
}

func piUsageFloat(values map[string]any, key string) float64 {
	value, ok := values[key].(float64)
	if !ok {
		return 0
	}
	return value
}
