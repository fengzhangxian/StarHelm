//go:build windows

package probe

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// ResolveCodexDesktopCLI locates the official Codex CLI bundled inside the Windows MSIX OpenAI.Codex desktop app
// using a fast read-only HKCU registry lookup (zero subprocesses, zero admin rights, zero auth token access).
func ResolveCodexDesktopCLI() (cliPath string, desktopReady bool, desktopPath string) {
	const repoKeyPath = `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`
	k, err := registry.OpenKey(registry.CURRENT_USER, repoKeyPath, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
	if err != nil {
		return "", false, ""
	}
	defer k.Close()

	names, err := k.ReadSubKeyNames(-1)
	if err != nil {
		return "", false, ""
	}
	var codexPkgs []string
	for _, name := range names {
		if strings.HasPrefix(name, "OpenAI.Codex_") {
			codexPkgs = append(codexPkgs, name)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(codexPkgs)))
	for _, pkgName := range codexPkgs {
		sk, err := registry.OpenKey(k, pkgName, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		root, _, err := sk.GetStringValue("PackageRootFolder")
		sk.Close()
		if err != nil || strings.TrimSpace(root) == "" {
			continue
		}
		bundledCLI := filepath.Join(root, "app", "resources", "codex.exe")
		appExe := filepath.Join(root, "app", "Codex.exe")
		if _, err := os.Stat(appExe); err == nil {
			desktopReady = true
			desktopPath = appExe
		} else if _, err := os.Stat(filepath.Join(root, "app", "ChatGPT.exe")); err == nil {
			desktopReady = true
			desktopPath = filepath.Join(root, "app", "ChatGPT.exe")
		}
		if _, err := os.Stat(bundledCLI); err == nil {
			cliPath = bundledCLI
			return cliPath, desktopReady, desktopPath
		}
	}
	return cliPath, desktopReady, desktopPath
}

// ResolveCursorAgentCLI locates the latest native Cursor CLI Node entrypoint (bypassing .ps1 launcher overhead)
// and detects the installed Cursor Desktop IDE.
func ResolveCursorAgentCLI() (effectivePath string, desktopReady bool, desktopPath string) {
	// 1. Detect Cursor Desktop IDE (prefer native Cursor.exe before .cmd batch shim)
	var desktopCandidates []string
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		desktopCandidates = append(desktopCandidates, filepath.Join(local, "Programs", "cursor", "Cursor.exe"))
	}
	desktopCandidates = append(desktopCandidates, "cursor.exe", "cursor.cmd", "cursor")
	if p := resolveExecutable(desktopCandidates); p != "" {
		desktopReady = true
		desktopPath = p
	}

	// 2. Prefer direct native %LOCALAPPDATA%\cursor-agent\versions\<latest>\index.js (+ sibling node.exe)
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		versRoot := filepath.Join(local, "cursor-agent", "versions")
		if entries, err := os.ReadDir(versRoot); err == nil {
			var verDirs []string
			for _, ent := range entries {
				if !ent.IsDir() {
					continue
				}
				name := ent.Name()
				if cursorVerDirRe.MatchString(name) {
					verDirs = append(verDirs, name)
				}
			}
			sort.Sort(sort.Reverse(sort.StringSlice(verDirs)))
			for _, v := range verDirs {
				dir := filepath.Join(versRoot, v)
				nodeExe := filepath.Join(dir, "node.exe")
				indexJS := filepath.Join(dir, "index.js")
				if _, err1 := os.Stat(nodeExe); err1 == nil {
					if _, err2 := os.Stat(indexJS); err2 == nil {
						return indexJS, desktopReady, desktopPath
					}
				}
			}
		}
		// Fallback: flat layout directly under cursor-agent\node.exe + index.js
		flatDir := filepath.Join(local, "cursor-agent")
		if _, err1 := os.Stat(filepath.Join(flatDir, "node.exe")); err1 == nil {
			if _, err2 := os.Stat(filepath.Join(flatDir, "index.js")); err2 == nil {
				return filepath.Join(flatDir, "index.js"), desktopReady, desktopPath
			}
		}
	}

	// 3. Fallback to PATH cursor-agent / agent
	if p := resolveExecutable([]string{"cursor-agent.exe", "cursor-agent.cmd", "cursor-agent"}); p != "" {
		return p, desktopReady, desktopPath
	}
	return "", desktopReady, desktopPath
}
