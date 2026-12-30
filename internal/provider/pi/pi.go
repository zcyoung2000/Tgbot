package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tgbot/internal/provider"
	"tgbot/internal/provider/warm"
)

type Provider struct {
	turnMu      sync.Mutex
	mu          sync.Mutex
	current     *exec.Cmd
	process     *rpcProcess
	active      *activeTurn
	cancelTurn  context.CancelFunc
	sessionFile string
	agentDir    string
	idleTimeout time.Duration
}

type activeTurn struct {
	mu             sync.Mutex
	writeMu        sync.Mutex
	stdin          io.WriteCloser
	promptID       string
	promptAccepted bool
	settled        bool
	sequence       uint64
	waiters        map[string]chan steerReply
}

type steerReply struct {
	success bool
	err     string
}

func New(dataDir string) *Provider {
	return &Provider{
		sessionFile: filepath.Join(dataDir, "sessions", "pi.jsonl"),
		agentDir:    filepath.Join(dataDir, "pi-agent"),
		idleTimeout: warm.Idle,
	}
}
func (*Provider) Name() string { return "pi" }

func (p *Provider) Steer(ctx context.Context, text string) provider.SteerOutcome {
	p.mu.Lock()
	active := p.active
	p.mu.Unlock()
	if active == nil {
		return provider.SteerRefused
	}
	active.mu.Lock()
	if !active.promptAccepted || active.settled {
		active.mu.Unlock()
		return provider.SteerRefused
	}
	active.sequence++
	id := fmt.Sprintf("steer-%d", active.sequence)
	reply := make(chan steerReply, 1)
	active.waiters[id] = reply
	active.mu.Unlock()

	frame, err := json.Marshal(map[string]any{"id": id, "type": "steer", "message": text})
	if err != nil {
		active.removeWaiter(id)
		return provider.SteerRefused
	}
	active.writeMu.Lock()
	_, err = active.stdin.Write(append(frame, '\n'))
	active.writeMu.Unlock()
	if err != nil {
		active.removeWaiter(id)
		return provider.SteerRefused
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case result := <-reply:
		if result.success {
			return provider.SteerAccepted
		}
		return provider.SteerRefused
	case <-timer.C:
		active.removeWaiter(id)
		return provider.SteerIndeterminate
	case <-ctx.Done():
		active.removeWaiter(id)
		return provider.SteerIndeterminate
	}
}

func (t *activeTurn) removeWaiter(id string) {
	t.mu.Lock()
	delete(t.waiters, id)
	t.mu.Unlock()
}

func (t *activeTurn) resolve(id string, reply steerReply) {
	t.mu.Lock()
	waiter := t.waiters[id]
	delete(t.waiters, id)
	t.mu.Unlock()
	if waiter != nil {
		waiter <- reply
	}
}

func (t *activeTurn) finish() {
	t.mu.Lock()
	t.settled = true
	waiters := t.waiters
	t.waiters = make(map[string]chan steerReply)
	t.mu.Unlock()
	for _, waiter := range waiters {
		waiter <- steerReply{err: "Pi turn ended before steer was acknowledged"}
	}
}

func (p *Provider) Stop() error {
	p.mu.Lock()
	cancel := p.cancelTurn
	process := p.process
	current := p.current
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	idle := warm.Shared.Take(p)
	if process != nil {
		process.Stop()
	} else if current != nil {
		_ = provider.KillCommand(current)
	}
	if idle != nil {
		idle.Stop()
	}
	return nil
}

