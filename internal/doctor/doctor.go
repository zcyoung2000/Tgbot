package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/provider"
	"tgbot/internal/provider/codex"
	"tgbot/internal/transcribe"
	"tgbot/internal/tts"
)

// Check describes a single diagnostic finding.
type Check struct {
	Level   string `json:"level"` // OK | WARN | FAIL
	Area    string `json:"area"`
	Message string `json:"message"`
}

// Run executes diagnostic checks against the configured Tgbot instance.
// SupervisorStatusFn is optional; when provided it reports live supervisor state.
func Run(configPath string, supervisorCheck func(dataDir string) (int, error)) []Check {
	var checks []Check
	add := func(level, area, msg string) {
		checks = append(checks, Check{Level: level, Area: area, Message: msg})
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		add("FAIL", "config", fmt.Sprintf("cannot load %s: %v", configPath, err))
		return checks
	}
	add("OK", "config", fmt.Sprintf("loaded %s (%d registered bots)", configPath, len(cfg.Bots)))

	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		add("FAIL", "dataDir", err.Error())
	} else if info, statErr := os.Stat(dataDir); statErr != nil {
		add("WARN", "dataDir", fmt.Sprintf("%s does not exist yet", dataDir))
	} else if !info.IsDir() {
		add("FAIL", "dataDir", fmt.Sprintf("%s is not a directory", dataDir))
	} else if info.Mode().Perm()&0o077 != 0 {
		add("WARN", "dataDir", fmt.Sprintf("%s permissions are %04o (recommend 0700)", dataDir, info.Mode().Perm()))
	} else {
		add("OK", "dataDir", fmt.Sprintf("%s (mode %04o)", dataDir, info.Mode().Perm()))
	}

	if !cfg.WebApp.ServerEnabled() {
		add("OK", "webapp", "disabled")
	} else {
		host, _, _ := net.SplitHostPort(cfg.WebApp.ListenAddr())
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			add("WARN", "webapp", fmt.Sprintf("listening on non-loopback %s; prefer 127.0.0.1 behind HTTPS proxy", cfg.WebApp.ListenAddr()))
		} else if cfg.WebApp.HasPublicURL() {
			add("OK", "webapp", fmt.Sprintf("enabled (%s -> %s)", cfg.WebApp.ListenAddr(), cfg.WebApp.PublicURL))
		} else {
			add("OK", "webapp", fmt.Sprintf("listening on %s (set webApp.publicUrl over HTTPS to open in Telegram)", cfg.WebApp.ListenAddr()))
		}
	}

	if vault, vaultErr := credentials.Open(cfg.DataDir); vaultErr != nil {
		add("FAIL", "vault", vaultErr.Error())
	} else {
		add("OK", "vault", "master key and credentials directory verified")
		if lock, lockErr := vault.RLock(); lockErr != nil {
			add("WARN", "lock", lockErr.Error())
		} else {
			_ = lock.Close()
			add("OK", "lock", "management.lock is available")
		}
	}

	if supervisorCheck != nil {
		if count, ctrlErr := supervisorCheck(cfg.DataDir); ctrlErr != nil {
			add("WARN", "supervisor", "control socket not reachable (service may be stopped)")
		} else {
			add("OK", "supervisor", fmt.Sprintf("running (%d bots reported)", count))
		}
	}

	installedCount := 0
	for _, name := range provider.SupportedNames() {
		cmdName := provider.CommandName(name)
		if !provider.Available(name) {
			add("WARN", "provider:"+name, fmt.Sprintf("%s not found on PATH", cmdName))
			continue
		}
		installedCount++
		if err := providerAuth(provider.CanonicalName(name)); err != nil {
			add("WARN", "provider:"+name, err.Error())
		} else {
			add("OK", "provider:"+name, fmt.Sprintf("%s available and authenticated", cmdName))
		}
	}
	if installedCount == 0 {
		add("FAIL", "providers", "no supported provider CLI found on PATH")
	}

	for _, b := range cfg.Bots {
		if err := b.Validate(); err != nil {
			add("FAIL", "bot:"+b.ID, err.Error())
			continue
		}
		if info, statErr := os.Stat(b.Workspace); statErr != nil || !info.IsDir() {
			add("FAIL", "bot:"+b.ID, fmt.Sprintf("workspace unavailable: %s", b.Workspace))
			continue
		}
		add("OK", "bot:"+b.ID, fmt.Sprintf("provider=%s workspace=%s", b.Provider, b.Workspace))
	}

	if tr := transcribe.FromEnv(); tr != nil {
		add("OK", "stt", fmt.Sprintf("backend=%s", tr.Name()))
	} else {
		add("WARN", "stt", "not configured (voice/audio messages disabled)")
	}
	if synth := tts.FromEnv(); synth != nil {
		add("OK", "tts", fmt.Sprintf("backend=%s", synth.Name()))
	} else {
		add("OK", "tts", "disabled (set TGBOT_TTS_PROVIDER to enable voice replies)")
	}

	return checks
}

func providerAuth(canonical string) error {
	var cmdName string
	var args []string
	switch canonical {
	case "codex":
		cmdName, args = "codex", []string{"login", "status"}
	case "claude":
		cmdName, args = "claude", []string{"auth", "status"}
	case "antigravity":
		cmdName, args = "agy", []string{"login", "--status"}
	case "pi", "codebuddy":
		return nil
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, cmdName, args...).Output()
	if err != nil {
		if canonical == "codex" && codex.HasAPIConfiguration() {
			return nil
		}
		return fmt.Errorf("%s auth check failed (not logged in?)", cmdName)
	}
	if canonical == "claude" {
		var status struct {
			LoggedIn bool
		}
		if json.Unmarshal(output, &status) != nil || !status.LoggedIn {
			return errors.New("claude is not logged in")
		}
	}
	return nil
}
