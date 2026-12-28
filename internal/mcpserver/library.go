package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"tgbot/internal/filelock"
)

type DisabledStore struct {
	path string
}

func NewDisabledStore(botDataDir string) *DisabledStore {
	return &DisabledStore{path: filepath.Join(botDataDir, "disabled-mcp.json")}
}

func (d *DisabledStore) Load() (map[string]bool, error) {
	data, err := os.ReadFile(d.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		return map[string]bool{}, nil
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		if n != "" {
			out[n] = true
		}
	}
	return out, nil
}

func (d *DisabledStore) SetEnabled(name string, enabled bool) error {
	if !namePattern.MatchString(name) {
		return errors.New("MCP server name must contain only letters, numbers, underscores, or hyphens")
	}
	if err := os.MkdirAll(filepath.Dir(d.path), 0o700); err != nil {
		return err
	}
	lock, err := filelock.Lock(filepath.Join(filepath.Dir(d.path), ".disabled-mcp.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := d.Load()
	if err != nil {
		return err
	}
	if enabled {
		delete(current, name)
	} else {
		current[name] = true
	}
	names := make([]string, 0, len(current))
	for n := range current {
		names = append(names, n)
	}
	sort.Strings(names)
	data, err := json.MarshalIndent(names, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(d.path), ".disabled-mcp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), d.path)
}

type ServerEntry struct {
	Server
	Source          string `json:"source"`
	OverridesGlobal bool   `json:"overridesGlobal,omitempty"`
}

// Library combines Global and Bot-private MCP stores. Bot-private servers override
// Global servers with the same name.
type Library struct {
	Global   *Store
	Local    *Store
	Disabled map[string]bool
}

func NewLibrary(global, local *Store, disabled map[string]bool) *Library {
	return &Library{Global: global, Local: local, Disabled: disabled}
}

func (l *Library) List() ([]ServerEntry, error) {
	merged := make(map[string]ServerEntry)
	globalNames := make(map[string]bool)
	if l.Global != nil {
		servers, err := l.Global.List()
		if err != nil {
			return nil, err
		}
		for _, srv := range servers {
			globalNames[srv.Name] = true
			merged[srv.Name] = ServerEntry{Server: srv, Source: "global"}
		}
	}
	if l.Local != nil {
		servers, err := l.Local.List()
		if err != nil {
			return nil, err
		}
		for _, srv := range servers {
			merged[srv.Name] = ServerEntry{
				Server:          srv,
				Source:          "bot",
				OverridesGlobal: globalNames[srv.Name],
			}
		}
	}
	out := make([]ServerEntry, 0, len(merged))
	for _, entry := range merged {
		entry.Disabled = entry.Disabled || l.Disabled[entry.Name]
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (l *Library) ListEnabled() ([]Server, error) {
	entries, err := l.List()
	if err != nil {
		return nil, err
	}
	out := make([]Server, 0, len(entries))
	for _, entry := range entries {
		if !entry.Disabled {
			out = append(out, entry.Server)
		}
	}
	return out, nil
}

func (l *Library) Get(name string) (ServerEntry, error) {
	hasGlobal := false
	var globalSrv Server
	if l.Global != nil {
		if g, err := l.Global.Get(name); err == nil {
			hasGlobal = true
			globalSrv = g
		} else if !errors.Is(err, os.ErrNotExist) {
			return ServerEntry{}, err
		}
	}
	if l.Local != nil {
		if localSrv, err := l.Local.Get(name); err == nil {
			localSrv.Disabled = localSrv.Disabled || l.Disabled[localSrv.Name]
			return ServerEntry{
				Server:          localSrv,
				Source:          "bot",
				OverridesGlobal: hasGlobal,
			}, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return ServerEntry{}, err
		}
	}
	if hasGlobal {
		globalSrv.Disabled = globalSrv.Disabled || l.Disabled[globalSrv.Name]
		return ServerEntry{Server: globalSrv, Source: "global"}, nil
	}
	return ServerEntry{}, os.ErrNotExist
}

type rawImportServer struct {
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	Transport   string            `json:"transport"`
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers"`
	HTTPHeaders map[string]string `json:"http_headers"`
	Disabled    bool              `json:"disabled"`
}

func convertRawImport(name string, raw rawImportServer) (Server, error) {
	if strings.TrimSpace(name) == "" {
		name = raw.Name
	}
	name = strings.TrimSpace(name)
	t := strings.ToLower(strings.TrimSpace(raw.Transport))
	if t == "" {
		t = strings.ToLower(strings.TrimSpace(raw.Type))
	}
	switch t {
	case "streamablehttp", "streamable-http", "streamable_http", "http":
		t = TransportHTTP
	case "sse":
		t = TransportSSE
	case "", "stdio":
		if strings.TrimSpace(raw.URL) != "" && t == "" {
			if parsed, err := url.Parse(strings.TrimSpace(raw.URL)); err == nil && strings.HasSuffix(strings.ToLower(parsed.Path), "/sse") {
				t = TransportSSE
			} else {
				t = TransportHTTP
			}
		} else {
			t = TransportStdio
		}
	}
	headers := raw.Headers
	if len(headers) == 0 && len(raw.HTTPHeaders) > 0 {
		headers = raw.HTTPHeaders
	}
	srv := Server{
		Name:      name,
		Transport: t,
		Command:   strings.TrimSpace(raw.Command),
		Args:      raw.Args,
		Env:       raw.Env,
		URL:       strings.TrimSpace(raw.URL),
		Headers:   headers,
		Disabled:  raw.Disabled,
	}
	if err := validate(srv); err != nil {
		return Server{}, fmt.Errorf("server %q: %w", name, err)
	}
	return normalizeServer(srv), nil
}

// ParseImportJSON parses Claude Desktop/Cursor {"mcpServers": {...}},
// VS Code {"servers": {...}}, a JSON array of servers, or a single server object.
func ParseImportJSON(raw string) ([]Server, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("JSON input is empty")
	}
	var result []Server
	if strings.HasPrefix(trimmed, "[") {
		var list []rawImportServer
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil, fmt.Errorf("invalid MCP server array JSON: %w", err)
		}
		if len(list) == 0 {
			return nil, errors.New("no MCP servers found in JSON array")
		}
		for _, item := range list {
			srv, err := convertRawImport(item.Name, item)
			if err != nil {
				return nil, err
			}
			result = append(result, srv)
		}
	} else {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
			return nil, fmt.Errorf("invalid MCP JSON: %w", err)
		}
		var mapRaw json.RawMessage
		if m, ok := obj["mcpServers"]; ok {
			mapRaw = m
		} else if m, ok := obj["servers"]; ok {
			mapRaw = m
		}
		if len(mapRaw) > 0 {
			var entries map[string]rawImportServer
			if err := json.Unmarshal(mapRaw, &entries); err != nil {
				return nil, fmt.Errorf("invalid mcpServers map: %w", err)
			}
			if len(entries) == 0 {
				return nil, errors.New("no MCP servers found in JSON")
			}
			for name, item := range entries {
				srv, err := convertRawImport(name, item)
				if err != nil {
					return nil, err
				}
				result = append(result, srv)
			}
		} else {
			var single rawImportServer
			if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
				return nil, fmt.Errorf("invalid MCP server JSON: %w", err)
			}
			srv, err := convertRawImport(single.Name, single)
			if err != nil {
				return nil, err
			}
			result = append(result, srv)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}
