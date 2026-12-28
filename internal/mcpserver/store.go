package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"tgbot/internal/filelock"
)

const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
	TransportSSE   = "sse"

	MaskedValue = "[configured]"
)

var (
	namePattern            = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	environmentNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	inlineEnvRefPattern    = regexp.MustCompile(`@env:([A-Za-z_][A-Za-z0-9_]*)`)
)

type Server struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport,omitempty"` // "" or "stdio" | "http" | "sse"
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Disabled  bool              `json:"disabled,omitempty"`
}

func (s Server) NormalizedTransport() string {
	t := strings.ToLower(strings.TrimSpace(s.Transport))
	if t == "" {
		return TransportStdio
	}
	return t
}

type EnvCheck struct {
	Field   string `json:"field"` // "env" or "header"
	Key     string `json:"key"`
	EnvVar  string `json:"envVar"`
	Present bool   `json:"present"`
	Blocked bool   `json:"blocked,omitempty"`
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

func (s *Store) Get(name string) (Server, error) {
	servers, err := s.read()
	if err != nil {
		return Server{}, err
	}
	for _, srv := range servers {
		if srv.Name == name {
			return srv, nil
		}
	}
	return Server{}, os.ErrNotExist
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
	servers = append(servers, normalizeServer(server))
	return s.write(servers)
}

func (s *Store) Update(oldName string, server Server) error {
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
	idx := -1
	for i, existing := range servers {
		if existing.Name == oldName {
			idx = i
		} else if existing.Name == server.Name {
			return fmt.Errorf("MCP server %q already exists", server.Name)
		}
	}
	if idx < 0 {
		return fmt.Errorf("MCP server %q not found", oldName)
	}
	servers[idx] = normalizeServer(server)
	return s.write(servers)
}

func (s *Store) Upsert(server Server) (created bool, err error) {
	if err := validate(server); err != nil {
		return false, err
	}
	lock, err := s.lock()
	if err != nil {
		return false, err
	}
	defer lock.Close()
	servers, err := s.read()
	if err != nil {
		return false, err
	}
	norm := normalizeServer(server)
	for i, existing := range servers {
		if existing.Name == norm.Name {
			servers[i] = norm
			return false, s.write(servers)
		}
	}
	servers = append(servers, norm)
	return true, s.write(servers)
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

func (s *Store) lock() (io.Closer, error) {
	return filelock.Lock(filepath.Join(filepath.Dir(s.path), ".mcp-servers.lock"))
}

func normalizeServer(srv Server) Server {
	srv.Name = strings.TrimSpace(srv.Name)
	t := srv.NormalizedTransport()
	if t == TransportStdio {
		srv.Transport = ""
		srv.URL = ""
		srv.Headers = nil
	} else {
		srv.Transport = t
		srv.Command = ""
		srv.Args = nil
		srv.Env = nil
		srv.URL = strings.TrimSpace(srv.URL)
	}
	return srv
}

func isBlockedEnvReference(name string) bool {
	switch name {
	case "TGBOT_API_ID", "TGBOT_API_HASH", "TGBOT_SEND_SOCKET", "TGBOT_SKILL_SOCKET", "TGBOT_MANAGER_SOCKET", "TGBOT_SCHEDULE_SOCKET":
		return true
	default:
		return false
	}
}

func resolveEnvValue(serverName, value string) (string, error) {
	if escaped, ok := strings.CutPrefix(value, "$$"); ok {
		return "$" + escaped, nil
	}
	var name string
	var reference bool
	if ref, ok := strings.CutPrefix(value, "@env:"); ok {
		if !environmentNamePattern.MatchString(ref) {
			return "", fmt.Errorf("MCP server %q has an invalid environment variable reference", serverName)
		}
		name, reference = ref, true
	} else if ref, ok := strings.CutPrefix(value, "$"); ok && environmentNamePattern.MatchString(ref) {
		name, reference = ref, true
	}
	if reference {
		if isBlockedEnvReference(name) {
			return "", fmt.Errorf("MCP server %q cannot reference internal Tgbot environment variable %s", serverName, name)
		}
		secret, exists := os.LookupEnv(name)
		if !exists {
			return "", fmt.Errorf("MCP server %q requires environment variable %s", serverName, name)
		}
		return secret, nil
	}
	return value, nil
}

func resolveHeaderValue(serverName, value string) (string, error) {
	if escaped, ok := strings.CutPrefix(value, "$$"); ok {
		return "$" + escaped, nil
	}
	if ref, ok := strings.CutPrefix(value, "@env:"); ok {
		if !environmentNamePattern.MatchString(ref) {
			return "", fmt.Errorf("MCP server %q has an invalid environment variable reference", serverName)
		}
		return resolveNamedEnv(serverName, ref)
	}
	if ref, ok := strings.CutPrefix(value, "$"); ok && environmentNamePattern.MatchString(ref) {
		return resolveNamedEnv(serverName, ref)
	}
	if !strings.Contains(value, "@env:") {
		return value, nil
	}
	var resolveErr error
	replaced := inlineEnvRefPattern.ReplaceAllStringFunc(value, func(match string) string {
		if resolveErr != nil {
			return match
		}
		name := strings.TrimPrefix(match, "@env:")
		val, err := resolveNamedEnv(serverName, name)
		if err != nil {
			resolveErr = err
			return match
		}
		return val
	})
	if resolveErr != nil {
		return "", resolveErr
	}
	return replaced, nil
}

func resolveNamedEnv(serverName, name string) (string, error) {
	if isBlockedEnvReference(name) {
		return "", fmt.Errorf("MCP server %q cannot reference internal Tgbot environment variable %s", serverName, name)
	}
	secret, exists := os.LookupEnv(name)
	if !exists {
		return "", fmt.Errorf("MCP server %q requires environment variable %s", serverName, name)
	}
	return secret, nil
}

func Resolve(servers []Server) ([]Server, error) {
	resolved := make([]Server, len(servers))
	for index, server := range servers {
		resolved[index] = server
		if server.Env != nil {
			resolved[index].Env = make(map[string]string, len(server.Env))
			for key, value := range server.Env {
				out, err := resolveEnvValue(server.Name, value)
				if err != nil {
					return nil, err
				}
				resolved[index].Env[key] = out
			}
		}
		if server.Headers != nil {
			resolved[index].Headers = make(map[string]string, len(server.Headers))
			for key, value := range server.Headers {
				out, err := resolveHeaderValue(server.Name, value)
				if err != nil {
					return nil, err
				}
				resolved[index].Headers[key] = out
			}
		}
	}
	return resolved, nil
}

// CheckEnvRefs inspects @env:VAR and $VAR references in Env and Headers without returning secret values.
func CheckEnvRefs(srv Server) []EnvCheck {
	var checks []EnvCheck
	addRef := func(field, key, envVar string) {
		blocked := isBlockedEnvReference(envVar)
		present := false
		if !blocked {
			_, present = os.LookupEnv(envVar)
		}
		checks = append(checks, EnvCheck{
			Field:   field,
			Key:     key,
			EnvVar:  envVar,
			Present: present,
			Blocked: blocked,
		})
	}
	for key, value := range srv.Env {
		if strings.HasPrefix(value, "$$") {
			continue
		}
		if ref, ok := strings.CutPrefix(value, "@env:"); ok && environmentNamePattern.MatchString(ref) {
			addRef("env", key, ref)
		} else if ref, ok := strings.CutPrefix(value, "$"); ok && environmentNamePattern.MatchString(ref) {
			addRef("env", key, ref)
		}
	}
	for key, value := range srv.Headers {
		if strings.HasPrefix(value, "$$") {
			continue
		}
		if ref, ok := strings.CutPrefix(value, "@env:"); ok && environmentNamePattern.MatchString(ref) {
			addRef("header", key, ref)
			continue
		}
		if ref, ok := strings.CutPrefix(value, "$"); ok && environmentNamePattern.MatchString(ref) {
			addRef("header", key, ref)
			continue
		}
		matches := inlineEnvRefPattern.FindAllStringSubmatch(value, -1)
		for _, m := range matches {
			if len(m) == 2 {
				addRef("header", key, m[1])
			}
		}
	}
	sort.Slice(checks, func(i, j int) bool {
		if checks[i].Field != checks[j].Field {
			return checks[i].Field < checks[j].Field
		}
		if checks[i].Key != checks[j].Key {
			return checks[i].Key < checks[j].Key
		}
		return checks[i].EnvVar < checks[j].EnvVar
	})
	return checks
}

// IsEnvReference returns true when value references environment variable(s) without embedding a literal secret.
func IsEnvReference(val string) bool {
	trimmed := strings.TrimSpace(val)
	if ref, ok := strings.CutPrefix(trimmed, "@env:"); ok {
		return environmentNamePattern.MatchString(ref)
	}
	if ref, ok := strings.CutPrefix(trimmed, "$"); ok {
		return environmentNamePattern.MatchString(ref)
	}
	// Pure header pattern like "Bearer @env:GITHUB_TOKEN" or "Token @env:VAR"
	if scheme, rest, ok := strings.Cut(trimmed, " "); ok && scheme != "" {
		if ref, hasRef := strings.CutPrefix(strings.TrimSpace(rest), "@env:"); hasRef {
			return environmentNamePattern.MatchString(ref)
		}
	}
	return false
}

// MaskSecrets clones srv and replaces literal secret values with MaskedValue while keeping pure @env: references visible.
func MaskSecrets(srv Server) Server {
	out := srv
	if len(srv.Args) > 0 {
		out.Args = append([]string(nil), srv.Args...)
	}
	if len(srv.Env) > 0 {
		out.Env = make(map[string]string, len(srv.Env))
		for k, v := range srv.Env {
			if IsEnvReference(v) {
				out.Env[k] = v
			} else {
				out.Env[k] = MaskedValue
			}
		}
	}
	if len(srv.Headers) > 0 {
		out.Headers = make(map[string]string, len(srv.Headers))
		for k, v := range srv.Headers {
			if IsEnvReference(v) {
				out.Headers[k] = v
			} else {
				out.Headers[k] = MaskedValue
			}
		}
	}
	return out
}

// MergePreservedSecrets restores previous literal secrets whenever an update passes MaskedValue.
func MergePreservedSecrets(prev, next Server) Server {
	if len(next.Env) > 0 && len(prev.Env) > 0 {
		merged := make(map[string]string, len(next.Env))
		for k, v := range next.Env {
			if v == MaskedValue {
				if oldVal, ok := prev.Env[k]; ok {
					merged[k] = oldVal
					continue
				}
			}
			merged[k] = v
		}
		next.Env = merged
	}
	if len(next.Headers) > 0 && len(prev.Headers) > 0 {
		merged := make(map[string]string, len(next.Headers))
		for k, v := range next.Headers {
			if v == MaskedValue {
				if oldVal, ok := prev.Headers[k]; ok {
					merged[k] = oldVal
					continue
				}
			}
			merged[k] = v
		}
		next.Headers = merged
	}
	return next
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
	transport := server.NormalizedTransport()
	switch transport {
	case TransportStdio:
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
	case TransportHTTP, TransportSSE:
		rawURL := strings.TrimSpace(server.URL)
		if rawURL == "" || strings.ContainsAny(rawURL, "\x00\r\n") {
			return errors.New("MCP server URL is required for http/sse transport")
		}
		parsed, err := url.Parse(rawURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return errors.New("MCP server URL must be a valid http:// or https:// URL")
		}
		for key, value := range server.Headers {
			if strings.TrimSpace(key) == "" || strings.ContainsAny(key, ":\r\n\x00 \t") {
				return errors.New("MCP header names must be valid HTTP header names")
			}
			if strings.ContainsAny(value, "\r\n\x00") {
				return errors.New("MCP header values must not contain control newlines or NUL bytes")
			}
		}
	default:
		return fmt.Errorf("unsupported MCP transport %q (expected stdio, http, or sse)", server.Transport)
	}
	return nil
}
