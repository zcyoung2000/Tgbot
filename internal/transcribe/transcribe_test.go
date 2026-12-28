package transcribe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAITranscriberSendsMultipartAudioAndParsesText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/transcriptions" {
			http.Error(w, "wrong path", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.FormValue("model") != "whisper-1" {
			http.Error(w, "bad model", http.StatusBadRequest)
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		_ = file.Close()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"  hello world  "}`))
	}))
	defer server.Close()

	audio := filepath.Join(t.TempDir(), "voice.ogg")
	if err := os.WriteFile(audio, []byte("fake ogg bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := &OpenAITranscriber{APIKey: "test-key", BaseURL: server.URL, Client: server.Client()}
	text, err := tr.Transcribe(context.Background(), audio)
	if err != nil {
		t.Fatal(err)
	}
	if text != "hello world" {
		t.Fatalf("transcript = %q, want hello world", text)
	}
}

func TestFromEnvRespectsOffAndOpenAIModes(t *testing.T) {
	t.Setenv("TGBOT_STT_PROVIDER", "off")
	t.Setenv("OPENAI_API_KEY", "sk-test")
	if FromEnv() != nil {
		t.Fatal("expected nil transcriber when TGBOT_STT_PROVIDER=off")
	}
	t.Setenv("TGBOT_STT_PROVIDER", "openai")
	t.Setenv("TGBOT_STT_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "sk-test")
	tr := FromEnv()
	if tr == nil || tr.Name() != "openai" {
		t.Fatalf("expected openai transcriber, got %v", tr)
	}
}

func TestWhisperCLITranscriberWithFakeBinary(t *testing.T) {
	bin := t.TempDir()
	script := filepath.Join(bin, "whisper-cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'hello from whisper'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	audio := filepath.Join(t.TempDir(), "a.ogg")
	_ = os.WriteFile(audio, []byte("x"), 0o600)
	text, err := (&WhisperCLITranscriber{ModelPath: "model.bin"}).Transcribe(context.Background(), audio)
	if err != nil || !strings.Contains(text, "hello from whisper") {
		t.Fatalf("whisper-cli = %q, %v", text, err)
	}
}
