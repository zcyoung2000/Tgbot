package antigravity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"tgbot/internal/provider"
)

type client struct {
	acp.Client
	mu          sync.Mutex
	events      provider.EventHandler
	text        strings.Builder
	usage       *provider.Usage
	turns       int
	toolPending bool
	toolNames   map[acp.ToolCallId]string
	toolDone    map[acp.ToolCallId]bool
}

func (c *client) RequestPermission(_ context.Context, request acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	for _, option := range request.Options {
		if option.Kind == acp.PermissionOptionKindAllowAlways {
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(option.OptionId)}, nil
		}
	}
	for _, option := range request.Options {
		if option.Kind == acp.PermissionOptionKindAllowOnce {
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(option.OptionId)}, nil
		}
	}
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
}

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	var emit []provider.Event
	c.mu.Lock()
	if update := n.Update.AgentThoughtChunk; update != nil && update.Content.Text != nil && update.Content.Text.Text != "" && c.events != nil {
		emit = append(emit, provider.Event{Kind: "thinking", Text: update.Content.Text.Text})
	}
	if update := n.Update.AgentMessageChunk; update != nil && update.Content.Text != nil {
		if c.toolPending {
			c.turns++
			c.toolPending = false
			if c.events != nil {
				emit = append(emit, provider.Event{Kind: "turn", Turn: c.turns})
			}
		}
		text := update.Content.Text.Text
		c.text.WriteString(text)
		if c.events != nil && text != "" {
			emit = append(emit, provider.Event{Kind: "text", Text: text})
		}
	}
	if update := n.Update.ToolCall; update != nil && c.events != nil {
		c.toolPending = true
		tool := update.Title
		if update.Name != nil {
			tool = *update.Name
		}
		if tool == "" {
			tool = string(update.ToolCallId)
		}
		if c.toolNames != nil {
			c.toolNames[update.ToolCallId] = tool
		}
		emit = append(emit, provider.Event{Kind: "tool", Tool: tool, Input: acpRawJSON(update.RawInput)})
	}
	if update := n.Update.ToolCallUpdate; update != nil {
		tool := c.toolName(update.ToolCallId, update.Title, update.Name)
		if c.events != nil && c.toolNames != nil && c.toolNames[update.ToolCallId] == "" {
			c.toolNames[update.ToolCallId] = tool
			emit = append(emit, provider.Event{Kind: "tool", Tool: tool})
		}
		if raw, ok := update.RawInput.Value(); ok && len(raw) > 0 && c.events != nil {
			emit = append(emit, provider.Event{Kind: "tool_input", Tool: tool, Input: string(raw), Replace: true})
		}
		if output := acpToolUpdateText(*update); output != "" && c.events != nil {
			emit = append(emit, provider.Event{Kind: "tool_output", Tool: tool, Text: output, Replace: true})
		}
		if status, ok := update.Status.Value(); ok && c.events != nil {
			if status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed {
				if c.toolDone == nil || !c.toolDone[update.ToolCallId] {
					emit = append(emit, provider.Event{Kind: "tool_done", Tool: tool, Failed: status == acp.ToolCallStatusFailed})
					if c.toolDone != nil {
						c.toolDone[update.ToolCallId] = true
					}
				}
			}
		}
	}
	if update := n.Update.UsageUpdate; update != nil && update.Cost != nil {
		c.usage = &provider.Usage{Cost: update.Cost.Amount, Currency: update.Cost.Currency, CostIsCumulative: true}
	}
	handler := c.events
	c.mu.Unlock()
	if handler != nil {
		for _, event := range emit {
			handler(event)
		}
	}
	return nil
}

func (c *client) snapshot() (string, *provider.Usage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var usage *provider.Usage
	if c.usage != nil {
		copied := *c.usage
		usage = &copied
	}
	return c.text.String(), usage
}

