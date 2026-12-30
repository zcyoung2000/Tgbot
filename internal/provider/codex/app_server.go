package codex

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"strings"
	"sync"
	"time"

	"tgbot/internal/provider"
)

var errAppServerUnsupported = errors.New("Codex app-server is unsupported")

var errAppServerClosed = errors.New("Codex app-server closed")

type rpcReply struct {
	result json.RawMessage
	err    error
}

type notification struct {
	turn  *activeAppTurn
	frame map[string]json.RawMessage
}

type appServer struct {
	ctx            context.Context
	cancel         context.CancelFunc
	done           chan struct{}
	waitErr        error
	cmd            *exec.Cmd
	stderr         appStderr
	socketDir      string
	fingerprint    [sha256.Size]byte
	threadID       string
	closed         bool
	attached       *activeAppTurn
	stdin          io.WriteCloser
	mu             sync.Mutex
	writeMu        sync.Mutex
	pending        map[uint64]chan rpcReply
	next           uint64
	sawRPCResponse bool
	notifications  chan notification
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
		if raw := frame["id"]; len(raw) > 0 && len(frame["method"]) == 0 {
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
						reply.err = errors.New(string(failure))
					}
					waiter <- reply
				}
				continue
			}
		}
		s.mu.Lock()
		turn := s.attached
		s.mu.Unlock()
		if turn == nil {
			continue
		}
		select {
		case s.notifications <- notification{turn, frame}:
		case <-turn.detached:
		case <-ctx.Done():
			s.failPending(context.Canceled)
			return
		}
	}
	s.failPending(errAppServerClosed)
}

func (s *appServer) failPending(reason error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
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
	if err != nil {
		s.cancel()
		return fmt.Errorf("%w: %w", errAppServerClosed, err)
	}
	return err
}

func (s *appServer) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errAppServerClosed
	}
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
		if reply.err != nil {
			return nil, reply.err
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
	detached chan struct{}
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

func (s *appServer) stderrSuffix() string {
	message := strings.TrimSpace(s.stderr.String())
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

func threadParams(in provider.TurnInput) map[string]any {
	params := map[string]any{"cwd": in.CWD, "approvalPolicy": "never", "sandbox": "danger-full-access", "developerInstructions": in.System}
	if in.Model != "" {
		params["model"] = in.Model
	}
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
		params["config"] = map[string]any{"mcp_servers": servers}
	}
	return params
}

func (server *appServer) initialize(ctx context.Context) error {
	_, err := server.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "tgbot", "title": "Tgbot", "version": "0.2.7"}, "capabilities": map[string]bool{"experimentalApi": true}})
	if err != nil {
		server.stop()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		stderrText := strings.TrimSpace(server.stderr.String())
		if !server.sawValidRPCResponse() && (strings.Contains(err.Error(), "Codex app-server closed") || strings.Contains(err.Error(), "write |") || looksLikeUnsupportedSubcommand(stderrText)) {
			return fmt.Errorf("initialize Codex app-server%s: %w: %w", server.stderrSuffix(), errAppServerUnsupported, err)
		}
		return fmt.Errorf("initialize Codex app-server%s: %w", server.stderrSuffix(), err)
	}
	if err := server.writeFrame([]byte(`{"jsonrpc":"2.0","method":"initialized","params":{}}` + "\n")); err != nil {
		server.stop()
		return fmt.Errorf("confirm Codex app-server initialization%s: %w", server.stderrSuffix(), err)
	}

	return nil
}

func (p *Provider) appServerTurn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.cancelTurn = cancel
	server := p.takeWarm()
	p.mu.Unlock()
	var keep bool
	defer func() {
		p.mu.Lock()
		p.activeTurn = nil
		p.cancelTurn = nil
		if keep && ctx.Err() == nil {
			idle := p.idleTimeout
			if idle <= 0 {
				idle = warmIdle
			}
			p.keepWarm(server, idle)
			server = nil
		}
		p.mu.Unlock()
		cancel()
		if server != nil {
			server.stop()
		}
	}()
	launch := launchFor(in)
	var previous string
	if !in.Ephemeral && len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &previous)
	}
	if server != nil {
		if previous == server.threadID && server.fingerprint == launch.fingerprint && server.ctx.Err() == nil && server.bindSockets(launch.sockets) == nil {
			server.stderr.reset()
			stopCancel := context.AfterFunc(ctx, server.cancel)
			result, err := p.runAppTurn(ctx, server, in, onEvent)
			stopCancel()
			if !errors.Is(err, errAppServerClosed) || ctx.Err() != nil {
				keep = err == nil && server.unbindSockets(launch.sockets)
				return result, err
			}
		}
		server.stop()
	}
	if err := ctx.Err(); err != nil {
		return provider.TurnResult{}, err
	}
	var err error
	server, err = launch.start(in.CWD)
	if err != nil {
		return provider.TurnResult{}, err
	}
	stopCancel := context.AfterFunc(ctx, server.cancel)
	defer stopCancel()
	if err := server.initialize(ctx); err != nil {
		return provider.TurnResult{}, err
	}
	params := launch.params
	var threadID string
	var resumeErrClassified *provider.ProviderError
	if previous != "" {
		resumeParams := maps.Clone(params)
		delete(resumeParams, "approvalPolicy")
		delete(resumeParams, "sandbox")
		resumeParams["threadId"] = previous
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
		server.stop()
		if resumeErrClassified != nil {
			return provider.TurnResult{}, resumeErrClassified
		}
		return provider.TurnResult{}, fmt.Errorf("resume Codex app-server thread after restart failed%s", server.stderrSuffix())
	}
	if threadID == "" {
		if !in.Ephemeral && in.History != "" {
			in.Prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + in.Prompt
		}
		result, startErr := server.call(ctx, "thread/start", params)
		if startErr != nil {
			server.stop()
			errMsg, errInfo := extractCodexTurnError(json.RawMessage(startErr.Error()))
			if classified := classifyCodexError(errMsg+server.stderrSuffix(), errInfo, true); classified != nil {
				return provider.TurnResult{}, classified
			}
			return provider.TurnResult{}, fmt.Errorf("start Codex thread%s: %w", server.stderrSuffix(), startErr)
		}
		var response struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := json.Unmarshal(result, &response); err != nil || response.Thread.ID == "" {
			server.stop()
			return provider.TurnResult{}, fmt.Errorf("Codex app-server returned no thread id%s", server.stderrSuffix())
		}
		threadID = response.Thread.ID
	}
	server.threadID = threadID
	result, err := p.runAppTurn(ctx, server, in, onEvent)
	keep = err == nil && !in.Ephemeral && server.unbindSockets(launch.sockets)
	return result, err
}

