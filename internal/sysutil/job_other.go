//go:build !windows

package sysutil

import "os/exec"

// AttachKillOnExit is a no-op on non-Windows platforms where process-group cancellation is used.
func AttachKillOnExit(cmd *exec.Cmd) error {
	return nil
}
