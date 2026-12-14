package sysutil

import (
	"context"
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
