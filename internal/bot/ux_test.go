package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"tgbot/internal/config"
	"tgbot/internal/provider"
	"tgbot/internal/skill"
	"tgbot/internal/store"
)

func TestTurnProgressCompactMarkdownAndLocalization(t *testing.T) {
	p := &turnProgress{startedAt: time.Now(), lang: "en", modelLabel: "gpt-5"}
	p.observe(provider.Event{Kind: "tool", Tool: "read_file"})
	p.observe(provider.Event{Kind: "tool_input", Tool: "read_file", Input: `{"path":"internal/bot/runtime.go"}`, Replace: true})
	p.observe(provider.Event{Kind: "tool_done", Tool: "read_file"})
	p.observe(provider.Event{Kind: "tool", Tool: "bash", Input: `{"command":"go test ./..."}`})
	p.observe(provider.Event{Kind: "tool_done", Tool: "bash", Failed: true})
	p.observe(provider.Event{Kind: "text", Text: "Checking results...\n\nAll tests parsed."})

	raw := p.message(12 * time.Second)
	if strings.Contains(raw, "\n\n") || strings.HasSuffix(raw, "\n") {
		t.Fatalf("expected compact progress without blank lines or trailing newline: %q", raw)
	}
	for _, want := range []string{"Working 12s · 2 steps · gpt-5", "✗ Running command: go test ./... failed"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("progress %q missing %q", raw, want)
		}
	}
	if strings.Contains(raw, "Reading files") || strings.Contains(raw, "Checking results") || strings.Count(raw, "\n") != 1 {
		t.Fatalf("progress exposed earlier activity or draft text: %q", raw)
	}

	rt := &Runtime{config: config.BotConfig{}}
	msg := progressRichMessage(rt.progressText(raw))
	if msg.Markdown == "" || strings.Contains(msg.Markdown, "\n\n") {
		t.Fatalf("unexpected progress Markdown: %q", msg.Markdown)
	}
	if !strings.Contains(msg.Markdown, "`go test ./...`") {
		t.Fatalf("expected inline code detail in progress Markdown: %q", msg.Markdown)
	}

	// Single-line initial state stays verbatim for clean rendering.
	initMsg := progressRichMessage("Working 0s · 0 steps")
	if initMsg.Markdown != "Working 0s · 0 steps" {
		t.Fatalf("initial progress markdown = %q", initMsg.Markdown)
	}

	// ZH localization.
	pz := &turnProgress{startedAt: time.Now(), lang: "zh"}
	pz.observe(provider.Event{Kind: "tool", Tool: "bash", Input: `{"command":"ls"}`})
	pz.observe(provider.Event{Kind: "tool_done", Tool: "bash", Failed: true})
	zhRaw := pz.message(5 * time.Second)
	if !strings.Contains(zhRaw, "处理中 5s · 1 步") || !strings.Contains(zhRaw, "执行命令: ls 失败") {
		t.Fatalf("unexpected ZH progress: %q", zhRaw)
	}
}

