package updater

import (
	"archive/zip"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWave52ExtractPortableRelaunchArgsAllFlagForms(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "double_dash_separate",
			args: []string{"--autostart", "--data-dir", `D:\StarHelmData\`, "--no-autostart-sync"},
			want: []string{"--data-dir", `D:\StarHelmData`, "--no-autostart-sync"},
		},
		{
			name: "single_dash_separate",
			args: []string{"-data-dir", `D:\StarHelmData\`, "-no-autostart-sync"},
			want: []string{"--data-dir", `D:\StarHelmData`, "--no-autostart-sync"},
		},
		{
			name: "double_dash_equals",
			args: []string{`--data-dir=D:\StarHelmData\`, "--no-autostart-sync"},
			want: []string{"--data-dir", `D:\StarHelmData`, "--no-autostart-sync"},
		},
		{
			name: "single_dash_equals",
			args: []string{`-data-dir=D:\StarHelmData\\\`, "-no-autostart-sync"},
			want: []string{"--data-dir", `D:\StarHelmData`, "--no-autostart-sync"},
		},
		{
			name: "drive_root_equals",
			args: []string{`-data-dir=C:\`},
			want: []string{"--data-dir", `C:\`},
		},
		{
			name: "empty_equals_ignored",
			args: []string{"--data-dir=", "-data-dir=", "-no-autostart-sync"},
			want: []string{"--no-autostart-sync"},
		},
		{
			name: "stop_at_double_dash_terminator",
			args: []string{"-no-autostart-sync", "--", "--data-dir", `D:\Ignored`},
			want: []string{"--no-autostart-sync"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractPortableRelaunchArgs(tc.args)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("extractPortableRelaunchArgs(%#v) = %#v, want %#v", tc.args, got, tc.want)
			}
		})
	}
}

func TestWave52LaunchWindowsPortableSwapRemovesScriptOnStartFailure(t *testing.T) {
	origStart := startWindowsSwapCmdFn
	t.Cleanup(func() { startWindowsSwapCmdFn = origStart })

	pid := 987654321
	scriptPath := filepath.Join(os.TempDir(), fmt.Sprintf("starhelm-swap-%d.cmd", pid))
	_ = os.Remove(scriptPath)
	t.Cleanup(func() { _ = os.Remove(scriptPath) })

	injectedErr := errors.New("simulated cmd.Start failure")
	var existedBeforeStart bool
	startWindowsSwapCmdFn = func(cmd *exec.Cmd) error {
		if _, err := os.Stat(scriptPath); err == nil {
			existedBeforeStart = true
		}
		return injectedErr
	}

	err := launchWindowsPortableSwap(pid, `D:\Portable\StarHelm.exe`, `D:\Portable\StarHelm.exe.new`, []string{"--no-autostart-sync"})
	if !errors.Is(err, injectedErr) {
		t.Fatalf("expected injected start error, got %v", err)
	}
	if !existedBeforeStart {
		t.Fatalf("expected swap script %s to exist before cmd.Start()", scriptPath)
	}
	if _, statErr := os.Stat(scriptPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected swap script %s to be removed on cmd.Start() failure, statErr=%v", scriptPath, statErr)
	}
}

func TestWave52ExtractSingleExeFromZipRemovesOutputOnCloseFailure(t *testing.T) {
	origClose := closeExtractedExeFn
	t.Cleanup(func() { closeExtractedExeFn = origClose })

	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "portable.zip")
	outExePath := filepath.Join(tmp, "StarHelm.exe.new")

	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(zf)
	fw, err := zw.Create("StarHelm/StarHelm.exe")
	if err != nil {
		t.Fatalf("zip create entry: %v", err)
	}
	if _, err := fw.Write([]byte("MZ-fake-portable-exe-payload")); err != nil {
		t.Fatalf("zip write entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close writer: %v", err)
	}
	if err := zf.Close(); err != nil {
		t.Fatalf("zip close file: %v", err)
	}

	injectedCloseErr := errors.New("simulated out.Close flush error")
	closeExtractedExeFn = func(f *os.File) error {
		_ = f.Close()
		return injectedCloseErr
	}

	err = extractSingleExeFromZip(zipPath, outExePath)
	if !errors.Is(err, injectedCloseErr) {
		t.Fatalf("expected injected close error, got %v", err)
	}
	if _, statErr := os.Stat(outExePath); !os.IsNotExist(statErr) {
		t.Fatalf("expected partial output %s to be removed on out.Close() failure, statErr=%v", outExePath, statErr)
	}
}
