//go:build windows

package desktop

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/egoist/mygo"
)

var (
	user32Widget   = syscall.NewLazyDLL("user32.dll")
	dwmapiWidget   = syscall.NewLazyDLL("dwmapi.dll")
	procFindWinW   = user32Widget.NewProc("FindWindowW")
	procFindWinExW = user32Widget.NewProc("FindWindowExW")
	procEnumWins   = user32Widget.NewProc("EnumWindows")
	procGetWinLong = user32Widget.NewProc("GetWindowLongPtrW")
	procSetWinLong = user32Widget.NewProc("SetWindowLongPtrW")
	procSetWinPos   = user32Widget.NewProc("SetWindowPos")
	procGetCurPos   = user32Widget.NewProc("GetCursorPos")
	procGetWinRect  = user32Widget.NewProc("GetWindowRect")
	procIsWinVis    = user32Widget.NewProc("IsWindowVisible")
	procGetAsyncKey = user32Widget.NewProc("GetAsyncKeyState")
	procDwmSetAttr  = dwmapiWidget.NewProc("DwmSetWindowAttribute")
	procDwmExtend  = dwmapiWidget.NewProc("DwmExtendFrameIntoClientArea")
)

type widgetPoint struct {
	X, Y int32
}

type widgetRect struct {
	Left, Top, Right, Bottom int32
}

type dwmMargins struct {
	Left, Right, Top, Bottom int32
}

const (
	gwlStyle               = ^uintptr(15) // -16 (GWL_STYLE)
	gwlExStyle             = ^uintptr(19) // -20 (GWL_EXSTYLE)
	gwlpHwndParent         = ^uintptr(7)  // -8  (GWLP_HWNDPARENT: sets owner on top-level windows)
	wsCaption              = 0x00C00000
	wsSysMenu              = 0x00080000
	wsExToolWindow         = 0x00000080
	wsExAppWindow          = 0x00040000
	wsExNoActivate         = 0x08000000
	hwndTopMost            = ^uintptr(0)  // -1 (HWND_TOPMOST)
	hwndBottom             = uintptr(1)
	swpNoSize              = 0x0001
	swpNoMove              = 0x0002
	swpNoZOrder            = 0x0004
	swpNoActivate          = 0x0010
	swpFrameChanged        = 0x0020
	swpShowWindow          = 0x0040
	dwmwaNCRenderingPolicy = 2
	dwmncrpDisabled        = 1
	dwmwaWindowCornerPref  = 33
	dwmwaBorderColor       = 34
	dwmwaCaptionColor      = 35
	dwmwcpDoNotRound       = 1
	dwmwaColorNone         = 0xFFFFFFFE
)

type desktopFindCtx struct {
	defViewCls *uint16
	found      uintptr
}

var (
	desktopEnumOnce sync.Once
	desktopEnumCB   uintptr
)

func initDesktopEnumCallback() {
	desktopEnumOnce.Do(func() {
		desktopEnumCB = syscall.NewCallback(func(hwnd uintptr, lParam uintptr) uintptr {
			ctx := (*desktopFindCtx)(unsafe.Pointer(lParam))
			if ctx == nil {
				return 0
			}
			defView, _, _ := procFindWinExW.Call(hwnd, 0, uintptr(unsafe.Pointer(ctx.defViewCls)), 0)
			if defView != 0 {
				// Return the top-level desktop host window (WorkerW / Progman) that owns SHELLDLL_DefView.
				ctx.found = hwnd
				return 0
			}
			return 1
		})
	})
}

// findDesktopOwnerHWND locates the top-level desktop host (Progman or WorkerW containing SHELLDLL_DefView)
// without leaking syscall callbacks across repeated invocations.
// Setting this HWND as owner via GWLP_HWNDPARENT pins the widget directly above the wallpaper,
// keeps it behind normal windows, survives Win+D, and preserves full WebView2 input/IME/popups.
func findDesktopOwnerHWND() uintptr {
	progmanCls, _ := syscall.UTF16PtrFromString("Progman")
	defViewCls, _ := syscall.UTF16PtrFromString("SHELLDLL_DefView")

	// Fast path: Progman hosts SHELLDLL_DefView directly
	if progman, _, _ := procFindWinW.Call(uintptr(unsafe.Pointer(progmanCls)), 0); progman != 0 {
		if defView, _, _ := procFindWinExW.Call(progman, 0, uintptr(unsafe.Pointer(defViewCls)), 0); defView != 0 {
			return progman
		}
	}

	// Fallback: enumerate top-level WorkerW hosts using the package-level singleton callback
	initDesktopEnumCallback()
	ctx := desktopFindCtx{defViewCls: defViewCls}
	_, _, _ = procEnumWins.Call(desktopEnumCB, uintptr(unsafe.Pointer(&ctx)))
	runtime.KeepAlive(&ctx)
	runtime.KeepAlive(defViewCls)
	return ctx.found
}

