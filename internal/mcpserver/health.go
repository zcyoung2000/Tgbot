package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"tgbot/internal/filelock"
)

const (
	HealthHealthy         = "healthy"
	HealthUnhealthy       = "unhealthy"
	HealthTimeout         = "timeout"
	healthyCacheTTL       = 6 * time.Hour
	failedCacheTTL        = 30 * time.Minute
	consecutiveTimeoutCap = 3
	defaultProbeTimeout   = 10 * time.Second
	maxStoredTools        = 100
	maxToolDescRunes      = 160
)

type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type HealthEntry struct {
	Name                string     `json:"name"`
	Fingerprint         string     `json:"fingerprint"`
	Status              string     `json:"status"` // healthy | unhealthy | timeout
	ToolCount           int        `json:"toolCount,omitempty"`
	Tools               []ToolInfo `json:"tools,omitempty"`
	LatencyMs           int64      `json:"latencyMs,omitempty"`
	Error               string     `json:"error,omitempty"`
	ConsecutiveTimeouts int        `json:"consecutiveTimeouts,omitempty"`
	Isolated            bool       `json:"isolated,omitempty"`
	Alerted             bool       `json:"alerted,omitempty"`
	CheckedAt           string     `json:"checkedAt"`
}

type HealthStore struct {
	path         string
	probeTimeout time.Duration
	nowFn        func() time.Time
}

func NewHealthStore(botDataDir string) *HealthStore {
	return &HealthStore{
		path:         filepath.Join(botDataDir, "mcp-health.json"),
		probeTimeout: defaultProbeTimeout,
		nowFn:        time.Now,
	}
}

func ServerFingerprint(srv Server) string {
	h := sha256.New()
	transport := srv.NormalizedTransport()
	_, _ = io.WriteString(h, transport+"\x00")
	if transport == TransportHTTP || transport == TransportSSE {
		_, _ = io.WriteString(h, strings.TrimSpace(srv.URL)+"\x00")
		keys := make([]string, 0, len(srv.Headers))
		for k := range srv.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			_, _ = io.WriteString(h, k+"="+srv.Headers[k]+"\x00")
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	_, _ = io.WriteString(h, srv.Command+"\x00")
	for _, a := range srv.Args {
		_, _ = io.WriteString(h, a+"\x00")
	}
	keys := make([]string, 0, len(srv.Env))
	for k := range srv.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = io.WriteString(h, k+"="+srv.Env[k]+"\x00")
	}
	if binPath, err := exec.LookPath(srv.Command); err == nil {
		_, _ = io.WriteString(h, binPath+"\x00")
		if info, statErr := os.Stat(binPath); statErr == nil {
			fmt.Fprintf(h, "%d:%d\x00", info.Size(), info.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (h *HealthStore) List() (map[string]HealthEntry, error) {
	return h.read()
}

// EvaluateForTurn returns only non-isolated MCP servers, any entries that just
// crossed into isolated state (and were not yet alerted), and the full health map.
func (h *HealthStore) EvaluateForTurn(ctx context.Context, resolved []Server) (active []Server, newlyIsolated []HealthEntry, all map[string]HealthEntry) {
	all, err := h.read()
	if err != nil {
		all = make(map[string]HealthEntry)
	}
	now := h.nowFn().UTC()
	changed := false
	for _, srv := range resolved {
		fp := ServerFingerprint(srv)
		entry, ok := all[srv.Name]
		fresh := false
		if ok && entry.Fingerprint == fp {
			if checked, parseErr := time.Parse(time.RFC3339Nano, entry.CheckedAt); parseErr == nil {
				ttl := failedCacheTTL
				if entry.Status == HealthHealthy {
					ttl = healthyCacheTTL
				}
				fresh = now.Sub(checked) < ttl
			}
		}
		if !fresh {
			prev := HealthEntry{}
			if ok && entry.Fingerprint == fp {
				prev = entry
			}
			entry = h.probeAndMerge(ctx, srv, fp, prev, now)
			all[srv.Name] = entry
			changed = true
		}
		if entry.Isolated {
			if !entry.Alerted {
				entry.Alerted = true
				all[srv.Name] = entry
				newlyIsolated = append(newlyIsolated, entry)
				changed = true
			}
			continue
		}
		active = append(active, srv)
	}
	if changed {
		_ = h.save(all)
	}
	return active, newlyIsolated, all
}

// ProbeOne runs an immediate probe for a single MCP server and persists the result.
func (h *HealthStore) ProbeOne(ctx context.Context, srv Server) HealthEntry {
	all, err := h.read()
	if err != nil {
		all = make(map[string]HealthEntry)
	}
	fp := ServerFingerprint(srv)
	now := h.nowFn().UTC()
	entry := h.probeAndMerge(ctx, srv, fp, HealthEntry{}, now)
	all[srv.Name] = entry
	_ = h.save(all)
	return entry
}

func (h *HealthStore) probeAndMerge(ctx context.Context, srv Server, fp string, prev HealthEntry, now time.Time) HealthEntry {
	timeout := h.probeTimeout
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	var entry HealthEntry
	switch srv.NormalizedTransport() {
	case TransportHTTP:
		entry = probeHTTP(probeCtx, srv)
	case TransportSSE:
		entry = probeSSE(probeCtx, srv)
	default:
		entry = probeStdio(probeCtx, srv)
	}
	entry.LatencyMs = time.Since(start).Milliseconds()
	entry.Name = srv.Name
	entry.Fingerprint = fp
	entry.CheckedAt = now.Format(time.RFC3339Nano)
	if entry.Status == HealthHealthy {
		entry.ConsecutiveTimeouts = 0
		entry.Isolated = false
		entry.Alerted = false
	} else if entry.Status == HealthTimeout {
		entry.ConsecutiveTimeouts = prev.ConsecutiveTimeouts + 1
		if entry.ConsecutiveTimeouts >= consecutiveTimeoutCap {
			entry.Isolated = true
			entry.Alerted = prev.Alerted
		}
	} else {
		entry.ConsecutiveTimeouts = 0
		entry.Isolated = true
		entry.Alerted = prev.Alerted
	}
	return entry
}

func probeStdio(ctx context.Context, srv Server) HealthEntry {
	if _, err := exec.LookPath(srv.Command); err != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("command %q not found", srv.Command)}
	}
	cmd := exec.CommandContext(ctx, srv.Command, srv.Args...)
	env := os.Environ()
	for k, v := range srv.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: err.Error()}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: err.Error()}
	}
	if err := cmd.Start(); err != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: err.Error()}
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	reader := bufio.NewReader(stdout)
	send := func(msg any) error {
		b, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		_, err = stdin.Write(append(b, '\n'))
		return err
	}
	readID := func(wantID int) (map[string]any, error) {
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return nil, err
			}
			var obj map[string]any
			if json.Unmarshal(line, &obj) != nil || obj == nil {
				continue
			}
			if id, ok := obj["id"].(float64); ok && int(id) == wantID {
				return obj, nil
			}
		}
	}

	if err := send(initializePayload()); err != nil {
		return probeError(ctx, err)
	}
	initResp, err := readID(1)
	if err != nil {
		return probeError(ctx, err)
	}
	if initResp["error"] != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("initialize error: %v", initResp["error"])}
	}
	_ = send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}})
	if err := send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}}); err != nil {
		return probeError(ctx, err)
	}
	toolsResp, err := readID(2)
	if err != nil {
		return probeError(ctx, err)
	}
	if toolsResp["error"] != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("tools/list error: %v", toolsResp["error"])}
	}
	count, tools := extractTools(toolsResp)
	return HealthEntry{Status: HealthHealthy, ToolCount: count, Tools: tools}
}

