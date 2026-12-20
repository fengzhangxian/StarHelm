//go:build windows

package sysutil

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestWithNoBgUpdaterEnv(t *testing.T) {
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "")
	t.Setenv("DISABLE_AUTOUPDATER", "")
	t.Setenv("DISABLE_AUTO_UPDATE", "")

	env := withNoBgUpdaterEnv(nil)
	for _, want := range []string{
		"AGY_CLI_DISABLE_AUTO_UPDATE=true",
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_AUTO_UPDATE=true",
	} {
		if !slices.Contains(env, want) {
			t.Fatalf("expected %q in withNoBgUpdaterEnv(nil), not found", want)
		}
	}

	custom := withNoBgUpdaterEnv([]string{"FOO=bar", "AGY_CLI_DISABLE_AUTO_UPDATE="})
	if !slices.Contains(custom, "AGY_CLI_DISABLE_AUTO_UPDATE=true") {
		t.Fatalf("expected empty AGY_CLI_DISABLE_AUTO_UPDATE upgraded to true, got: %v", custom)
	}
	if !slices.Contains(custom, "FOO=bar") {
		t.Fatalf("expected custom env preserved, got: %v", custom)
	}
}

func TestHiddenStreamProcessConcurrentKillWait(t *testing.T) {
	for i := 0; i < 6; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		hp, err := StartHiddenProcess(ctx, "cmd.exe", []string{"/c", "exit 0"}, "", nil)
		if err != nil {
			cancel()
			t.Fatalf("StartHiddenProcess iter %d: %v", i, err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = hp.Kill()
		}()
		go func() {
			defer wg.Done()
			_ = hp.Wait()
		}()
		wg.Wait()
		// Subsequent Kill/Wait calls after handles are closed and zeroed must remain safe no-ops.
		_ = hp.Kill()
		_ = hp.Wait()
		cancel()
	}
}