func (p *Provider) Turn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	p.turnMu.Lock()
	defer p.turnMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.cancelTurn = cancel
	p.mu.Unlock()
	defer func() {
		cancel()
		p.mu.Lock()
		p.cancelTurn = nil
		p.mu.Unlock()
	}()

	cached, _ := warm.Shared.Take(p).(*rpcProcess)
	if in.Ephemeral || len(in.Cursor) == 0 {
		if cached != nil {
			cached.Stop()
			cached = nil
		}
	}
	freshSession := true
	if !in.Ephemeral {
		if err := os.MkdirAll(filepath.Dir(p.sessionFile), 0o700); err != nil {
			if cached != nil {
				cached.Stop()
			}
			return provider.TurnResult{}, err
		}
		if len(in.Cursor) == 0 {
			if err := os.Remove(p.sessionFile); err != nil && !os.IsNotExist(err) {
				if cached != nil {
					cached.Stop()
				}
				return provider.TurnResult{}, err
			}
		}
		_, statErr := os.Stat(p.sessionFile)
		if statErr != nil && !os.IsNotExist(statErr) {
			if cached != nil {
				cached.Stop()
			}
			return provider.TurnResult{}, statErr
		}
		freshSession = os.IsNotExist(statErr)
		if freshSession && in.RequireResume {
			if cached != nil {
				cached.Stop()
			}
			return provider.TurnResult{}, errors.New("Pi session file is unavailable after restart")
		}
	}
	var session string
	if len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &session)
	}
	sessionFile := ""
	if !in.Ephemeral {
		sessionFile = p.sessionFile
	}
	fingerprint := piFingerprint(in, sessionFile)
	if cached != nil {
		if !cached.Alive() || cached.fingerprint != fingerprint || cached.sessionFile != session {
			cached.Stop()
			cached = nil
		}
	}
	if cached != nil {
		result, err := p.runProcess(ctx, cached, in, freshSession, onEvent)
		if err == nil && ctx.Err() == nil && cached.Alive() {
			if p.keepWarm(ctx, cached) {
				return result, nil
			}
		}
		cached.Stop()
		if ctx.Err() != nil {
			return provider.TurnResult{}, ctx.Err()
		}
	}
	if ctx.Err() != nil {
		return provider.TurnResult{}, ctx.Err()
	}
	process, err := p.startProcess(in, fingerprint)
	if err != nil {
		return provider.TurnResult{}, fmt.Errorf("start Pi RPC: %w", err)
	}
	result, err := p.runProcess(ctx, process, in, freshSession, onEvent)
	if err != nil {
		process.Stop()
		return provider.TurnResult{}, err
	}
	if !in.Ephemeral && ctx.Err() == nil && process.Alive() && p.keepWarm(ctx, process) {
		return result, nil
	}
	process.Stop()
	return result, nil
}

func (p *Provider) keepWarm(ctx context.Context, process *rpcProcess) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil || !process.Alive() {
		return false
	}
	idle := p.idleTimeout
	if idle <= 0 {
		idle = warm.Idle
	}
	warm.Shared.PutFor(p, process, idle)
	return warm.Shared.Contains(process)
}

