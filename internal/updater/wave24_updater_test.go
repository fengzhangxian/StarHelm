package updater

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPortableRelaunchArgsTrailingBackslashNoQuoteEscapeBug(t *testing.T) {
	launchArgs := extractPortableRelaunchArgs([]string{
		"--autostart",
		"--data-dir", `D:\StarHelmData\`,
		"--no-autostart-sync",
	})
	if len(launchArgs) != 3 || launchArgs[0] != "--data-dir" || launchArgs[1] != `D:\StarHelmData` || launchArgs[2] != "--no-autostart-sync" {
		t.Fatalf("expected sanitized relaunch args without trailing backslash, got %#v", launchArgs)
	}

	formatted := formatCmdLaunchArgs(launchArgs)
	want := ` "--data-dir" "D:\StarHelmData" "--no-autostart-sync"`
	if formatted != want {
		t.Fatalf("unexpected formatted launch args:\n got: %s\nwant: %s", formatted, want)
	}
	if strings.Contains(formatted, `\"`) {
		t.Fatalf("formatted launch args must not contain quote-escaping backslash sequence: %s", formatted)
	}

	// Multiple trailing backslashes are also trimmed cleanly.
	multiArgs := extractPortableRelaunchArgs([]string{"--data-dir", `D:\StarHelmData\\\`})
	if len(multiArgs) != 2 || multiArgs[1] != `D:\StarHelmData` {
		t.Fatalf("expected multiple trailing backslashes trimmed, got %#v", multiArgs)
	}

	// Drive root (e.g. C:\) keeps its root backslash and doubles it before the closing quote for Windows CRT argv safety.
	rootArgs := extractPortableRelaunchArgs([]string{"--data-dir", `C:\`})
	if len(rootArgs) != 2 || rootArgs[1] != `C:\` {
		t.Fatalf("expected drive root preserved, got %#v", rootArgs)
	}
	rootFormatted := formatCmdLaunchArgs(rootArgs)
	if rootFormatted != ` "--data-dir" "C:\\"` {
		t.Fatalf("expected drive root trailing backslash doubled before closing quote, got %q", rootFormatted)
	}
}

func TestWindowsPortableSwapScriptRollbackCleansUpNewExe(t *testing.T) {
	exePath := `D:\Portable\StarHelm.exe`
	newExePath := `D:\Portable\StarHelm.exe.new`
	launchArgs := extractPortableRelaunchArgs([]string{"--data-dir", `D:\StarHelmData\`})

	script := buildWindowsPortableSwapScript(9001, exePath, newExePath, launchArgs)
	rollbackIdx := strings.Index(script, ":rollback")
	swappedIdx := strings.Index(script, ":swapped")
	if rollbackIdx < 0 || swappedIdx < 0 || rollbackIdx >= swappedIdx {
		t.Fatalf("expected :rollback section before :swapped in script:\n%s", script)
	}
	rollbackSection := script[rollbackIdx:swappedIdx]

	wantRestore := `if not exist "D:\Portable\StarHelm.exe" if exist "D:\Portable\StarHelm.exe.old" move /y "D:\Portable\StarHelm.exe.old" "D:\Portable\StarHelm.exe"`
	wantCleanNew := `if exist "D:\Portable\StarHelm.exe.new" del /f /q "D:\Portable\StarHelm.exe.new" >nul 2>&1`
	if !strings.Contains(rollbackSection, wantRestore) {
		t.Fatalf("expected :rollback to restore .old binary:\n%s", rollbackSection)
	}
	if !strings.Contains(rollbackSection, wantCleanNew) {
		t.Fatalf("expected :rollback to delete stale StarHelm.exe.new:\n%s", rollbackSection)
	}
	if !strings.Contains(script, `start "" "D:\Portable\StarHelm.exe" "--data-dir" "D:\StarHelmData"`) {
		t.Fatalf("expected sanitized relaunch --data-dir in start line:\n%s", script)
	}
}

func TestResolvePortableExePathFallbackAndClean(t *testing.T) {
	tmp := t.TempDir()
	realExe := filepath.Join(tmp, "StarHelm.exe")
	if err := os.WriteFile(realExe, []byte("exe"), 0o600); err != nil {
		t.Fatalf("write fake exe: %v", err)
	}
	gotReal := resolvePortableExePath(filepath.Join(tmp, ".", "StarHelm.exe"))
	wantReal, err := filepath.EvalSymlinks(realExe)
	if err != nil {
		wantReal = filepath.Clean(realExe)
	}
	if gotReal != filepath.Clean(wantReal) {
		t.Fatalf("expected resolved real exe path %q, got %q", wantReal, gotReal)
	}

	// Non-existent path must fall back gracefully to cleaned original path.
	missing := filepath.Join(tmp, "sub", "..", "missing.exe")
	if got := resolvePortableExePath(missing); got != filepath.Clean(missing) {
		t.Fatalf("expected fallback cleaned path %q, got %q", filepath.Clean(missing), got)
	}
}