func TestQuotedReplyAndMediaGroupAggregation(t *testing.T) {
	runtime, _ := newCommandRuntime(t)
	runtime.telegramID = 777
	runtime.mediaGroupWindow = 40 * time.Millisecond
	ctx := context.Background()

	// Quoted assistant message injected into prompt.
	runtime.handleUpdate(ctx, runtime.telegram, &models.Update{
		ID: 301,
		Message: &models.Message{
			ID:   10,
			From: &models.User{ID: 42},
			Chat: models.Chat{ID: 42, Type: "private"},
			Text: "convert this to Go",
			ReplyToMessage: &models.Message{
				ID:   9,
				From: &models.User{ID: 777, IsBot: true},
				Text: "print('hello')",
			},
		},
	})
	select {
	case job := <-runtime.queue:
		if !strings.Contains(job.Text, "[Quoted assistant message]:") || !strings.Contains(job.Text, "print('hello')") || !strings.Contains(job.Text, "convert this to Go") {
			t.Fatalf("quoted job text = %q", job.Text)
		}
	default:
		t.Fatal("quoted reply turn was not queued")
	}

	// Photo album (MediaGroupID) merged into one multi-image job.
	for i, msgID := range []int{21, 22} {
		capText := ""
		if i == 0 {
			capText = "compare these"
		}
		runtime.handleUpdate(ctx, runtime.telegram, &models.Update{
			ID: int64(310 + i),
			Message: &models.Message{
				ID:           msgID,
				MediaGroupID: "album-1",
				From:         &models.User{ID: 42},
				Chat:         models.Chat{ID: 42, Type: "private"},
				Caption:      capText,
				Photo:        []models.PhotoSize{{FileID: "doc", FileSize: int(len("downloaded file"))}},
			},
		})
	}
	select {
	case job := <-runtime.queue:
		if len(job.Images) != 2 || !strings.Contains(job.Text, "compare these") || !strings.Contains(job.Text, "2 attached files") {
			t.Fatalf("album job = text:%q images:%+v", job.Text, job.Images)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("media group album did not flush into a single job")
	}
}

func TestSkillsCommandsLangConfirmAndQueueReceipt(t *testing.T) {
	runtime, capture := newCommandRuntime(t)
	ctx := context.Background()
	local, err := skill.NewStore(filepath.Join(runtime.dataDir, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Create("summarize", "---\nname: summarize\ndescription: Short summary\n---\n\n# Summarize\nBe concise.\n"); err != nil {
		t.Fatal(err)
	}

	// /skills lists skill; toggle disables it; /skill warns when disabled; enable re-enables; /skill runs turn.
	sendOwnerUpdate(runtime, "/skills", 400)
	runtime.handleCallbackQuery(ctx, &models.CallbackQuery{
		ID:      "skt-1",
		From:    models.User{ID: 42},
		Data:    cbSkillToggle + "0:0",
		Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 1, Chat: models.Chat{ID: 42, Type: "private"}}},
	})
	disabled, _ := skill.NewDisabledStore(runtime.dataDir).Load()
	if !disabled["summarize"] {
		t.Fatalf("expected summarize disabled after toggle, got %+v", disabled)
	}
	sendOwnerUpdate(runtime, "/skill summarize test doc", 401)
	runtime.handleCallbackQuery(ctx, &models.CallbackQuery{
		ID:      "ske-1",
		From:    models.User{ID: 42},
		Data:    cbSkillEnable + "summarize",
		Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 1, Chat: models.Chat{ID: 42, Type: "private"}}},
	})
	sendOwnerUpdate(runtime, "/skill summarize test doc", 402)
	select {
	case job := <-runtime.queue:
		if !strings.Contains(job.Text, `[Explicit Skill Request: Prioritize and follow skill "summarize"`) || !strings.Contains(job.Text, "test doc") {
			t.Fatalf("explicit skill job text = %q", job.Text)
		}
	default:
		t.Fatal("explicit /skill turn was not queued")
	}

	// Queue receipt when another turn is active.
	runtime.activeMu.Lock()
	runtime.activeJob = 999
	runtime.activeMu.Unlock()
	sendOwnerUpdate(runtime, "second message", 403)
	runtime.activeMu.Lock()
	runtime.activeJob = 0
	runtime.activeMu.Unlock()
	capture.mu.Lock()
	allTexts := strings.Join(capture.texts, "\n")
	capture.mu.Unlock()
	if !strings.Contains(allTexts, "Queued (#") {
		t.Fatalf("expected queue receipt in %q", allTexts)
	}

	// /lang zh switches language and /summary on enables footer.
	sendOwnerUpdate(runtime, "/lang zh", 404)
	if got := runtime.chatLang(ctx); got != "zh" {
		t.Fatalf("chatLang after /lang zh = %q", got)
	}
	sendOwnerUpdate(runtime, "/summary on", 405)
	if !runtime.turnSummaryEnabled(ctx) {
		t.Fatal("expected turnSummary enabled")
	}

	// Cancel confirmation leaves history intact.
	_ = runtime.store.AddMessage(ctx, "user", "keep me")
	sendOwnerUpdate(runtime, "/reset", 406)
	runtime.handleCallbackQuery(ctx, &models.CallbackQuery{
		ID:      "cc-1",
		From:    models.User{ID: 42},
		Data:    cbCancelConfirm,
		Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 1, Chat: models.Chat{ID: 42, Type: "private"}}},
	})
	msgs, _ := runtime.store.RecentMessages(ctx, 10)
	if len(msgs) == 0 {
		t.Fatal("cancel confirmation cleared conversation")
	}
}