func probeHTTP(ctx context.Context, srv Server) HealthEntry {
	client := &http.Client{}
	var sessionID string
	post := func(payload any, wantID int) (map[string]any, error) {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range srv.Headers {
			req.Header.Set(k, v)
		}
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionID = sid
		}
		if resp.StatusCode >= 400 {
			snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			msg := strings.TrimSpace(string(snippet))
			if msg != "" {
				return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
			}
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if wantID == 0 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			return nil, nil
		}
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.Contains(ct, "text/event-stream") {
			return readSSEJSONRPC(resp.Body, wantID)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			return nil, err
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("invalid JSON response: %w", err)
		}
		return obj, nil
	}

	initResp, err := post(initializePayload(), 1)
	if err != nil {
		return probeError(ctx, err)
	}
	if initResp["error"] != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("initialize error: %v", initResp["error"])}
	}
	_, _ = post(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}}, 0)
	toolsResp, err := post(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}}, 2)
	if err != nil {
		return probeError(ctx, err)
	}
	if toolsResp["error"] != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("tools/list error: %v", toolsResp["error"])}
	}
	count, tools := extractTools(toolsResp)
	return HealthEntry{Status: HealthHealthy, ToolCount: count, Tools: tools}
}

func probeSSE(ctx context.Context, srv Server) HealthEntry {
	client := &http.Client{}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: err.Error()}
	}
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range srv.Headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return probeError(ctx, err)
	}
	if resp.StatusCode == http.StatusMethodNotAllowed {
		resp.Body.Close()
		return probeHTTP(ctx, srv)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(snippet))
		if msg != "" {
			return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, msg)}
		}
		return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}

	reader := bufio.NewReader(resp.Body)
	baseURL, err := url.Parse(srv.URL)
	if err != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: err.Error()}
	}
	endpoint := ""
	for endpoint == "" {
		eventName, data, readErr := readSSEEvent(reader)
		if readErr != nil {
			return probeError(ctx, readErr)
		}
		if eventName == "endpoint" && strings.TrimSpace(data) != "" {
			epURL, parseErr := url.Parse(strings.TrimSpace(data))
			if parseErr != nil {
				return HealthEntry{Status: HealthUnhealthy, Error: "invalid SSE endpoint URL"}
			}
			endpoint = baseURL.ResolveReference(epURL).String()
		}
	}

	post := func(payload any, wantID int) (map[string]any, error) {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		postReq.Header.Set("Content-Type", "application/json")
		for k, v := range srv.Headers {
			postReq.Header.Set(k, v)
		}
		postResp, err := client.Do(postReq)
		if err != nil {
			return nil, err
		}
		defer postResp.Body.Close()
		if postResp.StatusCode >= 400 {
			snippet, _ := io.ReadAll(io.LimitReader(postResp.Body, 512))
			msg := strings.TrimSpace(string(snippet))
			if msg != "" {
				return nil, fmt.Errorf("HTTP %d: %s", postResp.StatusCode, msg)
			}
			return nil, fmt.Errorf("HTTP %d", postResp.StatusCode)
		}
		raw, _ := io.ReadAll(io.LimitReader(postResp.Body, 2<<20))
		if wantID == 0 {
			return nil, nil
		}
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] == '{' {
			var obj map[string]any
			if json.Unmarshal(trimmed, &obj) == nil {
				if id, ok := obj["id"].(float64); ok && int(id) == wantID {
					return obj, nil
				}
			}
		}
		for {
			_, data, readErr := readSSEEvent(reader)
			if readErr != nil {
				return nil, readErr
			}
			var obj map[string]any
			if json.Unmarshal([]byte(data), &obj) != nil || obj == nil {
				continue
			}
			if id, ok := obj["id"].(float64); ok && int(id) == wantID {
				return obj, nil
			}
		}
	}

	initResp, err := post(initializePayload(), 1)
	if err != nil {
		return probeError(ctx, err)
	}
	if initResp["error"] != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("initialize error: %v", initResp["error"])}
	}
	_, _ = post(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}}, 0)
	toolsResp, err := post(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}}, 2)
	if err != nil {
		return probeError(ctx, err)
	}
	if toolsResp["error"] != nil {
		return HealthEntry{Status: HealthUnhealthy, Error: fmt.Sprintf("tools/list error: %v", toolsResp["error"])}
	}
	count, tools := extractTools(toolsResp)
	return HealthEntry{Status: HealthHealthy, ToolCount: count, Tools: tools}
}

