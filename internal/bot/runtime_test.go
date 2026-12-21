package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"tgbot/internal/config"
	"tgbot/internal/mcpserver"
	"tgbot/internal/provider"
	"tgbot/internal/skill"
	"tgbot/internal/store"
)

type testProvider struct{}

func TestProgressTextShowsElapsedTimeAndSteps(t *testing.T) {
	if got := progressText(4*time.Second, 2); got != "Working 4s · 2 steps" {
		t.Fatalf("active progress text = %q", got)
	}
	if got := progressText(0, 1); got != "Working 0s · 1 step" {
		t.Fatalf("initial progress text = %q", got)
	}
}

func TestTurnProgressShowsOnlyNecessaryActivity(t *testing.T) {
	progress := &turnProgress{startedAt: time.Now()}
	progress.observe(provider.Event{Kind: "tool", Tool: "shell", Input: "printf report"})
	progress.observe(provider.Event{Kind: "tool_output", Tool: "shell", Text: "created report.md", Replace: true})
	progress.observe(provider.Event{Kind: "tool_done", Tool: "shell", Failed: true})
	progress.observe(provider.Event{Kind: "thinking", Text: "checking the next step"})
	message := progress.message(3 * time.Second)
	for _, expected := range []string{"Working 3s · 1 step", "Running command failed"} {
		if !strings.Contains(message, expected) {
			t.Fatalf("progress message %q does not contain %q", message, expected)
		}
	}
	for _, hidden := range []string{"Thinking", "Input", "Result", "printf report", "created report.md"} {
		if strings.Contains(message, hidden) {
			t.Fatalf("progress message %q exposes unnecessary %q", message, hidden)
		}
	}
}

