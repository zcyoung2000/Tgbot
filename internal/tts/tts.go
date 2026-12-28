package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	defaultOpenAIBaseURL = "https://api.openai.com/v1"
	defaultFishBaseURL   = "https://api.fish.audio/v1"
	DefaultMaxRunes      = 1000
)

type Synthesizer interface {
	Name() string
	Synthesize(ctx context.Context, text string) (audio []byte, filename string, err error)
}

// FromEnv constructs an outbound TTS synthesizer:
//   - TGBOT_TTS_PROVIDER: off (default) | openai | fish | macos
//   - TGBOT_TTS_API_KEY / OPENAI_API_KEY
//   - TGBOT_TTS_BASE_URL (default https://api.openai.com/v1 for openai, https://api.fish.audio/v1 for fish)
//   - TGBOT_TTS_MODEL (default tts-1 for openai)
//   - TGBOT_TTS_VOICE (default alloy for openai, reference_id for fish, system default for macos)
func FromEnv() Synthesizer {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("TGBOT_TTS_PROVIDER")))
	switch mode {
	case "", "off", "disabled", "none":
		return nil
	case "openai":
		apiKey := strings.TrimSpace(os.Getenv("TGBOT_TTS_API_KEY"))
		if apiKey == "" {
			apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
		}
		baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("TGBOT_TTS_BASE_URL")), "/")
		if baseURL == "" {
			baseURL = defaultOpenAIBaseURL
		}
		if apiKey == "" && baseURL == defaultOpenAIBaseURL {
			return nil
		}
		model := strings.TrimSpace(os.Getenv("TGBOT_TTS_MODEL"))
		if model == "" {
			model = "tts-1"
		}
		voice := strings.TrimSpace(os.Getenv("TGBOT_TTS_VOICE"))
		if voice == "" {
			voice = "alloy"
		}
		return &OpenAISynthesizer{APIKey: apiKey, BaseURL: baseURL, Model: model, Voice: voice}
	case "fish":
		apiKey := strings.TrimSpace(os.Getenv("TGBOT_TTS_API_KEY"))
		if apiKey == "" {
			return nil
		}
		baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("TGBOT_TTS_BASE_URL")), "/")
		if baseURL == "" {
			baseURL = defaultFishBaseURL
		}
		return &FishSynthesizer{APIKey: apiKey, BaseURL: baseURL, ReferenceID: strings.TrimSpace(os.Getenv("TGBOT_TTS_VOICE"))}
	case "macos":
		if runtime.GOOS != "darwin" {
			return nil
		}
		if _, err := exec.LookPath("say"); err != nil {
			return nil
		}
		return &MacOSSynthesizer{Voice: strings.TrimSpace(os.Getenv("TGBOT_TTS_VOICE"))}
	default:
		return nil
	}
}

type OpenAISynthesizer struct {
	APIKey  string
	BaseURL string
	Model   string
	Voice   string
	Client  *http.Client
}

func (*OpenAISynthesizer) Name() string { return "openai" }

func (s *OpenAISynthesizer) Synthesize(ctx context.Context, text string) ([]byte, string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, "", errors.New("empty speech text")
	}
	baseURL := strings.TrimRight(s.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultOpenAIBaseURL
	}
	model := s.Model
	if model == "" {
		model = "tts-1"
	}
	voice := s.Voice
	if voice == "" {
		voice = "alloy"
	}
	body, err := json.Marshal(map[string]string{
		"model":           model,
		"voice":           voice,
		"input":           text,
		"response_format": "opus",
	})
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/audio/speech", bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.APIKey)
	}
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("tts request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("tts API returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return data, "reply.ogg", nil
}

type FishSynthesizer struct {
	APIKey      string
	BaseURL     string
	ReferenceID string
	Client      *http.Client
}

func (*FishSynthesizer) Name() string { return "fish" }

func (s *FishSynthesizer) Synthesize(ctx context.Context, text string) ([]byte, string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, "", errors.New("empty speech text")
	}
	baseURL := strings.TrimRight(s.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultFishBaseURL
	}
	payload := map[string]any{"text": text, "format": "opus"}
	if s.ReferenceID != "" {
		payload["reference_id"] = s.ReferenceID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/tts", bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.APIKey)
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fish tts request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("fish tts returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return data, "reply.ogg", nil
}

type MacOSSynthesizer struct {
	Voice string
}

func (*MacOSSynthesizer) Name() string { return "macos" }

func (s *MacOSSynthesizer) Synthesize(ctx context.Context, text string) ([]byte, string, error) {
	dir, err := os.MkdirTemp("", "tgbot-tts-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	aiff := filepath.Join(dir, "reply.aiff")
	args := []string{"-o", aiff}
	if s.Voice != "" {
		args = append(args, "-v", s.Voice)
	}
	args = append(args, text)
	if out, err := exec.CommandContext(ctx, "say", args...).CombinedOutput(); err != nil {
		return nil, "", fmt.Errorf("macos say failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		ogg := filepath.Join(dir, "reply.ogg")
		if out, err := exec.CommandContext(ctx, "ffmpeg", "-y", "-i", aiff, "-c:a", "libopus", "-b:a", "32k", ogg).CombinedOutput(); err == nil {
			data, readErr := os.ReadFile(ogg)
			if readErr == nil {
				return data, "reply.ogg", nil
			}
		} else {
			_ = out
		}
	}
	m4a := filepath.Join(dir, "reply.m4a")
	if out, err := exec.CommandContext(ctx, "afconvert", "-f", "m4af", "-d", "aac", aiff, m4a).CombinedOutput(); err != nil {
		return nil, "", fmt.Errorf("afconvert failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(m4a)
	if err != nil {
		return nil, "", err
	}
	return data, "reply.m4a", nil
}

var (
	codeFencePattern  = regexp.MustCompile("(?s)```.*?```")
	mdLinkPattern     = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	inlineCodePattern = regexp.MustCompile("`([^`]*)`")
	headingPattern    = regexp.MustCompile(`(?m)^#{1,6}\s+`)
)

// PrepareSpeechText converts markdown replies into concise plain text suitable for TTS.
func PrepareSpeechText(markdown string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = DefaultMaxRunes
	}
	text := codeFencePattern.ReplaceAllString(markdown, " ")
	text = mdLinkPattern.ReplaceAllString(text, "$1")
	text = inlineCodePattern.ReplaceAllString(text, "$1")
	text = headingPattern.ReplaceAllString(text, "")
	text = strings.NewReplacer("*", "", "_", "", "~", "").Replace(text)
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	cut := runes[:maxRunes]
	for i := len(cut) - 1; i >= maxRunes/2; i-- {
		switch cut[i] {
		case '.', '!', '?', '。', '！', '？', ';', '；':
			return strings.TrimSpace(string(cut[:i+1]))
		}
	}
	return strings.TrimSpace(string(cut))
}
