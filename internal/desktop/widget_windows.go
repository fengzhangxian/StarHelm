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
	procSetWinPos  = user32Widget.NewProc("SetWindowPos")
	procDwmSetAttr = dwmapiWidget.NewProc("DwmSetWindowAttribute")
	procDwmExtend  = dwmapiWidget.NewProc("DwmExtendFrameIntoClientArea")
)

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
	hwndBottom             = uintptr(1)
	swpNoSize              = 0x0001
	swpNoMove              = 0x0002
	swpNoZOrder            = 0x0004
	swpNoActivate          = 0x0010
	swpFrameChanged        = 0x0020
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
