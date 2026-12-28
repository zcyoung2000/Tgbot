package managerbot

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/mcpserver"
	"tgbot/internal/schedule"
	"tgbot/internal/skill"
	"tgbot/internal/store"
	"tgbot/internal/toolserver"
)

const socketEnvironment = "TGBOT_MANAGER_SOCKET"
const maxRequestBytes = 512 * 1024

type CreateInput struct {
	ID, Name, Username, Provider, Model, Workspace string
}

type ScheduleCreateInput struct {
	Kind          string `json:"kind"`
	Name          string `json:"name"`
	Payload       string `json:"payload"`
	ScheduleKind  string `json:"scheduleKind"`
	ScheduleSpec  string `json:"scheduleSpec"`
	Timezone      string `json:"timezone,omitempty"`
	MisfirePolicy string `json:"misfirePolicy,omitempty"`
}

type request struct {
	Action         string               `json:"action"`
	BotID          string               `json:"botId,omitempty"`
	Create         *CreateInput         `json:"create,omitempty"`
	Server         *mcpserver.Server    `json:"server,omitempty"`
	ScheduleCreate *ScheduleCreateInput `json:"scheduleCreate,omitempty"`
	ScheduleID     string               `json:"scheduleId,omitempty"`
	Name           string               `json:"name,omitempty"`
	Content        string               `json:"content,omitempty"`
}

type summary struct {
	ID, Name, Provider, Model string
}

type response struct {
	Bots    []summary `json:"bots,omitempty"`
	Message string    `json:"message,omitempty"`
	Error   string    `json:"error,omitempty"`
}

type server struct {
	ctx        context.Context
	configPath string
	managerID  string
	selfPath   string
}

func Start(ctx context.Context, configPath, managerID string) (string, func(), error) {
	if configPath == "" {
		return "", nil, errors.New("manager Bot requires the active Tgbot config path")
	}
	selfPath, err := os.Executable()
	if err != nil {
		return "", nil, err
	}
	service := &server{ctx: ctx, configPath: configPath, managerID: managerID, selfPath: selfPath}
	return toolserver.Start(ctx, "tgbot-manager-", "manager.sock", func(_ context.Context, connection net.Conn) {
		service.handle(connection)
	})
}

func (s *server) handle(connection net.Conn) {
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(5 * time.Minute))
	var input request
	if err := json.NewDecoder(io.LimitReader(connection, maxRequestBytes)).Decode(&input); err != nil {
		write(connection, response{Error: "invalid manager request"})
		return
	}
	if s.ctx.Err() != nil {
		write(connection, response{Error: "the task is no longer active"})
		return
	}
	result := s.dispatch(input)
	write(connection, result)
}

