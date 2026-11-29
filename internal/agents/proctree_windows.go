//go:build windows

package agents

import (
	"context"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

func configureCmdWindow(cmd *exec.Cmd) {
	// CREATE_NO_WINDOW (0x08000000) avoids spawning a hidden conhost.exe on every 3s poll from -H=windowsgui.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | 0x08000000,
	}
}

// killProcessTree terminates a process and all its child processes cleanly on Windows (§4.8 / G2).
func killProcessTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tk := exec.CommandContext(ctx, "taskkill.exe", "/T", "/F", "/PID", fmt.Sprintf("%d", pid))
	tk.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return tk.Run()
}
