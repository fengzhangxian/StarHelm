//go:build windows

package desktop

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"
)

func TestWindowsBrowserResolutionAndShellExecuteStruct(t *testing.T) {
	// 1. Verify exact SHELLEXECUTEINFOW ABI size on 64-bit / 32-bit Windows
	sz := unsafe.Sizeof(shellExecuteInfoW{})
	if unsafe.Sizeof(uintptr(0)) == 8 && sz != 112 {
		t.Fatalf("expected 64-bit SHELLEXECUTEINFOW size 112, got %d", sz)
	}
	if unsafe.Sizeof(uintptr(0)) == 4 && sz != 60 {
		t.Fatalf("expected 32-bit SHELLEXECUTEINFOW size 60, got %d", sz)
	}

	// 2. Verify parseBrowserExeFromCommand handles quoted paths, env vars, and rejects shell wrappers
	dir := t.TempDir()
	fakeExe := filepath.Join(dir, "My Browser", "browser.exe")
	if err := os.MkdirAll(filepath.Dir(fakeExe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeExe, []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := parseBrowserExeFromCommand(`"` + fakeExe + `" --single-argument %1`)
	if got != fakeExe {
		t.Fatalf("expected %q, got %q", fakeExe, got)
	}
	if bad := parseBrowserExeFromCommand(`rundll32.exe url.dll,FileProtocolHandler %1`); bad != "" {
		t.Fatalf("expected rundll32 wrapper to be rejected, got %q", bad)
	}

	// 3. Verify live Windows machine resolves either default browser or an installed browser cleanly
	def := resolveDefaultBrowserWindows("https")
	inst := findInstalledBrowserWindows()
	t.Logf("resolved default=%q installed=%q", def, inst)
	if def == "" && inst == "" {
		t.Fatalf("expected at least one browser detected on Windows")
	}

	// 4. Verify live Windows integrity-level reading works without error
	selfIL, ok := getCurrentProcessIntegrityLevel()
	if !ok || selfIL < ilLow {
		t.Fatalf("expected valid current process integrity level, got ok=%v il=0x%X", ok, selfIL)
	}
	deskIL, hasDesk := getDesktopTrayIntegrityLevel(selfIL)
	notice := CheckDesktopPrivilegeNotice()
	t.Logf("selfIL=0x%X(%s) deskIL=0x%X(hasDesk=%v) notice=%+v", selfIL, formatIntegrityLevel(selfIL), deskIL, hasDesk, notice)
}
