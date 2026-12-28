//go:build unix

package provider

import (
	"os/exec"
	"syscall"
	"time"
)

// ConfigureCommand isolates a provider subprocess in its own process group and
// ensures cancellation terminates the entire process tree cleanly.
func ConfigureCommand(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return KillCommand(cmd)
	}
}

// KillCommand terminates the subprocess and its process group when possible.
func KillCommand(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.Setpgid {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err == nil {
			return nil
		}
	}
	return cmd.Process.Kill()
}
