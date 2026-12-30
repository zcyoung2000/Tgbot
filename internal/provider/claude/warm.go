package claude

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"slices"
	"sync"

	"tgbot/internal/provider"
	"tgbot/internal/provider/warm"
)

type streamProcess struct {
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	frames        chan []byte
	done          chan struct{}
	stopRequested chan struct{}
	stopOnce      sync.Once
	cleanupOnce   sync.Once
	fingerprint   [sha256.Size]byte
	session       string
	readErr       error
	waitErr       error
	stderr        streamStderr
	cleanup       func()
}

type streamStderr struct {
	mu   sync.Mutex
	text string
}

func (b *streamStderr) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.text += string(data)
	if len(b.text) > 8192 {
		b.text = b.text[len(b.text)-8192:]
	}
	return len(data), nil
}

func (b *streamStderr) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text
}

func streamFingerprint(p *StreamCLI, in provider.TurnInput) [sha256.Size]byte {
	env := in.CommandEnv()
	slices.Sort(env)
	data, _ := json.Marshal(struct {
		Command          string
		CWD              string
		Model            string
		System           string
		Ephemeral        bool
		MCPServers       []provider.MCPServer
		Env              []string
		PermissionArgs   []string
		SystemPromptArgs []string
		TurnUsageKey     string
		SupportsImages   bool
	}{
		Command:          p.Command,
		CWD:              in.CWD,
		Model:            in.Model,
		System:           in.System,
		Ephemeral:        in.Ephemeral,
		MCPServers:       in.MCPServers,
		Env:              env,
		PermissionArgs:   p.PermissionArgs,
		SystemPromptArgs: p.SystemPromptArgs,
		TurnUsageKey:     p.TurnUsageKey,
		SupportsImages:   p.SupportsImages,
	})
	return sha256.Sum256(data)
}

func (p *StreamCLI) startProcess(in provider.TurnInput, session string, fingerprint [sha256.Size]byte) (*streamProcess, error) {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages"}
	args = append(args, p.PermissionArgs...)
	if session != "" {
		args = append(args, "--resume", session)
	}
	if in.System != "" {
		args = append(args, "--append-system-prompt", in.System)
		args = append(args, p.SystemPromptArgs...)
	}
	cleanup := func() {}
	if len(in.MCPServers) > 0 {
		configPath, remove, err := writeMCPConfig(in.MCPServers)
		if err != nil {
			return nil, err
		}
		cleanup = remove
		args = append(args, "--mcp-config", configPath)
	}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	cmd := exec.CommandContext(context.Background(), p.Command, args...)
	provider.ConfigureCommand(cmd)
	cmd.Dir = in.CWD
	cmd.Env = in.CommandEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cleanup()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cleanup()
		return nil, err
	}
	process := &streamProcess{
		cmd: cmd, stdin: stdin, frames: make(chan []byte, 8), done: make(chan struct{}),
		stopRequested: make(chan struct{}), fingerprint: fingerprint, session: session, cleanup: cleanup,
	}
	cmd.Stderr = &process.stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		cleanup()
		return nil, err
	}
	go process.read(stdout)
	return process, nil
}

func (p *streamProcess) read(stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32*1024), 8*1024*1024)
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		select {
		case p.frames <- line:
		case <-p.stopRequested:
			p.readErr = io.EOF
			break
		}
		if p.readErr != nil {
			break
		}
	}
	if p.readErr == nil {
		p.readErr = scanner.Err()
		if p.readErr == nil {
			p.readErr = io.EOF
		}
	}
	if !errors.Is(p.readErr, io.EOF) {
		_ = provider.KillCommand(p.cmd)
	}
	p.waitErr = p.cmd.Wait()
	p.cleanupResources()
	close(p.frames)
	close(p.done)
	warm.Shared.Forget(p)
}

func (p *streamProcess) nextFrame(ctx context.Context) ([]byte, error) {
	select {
	case frame, ok := <-p.frames:
		if ok {
			return frame, nil
		}
		return nil, p.readErr
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *streamProcess) Stop() {
	p.stopOnce.Do(func() {
		close(p.stopRequested)
		_ = p.stdin.Close()
		_ = provider.KillCommand(p.cmd)
	})
	<-p.done
	p.cleanupResources()
}

func (p *streamProcess) Alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *streamProcess) exitError() error {
	select {
	case <-p.done:
		return p.waitErr
	default:
		return nil
	}
}

func (p *streamProcess) cleanupResources() {
	p.cleanupOnce.Do(func() {
		if p.cleanup != nil {
			p.cleanup()
		}
	})
}
