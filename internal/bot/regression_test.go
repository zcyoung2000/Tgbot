package bot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"
	"tgbot/internal/config"
	"tgbot/internal/provider"
)

func TestShowModelMenuPreservesPiMCPConfig(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	runtime.config.Provider = "pi"
	globalPi := filepath.Join(t.TempDir(), "global-pi")
	if err := os.MkdirAll(globalPi, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalPi, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", globalPi)
	agentDir, err := preparePiAgentDir(runtime.dataDir, []provider.MCPServer{{Name: "docs", Command: "npx"}})
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	cli := filepath.Join(binDir, "pi")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\necho 'provider model'\necho 'openai gpt-5'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	runtime.showModelMenu(context.Background(), 42)
	if _, err := os.Stat(filepath.Join(agentDir, "mcp.json")); err != nil {
		t.Fatalf("showModelMenu removed Pi mcp.json: %v", err)
	}
}

func TestExtractWorkspaceFileReferencesSkipsCodeSpansAndHandlesImageSyntax(t *testing.T) {
	workspace := t.TempDir()
	imgPath := filepath.Join(workspace, "chart.png")
	if err := os.WriteFile(imgPath, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}}
	input := "Inline `[skip](chart.png)` and:\n```md\n[also-skip](chart.png)\n```\nReal image: ![Chart](chart.png)."
	answer, docs := runtime.extractWorkspaceFileReferences(input)
	if len(docs) != 1 {
		t.Fatalf("docs = %#v, want 1", docs)
	}
	if !strings.Contains(answer, "`[skip](chart.png)`") || !strings.Contains(answer, "[also-skip](chart.png)") {
		t.Fatalf("code span or fence was rewritten: %q", answer)
	}
	if strings.Contains(answer, "!![") || strings.Contains(answer, "tg://document") || !strings.Contains(answer, "Real image: Chart.") {
		t.Fatalf("image markdown link rewrite = %q", answer)
	}
}

func TestResolveLinkedFileBlocksInternalCredentials(t *testing.T) {
	root := t.TempDir()
	serviceDataDir := filepath.Join(root, "data")
	botDataDir := filepath.Join(serviceDataDir, "bots", "dev")
	workspace := filepath.Join(root, "workspace")
	configHome := filepath.Join(root, "config")
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", configHome)

	sensitiveFiles := []string{
		filepath.Join(serviceDataDir, "credentials", "created-projects.enc"),
		filepath.Join(serviceDataDir, "providers", "antigravity", "accounts", "acc1", "creds.json"),
		filepath.Join(botDataDir, "mcp-servers.json"),
	}
	if userConfig, err := os.UserConfigDir(); err == nil {
		sensitiveFiles = append(sensitiveFiles, filepath.Join(userConfig, "tgbot", "master.key"))
	}
	for _, path := range sensitiveFiles {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &Runtime{config: config.BotConfig{Workspace: workspace}, dataDir: botDataDir, serviceDataDir: serviceDataDir}
	for _, path := range sensitiveFiles {
		if _, err := runtime.resolveLinkedFile(path); err == nil {
			t.Errorf("resolveLinkedFile unexpectedly allowed internal credential path %q", path)
		}
	}
}

func TestHandleUpdateNormalizesBotSuffixValidatesModelAndKeepsMediaCaptions(t *testing.T) {
	runtime, capture := newCommandRuntime(t)
	sendOwnerUpdate(runtime, "/status@my_test_bot", 101)
	sendOwnerUpdate(runtime, "/model bad\nmultiline", 102)
	runtime.handleUpdate(context.Background(), runtime.telegram, &models.Update{
		ID: 103,
		Message: &models.Message{
			ID: 103, From: &models.User{ID: 42}, Chat: models.Chat{ID: 42, Type: "private"},
			Caption:  "/status",
			Document: &models.Document{FileID: "doc", FileName: "notes.md", FileSize: int64(len("downloaded file"))},
		},
	})
	select {
	case job := <-runtime.queue:
		if !strings.Contains(job.Text, "/status") || !strings.Contains(job.Text, "103-notes.md") {
			t.Fatalf("captioned document job = %+v", job)
		}
	default:
		t.Fatal("document with slash caption was not queued as a task")
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	joined := strings.Join(capture.texts, "\n")
	if !strings.Contains(joined, "Bot: Command Test") {
		t.Fatalf("/status@bot was not recognized: %#v", capture.texts)
	}
	if !strings.Contains(joined, "at most 128 characters on one line") {
		t.Fatalf("multiline /model was not rejected: %#v", capture.texts)
	}
}

func TestSplitTelegramRichTextPrefersBoundaryOutsideCodeFence(t *testing.T) {
	text := "Intro paragraph\n\n" + "```go\n" + strings.Repeat("fmt.Println()\n", 10) + "```\n\nAfter"
	first, rest := splitTelegramRichText(text, 80)
	if first+rest != text {
		t.Fatalf("split altered text")
	}
	if strings.Contains(first, "```go") && !strings.Contains(first, "```\n") {
		t.Fatalf("split broke inside fenced code block: first=%q", first)
	}
}
