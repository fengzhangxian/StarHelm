//go:build !windows

package sysutil

import "os/exec"

// HideCmdWindow is a no-op on macOS/Linux where child processes do not allocate a visible console window.
func HideCmdWindow(cmd *exec.Cmd) {}

// HideCmdWindowNoConsole is a no-op on macOS/Linux.
func HideCmdWindowNoConsole(cmd *exec.Cmd) {}
