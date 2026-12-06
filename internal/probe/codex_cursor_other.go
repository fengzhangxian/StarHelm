//go:build !windows

package probe

import (
	"os"
	"path/filepath"
)

// ResolveCodexDesktopCLI locates the official Codex CLI bundled inside macOS Codex.app if installed.
func ResolveCodexDesktopCLI() (cliPath string, desktopReady bool, desktopPath string) {
	home, _ := os.UserHomeDir()
	appCandidates := []string{"/Applications/Codex.app"}
	if home != "" {
		appCandidates = append(appCandidates, filepath.Join(home, "Applications", "Codex.app"))
	}
	for _, appDir := range appCandidates {
		if info, err := os.Stat(appDir); err == nil && info.IsDir() {
			desktopReady = true
			desktopPath = appDir
			for _, rel := range []string{
				filepath.Join("Contents", "Resources", "codex"),
				filepath.Join("Contents", "MacOS", "codex"),
			} {
				p := filepath.Join(appDir, rel)
				if _, err := os.Stat(p); err == nil {
					cliPath = p
					return cliPath, desktopReady, desktopPath
				}
			}
		}
	}
	return cliPath, desktopReady, desktopPath
}

// ResolveCursorAgentCLI locates the Cursor CLI binary and Cursor Desktop IDE on macOS/Linux.
func ResolveCursorAgentCLI() (effectivePath string, desktopReady bool, desktopPath string) {
	home, _ := os.UserHomeDir()
	desktopCands := []string{"cursor", "/Applications/Cursor.app/Contents/Resources/app/bin/cursor"}
	if home != "" {
		desktopCands = append(desktopCands, filepath.Join(home, "Applications", "Cursor.app", "Contents", "Resources", "app", "bin", "cursor"))
	}
	if p := resolveExecutable(desktopCands); p != "" {
		desktopReady = true
		desktopPath = p
	} else {
		appDirs := []string{"/Applications/Cursor.app"}
		if home != "" {
			appDirs = append(appDirs, filepath.Join(home, "Applications", "Cursor.app"))
		}
		for _, appDir := range appDirs {
			if info, err := os.Stat(appDir); err == nil && info.IsDir() {
				desktopReady = true
				desktopPath = appDir
				break
			}
		}
	}

	candidates := []string{"cursor-agent", "agent"}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local", "bin", "cursor-agent"),
			filepath.Join(home, ".local", "bin", "agent"),
			filepath.Join(home, "bin", "cursor-agent"),
		)
	}
	candidates = append(candidates,
		"/opt/homebrew/bin/cursor-agent",
		"/usr/local/bin/cursor-agent",
		"/opt/homebrew/bin/agent",
		"/usr/local/bin/agent",
	)
	effectivePath = resolveExecutable(candidates)
	return effectivePath, desktopReady, desktopPath
}
