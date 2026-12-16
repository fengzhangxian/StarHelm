//go:build windows

package sysutil

import (
	"slices"
	"testing"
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
