//go:build !windows

package sysutil

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

var (
	hydrateStaticOnce sync.Once
	hydratePathOnce   sync.Once
	hydratePathMu     sync.Mutex
	hydratePathDone   chan struct{}
)

// HydrateUserPATHFast synchronously adds well-known Homebrew/nvm/local tool directories and UTF-8 locale
// defaults to the current process environment (<2ms, zero subprocesses).
func HydrateUserPATHFast() {
	hydrateStaticOnce.Do(hydrateStaticUserPATH)
}

func hydrateStaticUserPATH() {
	var extra []string
	addIfDir := func(p string) {
		if strings.TrimSpace(p) == "" {
			return
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			extra = append(extra, p)
		}
	}

	// Standard macOS / Unix system & package-manager bin directories
	addIfDir("/opt/homebrew/bin")
	addIfDir("/opt/homebrew/sbin")
	addIfDir("/usr/local/bin")
	addIfDir("/usr/local/sbin")

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		addIfDir(filepath.Join(home, ".local", "bin"))
		addIfDir(filepath.Join(home, "bin"))
		addIfDir(filepath.Join(home, ".t3", "bin"))
		addIfDir(filepath.Join(home, ".npm-global", "bin"))
		addIfDir(filepath.Join(home, ".pnpm-global", "bin"))
		addIfDir(filepath.Join(home, "Library", "pnpm"))
		addIfDir(filepath.Join(home, ".volta", "bin"))
		addIfDir(filepath.Join(home, ".fnm", "current", "bin"))
		addIfDir(filepath.Join(home, ".asdf", "shims"))
		addIfDir(filepath.Join(home, ".mise", "shims"))
		addIfDir(filepath.Join(home, ".bun", "bin"))
		addIfDir(filepath.Join(home, ".cargo", "bin"))
		addIfDir(filepath.Join(home, "go", "bin"))
		extra = append(extra, discoverNvmNodeBins(home)...)
		if runtime.GOOS == "darwin" {
			addIfDir(filepath.Join(home, "Applications", "Orca.app", "Contents", "Resources", "bin"))
			addIfDir(filepath.Join(home, "Applications", "Codex.app", "Contents", "Resources"))
			addIfDir(filepath.Join(home, "Applications", "Cursor.app", "Contents", "Resources", "app", "bin"))
		}
	}
	if runtime.GOOS == "darwin" {
		addIfDir("/Applications/Orca.app/Contents/Resources/bin")
		addIfDir("/Applications/Codex.app/Contents/Resources")
		addIfDir("/Applications/Cursor.app/Contents/Resources/app/bin")
		addIfDir("/Applications/Visual Studio Code.app/Contents/Resources/app/bin")
	}

	sep := string(os.PathListSeparator)
	hydratePathMu.Lock()
	curPath := os.Getenv("PATH")
	merged := MergePATHLists(sep, curPath, strings.Join(extra, sep))
	if merged != "" && merged != curPath {
		_ = os.Setenv("PATH", merged)
	}
	// macOS Finder/Dock .app launches have empty LANG/LC_CTYPE (C/MacRoman locale), which breaks
	// pbcopy UTF-8 CJK text and non-PTY CLI tools (git/dws/claude/codex).
	if strings.TrimSpace(os.Getenv("LANG")) == "" && strings.TrimSpace(os.Getenv("LC_ALL")) == "" {
		_ = os.Setenv("LANG", "en_US.UTF-8")
	}
	if strings.TrimSpace(os.Getenv("LC_CTYPE")) == "" && strings.TrimSpace(os.Getenv("LC_ALL")) == "" {
		_ = os.Setenv("LC_CTYPE", "UTF-8")
	}
	hydratePathMu.Unlock()
}

