//go:build !windows

package sysutil

import (
	"os/exec"
	"syscall"
	"time"
)

// HideCmdWindow is a no-op on macOS/Linux where child processes do not allocate a visible console window.
func HideCmdWindow(cmd *exec.Cmd) {}

// HideCmdWindowNoConsole is a no-op on macOS/Linux.
func HideCmdWindowNoConsole(cmd *exec.Cmd) {}

// ConfigureCmdLifecycle places the child into its own process group, kills the whole group on cancel, and sets WaitDelay.
func ConfigureCmdLifecycle(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		pid := cmd.Process.Pid
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		return cmd.Process.Kill()
	}
}
