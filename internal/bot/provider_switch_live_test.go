package bot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tgbot/internal/provider"
)

func TestLiveProviderSwitchRetainsApplicationTranscript(t *testing.T) {
	if os.Getenv("TGBOT_LIVE_PROVIDER_SWITCH_TEST") != "1" {
		t.Skip("set TGBOT_LIVE_PROVIDER_SWITCH_TEST=1 to exercise authenticated provider switching")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	dataDir := filepath.Join(root, "bot-data")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const codeword = "cedar-731"
	conversation := "user: Remember this codeword for the rest of our conversation: " + codeword + "\n"
	providers := []string{"codex", "pi", "antigravity", "codex"}
	for turnIndex, providerName := range providers {
		instance, err := newProviderForAccount(providerName, dataDir, dataDir, "")
		if err != nil {
			t.Fatal(err)
		}
		model := ""
		if providerName == "pi" {
			model = "openrouter/recursive/flint-v1.1:free"
		}
		prompt := "Remember the codeword I gave you. Reply only with it. Do not use tools or modify files."
		if turnIndex == 0 {
			prompt = "Remember this codeword for the rest of our conversation: " + codeword + ". Reply only READY. Do not use tools or modify files."
		}
		result, err := instance.Turn(ctx, provider.TurnInput{Prompt: prompt, System: "Do not use tools or modify files. Answer only the requested text.", History: conversation, Model: model, CWD: workspace}, nil)
		_ = instance.Stop()
		if err != nil {
			t.Fatalf("provider %s turn %d: %v", providerName, turnIndex+1, err)
		}
		if turnIndex > 0 && !strings.Contains(strings.ToLower(result.Text), codeword) {
			t.Fatalf("provider %s turn %d did not recover codeword %q from application history: %q", providerName, turnIndex+1, codeword, result.Text)
		}
		conversation += fmt.Sprintf("assistant turn %d (%s): %s\n", turnIndex+1, providerName, result.Text)
		if turnIndex < len(providers)-1 {
			conversation += "user: Continue and recall the codeword.\n"
		}
	}
}
