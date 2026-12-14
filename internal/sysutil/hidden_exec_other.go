//go:build !windows

package sysutil

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
)

// RunHiddenProcess executes a command capturing stdout/stderr with standard lifecycle cleanup.
func RunHiddenProcess(ctx context.Context, exe string, args []string, dir string, env []string, stdin string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	ConfigureCmdLifecycle(cmd)
	err := cmd.Run()
	return stdoutBuf.Bytes(), stderrBuf.Bytes(), err
}