func (s *server) dispatch(input request) response {
	cfg, err := config.Load(s.configPath)
	if err != nil {
		return response{Error: err.Error()}
	}
	var selfEnabled bool
	for _, bot := range cfg.Bots {
		if bot.ID == s.managerID && bot.Manager {
			selfEnabled = true
			break
		}
	}
	if !selfEnabled {
		return response{Error: "this Bot is not enabled as a manager"}
	}
	switch input.Action {
	case "list":
		bots := make([]summary, 0, len(cfg.Bots))
		for _, bot := range cfg.Bots {
			if bot.ID != s.managerID {
				bots = append(bots, summary{ID: bot.ID, Name: bot.Name, Provider: bot.Provider, Model: bot.Model})
			}
		}
		return response{Bots: bots}
	case "create":
		if input.Create == nil {
			return response{Error: "create data is required"}
		}
		return s.create(*input.Create)
	case "delete":
		return s.delete(cfg, input.BotID)
	case "global-skill-list", "global-skill-add", "global-skill-update", "global-skill-delete":
		global, err := skill.NewStore(filepath.Join(cfg.DataDir, "skills"))
		if err != nil {
			return response{Error: err.Error()}
		}
		switch input.Action {
		case "global-skill-list":
			documents, err := global.List()
			if err != nil {
				return response{Error: err.Error()}
			}
			data, err := json.Marshal(documents)
			if err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: string(data)}
		case "global-skill-add":
			if err := global.Create(input.Name, input.Content); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "Global Skill added"}
		case "global-skill-update":
			if err := global.Update(input.Name, input.Content); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "Global Skill updated"}
		default:
			if err := global.Delete(input.Name); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "Global Skill removed"}
		}
	case "mcp-list", "mcp-add", "mcp-delete", "skill-list", "skill-add", "skill-update", "skill-delete",
		"schedule-list", "schedule-create", "schedule-pause", "schedule-resume", "schedule-delete", "schedule-runs":
		target, ok := findBot(cfg.Bots, input.BotID)
		if !ok {
			return response{Error: fmt.Sprintf("unknown Bot %q", input.BotID)}
		}
		if target.ID == s.managerID {
			return response{Error: "Manager operations can target only other Bots"}
		}
		if strings.HasPrefix(input.Action, "schedule-") {
			return s.dispatchSchedule(cfg, target, input)
		}
		mcpStore := mcpserver.NewStore(target.DataPath(cfg.DataDir))
		switch input.Action {
		case "mcp-list":
			servers, err := mcpStore.List()
			if err != nil {
				return response{Error: err.Error()}
			}
			for index := range servers {
				for key := range servers[index].Env {
					servers[index].Env[key] = "[configured]"
				}
			}
			data, err := json.Marshal(servers)
			if err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: string(data)}
		case "mcp-add":
			if input.Server == nil {
				return response{Error: "MCP server definition is required"}
			}
			if err := mcpStore.Add(*input.Server); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "MCP server added to Bot " + input.BotID}
		case "mcp-delete":
			if err := mcpStore.Delete(input.Name); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "MCP server removed from Bot " + input.BotID}
		}
		skillStore, err := skill.NewStore(filepath.Join(target.DataPath(cfg.DataDir), "skills"))
		if err != nil {
			return response{Error: err.Error()}
		}
		switch input.Action {
		case "skill-list":
			documents, err := skillStore.List()
			if err != nil {
				return response{Error: err.Error()}
			}
			for index := range documents {
				documents[index].Content = ""
			}
			data, err := json.Marshal(documents)
			if err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: string(data)}
		case "skill-add":
			if err := skillStore.Create(input.Name, input.Content); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "Skill added to Bot " + input.BotID}
		case "skill-update":
			if err := skillStore.Update(input.Name, input.Content); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "Skill updated in Bot " + input.BotID}
		default:
			if err := skillStore.Delete(input.Name); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "Skill removed from Bot " + input.BotID}
		}
	default:
		return response{Error: "unknown manager operation"}
	}
}

