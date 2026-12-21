package agents

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestWave41_QuoteOrcaShellArg(t *testing.T) {
	// Plain safe tokens remain unquoted on both OSes.
	for _, safe := range []string{"gemini-4-neon-high", "gpt-5.4", "claude-4-sonnet", "high"} {
		if got := quoteOrcaShellArgForOS(safe, "linux"); got != safe {
			t.Fatalf("linux safe token %q altered to %q", safe, got)
		}
		if got := quoteOrcaShellArgForOS(safe, "windows"); got != safe {
			t.Fatalf("windows safe token %q altered to %q", safe, got)
		}
	}

	// Empty / whitespace / newline-only returns empty quotes.
	for _, empty := range []string{"", "   ", "\r\n\n"} {
		if got := quoteOrcaShellArg(empty); got != `""` {
			t.Fatalf("empty input %q -> got %q, want %q", empty, got, `""`)
		}
	}

	// Dangerous inputs with ;, $(id), `id`, \n, !, {}, *, ?, %, '
	cases := []struct {
		name    string
		input   string
		wantLin string
		wantWin string
	}{
		{
			name:    "semicolon",
			input:   "foo;id",
			wantLin: "'foo;id'",
			wantWin: `"foo;id"`,
		},
		{
			name:    "command_subst",
			input:   "$(id)",
			wantLin: "'$(id)'",
			wantWin: `"$(id)"`,
		},
		{
			name:    "backticks",
			input:   "`id`",
			wantLin: "'`id`'",
			wantWin: "\"`id`\"",
		},
		{
			name:    "newline_injection",
			input:   "safe\nrm -rf /",
			wantLin: "'safe rm -rf /'",
			wantWin: `"safe rm -rf /"`,
		},
		{
			name:    "crlf_injection",
			input:   "a\r\nb;id",
			wantLin: "'a  b;id'",
			wantWin: `"a  b;id"`,
		},
		{
			name:    "bang_braces_globs",
			input:   "!{a,b}*?",
			wantLin: "'!{a,b}*?'",
			wantWin: `"!{a,b}*?"`,
		},
		{
			name:    "single_quote_unix_escape",
			input:   "it's$(id)",
			wantLin: `'it'\''s$(id)'`,
			wantWin: `"it's$(id)"`,
		},
		{
			name:    "windows_percent_and_quotes",
			input:   `%TEMP% "x"`,
			wantLin: `'%TEMP% "x"'`,
			wantWin: `"%%TEMP%% \"x\""`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotLin := quoteOrcaShellArgForOS(tc.input, "linux")
			if gotLin != tc.wantLin {
				t.Fatalf("linux(%q) = %q, want %q", tc.input, gotLin, tc.wantLin)
			}
			if strings.ContainsAny(gotLin, "\r\n") {
				t.Fatalf("linux(%q) still contains CR/LF: %q", tc.input, gotLin)
			}

			gotWin := quoteOrcaShellArgForOS(tc.input, "windows")
			if gotWin != tc.wantWin {
				t.Fatalf("windows(%q) = %q, want %q", tc.input, gotWin, tc.wantWin)
			}
			if strings.ContainsAny(gotWin, "\r\n") {
				t.Fatalf("windows(%q) still contains CR/LF: %q", tc.input, gotWin)
			}

			gotCurr := quoteOrcaShellArg(tc.input)
			if runtime.GOOS == "windows" && gotCurr != tc.wantWin {
				t.Fatalf("current OS windows(%q) = %q, want %q", tc.input, gotCurr, tc.wantWin)
			}
			if runtime.GOOS != "windows" && gotCurr != tc.wantLin {
				t.Fatalf("current OS unix(%q) = %q, want %q", tc.input, gotCurr, tc.wantLin)
			}
		})
	}
}

func TestWave41_BuildOrcaTerminalFallbackCodexEffortSanitization(t *testing.T) {
	// Malicious effort containing quotes, semicolon, command substitution, and newline must be sanitized & quoted.
	cmd := buildOrcaTerminalFallbackCommand("codex", RunSpec{
		Model:          "gpt-5.4",
		Effort:         "high\"; $(id)\n; `whoami`",
		PermissionMode: domain.PermAutonomousLocal,
	})
	if strings.ContainsAny(cmd, "\r\n;$`") {
		t.Fatalf("codex fallback command leaked shell metacharacters from Effort: %q", cmd)
	}
	wantArg := quoteOrcaShellArg(`model_reasoning_effort="highidwhoami"`)
	if !strings.Contains(cmd, "-c "+wantArg) {
		t.Fatalf("expected sanitized & quoted -c %s in %q", wantArg, cmd)
	}

	// Effort with only disallowed characters omits -c completely.
	cmdEmpty := buildOrcaTerminalFallbackCommand("codex", RunSpec{
		Model:  "gpt-5.4",
		Effort: "\" ; \n $()",
	})
	if strings.Contains(cmdEmpty, "-c ") || strings.Contains(cmdEmpty, "model_reasoning_effort") {
		t.Fatalf("expected invalid-only Effort to omit -c flag, got %q", cmdEmpty)
	}
}

func TestWave41_BuildOrcaTerminalFallbackCursorFlags(t *testing.T) {
	attachDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(attachDir, "spec.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatalf("write attach file: %v", err)
	}

	// PermReadOnly + Sandbox=on + AttachDir
	roCmd := buildOrcaTerminalFallbackCommand("cursor", RunSpec{
		Model:          "claude-4-sonnet",
		AttachDir:      attachDir,
		PermissionMode: domain.PermReadOnly,
		Sandbox:        "on",
	})
	for _, want := range []string{
		"cursor-agent",
		"--model claude-4-sonnet",
		"--add-dir " + quoteOrcaShellArg(filepath.Clean(attachDir)),
		"--mode ask",
		"--approve-mcps",
		"--trust",
		"--sandbox enabled",
	} {
		if !strings.Contains(roCmd, want) {
			t.Fatalf("cursor readonly fallback missing %q in %q", want, roCmd)
		}
	}
	if strings.Contains(roCmd, "--force") {
		t.Fatalf("cursor readonly fallback must not include --force: %q", roCmd)
	}

	// PermAutonomousLocal + Sandbox=off
	autoCmd := buildOrcaTerminalFallbackCommand("cursor", RunSpec{
		Model:          "claude-4-sonnet",
		PermissionMode: domain.PermAutonomousLocal,
		Sandbox:        "off",
	})
	for _, want := range []string{
		"cursor-agent",
		"--model claude-4-sonnet",
		"--force",
		"--approve-mcps",
		"--trust",
		"--sandbox disabled",
	} {
		if !strings.Contains(autoCmd, want) {
			t.Fatalf("cursor autonomous fallback missing %q in %q", want, autoCmd)
		}
	}
	if strings.Contains(autoCmd, "--mode ask") {
		t.Fatalf("cursor autonomous fallback must not include --mode ask: %q", autoCmd)
	}

	// PermEditable with default (empty) Sandbox -> --force --approve-mcps --trust, no --sandbox
	editCmd := buildOrcaTerminalFallbackCommand("cursor", RunSpec{
		PermissionMode: domain.PermEditable,
	})
	for _, want := range []string{"cursor-agent", "--force", "--approve-mcps", "--trust"} {
		if !strings.Contains(editCmd, want) {
			t.Fatalf("cursor editable fallback missing %q in %q", want, editCmd)
		}
	}
	if strings.Contains(editCmd, "--sandbox") {
		t.Fatalf("cursor editable fallback with empty Sandbox must not include --sandbox: %q", editCmd)
	}
}
