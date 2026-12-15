package sysutil

import (
	"context"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRunHiddenProcessCapturesOutputAndStdin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var exe string
	var args []string
	if runtime.GOOS == "windows" {
		exe = "cmd.exe"
		args = []string{"/C", "echo hello-hidden-stdout && echo hello-hidden-stderr 1>&2"}
	} else {
		exe = "sh"
		args = []string{"-c", "echo hello-hidden-stdout; echo hello-hidden-stderr >&2"}
	}

	stdout, stderr, err := RunHiddenProcess(ctx, exe, args, "", nil, "")
	if err != nil {
		t.Fatalf("RunHiddenProcess failed: %v (stdout=%q stderr=%q)", err, string(stdout), string(stderr))
	}
	if !strings.Contains(string(stdout), "hello-hidden-stdout") {
		t.Fatalf("expected stdout to contain marker, got %q", string(stdout))
	}
	if !strings.Contains(string(stderr), "hello-hidden-stderr") {
		t.Fatalf("expected stderr to contain marker, got %q", string(stderr))
	}
}

func TestRunHiddenProcessRespectsContextCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()

	var exe string
	var args []string
	if runtime.GOOS == "windows" {
		exe = "powershell.exe"
		args = []string{"-NoProfile", "-Command", "Start-Sleep -Seconds 15"}
	} else {
		exe = "sh"
		args = []string{"-c", "sleep 15"}
	}

	start := time.Now()
	_, _, err := RunHiddenProcess(ctx, exe, args, "", nil, "")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected error on context timeout, got nil")
	}
	if elapsed > 6*time.Second {
		t.Fatalf("expected process tree termination promptly after cancel, took %v", elapsed)
	}
}

func TestStartHiddenProcessStreamsAndExitsCleanly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var exe string
	var args []string
	if runtime.GOOS == "windows" {
		exe = "cmd.exe"
		args = []string{"/C", "echo stream-out-line && echo stream-err-line 1>&2"}
	} else {
		exe = "sh"
		args = []string{"-c", "echo stream-out-line; echo stream-err-line >&2"}
	}

	proc, err := StartHiddenProcess(ctx, exe, args, "", nil)
	if err != nil {
		t.Fatalf("StartHiddenProcess failed: %v", err)
	}
	_ = proc.Stdin.Close()
	outBytes, _ := io.ReadAll(proc.Stdout)
	errBytes, _ := io.ReadAll(proc.Stderr)
	_ = proc.Stdout.Close()
	_ = proc.Stderr.Close()
	if waitErr := proc.Wait(); waitErr != nil {
		t.Fatalf("Wait returned error: %v (stdout=%q stderr=%q)", waitErr, string(outBytes), string(errBytes))
	}
	if !strings.Contains(string(outBytes), "stream-out-line") {
		t.Fatalf("expected stdout marker, got %q", string(outBytes))
	}
	if !strings.Contains(string(errBytes), "stream-err-line") {
		t.Fatalf("expected stderr marker, got %q", string(errBytes))
	}
}

func TestStartHiddenProcessKillTerminatesPromptly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var exe string
	var args []string
	if runtime.GOOS == "windows" {
		exe = "powershell.exe"
		args = []string{"-NoProfile", "-Command", "Start-Sleep -Seconds 15"}
	} else {
		exe = "sh"
		args = []string{"-c", "sleep 15"}
	}

	proc, err := StartHiddenProcess(ctx, exe, args, "", nil)
	if err != nil {
		t.Fatalf("StartHiddenProcess failed: %v", err)
	}
	_ = proc.Stdin.Close()
	start := time.Now()
	time.AfterFunc(200*time.Millisecond, func() {
		_ = proc.Kill()
	})
	_, _ = io.ReadAll(proc.Stdout)
	_, _ = io.ReadAll(proc.Stderr)
	_ = proc.Stdout.Close()
	_ = proc.Stderr.Close()
	waitErr := proc.Wait()
	elapsed := time.Since(start)
	if waitErr == nil {
		t.Fatalf("expected non-nil error after Kill")
	}
	if elapsed > 6*time.Second {
		t.Fatalf("expected prompt termination after Kill, took %v", elapsed)
	}
}
