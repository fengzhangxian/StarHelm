//go:build windows

package sysutil

import (
	"os/exec"
	"syscall"
)

// HideCmdWindow prevents console window flashes on Windows GUI builds.
func HideCmdWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

// HideCmdWindowNoConsole hides the window and passes CREATE_NO_WINDOW (0x08000000).
func HideCmdWindowNoConsole(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
