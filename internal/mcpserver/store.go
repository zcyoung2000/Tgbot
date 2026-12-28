package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var environmentNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Server struct {
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

type Store struct {
	path string
}

func NewStore(botDataDir string) *Store {
	return &Store{path: filepath.Join(botDataDir, "mcp-servers.json")}
}

func (s *Store) List() ([]Server, error) {
	servers, err := s.read()
	if err != nil {
		return nil, err
	}
	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	return servers, nil
}

func (s *Store) Add(server Server) error {
	if err := validate(server); err != nil {
		return err
	}
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	servers, err := s.read()
	if err != nil {
		return err
	}
	for _, existing := range servers {
		if existing.Name == server.Name {
			return fmt.Errorf("MCP server %q already exists", server.Name)
		}
	}
	servers = append(servers, server)
	return s.write(servers)
}

func (s *Store) Delete(name string) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	servers, err := s.read()
	if err != nil {
		return err
	}
	for i, server := range servers {
		if server.Name == name {
			servers = append(servers[:i], servers[i+1:]...)
			return s.write(servers)
		}
	}
	return fmt.Errorf("MCP server %q not found", name)
}

func (s *Store) lock() (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(filepath.Dir(s.path), ".mcp-servers.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func isBlockedEnvReference(name string) bool {
	switch name {
	case "TGBOT_API_ID", "TGBOT_API_HASH", "TGBOT_SEND_SOCKET", "TGBOT_SKILL_SOCKET", "TGBOT_MANAGER_SOCKET":
		return true
	default:
		return false
	}
}

func Resolve(servers []Server) ([]Server, error) {
	resolved := make([]Server, len(servers))
	for index, server := range servers {
		resolved[index] = server
		if server.Env == nil {
			continue
		}
		resolved[index].Env = make(map[string]string, len(server.Env))
		for key, value := range server.Env {
			if escaped, ok := strings.CutPrefix(value, "$$"); ok {
				resolved[index].Env[key] = "$" + escaped
				continue
			}
			var name string
			var reference bool
			if ref, ok := strings.CutPrefix(value, "@env:"); ok {
				if !environmentNamePattern.MatchString(ref) {
					return nil, fmt.Errorf("MCP server %q has an invalid environment variable reference", server.Name)
				}
				name, reference = ref, true
			} else if ref, ok := strings.CutPrefix(value, "$"); ok && environmentNamePattern.MatchString(ref) {
				name, reference = ref, true
			}
			if reference {
				if isBlockedEnvReference(name) {
					return nil, fmt.Errorf("MCP server %q cannot reference internal Tgbot environment variable %s", server.Name, name)
				}
				secret, exists := os.LookupEnv(name)
				if !exists {
					return nil, fmt.Errorf("MCP server %q requires environment variable %s", server.Name, name)
				}
				value = secret
			}
			resolved[index].Env[key] = value
		}
	}
	return resolved, nil
}

func (s *Store) read() ([]Server, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var servers []Server
	if err := json.Unmarshal(data, &servers); err != nil {
		return nil, fmt.Errorf("parse MCP server configuration: %w", err)
	}
	for _, server := range servers {
		if err := validate(server); err != nil {
			return nil, err
		}
	}
	return servers, nil
}

func (s *Store) write(servers []Server) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(servers, "", "  ")
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(s.path), ".mcp-servers-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), s.path)
}

func validate(server Server) error {
	if !namePattern.MatchString(server.Name) {
		return errors.New("MCP server name must contain only letters, numbers, underscores, or hyphens")
	}
	if strings.TrimSpace(server.Command) == "" || strings.ContainsRune(server.Command, 0) {
		return errors.New("MCP server command is required")
	}
	for _, argument := range server.Args {
		if strings.ContainsRune(argument, 0) {
			return errors.New("MCP server arguments must not contain NUL bytes")
		}
	}
	for key, value := range server.Env {
		if !environmentNamePattern.MatchString(key) || strings.ContainsRune(value, 0) {
			return errors.New("MCP environment variable names and values must be valid")
		}
	}
	return nil
}
