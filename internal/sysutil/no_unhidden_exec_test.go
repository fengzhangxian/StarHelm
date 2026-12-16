package sysutil_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoUnhiddenExecCommand enforces that Windows-reachable production code does not introduce
// raw os/exec.Command or os/exec.CommandContext calls outside an audited allowlist.
//
// Background commands MUST go through sysutil.RunHiddenProcess / sysutil.StartHiddenProcess
// (which run inside the hidden StarHelmHeadless desktop with CREATE_NO_WINDOW) so Windows GUI
// builds (-H=windowsgui) never flash black console/terminal windows.
func TestNoUnhiddenExecCommand(t *testing.T) {
	// Key format: "<slash-rel-path>:<funcName>"
	// Every entry must have a clear architectural justification.
	allowed := map[string]string{
		// Deliberate visible desktop GUI / OS URI launchers (must appear on WinSta0\Default):
		"internal/agents/codex_runner.go:openOSURI":            "visible URI handler (codex://)",
		"internal/agents/cursor_runner.go:OpenCursorDesktop":   "visible Cursor desktop GUI launcher",
		"internal/agents/runners.go:runCmdSplitOutputVisibleDesktop": "visible desktop CLI launcher (orca open / t3 app)",
		"internal/agents/runners.go:wakeT3DesktopApp":          "visible T3 Electron desktop GUI launcher",
		"internal/agents/runners.go:OpenInDesktopApp":          "visible T3 CLI launcher with HideCmdWindow",
		"internal/desktop/clipboard_windows.go:OpenInExplorer": "visible Windows Explorer window",
		"internal/desktop/clipboard_windows.go:RevealInExplorer": "visible Windows Explorer window",
		"internal/desktop/clipboard_windows.go:OpenExternalURL": "visible Windows Explorer/URL launcher",
		"internal/desktop/clipboard_windows.go:startBrowserProcess": "visible browser launcher",
		"internal/updater/updater.go:applyDownloadedFile":      "visible installer / macOS open",
		"internal/updater/updater.go:launchWindowsPortableSwap": "self-update swap script with HideCmdWindowNoConsole",

		// Pure *exec.Cmd spec factories whose Path/Args/Env are extracted and executed via sysutil.StartHiddenProcess:
		"internal/agents/cursor_runner.go:BuildCursorCommand": "returns *exec.Cmd spec consumed by streamSession/StartHiddenProcess",
		"internal/agents/deepseek_runner.go:Start":            "factory closure consumed by startACPSession/streamSession -> StartHiddenProcess",

		// macOS-only xattr quarantine cleanup guarded by runtime.GOOS == "darwin":
		"internal/sources/dws_bootstrap.go:InstallDWS": "macOS-only xattr -d com.apple.quarantine",

		// sysutil's own emergency fallback (only if CreateDesktopW/CreateProcessW fails, with ConfigureCmdLifecycle):
		"internal/sysutil/hidden_exec_windows.go:runHiddenProcessFallback":   "sysutil fallback with ConfigureCmdLifecycle",
		"internal/sysutil/hidden_exec_windows.go:startHiddenProcessFallback": "sysutil fallback with ConfigureCmdLifecycle",
	}

	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	fset := token.NewFileSet()
	skipDirs := map[string]bool{
		".git":         true,
		"node_modules": true,
		"mobile":       true,
		"dist":         true,
		"build":        true,
		"tests":        true,
		"scripts":      true,
	}

	var violations []string

	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		if strings.HasSuffix(name, "_test.go") ||
			strings.HasSuffix(name, "_unix.go") ||
			strings.HasSuffix(name, "_other.go") ||
			strings.HasSuffix(name, "_darwin.go") ||
			strings.HasSuffix(name, "_linux.go") {
			return nil
		}

		fileNode, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return parseErr
		}

		rel, relErr := filepath.Rel(repoRoot, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)

		for _, decl := range fileNode.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			funcName := fn.Name.Name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				ident, ok := sel.X.(*ast.Ident)
				if !ok || ident.Name != "exec" {
					return true
				}
				if sel.Sel.Name != "Command" && sel.Sel.Name != "CommandContext" {
					return true
				}
				key := rel + ":" + funcName
				if _, ok := allowed[key]; !ok {
					pos := fset.Position(call.Pos())
					violations = append(violations,
						rel+":"+strconvItoa(pos.Line)+" ("+funcName+"): raw exec."+sel.Sel.Name+
							" — use sysutil.RunHiddenProcess / sysutil.StartHiddenProcess instead (or audit & allowlist if launching a visible GUI)")
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo failed: %v", err)
	}

	if len(violations) > 0 {
		t.Fatalf("found %d un-audited raw exec.Command call(s) in Windows-reachable production code:\n  - %s",
			len(violations), strings.Join(violations, "\n  - "))
	}
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}
