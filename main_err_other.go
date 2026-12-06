//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

func showFatalDialog(title, msg string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command(
			"osascript",
			"-e", "on run argv",
			"-e", "display alert (item 1 of argv) message (item 2 of argv) as critical",
			"-e", "end run",
			"--", title, msg,
		).Run()
	}
}