func TestDeliverRichReplySummaryFooterAndFailureRetryButtons(t *testing.T) {
	var mu sync.Mutex
	var sentTexts []string
	var sentMarkups []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := filepath.Base(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if method == "sendRichMessage" {
			_ = r.ParseMultipartForm(1 << 20)
			mu.Lock()
			sentTexts = append(sentTexts, readRichText(t, r))
			sentMarkups = append(sentMarkups, r.FormValue("reply_markup"))
			mu.Unlock()
			writeRichResponse(w, len(sentTexts), 42)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer api.Close()

	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{
		config:        config.BotConfig{ID: "ux", OwnerID: 42, Provider: "codex", Workspace: t.TempDir()},
		dataDir:       dataDir,
		queue:         make(chan store.Job, 4),
		store:         st,
		telegram:      telegram,
		jobDurationMs: map[int64]int64{},
	}
	ctx := context.Background()
	_ = st.SetState(ctx, legacyReplyKeyboardClearedKey, true)
	_ = rt.SetTurnSummary(ctx, true)

	okJob, _, _ := st.Enqueue(ctx, 501, 42, 1, "hi")
	okJob.Status = "completed"
	okJob.RecoveryProvider = "codex"
	okJob.RecoveryModel = "gpt-5"
	okJob.Usage = json.RawMessage(`{"InputTokens":1200,"OutputTokens":300,"Cost":0.005}`)
	rt.jobDurationMs[okJob.ID] = 14000
	if err := rt.deliverRichReply(ctx, okJob, "Hello there", false); err != nil {
		t.Fatal(err)
	}

	failJob, _, _ := st.Enqueue(ctx, 502, 42, 2, "retry me")
	failJob.Status = "failed"
	if err := rt.deliverRichReply(ctx, failJob, "Error: boom", false); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	if len(sentTexts) != 2 {
		mu.Unlock()
		t.Fatalf("sentTexts = %#v", sentTexts)
	}
	if !strings.Contains(sentTexts[0], "codex · gpt-5 · 14s · 1.5k tok · $0.0050") {
		mu.Unlock()
		t.Fatalf("missing summary footer in %q", sentTexts[0])
	}
	if !strings.Contains(sentMarkups[1], cbRetryJob) || !strings.Contains(sentMarkups[1], cbModelsPage) || !strings.Contains(sentMarkups[1], cbProvider) {
		mu.Unlock()
		t.Fatalf("missing failure recovery buttons in %q", sentMarkups[1])
	}
	mu.Unlock()

	// Callback retry enqueues job without duplicating user message.
	rt.handleCallbackQuery(ctx, &models.CallbackQuery{
		ID:      "retry-1",
		From:    models.User{ID: 42},
		Data:    cbRetryJob + "2",
		Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 2, Chat: models.Chat{ID: 42, Type: "private"}}},
	})
	select {
	case rJob := <-rt.queue:
		if rJob.Text != "retry me" {
			t.Fatalf("retried job text = %q", rJob.Text)
		}
	default:
		t.Fatal("retry callback did not enqueue job")
	}
}

func TestDeliverRichReplySendsLinkedFilesViaSendDocumentWithoutTgDocument(t *testing.T) {
	workspace := t.TempDir()
	skillPath := filepath.Join(workspace, "SKILL.md")
	scriptPath := filepath.Join(workspace, "se.sh")
	if err := os.WriteFile(skillPath, []byte("# Skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho hi\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var richPayloads []string
	var sentDocs int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		w.Header().Set("Content-Type", "application/json")
		switch filepath.Base(r.URL.Path) {
		case "sendRichMessage":
			mu.Lock()
			richPayloads = append(richPayloads, r.FormValue("rich_message"))
			mu.Unlock()
			writeRichResponse(w, 1, 42)
		case "sendDocument":
			mu.Lock()
			sentDocs++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":2,"date":1,"chat":{"id":42,"type":"private"}}}`))
		default:
			http.Error(w, "unexpected method", http.StatusNotFound)
		}
	}))
	defer api.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{config: config.BotConfig{ID: "doc-test", OwnerID: 42, Workspace: workspace}, store: st, telegram: telegram}
	ctx := context.Background()
	_ = st.SetState(ctx, legacyReplyKeyboardClearedKey, true)
	job, _, _ := st.Enqueue(ctx, 701, 42, 1, "files")
	answer := "Files: [SKILL.md](SKILL.md) and [se.sh](se.sh)"
	_ = st.CompleteJob(ctx, job.ID, answer, nil, nil, "completed", "", "", nil)
	job.Status = "completed"
	if err := rt.deliverRichReply(ctx, job, answer, false); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(richPayloads) != 1 || strings.Contains(richPayloads[0], "tg://document") || strings.Contains(richPayloads[0], `"media"`) {
		t.Fatalf("unexpected rich payload: %#v", richPayloads)
	}
	if sentDocs != 2 {
		t.Fatalf("sentDocs = %d, want 2", sentDocs)
	}
}

