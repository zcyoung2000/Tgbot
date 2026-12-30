package pi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"sync"

	"tgbot/internal/provider"
	"tgbot/internal/provider/warm"
)

type rpcProcess struct {
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	frames        chan []byte
	done          chan struct{}
	stopRequested chan struct{}
	stopOnce      sync.Once
	cleanupOnce   sync.Once
	mu            sync.Mutex
	nextRequest   uint64
	readErr       error
	waitErr       error
	stderr        piStderr
	fingerprint   [sha256.Size]byte
	sessionFile   string
	cleanup       func()
}

type piStderr struct {
	mu   sync.Mutex
	text string
}

func (b *piStderr) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.text += string(data)
	if len(b.text) > 8192 {
		b.text = b.text[len(b.text)-8192:]
	}
	return len(data), nil
}

func (b *piStderr) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text
}

func piFingerprint(in provider.TurnInput, sessionFile string) [sha256.Size]byte {
	env := in.CommandEnv()
	slices.Sort(env)
	data, _ := json.Marshal(struct {
		Command    string
		CWD        string
		Model      string
		System     string
		AgentDir   string
		Session    string
		Ephemeral  bool
		MCPServers []provider.MCPServer
		Env        []string
	}{
		Command:    "pi --mode rpc",
		CWD:        in.CWD,
		Model:      in.Model,
		System:     in.System,
		AgentDir:   in.AgentDir,
		Session:    sessionFile,
		Ephemeral:  in.Ephemeral,
		MCPServers: in.MCPServers,
		Env:        env,
	})
	return sha256.Sum256(data)
}

func (p *rpcProcess) nextID(prefix string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextRequest++
	return prefix + "-" + strconv.FormatUint(p.nextRequest, 10)
}

func (p *rpcProcess) nextFrame(ctx context.Context) ([]byte, error) {
	select {
	case frame, ok := <-p.frames:
		if ok {
			return frame, nil
		}
		if p.readErr != nil {
			return nil, p.readErr
		}
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *rpcProcess) closeInput() { _ = p.stdin.Close() }

func (p *rpcProcess) read(stdout io.Reader) {
	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := readPiLine(reader, piMaxRPCFrameBytes)
		if err != nil {
			p.readErr = err
			if err != io.EOF {
				_ = provider.KillCommand(p.cmd)
			}
			break
		}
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
	p.waitErr = p.cmd.Wait()
	p.cleanupResources()
	close(p.frames)
	close(p.done)
	warm.Shared.Forget(p)
}

func (p *rpcProcess) cleanupResources() {
	p.cleanupOnce.Do(func() {
		if p.cleanup != nil {
			p.cleanup()
		}
	})
}

func (p *rpcProcess) Stop() {
	p.stopOnce.Do(func() {
		close(p.stopRequested)
		_ = p.stdin.Close()
		_ = provider.KillCommand(p.cmd)
	})
	<-p.done
	p.cleanupResources()
}

func (p *rpcProcess) Alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *rpcProcess) exitError() error {
	select {
	case <-p.done:
		return p.waitErr
	default:
		return nil
	}
}

func (p *Provider) startProcess(in provider.TurnInput, fingerprint [sha256.Size]byte) (*rpcProcess, error) {
	args := []string{"--mode", "rpc"}
	if in.Ephemeral {
		args = append(args, "--no-session")
	} else {
		args = append(args, "--session", p.sessionFile)
	}
	args = append(args, "--no-extensions")
	cleanup := func() {}
	if in.AgentDir == "" && len(in.MCPServers) > 0 {
		tempAgentDir, remove, err := writeFallbackPiMCPDir(in.MCPServers)
		if err != nil {
			return nil, err
		}
		cleanup = remove
		in.AgentDir = tempAgentDir
	}
	if in.AgentDir != "" {
		args = append(args, "--agent-dir", in.AgentDir)
	}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.System != "" {
		args = append(args, "--append-system-prompt", in.System)
	}
	cmd := exec.CommandContext(context.Background(), "pi", args...)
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
	process := &rpcProcess{
		cmd: cmd, stdin: stdin, frames: make(chan []byte, 2), done: make(chan struct{}),
		stopRequested: make(chan struct{}), fingerprint: fingerprint, sessionFile: p.sessionFile, cleanup: cleanup,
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
