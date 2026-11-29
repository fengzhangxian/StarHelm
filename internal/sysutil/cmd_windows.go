//go:build windows

package sysutil

import (
	"context"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// HideCmdWindow prevents console window flashes (including Windows 11 Windows Terminal / conhost)
// on Windows GUI builds by passing both HideWindow and CREATE_NO_WINDOW (0x08000000).
func HideCmdWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
}

// HideCmdWindowNoConsole hides the window and passes CREATE_NO_WINDOW (0x08000000).
func HideCmdWindowNoConsole(cmd *exec.Cmd) {
	HideCmdWindow(cmd)
}

// ConfigureCmdLifecycle hides the console window, kills the full process tree on context cancellation
// (preventing .cmd -> node.exe orphan pipe hangs on Windows), and caps stdout/stderr drain via WaitDelay.
func ConfigureCmdLifecycle(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	HideCmdWindow(cmd)
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		pid := cmd.Process.Pid
		if pid > 0 {
			tCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			tk := exec.CommandContext(tCtx, "taskkill.exe", "/PID", strconv.Itoa(pid), "/T", "/F")
			HideCmdWindow(tk)
			_ = tk.Run()
			cancel()
		}
		return cmd.Process.Kill()
	}
}
