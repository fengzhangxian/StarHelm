package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave40IsBlockedExecutablePath(t *testing.T) {
	tmp := t.TempDir()

	blockedCases := []string{
		filepath.Join(tmp, "Evil.app"),
		filepath.Join(tmp, "Evil.APP"),
		filepath.Join(tmp, "Evil.app") + string(filepath.Separator),
		filepath.Join(tmp, "Evil.app."),
		filepath.Join(tmp, "Evil.app", "Contents", "MacOS"),
		filepath.Join(tmp, "Auto.workflow"),
		filepath.Join(tmp, "Auto.workflow", "Contents"),
		filepath.Join(tmp, "Quick.action"),
		filepath.Join(tmp, "Installer.pkg"),
		filepath.Join(tmp, "Suite.mpkg"),
		filepath.Join(tmp, "payload.exe"),
		filepath.Join(tmp, "run.bat"),
		filepath.Join(tmp, "script.ps1"),
	}
	for _, tc := range blockedCases {
		if !isBlockedExecutablePath(tc) {
			t.Errorf("expected isBlockedExecutablePath(%q) = true, got false", tc)
		}
	}

	safeCases := []string{
		"",
		".",
		filepath.Join(tmp, "normal_folder"),
		filepath.Join(tmp, "example.com", "repo"),
		filepath.Join(tmp, "docs", "README.md"),
	}
	for _, tc := range safeCases {
		if isBlockedExecutablePath(tc) {
			t.Errorf("expected isBlockedExecutablePath(%q) = false, got true", tc)
		}
	}

	t.Run("SymlinkTargets", func(t *testing.T) {
		appDir := filepath.Join(tmp, "RealBundle.app")
		appContents := filepath.Join(appDir, "Contents")
		if err := os.MkdirAll(appContents, 0o755); err != nil {
			t.Fatalf("MkdirAll appContents: %v", err)
		}
		exeFile := filepath.Join(tmp, "real_payload.exe")
		if err := os.WriteFile(exeFile, []byte("MZ"), 0o644); err != nil {
			t.Fatalf("WriteFile exeFile: %v", err)
		}
		safeDir := filepath.Join(tmp, "safe_target")
		if err := os.MkdirAll(safeDir, 0o755); err != nil {
			t.Fatalf("MkdirAll safeDir: %v", err)
		}

		appLink := filepath.Join(tmp, "harmless_folder")
		if err := os.Symlink(appDir, appLink); err != nil {
			t.Skipf("os.Symlink unavailable in this environment (likely Windows privilege): %v", err)
		}
		nestedLink := filepath.Join(tmp, "harmless_nested")
		if err := os.Symlink(appContents, nestedLink); err != nil {
			t.Fatalf("os.Symlink nested: %v", err)
		}
		exeLink := filepath.Join(tmp, "harmless_doc.txt")
		if err := os.Symlink(exeFile, exeLink); err != nil {
			t.Fatalf("os.Symlink exe: %v", err)
		}
		safeLink := filepath.Join(tmp, "safe_link")
		if err := os.Symlink(safeDir, safeLink); err != nil {
			t.Fatalf("os.Symlink safe: %v", err)
		}

		if !isBlockedExecutablePath(appLink) {
			t.Errorf("expected symlink to .app bundle (%q) to be blocked", appLink)
		}
		if !isBlockedExecutablePath(nestedLink) {
			t.Errorf("expected symlink into .app/Contents (%q) to be blocked", nestedLink)
		}
		if !isBlockedExecutablePath(exeLink) {
			t.Errorf("expected symlink to .exe (%q) to be blocked", exeLink)
		}
		if isBlockedExecutablePath(safeLink) {
			t.Errorf("expected symlink to safe directory (%q) NOT to be blocked", safeLink)
		}
	})
}

func TestWave40OpenFolderAndOpenLocalFileBlockBundlesAndSymlinks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	workDir := t.TempDir()
	bundles := []string{
		filepath.Join(workDir, "Evil.app"),
		filepath.Join(workDir, "Auto.workflow"),
		filepath.Join(workDir, "Quick.action"),
		filepath.Join(workDir, "Installer.pkg"),
	}
	for _, b := range bundles {
		if err := os.MkdirAll(filepath.Join(b, "Contents"), 0o755); err != nil {
			t.Fatalf("MkdirAll %s: %v", b, err)
		}
	}

	assertBlocked := func(t *testing.T, action, target string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"path": target})
		_, callErr := svc.Call(ctx, action, raw)
		if callErr == nil {
			t.Fatalf("%s(%q): expected security error, got nil", action, target)
		}
		if !strings.Contains(callErr.Error(), "安全限制") {
			t.Fatalf("%s(%q): expected security error containing 安全限制, got %v", action, target, callErr)
		}
	}

	for _, b := range bundles {
		assertBlocked(t, "openFolder", b)
		assertBlocked(t, "openFolder", filepath.Join(b, "Contents"))
		assertBlocked(t, "openLocalFile", b)
	}

	t.Run("SymlinkToAppBundle", func(t *testing.T) {
		linkDir := filepath.Join(workDir, "innocent_alias")
		if err := os.Symlink(bundles[0], linkDir); err != nil {
			t.Skipf("os.Symlink unavailable in this environment (likely Windows privilege): %v", err)
		}
		assertBlocked(t, "openFolder", linkDir)
		assertBlocked(t, "openLocalFile", linkDir)
	})
}
