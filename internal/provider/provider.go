package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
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

type ImageAttachment struct {
	Path     string `json:"path"`
	MimeType string `json:"mimeType"`
}

type ErrorKind string

const (
	ErrorAuth       ErrorKind = "auth"
	ErrorUsageLimit ErrorKind = "usage_limit"
	ErrorThreadBusy ErrorKind = "thread_busy"
)

// ProviderError carries structured failure metadata for authentication,
// usage-limit, and thread-lock refusals across providers.
type ProviderError struct {
	Kind        ErrorKind
	Scope       string // "", "engine", or "model"
	ResetsAt    time.Time
	PreActivity bool
	Message     string
	Cause       error
}

func (e *ProviderError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return string(e.Kind)
}

func (e *ProviderError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e *ProviderError) FriendlyMessage(providerName string) string {
	if e == nil {
		return ""
	}
	switch e.Kind {
	case ErrorAuth:
		loginCmd := map[string]string{
			"claude":      "claude auth login",
			"codex":       "codex login",
			"antigravity": "agy login",
			"pi":          "pi auth login",
		}[CanonicalName(providerName)]
		if loginCmd != "" {
			return fmt.Sprintf("Authentication expired or missing for %s. Re-authenticate with `%s` and retry.\nDetails: %s", providerName, loginCmd, e.Message)
		}
		return fmt.Sprintf("Authentication expired or missing for %s. Please sign in again.\nDetails: %s", providerName, e.Message)
	case ErrorUsageLimit:
		scope := "account"
		if e.Scope == "model" {
			scope = "selected model"
		}
		reset := ""
		if !e.ResetsAt.IsZero() {
			reset = fmt.Sprintf(" Resets at %s.", e.ResetsAt.UTC().Format("2006-01-02 15:04 UTC"))
		}
		return fmt.Sprintf("Usage limit reached for %s (%s).%s Switch model/provider or try again later.\nDetails: %s", providerName, scope, reset, e.Message)
	case ErrorThreadBusy:
		return fmt.Sprintf("%s session is currently locked by another active writer. Wait a moment or clear/restart the session.\nDetails: %s", providerName, e.Message)
	default:
		return e.Error()
	}
}

type TurnInput struct {
	Prompt         string
	System         string
	History        string
	Model          string
	CWD            string
	Cursor         json.RawMessage
	ToolPath       string
	SendSocket     string
	SkillSocket    string
	ManagerSocket  string
	ScheduleSocket string
	MCPServers     []MCPServer
	Images         []ImageAttachment
	AgentDir       string
	RequireResume  bool
	Ephemeral      bool
	OnCursor       func(json.RawMessage)
}

func (in TurnInput) CheckpointCursor(cursor json.RawMessage) {
	if in.OnCursor == nil || len(cursor) == 0 || !json.Valid(cursor) {
		return
	}
	in.OnCursor(append(json.RawMessage(nil), cursor...))
}

type MCPServer struct {
	Name      string
	Transport string
	Command   string
	Args      []string
	Env       map[string]string
	URL       string
	Headers   map[string]string
}

func (in TurnInput) CommandEnv() []string {
	values := make([]string, 0, len(os.Environ())+2)
	for _, value := range os.Environ() {
		if strings.HasPrefix(value, "PATH=") || strings.HasPrefix(value, "TGBOT_SEND_SOCKET=") || strings.HasPrefix(value, "TGBOT_SKILL_SOCKET=") || strings.HasPrefix(value, "TGBOT_MANAGER_SOCKET=") || strings.HasPrefix(value, "TGBOT_SCHEDULE_SOCKET=") || strings.HasPrefix(value, "PI_CODING_AGENT_DIR=") {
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
	if in.ScheduleSocket != "" {
		values = append(values, "TGBOT_SCHEDULE_SOCKET="+in.ScheduleSocket)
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
