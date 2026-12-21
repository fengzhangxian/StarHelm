//go:build windows

package updater

import (
	"os/exec"
	"syscall"
)

// setWindowsSwapCmdLine assigns SysProcAttr.CmdLine while preserving existing
// attributes such as HideWindow and CreationFlags set by sysutil.HideCmdWindowNoConsole.
func setWindowsSwapCmdLine(cmd *exec.Cmd, cmdLine string) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CmdLine = cmdLine
}