func TestDeliverRichReplyDegradesOnTelegramBadRequest(t *testing.T) {
	t.Run("markdown rejected degrades to plain rich message", func(t *testing.T) {
		var mu sync.Mutex
		var attempts []string
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseMultipartForm(1 << 20)
			w.Header().Set("Content-Type", "application/json")
			if filepath.Base(r.URL.Path) == "sendRichMessage" {
				raw := r.FormValue("rich_message")
				mu.Lock()
				attempts = append(attempts, raw)
				mu.Unlock()
				if strings.Contains(raw, `"markdown"`) {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: RICH_MESSAGE_PHOTO_INVALID"}`))
					return
				}
				writeRichResponse(w, 1, 42)
				return
			}
			http.Error(w, "unexpected method", http.StatusNotFound)
		}))
		defer api.Close()
		st, _ := store.Open(t.TempDir())
		defer st.Close()
		telegram, _ := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
		rt := &Runtime{config: config.BotConfig{ID: "deg1", OwnerID: 42, Workspace: t.TempDir()}, store: st, telegram: telegram}
		ctx := context.Background()
		_ = st.SetState(ctx, legacyReplyKeyboardClearedKey, true)
		job, _, _ := st.Enqueue(ctx, 801, 42, 1, "hi")
		_ = st.CompleteJob(ctx, job.ID, "**hello**", nil, nil, "completed", "", "", nil)
		job.Status = "completed"
		if err := rt.deliverRichReply(ctx, job, "**hello**", false); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(attempts) != 2 || !strings.Contains(attempts[1], `"blocks"`) {
			t.Fatalf("expected markdown->plainRich fallback, got %#v", attempts)
		}
	})

	t.Run("all rich rejected degrades to plain sendMessage", func(t *testing.T) {
		var mu sync.Mutex
		var plainTexts []string
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseMultipartForm(1 << 20)
			w.Header().Set("Content-Type", "application/json")
			switch filepath.Base(r.URL.Path) {
			case "sendRichMessage":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: RICH_MESSAGE_PHOTO_INVALID"}`))
			case "sendMessage":
				mu.Lock()
				plainTexts = append(plainTexts, r.FormValue("text"))
				mu.Unlock()
				if r.FormValue("parse_mode") != "" {
					t.Errorf("fallback sendMessage should not set parse_mode: %q", r.FormValue("parse_mode"))
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":9,"date":1,"chat":{"id":42,"type":"private"}}}`))
			default:
				http.Error(w, "unexpected method", http.StatusNotFound)
			}
		}))
		defer api.Close()
		st, _ := store.Open(t.TempDir())
		defer st.Close()
		telegram, _ := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
		rt := &Runtime{config: config.BotConfig{ID: "deg2", OwnerID: 42, Workspace: t.TempDir()}, store: st, telegram: telegram}
		ctx := context.Background()
		_ = st.SetState(ctx, legacyReplyKeyboardClearedKey, true)
		job, _, _ := st.Enqueue(ctx, 802, 42, 1, "hi")
		_ = st.CompleteJob(ctx, job.ID, "fallback reply", nil, nil, "completed", "", "", nil)
		job.Status = "completed"
		if err := rt.deliverRichReply(ctx, job, "fallback reply", false); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(plainTexts) != 1 || plainTexts[0] != "fallback reply" {
			t.Fatalf("expected sendMessage fallback text, got %#v", plainTexts)
		}
	})
}
