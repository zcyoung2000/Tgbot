package webapp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tgbot/internal/bot"
	"tgbot/internal/config"
	"tgbot/internal/provider"
	"tgbot/internal/store"
)

func signInitData(token string, user TelegramUser, authDate time.Time) string {
	userBytes, _ := json.Marshal(user)
	vals := url.Values{}
	vals.Set("auth_date", strconv.FormatInt(authDate.Unix(), 10))
	vals.Set("query_id", "q1")
	vals.Set("user", string(userBytes))

	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+vals.Get(k))
	}
	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secretMAC.Write([]byte(token))
	checkMAC := hmac.New(sha256.New, secretMAC.Sum(nil))
	checkMAC.Write([]byte(strings.Join(lines, "\n")))
	vals.Set("hash", hex.EncodeToString(checkMAC.Sum(nil)))
	return vals.Encode()
}

type fakeHandle struct {
	mu           sync.Mutex
	cfg          config.BotConfig
	dataDir      string
	serviceDir   string
	st           *store.Store
	providerName string
	model        string
	sentFiles    []string
	stopped      bool
	reloaded     bool
	subs         map[chan bot.LiveEvent]struct{}
}

func (f *fakeHandle) Snapshot(context.Context) bot.BotSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bot.BotSnapshot{
		ID: f.cfg.ID, Name: f.cfg.Name, Soul: f.cfg.Soul, Workspace: f.cfg.Workspace,
		Provider: f.providerName, ProviderDisplay: f.providerName, Model: f.model,
		Manager: f.cfg.Manager, Timezone: "UTC", TurnTimeout: "30m0s",
		InstalledProviders: []string{"codex", "pi"},
	}
}
func (f *fakeHandle) ModelsCatalog(context.Context, string, string) ([]provider.Model, error) {
	return []provider.Model{{ID: "m1", Name: "Model One"}}, nil
}
func (f *fakeHandle) SwitchProviderAndAccount(_ context.Context, target, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.providerName = target
	return "switched to " + target, nil
}
func (f *fakeHandle) SetModelOverride(_ context.Context, _, _, model string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.model = model
	return nil
}
func (f *fakeHandle) StopActiveJob() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	return true
}
func (f *fakeHandle) SendWorkspaceFileToOwner(_ context.Context, relPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentFiles = append(f.sentFiles, relPath)
	return nil
}
func (f *fakeHandle) RetryUndeliveredNow(context.Context) {}
func (f *fakeHandle) ClearConversationState(context.Context, bool) (string, error) {
	return "cleared", nil
}
func (f *fakeHandle) WakeScheduler() {}
func (f *fakeHandle) SubscribeEvents() (<-chan bot.LiveEvent, func()) {
	ch := make(chan bot.LiveEvent, 8)
	f.mu.Lock()
	if f.subs == nil {
		f.subs = make(map[chan bot.LiveEvent]struct{})
	}
	f.subs[ch] = struct{}{}
	f.mu.Unlock()
	return ch, func() {
		f.mu.Lock()
		if _, ok := f.subs[ch]; ok {
			delete(f.subs, ch)
			close(ch)
		}
		f.mu.Unlock()
	}
}
func (f *fakeHandle) emit(ev bot.LiveEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for ch := range f.subs {
		ch <- ev
	}
}
func (f *fakeHandle) Store() *store.Store      { return f.st }
func (f *fakeHandle) DataDir() string          { return f.dataDir }
func (f *fakeHandle) ServiceDataDir() string   { return f.serviceDir }
func (f *fakeHandle) Workspace() string        { return f.cfg.Workspace }
func (f *fakeHandle) Config() config.BotConfig { return f.cfg }

type fakeBackend struct {
	dataDir    string
	configPath string
	bots       map[string]*fakeHandle
	tokens     map[string]string
	soulSaves  map[string]string
}

