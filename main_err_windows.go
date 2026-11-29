//go:build windows

package main

import "golang.org/x/sys/windows"

func showFatalDialog(title, msg string) {
	if ptr, err := windows.UTF16PtrFromString(msg); err == nil {
		_, _ = windows.MessageBox(0, ptr, windows.StringToUTF16Ptr(title), windows.MB_OK|windows.MB_ICONERROR)
	}
}
