package codex

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// HasAPIConfiguration checks for an API setup usable without codex login.
// Codex validates credentials and connects to the endpoint during the turn.
func HasAPIConfiguration() bool {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		home = filepath.Join(userHome, ".codex")
	}
	var config struct {
		ModelProvider string `toml:"model_provider"`
		OpenAIBaseURL string `toml:"openai_base_url"`
		Providers     map[string]struct {
			BaseURL            string `toml:"base_url"`
			EnvKey             string `toml:"env_key"`
			BearerToken        string `toml:"experimental_bearer_token"`
			RequiresOpenAIAuth bool   `toml:"requires_openai_auth"`
		} `toml:"model_providers"`
	}
	data, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err == nil && toml.Unmarshal(data, &config) != nil {
		return false
	}
	if config.ModelProvider == "" || config.ModelProvider == "openai" {
		baseURL := config.OpenAIBaseURL
		if baseURL == "" {
			baseURL = os.Getenv("OPENAI_BASE_URL")
		}
		return strings.TrimSpace(os.Getenv("CODEX_API_KEY")) != "" || isAPIEndpoint(baseURL)
	}

	selected, ok := config.Providers[config.ModelProvider]
	if !ok || selected.RequiresOpenAIAuth {
		return false
	}
	if selected.EnvKey != "" {
		return strings.TrimSpace(os.Getenv(selected.EnvKey)) != ""
	}
	return strings.TrimSpace(selected.BearerToken) != "" || isAPIEndpoint(selected.BaseURL)
}

func isAPIEndpoint(value string) bool {
	endpoint, err := url.Parse(value)
	return err == nil && (endpoint.Scheme == "http" || endpoint.Scheme == "https") && endpoint.Hostname() != ""
}
