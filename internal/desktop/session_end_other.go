//go:build !windows

package desktop

func installSessionEndHook(hwnd uintptr, onEndSession func()) func() {
	return func() {}
}