func (p *Provider) runProcess(ctx context.Context, process *rpcProcess, in provider.TurnInput, freshSession bool, onEvent provider.EventHandler) (provider.TurnResult, error) {
	active := &activeTurn{stdin: process.stdin, promptID: process.nextID("turn"), waiters: make(map[string]chan steerReply)}
	p.mu.Lock()
	p.current = process.cmd
	p.process = process
	p.active = active
	p.mu.Unlock()
	defer func() {
		active.finish()
		p.mu.Lock()
		if p.process == process {
			p.current = nil
			p.process = nil
			p.active = nil
		}
		p.mu.Unlock()
	}()
	stopCancel := context.AfterFunc(ctx, process.Stop)
	defer stopCancel()

	prompt := in.Prompt
	if in.History != "" && freshSession && !in.Ephemeral {
		prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + prompt
	}
	promptFrame := map[string]any{"id": active.promptID, "type": "prompt", "message": prompt}
	if imgs := readPiPromptImages(in.Images); len(imgs) > 0 {
		promptFrame["images"] = imgs
	}
	request, err := json.Marshal(promptFrame)
	if err != nil {
		return provider.TurnResult{}, err
	}
	active.writeMu.Lock()
	_, err = process.stdin.Write(append(request, '\n'))
	active.writeMu.Unlock()
	if err != nil {
		return provider.TurnResult{}, fmt.Errorf("send Pi prompt: %w", err)
	}
	var answer bytes.Buffer
	accepted := false
	settled := false
	handled := false
	var usage *provider.Usage
	aborted := false
	turns := 0
	toolNames := make(map[string]string)
	toolStarted := make(map[string]bool)
	toolDone := make(map[string]bool)
	toolInputs := make(map[string]string)
	toolIDsByContent := make(map[int]string)
	var currentMessage strings.Builder
	assistantMessageStart := 0
	assistantMessageOpen := false
	assistantUsageConsumed := false
	var thinking strings.Builder
	var lastError string
	reportError := func(message string) {
		message = strings.TrimSpace(message)
		if message == "" || message == lastError {
			return
		}
		lastError = message
		if onEvent != nil {
			onEvent(provider.Event{Kind: "error", Text: message})
		}
	}
	consumeAssistantMessage := func(message map[string]any) {
		if piFrameString(message, "role") != "assistant" {
			return
		}
		finalText := piMessageText(message)
		if finalText != "" {
			if assistantMessageOpen {
				if currentMessage.String() != finalText {
					answer.Truncate(assistantMessageStart)
					answer.WriteString(finalText)
				}
			} else if answer.Len() == 0 {
				answer.WriteString(finalText)
			}
			if currentMessage.Len() == 0 && onEvent != nil {
				onEvent(provider.Event{Kind: "text", Text: finalText})
			}
			currentMessage.Reset()
			currentMessage.WriteString(finalText)
		}
		assistantMessageOpen = false
		if !assistantUsageConsumed {
			if _, hasUsage := message["usage"].(map[string]any); hasUsage {
				usage = addMessageUsage(usage, message)
				assistantUsageConsumed = true
			}
		}
	}
	chunks := &piRPCChunks{}
	var readErr error
	for {
		line, lineErr := process.nextFrame(ctx)
		if lineErr != nil {
			if handled && errors.Is(lineErr, io.EOF) {
				break
			}
			readErr = lineErr
			break
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		frame := decodePiFrame(line, chunks)
		if frame == nil {
			continue
		}
		kind, _ := frame["type"].(string)
		if kind == "response" {
			id, _ := frame["id"].(string)
			if id != active.promptID {
				success, _ := frame["success"].(bool)
				message, _ := frame["error"].(string)
				active.resolve(id, steerReply{success: success, err: message})
				continue
			}
			if success, _ := frame["success"].(bool); !success {
				reportError(piResponseError(frame))
				return provider.TurnResult{}, fmt.Errorf("Pi rejected prompt: %s", lastError)
			}
			accepted = true
			if !in.Ephemeral {
				cursor, _ := json.Marshal(p.sessionFile)
				in.CheckpointCursor(cursor)
			}
			active.mu.Lock()
			active.promptAccepted = true
			active.mu.Unlock()
			if data, ok := frame["data"].(map[string]any); ok {
				if disposition, _ := data["disposition"].(string); disposition == "handled" {
					handled = true
					process.closeInput()
				}
			}
			continue
		}
		if kind == "agent_start" {
			if onEvent != nil {
				onEvent(provider.Event{Kind: "status", Text: "Agent started"})
			}
			continue
		}
		if kind == "turn_start" {
			turns++
			assistantUsageConsumed = false
			if onEvent != nil {
				onEvent(provider.Event{Kind: "turn", Turn: turns})
			}
			continue
		}
		if kind == "message_start" {
			message, _ := frame["message"].(map[string]any)
			if piFrameString(message, "role") == "assistant" {
				assistantMessageStart = answer.Len()
				currentMessage.Reset()
				assistantMessageOpen = true
				assistantUsageConsumed = false
				thinking.Reset()
			}
			continue
		}
		if kind == "message_update" {
			update, _ := frame["assistantMessageEvent"].(map[string]any)
			if update == nil {
				continue
			}
			typ, _ := update["type"].(string)
			delta := piFrameString(update, "delta")
			switch typ {
			case "thinking_delta":
				thinking.WriteString(delta)
				if delta != "" && onEvent != nil {
					onEvent(provider.Event{Kind: "thinking", Text: delta})
				}
			case "thinking_end":
				content := piFrameValueText(update, "content")
				if content != "" {
					if thinking.String() != content && onEvent != nil {
						onEvent(provider.Event{Kind: "thinking", Text: content, Replace: true})
					}
					thinking.Reset()
					thinking.WriteString(content)
				}
			case "text_delta":
				if !assistantMessageOpen {
					assistantMessageStart = answer.Len()
					currentMessage.Reset()
					assistantMessageOpen = true
				}
				currentMessage.WriteString(delta)
				answer.WriteString(delta)
				if delta != "" && onEvent != nil {
					onEvent(provider.Event{Kind: "text", Text: delta})
				}
			case "text_end":
				content := piFrameValueText(update, "content")
				if content != "" {
					if !assistantMessageOpen {
						assistantMessageStart = answer.Len()
						assistantMessageOpen = true
					}
					if currentMessage.String() != content {
						answer.Truncate(assistantMessageStart)
						answer.WriteString(content)
						if currentMessage.Len() == 0 && onEvent != nil {
							onEvent(provider.Event{Kind: "text", Text: content})
						}
						currentMessage.Reset()
						currentMessage.WriteString(content)
					}
				}
			case "toolcall_start":
				id := piFrameString(update, "id")
				tool := piFrameString(update, "toolName")
				if id != "" {
					toolNames[id] = tool
					toolIDsByContent[piFrameInt(update, "contentIndex")] = id
				}
				piEnsureToolStarted(id, tool, toolNames, toolStarted, onEvent)
			case "toolcall_delta":
				id := piFrameString(update, "id")
				if id == "" {
					id = toolIDsByContent[piFrameInt(update, "contentIndex")]
				}
				if delta != "" {
					tool := piToolName(update, toolNames, id)
					piEnsureToolStarted(id, tool, toolNames, toolStarted, onEvent)
					toolInputs[id] += delta
					if onEvent != nil {
						onEvent(provider.Event{Kind: "tool_input", Tool: tool, Input: delta})
					}
				}
			case "toolcall_end":
				id := piToolCallID(update, toolIDsByContent)
				tool := piToolName(update, toolNames, id)
				piEnsureToolStarted(id, tool, toolNames, toolStarted, onEvent)
				if input := piToolCallArguments(update); input != "" && onEvent != nil {
					toolInputs[id] = input
					onEvent(provider.Event{Kind: "tool_input", Tool: tool, Input: input, Replace: true})
				}
			case "error":
				reportError(piUpdateError(update))
			case "done":
				if reason := strings.ToLower(piFrameString(update, "reason")); reason == "error" || reason == "aborted" {
					reportError(piUpdateError(update))
				}
			}
			continue
		}
		if kind == "message_end" {
			message, _ := frame["message"].(map[string]any)
			consumeAssistantMessage(message)
			continue
		}
		if kind == "turn_end" {
			message, _ := frame["message"].(map[string]any)
			consumeAssistantMessage(message)
			if reason := strings.ToLower(piFrameString(message, "stopReason")); reason == "error" || reason == "aborted" {
				reportError(piMessageError(message))
			}
			if results, ok := frame["toolResults"].([]any); ok && len(results) > 0 && onEvent != nil {
				onEvent(provider.Event{Kind: "status", Text: fmt.Sprintf("Completed %d tool result%s", len(results), pluralSuffix(len(results)))})
			}
			continue
		}
		if kind == "tool_execution_start" || kind == "tool_call" {
			id := piFrameString(frame, "toolCallId")
			tool := piFrameString(frame, "toolName")
			input := piFrameJSONText(frame, "args")
			if input == "" {
				input = piFrameJSONText(frame, "arguments")
			}
			if tool == "" {
				tool = "tool"
			}
			piEnsureToolStarted(id, tool, toolNames, toolStarted, onEvent)
			if input != "" {
				toolInputs[id] = input
				if onEvent != nil {
					onEvent(provider.Event{Kind: "tool_input", Tool: tool, Input: input, Replace: true})
				}
			}
			continue
		}
		if kind == "tool_execution_update" {
			id := piFrameString(frame, "toolCallId")
			tool := piToolName(frame, toolNames, id)
			piEnsureToolStarted(id, tool, toolNames, toolStarted, onEvent)
			if output := piFrameValueText(frame, "partialResult"); output != "" && onEvent != nil {
				onEvent(provider.Event{Kind: "tool_output", Tool: tool, Text: output, Replace: true})
			}
			continue
		}
		if kind == "tool_execution_end" || kind == "tool_result" {
			id := piFrameString(frame, "toolCallId")
			tool := piToolName(frame, toolNames, id)
			piEnsureToolStarted(id, tool, toolNames, toolStarted, onEvent)
			if output := piToolCompletionText(frame); output != "" && onEvent != nil {
				onEvent(provider.Event{Kind: "tool_output", Tool: tool, Text: output, Replace: true})
			}
			if !toolDone[id] || id == "" {
				if onEvent != nil {
					onEvent(provider.Event{Kind: "tool_done", Tool: tool, Failed: piFrameBool(frame, "isError") || piFrameBool(frame, "is_error") || piToolResultFailed(frame)})
				}
				if id != "" {
					toolDone[id] = true
				}
			}
			continue
		}
		if kind == "bash_execution_update" {
			id := piFrameString(frame, "id")
			piEnsureToolStarted(id, "bash", toolNames, toolStarted, onEvent)
			if delta := piFrameString(frame, "delta"); delta != "" && onEvent != nil {
				onEvent(provider.Event{Kind: "tool_output", Tool: "bash", Text: delta})
			}
			continue
		}
		if kind == "agent_end" {
			if retry, _ := frame["willRetry"].(bool); retry && onEvent != nil {
				onEvent(provider.Event{Kind: "status", Text: "Pi is retrying the turn"})
			}
			continue
		}
		if kind == "agent_settled" {
			settled = true
			aborted, _ = frame["aborted"].(bool)
			if aborted {
				reportError("Pi agent aborted the turn")
			}
			break
		}
		if kind == "auto_retry_start" {
			attempt := piFrameInt(frame, "attempt")
			maximum := piFrameInt(frame, "maxAttempts")
			message := "Pi is retrying the turn"
			if attempt > 0 && maximum > 0 {
				message = fmt.Sprintf("Pi retrying · attempt %d/%d", attempt, maximum)
			}
			if onEvent != nil {
				onEvent(provider.Event{Kind: "status", Text: message})
			}
			continue
		}
		if kind == "auto_retry_end" {
			if success, _ := frame["success"].(bool); !success {
				reportError(piRetryError(frame))
			}
			continue
		}
		if kind == "compaction_start" {
			if onEvent != nil {
				onEvent(provider.Event{Kind: "status", Text: "Pi is compacting the conversation"})
			}
			continue
		}
		if kind == "compaction_end" {
			if errorMessage := piFrameString(frame, "errorMessage"); errorMessage != "" {
				reportError(errorMessage)
			} else if onEvent != nil {
				onEvent(provider.Event{Kind: "status", Text: "Conversation compaction completed"})
			}
			continue
		}
		if kind == "error" || kind == "extension_error" {
			reportError(piFrameError(frame))
			continue
		}
	}
	if readErr != nil {
		if ctx.Err() != nil {
			return provider.TurnResult{}, ctx.Err()
		}
		return provider.TurnResult{}, readErr
	}
	if ctx.Err() != nil {
		return provider.TurnResult{}, ctx.Err()
	}
	if aborted {
		return provider.TurnResult{}, errors.New("Pi agent aborted the turn")
	}
	if lastError != "" {
		return provider.TurnResult{}, fmt.Errorf("Pi turn failed: %s", lastError)
	}
	if !accepted {
		return provider.TurnResult{}, fmt.Errorf("Pi exited before accepting prompt: %s", strings.TrimSpace(process.stderr.String()))
	}
	if !settled && !handled {
		return provider.TurnResult{}, fmt.Errorf("Pi exited before settling: %s (%w)", strings.TrimSpace(process.stderr.String()), errors.New("incomplete RPC turn"))
	}
	if waitErr := process.exitError(); waitErr != nil {
		return provider.TurnResult{}, fmt.Errorf("Pi exited: %w: %s", waitErr, strings.TrimSpace(process.stderr.String()))
	}
	if strings.TrimSpace(answer.String()) == "" {
		return provider.TurnResult{}, errors.New("Pi returned no assistant text")
	}
	var cursor json.RawMessage
	if !in.Ephemeral {
		cursor, _ = json.Marshal(p.sessionFile)
	}
	return provider.TurnResult{Text: answer.String(), Cursor: cursor, Usage: usage}, nil
}

const (
	piMaxRPCFrameBytes = 64 * 1024 * 1024
	piMaxRPCPieceBytes = 256 * 1024
	piMaxRPCPieceCount = piMaxRPCFrameBytes / piMaxRPCPieceBytes
	piMaxImageBytes    = 10 * 1024 * 1024
)

type piRPCChunks struct {
	chunkID    string
	count      int
	byteLength int
	bytesRead  int
	parts      [][]byte
}

func (c *piRPCChunks) reset() {
	c.chunkID = ""
	c.count = 0
	c.byteLength = 0
	c.bytesRead = 0
	c.parts = nil
}

func (c *piRPCChunks) accept(frame map[string]any) map[string]any {
	chunkID, okID := frame["chunkId"].(string)
	data, okData := frame["data"].(string)
	indexF, okIdx := frame["index"].(float64)
	countF, okCount := frame["count"].(float64)
	byteLenF, okLen := frame["byteLength"].(float64)
	if !okID || chunkID == "" || !okData || data == "" || !okIdx || !okCount || !okLen {
		c.reset()
		return nil
	}
	index, count, byteLength := int(indexF), int(countF), int(byteLenF)
	maxB64 := ((piMaxRPCPieceBytes + 2) / 3) * 4
	if float64(index) != indexF || float64(count) != countF || float64(byteLength) != byteLenF ||
		len(data) > maxB64 || index < 0 || count < 2 || count > piMaxRPCPieceCount || index >= count ||
		byteLength < 0 || byteLength > piMaxRPCFrameBytes {
		c.reset()
		return nil
	}
	if chunkID != c.chunkID {
		if index != 0 {
			c.reset()
			return nil
		}
		c.chunkID = chunkID
		c.count = count
		c.byteLength = byteLength
		c.bytesRead = 0
		c.parts = make([][]byte, 0, count)
	} else if count != c.count || byteLength != c.byteLength {
		c.reset()
		return nil
	}
	part, err := base64.StdEncoding.DecodeString(data)
	if err != nil || index != len(c.parts) || len(part) == 0 || len(part) > piMaxRPCPieceBytes || c.bytesRead+len(part) > c.byteLength {
		c.reset()
		return nil
	}
	c.parts = append(c.parts, part)
	c.bytesRead += len(part)
	if len(c.parts) < c.count {
		return nil
	}
	complete := c.bytesRead == c.byteLength
	var combined bytes.Buffer
	combined.Grow(c.bytesRead)
	for _, p := range c.parts {
		combined.Write(p)
	}
	c.reset()
	if !complete {
		return nil
	}
	var assembled map[string]any
	if err := json.Unmarshal(combined.Bytes(), &assembled); err != nil || assembled == nil {
		return nil
	}
	return assembled
}

func decodePiFrame(line []byte, chunks *piRPCChunks) map[string]any {
	var frame map[string]any
	if err := json.Unmarshal(line, &frame); err != nil || frame == nil {
		return nil
	}
	if kind, _ := frame["type"].(string); kind == "rpc_chunk" {
		return chunks.accept(frame)
	}
	return frame
}

func readPiLine(reader *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	dropping := false
	for {
		fragment, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if !dropping {
				if len(buf)+len(fragment) > maxBytes {
					buf = nil
					dropping = true
				} else {
					buf = append(buf, fragment...)
				}
			}
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if dropping {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			dropping = false
			buf = nil
			continue
		}
		if len(buf)+len(fragment) > maxBytes {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			buf = nil
			continue
		}
		buf = append(buf, fragment...)
		if len(buf) == 0 && errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		if n := len(buf); n > 0 && buf[n-1] == '\n' {
			buf = buf[:n-1]
		}
		return buf, nil
	}
}

func readPiPromptImages(images []provider.ImageAttachment) []map[string]string {
	if len(images) == 0 {
		return nil
	}
	var out []map[string]string
	for _, img := range images {
		if img.Path == "" || img.MimeType == "" {
			continue
		}
		info, err := os.Stat(img.Path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > piMaxImageBytes {
			continue
		}
		data, err := os.ReadFile(img.Path)
		if err != nil {
			continue
		}
		out = append(out, map[string]string{
			"type":     "image",
			"data":     base64.StdEncoding.EncodeToString(data),
			"mimeType": img.MimeType,
		})
	}
	return out
}

func writeFallbackPiMCPDir(servers []provider.MCPServer) (string, func(), error) {
	dir, err := os.MkdirTemp("", "tgbot-pi-mcp-")
	if err != nil {
		return "", nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	config := struct {
		Servers map[string]any `json:"mcpServers"`
	}{Servers: make(map[string]any, len(servers))}
	for _, srv := range servers {
		if srv.Transport == "http" || srv.Transport == "sse" {
			entry := map[string]any{
				"type": srv.Transport,
				"url":  srv.URL,
			}
			if len(srv.Headers) > 0 {
				entry["headers"] = srv.Headers
			}
			config.Servers[srv.Name] = entry
			continue
		}
		config.Servers[srv.Name] = map[string]any{
			"command": srv.Command,
			"args":    srv.Args,
			"env":     srv.Env,
		}
	}
	data, err := json.Marshal(config)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "mcp.json"), data, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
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

func piFrameString(frame map[string]any, key string) string {
	value, _ := frame[key].(string)
	return value
}

func piFrameBool(frame map[string]any, key string) bool {
	value, _ := frame[key].(bool)
	return value
}

func piFrameInt(frame map[string]any, key string) int {
	value, _ := frame[key].(float64)
	return int(value)
}

func piToolName(frame map[string]any, names map[string]string, id string) string {
	if tool := piFrameString(frame, "toolName"); tool != "" {
		return tool
	}
	if tool := names[id]; tool != "" {
		return tool
	}
	return "tool"
}

func piEnsureToolStarted(id, tool string, names map[string]string, started map[string]bool, onEvent provider.EventHandler) {
	if id != "" && tool == "" {
		tool = names[id]
	}
	if tool == "" {
		tool = "tool"
	}
	if id != "" && names[id] == "" {
		names[id] = tool
	}
	if id != "" && started[id] {
		return
	}
	if id != "" {
		started[id] = true
	}
	if onEvent != nil {
		onEvent(provider.Event{Kind: "tool", Tool: tool})
	}
}

func piToolCompletionText(frame map[string]any) string {
	for _, key := range []string{"result", "output", "partialResult"} {
		if text := piValueText(frame[key]); text != "" {
			return text
		}
	}
	return ""
}

func piFrameValueText(frame map[string]any, key string) string {
	return piValueText(frame[key])
}

func piFrameJSONText(frame map[string]any, key string) string {
	value, ok := frame[key]
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(data)
}

func piValueText(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case []any:
		var parts []string
		for _, item := range value {
			if text := piValueText(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		for _, key := range []string{"text", "content", "output", "result", "message"} {
			if item, ok := value[key]; ok {
				if text := piValueText(item); text != "" {
					return text
				}
			}
		}
	}
	return ""
}

func piMessageText(message map[string]any) string {
	return piFrameValueText(message, "content")
}

func piMessageError(message map[string]any) string {
	for _, key := range []string{"errorMessage", "error_message", "error", "stopReason"} {
		if text := piFrameValueText(message, key); text != "" {
			return text
		}
	}
	return "Pi ended the turn with an error"
}

func piResponseError(frame map[string]any) string {
	if text := piFrameValueText(frame, "error"); text != "" {
		return text
	}
	return "Pi rejected the prompt"
}

func piFrameError(frame map[string]any) string {
	for _, key := range []string{"error", "errorMessage", "error_message", "message"} {
		if text := piFrameValueText(frame, key); text != "" {
			return text
		}
	}
	return "Pi reported an error"
}

func piUpdateError(update map[string]any) string {
	for _, key := range []string{"error", "message", "reason"} {
		if text := piFrameValueText(update, key); text != "" {
			return text
		}
	}
	return "Pi reported an error while streaming"
}

func piRetryError(frame map[string]any) string {
	for _, key := range []string{"finalError", "errorMessage", "error_message", "error"} {
		if text := piFrameValueText(frame, key); text != "" {
			return text
		}
	}
	return "Pi exhausted automatic retries"
}

func piToolCallID(update map[string]any, ids map[int]string) string {
	if toolCall, ok := update["toolCall"].(map[string]any); ok {
		if id := piFrameString(toolCall, "id"); id != "" {
			return id
		}
	}
	if id := piFrameString(update, "id"); id != "" {
		return id
	}
	return ids[piFrameInt(update, "contentIndex")]
}

func piToolCallArguments(update map[string]any) string {
	toolCall, ok := update["toolCall"].(map[string]any)
	if !ok {
		toolCall = update
	}
	for _, key := range []string{"arguments", "args", "input"} {
		if value, exists := toolCall[key]; exists {
			return piAnyJSONText(value)
		}
	}
	return ""
}

func piAnyJSONText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(data)
}

func piToolResultFailed(frame map[string]any) bool {
	for _, key := range []string{"result", "output", "partialResult"} {
		value, ok := frame[key].(map[string]any)
		if !ok {
			continue
		}
		if piFrameBool(value, "isError") || piFrameBool(value, "is_error") {
			return true
		}
	}
	return false
}

func pluralSuffix(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}