func (s *server) dispatchSchedule(cfg config.Config, target config.BotConfig, input request) response {
	botStore, err := store.Open(target.DataPath(cfg.DataDir))
	if err != nil {
		return response{Error: err.Error()}
	}
	defer botStore.Close()
	ctx := s.ctx
	wake := func() {
		wakeSupervisorSchedule(cfg.DataDir, target.ID)
	}
	switch input.Action {
	case "schedule-list":
		tasks, err := botStore.ListScheduledTasks(ctx)
		if err != nil {
			return response{Error: err.Error()}
		}
		data, err := json.Marshal(tasks)
		if err != nil {
			return response{Error: err.Error()}
		}
		return response{Message: string(data)}
	case "schedule-create":
		if input.ScheduleCreate == nil {
			return response{Error: "schedule definition is required"}
		}
		sc := input.ScheduleCreate
		tz := strings.TrimSpace(sc.Timezone)
		if tz == "" {
			tz = strings.TrimSpace(target.Timezone)
		}
		tz, _, err := schedule.ParseTimezone(tz)
		if err != nil {
			return response{Error: err.Error()}
		}
		misfire := strings.TrimSpace(sc.MisfirePolicy)
		if misfire == "" {
			misfire = "run_once"
		}
		if misfire != "run_once" && misfire != "skip" {
			return response{Error: "misfire policy must be run_once or skip"}
		}
		nextUTC, err := schedule.ValidateSpec(sc.ScheduleKind, sc.ScheduleSpec, tz, time.Now().UTC())
		if err != nil {
			return response{Error: err.Error()}
		}
		task := store.ScheduledTask{
			ID:            schedule.NewID("sch"),
			Name:          sc.Name,
			Kind:          sc.Kind,
			Payload:       sc.Payload,
			ScheduleKind:  sc.ScheduleKind,
			ScheduleSpec:  sc.ScheduleSpec,
			Timezone:      tz,
			NextRunAt:     nextUTC.UTC().Format(time.RFC3339Nano),
			Enabled:       true,
			MisfirePolicy: misfire,
			OverlapPolicy: "skip",
		}
		if err := botStore.CreateScheduledTask(ctx, task); err != nil {
			return response{Error: err.Error()}
		}
		wake()
		return response{Message: fmt.Sprintf("Schedule %s created for Bot %s (next run UTC: %s)", task.ID, target.ID, nextUTC.Format(time.RFC3339))}
	case "schedule-pause":
		ok, err := botStore.SetScheduledTaskEnabled(ctx, input.ScheduleID, false, "")
		if err != nil {
			return response{Error: err.Error()}
		}
		if !ok {
			return response{Error: fmt.Sprintf("schedule %q not found", input.ScheduleID)}
		}
		wake()
		return response{Message: "Schedule paused: " + input.ScheduleID}
	case "schedule-resume":
		task, found, err := botStore.GetScheduledTask(ctx, input.ScheduleID)
		if err != nil {
			return response{Error: err.Error()}
		}
		if !found {
			return response{Error: fmt.Sprintf("schedule %q not found", input.ScheduleID)}
		}
		nextUTC, _, hasNext, err := schedule.NextOccurrence(task.ScheduleKind, task.ScheduleSpec, task.Timezone, time.Now().UTC())
		if err != nil || !hasNext {
			return response{Error: "schedule has no future occurrence to resume"}
		}
		ok, err := botStore.SetScheduledTaskEnabled(ctx, task.ID, true, nextUTC.Format(time.RFC3339Nano))
		if err != nil || !ok {
			return response{Error: "could not resume schedule"}
		}
		wake()
		return response{Message: "Schedule resumed: " + task.ID}
	case "schedule-delete":
		ok, err := botStore.DeleteScheduledTask(ctx, input.ScheduleID)
		if err != nil {
			return response{Error: err.Error()}
		}
		if !ok {
			return response{Error: fmt.Sprintf("schedule %q not found", input.ScheduleID)}
		}
		wake()
		return response{Message: "Schedule deleted: " + input.ScheduleID}
	case "schedule-runs":
		runs, err := botStore.ListScheduledRuns(ctx, input.ScheduleID, 20)
		if err != nil {
			return response{Error: err.Error()}
		}
		data, err := json.Marshal(runs)
		if err != nil {
			return response{Error: err.Error()}
		}
		return response{Message: string(data)}
	default:
		return response{Error: "unknown schedule operation"}
	}
}

func (s *server) create(input CreateInput) response {
	arguments := []string{"create", "--config", s.configPath, "--bot", input.ID, "--name", input.Name, "--username", strings.TrimPrefix(input.Username, "@"), "--provider", input.Provider}
	if input.Model != "" {
		arguments = append(arguments, "--model", input.Model)
	}
	if input.Workspace != "" {
		arguments = append(arguments, "--workspace", input.Workspace)
	}
	return s.runAdmin(arguments...)
}

func (s *server) delete(cfg config.Config, id string) response {
	if id == s.managerID {
		return response{Error: "a Manager Bot cannot delete itself"}
	}
	vault, err := credentials.Open(cfg.DataDir)
	if err != nil {
		return response{Error: err.Error()}
	}
	projects, err := config.Projects(vault)
	if err != nil {
		return response{Error: err.Error()}
	}
	for _, project := range projects {
		if project.Profile.ID == id {
			return s.runAdmin("delete", "--config", s.configPath, "--bot", id, "--telegram", "--confirm", project.Username)
		}
	}
	return response{Error: fmt.Sprintf("Bot %q is not managed by this Tgbot instance", id)}
}

func (s *server) runAdmin(arguments ...string) response {
	// Detach create/delete from turn cancellation so a /stop mid-RPC cannot
	// leave Telegram and the encrypted creation registry out of sync.
	runCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(runCtx, s.selfPath, arguments...)
	output, err := command.CombinedOutput()
	message := strings.TrimSpace(string(output))
	if err != nil {
		if message == "" {
			message = err.Error()
		}
		return response{Error: message}
	}
	return response{Message: message}
}

