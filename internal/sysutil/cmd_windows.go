//go:build windows

package sysutil

import (
	"os/exec"
	"syscall"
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
