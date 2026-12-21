//go:build !windows

package updater

import "os/exec"

func setWindowsSwapCmdLine(cmd *exec.Cmd, cmdLine string) {}