func wakeSupervisorSchedule(dataDir, botID string) {
	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return
	}
	socketPath := filepath.Join(absDir, "tgbot.sock")
	if len(socketPath) >= 90 {
		cacheDir, err := os.UserCacheDir()
		if err != nil {
			return
		}
		digest := sha256.Sum256([]byte(absDir))
		socketPath = filepath.Join(cacheDir, "tgbot", "control", hex.EncodeToString(digest[:12])+".sock")
	}
	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_ = json.NewEncoder(conn).Encode(struct {
		Command string
		BotID   string
	}{Command: "wake-schedule", BotID: botID})
}

func findBot(bots []config.BotConfig, id string) (config.BotConfig, bool) {
	for _, bot := range bots {
		if bot.ID == id {
			return bot, true
		}
	}
	return config.BotConfig{}, false
}

func write(connection net.Conn, result response) {
	_ = json.NewEncoder(connection).Encode(result)
}

func Execute(arguments []string, stdin io.Reader, stdout io.Writer) error {
	input, err := parseArguments(arguments, stdin)
	if err != nil {
		return err
	}
	socket := os.Getenv(socketEnvironment)
	if socket == "" {
		return errors.New("tgbot-manager is available only during an active Manager Bot task")
	}
	connection, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return fmt.Errorf("connect to Tgbot Manager tool: %w", err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(5 * time.Minute))
	if err := json.NewEncoder(connection).Encode(input); err != nil {
		return err
	}
	var result response
	if err := json.NewDecoder(bufio.NewReader(connection)).Decode(&result); err != nil {
		return err
	}
	if result.Error != "" {
		return errors.New(result.Error)
	}
	if input.Action == "list" {
		for _, bot := range result.Bots {
			if _, err := fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", bot.ID, bot.Name, bot.Provider, bot.Model); err != nil {
				return err
			}
		}
		if len(result.Bots) == 0 {
			_, err := io.WriteString(stdout, "No managed Bots.\n")
			return err
		}
		return nil
	}
	_, err = fmt.Fprintln(stdout, result.Message)
	return err
}

func readSkillStdin(stdin io.Reader) (string, error) {
	content, err := io.ReadAll(io.LimitReader(stdin, skill.MaxDocumentBytes+1))
	if err != nil {
		return "", err
	}
	if len(content) > skill.MaxDocumentBytes {
		return "", fmt.Errorf("Skill document exceeds %d bytes", skill.MaxDocumentBytes)
	}
	return string(content), nil
}

