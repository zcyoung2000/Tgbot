package managerbot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/mcpserver"
	"tgbot/internal/skill"
)

const socketEnvironment = "TGBOT_MANAGER_SOCKET"
const maxRequestBytes = 512 * 1024

type CreateInput struct {
	ID, Name, Username, Provider, Model, Workspace string
}

type request struct {
	Action  string            `json:"action"`
	BotID   string            `json:"botId,omitempty"`
	Create  *CreateInput      `json:"create,omitempty"`
	Server  *mcpserver.Server `json:"server,omitempty"`
	Name    string            `json:"name,omitempty"`
	Content string            `json:"content,omitempty"`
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
	dataRoot   string
	managerID  string
	selfPath   string
}

func Start(ctx context.Context, configPath, dataRoot, managerID string) (string, func(), error) {
	if configPath == "" {
		return "", nil, errors.New("manager Bot requires the active Tgbot config path")
	}
	directory, err := os.MkdirTemp("", "tgbot-manager-")
	if err != nil {
		return "", nil, err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	socket := filepath.Join(directory, "manager.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	selfPath, err := os.Executable()
	if err != nil {
		_ = listener.Close()
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	service := &server{ctx: ctx, configPath: configPath, dataRoot: dataRoot, managerID: managerID, selfPath: selfPath}
	done := make(chan struct{})
	stopWatch := make(chan struct{})
	go func() {
		defer close(done)
		go func() {
			select {
			case <-ctx.Done():
				_ = listener.Close()
			case <-stopWatch:
			}
		}()
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			service.handle(connection)
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(stopWatch)
			_ = listener.Close()
			<-done
			_ = os.RemoveAll(directory)
		})
	}
	return socket, stop, nil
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
	case "mcp-list", "mcp-add", "mcp-delete", "skill-list", "skill-add", "skill-update", "skill-delete":
		target, ok := findBot(cfg.Bots, input.BotID)
		if !ok {
			return response{Error: fmt.Sprintf("unknown Bot %q", input.BotID)}
		}
		if target.ID == s.managerID {
			return response{Error: "Manager operations can target only other Bots"}
		}
		store := mcpserver.NewStore(target.DataPath(cfg.DataDir))
		switch input.Action {
		case "mcp-list":
			servers, err := store.List()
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
			if err := store.Add(*input.Server); err != nil {
				return response{Error: err.Error()}
			}
			return response{Message: "MCP server added to Bot " + input.BotID}
		default:
			if input.Action == "mcp-delete" {
				if err := store.Delete(input.Name); err != nil {
					return response{Error: err.Error()}
				}
				return response{Message: "MCP server removed from Bot " + input.BotID}
			}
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
	command := exec.CommandContext(s.ctx, s.selfPath, arguments...)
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

func parseArguments(arguments []string, stdin io.Reader) (request, error) {
	if len(arguments) == 0 {
		return request{}, errors.New(usage)
	}
	switch arguments[0] {
	case "list":
		if len(arguments) != 1 {
			return request{}, errors.New(usage)
		}
		return request{Action: "list"}, nil
	case "create":
		input, err := parseCreate(arguments[1:])
		if err != nil {
			return request{}, err
		}
		return request{Action: "create", Create: &input}, nil
	case "delete":
		if len(arguments) != 2 {
			return request{}, errors.New(usage)
		}
		return request{Action: "delete", BotID: arguments[1]}, nil
	case "mcp":
		if len(arguments) < 3 {
			return request{}, errors.New(usage)
		}
		input := request{BotID: arguments[2]}
		switch arguments[1] {
		case "list":
			if len(arguments) != 3 {
				return request{}, errors.New(usage)
			}
			input.Action = "mcp-list"
		case "add":
			server, err := parseMCP(arguments[3:])
			if err != nil {
				return request{}, err
			}
			input.Action, input.Server = "mcp-add", &server
		case "delete":
			if len(arguments) != 4 {
				return request{}, errors.New(usage)
			}
			input.Action, input.Name = "mcp-delete", arguments[3]
		default:
			return request{}, errors.New(usage)
		}
		return input, nil
	case "skill":
		if len(arguments) >= 3 && arguments[1] == "global" {
			input := request{}
			switch arguments[2] {
			case "list":
				if len(arguments) != 3 {
					return request{}, errors.New(usage)
				}
				input.Action = "global-skill-list"
			case "add", "update":
				if len(arguments) != 4 {
					return request{}, errors.New(usage)
				}
				content, err := io.ReadAll(io.LimitReader(stdin, skill.MaxDocumentBytes+1))
				if err != nil {
					return request{}, err
				}
				if len(content) > skill.MaxDocumentBytes {
					return request{}, fmt.Errorf("Skill document exceeds %d bytes", skill.MaxDocumentBytes)
				}
				input.Action, input.Name, input.Content = "global-skill-"+arguments[2], arguments[3], string(content)
			case "delete":
				if len(arguments) != 4 {
					return request{}, errors.New(usage)
				}
				input.Action, input.Name = "global-skill-delete", arguments[3]
			default:
				return request{}, errors.New(usage)
			}
			return input, nil
		}
		if len(arguments) < 3 {
			return request{}, errors.New(usage)
		}
		input := request{BotID: arguments[2]}
		switch arguments[1] {
		case "list":
			if len(arguments) != 3 {
				return request{}, errors.New(usage)
			}
			input.Action = "skill-list"
		case "add", "update":
			if len(arguments) != 4 {
				return request{}, errors.New(usage)
			}
			content, err := io.ReadAll(io.LimitReader(stdin, skill.MaxDocumentBytes+1))
			if err != nil {
				return request{}, err
			}
			if len(content) > skill.MaxDocumentBytes {
				return request{}, fmt.Errorf("Skill document exceeds %d bytes", skill.MaxDocumentBytes)
			}
			input.Name, input.Content = arguments[3], string(content)
			input.Action = "skill-" + arguments[1]
		case "delete":
			if len(arguments) != 4 {
				return request{}, errors.New(usage)
			}
			input.Action, input.Name = "skill-delete", arguments[3]
		default:
			return request{}, errors.New(usage)
		}
		return input, nil
	default:
		return request{}, errors.New(usage)
	}
}

func parseCreate(arguments []string) (CreateInput, error) {
	values, err := parseFlags(arguments, map[string]bool{"id": true, "name": true, "username": true, "provider": true, "model": true, "workspace": true})
	if err != nil {
		return CreateInput{}, err
	}
	input := CreateInput{ID: values["id"], Name: values["name"], Username: values["username"], Provider: values["provider"], Model: values["model"], Workspace: values["workspace"]}
	if input.ID == "" || input.Name == "" || input.Username == "" || input.Provider == "" {
		return CreateInput{}, errors.New("create requires --id, --name, --username, and --provider")
	}
	return input, nil
}

func parseMCP(arguments []string) (mcpserver.Server, error) {
	values, err := parseFlags(arguments, map[string]bool{"name": true, "command": true, "arg": false, "env": false})
	if err != nil {
		return mcpserver.Server{}, err
	}
	server := mcpserver.Server{Name: values["name"], Command: values["command"]}
	if server.Name == "" || server.Command == "" {
		return mcpserver.Server{}, errors.New("MCP add requires --name and --command")
	}
	server.Args = append(server.Args, repeatedValues(arguments, "arg")...)
	for _, raw := range repeatedValues(arguments, "env") {
		key, value, ok := strings.Cut(raw, "=")
		if !ok || key == "" {
			return mcpserver.Server{}, errors.New("MCP environment entries must use KEY=VALUE")
		}
		if server.Env == nil {
			server.Env = make(map[string]string)
		}
		server.Env[key] = value
	}
	return server, nil
}

func parseFlags(arguments []string, accepted map[string]bool) (map[string]string, error) {
	values := make(map[string]string)
	for i := 0; i < len(arguments); i++ {
		raw := strings.TrimPrefix(arguments[i], "--")
		if raw == arguments[i] {
			return nil, errors.New(usage)
		}
		key, inlineValue, inline := strings.Cut(raw, "=")
		singleValue, ok := accepted[key]
		if !ok {
			return nil, fmt.Errorf("unknown option --%s", key)
		}
		if !singleValue {
			if !inline {
				if i+1 >= len(arguments) {
					return nil, errors.New(usage)
				}
				i++
			}
			continue
		}
		var value string
		if inline {
			value = inlineValue
		} else {
			if i+1 >= len(arguments) {
				return nil, errors.New(usage)
			}
			i++
			value = arguments[i]
		}
		values[key] = value
	}
	return values, nil
}

func repeatedValues(arguments []string, name string) []string {
	var values []string
	for i := 0; i < len(arguments); i++ {
		if !strings.HasPrefix(arguments[i], "--") {
			continue
		}
		key, value, hasValue := strings.Cut(strings.TrimPrefix(arguments[i], "--"), "=")
		if !hasValue && i+1 < len(arguments) {
			i++
			value = arguments[i]
		}
		if key == name {
			values = append(values, value)
		}
	}
	return values
}

const usage = "usage: tgbot-manager list | create --id ID --name NAME --username USERNAME --provider PROVIDER [--model MODEL] [--workspace PATH] | delete <bot-id> | mcp list <bot-id> | mcp add <bot-id> --name NAME --command COMMAND [--arg ARG ...] [--env KEY=VALUE ...] | mcp delete <bot-id> <name> | skill global list | skill global add <name> | skill global update <name> | skill global delete <name> | skill list <bot-id> | skill add <bot-id> <name> | skill update <bot-id> <name> | skill delete <bot-id> <name>"
