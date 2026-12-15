//go:build !windows

package sysutil

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"strings"
	"sync"
)

// HiddenStreamProcess represents a running streaming child process with standard lifecycle cleanup.
type HiddenStreamProcess struct {
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	Stderr io.ReadCloser

	cmd      *exec.Cmd
	pid      int
	waitOnce sync.Once
	waitErr  error
}

func (p *HiddenStreamProcess) PID() int {
	if p == nil {
		return 0
	}
	return p.pid
}

func (p *HiddenStreamProcess) Kill() error {
	if p == nil || p.cmd == nil {
		return nil
	}
	if p.cmd.Cancel != nil {
		return p.cmd.Cancel()
	}
	if p.cmd.Process != nil {
		return p.cmd.Process.Kill()
	}
	return nil
}

func (p *HiddenStreamProcess) Wait() error {
	if p == nil || p.cmd == nil {
		return nil
	}
	p.waitOnce.Do(func() {
		p.waitErr = p.cmd.Wait()
	})
	return p.waitErr
}

// EnsureHiddenDesktop is a no-op on non-Windows platforms.
func EnsureHiddenDesktop() (string, bool) { return "", false }

// RunHiddenCombinedOutput executes a command and returns combined stdout+stderr output.
func RunHiddenCombinedOutput(ctx context.Context, exe string, args []string, dir string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	ConfigureCmdLifecycle(cmd)
	return cmd.CombinedOutput()
}

// StartHiddenProcess launches a streaming child process with standard lifecycle cleanup.
func StartHiddenProcess(ctx context.Context, exe string, args []string, dir string, env []string) (*HiddenStreamProcess, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	ConfigureCmdLifecycle(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	return &HiddenStreamProcess{
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
		cmd:    cmd,
		pid:    pid,
	}, nil
}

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
