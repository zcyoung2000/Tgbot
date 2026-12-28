package tts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrepareSpeechTextStripsMarkdownAndTruncates(t *testing.T) {
	in := "# Title\n\nHere is a [link](https://example.com) and `code` with **bold**.\n```go\nfmt.Println(1)\n```\nDone."
	got := PrepareSpeechText(in, 200)
	if strings.Contains(got, "fmt.Println") || strings.Contains(got, "https://") || strings.Contains(got, "**") || strings.Contains(got, "#") {
		t.Fatalf("markdown not stripped: %q", got)
	}
	if !strings.Contains(got, "link") || !strings.Contains(got, "Done.") {
		t.Fatalf("missing plain text: %q", got)
	}
	long := strings.Repeat("Sentence one. ", 20)
	trunc := PrepareSpeechText(long, 40)
	if len([]rune(trunc)) > 40 || !strings.HasSuffix(trunc, ".") {
		t.Fatalf("unexpected truncation: %q (%d runes)", trunc, len([]rune(trunc)))
	}
}

func TestOpenAISynthesizerAndFromEnv(t *testing.T) {
	t.Setenv("TGBOT_TTS_PROVIDER", "off")
	if FromEnv() != nil {
		t.Fatal("expected nil synthesizer when off")
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/speech" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("OGGDATA"))
	}))
	defer ts.Close()
	t.Setenv("TGBOT_TTS_PROVIDER", "openai")
	t.Setenv("TGBOT_TTS_BASE_URL", ts.URL)
	t.Setenv("TGBOT_TTS_API_KEY", "test-key")
	synth := FromEnv()
	if synth == nil || synth.Name() != "openai" {
		t.Fatalf("unexpected synthesizer: %v", synth)
	}
	audio, name, err := synth.Synthesize(context.Background(), "hello world")
	if err != nil || string(audio) != "OGGDATA" || name != "reply.ogg" {
		t.Fatalf("Synthesize = %q %q %v", audio, name, err)
	}
}
