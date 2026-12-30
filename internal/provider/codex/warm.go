package codex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tgbot/internal/provider"
	"tgbot/internal/provider/warm"
)

const warmIdle = warm.Idle

func (p *Provider) takeWarm() *appServer {
	server, _ := warm.Shared.Take(p).(*appServer)
	return server
}

func (p *Provider) keepWarm(s *appServer, idle time.Duration) {
	warm.Shared.PutFor(p, s, idle)
}

func (s *appServer) forgetWarm() {
	warm.Shared.Forget(s)
}

// The runtime creates new tool sockets on every turn. Give the child stable
// paths in a private directory and bind them only while a turn owns it.
type appLaunch struct {
	env         []string
	sockets     map[string]string
	params      map[string]any
	fingerprint [sha256.Size]byte
}

func launchFor(in provider.TurnInput) appLaunch {
	launch := appLaunch{params: threadParams(in), sockets: make(map[string]string)}
	for _, value := range in.CommandEnv() {
		key, target, _ := strings.Cut(value, "=")
		switch key {
		case "TGBOT_SEND_SOCKET", "TGBOT_SKILL_SOCKET", "TGBOT_MANAGER_SOCKET", "TGBOT_SCHEDULE_SOCKET":
			launch.sockets[key] = target
			value = key + "="
		}
		launch.env = append(launch.env, value)
	}
	// JSON sorts map keys, including MCP server names, headers and env.
	data, _ := json.Marshal(launch.params)
	effectiveEnv := make(map[string]string, len(launch.env))
	for _, value := range launch.env {
		key, item, found := strings.Cut(value, "=")
		if found {
			effectiveEnv[key] = item
		}
	}
	keys := make([]string, 0, len(effectiveEnv))
	for key := range effectiveEnv {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var environment strings.Builder
	for _, key := range keys {
		environment.WriteString(key)
		environment.WriteByte('=')
		environment.WriteString(effectiveEnv[key])
		environment.WriteByte(0)
	}
	launch.fingerprint = sha256.Sum256([]byte(environment.String() + string(data)))
	return launch
}

func (s *appServer) bindSockets(sockets map[string]string) error {
	for name, target := range sockets {
		if err := os.Symlink(target, filepath.Join(s.socketDir, socketLinkName(name))); err != nil {
			return fmt.Errorf("bind Codex tool socket: %w", err)
		}
	}
	return nil
}

func (s *appServer) unbindSockets(sockets map[string]string) bool {
	for name := range sockets {
		if err := os.Remove(filepath.Join(s.socketDir, socketLinkName(name))); err != nil {
			return false
		}
	}
	return true
}

func socketLinkName(environmentName string) string {
	switch environmentName {
	case "TGBOT_SEND_SOCKET":
		return "send"
	case "TGBOT_SKILL_SOCKET":
		return "skill"
	case "TGBOT_MANAGER_SOCKET":
		return "manager"
	case "TGBOT_SCHEDULE_SOCKET":
		return "schedule"
	default:
		return "tool"
	}
}

func (launch appLaunch) start(cwd string) (*appServer, error) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &appServer{
		ctx: ctx, cancel: cancel, done: make(chan struct{}), fingerprint: launch.fingerprint,
		pending: make(map[uint64]chan rpcReply), notifications: make(chan notification, 256),
	}
	cmd := exec.CommandContext(ctx, "codex", "app-server", "--stdio")
	s.cmd = cmd
	provider.ConfigureCommand(cmd)
	cmd.Dir = cwd
	cmd.Env = launch.env
	cmd.Stderr = &s.stderr
	var err error
	defer func() {
		if cmd.Process == nil {
			cancel()
			if s.stdin != nil {
				_ = s.stdin.Close()
			}
			if s.socketDir != "" {
				_ = os.RemoveAll(s.socketDir)
			}
		}
	}()
	if len(launch.sockets) > 0 {
		s.socketDir, err = os.MkdirTemp("", "codex-")
		if err != nil {
			return nil, err
		}
		if err := s.bindSockets(launch.sockets); err != nil {
			return nil, err
		}
		for i, value := range cmd.Env {
			key, _, _ := strings.Cut(value, "=")
			if _, ok := launch.sockets[key]; ok {
				cmd.Env[i] = key + "=" + filepath.Join(s.socketDir, socketLinkName(key))
			}
		}
	}
	s.stdin, err = cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start Codex app-server: %w", err)
	}
	go func() {
		s.read(ctx, stdout)
		cancel()
		s.waitErr = cmd.Wait()
		if s.socketDir != "" {
			_ = os.RemoveAll(s.socketDir)
		}
		close(s.done)
		s.forgetWarm()
	}()
	return s, nil
}

func (s *appServer) stop() {
	s.cancel()
	<-s.done
}

func (s *appServer) Stop() { s.stop() }

func (s *appServer) Alive() bool {
	if s.ctx.Err() != nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// Keep only recent diagnostics, and reset them when reattaching a turn.
type appStderr struct {
	mu   sync.Mutex
	text string
}

func (b *appStderr) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.text += string(data)
	if len(b.text) > 8192 {
		b.text = b.text[len(b.text)-8192:]
	}
	return len(data), nil
}

func (b *appStderr) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text
}

func (b *appStderr) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.text = ""
}
