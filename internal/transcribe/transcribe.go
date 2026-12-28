package transcribe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const defaultOpenAIBaseURL = "https://api.openai.com/v1"

// Transcriber converts a local audio/voice file into plain text.
type Transcriber interface {
	Name() string
	Transcribe(ctx context.Context, audioPath string) (string, error)
}

// FromEnv constructs a transcriber from environment variables:
//   - TGBOT_STT_PROVIDER: off | openai | whisper-cli | mlx_whisper | auto (default)
//   - TGBOT_STT_API_KEY / OPENAI_API_KEY
//   - TGBOT_STT_BASE_URL (default https://api.openai.com/v1)
//   - TGBOT_STT_MODEL (default whisper-1)
//   - TGBOT_STT_MODEL_PATH (required for whisper-cli)
func FromEnv() Transcriber {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("TGBOT_STT_PROVIDER")))
	if mode == "off" || mode == "disabled" || mode == "none" {
		return nil
	}
	apiKey := strings.TrimSpace(os.Getenv("TGBOT_STT_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("TGBOT_STT_BASE_URL")), "/")
	if baseURL == "" {
		baseURL = defaultOpenAIBaseURL
	}
	model := strings.TrimSpace(os.Getenv("TGBOT_STT_MODEL"))
	if model == "" {
		model = "whisper-1"
	}
	modelPath := strings.TrimSpace(os.Getenv("TGBOT_STT_MODEL_PATH"))

	switch mode {
	case "openai":
		if apiKey == "" {
			return nil
		}
		return &OpenAITranscriber{APIKey: apiKey, BaseURL: baseURL, Model: model}
	case "whisper-cli":
		if _, err := exec.LookPath("whisper-cli"); err != nil || modelPath == "" {
			return nil
		}
		return &WhisperCLITranscriber{ModelPath: modelPath}
	case "mlx_whisper":
		if _, err := exec.LookPath("mlx_whisper"); err != nil {
			return nil
		}
		return &MLXWhisperTranscriber{Model: strings.TrimSpace(os.Getenv("TGBOT_STT_MODEL"))}
	case "", "auto":
		if apiKey != "" {
			return &OpenAITranscriber{APIKey: apiKey, BaseURL: baseURL, Model: model}
		}
		if modelPath != "" {
			if _, err := exec.LookPath("whisper-cli"); err == nil {
				return &WhisperCLITranscriber{ModelPath: modelPath}
			}
		}
		if _, err := exec.LookPath("mlx_whisper"); err == nil {
			return &MLXWhisperTranscriber{Model: strings.TrimSpace(os.Getenv("TGBOT_STT_MODEL"))}
		}
		return nil
	default:
		return nil
	}
}

type OpenAITranscriber struct {
	APIKey  string
	BaseURL string
	Model   string
	Client  *http.Client
}

func (*OpenAITranscriber) Name() string { return "openai" }

func (t *OpenAITranscriber) Transcribe(ctx context.Context, audioPath string) (string, error) {
	if t.APIKey == "" {
		return "", errors.New("STT API key is required")
	}
	file, err := os.Open(audioPath)
	if err != nil {
		return "", err
	}
	defer file.Close()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	model := t.Model
	if model == "" {
		model = "whisper-1"
	}
	if err := writer.WriteField("model", model); err != nil {
		return "", err
	}
	part, err := writer.CreateFormFile("file", filepath.Base(audioPath))
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, file); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}

	baseURL := strings.TrimRight(t.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultOpenAIBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/audio/transcriptions", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+t.APIKey)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	client := t.Client
	if client == nil {
		client = &http.Client{Timeout: 90 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("transcription request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("transcription API returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var result struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("parse transcription response: %w", err)
	}
	return strings.TrimSpace(result.Text), nil
}

type WhisperCLITranscriber struct {
	ModelPath string
}

func (*WhisperCLITranscriber) Name() string { return "whisper-cli" }

func (t *WhisperCLITranscriber) Transcribe(ctx context.Context, audioPath string) (string, error) {
	if t.ModelPath == "" {
		return "", errors.New("TGBOT_STT_MODEL_PATH is required for whisper-cli")
	}
	cmd := exec.CommandContext(ctx, "whisper-cli", "-m", t.ModelPath, "-f", audioPath, "--no-timestamps")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("whisper-cli failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

type MLXWhisperTranscriber struct {
	Model string
}

func (*MLXWhisperTranscriber) Name() string { return "mlx_whisper" }

func (t *MLXWhisperTranscriber) Transcribe(ctx context.Context, audioPath string) (string, error) {
	outDir, err := os.MkdirTemp("", "tgbot-mlx-whisper-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(outDir)
	args := []string{audioPath, "--output-format", "txt", "--output-dir", outDir}
	if t.Model != "" {
		args = append(args, "--model", t.Model)
	}
	cmd := exec.CommandContext(ctx, "mlx_whisper", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("mlx_whisper failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	base := strings.TrimSuffix(filepath.Base(audioPath), filepath.Ext(audioPath))
	data, err := os.ReadFile(filepath.Join(outDir, base+".txt"))
	if err != nil {
		return "", fmt.Errorf("read mlx_whisper transcript: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}
