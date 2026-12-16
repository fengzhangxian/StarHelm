//go:build windows

package desktop

import (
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
	procSysParamW  = user32Widget.NewProc("SystemParametersInfoW")
	procGetSysMet  = user32Widget.NewProc("GetSystemMetrics")
	procDwmSetAttr = dwmapiWidget.NewProc("DwmSetWindowAttribute")
)

const (
	gwlExStyle              = ^uintptr(19) // -20 (GWL_EXSTYLE)
	gwlpHwndParent          = ^uintptr(7)  // -8  (GWLP_HWNDPARENT: sets owner on top-level windows)
	wsExToolWindow          = 0x00000080
	wsExAppWindow           = 0x00040000
	hwndBottom              = uintptr(1)
	swpNoSize               = 0x0001
	swpNoMove               = 0x0002
	swpNoActivate           = 0x0010
	swpFrameChanged         = 0x0020
	spiGetWorkArea          = 0x0030
	smXVirtualScreen        = 76
	smYVirtualScreen        = 77
	smCXVirtualScreen       = 78
	smCYVirtualScreen       = 79
	dwmwaWindowCornerPref   = 33
	dwmwcpRound             = 2
)

type winRect struct {
	Left, Top, Right, Bottom int32
}

// findDesktopListViewHWND locates the Windows desktop icon container (SysListView32 inside SHELLDLL_DefView)
// across both classic Progman and Windows 10/11 WorkerW wallpaper hosts.
// Using this HWND as the top-level window's owner (via GWLP_HWNDPARENT) replicates TickTick's exact
// wallpaper-pinned widget behavior: sits directly above the wallpaper, stays behind normal apps,
// survives Win+D ("Show Desktop"), and preserves full WebView2 input/IME/dropdown support.
func findDesktopListViewHWND() uintptr {
	progmanCls, _ := syscall.UTF16PtrFromString("Progman")
	defViewCls, _ := syscall.UTF16PtrFromString("SHELLDLL_DefView")
	listViewCls, _ := syscall.UTF16PtrFromString("SysListView32")

	// Fast path: Progman -> SHELLDLL_DefView -> SysListView32
	if progman, _, _ := procFindWinW.Call(uintptr(unsafe.Pointer(progmanCls)), 0); progman != 0 {
		if defView, _, _ := procFindWinExW.Call(progman, 0, uintptr(unsafe.Pointer(defViewCls)), 0); defView != 0 {
			if lv, _, _ := procFindWinExW.Call(defView, 0, uintptr(unsafe.Pointer(listViewCls)), 0); lv != 0 {
				return lv
			}
			return defView
		}
	}

	// Fallback: enumerate top-level WorkerW hosts when wallpaper slideshows / Windows 11 24H2 moved SHELLDLL_DefView
	var found uintptr
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		defView, _, _ := procFindWinExW.Call(hwnd, 0, uintptr(unsafe.Pointer(defViewCls)), 0)
		if defView != 0 {
			if lv, _, _ := procFindWinExW.Call(defView, 0, uintptr(unsafe.Pointer(listViewCls)), 0); lv != 0 {
				found = lv
			} else {
				found = defView
			}
			return 0 // stop enumeration
		}
		return 1
	})
	_, _, _ = procEnumWins.Call(cb, 0)
	return found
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

	// Hide from taskbar & Alt+Tab switcher via WS_EX_TOOLWINDOW
	if procGetWinLong.Find() == nil && procSetWinLong.Find() == nil {
		exStyle, _, _ := procGetWinLong.Call(hwnd, gwlExStyle)
		nextStyle := (exStyle | wsExToolWindow) &^ wsExAppWindow
		if nextStyle != exStyle {
			_, _, _ = procSetWinLong.Call(hwnd, gwlExStyle, nextStyle)
		}
	}

	// Crisp Windows 11 DWM rounded corners
	if procDwmSetAttr.Find() == nil {
		pref := uint32(dwmwcpRound)
		_, _, _ = procDwmSetAttr.Call(hwnd, dwmwaWindowCornerPref, uintptr(unsafe.Pointer(&pref)), unsafe.Sizeof(pref))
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
			if owner := findDesktopListViewHWND(); owner != 0 {
				_, _, _ = procSetWinLong.Call(hwnd, gwlpHwndParent, owner)
			}
		}
		if procSetWinPos.Find() == nil {
			_, _, _ = procSetWinPos.Call(hwnd, hwndBottom, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpFrameChanged)
		}
	}
}

// clampWidgetBounds keeps the sticky widget visible across single and multi-monitor virtual desktops.
func clampWidgetBounds(x, y, w, h int, hasBounds bool) (int, int, int, int) {
	if w < 300 {
		w = 380
	}
	if h < 320 {
		h = 620
	}
	var wa winRect
	if r, _, _ := procSysParamW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&wa)), 0); r != 0 {
		if !hasBounds {
			defX := int(wa.Right) - w - 28
			defY := int(wa.Top) + 56
			if defX < int(wa.Left)+16 {
				defX = int(wa.Left) + 16
			}
			if defY+h > int(wa.Bottom)-16 {
				h = int(wa.Bottom) - defY - 16
				if h < 360 {
					h = 360
				}
			}
			return defX, defY, w, h
		}
	} else if !hasBounds {
		return 1020, 64, w, h
	}

	vx := int(int32(getSysMetric(smXVirtualScreen)))
	vy := int(int32(getSysMetric(smYVirtualScreen)))
	vw := int(int32(getSysMetric(smCXVirtualScreen)))
	vh := int(int32(getSysMetric(smCYVirtualScreen)))
	if vw > 0 && vh > 0 {
		if x < vx-w+100 {
			x = vx + 24
		}
		if x > vx+vw-100 {
			x = vx + vw - w - 24
		}
		if y < vy {
			y = vy + 24
		}
		if y > vy+vh-120 {
			y = vy + vh - h - 24
		}
	}
	return x, y, w, h
}

func getSysMetric(idx int) uintptr {
	v, _, _ := procGetSysMet.Call(uintptr(idx))
	return v
}