func TestSkillPromptUsesProviderNativeDirectoriesAndKeepsDirectReadFallback(t *testing.T) {
	dataDir := t.TempDir()
	workspace := t.TempDir()
	skills, err := skill.NewStore(filepath.Join(dataDir, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if err := skills.Create("summarize", "---\nname: summarize\ndescription: Summarize decisions\n---\n\n# Summarize"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{dataDir: dataDir, config: config.BotConfig{Workspace: workspace}, skillStore: skills}
	codexPrompt, err := runtime.skillPrompt("codex")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(codexPrompt, ".agents/skills") || !strings.Contains(codexPrompt, filepath.Join(dataDir, "skills", "summarize", "SKILL.md")) {
		t.Fatalf("Codex Skill prompt = %q", codexPrompt)
	}
	claudePrompt, err := runtime.skillPrompt("claude")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(claudePrompt, ".claude/skills") {
		t.Fatalf("Claude Skill prompt = %q", claudePrompt)
	}
}

func TestPreparePiAgentDirKeepsMCPConfigPrivateAndProviderLoginAvailable(t *testing.T) {
	root := t.TempDir()
	globalAgentDir := filepath.Join(root, "global-pi")
	if err := os.MkdirAll(globalAgentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalAgentDir, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", globalAgentDir)
	servers := []provider.MCPServer{{Name: "filesystem", Command: "npx", Args: []string{"-y", "server-filesystem"}, Env: map[string]string{"MODE": "read-only"}}}
	agentDir, err := preparePiAgentDir(filepath.Join(root, "bot"), servers)
	if err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(agentDir, "auth.json")); err != nil || target != filepath.Join(globalAgentDir, "auth.json") {
		t.Fatalf("Pi auth link = %q, error = %v", target, err)
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "filesystem") || !strings.Contains(string(data), "server-filesystem") {
		t.Fatalf("Pi MCP config = %s", data)
	}
	info, err := os.Stat(filepath.Join(agentDir, "mcp.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("Pi MCP config mode = %v, error = %v", info.Mode().Perm(), err)
	}
	if _, err := mcpserver.NewStore(filepath.Join(root, "bot")).List(); err != nil {
		t.Fatal(err)
	}
}

func TestRenderTelegramMarkdown(t *testing.T) {
	got, ok := renderTelegramMarkdown("**Bold** and _italic_")
	if !ok {
		t.Fatal("markdown conversion failed")
	}
	if !strings.Contains(got, "<b>Bold</b>") || !strings.Contains(got, "<i>italic</i>") {
		t.Fatalf("rendered Markdown = %q", got)
	}
	paragraphs, ok := renderTelegramMarkdown("First paragraph.\n\nSecond paragraph.")
	if !ok || strings.Contains(paragraphs, "\n\n\n") {
		t.Fatalf("paragraph spacing = %q", paragraphs)
	}
	list, ok := renderTelegramMarkdown("Summary:\n\n- First item\n\n- Second item")
	if !ok {
		t.Fatal("list conversion failed")
	}
	if want := "Summary:\n\n• First item\n• Second item"; list != want {
		t.Fatalf("list spacing = %q, want %q", list, want)
	}
	nested, ok := renderTelegramMarkdown("- First\n  - Nested\n  - Nested again\n- Second")
	if !ok {
		t.Fatal("nested list conversion failed")
	}
	if want := "• First\n• Nested\n• Nested again\n• Second"; nested != want {
		t.Fatalf("nested list spacing = %q, want %q", nested, want)
	}
	rule, ok := renderTelegramMarkdown("Before\n\n---\n\nAfter")
	if !ok {
		t.Fatal("horizontal rule conversion failed")
	}
	if want := "Before\n\n────────\n\nAfter"; rule != want {
		t.Fatalf("horizontal rule rendering = %q, want %q", rule, want)
	}
	bulletText := "当前检查结果：\n\n\n\n• 第一项\n\n\n• 第二项\n\n\n\n结论段落。"
	bullet, ok := renderTelegramMarkdown(bulletText)
	if !ok {
		t.Fatal("literal bullet conversion failed")
	}
	if want := "当前检查结果：\n\n• 第一项\n• 第二项\n\n结论段落。"; bullet != want {
		t.Fatalf("literal bullet spacing = %q, want %q", bullet, want)
	}
	codeInput := string([]byte{96, 96, 96}) + "text\nline 1\n\n\nline 4\n" + string([]byte{96, 96, 96})
	code, ok := renderTelegramMarkdown(codeInput)
	if !ok {
		t.Fatal("code block conversion failed")
	}
	if !strings.Contains(code, "line 1\n\n\nline 4") {
		t.Fatalf("code block blank lines were changed = %q", code)
	}
}

func TestExtractWorkspaceFileReferencesCreatesRichDocumentAttachments(t *testing.T) {
	workspace := t.TempDir()
	firstPath := filepath.Join(workspace, "reports", "summary.md")
	secondPath := filepath.Join(workspace, "notes.txt")
	if err := os.MkdirAll(filepath.Dir(firstPath), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{firstPath, secondPath} {
		if err := os.WriteFile(path, []byte("private test file"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	answer, documents := runtime.extractWorkspaceFileReferences("See [the summary](reports/summary.md), [same file](reports/summary.md), and [notes](notes.txt). Keep [the website](https://example.com) as a link. [Old link](tg://document?id=probe_doc)")
	if strings.Contains(answer, "reports/summary.md") || strings.Contains(answer, "notes.txt") {
		t.Fatalf("reply retained local file destinations: %q", answer)
	}
	if !strings.Contains(answer, "![the summary](tg://document?id=document_1)") || !strings.Contains(answer, "![same file](tg://document?id=document_1)") || !strings.Contains(answer, "https://example.com") || !strings.Contains(answer, "Old link") {
		t.Fatalf("reply lost link labels or external link: %q", answer)
	}
	if len(documents) != 2 {
		t.Fatalf("document attachments = %#v, want two unique files", documents)
	}
	canonicalFirstPath, err := filepath.EvalSymlinks(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	canonicalSecondPath, err := filepath.EvalSymlinks(secondPath)
	if err != nil {
		t.Fatal(err)
	}
	if documents[0].Path != canonicalFirstPath {
		t.Fatalf("first document = %#v", documents[0])
	}
	if documents[1].Path != canonicalSecondPath {
		t.Fatalf("second document = %#v", documents[1])
	}
}

func TestExtractWorkspaceFileReferencesCapsAtTenWithNotice(t *testing.T) {
	workspace := t.TempDir()
	var answer strings.Builder
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	for index := 1; index <= maxRichMessageDocuments+1; index++ {
		name := fmt.Sprintf("report-%d.md", index)
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&answer, "[%s](%s) ", name, name)
	}
	text, documents := runtime.extractWorkspaceFileReferences(answer.String())
	if !strings.Contains(text, "Only the first 10 referenced files were attached.") || len(documents) != maxRichMessageDocuments {
		t.Fatalf("extracted %d documents and text %q", len(documents), text)
	}
}

func TestUnresolvedWorkspaceFileReferenceIsVisibleInReply(t *testing.T) {
	runtime := &Runtime{config: config.BotConfig{ID: "test", Workspace: t.TempDir()}}
	answer, documents := runtime.extractWorkspaceFileReferences("Open [report](missing/report.md)")
	if answer != "Open report (attachment unavailable)" {
		t.Fatalf("unresolved reference reply = %q", answer)
	}
	if len(documents) != 0 {
		t.Fatalf("unresolved reference produced attachments: %#v", documents)
	}
}

func TestSendRichDocumentsUploadsMultipleDocumentBlocks(t *testing.T) {
	type testDocument struct {
		path, name, content string
	}
	documents := make([]testDocument, 0, maxRichMessageDocuments)
	linkedDocuments := make([]linkedWorkspaceFile, 0, maxRichMessageDocuments)
	for index := 1; index <= maxRichMessageDocuments; index++ {
		name := fmt.Sprintf("document-%d.md", index)
		path := filepath.Join(t.TempDir(), name)
		content := fmt.Sprintf("document %d contents", index)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		documents = append(documents, testDocument{path: path, name: name, content: content})
		linkedDocuments = append(linkedDocuments, linkedWorkspaceFile{ID: fmt.Sprintf("document_%d", index), Path: path})
	}
	requestResult := make(chan error, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "sendRichMessage" {
			requestResult <- fmt.Errorf("unexpected Telegram method %q", request.URL.Path)
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			requestResult <- err
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var payload struct {
			Blocks []struct {
				Type     string `json:"type"`
				Document struct {
					Media string `json:"media"`
				} `json:"document"`
			} `json:"blocks"`
		}
		if err := json.Unmarshal([]byte(request.FormValue("rich_message")), &payload); err != nil {
			requestResult <- err
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(payload.Blocks) != len(documents) {
			requestResult <- fmt.Errorf("rich message has %d blocks", len(payload.Blocks))
			http.Error(w, "unexpected document count", http.StatusBadRequest)
			return
		}
		for index, block := range payload.Blocks {
			expected := documents[index]
			attachmentName := expected.name
			if block.Type != "document" || block.Document.Media != "attach://"+attachmentName {
				requestResult <- fmt.Errorf("document block %d = %#v", index, block)
				http.Error(w, "unexpected document block", http.StatusBadRequest)
				return
			}
			file, _, err := request.FormFile(attachmentName)
			if err != nil {
				requestResult <- err
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			data, err := io.ReadAll(file)
			file.Close()
			if err != nil || string(data) != expected.content {
				requestResult <- fmt.Errorf("uploaded %s content = %q, error = %v", attachmentName, data, err)
				http.Error(w, "unexpected uploaded file", http.StatusBadRequest)
				return
			}
		}
		requestResult <- nil
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42,"type":"private"},"rich_message":{"blocks":[]}}}`))
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram}
	err = runtime.sendRichDocuments(context.Background(), 42, linkedDocuments, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-requestResult; err != nil {
		t.Fatal(err)
	}
}

func TestSendRichReplyCombinesMarkdownAndMultipleLinkedFiles(t *testing.T) {
	var first, second string
	for index, target := range []*string{&first, &second} {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("file-%d.md", index+1))
		if err := os.WriteFile(path, []byte("document contents"), 0o600); err != nil {
			t.Fatal(err)
		}
		*target = path
	}
	requestResult := make(chan error, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if filepath.Base(request.URL.Path) != "sendRichMessage" {
			requestResult <- fmt.Errorf("unexpected Telegram method %q", request.URL.Path)
			http.Error(w, "unexpected method", http.StatusNotFound)
			return
		}
		if err := request.ParseMultipartForm(1 << 20); err != nil {
			requestResult <- err
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var payload struct {
			Markdown string `json:"markdown"`
			Media    []struct {
				ID  string `json:"id"`
				Doc struct {
					Media string `json:"media"`
				} `json:"media"`
			} `json:"media"`
		}
		if err := json.Unmarshal([]byte(request.FormValue("rich_message")), &payload); err != nil {
			requestResult <- err
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !strings.Contains(payload.Markdown, "![first](tg://document?id=document_1)") || !strings.Contains(payload.Markdown, "![second](tg://document?id=document_2)") || len(payload.Media) != 2 {
			requestResult <- fmt.Errorf("rich reply payload = %#v", payload)
			http.Error(w, "rich reply omitted links or media", http.StatusBadRequest)
			return
		}
		for index, entry := range payload.Media {
			name := filepath.Base([]string{first, second}[index])
			if entry.ID != fmt.Sprintf("document_%d", index+1) || entry.Doc.Media != "attach://"+name {
				requestResult <- fmt.Errorf("media binding %d = %#v", index, entry)
				http.Error(w, "invalid media binding", http.StatusBadRequest)
				return
			}
			if _, _, err := request.FormFile(name); err != nil {
				requestResult <- err
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		requestResult <- nil
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42,"type":"private"},"rich_message":{"blocks":[]}}}`))
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram}
	documents := []linkedWorkspaceFile{{ID: "document_1", Path: first}, {ID: "document_2", Path: second}}
	err = runtime.sendRichReply(context.Background(), 42, "Open ![first](tg://document?id=document_1) and ![second](tg://document?id=document_2).", documents, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-requestResult; err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryRetryDoesNotResendAcceptedReplyText(t *testing.T) {
	workspace := t.TempDir()
	filePath := filepath.Join(workspace, "reference.md")
	if err := os.WriteFile(filePath, []byte("private reference"), 0o600); err != nil {
		t.Fatal(err)
	}
	var textMessages, richMessages int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch filepath.Base(request.URL.Path) {
		case "sendMessage":
			textMessages++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":{\"message_id\":1,\"date\":1,\"chat\":{\"id\":42,\"type\":\"private\"},\"text\":\"Reply\"}}"))
		case "sendRichMessage":
			richMessages++
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if richMessages == 1 {
				http.Error(w, "temporary attachment failure", http.StatusInternalServerError)
				return
			}
			var payload struct {
				Markdown string `json:"markdown"`
				Media    []struct {
					ID string `json:"id"`
				} `json:"media"`
			}
			if err := json.Unmarshal([]byte(request.FormValue("rich_message")), &payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if !strings.Contains(payload.Markdown, "![reference](tg://document?id=document_1)") || len(payload.Media) != 1 || payload.Media[0].ID != "document_1" {
				http.Error(w, "rich reply did not bind the linked file", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{\"ok\":true,\"result\":{\"message_id\":2,\"date\":1,\"chat\":{\"id\":42,\"type\":\"private\"},\"rich_message\":{\"blocks\":[]}}}"))
		default:
			http.Error(w, "unexpected method", http.StatusNotFound)
		}
	}))
	defer api.Close()
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	job, _, err := persistence.Enqueue(context.Background(), 71, 42, 1, "show file")
	if err != nil {
		t.Fatal(err)
	}
	if err := persistence.CompleteJob(context.Background(), job.ID, "Reply [reference]("+filePath+")", nil, nil, "completed", "", "", nil); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{telegram: telegram, store: persistence, config: config.BotConfig{ID: "delivery-test", Provider: "codex", Workspace: workspace}}
	undelivered, err := persistence.UndeliveredJobs(context.Background())
	if err != nil || len(undelivered) != 1 {
		t.Fatalf("load outbox before first attempt = %+v, %v", undelivered, err)
	}
	if err := runtime.deliverJob(context.Background(), undelivered[0]); err == nil {
		t.Fatal("first attachment attempt unexpectedly succeeded")
	}
	undelivered, err = persistence.UndeliveredJobs(context.Background())
	if err != nil || len(undelivered) != 1 || undelivered[0].DeliveryTextParts != 0 {
		t.Fatalf("text progress after first attempt = %+v, %v", undelivered, err)
	}
	if err := runtime.deliverJob(context.Background(), undelivered[0]); err != nil {
		t.Fatalf("retry delivery: %v", err)
	}
	if textMessages != 0 || richMessages != 2 {
		t.Fatalf("sendMessage requests = %d and sendRichMessage requests = %d, want 0 and 2", textMessages, richMessages)
	}
	undelivered, err = persistence.UndeliveredJobs(context.Background())
	if err != nil || len(undelivered) != 0 {
		t.Fatalf("completed delivery remains in outbox: %+v, %v", undelivered, err)
	}
}

func TestResolveLinkedFileAllowsAbsoluteLocalFilesOutsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	outside := filepath.Join(t.TempDir(), "owner-document.md")
	if err := os.WriteFile(outside, []byte("document"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	resolved, err := runtime.resolveLinkedFile(outside)
	if err != nil {
		t.Fatalf("resolve absolute linked file: %v", err)
	}
	want, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}
	if resolved != want {
		t.Fatalf("resolved path = %q, want %q", resolved, want)
	}
}

type recordingTelegramClient struct {
	client *http.Client
	path   string
	status int
	body   string
}

func (c *recordingTelegramClient) Do(request *http.Request) (*http.Response, error) {
	c.path = request.URL.String()
	response, err := c.client.Do(request)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		response.Body.Close()
		return nil, err
	}
	response.Body.Close()
	c.status, c.body = response.StatusCode, string(data)
	response.Body = io.NopCloser(strings.NewReader(c.body))
	return response, nil
}

func (testProvider) Name() string { return "test" }
func (testProvider) Stop() error  { return nil }
func (testProvider) Turn(context.Context, provider.TurnInput, provider.EventHandler) (provider.TurnResult, error) {
	return provider.TurnResult{Text: "test reply"}, nil
}

func TestExtractFileMarkersRemovesOnlySafeWorkspacePaths(t *testing.T) {
	text, files := extractFileMarkers("Done.\nTGBOT_FILE: reports/result.md\nTGBOT_FILE: ../secret.txt\nTGBOT_FILE: /tmp/absolute.txt")
	if text != "Done." {
		t.Fatalf("reply text = %q", text)
	}
	if len(files) != 1 || files[0] != "reports/result.md" {
		t.Fatalf("file paths = %#v", files)
	}
}

func TestConfiguredModelDoesNotCarryAcrossProviderSwitch(t *testing.T) {
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	if err := persistence.SwitchProvider(context.Background(), "pi"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Provider: "codex", Model: "codex-model"}, store: persistence}
	providerName, model := runtime.selection(context.Background())
	if providerName != "pi" || model != "" {
		t.Fatalf("selection = %q, %q", providerName, model)
	}
	if err := persistence.SetState(context.Background(), "selected_model_pi", "pi-model"); err != nil {
		t.Fatal(err)
	}
	providerName, model = runtime.selection(context.Background())
	if providerName != "pi" || model != "pi-model" {
		t.Fatalf("provider-specific selection = %q, %q", providerName, model)
	}
}

func TestAntigravityAccountSelectionKeepsModelsSeparate(t *testing.T) {
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	ctx := context.Background()
	accountID := "9e1c31aedc7444b4a98f15236f90c736"
	if err := persistence.SwitchAntigravityAccount(ctx, accountID); err != nil {
		t.Fatal(err)
	}
	if err := persistence.SetState(ctx, "selected_model_antigravity", "default-account-model"); err != nil {
		t.Fatal(err)
	}
	if err := persistence.SetState(ctx, modelStateKey("antigravity", accountID), "work-account-model"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Provider: "antigravity"}, store: persistence}
	providerName, model := runtime.selection(ctx)
	if providerName != "antigravity" || model != "work-account-model" {
		t.Fatalf("work account selection = %q, %q", providerName, model)
	}
	if err := persistence.SwitchAntigravityAccount(ctx, ""); err != nil {
		t.Fatal(err)
	}
	providerName, model = runtime.selection(ctx)
	if providerName != "antigravity" || model != "default-account-model" {
		t.Fatalf("default account selection = %q, %q", providerName, model)
	}
}

func TestAntigravityMCPConfigStateIsIsolatedByAccount(t *testing.T) {
	first := antigravityMCPConfigKey("first-account")
	second := antigravityMCPConfigKey("second-account")
	defaultAccount := antigravityMCPConfigKey("")
	if first == second || first == defaultAccount || second == defaultAccount {
		t.Fatalf("Antigravity MCP state keys are not isolated: %q, %q, %q", first, second, defaultAccount)
	}
}

func TestAntigravityAuthenticationUsesSelectedGeminiHome(t *testing.T) {
	binDir := t.TempDir()
	resultPath := filepath.Join(t.TempDir(), "result")
	cli := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\nprintf '%s\\n' \"$GEMINI_HOME|$*\" > \"$TGBOT_AUTH_RESULT_PATH\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GEMINI_HOME", "/wrong/account")
	t.Setenv("TGBOT_AUTH_RESULT_PATH", resultPath)
	if err := checkProviderAuthentication("agy", "", "/profiles/work"); err != nil {
		t.Fatal(err)
	}
	result, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(result), "/profiles/work|login --status\n"; got != want {
		t.Fatalf("Antigravity authentication command = %q, want %q", got, want)
	}
}

func TestProviderSwitchChecksTargetProvidersOwnModel(t *testing.T) {
	persistence, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	if err := persistence.SetState(context.Background(), "selected_model_codex", "codex-model"); err != nil {
		t.Fatal(err)
	}
	if err := persistence.SetState(context.Background(), "selected_model_pi", "pi-model"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Provider: "codex", Model: "codex-default"}, store: persistence}
	model, err := runtime.modelForProvider(context.Background(), "pi")
	if err != nil || model != "pi-model" {
		t.Fatalf("Pi model = %q, %v", model, err)
	}
	model, err = runtime.modelForProvider(context.Background(), "antigravity")
	if err != nil || model != "" {
		t.Fatalf("Antigravity model = %q, %v", model, err)
	}
	model, err = runtime.modelForProvider(context.Background(), "codex")
	if err != nil || model != "codex-model" {
		t.Fatalf("Codex model override = %q, %v", model, err)
	}
}

