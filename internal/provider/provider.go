package provider

import (
	"context"
	"encoding/json"
	"os"
	"strings"
)

type Event struct {
	Kind    string
	Text    string
	Tool    string
	Input   string
	Turn    int
	Replace bool
	Failed  bool
}

type EventHandler func(Event)

type TurnInput struct {
	Prompt        string
	System        string
	History       string
	Model         string
	CWD           string
	Cursor        json.RawMessage
	ToolPath      string
	SendSocket    string
	SkillSocket   string
	ManagerSocket string
	MCPServers    []MCPServer
	AgentDir      string
	RequireResume bool
	OnCursor      func(json.RawMessage)
}

func (in TurnInput) CheckpointCursor(cursor json.RawMessage) {
	if in.OnCursor == nil || len(cursor) == 0 || !json.Valid(cursor) {
		return
	}
	in.OnCursor(append(json.RawMessage(nil), cursor...))
}

type MCPServer struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
}

func (in TurnInput) CommandEnv() []string {
	values := make([]string, 0, len(os.Environ())+2)
	for _, value := range os.Environ() {
		if strings.HasPrefix(value, "PATH=") || strings.HasPrefix(value, "TGBOT_SEND_SOCKET=") || strings.HasPrefix(value, "TGBOT_SKILL_SOCKET=") || strings.HasPrefix(value, "TGBOT_MANAGER_SOCKET=") || strings.HasPrefix(value, "PI_CODING_AGENT_DIR=") {
			continue
		}
		values = append(values, value)
	}
	path := os.Getenv("PATH")
	if in.ToolPath != "" {
		path = in.ToolPath + string(os.PathListSeparator) + path
	}
	values = append(values, "PATH="+path)
	if in.SendSocket != "" {
		values = append(values, "TGBOT_SEND_SOCKET="+in.SendSocket)
	}
	if in.SkillSocket != "" {
		values = append(values, "TGBOT_SKILL_SOCKET="+in.SkillSocket)
	}
	if in.ManagerSocket != "" {
		values = append(values, "TGBOT_MANAGER_SOCKET="+in.ManagerSocket)
	}
	if in.AgentDir != "" {
		values = append(values, "PI_CODING_AGENT_DIR="+in.AgentDir)
	}
	return values
}

type TurnResult struct {
	Text   string
	Cursor json.RawMessage
	Usage  *Usage
}

type Usage struct {
	InputTokens       int64
	CachedInputTokens int64
	CacheWriteTokens  int64
	OutputTokens      int64
	ReasoningTokens   int64
	Cost              float64
	Currency          string
	CostIsCumulative  bool
}

type Provider interface {
	Name() string
	Turn(context.Context, TurnInput, EventHandler) (TurnResult, error)
	Stop() error
}

// SteerOutcome distinguishes a confirmed injection, a safe rejection, and an
// uncertain delivery that must not be replayed automatically.
type SteerOutcome string

const (
	SteerAccepted      SteerOutcome = "steered"
	SteerRefused       SteerOutcome = "refused"
	SteerIndeterminate SteerOutcome = "indeterminate"
)

// Steerer is implemented by Providers that can accept a message during a turn.
type Steerer interface {
	Steer(context.Context, string) SteerOutcome
}

type Model struct {
	ID   string
	Name string
}

type ModelCatalog interface {
	Models(context.Context, string) ([]Model, error)
}