// applyWidgetNativeStyle applies Windows DWM rounded corners, WS_EX_TOOLWINDOW (no taskbar/Alt+Tab),
// and the selected Z-order pin mode (desktop wallpaper attachment, always-on-top, or normal).
func applyWidgetNativeStyle(win *mygo.Window, pinMode string) {
	if win == nil || win.IsDestroyed() {
		return
	}
	hwnd := win.NativeHandle()
	if hwnd == 0 {
		return
	}

	// Strip WS_CAPTION (WS_BORDER | WS_DLGFRAME) & WS_SYSMENU so Windows never paints
	// a 1px classic top line on focus/activation, while keeping WS_THICKFRAME for native edge resize.
	// Also hide from taskbar & Alt+Tab via WS_EX_TOOLWINDOW.
	if procGetWinLong.Find() == nil && procSetWinLong.Find() == nil {
		changed := false
		style, _, _ := procGetWinLong.Call(hwnd, gwlStyle)
		nextWinStyle := style &^ (wsCaption | wsSysMenu)
		if nextWinStyle != style {
			_, _, _ = procSetWinLong.Call(hwnd, gwlStyle, nextWinStyle)
			changed = true
		}
		exStyle, _, _ := procGetWinLong.Call(hwnd, gwlExStyle)
		nextExStyle := (exStyle | wsExToolWindow) &^ wsExAppWindow
		if nextExStyle != exStyle {
			_, _, _ = procSetWinLong.Call(hwnd, gwlExStyle, nextExStyle)
			changed = true
		}
		if changed && procSetWinPos.Find() == nil {
			_, _, _ = procSetWinPos.Call(hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChanged)
		}
	}

	// Disable Windows 11 DWM non-client frame/rounding/border/caption and ensure zero top frame margin
	// so the transparent WebView2 CSS .w-shell renders crisp borderless rounded corners with zero artifacts.
	if procDwmSetAttr.Find() == nil {
		ncDisabled := uint32(dwmncrpDisabled)
		_, _, _ = procDwmSetAttr.Call(hwnd, dwmwaNCRenderingPolicy, uintptr(unsafe.Pointer(&ncDisabled)), unsafe.Sizeof(ncDisabled))
		noRound := uint32(dwmwcpDoNotRound)
		_, _, _ = procDwmSetAttr.Call(hwnd, dwmwaWindowCornerPref, uintptr(unsafe.Pointer(&noRound)), unsafe.Sizeof(noRound))
		borderNone := uint32(dwmwaColorNone)
		_, _, _ = procDwmSetAttr.Call(hwnd, dwmwaBorderColor, uintptr(unsafe.Pointer(&borderNone)), unsafe.Sizeof(borderNone))
		_, _, _ = procDwmSetAttr.Call(hwnd, dwmwaCaptionColor, uintptr(unsafe.Pointer(&borderNone)), unsafe.Sizeof(borderNone))
	}
	if procDwmExtend.Find() == nil {
		zeroMargins := dwmMargins{}
		_, _, _ = procDwmExtend.Call(hwnd, uintptr(unsafe.Pointer(&zeroMargins)))
	}

	switch normalizeWidgetPinMode(pinMode) {
	case "topmost":
		if procSetWinLong.Find() == nil {
			_, _, _ = procSetWinLong.Call(hwnd, gwlpHwndParent, 0)
		}
		win.SetAlwaysOnTop(true)
	case "normal":
		if procSetWinLong.Find() == nil {
			_, _, _ = procSetWinLong.Call(hwnd, gwlpHwndParent, 0)
		}
		win.SetAlwaysOnTop(false)
	default: // "desktop": pin directly above wallpaper & survive Win+D
		win.SetAlwaysOnTop(false)
		if procSetWinLong.Find() == nil {
			if owner := findDesktopOwnerHWND(); owner != 0 {
				_, _, _ = procSetWinLong.Call(hwnd, gwlpHwndParent, owner)
			}
		}
		if procSetWinPos.Find() == nil {
			_, _, _ = procSetWinPos.Call(hwnd, hwndBottom, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpFrameChanged)
		}
	}
}

