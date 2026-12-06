package sysutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// IsExecutableFile reports whether path points to an existing regular file (and has any execute bit on Unix).
func IsExecutableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o111 == 0 {
		return false
	}
	return true
}

// ManagedDWSPathForOS computes StarHelm's app-managed dws binary path for a given OS/env (testable cross-platform).
func ManagedDWSPathForOS(goos, dataRoot, localAppData, xdgDataHome, home string) string {
	root := strings.TrimSpace(dataRoot)
	if root == "" {
		switch goos {
		case "windows":
			if strings.TrimSpace(localAppData) != "" {
				root = filepath.Join(localAppData, "StarHelm")
			}
		case "darwin":
			if strings.TrimSpace(home) != "" {
				root = filepath.Join(home, "Library", "Application Support", "StarHelm")
			}
		default:
			if strings.TrimSpace(xdgDataHome) != "" {
				root = filepath.Join(xdgDataHome, "starhelm")
			} else if strings.TrimSpace(home) != "" {
				root = filepath.Join(home, ".local", "share", "starhelm")
			}
		}
	}
	if root == "" {
		return ""
	}
	binName := "dws"
	if goos == "windows" {
		binName = "dws.exe"
	}
	return filepath.Join(root, "bin", binName)
}

// ManagedDWSPath returns StarHelm's own app-managed dws binary path for the current platform.
func ManagedDWSPath(dataRoot string) string {
	home, _ := os.UserHomeDir()
	return ManagedDWSPathForOS(runtime.GOOS, dataRoot, os.Getenv("LOCALAPPDATA"), os.Getenv("XDG_DATA_HOME"), home)
}

// BundledDWSCandidates returns sibling paths next to StarHelm binary (and macOS .app Resources/parent) for portable distribution.
func BundledDWSCandidates() []string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return nil
	}
	dir := filepath.Dir(filepath.Clean(exe))
	binName := "dws"
	if runtime.GOOS == "windows" {
		binName = "dws.exe"
	}
	out := []string{
		filepath.Join(dir, "tools", binName),
		filepath.Join(dir, "bin", binName),
		filepath.Join(dir, binName),
	}
	if runtime.GOOS == "darwin" && filepath.Base(dir) == "MacOS" && filepath.Base(filepath.Dir(dir)) == "Contents" {
		contentsDir := filepath.Dir(dir)
		appParent := filepath.Dir(filepath.Dir(contentsDir))
		out = append(out,
			filepath.Join(contentsDir, "Resources", "tools", binName),
			filepath.Join(contentsDir, "Resources", "bin", binName),
			filepath.Join(contentsDir, "Resources", binName),
			filepath.Join(appParent, "tools", binName),
			filepath.Join(appParent, "bin", binName),
			filepath.Join(appParent, binName),
		)
	}
	return out
}

// FindDWSBinary locates the DingTalk Workspace CLI (dws / dws.exe) across Windows, macOS, and Linux in priority order:
// 1) customPath, 2) bundled sibling/app tools, 3) StarHelm managed bin, 4) PATH, 5) standard user/Homebrew directories.
func FindDWSBinary(customPath string) string {
	if p := strings.TrimSpace(customPath); p != "" {
		if IsExecutableFile(p) {
			return p
		}
	}
	for _, c := range BundledDWSCandidates() {
		if IsExecutableFile(c) {
			return c
		}
	}
	if managed := ManagedDWSPath(""); managed != "" && IsExecutableFile(managed) {
		return managed
	}
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("dws.exe"); err == nil && p != "" {
			return p
		}
	}
	if p, err := exec.LookPath("dws"); err == nil && p != "" {
		return p
	}
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if runtime.GOOS == "windows" {
			candidates = append(candidates,
				filepath.Join(home, ".local", "bin", "dws.EXE"),
				filepath.Join(home, ".local", "bin", "dws.exe"),
				filepath.Join(home, "bin", "dws.exe"),
			)
		} else {
			candidates = append(candidates,
				filepath.Join(home, ".local", "bin", "dws"),
				filepath.Join(home, "bin", "dws"),
				filepath.Join(home, "go", "bin", "dws"),
			)
		}
	}
	if runtime.GOOS != "windows" {
		candidates = append(candidates,
			"/opt/homebrew/bin/dws",
			"/usr/local/bin/dws",
		)
	}
	for _, c := range candidates {
		if IsExecutableFile(c) {
			return c
		}
	}
	return ""
}