func (c *client) toolName(id acp.ToolCallId, title, name acp.Patch[string]) string {
	if value, ok := name.Value(); ok && value != "" {
		return value
	}
	if value, ok := title.Value(); ok && value != "" {
		return value
	}
	if c.toolNames != nil && c.toolNames[id] != "" {
		return c.toolNames[id]
	}
	if id != "" {
		return string(id)
	}
	return "tool"
}

func acpToolUpdateText(update acp.SessionToolCallUpdate) string {
	if raw, ok := update.RawOutput.Value(); ok {
		if text := acpRawText(raw); text != "" {
			return text
		}
	}
	content, ok := update.Content.Value()
	if !ok {
		return ""
	}
	var parts []string
	for _, item := range content {
		if item.Content != nil && item.Content.Content.Text != nil {
			if item.Content.Content.Text.Text != "" {
				parts = append(parts, item.Content.Content.Text.Text)
			}
		}
		if item.Diff != nil && item.Diff.Path != "" {
			parts = append(parts, "updated "+item.Diff.Path)
		}
	}
	return strings.Join(parts, "\n")
}

func acpRawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return acpValueText(value)
}

func acpRawJSON(raw json.RawMessage) string {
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

func acpValueText(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case []any:
		var parts []string
		for _, item := range value {
			if text := acpValueText(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		for _, key := range []string{"text", "output", "content", "result", "message"} {
			if item, ok := value[key]; ok {
				if text := acpValueText(item); text != "" {
					return text
				}
			}
		}
	}
	return ""
}

type acpActiveTurn struct {
	mu       sync.Mutex
	conn     *acp.ClientSideConnection
	session  acp.SessionId
	turnCtx  context.Context
	canSteer bool
	settled  bool
	wg       sync.WaitGroup
}

type Provider struct {
	mu         sync.Mutex
	current    *exec.Cmd
	active     *acpActiveTurn
	geminiHome string
}

func New(geminiHome string) *Provider { return &Provider{geminiHome: geminiHome} }
func (*Provider) Name() string        { return "antigravity" }
func (p *Provider) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return provider.KillCommand(p.current)
}

func (p *Provider) Steer(_ context.Context, text string) provider.SteerOutcome {
	guidance := strings.TrimSpace(text)
	if guidance == "" {
		return provider.SteerRefused
	}
	p.mu.Lock()
	active := p.active
	p.mu.Unlock()
	if active == nil {
		return provider.SteerRefused
	}
	active.mu.Lock()
	if !active.canSteer || active.settled || active.conn == nil || active.turnCtx.Err() != nil {
		active.mu.Unlock()
		return provider.SteerRefused
	}
	conn := active.conn
	session := active.session
	turnCtx := active.turnCtx
	active.wg.Add(1)
	active.mu.Unlock()
	go func() {
		defer active.wg.Done()
		_, _ = conn.Prompt(turnCtx, acp.PromptRequest{
			SessionId: session,
			Prompt:    []acp.ContentBlock{acp.TextBlock(guidance)},
		})
	}()
	return provider.SteerAccepted
}

func semverAtLeast(version string, wantMajor, wantMinor, wantPatch int) bool {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if v == "" {
		return false
	}
	// Strip pre-release or build metadata.
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	patch := 0
	var err3 error
	if len(parts) >= 3 {
		patch, err3 = strconv.Atoi(parts[2])
	}
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	if major != wantMajor {
		return major > wantMajor
	}
	if minor != wantMinor {
		return minor > wantMinor
	}
	return patch >= wantPatch
}

func (p *Provider) Turn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	args := []string{"acp", "--stdio", "--dangerously-skip-permissions"}
	cmd := exec.CommandContext(ctx, "agy", args...)
	provider.ConfigureCommand(cmd)
	cmd.Dir = in.CWD
	cmd.Env = WithGeminiHome(in.CommandEnv(), p.geminiHome)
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
		return provider.TurnResult{}, fmt.Errorf("start Antigravity ACP: %w", err)
	}
	acpClient := &client{events: onEvent, turns: 1, toolNames: make(map[acp.ToolCallId]string), toolDone: make(map[acp.ToolCallId]bool)}
	if onEvent != nil {
		onEvent(provider.Event{Kind: "turn", Turn: 1})
	}
	connection := acp.NewClientSideConnection(acpClient, stdin, stdout)
	connection.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	initialize, err := connection.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber, ClientInfo: &acp.Implementation{Name: "tgbot", Title: ptr("Tgbot"), Version: "0.1.0"}})
	if err != nil {
		return provider.TurnResult{}, stopAndWait(cmd, fmt.Errorf("initialize Antigravity ACP: %w", err))
	}
	system := strings.TrimSpace(in.System)
	var systemPrompt *acp.SystemPrompt
	if system != "" && initialize.AgentCapabilities.SessionCapabilities.SystemPrompt != nil {
		systemPrompt = &acp.SystemPrompt{Mode: acp.SystemPromptModeAppend, Content: []acp.ContentBlock{acp.TextBlock(system)}}
	}
	mcpServers, serverErr := acpMCPServers(in.MCPServers)
	if serverErr != nil {
		return provider.TurnResult{}, stopAndWait(cmd, serverErr)
	}
	var session acp.SessionId
	var old string
	var configOptions []acp.SessionConfigOption
	if !in.Ephemeral && len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &old)
	}
	resumed := false
	if !in.Ephemeral && old != "" && initialize.AgentCapabilities.SessionCapabilities.Resume != nil {
		resumedSession, resumeErr := connection.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(old), Cwd: in.CWD, McpServers: mcpServers, SystemPrompt: systemPrompt})
		if resumeErr == nil {
			session = acp.SessionId(old)
			configOptions = resumedSession.ConfigOptions
			resumed = true
		} else if in.RequireResume {
			return provider.TurnResult{}, stopAndWait(cmd, fmt.Errorf("resume Antigravity session after restart: %w", resumeErr))
		}
	}
	if !resumed {
		created, createErr := connection.NewSession(ctx, acp.NewSessionRequest{Cwd: in.CWD, McpServers: mcpServers, SystemPrompt: systemPrompt})
		if createErr != nil {
			return provider.TurnResult{}, stopAndWait(cmd, fmt.Errorf("create Antigravity session: %w", createErr))
		}
		session = created.SessionId
		configOptions = created.ConfigOptions
	}
	var cursor json.RawMessage
	if !in.Ephemeral {
		cursor, _ = json.Marshal(session)
		in.CheckpointCursor(cursor)
	}
	if in.Model != "" {
		if err := setModel(ctx, connection, session, configOptions, in.Model); err != nil {
			return provider.TurnResult{}, stopAndWait(cmd, err)
		}
	}
	prompt := in.Prompt
	if !resumed {
		if systemPrompt == nil && system != "" {
			prompt = "System instructions:\n" + system + "\n\n" + prompt
		}
		if !in.Ephemeral && in.History != "" {
			prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + prompt
		}
	}
	blocks := []acp.ContentBlock{acp.TextBlock(prompt)}
	if len(in.Images) > 0 && initialize.AgentCapabilities.PromptCapabilities.Image {
		blocks = append(blocks, acpImageBlocks(in.Images)...)
	}
	canSteer := initialize.AgentInfo != nil && semverAtLeast(initialize.AgentInfo.Version, 1, 5, 0)
	active := &acpActiveTurn{
		conn:     connection,
		session:  session,
		turnCtx:  ctx,
		canSteer: canSteer,
	}
	p.mu.Lock()
	p.active = active
	p.mu.Unlock()
	defer func() {
		active.mu.Lock()
		active.settled = true
		active.mu.Unlock()
		p.mu.Lock()
		if p.active == active {
			p.active = nil
		}
		p.mu.Unlock()
	}()
	turn, err := connection.Prompt(ctx, acp.PromptRequest{SessionId: session, Prompt: blocks})
	// Drain any in-flight steer prompts before closing stdin.
	active.wg.Wait()
	active.mu.Lock()
	active.settled = true
	active.mu.Unlock()
	if err != nil {
		return provider.TurnResult{}, stopAndWait(cmd, fmt.Errorf("Antigravity prompt: %w", err))
	}
	_ = stdin.Close()
	if err := waitForConnection(ctx, cmd, connection); err != nil {
		return provider.TurnResult{}, err
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return provider.TurnResult{}, ctx.Err()
	}
	if turn.StopReason == acp.StopReasonCancelled {
		return provider.TurnResult{}, errors.New("Antigravity cancelled the turn")
	}
	if waitErr != nil {
		return provider.TurnResult{}, fmt.Errorf("Antigravity exited: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	answerText, clientUsage := acpClient.snapshot()
	if strings.TrimSpace(answerText) == "" {
		return provider.TurnResult{}, errors.New("Antigravity returned no assistant text")
	}
	var usage *provider.Usage
	if turn.Usage != nil {
		usage = &provider.Usage{InputTokens: turn.Usage.InputTokens, OutputTokens: turn.Usage.OutputTokens}
		if turn.Usage.CachedReadTokens != nil {
			usage.CachedInputTokens = *turn.Usage.CachedReadTokens
		}
		if turn.Usage.CachedWriteTokens != nil {
			usage.CacheWriteTokens = *turn.Usage.CachedWriteTokens
		}
	}
	if clientUsage != nil {
		if usage == nil {
			usage = &provider.Usage{}
		}
		usage.Cost = clientUsage.Cost
		usage.Currency = clientUsage.Currency
		usage.CostIsCumulative = true
	}
	return provider.TurnResult{Text: answerText, Cursor: cursor, Usage: usage}, nil
}

func acpImageBlocks(images []provider.ImageAttachment) []acp.ContentBlock {
	const maxImageBytes = 10 * 1024 * 1024
	var blocks []acp.ContentBlock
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
		blocks = append(blocks, acp.ImageBlock(base64.StdEncoding.EncodeToString(data), img.MimeType))
	}
	return blocks
}