func TestSplitTelegramTextKeepsUtf16MessageLengthWithinLimit(t *testing.T) {
	message := strings.Repeat("😀", 2001) + "tail"
	first, rest := splitTelegramText(message, 4000)
	if got := len(utf16.Encode([]rune(first))); got > 4000 {
		t.Fatalf("first chunk uses %d UTF-16 code units", got)
	}
	if first+rest != message {
		t.Fatal("split changed the input text")
	}
	if !strings.HasPrefix(rest, "😀") {
		t.Fatalf("split a surrogate pair: remainder=%q", rest)
	}
}

func TestWorkspaceFileResolutionRejectsEscapingSymlink(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(workspace, "result.txt")
	if err := os.WriteFile(inside, []byte("result"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(workspace, "escape.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	resolved, err := runtime.resolveWorkspaceFile("result.txt")
	canonicalInside, canonicalErr := filepath.EvalSymlinks(inside)
	if err != nil || canonicalErr != nil || resolved != canonicalInside {
		t.Fatalf("inside path = %q, %v", resolved, err)
	}
	if _, err := runtime.resolveWorkspaceFile("escape.txt"); err == nil {
		t.Fatal("workspace symlink escape was accepted")
	}
}

func TestVerifyWorkspaceAccessRemovesProbeFile(t *testing.T) {
	workspace := t.TempDir()
	if err := verifyWorkspaceAccess(workspace); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("workspace probe left files behind: %v", entries)
	}
}

func TestPiAuthenticationCheckUsesSelectedModelAndNeverRefreshesCredentials(t *testing.T) {
	binDir := t.TempDir()
	argsPath := filepath.Join(t.TempDir(), "args")
	cli := filepath.Join(binDir, "pi")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$TGBOT_AUTH_ARGS_PATH\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TGBOT_AUTH_ARGS_PATH", argsPath)
	if err := checkProviderAuthentication("pi", "openai/gpt-4.1"); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(args), "auth check --model openai/gpt-4.1 --no-refresh\n"; got != want {
		t.Fatalf("Pi auth check args = %q, want %q", got, want)
	}
}

func TestPiAuthenticationCheckWithoutSelectedModelDoesNotGuessProvider(t *testing.T) {
	if err := checkProviderAuthentication("pi", ""); err != nil {
		t.Fatal(err)
	}
}

func TestCodexAuthenticationFailureIsActionable(t *testing.T) {
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "codex")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := checkProviderAuthentication("codex", ""); err == nil || !strings.Contains(err.Error(), "not authenticated") {
		t.Fatalf("authentication error = %v", err)
	}
}

func TestClearConversationRetainsMemoryAndProjectFiles(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	dataDir := filepath.Join(root, "bot-data")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	projectFile := filepath.Join(workspace, "keep.txt")
	if err := os.WriteFile(projectFile, []byte("project"), 0o600); err != nil {
		t.Fatal(err)
	}
	memoryPath := filepath.Join(dataDir, "MEMORY.md")
	if err := os.WriteFile(memoryPath, []byte("keep this memory"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(dataDir, "sessions", "pi.jsonl")
	if err := os.WriteFile(sessionPath, []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	if err := persistence.AddMessage(context.Background(), "user", "old conversation"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := persistence.Enqueue(context.Background(), 8, 7, 1, "queued work"); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}, dataDir: dataDir, store: persistence}
	message, err := runtime.clearConversation(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if message == "" {
		t.Fatal("clear confirmation is empty")
	}
	if _, err := os.Stat(projectFile); err != nil {
		t.Fatalf("project file was removed: %v", err)
	}
	if data, err := os.ReadFile(memoryPath); err != nil || string(data) != "keep this memory" {
		t.Fatalf("memory = %q, %v", data, err)
	}
	if _, err := os.Stat(sessionPath); !os.IsNotExist(err) {
		t.Fatalf("provider session still exists: %v", err)
	}
	messages, err := persistence.RecentMessages(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 0 {
		t.Fatalf("conversation messages remain: %+v", messages)
	}
	_, err = runtime.clearConversation(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	resetMemory, err := os.ReadFile(memoryPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(resetMemory) != "# Long-term memory\n\nDurable facts and preferences for this Bot.\n" {
		t.Fatalf("reset memory = %q", resetMemory)
	}
}

func TestOwnerPrivateMessageRunsThroughQueueAndTelegramDelivery(t *testing.T) {
	var mu sync.Mutex
	var sentTexts []string
	var sentMarkups []string
	var editedTexts []string
	var deletedMessages int
	messageID := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		defer request.Body.Close()
		method := filepath.Base(request.URL.Path)
		switch method {
		case "sendMessage":
			var payload struct {
				Text string `json:"text"`
			}
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			payload.Text = request.FormValue("text")
			mu.Lock()
			sentTexts = append(sentTexts, payload.Text)
			sentMarkups = append(sentMarkups, request.FormValue("reply_markup"))
			messageID++
			currentID := messageID
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			response := fmt.Sprintf(`{"ok":true,"result":{"message_id":%d,"date":1,"chat":{"id":77,"type":"private"},"text":%s}}`, currentID, mustJSON(payload.Text))
			_, _ = w.Write([]byte(response))
		case "editMessageText":
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			editedTexts = append(editedTexts, request.FormValue("text"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":77,"type":"private"},"text":"edited"}}`))
		case "deleteMessage":
			mu.Lock()
			deletedMessages++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			t.Errorf("unexpected Telegram method path=%q method=%q", request.URL.Path, request.Method)
			http.Error(w, "unexpected Telegram method", http.StatusNotFound)
		}
	}))
	defer api.Close()
	dataDir := t.TempDir()
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "MEMORY.md"), []byte("test memory"), 0o600); err != nil {
		t.Fatal(err)
	}
	persistence, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	cfg := config.BotConfig{ID: "test-bot", Name: "Test Bot", OwnerID: 42, Provider: "test", Workspace: workspace}
	runtime := &Runtime{config: cfg, dataDir: dataDir, queue: make(chan store.Job, 4), provider: testProvider{}, store: persistence}
	httpClient := &recordingTelegramClient{client: api.Client()}
	telegram, err := tg.New("test-token", tg.WithSkipGetMe(), tg.WithServerURL(api.URL), tg.WithHTTPClient(time.Minute, httpClient), tg.WithWorkers(1), tg.WithDefaultHandler(runtime.handleUpdate))
	if err != nil {
		t.Fatal(err)
	}
	runtime.telegram = telegram
	ctx, cancel := context.WithCancel(context.Background())
	workerDone := make(chan struct{})
	runtime.handleUpdate(ctx, telegram, &models.Update{ID: 9, Message: &models.Message{ID: 3, From: &models.User{ID: 7}, Chat: models.Chat{ID: 77, Type: "private"}, Text: "unauthorized"}})
	runtime.handleUpdate(ctx, telegram, &models.Update{ID: 10, Message: &models.Message{ID: 4, From: &models.User{ID: 42}, Chat: models.Chat{ID: -99, Type: "group"}, Text: "group message"}})
	runtime.handleUpdate(ctx, telegram, &models.Update{ID: 11, Message: &models.Message{ID: 6, From: &models.User{ID: 42}, Chat: models.Chat{ID: 77, Type: "private"}, Text: "do task"}})
	runtime.handleUpdate(ctx, telegram, &models.Update{ID: 11, Message: &models.Message{ID: 6, From: &models.User{ID: 42}, Chat: models.Chat{ID: 77, Type: "private"}, Text: "do task"}})
	go func() { defer close(workerDone); runtime.processQueue(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		gotAnswer := false
		for _, sent := range sentTexts {
			if sent == "test reply" {
				gotAnswer = true
			}
		}
		mu.Unlock()
		if gotAnswer {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-workerDone
			t.Fatalf("Telegram reply was not sent, last request %s returned %d %q", httpClient.path, httpClient.status, httpClient.body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-workerDone
	mu.Lock()
	defer mu.Unlock()
	if len(sentTexts) < 2 || sentTexts[0] != "Working 0s · 0 steps" || sentTexts[len(sentTexts)-1] != "test reply" {
		t.Fatalf("sent messages = %#v", sentTexts)
	}
	if !strings.Contains(sentMarkups[len(sentMarkups)-1], "keyboard") {
		t.Fatalf("final reply did not restore the reply keyboard: %#v", sentMarkups)
	}
	if deletedMessages != 1 {
		t.Fatalf("progress message deletion count = %d", deletedMessages)
	}
	messages, err := persistence.RecentMessages(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].Role != "user" || messages[0].Content != "do task" || messages[1].Role != "assistant" || messages[1].Content != "test reply" {
		t.Fatalf("transcript = %+v", messages)
	}
}

func mustJSON(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}
