package codex

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHasAPIConfiguration(t *testing.T) {
	const gatewayURL = `base_url = "http://127.0.0.1:3425/v1"` + "\n"
	const gateway = `model_provider = "magpie"` + "\n[model_providers.magpie]\n"
	for _, test := range []struct {
		name   string
		config string
		env    map[string]string
		want   bool
	}{
		{name: "unconfigured"},
		{name: "selected gateway", config: gateway + gatewayURL, want: true},
		{name: "selected gateway with key", config: gateway + gatewayURL + `env_key = "TEST_GATEWAY_KEY"`, env: map[string]string{"TEST_GATEWAY_KEY": "sample"}, want: true},
		{name: "selected gateway missing key", config: gateway + gatewayURL + `env_key = "TEST_GATEWAY_KEY"`},
		{name: "selected gateway requires login", config: gateway + gatewayURL + "requires_openai_auth = true"},
		{name: "invalid gateway URL", config: gateway + `base_url = "http:///v1"`},
		{name: "unselected gateway", config: "[model_providers.magpie]\n" + gatewayURL},
		{name: "unknown provider", config: `model_provider = "unknown"`, env: map[string]string{"CODEX_API_KEY": "sample"}},
		{name: "invalid TOML", config: gateway + gatewayURL + "[invalid"},
		{name: "Codex exec key", env: map[string]string{"CODEX_API_KEY": "sample"}, want: true},
		{name: "OpenAI gateway config", config: `openai_base_url = "https://gateway.example/v1"`, want: true},
		{name: "OpenAI gateway environment", env: map[string]string{"OPENAI_BASE_URL": "https://gateway.example/v1"}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			codexHome := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CODEX_HOME", codexHome)
			t.Setenv("CODEX_API_KEY", "")
			t.Setenv("OPENAI_BASE_URL", "")
			t.Setenv("TEST_GATEWAY_KEY", "")
			for key, value := range test.env {
				t.Setenv(key, value)
			}
			defaultHome := filepath.Join(home, ".codex")
			if err := os.Mkdir(defaultHome, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(defaultHome, "config.toml"), []byte(gateway+gatewayURL), 0o600); err != nil {
				t.Fatal(err)
			}
			if test.config != "" {
				if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(test.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := HasAPIConfiguration(); got != test.want {
				t.Fatalf("HasAPIConfiguration() = %v, want %v", got, test.want)
			}
		})
	}
}