func parseArguments(arguments []string, stdin io.Reader) (request, error) {
	if len(arguments) == 0 {
		return request{}, errors.New(usage)
	}
	var parsed request
	matched := false

	root := &cobra.Command{
		Use:           "tgbot-manager",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)

	listCmd := &cobra.Command{
		Use:  "list",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			parsed = request{Action: "list"}
			matched = true
			return nil
		},
	}

	var createInput CreateInput
	createCmd := &cobra.Command{
		Use:  "create",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if createInput.ID == "" || createInput.Name == "" || createInput.Username == "" || createInput.Provider == "" {
				return errors.New("create requires --id, --name, --username, and --provider")
			}
			in := createInput
			parsed = request{Action: "create", Create: &in}
			matched = true
			return nil
		},
	}
	createCmd.Flags().StringVar(&createInput.ID, "id", "", "bot ID")
	createCmd.Flags().StringVar(&createInput.Name, "name", "", "display name")
	createCmd.Flags().StringVar(&createInput.Username, "username", "", "Telegram username")
	createCmd.Flags().StringVar(&createInput.Provider, "provider", "", "provider name")
	createCmd.Flags().StringVar(&createInput.Model, "model", "", "provider model")
	createCmd.Flags().StringVar(&createInput.Workspace, "workspace", "", "workspace path")

	deleteCmd := &cobra.Command{
		Use:  "delete <bot-id>",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			parsed = request{Action: "delete", BotID: args[0]}
			matched = true
			return nil
		},
	}

	mcpCmd := &cobra.Command{Use: "mcp"}
	mcpListCmd := &cobra.Command{
		Use:  "list <bot-id>",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			parsed = request{Action: "mcp-list", BotID: args[0]}
			matched = true
			return nil
		},
	}
	var mcpName, mcpCommand string
	var mcpArgs, mcpEnvs []string
	mcpAddCmd := &cobra.Command{
		Use:  "add <bot-id>",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if mcpName == "" || mcpCommand == "" {
				return errors.New("MCP add requires --name and --command")
			}
			srv := mcpserver.Server{Name: mcpName, Command: mcpCommand, Args: mcpArgs}
			for _, raw := range mcpEnvs {
				key, value, ok := strings.Cut(raw, "=")
				if !ok || key == "" {
					return errors.New("MCP environment entries must use KEY=VALUE")
				}
				if srv.Env == nil {
					srv.Env = make(map[string]string)
				}
				srv.Env[key] = value
			}
			parsed = request{Action: "mcp-add", BotID: args[0], Server: &srv}
			matched = true
			return nil
		},
	}
	mcpAddCmd.Flags().StringVar(&mcpName, "name", "", "MCP server name")
	mcpAddCmd.Flags().StringVar(&mcpCommand, "command", "", "MCP command")
	mcpAddCmd.Flags().StringArrayVar(&mcpArgs, "arg", nil, "command argument")
	mcpAddCmd.Flags().StringArrayVar(&mcpEnvs, "env", nil, "KEY=VALUE environment variable")

	mcpDeleteCmd := &cobra.Command{
		Use:  "delete <bot-id> <name>",
		Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			parsed = request{Action: "mcp-delete", BotID: args[0], Name: args[1]}
			matched = true
			return nil
		},
	}
	mcpCmd.AddCommand(mcpListCmd, mcpAddCmd, mcpDeleteCmd)

	skillCmd := &cobra.Command{Use: "skill"}
	skillGlobalCmd := &cobra.Command{Use: "global"}
	skillGlobalCmd.AddCommand(
		&cobra.Command{
			Use:  "list",
			Args: cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				parsed = request{Action: "global-skill-list"}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "add <name>",
			Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				content, err := readSkillStdin(stdin)
				if err != nil {
					return err
				}
				parsed = request{Action: "global-skill-add", Name: args[0], Content: content}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "update <name>",
			Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				content, err := readSkillStdin(stdin)
				if err != nil {
					return err
				}
				parsed = request{Action: "global-skill-update", Name: args[0], Content: content}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "delete <name>",
			Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: "global-skill-delete", Name: args[0]}
				matched = true
				return nil
			},
		},
	)
	skillCmd.AddCommand(
		skillGlobalCmd,
		&cobra.Command{
			Use:  "list <bot-id>",
			Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: "skill-list", BotID: args[0]}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "add <bot-id> <name>",
			Args: cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				content, err := readSkillStdin(stdin)
				if err != nil {
					return err
				}
				parsed = request{Action: "skill-add", BotID: args[0], Name: args[1], Content: content}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "update <bot-id> <name>",
			Args: cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				content, err := readSkillStdin(stdin)
				if err != nil {
					return err
				}
				parsed = request{Action: "skill-update", BotID: args[0], Name: args[1], Content: content}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "delete <bot-id> <name>",
			Args: cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: "skill-delete", BotID: args[0], Name: args[1]}
				matched = true
				return nil
			},
		},
	)

	scheduleCmd := &cobra.Command{Use: "schedule"}
	var schKind, schName, schAt, schDaily, schWeekly, schTime, schEvery, schTZ, schMisfire, schText, schPrompt string
	schCreateCmd := &cobra.Command{
		Use:  "create <bot-id>",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			rawKind := strings.ToLower(strings.TrimSpace(schKind))
			kind := ""
			switch rawKind {
			case "reminder":
				kind = "reminder"
			case "agent", "agent_turn":
				kind = "agent_turn"
			default:
				return errors.New("--kind must be reminder or agent")
			}
			if strings.TrimSpace(schName) == "" {
				return errors.New("--name is required")
			}
			payload := strings.TrimSpace(schText)
			if kind == "agent_turn" {
				payload = strings.TrimSpace(schPrompt)
				if payload == "" {
					payload = strings.TrimSpace(schText)
				}
			}
			if payload == "" {
				return errors.New("--text (for reminder) or --prompt (for agent) is required")
			}
			var scheduleKind, scheduleSpec string
			switch {
			case strings.TrimSpace(schAt) != "":
				scheduleKind, scheduleSpec = "once", strings.TrimSpace(schAt)
			case strings.TrimSpace(schDaily) != "":
				scheduleKind, scheduleSpec = "calendar", "daily "+strings.TrimSpace(schDaily)
			case strings.TrimSpace(schWeekly) != "":
				if strings.TrimSpace(schTime) == "" {
					return errors.New("--time HH:MM is required with --weekly")
				}
				scheduleKind, scheduleSpec = "calendar", "weekly "+strings.TrimSpace(schWeekly)+" "+strings.TrimSpace(schTime)
			case strings.TrimSpace(schEvery) != "":
				scheduleKind, scheduleSpec = "interval", strings.TrimSpace(schEvery)
			default:
				return errors.New("specify one of --at, --daily, --weekly --time, or --every")
			}
			parsed = request{
				Action: "schedule-create",
				BotID:  args[0],
				ScheduleCreate: &ScheduleCreateInput{
					Kind:          kind,
					Name:          strings.TrimSpace(schName),
					Payload:       payload,
					ScheduleKind:  scheduleKind,
					ScheduleSpec:  scheduleSpec,
					Timezone:      strings.TrimSpace(schTZ),
					MisfirePolicy: strings.TrimSpace(schMisfire),
				},
			}
			matched = true
			return nil
		},
	}
	schCreateCmd.Flags().StringVar(&schKind, "kind", "", "reminder or agent")
	schCreateCmd.Flags().StringVar(&schName, "name", "", "schedule name")
	schCreateCmd.Flags().StringVar(&schAt, "at", "", "one-time timestamp (RFC3339 or YYYY-MM-DD HH:MM)")
	schCreateCmd.Flags().StringVar(&schDaily, "daily", "", "daily time HH:MM")
	schCreateCmd.Flags().StringVar(&schWeekly, "weekly", "", "weekdays (e.g. Mon,Wed,Fri)")
	schCreateCmd.Flags().StringVar(&schTime, "time", "", "time HH:MM for --weekly")
	schCreateCmd.Flags().StringVar(&schEvery, "every", "", "interval duration (e.g. 30m, 2h)")
	schCreateCmd.Flags().StringVar(&schTZ, "timezone", "", "IANA timezone")
	schCreateCmd.Flags().StringVar(&schMisfire, "misfire", "run_once", "run_once or skip")
	schCreateCmd.Flags().StringVar(&schText, "text", "", "reminder text")
	schCreateCmd.Flags().StringVar(&schPrompt, "prompt", "", "agent prompt")

	scheduleCmd.AddCommand(
		&cobra.Command{
			Use:  "list <bot-id>",
			Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: "schedule-list", BotID: args[0]}
				matched = true
				return nil
			},
		},
		schCreateCmd,
		&cobra.Command{
			Use:  "pause <bot-id> <schedule-id>",
			Args: cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: "schedule-pause", BotID: args[0], ScheduleID: args[1]}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "resume <bot-id> <schedule-id>",
			Args: cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: "schedule-resume", BotID: args[0], ScheduleID: args[1]}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "delete <bot-id> <schedule-id>",
			Args: cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: "schedule-delete", BotID: args[0], ScheduleID: args[1]}
				matched = true
				return nil
			},
		},
		&cobra.Command{
			Use:  "runs <bot-id> <schedule-id>",
			Args: cobra.ExactArgs(2),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: "schedule-runs", BotID: args[0], ScheduleID: args[1]}
				matched = true
				return nil
			},
		},
	)

	root.AddCommand(listCmd, createCmd, deleteCmd, mcpCmd, skillCmd, scheduleCmd)
	root.SetArgs(arguments)
	if err := root.Execute(); err != nil {
		return request{}, err
	}
	if !matched {
		return request{}, errors.New(usage)
	}
	return parsed, nil
}

const usage = "usage: tgbot-manager list | create --id ID --name NAME --username USERNAME --provider PROVIDER [--model MODEL] [--workspace PATH] | delete <bot-id> | mcp list <bot-id> | mcp add <bot-id> --name NAME --command COMMAND [--arg ARG ...] [--env KEY=VALUE ...] | mcp delete <bot-id> <name> | skill global list | skill global add <name> | skill global update <name> | skill global delete <name> | skill list <bot-id> | skill add <bot-id> <name> | skill update <bot-id> <name> | skill delete <bot-id> <name> | schedule list <bot-id> | schedule create <bot-id> --kind reminder|agent --name NAME (--at TIME | --daily HH:MM | --weekly DAYS --time HH:MM | --every DUR) [--timezone TZ] [--misfire run_once|skip] (--text TEXT | --prompt PROMPT) | schedule pause|resume|delete|runs <bot-id> <schedule-id>"