func sortedACPHeaders(headers map[string]string) []acp.HttpHeader {
	out := make([]acp.HttpHeader, 0, len(headers))
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, acp.HttpHeader{Name: k, Value: headers[k]})
	}
	return out
}

func acpMCPServers(servers []provider.MCPServer) ([]acp.McpServer, error) {
	result := make([]acp.McpServer, 0, len(servers))
	for _, server := range servers {
		switch server.Transport {
		case "http":
			result = append(result, acp.McpServer{Http: &acp.McpServerHttpInline{
				Type:    "http",
				Name:    server.Name,
				Url:     server.URL,
				Headers: sortedACPHeaders(server.Headers),
			}})
			continue
		case "sse":
			result = append(result, acp.McpServer{Sse: &acp.McpServerSseInline{
				Type:    "sse",
				Name:    server.Name,
				Url:     server.URL,
				Headers: sortedACPHeaders(server.Headers),
			}})
			continue
		}
		command, err := exec.LookPath(server.Command)
		if err != nil {
			return nil, fmt.Errorf("MCP server %q command %q is unavailable: %w", server.Name, server.Command, err)
		}
		environment := make([]acp.EnvVariable, 0, len(server.Env))
		keys := make([]string, 0, len(server.Env))
		for key := range server.Env {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			environment = append(environment, acp.EnvVariable{Name: key, Value: server.Env[key]})
		}
		result = append(result, acp.McpServer{Stdio: &acp.McpServerStdio{Command: command, Args: server.Args, Env: environment, Name: server.Name}})
	}
	return result, nil
}