func (b *fakeBackend) DataDir() string    { return b.dataDir }
func (b *fakeBackend) ConfigPath() string { return b.configPath }
func (b *fakeBackend) BotAuthInfo(botID string) (string, int64, bool, bool) {
	h, ok := b.bots[botID]
	if !ok {
		return "", 0, false, false
	}
	return b.tokens[botID], h.cfg.OwnerID, h.cfg.Manager, true
}
func (b *fakeBackend) BotHandle(botID string) (BotHandle, bool) {
	h, ok := b.bots[botID]
	return h, ok
}
func (b *fakeBackend) ListBots() []BotSummary {
	out := make([]BotSummary, 0, len(b.bots))
	for _, h := range b.bots {
		out = append(out, BotSummary{ID: h.cfg.ID, Name: h.cfg.Name, State: "running", Provider: h.providerName, Manager: h.cfg.Manager, OwnerID: h.cfg.OwnerID})
	}
	return out
}
func (b *fakeBackend) StopBot(id string) error {
	if _, ok := b.bots[id]; !ok {
		return errors.New("unknown bot")
	}
	return nil
}
func (b *fakeBackend) RestartBot(id string) error {
	if _, ok := b.bots[id]; !ok {
		return errors.New("unknown bot")
	}
	return nil
}
func (b *fakeBackend) Reload() error { return nil }
func (b *fakeBackend) UpdateBotSoul(botID, soul string) error {
	h, ok := b.bots[botID]
	if !ok {
		return errors.New("unknown bot")
	}
	h.cfg.Soul = soul
	b.soulSaves[botID] = soul
	return nil
}

