package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"tgbot/internal/provider"
)

type rpcReply struct {
	result json.RawMessage
	err    string
}

type appServer struct {
	stdin         io.WriteCloser
	mu            sync.Mutex
	writeMu       sync.Mutex
	pending       map[uint64]chan rpcReply
	next          uint64
	notifications chan map[string]json.RawMessage
}

func (s *appServer) read(stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32*1024), 8*1024*1024)
	for scanner.Scan() {
		var frame map[string]json.RawMessage
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			continue
		}
		if raw := frame["id"]; len(raw) > 0 {
			var id uint64
			if json.Unmarshal(raw, &id) == nil {
				s.mu.Lock()
				waiter := s.pending[id]
				delete(s.pending, id)
				s.mu.Unlock()
				if waiter != nil {
					reply := rpcReply{result: frame["result"]}
					if failure := frame["error"]; len(failure) > 0 {
						reply.err = string(failure)
					}
					waiter <- reply
				}
				continue
			}
		}
		s.notifications <- frame
	}
	s.mu.Lock()
	for id, waiter := range s.pending {
		delete(s.pending, id)
		waiter <- rpcReply{err: "Codex app-server closed"}
	}
	s.mu.Unlock()
}

func (s *appServer) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.mu.Lock()
	s.next++
	id := s.next
	waiter := make(chan rpcReply, 1)
	s.pending[id] = waiter
	s.mu.Unlock()
	frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		s.remove(id)
		return nil, err
	}
	s.writeMu.Lock()
	_, err = s.stdin.Write(append(frame, '\n'))
	s.writeMu.Unlock()
	if err != nil {
		s.remove(id)
		return nil, err
	}
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	select {
	case reply := <-waiter:
		if reply.err != "" {
			return nil, errors.New(reply.err)
		}
		return reply.result, nil
	case <-ctx.Done():
		s.remove(id)
		return nil, ctx.Err()
	case <-timer.C:
		s.remove(id)
		return nil, errors.New("Codex app-server request timed out")
	}
}

func (s *appServer) remove(id uint64) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

type activeAppTurn struct {
	server   *appServer
	threadID string
	turnID   string
	mu       sync.RWMutex
	settled  bool
}

func (p *Provider) Steer(ctx context.Context, text string) provider.SteerOutcome {
	p.mu.Lock()
	active := p.activeTurn
	p.mu.Unlock()
	if active == nil {
		return provider.SteerRefused
	}
	active.mu.RLock()
	threadID, turnID, settled := active.threadID, active.turnID, active.settled
	active.mu.RUnlock()
	if settled || threadID == "" || turnID == "" {
		return provider.SteerRefused
	}
	_, err := active.server.call(ctx, "turn/steer", map[string]any{
		"threadId": threadID, "expectedTurnId": turnID,
		"input": []map[string]string{{"type": "text", "text": text}},
	})
	if err == nil {
		return provider.SteerAccepted
	}
	if strings.Contains(err.Error(), "timed out") || ctx.Err() != nil {
		return provider.SteerIndeterminate
	}
	return provider.SteerRefused
}

func (p *Provider) Turn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	result, err := p.appServerTurn(ctx, in, onEvent)
	if err != nil && (strings.Contains(err.Error(), "initialize Codex app-server: Codex app-server closed") || strings.Contains(err.Error(), "initialize Codex app-server: write |")) {
		return p.turnExecLegacy(ctx, in, onEvent)
	}
	return result, err
}