func initializePayload() map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]string{"name": "tgbot-probe", "version": "1"},
		},
	}
}

func readSSEEvent(reader *bufio.Reader) (eventName, data string, err error) {
	var dataLines []string
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && len(line) == 0 {
			if errors.Is(readErr, io.EOF) && (eventName != "" || len(dataLines) > 0) {
				return eventName, strings.Join(dataLines, "\n"), nil
			}
			return "", "", readErr
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if eventName != "" || len(dataLines) > 0 {
				return eventName, strings.Join(dataLines, "\n"), nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if after, ok := strings.CutPrefix(line, "event:"); ok {
			eventName = strings.TrimSpace(after)
		} else if after, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(after))
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) && (eventName != "" || len(dataLines) > 0) {
				return eventName, strings.Join(dataLines, "\n"), nil
			}
			return "", "", readErr
		}
	}
}

func readSSEJSONRPC(body io.Reader, wantID int) (map[string]any, error) {
	reader := bufio.NewReader(io.LimitReader(body, 2<<20))
	for {
		_, data, err := readSSEEvent(reader)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(data) == "" {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(data), &obj) != nil || obj == nil {
			continue
		}
		if id, ok := obj["id"].(float64); ok && int(id) == wantID {
			return obj, nil
		}
	}
}

func extractTools(toolsResp map[string]any) (int, []ToolInfo) {
	res, ok := toolsResp["result"].(map[string]any)
	if !ok {
		return 0, nil
	}
	rawTools, ok := res["tools"].([]any)
	if !ok {
		return 0, nil
	}
	count := len(rawTools)
	limit := min(count, maxStoredTools)
	tools := make([]ToolInfo, 0, limit)
	for i := range limit {
		item, ok := rawTools[i].(map[string]any)
		if !ok {
			continue
		}
		name, _ := item["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		desc, _ := item["description"].(string)
		desc = truncateOneLine(desc, maxToolDescRunes)
		tools = append(tools, ToolInfo{Name: name, Description: desc})
	}
	return count, tools
}

func truncateOneLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func probeError(ctx context.Context, err error) HealthEntry {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return HealthEntry{Status: HealthTimeout, Error: "probe timed out"}
	}
	return HealthEntry{Status: HealthUnhealthy, Error: strings.TrimSpace(err.Error())}
}

func (h *HealthStore) lock() (io.Closer, error) {
	return filelock.Lock(filepath.Join(filepath.Dir(h.path), ".mcp-health.lock"))
}

func (h *HealthStore) read() (map[string]HealthEntry, error) {
	data, err := os.ReadFile(h.path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]HealthEntry), nil
	}
	if err != nil {
		return nil, err
	}
	var out map[string]HealthEntry
	if err := json.Unmarshal(data, &out); err != nil {
		return make(map[string]HealthEntry), nil
	}
	if out == nil {
		out = make(map[string]HealthEntry)
	}
	return out, nil
}

func (h *HealthStore) save(entries map[string]HealthEntry) error {
	if err := os.MkdirAll(filepath.Dir(h.path), 0o700); err != nil {
		return err
	}
	lock, err := h.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(h.path), ".mcp-health-*")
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
	return os.Rename(tmp.Name(), h.path)
}