func (p *Provider) runAppTurn(ctx context.Context, server *appServer, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	threadID := server.threadID
	var cursor json.RawMessage
	if !in.Ephemeral {
		cursor, _ = json.Marshal(threadID)
		in.CheckpointCursor(cursor)
	}
	active := &activeAppTurn{server: server, threadID: threadID, detached: make(chan struct{})}
	server.mu.Lock()
	server.attached = active
	server.mu.Unlock()
	defer func() {
		server.mu.Lock()
		server.attached = nil
		close(active.detached)
		server.mu.Unlock()
	}()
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
		if ctx.Err() != nil {
			return provider.TurnResult{}, ctx.Err()
		}
		if errors.Is(err, errAppServerClosed) {
			return provider.TurnResult{}, fmt.Errorf("%w: %w", errAppServerClosed, err)
		}
		server.stop()
		errMsg, errInfo := extractCodexTurnError(json.RawMessage(err.Error()))
		if classified := classifyCodexError(errMsg+server.stderrSuffix(), errInfo, true); classified != nil {
			return provider.TurnResult{}, classified
		}
		return provider.TurnResult{}, fmt.Errorf("start Codex turn%s: %w", server.stderrSuffix(), err)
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
			server.stop()
			return provider.TurnResult{Text: answer.String(), Cursor: cursor}, ctx.Err()
		case event, ok := <-server.notifications:
			if !ok {
				server.stop()
				waitErr := server.waitErr
				if ctx.Err() != nil {
					return provider.TurnResult{Text: answer.String(), Cursor: cursor}, ctx.Err()
				}
				if waitErr != nil {
					return provider.TurnResult{}, fmt.Errorf("Codex app-server exited unexpectedly: %w%s", waitErr, server.stderrSuffix())
				}
				return provider.TurnResult{}, fmt.Errorf("Codex app-server closed before completing the turn%s", server.stderrSuffix())
			}
			if event.turn != active {
				continue
			}
			frame := event.frame
			var method string
			_ = json.Unmarshal(frame["method"], &method)
			params := map[string]json.RawMessage{}
			_ = json.Unmarshal(frame["params"], &params)
			var eventThread, eventTurn string
			_ = json.Unmarshal(params["threadId"], &eventThread)
			_ = json.Unmarshal(params["turnId"], &eventTurn)
			if raw := params["turn"]; len(raw) > 0 {
				var turn struct{ ID string }
				_ = json.Unmarshal(raw, &turn)
				eventTurn = turn.ID
			}
			if (eventThread != "" && eventThread != threadID) || (eventTurn != "" && active.turnID != "" && eventTurn != active.turnID) {
				continue
			}
			switch method {
			case "turn/started":
				if eventTurn != "" {
					active.mu.Lock()
					active.turnID = eventTurn
					active.mu.Unlock()
				}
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
					server.stop()
					errMsg, errInfo := extractCodexTurnError(turn.Error)
					preActivity := answer.Len() == 0 && len(startedTools) == 0
					if classified := classifyCodexError(errMsg+server.stderrSuffix(), errInfo, preActivity); classified != nil {
						return provider.TurnResult{}, classified
					}
					return provider.TurnResult{}, fmt.Errorf("Codex turn failed with status %q: %s%s", turn.Status, turn.Error, server.stderrSuffix())
				}
				usage := (*provider.Usage)(nil)
				if len(turn.Usage) > 0 {
					usage = &provider.Usage{InputTokens: int64(turn.Usage["input_tokens"]), CachedInputTokens: int64(turn.Usage["cached_input_tokens"]), OutputTokens: int64(turn.Usage["output_tokens"]), ReasoningTokens: int64(turn.Usage["reasoning_output_tokens"])}
				}
				return provider.TurnResult{Text: answer.String(), Cursor: cursor, Usage: usage}, ctx.Err()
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
