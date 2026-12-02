//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// prepareWebViewUserData ensures the Windows WebView2 UserDataFolder is never blocked by a lingering
// or hung orphan msedgewebview2.exe from a just-closed StarHelm instance (which otherwise causes
// CreateCoreWebView2Environment to fail silently and leaves an empty Acrylic window).
func prepareWebViewUserData(appName string) {
	if strings.TrimSpace(os.Getenv("WEBVIEW2_USER_DATA_FOLDER")) != "" {
		return
	}
	baseRoot := os.Getenv("LOCALAPPDATA")
	if baseRoot == "" {
		baseRoot = os.TempDir()
	}
	fallback := resolveWebViewUserDataFallback(baseRoot, appName, 2*time.Second)
	if fallback != "" {
		_ = os.Setenv("WEBVIEW2_USER_DATA_FOLDER", fallback)
	}
}

func resolveWebViewUserDataFallback(localAppData, appName string, waitBudget time.Duration) string {
	baseDir := filepath.Join(localAppData, sanitizeAppFolderName(appName))
	defaultDir := filepath.Join(baseDir, "WebView2")

	// Best-effort background cleanup of unlocked stale WebView2-recovery-* folders from earlier fallback launches.
	go cleanupStaleWebViewRecoveryDirs(baseDir)

	lockPath := filepath.Join(defaultDir, "EBWebView", "Default", "LOCK")
	if !isFileExclusivelyLocked(lockPath) {
		return ""
	}
	// A previous instance's msedgewebview2.exe is still flushing/exiting; wait briefly for graceful release.
	deadline := time.Now().Add(waitBudget)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if !isFileExclusivelyLocked(lockPath) {
			return ""
		}
	}
	// Still locked by a hung/orphan WebView2 process: switch to a clean per-PID fallback folder so
	// WebView2 initializes immediately instead of opening an empty transparent window.
	fallbackDir := filepath.Join(baseDir, fmt.Sprintf("WebView2-recovery-%d", os.Getpid()))
	if err := os.MkdirAll(fallbackDir, 0o755); err != nil {
		return ""
	}
	return fallbackDir
}

func cleanupStaleWebViewRecoveryDirs(baseDir string) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	myName := fmt.Sprintf("WebView2-recovery-%d", os.Getpid())
	for _, e := range entries {
		if !e.IsDir() || e.Name() == myName || !strings.HasPrefix(e.Name(), "WebView2-recovery-") {
			continue
		}
		dir := filepath.Join(baseDir, e.Name())
		lockPath := filepath.Join(dir, "EBWebView", "Default", "LOCK")
		if isFileExclusivelyLocked(lockPath) {
			continue
		}
		_ = os.RemoveAll(dir)
	}
}

func isFileExclusivelyLocked(path string) bool {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(
		p16,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, // zero share mode: fails with ERROR_SHARING_VIOLATION if any process holds the file open
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err == nil {
		_ = windows.CloseHandle(h)
		return false
	}
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

func sanitizeAppFolderName(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		if r < ' ' || r == '<' || r == '>' || r == ':' || r == '"' || r == '/' || r == '\\' || r == '|' || r == '?' || r == '*' {
			r = '_'
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return "MyGo"
	}
	return string(out)
}
