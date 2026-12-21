//go:build windows

package desktop

import (
	"reflect"
	"syscall"
	"testing"
	"unsafe"
)

func parseWindowsCommandLineForTest(t *testing.T, cmdLine string) []string {
	t.Helper()
	cmdPtr, err := syscall.UTF16PtrFromString(cmdLine)
	if err != nil {
		t.Fatalf("UTF16PtrFromString(%q): %v", cmdLine, err)
	}
	var argc int32
	argv, err := syscall.CommandLineToArgv(cmdPtr, &argc)
	if err != nil {
		t.Fatalf("CommandLineToArgv(%q): %v", cmdLine, err)
	}
	defer syscall.LocalFree(syscall.Handle(unsafe.Pointer(argv)))
	out := make([]string, int(argc))
	for i := 0; i < int(argc); i++ {
		out[i] = syscall.UTF16ToString(argv[i][:])
	}
	return out
}

func TestWave45BuildAutostartCommandLine(t *testing.T) {
	tests := []struct {
		name      string
		exe       string
		silent    bool
		extraArgs []string
		wantArgv  []string
	}{
		{
			name:      "simple_exe_silent",
			exe:       `C:\StarHelm\starhelm.exe`,
			silent:    true,
			extraArgs: nil,
			wantArgv:  []string{`C:\StarHelm\starhelm.exe`, `--autostart`},
		},
		{
			name:      "spaces_in_exe_and_args",
			exe:       `C:\Program Files\StarHelm App\starhelm.exe`,
			silent:    true,
			extraArgs: []string{"--data-dir", `C:\Users\My User\StarHelm Data`},
			wantArgv:  []string{`C:\Program Files\StarHelm App\starhelm.exe`, `--autostart`, `--data-dir`, `C:\Users\My User\StarHelm Data`},
		},
		{
			name:      "trailing_backslash_plain_and_spaced",
			exe:       `C:\Program Files\StarHelm\starhelm.exe`,
			silent:    false,
			extraArgs: []string{"--root", `D:\StarHelm\`, "--dir", `D:\Star Helm\`},
			wantArgv:  []string{`C:\Program Files\StarHelm\starhelm.exe`, `--root`, `D:\StarHelm\`, `--dir`, `D:\Star Helm\`},
		},
		{
			name:      "trailing_backslash_in_exe",
			exe:       `D:\StarHelm\`,
			silent:    true,
			extraArgs: []string{`D:\My Folder\\`},
			wantArgv:  []string{`D:\StarHelm\`, `--autostart`, `D:\My Folder\\`},
		},
		{
			name:      "embedded_quotes_and_backslashes",
			exe:       `C:\Program Files\StarHelm\starhelm.exe`,
			silent:    true,
			extraArgs: []string{`--label=say "hello"`, `a\"b`, `   `, ``},
			wantArgv:  []string{`C:\Program Files\StarHelm\starhelm.exe`, `--autostart`, `--label=say "hello"`, `a\"b`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmdLine := buildAutostartCommandLine(tc.exe, tc.silent, tc.extraArgs)
			gotArgv := parseWindowsCommandLineForTest(t, cmdLine)
			if !reflect.DeepEqual(gotArgv, tc.wantArgv) {
				t.Fatalf("cmdLine=%q\ngot  argv: %#v\nwant argv: %#v", cmdLine, gotArgv, tc.wantArgv)
			}
		})
	}
}
