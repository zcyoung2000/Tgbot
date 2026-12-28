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

var errAppServerUnsupported = errors.New("Codex app-server is unsupported")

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
	sawRPCResponse bool
	notifications  chan map[string]json.RawMessage
}

func (s *appServer) read(ctx context.Context, stdout io.Reader) {
	defer close(s.notifications)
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
				s.sawRPCResponse = true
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
		select {
		case s.notifications <- frame:
		case <-ctx.Done():
			s.failPending("Codex app-server cancelled")
			return
		}
	}
	s.failPending("Codex app-server closed")
}

func (s *appServer) failPending(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, waiter := range s.pending {
		delete(s.pending, id)
		waiter <- rpcReply{err: reason}
	}
}

func (s *appServer) sawValidRPCResponse() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sawRPCResponse
}

func (s *appServer) writeFrame(data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.stdin.Write(data)
	return err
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
	if err := s.writeFrame(append(frame, '\n')); err != nil {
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
	if errors.Is(err, errAppServerUnsupported) {
		return p.turnExecLegacy(ctx, in, onEvent)
	}
	return result, err
}

func formatStderrSuffix(stderr *strings.Builder) string {
	message := strings.TrimSpace(stderr.String())
	if message == "" {
		return ""
	}
	return ": " + message
}

func looksLikeUnsupportedSubcommand(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "unknown") ||
		strings.Contains(lower, "unrecognized") ||
		strings.Contains(lower, "unexpected argument") ||
		strings.Contains(lower, "invalid subcommand")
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
	readCtx, readCancel := context.WithCancel(ctx)
	server := &appServer{stdin: stdin, pending: make(map[uint64]chan rpcReply), notifications: make(chan map[string]json.RawMessage, 256)}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		server.read(readCtx, stdout)
	}()
	p.mu.Lock()
	p.current = cmd
	p.mu.Unlock()
	stopProcess := func() {
		_ = stdin.Close()
		readCancel()
		_ = provider.KillCommand(cmd)
		<-readDone
		_ = cmd.Wait()
	}
	defer func() {
		_ = stdin.Close()
		readCancel()
		p.mu.Lock()
		if p.current == cmd {
			p.current = nil
		}
		if p.activeTurn != nil && p.activeTurn.server == server {
			p.activeTurn = nil
		}
		p.mu.Unlock()
	}()

	_, err = server.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "tgbot", "title": "Tgbot", "version": "0.2.7"}, "capabilities": map[string]bool{"experimentalApi": true}})
	if err != nil {
		stopProcess()
		stderrText := strings.TrimSpace(stderr.String())
		if !server.sawValidRPCResponse() && (strings.Contains(err.Error(), "Codex app-server closed") || strings.Contains(err.Error(), "write |") || looksLikeUnsupportedSubcommand(stderrText)) {
			return provider.TurnResult{}, fmt.Errorf("initialize Codex app-server%s: %w: %w", formatStderrSuffix(&stderr), errAppServerUnsupported, err)
		}
		return provider.TurnResult{}, fmt.Errorf("initialize Codex app-server%s: %w", formatStderrSuffix(&stderr), err)
	}
	if err := server.writeFrame([]byte(`{"jsonrpc":"2.0","method":"initialized","params":{}}` + "\n")); err != nil {
		stopProcess()
		return provider.TurnResult{}, fmt.Errorf("confirm Codex app-server initialization%s: %w", formatStderrSuffix(&stderr), err)
	}

	var threadID string
	var mcpConfig map[string]any
	if len(in.MCPServers) > 0 {
		servers := make(map[string]any, len(in.MCPServers))
		for _, item := range in.MCPServers {
			if item.Transport == "http" || item.Transport == "sse" {
				entry := map[string]any{"url": item.URL}
				if len(item.Headers) > 0 {
					entry["http_headers"] = item.Headers
				}
				servers[item.Name] = entry
				continue
			}
			servers[item.Name] = map[string]any{"command": item.Command, "args": item.Args, "env": item.Env}
		}
		mcpConfig = map[string]any{"mcp_servers": servers}
	}
	var previous string
	if !in.Ephemeral && len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &previous)
	}
	var resumeErrClassified *provider.ProviderError
	if previous != "" {
		resumeParams := map[string]any{"threadId": previous, "cwd": in.CWD, "developerInstructions": in.System}
		if in.Model != "" {
			resumeParams["model"] = in.Model
		}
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
		} else {
			errMsg, errInfo := extractCodexTurnError(json.RawMessage(resumeErr.Error()))
			resumeErrClassified = classifyCodexError(errMsg, errInfo, true)
			if resumeErrClassified != nil && resumeErrClassified.Kind == provider.ErrorThreadBusy && !in.RequireResume && onEvent != nil {
				onEvent(provider.Event{Kind: "status", Text: "Codex thread busy; starting a fresh session"})
			}
		}
	}
	if threadID == "" && previous != "" && in.RequireResume {
		stopProcess()
		if resumeErrClassified != nil {
			return provider.TurnResult{}, resumeErrClassified
		}
		return provider.TurnResult{}, fmt.Errorf("resume Codex app-server thread after restart failed%s", formatStderrSuffix(&stderr))
	}
	if threadID == "" {
		params := map[string]any{"cwd": in.CWD, "approvalPolicy": "never", "sandbox": "danger-full-access", "developerInstructions": in.System}
		if in.Model != "" {
			params["model"] = in.Model
		}
		if !in.Ephemeral && in.History != "" {
			in.Prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + in.Prompt
		}
		if mcpConfig != nil {
			params["config"] = mcpConfig
		}
		result, startErr := server.call(ctx, "thread/start", params)
		if startErr != nil {
			stopProcess()
			errMsg, errInfo := extractCodexTurnError(json.RawMessage(startErr.Error()))
			if classified := classifyCodexError(errMsg+formatStderrSuffix(&stderr), errInfo, true); classified != nil {
				return provider.TurnResult{}, classified
			}
			return provider.TurnResult{}, fmt.Errorf("start Codex thread%s: %w", formatStderrSuffix(&stderr), startErr)
		}
		var response struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := json.Unmarshal(result, &response); err != nil || response.Thread.ID == "" {
			stopProcess()
			return provider.TurnResult{}, fmt.Errorf("Codex app-server returned no thread id%s", formatStderrSuffix(&stderr))
		}
		threadID = response.Thread.ID
	}
	var cursor json.RawMessage
	if !in.Ephemeral {
		cursor, _ = json.Marshal(threadID)
		in.CheckpointCursor(cursor)
	}
	active := &activeAppTurn{server: server, threadID: threadID}
	p.mu.Lock()
	p.activeTurn = active
	p.mu.Unlock()
	turnInput := []map[string]string{{"type": "text", "text": in.Prompt}}
	for _, img := range in.Images {
		if img.Path != "" {
			turnInput = append(turnInput, map[string]string{"type": "localImage", "path": img.Path})
		}
	}
	turnResult, err := server.call(ctx, "turn/start", map[string]any{"threadId": threadID, "input": turnInput})
	if err != nil {
		stopProcess()
		errMsg, errInfo := extractCodexTurnError(json.RawMessage(err.Error()))
		if classified := classifyCodexError(errMsg+formatStderrSuffix(&stderr), errInfo, true); classified != nil {
			return provider.TurnResult{}, classified
		}
		return provider.TurnResult{}, fmt.Errorf("start Codex turn%s: %w", formatStderrSuffix(&stderr), err)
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
	startedTools := make(map[string]bool)
	completedTools := make(map[string]bool)
	toolNames := make(map[string]string)
	toolInputs := make(map[string]string)
	toolOutputs := make(map[string]string)
	emitTool := func(id, kind, name string, item codexItem, eventKind string) {
		if id == "" {
			id = item.ID
		}
		tool := toolNames[id]
		if tool == "" {
			if name == "" {
				name = item.Name
				if name == "" {
					name = item.Tool
				}
			}
			tool = codexToolName(kind, name)
			if id != "" {
				toolNames[id] = tool
			}
		}
		if id == "" || !startedTools[id] {
			if id != "" {
				startedTools[id] = true
			}
			if onEvent != nil {
				onEvent(provider.Event{Kind: "tool", Tool: tool, Input: codexItemInput(item)})
			}
		}
		if input := codexItemInput(item); input != "" && input != toolInputs[id] {
			toolInputs[id] = input
			if onEvent != nil {
				onEvent(provider.Event{Kind: "tool_input", Tool: tool, Input: input, Replace: true})
			}
		}
		if output := codexItemOutput(item); output != "" && output != toolOutputs[id] {
			toolOutputs[id] = output
			if onEvent != nil {
				onEvent(provider.Event{Kind: "tool_output", Tool: tool, Text: output, Replace: true})
			}
		}
		if eventKind == "item/completed" && (id == "" || !completedTools[id]) {
			if id != "" {
				completedTools[id] = true
			}
			if onEvent != nil {
				onEvent(provider.Event{Kind: "tool_done", Tool: tool, Failed: codexItemFailed(item)})
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			stopProcess()
			return provider.TurnResult{Text: answer.String(), Cursor: cursor}, ctx.Err()
		case frame, ok := <-server.notifications:
			if !ok {
				waitErr := cmd.Wait()
				if ctx.Err() != nil {
					return provider.TurnResult{Text: answer.String(), Cursor: cursor}, ctx.Err()
				}
				if waitErr != nil {
					return provider.TurnResult{}, fmt.Errorf("Codex app-server exited unexpectedly: %w%s", waitErr, formatStderrSuffix(&stderr))
				}
				return provider.TurnResult{}, fmt.Errorf("Codex app-server closed before completing the turn%s", formatStderrSuffix(&stderr))
			}
			var method string
			_ = json.Unmarshal(frame["method"], &method)
			params := map[string]json.RawMessage{}
			_ = json.Unmarshal(frame["params"], &params)
			switch method {
			case "turn/started":
				var turn struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(params["turn"], &turn)
				active.mu.Lock()
				active.turnID = turn.ID
				active.mu.Unlock()
			case "item/agentMessage/delta", "item/agent_message/delta":
				var delta string
				_ = json.Unmarshal(params["delta"], &delta)
				answer.WriteString(delta)
				if onEvent != nil && delta != "" {
					onEvent(provider.Event{Kind: "text", Text: delta})
				}
			case "item/commandExecution/outputDelta", "item/command_execution/output_delta":
				var itemID, delta string
				_ = json.Unmarshal(params["itemId"], &itemID)
				if itemID == "" {
					_ = json.Unmarshal(params["item_id"], &itemID)
				}
				_ = json.Unmarshal(params["delta"], &delta)
				tool := toolNames[itemID]
				if tool == "" {
					tool = codexToolName("command_execution", "")
				}
				if itemID != "" && !startedTools[itemID] {
					startedTools[itemID] = true
					toolNames[itemID] = tool
					if onEvent != nil {
						onEvent(provider.Event{Kind: "tool", Tool: tool})
					}
				}
				if delta != "" && onEvent != nil {
					onEvent(provider.Event{Kind: "tool_output", Tool: tool, Text: delta})
				}
			case "item/started", "item/updated", "item/completed":
				var item codexItem
				if json.Unmarshal(params["item"], &item) != nil {
					continue
				}
				normalized := normalizeAppServerItemType(item.Type)
				if normalized == "agent_message" {
					if method == "item/completed" && item.Text != "" && answer.Len() == 0 {
						answer.WriteString(item.Text)
						if onEvent != nil {
							onEvent(provider.Event{Kind: "text", Text: item.Text})
						}
					}
					continue
				}
				if !codexToolItem(normalized) {
					continue
				}
				emitTool(item.ID, normalized, item.Name, item, method)
			case "turn/completed":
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
					stopProcess()
					errMsg, errInfo := extractCodexTurnError(turn.Error)
					preActivity := answer.Len() == 0 && len(startedTools) == 0
					if classified := classifyCodexError(errMsg+formatStderrSuffix(&stderr), errInfo, preActivity); classified != nil {
						return provider.TurnResult{}, classified
					}
					return provider.TurnResult{}, fmt.Errorf("Codex turn failed with status %q: %s%s", turn.Status, turn.Error, formatStderrSuffix(&stderr))
				}
				usage := (*provider.Usage)(nil)
				if len(turn.Usage) > 0 {
					usage = &provider.Usage{InputTokens: int64(turn.Usage["input_tokens"]), CachedInputTokens: int64(turn.Usage["cached_input_tokens"]), OutputTokens: int64(turn.Usage["output_tokens"]), ReasoningTokens: int64(turn.Usage["reasoning_output_tokens"])}
				}
				stopProcess()
				return provider.TurnResult{Text: answer.String(), Cursor: cursor, Usage: usage}, nil
			}
		}
	}
}

func normalizeAppServerItemType(kind string) string {
	switch kind {
	case "agentMessage":
		return "agent_message"
	case "commandExecution":
		return "command_execution"
	case "fileChange":
		return "file_change"
	case "mcpToolCall":
		return "mcp_tool_call"
	case "userMessage":
		return "user_message"
	case "systemMessage":
		return "system_message"
	default:
		return kind
	}
}