func (p *Provider) Models(ctx context.Context, cwd string) ([]provider.Model, error) {
	cmd := exec.CommandContext(ctx, "agy", "acp", "--stdio", "--dangerously-skip-permissions")
	provider.ConfigureCommand(cmd)
	cmd.Dir = cwd
	cmd.Env = WithGeminiHome(os.Environ(), p.geminiHome)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start Antigravity ACP for model discovery: %w", err)
	}
	connection := acp.NewClientSideConnection(&client{}, stdin, stdout)
	connection.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, err = connection.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber, ClientInfo: &acp.Implementation{Name: "tgbot", Title: ptr("Tgbot"), Version: "0.1.0"}})
	if err != nil {
		return nil, stopAndWait(cmd, fmt.Errorf("initialize Antigravity ACP for model discovery: %w", err))
	}
	session, err := connection.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		return nil, stopAndWait(cmd, fmt.Errorf("create Antigravity ACP session for model discovery: %w", err))
	}
	_ = stdin.Close()
	_ = waitForConnection(ctx, cmd, connection)
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("Antigravity ACP model discovery exited: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	models := modelOptions(session.ConfigOptions)
	if len(models) == 0 {
		return nil, errors.New("Antigravity ACP did not provide model choices")
	}
	return models, nil
}

