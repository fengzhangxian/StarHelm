package app

import (
	"context"
	"encoding/base64"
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

func TestWave47PreviewLocalFileBlocksTrailingDotBundleAndSymlink(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	workDir := t.TempDir()

	// 1. Executable file on disk: verify both direct and trailing-dot/space preview are blocked.
	exeFile := filepath.Join(workDir, "payload.exe")
	if err := os.WriteFile(exeFile, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("WriteFile exeFile: %v", err)
	}
	// 2. File nested inside a macOS .app bundle with harmless .txt extension.
	bundleFile := filepath.Join(workDir, "Evil.app", "Contents", "MacOS", "readme.txt")
	if err := os.MkdirAll(filepath.Dir(bundleFile), 0o755); err != nil {
		t.Fatalf("MkdirAll bundleFile: %v", err)
	}
	if err := os.WriteFile(bundleFile, []byte("inside bundle"), 0o644); err != nil {
		t.Fatalf("WriteFile bundleFile: %v", err)
	}
	// 3. Normal safe text file should still preview cleanly.
	safeFile := filepath.Join(workDir, "notes.txt")
	if err := os.WriteFile(safeFile, []byte("hello wave47"), 0o644); err != nil {
		t.Fatalf("WriteFile safeFile: %v", err)
	}

	assertPreviewBlocked := func(t *testing.T, target string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"path": target})
		_, callErr := svc.Call(ctx, "previewLocalFile", raw)
		if callErr == nil {
			t.Fatalf("previewLocalFile(%q): expected security error, got nil", target)
		}
		if !strings.Contains(callErr.Error(), "安全限制") {
			t.Fatalf("previewLocalFile(%q): expected error containing 安全限制, got %v", target, callErr)
		}
	}

	assertPreviewBlocked(t, exeFile)
	assertPreviewBlocked(t, exeFile+".")
	assertPreviewBlocked(t, exeFile+". .")
	assertPreviewBlocked(t, bundleFile)

	// Safe file succeeds.
	rawSafe, _ := json.Marshal(map[string]any{"path": safeFile})
	res, callErr := svc.Call(ctx, "previewLocalFile", rawSafe)
	if callErr != nil {
		t.Fatalf("previewLocalFile(safeFile) failed: %v", callErr)
	}
	mp, ok := res.(map[string]any)
	if !ok || mp["content"] != "hello wave47" {
		t.Fatalf("unexpected safe preview response: %+v", res)
	}

	t.Run("SymlinkToExecutableBlocked", func(t *testing.T) {
		exeLink := filepath.Join(workDir, "harmless_preview.txt")
		if err := os.Symlink(exeFile, exeLink); err != nil {
			t.Skipf("os.Symlink unavailable in this environment: %v", err)
		}
		assertPreviewBlocked(t, exeLink)
	})
}

func TestWave47MaterializeRemoteLocalFileBlocksTrailingDotAndBundles(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	blockedNames := []string{
		"evil.exe",
		"evil.exe.",
		"evil.exe. .",
		"evil.exe   ",
		"script.bat.",
		"script.cmd . ",
		"script.ps1..",
		"Evil.app",
		"Evil.app.",
		"Evil.app . ",
		"Auto.workflow.",
		"Quick.action ",
		"Installer.pkg.",
	}
	for _, name := range blockedNames {
		localPath, _, err := svc.materializeRemoteLocalFile(ctx, "task-w47", "/remote/"+name, map[string]any{
			"name":    name,
			"content": "echo pwned",
		})
		if err == nil {
			t.Fatalf("materializeRemoteLocalFile(%q): expected security error, got path=%q", name, localPath)
		}
		if !strings.Contains(err.Error(), "安全限制") {
			t.Fatalf("materializeRemoteLocalFile(%q): expected error containing 安全限制, got %v", name, err)
		}
		if localPath != "" {
			t.Fatalf("materializeRemoteLocalFile(%q): expected empty localPath on rejection, got %q", name, localPath)
		}
	}

	// Verify nothing was written to remote_cache for rejected names.
	cacheDir := filepath.Join(st.RootDir(), "tasks", "task-w47", "remote_cache")
	if entries, rErr := os.ReadDir(cacheDir); rErr == nil && len(entries) > 0 {
		t.Fatalf("expected no files written to remote_cache for blocked names, found %d", len(entries))
	}

	// Also verify cacheRemoteSourceMediaFromResp rejects trailing-dot/space executables.
	dataURL := "data:application/octet-stream;base64," + base64.StdEncoding.EncodeToString([]byte("MZ"))
	for _, name := range []string{"evil.exe.", "evil.bat. .", "Evil.app."} {
		if _, _, err := svc.cacheRemoteSourceMediaFromResp(ctx, "task-w47", "med-1", map[string]any{
			"name":     name,
			"mimeType": "application/octet-stream",
			"dataUrl":  dataURL,
		}, true); err == nil || !strings.Contains(err.Error(), "安全限制") {
			t.Fatalf("cacheRemoteSourceMediaFromResp(%q): expected 安全限制 error, got %v", name, err)
		}
	}

	// Safe non-executable file with trailing dot/space is normalized and written cleanly.
	localPath, cleanName, err := svc.materializeRemoteLocalFile(ctx, "task-w47", "/remote/report.md. ", map[string]any{
		"name":    "report.md. ",
		"content": "# Safe Report",
	})
	if err != nil {
		t.Fatalf("materializeRemoteLocalFile(safe): unexpected error: %v", err)
	}
	if cleanName != "report.md" {
		t.Fatalf("expected trimmed safe name report.md, got %q", cleanName)
	}
	if strings.HasSuffix(localPath, ".") || strings.HasSuffix(localPath, " ") {
		t.Fatalf("expected localPath without trailing dot/space, got %q", localPath)
	}
	b, rErr := os.ReadFile(localPath)
	if rErr != nil || string(b) != "# Safe Report" {
		t.Fatalf("unexpected cached file contents: %q err=%v", string(b), rErr)
	}
}

func TestMaterializeRemoteLocalFileStableCanonicalPathAcrossEdits(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	svc := NewService(st, nil, nil, nil, true)

	const remoteCanonical = `D:\Work\Reports\oona-tint-融合进展汇报.html`
	variants := []struct {
		origPath string
		content  string
	}{
		{`D:\Work\Reports\oona-tint-融合进展汇报.html`, "<html>v1</html>"},
		{`D:/Work/Reports/oona-tint-融合进展汇报.html`, "<html>v2</html>"},
		{`d:\work\reports\oona-tint-融合进展汇报.html`, "<html>v3</html>"},
		{`file:///D:/Work/Reports/oona-tint-融合进展汇报.html`, "<html>v4</html>"},
		{`oona-tint-融合进展汇报.html`, "<html>v5</html>"},
	}

	var firstPath string
	for i, v := range variants {
		gotPath, _, err := svc.materializeRemoteLocalFile(ctx, "task-stable-1", v.origPath, map[string]any{
			"name":      "oona-tint-融合进展汇报.html",
			"localPath": remoteCanonical,
			"content":   v.content,
		})
		if err != nil {
			t.Fatalf("variant %d (%q) failed: %v", i, v.origPath, err)
		}
		if i == 0 {
			firstPath = gotPath
		} else if gotPath != firstPath {
			t.Fatalf("variant %d (%q) produced different local path %q vs %q", i, v.origPath, gotPath, firstPath)
		}
		data, rErr := os.ReadFile(gotPath)
		if rErr != nil || string(data) != v.content {
			t.Fatalf("variant %d expected overwritten content %q, got %q (err=%v)", i, v.content, string(data), rErr)
		}
	}
}
