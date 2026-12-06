//go:build !windows

package agents

import (
	"os/exec"
	"syscall"
)

func configureCmdWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessTree terminates a process group cleanly on macOS/Linux (falling back to direct PID if PGID changed).
func killProcessTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	errGrp := syscall.Kill(-pid, syscall.SIGKILL)
	errPid := syscall.Kill(pid, syscall.SIGKILL)
	if errGrp == nil || errPid == nil || errPid == syscall.ESRCH {
		return nil
	}
	return errPid
}
