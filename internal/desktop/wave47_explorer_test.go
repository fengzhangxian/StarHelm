//go:build windows

package desktop

import (
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func parseWindowsCmdLine(t *testing.T, cmdLine string) []string {
	t.Helper()
	ptr, err := syscall.UTF16PtrFromString(cmdLine)
	if err != nil {
		t.Fatalf("UTF16PtrFromString(%q): %v", cmdLine, err)
	}
	var argc int32
	argv, err := syscall.CommandLineToArgv(ptr, &argc)
	if err != nil {
		t.Fatalf("CommandLineToArgv(%q): %v", cmdLine, err)
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(argv))))
	out := make([]string, 0, argc)
	for i := int32(0); i < argc; i++ {
		out = append(out, syscall.UTF16ToString(argv[i][:]))
	}
	return out
}

func TestWave47BuildExplorerCmdLine(t *testing.T) {
	t.Run("RejectsControlCharsQuotesAndEmpty", func(t *testing.T) {
		badPaths := []string{
			"",
			"   ",
			"D:\\foo\rbar",
			"D:\\foo\nbar",
			"D:\\foo\n",
			"D:\\foo\r\n",
			"D:\\foo\"bar",
			"D:\\foo\x00bar",
			`"D:\foo"`,
		}
		for _, p := range badPaths {
			for _, sel := range []bool{false, true} {
				got, err := buildExplorerCmdLine(sel, p)
				if err == nil {
					t.Errorf("buildExplorerCmdLine(sel=%v, %q) = %q, expected error", sel, p, got)
				}
			}
		}
	})

	t.Run("DriveRootsAvoidTrailingBackslashQuoteEscape", func(t *testing.T) {
		cases := []struct {
			selectTarget bool
			input        string
			wantCmd      string
			wantArg1     string
		}{
			{false, `D:\`, `explorer.exe D:\`, `D:\`},
			{true, `D:\`, `explorer.exe /select,D:\`, `/select,D:\`},
			{false, `c:\`, `explorer.exe c:\`, `c:\`},
			{true, `C:\.`, `explorer.exe /select,C:\`, `/select,C:\`},
			{false, `D:\My Folder\`, `explorer.exe "D:\My Folder"`, `D:\My Folder`},
			{true, `D:\My Folder\hello, world (1).txt`, `explorer.exe /select,"D:\My Folder\hello, world (1).txt"`, `/select,D:\My Folder\hello, world (1).txt`},
			{false, `\`, `explorer.exe "\."`, `\.`},
			{true, `\`, `explorer.exe /select,"\."`, `/select,\.`},
		}
		for _, tc := range cases {
			got, err := buildExplorerCmdLine(tc.selectTarget, tc.input)
			if err != nil {
				t.Fatalf("buildExplorerCmdLine(sel=%v, %q) unexpected error: %v", tc.selectTarget, tc.input, err)
			}
			if got != tc.wantCmd {
				t.Errorf("buildExplorerCmdLine(sel=%v, %q) = %q, want %q", tc.selectTarget, tc.input, got, tc.wantCmd)
			}
			if strings.Contains(got, `\"`) {
				t.Errorf("buildExplorerCmdLine(sel=%v, %q) = %q contains unsafe \\\" sequence", tc.selectTarget, tc.input, got)
			}
			argv := parseWindowsCmdLine(t, got)
			if len(argv) != 2 || argv[0] != "explorer.exe" || argv[1] != tc.wantArg1 {
				t.Errorf("CommandLineToArgv(%q) = %#v, want [\"explorer.exe\", %q]", got, argv, tc.wantArg1)
			}
		}
	})

	t.Run("OpenAndRevealRejectInvalidCharsWithoutLaunching", func(t *testing.T) {
		for _, bad := range []string{"", "   ", "D:\\bad\"quote", "D:\\bad\nline", "D:\\bad\x00nul"} {
			if err := OpenInExplorer(bad); err == nil {
				t.Errorf("OpenInExplorer(%q) expected error, got nil", bad)
			}
			if err := RevealInExplorer(bad); err == nil {
				t.Errorf("RevealInExplorer(%q) expected error, got nil", bad)
			}
		}
	})
}