// HydrateUserPATH enriches os.Getenv("PATH") on macOS/Linux GUI launches (e.g. Finder/Dock StarHelm.app)
// where macOS only provides `/usr/bin:/bin:/usr/sbin:/sbin`. It performs a fast (<2ms) synchronous static-PATH
// pass immediately so window creation never stalls, then probes the user's login shell asynchronously.
// Callers that want the login-shell probe result before probing CLIs can wait via WaitUserPATHHydrated.
func HydrateUserPATH() {
	HydrateUserPATHFast()
	hydratePathOnce.Do(func() {
		doneCh := make(chan struct{})
		hydratePathMu.Lock()
		hydratePathDone = doneCh
		hydratePathMu.Unlock()

		go func() {
			defer close(doneCh)
			shellPath := probeLoginShellPATH()
			if strings.TrimSpace(shellPath) == "" {
				return
			}
			sep := string(os.PathListSeparator)
			hydratePathMu.Lock()
			curPath := os.Getenv("PATH")
			merged := MergePATHLists(sep, shellPath, curPath)
			if merged != "" && merged != curPath {
				_ = os.Setenv("PATH", merged)
			}
			hydratePathMu.Unlock()
		}()
	})
}

// WaitUserPATHHydrated blocks until the background login-shell PATH probe started by HydrateUserPATH
// completes or ctx is canceled. Returns immediately if HydrateUserPATH was not called or already finished.
func WaitUserPATHHydrated(ctx context.Context) {
	hydratePathMu.Lock()
	ch := hydratePathDone
	hydratePathMu.Unlock()
	if ch == nil {
		return
	}
	if ctx == nil {
		<-ch
		return
	}
	select {
	case <-ch:
	case <-ctx.Done():
	}
}

func probeLoginShellPATH() string {
	shell := strings.TrimSpace(os.Getenv("SHELL"))
	if shell == "" || !filepath.IsAbs(shell) {
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		} else {
			shell = "/bin/bash"
		}
	}
	if st, err := os.Stat(shell); err != nil || st.IsDir() {
		return ""
	}
	const marker = "__STARHELM_PATH__"
	base := strings.ToLower(filepath.Base(shell))
	script := `printf "` + marker + `%s` + marker + `" "$PATH"`
	probeShell := shell
	isFish := base == "fish"
	switch base {
	case "fish":
		script = `printf "` + marker + `%s` + marker + `" (string join : $PATH)`
	case "zsh", "bash", "sh", "ksh", "dash":
		// POSIX-compatible shells work directly with "$PATH"
	default:
		// Non-POSIX shells (nu, csh, tcsh, elvish) — fall back to system login shell
		if runtime.GOOS == "darwin" {
			probeShell = "/bin/zsh"
		} else {
			probeShell = "/bin/sh"
		}
		if st, err := os.Stat(probeShell); err != nil || st.IsDir() {
			return ""
		}
	}

	extractMarker := func(raw []byte) string {
		if len(raw) == 0 {
			return ""
		}
		s := string(raw)
		i1 := strings.Index(s, marker)
		if i1 < 0 {
			return ""
		}
		rest := s[i1+len(marker):]
		i2 := strings.Index(rest, marker)
		if i2 < 0 {
			return ""
		}
		return strings.TrimSpace(rest[:i2])
	}

	tryRun := func(timeout time.Duration, flags ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		args := append(flags, script)
		cmd := exec.CommandContext(ctx, probeShell, args...)
		cmd.Stdin = nil
		cmd.Env = append(os.Environ(),
			"TERM=dumb",
			"ZSH_DISABLE_COMPFIX=true",
			"POWERLEVEL9K_INSTANT_PROMPT=off",
			"DISABLE_AUTO_UPDATE=true",
		)
		ConfigureCmdLifecycle(cmd)
		out, _ := cmd.Output()
		// Parse markers even if user rc exited non-zero (as long as both delimiters printed cleanly)
		return extractMarker(out)
	}

	if isFish {
		return tryRun(1500*time.Millisecond, "-l", "-c")
	}
	// Prefer fast non-interactive login shell (-lc) first for ~/.zprofile + /etc/paths.d (Homebrew),
	// then merge interactive (-ilc) with short timeout to also pick up ~/.zshrc (nvm/volta/pnpm) without stalling.
	pLogin := tryRun(1000*time.Millisecond, "-lc")
	pInter := tryRun(1400*time.Millisecond, "-ilc")
	return MergePATHLists(string(os.PathListSeparator), pInter, pLogin)
}