// showWidgetDispatchNative shows the floating Station Dock window topmost.
// When noActivate is true (drag-out overlay mode), it enables native click-through (SetIgnoreMouseEvents)
// and uses ShowInactive + WS_EX_NOACTIVATE so the active drag in widgetWin is NEVER interrupted or blurred!
func showWidgetDispatchNative(win *mygo.Window, noActivate bool) {
	if win == nil || win.IsDestroyed() {
		return
	}
	applyWidgetNativeStyle(win, "topmost")
	win.SetIgnoreMouseEvents(noActivate)
	hwnd := win.NativeHandle()
	if hwnd != 0 && procGetWinLong.Find() == nil && procSetWinLong.Find() == nil {
		exStyle, _, _ := procGetWinLong.Call(hwnd, gwlExStyle)
		var nextExStyle uintptr
		if noActivate {
			nextExStyle = (exStyle | wsExToolWindow | wsExNoActivate) &^ wsExAppWindow
		} else {
			nextExStyle = (exStyle | wsExToolWindow) &^ (wsExAppWindow | wsExNoActivate)
		}
		if nextExStyle != exStyle {
			_, _, _ = procSetWinLong.Call(hwnd, gwlExStyle, nextExStyle)
		}
	}
	if noActivate {
		win.ShowInactive()
		if hwnd != 0 && procSetWinPos.Find() == nil {
			_, _, _ = procSetWinPos.Call(hwnd, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpFrameChanged|swpShowWindow)
		}
		return
	}
	win.Show()
	win.Focus()
	if hwnd != 0 && procSetWinPos.Find() == nil {
		_, _, _ = procSetWinPos.Call(hwnd, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpFrameChanged)
	}
}

// getWindowPhysicalRectMain reads a visible window's physical screen rect (must be called on the main thread).
func getWindowPhysicalRectMain(win *mygo.Window) (widgetRect, bool) {
	if win == nil || win.IsDestroyed() {
		return widgetRect{}, false
	}
	hwnd := win.NativeHandle()
	if hwnd == 0 || procGetWinRect.Find() != nil {
		return widgetRect{}, false
	}
	if procIsWinVis.Find() == nil {
		vis, _, _ := procIsWinVis.Call(hwnd)
		if vis == 0 {
			return widgetRect{}, false
		}
	}
	var rc widgetRect
	r, _, _ := procGetWinRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	if r == 0 || rc.Right <= rc.Left || rc.Bottom <= rc.Top {
		return widgetRect{}, false
	}
	return rc, true
}

// getCursorNormalizedInRect computes DPI-independent [0..1] cursor coordinates inside a cached physical rect (thread-safe, 0 main-thread hops).
func getCursorNormalizedInRect(rc widgetRect) (inside bool, u float64, v float64) {
	w := rc.Right - rc.Left
	h := rc.Bottom - rc.Top
	if w <= 0 || h <= 0 || procGetCurPos.Find() != nil {
		return false, 0, 0
	}
	var pt widgetPoint
	r, _, _ := procGetCurPos.Call(uintptr(unsafe.Pointer(&pt)))
	if r == 0 {
		return false, 0, 0
	}
	if pt.X < rc.Left || pt.X > rc.Right || pt.Y < rc.Top || pt.Y > rc.Bottom {
		return false, 0, 0
	}
	return true, float64(pt.X-rc.Left) / float64(w), float64(pt.Y-rc.Top) / float64(h)
}

// isLeftMouseButtonDown reports whether the physical primary mouse button is currently pressed (thread-safe).
func isLeftMouseButtonDown() bool {
	if procGetAsyncKey.Find() != nil {
		return false
	}
	v, _, _ := procGetAsyncKey.Call(0x01) // VK_LBUTTON
	return (v & 0x8000) != 0
}

// supportsNativeDispatchTracker reports whether OS-level cursor + mouse button polling is available.
func supportsNativeDispatchTracker() bool {
	return procGetCurPos.Find() == nil && procGetAsyncKey.Find() == nil && procGetWinRect.Find() == nil
}
