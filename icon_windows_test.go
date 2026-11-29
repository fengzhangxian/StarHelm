//go:build windows && (amd64 || arm64)

package main

import (
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestExecutableIcon(t *testing.T) {
	var module windows.Handle
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &module); err != nil {
		t.Fatal(err)
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	// MyGo and Windows Taskbar load resource ID #1 for the application/HWND class icon.
	if icon, _, err := user32.NewProc("LoadIconW").Call(uintptr(module), 1); icon == 0 {
		t.Fatalf("load application icon resource 1: %v", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		t.Fatal(err)
	}
	extract := windows.NewLazySystemDLL("shell32.dll").NewProc("ExtractIconExW")
	var large, small uintptr
	count, _, err := extract.Call(uintptr(unsafe.Pointer(path)), 0,
		uintptr(unsafe.Pointer(&large)), uintptr(unsafe.Pointer(&small)), 1)
	destroy := user32.NewProc("DestroyIcon")
	for _, icon := range []uintptr{large, small} {
		if icon != 0 {
			defer destroy.Call(icon)
		}
	}
	if uint32(count) == 0 || uint32(count) == ^uint32(0) || large == 0 || small == 0 {
		t.Fatalf("extract executable icon group 0: count=%d, large=%#x, small=%#x: %v", count, large, small, err)
	}
}