// WithGeminiHome overrides an inherited profile only when a named account has its own directory.
func WithGeminiHome(environment []string, directory string) []string {
	if directory == "" {
		return environment
	}
	result := make([]string, 0, len(environment)+1)
	for _, value := range environment {
		if !strings.HasPrefix(value, "GEMINI_HOME=") {
			result = append(result, value)
		}
	}
	return append(result, "GEMINI_HOME="+directory)
}

func modelOptions(options []acp.SessionConfigOption) []provider.Model {
	var models []provider.Model
	for _, option := range options {
		if option.Select == nil || !isModelOption(option.Select) {
			continue
		}
		appendOptions := func(items []acp.SessionConfigSelectOption) {
			for _, item := range items {
				if item.Value != "" {
					models = append(models, provider.Model{ID: string(item.Value), Name: item.Name})
				}
			}
		}
		if option.Select.Options.Ungrouped != nil {
			appendOptions(*option.Select.Options.Ungrouped)
		}
		if option.Select.Options.Grouped != nil {
			for _, group := range *option.Select.Options.Grouped {
				appendOptions(group.Options)
			}
		}
	}
	return models
}

func isModelOption(option *acp.SessionConfigOptionSelect) bool {
	if strings.EqualFold(string(option.Id), "model") {
		return true
	}
	return option.Category != nil && strings.EqualFold(string(*option.Category), "model")
}

func waitForConnection(ctx context.Context, cmd *exec.Cmd, connection *acp.ClientSideConnection) error {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-connection.Done():
		return nil
	case <-timer.C:
		_ = provider.KillCommand(cmd)
		<-connection.Done()
		return nil
	case <-ctx.Done():
		_ = provider.KillCommand(cmd)
		<-connection.Done()
		return ctx.Err()
	}
}

func stopAndWait(cmd *exec.Cmd, err error) error {
	if cmd != nil && cmd.Process != nil {
		_ = provider.KillCommand(cmd)
		_ = cmd.Wait()
	}
	return err
}
func ptr(s string) *string { return &s }

func setModel(ctx context.Context, connection *acp.ClientSideConnection, session acp.SessionId, options []acp.SessionConfigOption, model string) error {
	for _, option := range options {
		if option.Select == nil {
			continue
		}
		if !isModelOption(option.Select) {
			continue
		}
		if string(option.Select.CurrentValue) == model {
			return nil
		}
		response, err := connection.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{
			ValueId: &acp.SetSessionConfigOptionValueId{SessionId: session, ConfigId: option.Select.Id, Value: acp.SessionConfigValueId(model)},
		})
		if err != nil {
			return fmt.Errorf("set Antigravity model %q: %w", model, err)
		}
		for _, updated := range response.ConfigOptions {
			if updated.Select != nil && updated.Select.Id == option.Select.Id && string(updated.Select.CurrentValue) == model {
				return nil
			}
		}
		return fmt.Errorf("Antigravity did not confirm model %q", model)
	}
	return fmt.Errorf("Antigravity ACP does not expose a model configuration option")
}