func newTestServer(t *testing.T) (*Server, *httptest.Server, *fakeBackend) {
	t.Helper()
	root := t.TempDir()
	ws1 := filepath.Join(root, "ws1")
	ws2 := filepath.Join(root, "ws2")
	d1 := filepath.Join(root, "bots", "dev")
	d2 := filepath.Join(root, "bots", "mgr")
	for _, dir := range []string{ws1, ws2, d1, d2} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws1, "notes.md"), []byte("hello workspace"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws1, "bin.dat"), []byte{0xff, 0xfe, 0x00, 0x01}, 0o600); err != nil {
		t.Fatal(err)
	}
	st1, err := store.Open(d1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st1.Close() })
	st2, err := store.Open(d2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	cfgPath := filepath.Join(root, "bots.json")
	if err := os.WriteFile(cfgPath, []byte(`{"dataDir":"`+root+`","bots":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{
		dataDir:    root,
		configPath: cfgPath,
		tokens:     map[string]string{"dev": "100:dev-token", "mgr": "200:mgr-token"},
		soulSaves:  make(map[string]string),
		bots: map[string]*fakeHandle{
			"dev": {cfg: config.BotConfig{ID: "dev", Name: "Dev", OwnerID: 42, Provider: "codex", Workspace: ws1, Soul: "Initial soul"}, dataDir: d1, serviceDir: root, st: st1, providerName: "codex"},
			"mgr": {cfg: config.BotConfig{ID: "mgr", Name: "Manager", OwnerID: 42, Provider: "pi", Workspace: ws2, Manager: true}, dataDir: d2, serviceDir: root, st: st2, providerName: "pi"},
		},
	}
	srv := NewServer(backend)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, backend
}

func authFor(t *testing.T, ts *httptest.Server, botID, token string, user TelegramUser) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{
		"botId":    botID,
		"initData": signInitData(token, user, time.Now()),
	})
	resp, err := http.Post(ts.URL+"/api/auth", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("auth status = %d", resp.StatusCode)
	}
	var out Session
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Token
}

func doJSON(t *testing.T, method, url, token string, body any) *http.Response {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestVerifyInitDataSecurityChecks(t *testing.T) {
	now := time.Unix(1700000000, 0)
	token := "123:secret"
	valid := signInitData(token, TelegramUser{ID: 42, Username: "owner", LanguageCode: "zh-hans"}, now)
	u, err := VerifyInitData(valid, token, now.Add(time.Minute), InitDataMaxAge)
	if err != nil || u.ID != 42 || u.LanguageCode != "zh-hans" {
		t.Fatalf("VerifyInitData valid = %+v, %v", u, err)
	}
	if _, err := VerifyInitData(valid, "999:wrong", now, InitDataMaxAge); err == nil {
		t.Fatal("accepted initData signed with wrong token")
	}
	if _, err := VerifyInitData(valid, token, now.Add(10*time.Minute), InitDataMaxAge); err == nil {
		t.Fatal("accepted expired initData")
	}
	if _, err := VerifyInitData(valid+"x", token, now, InitDataMaxAge); err == nil {
		t.Fatal("accepted tampered initData")
	}
}

func TestStaticAssetsContainNoEmoji(t *testing.T) {
	err := fs.WalkDir(staticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(staticFS, path)
		if err != nil {
			return err
		}
		for _, r := range string(data) {
			if (r >= 0x1F300 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) || r == 0xFE0F {
				t.Errorf("found emoji rune U+%04X in %s", r, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWebAppAuthIsolationAndEndpoints(t *testing.T) {
	_, ts, backend := newTestServer(t)

	// Non-owner rejected.
	badBody, _ := json.Marshal(map[string]string{
		"botId":    "dev",
		"initData": signInitData("100:dev-token", TelegramUser{ID: 999}, time.Now()),
	})
	resp, err := http.Post(ts.URL+"/api/auth", "application/json", bytes.NewReader(badBody))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner auth status = %d, want 403", resp.StatusCode)
	}

	devToken := authFor(t, ts, "dev", "100:dev-token", TelegramUser{ID: 42})
	mgrToken := authFor(t, ts, "mgr", "200:mgr-token", TelegramUser{ID: 42})

	// Non-manager cannot access another bot or manager endpoints.
	if r := doJSON(t, "GET", ts.URL+"/api/bots/mgr/overview", devToken, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-bot access status = %d, want 403", r.StatusCode)
	}
	if r := doJSON(t, "GET", ts.URL+"/api/manager/bots", devToken, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("manager endpoint status = %d, want 403", r.StatusCode)
	}
	// Manager can access both.
	if r := doJSON(t, "GET", ts.URL+"/api/bots/dev/overview", mgrToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("manager cross-bot overview status = %d, want 200", r.StatusCode)
	}
	if r := doJSON(t, "GET", ts.URL+"/api/manager/doctor", mgrToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("manager doctor status = %d, want 200", r.StatusCode)
	}

	// Memory & Soul & Skills & MCP masking.
	if r := doJSON(t, "PUT", ts.URL+"/api/bots/dev/memory", devToken, map[string]string{"content": "remember this"}); r.StatusCode != http.StatusOK {
		t.Fatalf("put memory status = %d", r.StatusCode)
	}
	if r := doJSON(t, "GET", ts.URL+"/api/bots/dev/memory", devToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("get memory status = %d", r.StatusCode)
	} else {
		var mem map[string]string
		_ = json.NewDecoder(r.Body).Decode(&mem)
		r.Body.Close()
		if mem["content"] != "remember this" {
			t.Fatalf("memory content = %q", mem["content"])
		}
	}
	if r := doJSON(t, "PUT", ts.URL+"/api/bots/dev/soul", devToken, map[string]string{"soul": "New soul"}); r.StatusCode != http.StatusOK {
		t.Fatalf("put soul status = %d", r.StatusCode)
	}
	if backend.soulSaves["dev"] != "New soul" {
		t.Fatalf("soul not updated: %+v", backend.soulSaves)
	}
	skillDoc := "---\nname: summarize\ndescription: Summarize notes\n---\n\n# Summarize\nKeep key points.\n"
	if r := doJSON(t, "PUT", ts.URL+"/api/bots/dev/skills/summarize", devToken, map[string]string{"content": skillDoc}); r.StatusCode != http.StatusOK {
		t.Fatalf("put skill status = %d", r.StatusCode)
	}
	if r := doJSON(t, "POST", ts.URL+"/api/bots/dev/mcp", devToken, map[string]any{
		"name": "fs", "command": "npx", "env": map[string]string{"API_KEY": "super-secret-value"},
	}); r.StatusCode != http.StatusCreated {
		t.Fatalf("add mcp status = %d", r.StatusCode)
	}
	r := doJSON(t, "GET", ts.URL+"/api/bots/dev/mcp", devToken, nil)
	var mcpRaw bytes.Buffer
	_, _ = mcpRaw.ReadFrom(r.Body)
	r.Body.Close()
	if strings.Contains(mcpRaw.String(), "super-secret-value") || !strings.Contains(mcpRaw.String(), "[configured]") {
		t.Fatalf("MCP env leak or missing mask: %s", mcpRaw.String())
	}

	// Schedule CRUD.
	createResp := doJSON(t, "POST", ts.URL+"/api/bots/dev/schedules", devToken, map[string]string{
		"name": "Standup", "kind": "reminder", "payload": "Sync",
		"scheduleKind": "calendar", "scheduleSpec": "daily 09:00", "timezone": "UTC",
	})
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule status = %d", createResp.StatusCode)
	}
	var created store.ScheduledTask
	_ = json.NewDecoder(createResp.Body).Decode(&created)
	createResp.Body.Close()
	if r := doJSON(t, "POST", ts.URL+"/api/bots/dev/schedules/"+created.ID+"/pause", devToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("pause schedule status = %d", r.StatusCode)
	}
	if r := doJSON(t, "DELETE", ts.URL+"/api/bots/dev/schedules/"+created.ID, devToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("delete schedule status = %d", r.StatusCode)
	}

	// Files list, traversal rejection, preview, binary detection, send.
	if r := doJSON(t, "GET", ts.URL+"/api/bots/dev/files?path=../../etc", devToken, nil); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("traversal status = %d, want 400", r.StatusCode)
	}
	if r := doJSON(t, "GET", ts.URL+"/api/bots/dev/files/preview?path=notes.md", devToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("preview status = %d", r.StatusCode)
	} else {
		var prev map[string]any
		_ = json.NewDecoder(r.Body).Decode(&prev)
		r.Body.Close()
		if prev["content"] != "hello workspace" {
			t.Fatalf("preview = %+v", prev)
		}
	}
	if r := doJSON(t, "GET", ts.URL+"/api/bots/dev/files/preview?path=bin.dat", devToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("binary preview status = %d", r.StatusCode)
	} else {
		var prev map[string]any
		_ = json.NewDecoder(r.Body).Decode(&prev)
		r.Body.Close()
		if prev["binary"] != true {
			t.Fatalf("expected binary flag: %+v", prev)
		}
	}
	if r := doJSON(t, "POST", ts.URL+"/api/bots/dev/files/send", devToken, map[string]string{"path": "notes.md"}); r.StatusCode != http.StatusOK {
		t.Fatalf("send file status = %d", r.StatusCode)
	}
	if len(backend.bots["dev"].sentFiles) != 1 || backend.bots["dev"].sentFiles[0] != "notes.md" {
		t.Fatalf("sentFiles = %v", backend.bots["dev"].sentFiles)
	}

	// SSE streams initial snapshot and live event.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, "GET", ts.URL+"/api/bots/dev/events?token="+devToken, nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	reader := bufio.NewReader(sseResp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(firstLine, "event: snapshot") {
		t.Fatalf("expected SSE snapshot frame, got %q, %v", firstLine, err)
	}
	_, _ = reader.ReadString('\n') // data line
	_, _ = reader.ReadString('\n') // blank line
	backend.bots["dev"].emit(bot.LiveEvent{Type: "tool", Tool: "shell", Steps: 1})
	updateLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(updateLine, "event: update") {
		t.Fatalf("expected SSE update frame, got %q, %v", updateLine, err)
	}
}
