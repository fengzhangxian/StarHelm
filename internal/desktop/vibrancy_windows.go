//go:build windows

package desktop

import (
	"sync"
	"syscall"

	"github.com/egoist/mygo"
)

const (
	wmNCActivate              = 0x0086
	vibrancySubclassID uintptr = 0x53485642 // "SHVB" (StarHelm Vibrancy Backdrop)
)

var (
	vibrancyHookOnce sync.Once
	vibrancyHookCB   uintptr
	vibrancyHookMu   sync.Mutex
	vibrancyActive   = map[uintptr]bool{}
)

func initVibrancyHookCallback() {
	vibrancyHookOnce.Do(func() {
		vibrancyHookCB = syscall.NewCallback(func(hwnd, msg, wParam, lParam, idSubclass, refData uintptr) uintptr {
			switch msg {
			case wmNCActivate:
				vibrancyHookMu.Lock()
				keepActive := vibrancyActive[hwnd]
				vibrancyHookMu.Unlock()
				if keepActive && wParam == 0 {
					// Keep Windows 11 DWMWA_SYSTEMBACKDROP_TYPE (Acrylic/Mica) rendered in its
					// active frosted-glass state even when the window loses focus, while leaving
					// WM_ACTIVATE / focus / keyboard / taskbar semantics completely untouched.
					wParam = 1
				}
			case wmNCDestroy:
				vibrancyHookMu.Lock()
				delete(vibrancyActive, hwnd)
				vibrancyHookMu.Unlock()
				_, _, _ = procRemoveWindowSubclass.Call(hwnd, vibrancyHookCB, idSubclass)
			}
			ret, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
			return ret
		})
	})
}

func setPersistentBackdropHook(hwnd uintptr, enabled bool) {
	if hwnd == 0 {
		return
	}
	if procSetWindowSubclass.Find() != nil || procDefSubclassProc.Find() != nil || procRemoveWindowSubclass.Find() != nil {
		return
	}
	initVibrancyHookCallback()
	vibrancyHookMu.Lock()
	alreadyInstalled := vibrancyActive[hwnd]
	if enabled {
		vibrancyActive[hwnd] = true
	} else {
		delete(vibrancyActive, hwnd)
	}
	vibrancyHookMu.Unlock()

	if enabled && !alreadyInstalled {
		ok, _, _ := procSetWindowSubclass.Call(hwnd, vibrancyHookCB, vibrancySubclassID, 0)
		if ok == 0 {
			vibrancyHookMu.Lock()
			delete(vibrancyActive, hwnd)
			vibrancyHookMu.Unlock()
		}
	} else if !enabled && alreadyInstalled {
		_, _, _ = procRemoveWindowSubclass.Call(hwnd, vibrancyHookCB, vibrancySubclassID)
	}
}

// applyNativeVibrancy applies Windows 11 hardware DWM Acrylic/Mica via mygo.SetVibrancy
// (fully compatible with WS_EX_NOREDIRECTIONBITMAP + WebView2 opacity) and installs a
// lightweight WM_NCACTIVATE subclass hook so DWM keeps frosted glass alive when unfocused.
func applyNativeVibrancy(win *mygo.Window, glassEnabled bool, blurStrength, _ string) {
	if win == nil || win.IsDestroyed() {
		return
	}
	vib := vibrancyFor(glassEnabled, blurStrength)
	win.SetVibrancy(vib)
	setPersistentBackdropHook(win.NativeHandle(), vib != mygo.VibrancyNone)
}