func (p *Provider) appServerTurn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	cmd := exec.CommandContext(ctx, "codex", "app-server", "--stdio")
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
		return provider.TurnResult{}, fmt.Errorf("start Codex app-server: %w", err)
	}
	server := &appServer{stdin: stdin, pending: make(map[uint64]chan rpcReply), notifications: make(chan map[string]json.RawMessage, 256)}
	go server.read(stdout)
	p.mu.Lock()
	p.current = cmd
	p.mu.Unlock()
	defer func() {
		_ = stdin.Close()
		p.mu.Lock()
		if p.current == cmd {
			p.current = nil
		}
		if p.activeTurn != nil && p.activeTurn.server == server {
			p.activeTurn = nil
		}
		p.mu.Unlock()
	}()

	initialized, err := server.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "tgbot", "title": "Tgbot", "version": "0.2.7"}, "capabilities": map[string]bool{"experimentalApi": true}})
	if err != nil {
		_ = provider.KillCommand(cmd)
		_ = cmd.Wait()
		return provider.TurnResult{}, fmt.Errorf("initialize Codex app-server: %w", err)
	}
	_ = initialized
	if _, err := stdin.Write([]byte(`{"jsonrpc":"2.0","method":"initialized","params":{}}` + "\n")); err != nil {
		_ = provider.KillCommand(cmd)
		_ = cmd.Wait()
		return provider.TurnResult{}, err
	}

	var threadID string
	var mcpConfig map[string]any
	if len(in.MCPServers) > 0 {
		servers := make(map[string]any, len(in.MCPServers))
		for _, item := range in.MCPServers {
			servers[item.Name] = map[string]any{"command": item.Command, "args": item.Args, "env": item.Env}
		}
		mcpConfig = map[string]any{"mcp_servers": servers}
	}
	var previous string
	if len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &previous)
	}
	if previous != "" {
		resumeParams := map[string]any{"threadId": previous, "cwd": in.CWD, "model": in.Model, "developerInstructions": in.System}
		if mcpConfig != nil {
			resumeParams["config"] = mcpConfig
		}
		result, resumeErr := server.call(ctx, "thread/resume", resumeParams)
		if resumeErr == nil {
			var response struct {
				Thread struct {
					ID string `json:"id"`
				} `json:"thread"`
			}
			_ = json.Unmarshal(result, &response)
			threadID = response.Thread.ID
		}
	}
	if threadID == "" && previous != "" && in.RequireResume {
		_ = provider.KillCommand(cmd)
		_ = cmd.Wait()
		return provider.TurnResult{}, errors.New("resume Codex app-server thread after restart failed")
	}
	if threadID == "" {
		params := map[string]any{"cwd": in.CWD, "approvalPolicy": "never", "sandbox": "danger-full-access", "developerInstructions": in.System}
		if in.Model != "" {
			params["model"] = in.Model
		}
		if in.History != "" {
			in.Prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + in.Prompt
		}
		if mcpConfig != nil {
			params["config"] = mcpConfig
		}
		result, startErr := server.call(ctx, "thread/start", params)
		if startErr != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return provider.TurnResult{}, fmt.Errorf("start Codex thread: %w", startErr)
		}
		var response struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := json.Unmarshal(result, &response); err != nil || response.Thread.ID == "" {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return provider.TurnResult{}, errors.New("Codex app-server returned no thread id")
		}
		threadID = response.Thread.ID
	}
	cursor, _ := json.Marshal(threadID)
	in.CheckpointCursor(cursor)
	active := &activeAppTurn{server: server, threadID: threadID}
	p.mu.Lock()
	p.activeTurn = active
	p.mu.Unlock()
	turnInput := []map[string]string{{"type": "text", "text": in.Prompt}}
	turnResult, err := server.call(ctx, "turn/start", map[string]any{"threadId": threadID, "input": turnInput})
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return provider.TurnResult{}, fmt.Errorf("start Codex turn: %w", err)
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(turnResult, &started)
	active.mu.Lock()
	active.turnID = started.Turn.ID
	active.mu.Unlock()
	if onEvent != nil {
		onEvent(provider.Event{Kind: "turn", Turn: 1})
	}
	var answer strings.Builder
	for {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return provider.TurnResult{Text: answer.String(), Cursor: cursor}, ctx.Err()
		case frame := <-server.notifications:
			var method string
			_ = json.Unmarshal(frame["method"], &method)
			params := map[string]json.RawMessage{}
			_ = json.Unmarshal(frame["params"], &params)
			if method == "turn/started" {
				var turn struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(params["turn"], &turn)
				active.mu.Lock()
				active.turnID = turn.ID
				active.mu.Unlock()
				continue
			}
			if method == "item/agentMessage/delta" || method == "item/agent_message/delta" {
				var delta string
				_ = json.Unmarshal(params["delta"], &delta)
				answer.WriteString(delta)
				if onEvent != nil && delta != "" {
					onEvent(provider.Event{Kind: "text", Text: delta})
				}
				continue
			}
			if method == "turn/completed" {
				active.mu.Lock()
				active.settled = true
				active.mu.Unlock()
				var turn struct {
					Error  json.RawMessage `json:"error"`
					Status string          `json:"status"`
					Items  []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"items"`
					Usage map[string]float64 `json:"usage"`
				}
				_ = json.Unmarshal(params["turn"], &turn)
				for _, item := range turn.Items {
					if item.Type == "agentMessage" || item.Type == "agent_message" {
						if item.Text != "" && answer.Len() == 0 {
							answer.WriteString(item.Text)
						}
					}
				}
				if (len(turn.Error) > 0 && string(turn.Error) != "null") || (turn.Status != "completed" && turn.Status != "") {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					return provider.TurnResult{}, fmt.Errorf("Codex turn failed with status %q: %s", turn.Status, turn.Error)
				}
				usage := (*provider.Usage)(nil)
				if len(turn.Usage) > 0 {
					usage = &provider.Usage{InputTokens: int64(turn.Usage["input_tokens"]), CachedInputTokens: int64(turn.Usage["cached_input_tokens"]), OutputTokens: int64(turn.Usage["output_tokens"]), ReasoningTokens: int64(turn.Usage["reasoning_output_tokens"])}
				}
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return provider.TurnResult{Text: answer.String(), Cursor: cursor, Usage: usage}, nil
			}
		}
	}
}
