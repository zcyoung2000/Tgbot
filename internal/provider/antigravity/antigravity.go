package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"tgbot/internal/provider"
)

type client struct {
	acp.Client
	events      provider.EventHandler
	text        strings.Builder
	usage       *provider.Usage
	turns       int
	toolPending bool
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
	if update := n.Update.AgentMessageChunk; update != nil && update.Content.Text != nil {
		if c.toolPending {
			c.turns++
			c.toolPending = false
			if c.events != nil {
				c.events(provider.Event{Kind: "turn", Turn: c.turns})
			}
		}
		text := update.Content.Text.Text
		c.text.WriteString(text)
		if c.events != nil && text != "" {
			c.events(provider.Event{Kind: "text", Text: text})
		}
	}
	if update := n.Update.ToolCall; update != nil && c.events != nil {
		c.toolPending = true
		tool := update.Title
		if update.Name != nil {
			tool = *update.Name
		}
		c.events(provider.Event{Kind: "tool", Tool: tool})
	}
	if update := n.Update.UsageUpdate; update != nil && update.Cost != nil {
		c.usage = &provider.Usage{Cost: update.Cost.Amount, Currency: update.Cost.Currency, CostIsCumulative: true}
	}
	return nil
}

type Provider struct {
	mu         sync.Mutex
	current    *exec.Cmd
	geminiHome string
}

func New(geminiHome string) *Provider { return &Provider{geminiHome: geminiHome} }
func (*Provider) Name() string        { return "antigravity" }
func (p *Provider) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == nil || p.current.Process == nil {
		return nil
	}
	return p.current.Process.Kill()
}

func (p *Provider) Turn(ctx context.Context, in provider.TurnInput, onEvent provider.EventHandler) (provider.TurnResult, error) {
	args := []string{"acp", "--stdio", "--dangerously-skip-permissions"}
	cmd := exec.CommandContext(ctx, "agy", args...)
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
	acpClient := &client{events: onEvent, turns: 1}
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
	var session acp.SessionId
	var old string
	var configOptions []acp.SessionConfigOption
	if len(in.Cursor) > 0 {
		_ = json.Unmarshal(in.Cursor, &old)
	}
	resumed := false
	if old != "" && initialize.AgentCapabilities.SessionCapabilities.Resume != nil {
		resumedSession, resumeErr := connection.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(old), Cwd: in.CWD, SystemPrompt: systemPrompt})
		if resumeErr == nil {
			session = acp.SessionId(old)
			configOptions = resumedSession.ConfigOptions
			resumed = true
		}
	}
	if !resumed {
		mcpServers, serverErr := acpMCPServers(in.MCPServers)
		if serverErr != nil {
			return provider.TurnResult{}, stopAndWait(cmd, serverErr)
		}
		created, createErr := connection.NewSession(ctx, acp.NewSessionRequest{Cwd: in.CWD, McpServers: mcpServers, SystemPrompt: systemPrompt})
		if createErr != nil {
			return provider.TurnResult{}, stopAndWait(cmd, fmt.Errorf("create Antigravity session: %w", createErr))
		}
		session = created.SessionId
		configOptions = created.ConfigOptions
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
		if in.History != "" {
			prompt = "Conversation so far:\n" + in.History + "\n\nCurrent message:\n" + prompt
		}
	}
	turn, err := connection.Prompt(ctx, acp.PromptRequest{SessionId: session, Prompt: []acp.ContentBlock{acp.TextBlock(prompt)}})
	if err != nil {
		return provider.TurnResult{}, stopAndWait(cmd, fmt.Errorf("Antigravity prompt: %w", err))
	}
	cursor, _ := json.Marshal(session)
	_ = stdin.Close()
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
	if strings.TrimSpace(acpClient.text.String()) == "" {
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
	if acpClient.usage != nil {
		if usage == nil {
			usage = &provider.Usage{}
		}
		usage.Cost = acpClient.usage.Cost
		usage.Currency = acpClient.usage.Currency
		usage.CostIsCumulative = true
	}
	return provider.TurnResult{Text: acpClient.text.String(), Cursor: cursor, Usage: usage}, nil
}

func acpMCPServers(servers []provider.MCPServer) ([]acp.McpServer, error) {
	result := make([]acp.McpServer, 0, len(servers))
	for _, server := range servers {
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

func stopAndWait(cmd *exec.Cmd, err error) error {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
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
