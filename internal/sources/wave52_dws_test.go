package sources

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func writeFakeDWSExecutable(t *testing.T, dir, name, winBody, unixBody string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		p := filepath.Join(dir, name+".cmd")
		if err := os.WriteFile(p, []byte(winBody), 0o755); err != nil {
			t.Fatalf("write fake windows dws: %v", err)
		}
		return p
	}
	p := filepath.Join(dir, name+".sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+unixBody), 0o755); err != nil {
		t.Fatalf("write fake unix dws: %v", err)
	}
	return p
}

func waitDWSLoginNotInFlight(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for dwsLoginInFlight.Load() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for dwsLoginInFlight to clear")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWave52StartDWSLoginFallbackPreservesFastStderr(t *testing.T) {
	waitDWSLoginNotInFlight(t)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")

	winBody := "@echo off\r\n" +
		"if \"%~1\"==\"auth\" if \"%~2\"==\"status\" (\r\n" +
		"  echo {\"authenticated\":true,\"token_valid\":true}\r\n" +
		"  exit /b 0\r\n" +
		")\r\n" +
		"echo %*>>\"" + logPath + "\"\r\n" +
		"if \"%~4\"==\"--no-browser\" (\r\n" +
		"  echo Error: unknown flag: --no-browser 1>&2\r\n" +
		"  exit /b 1\r\n" +
		")\r\n" +
		"echo Open https://login.dingtalk.com/oauth2/challenge?code=wave52\r\n" +
		"exit /b 0\r\n"

	unixBody := "if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then\n" +
		"  echo '{\"authenticated\":true,\"token_valid\":true}'\n" +
		"  exit 0\n" +
		"fi\n" +
		"echo \"$*\" >> \"" + logPath + "\"\n" +
		"if [ \"$4\" = \"--no-browser\" ]; then\n" +
		"  echo 'Error: unknown flag: --no-browser' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"echo 'Open https://login.dingtalk.com/oauth2/challenge?code=wave52'\n" +
		"exit 0\n"

	bin := writeFakeDWSExecutable(t, dir, "fake_dws_fallback", winBody, unixBody)
	cfg := domain.AppSettings{DWSPath: bin}

	urlCh := make(chan string, 2)
	doneCh := make(chan error, 1)
	err := StartDWSLoginWithHooks(
		context.Background(),
		cfg,
		func(u string) error { return nil },
		func(authURL string, _ error) { urlCh <- authURL },
		func(_ domain.DWSStatus, doneErr error) { doneCh <- doneErr },
	)
	if err != nil {
		t.Fatalf("StartDWSLoginWithHooks failed: %v", err)
	}

	select {
	case doneErr := <-doneCh:
		if doneErr != nil {
			t.Fatalf("expected fallback login to succeed, got err: %v", doneErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for StartDWSLoginWithHooks fallback completion")
	}
	waitDWSLoginNotInFlight(t)

	select {
	case gotURL := <-urlCh:
		if !strings.Contains(gotURL, "https://login.dingtalk.com/oauth2/challenge?code=wave52") {
			t.Fatalf("unexpected auth URL: %q", gotURL)
		}
	default:
		t.Fatal("expected onURL callback to receive OAuth URL on fallback run")
	}

	rawLog, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("read calls.log: %v", readErr)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 invocations (first --no-browser, then fallback), got %d:\n%s", len(lines), string(rawLog))
	}
	if !strings.Contains(lines[0], "--no-browser") || strings.Contains(lines[1], "--no-browser") {
		t.Fatalf("unexpected invocation sequence:\n%s", string(rawLog))
	}
}

func TestWave52StartDWSLoginFastStderrHintNotTruncated(t *testing.T) {
	waitDWSLoginNotInFlight(t)
	dir := t.TempDir()

	winBody := "@echo off\r\n" +
		"if \"%~1\"==\"auth\" if \"%~2\"==\"status\" (\r\n" +
		"  echo {\"authenticated\":false,\"token_valid\":false}\r\n" +
		"  exit /b 0\r\n" +
		")\r\n" +
		"echo {\"error\":{\"message\":\"wave52-stderr-marker-98765\"}} 1>&2\r\n" +
		"exit /b 1\r\n"

	unixBody := "if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then\n" +
		"  echo '{\"authenticated\":false,\"token_valid\":false}'\n" +
		"  exit 0\n" +
		"fi\n" +
		"echo '{\"error\":{\"message\":\"wave52-stderr-marker-98765\"}}' >&2\n" +
		"exit 1\n"

	bin := writeFakeDWSExecutable(t, dir, "fake_dws_stderr", winBody, unixBody)
	cfg := domain.AppSettings{DWSPath: bin}

	doneCh := make(chan error, 1)
	if err := StartDWSLoginWithHooks(
		context.Background(),
		cfg,
		nil,
		nil,
		func(_ domain.DWSStatus, doneErr error) { doneCh <- doneErr },
	); err != nil {
		t.Fatalf("StartDWSLoginWithHooks failed: %v", err)
	}

	select {
	case doneErr := <-doneCh:
		if doneErr == nil || !strings.Contains(doneErr.Error(), "wave52-stderr-marker-98765") {
			t.Fatalf("expected fast-exiting stderr marker preserved in error, got: %v", doneErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for fast-exiting stderr login failure")
	}
	waitDWSLoginNotInFlight(t)
}

func TestWave52StartDWSLoginCancelUnblocksPipeDrain(t *testing.T) {
	waitDWSLoginNotInFlight(t)
	dir := t.TempDir()

	winBody := "@echo off\r\n" +
		"if \"%~1\"==\"auth\" if \"%~2\"==\"status\" (\r\n" +
		"  echo {\"authenticated\":false,\"token_valid\":false}\r\n" +
		"  exit /b 0\r\n" +
		")\r\n" +
		"echo waiting https://login.dingtalk.com/oauth2/challenge?code=cancel\r\n" +
		"ping -n 30 127.0.0.1 >nul\r\n" +
		"exit /b 0\r\n"

	unixBody := "if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then\n" +
		"  echo '{\"authenticated\":false,\"token_valid\":false}'\n" +
		"  exit 0\n" +
		"fi\n" +
		"echo 'waiting https://login.dingtalk.com/oauth2/challenge?code=cancel'\n" +
		"sleep 30\n" +
		"exit 0\n"

	bin := writeFakeDWSExecutable(t, dir, "fake_dws_cancel", winBody, unixBody)
	cfg := domain.AppSettings{DWSPath: bin}

	urlCh := make(chan string, 1)
	doneCh := make(chan error, 1)
	if err := StartDWSLoginWithHooks(
		context.Background(),
		cfg,
		func(string) error { return nil },
		func(authURL string, _ error) { urlCh <- authURL },
		func(_ domain.DWSStatus, doneErr error) { doneCh <- doneErr },
	); err != nil {
		t.Fatalf("StartDWSLoginWithHooks failed: %v", err)
	}

	select {
	case <-urlCh:
	case <-time.After(10 * time.Second):
		CancelDWSLogin()
		t.Fatal("timed out waiting for fake dws to emit URL before cancel")
	}

	start := time.Now()
	if !CancelDWSLogin() {
		t.Fatal("expected CancelDWSLogin to return true while login is active")
	}

	select {
	case doneErr := <-doneCh:
		if !errors.Is(doneErr, ErrDWSLoginCancelled) {
			t.Fatalf("expected ErrDWSLoginCancelled, got: %v", doneErr)
		}
		if elapsed := time.Since(start); elapsed > 6*time.Second {
			t.Fatalf("expected cancellation to unblock pipe drain promptly, took %v", elapsed)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for cancelled dws login to unblock pipe drain")
	}
	waitDWSLoginNotInFlight(t)
}
