//go:build windows

package desktop

import (
	"unsafe"

	"github.com/egoist/mygo"
)

var procSetWindowCompositionAttribute = user32Widget.NewProc("SetWindowCompositionAttribute")

const (
	wcaAccentPolicy          = 19
	accentDisabled           = 0
	accentEnableBlurBehind   = 3
	accentEnableAcrylicBlur  = 4
	dwmwaUseImmersiveDark    = 20
	dwmwaSystemBackdropType  = 38
	dwmsbtNone               = 1
	dwmwcpRound              = 2
)

type accentPolicy struct {
	AccentState   uint32
	AccentFlags   uint32
	GradientColor uint32
	AnimationId   uint32
}

type windowCompositionAttribData struct {
	Attrib uint32
	PvData unsafe.Pointer
	CbData uintptr
}

// applyNativeVibrancy applies persistent Windows Acrylic/Blur-Behind via
// SetWindowCompositionAttribute (WCA_ACCENT_POLICY) instead of DWMWA_SYSTEMBACKDROP_TYPE.
// Unlike Windows 11 SystemBackdrop (Mica/Acrylic), WCA_ACCENT_POLICY remains active
// even when the window loses focus, keeping frosted glass & translucency consistent.
func applyNativeVibrancy(win *mygo.Window, glassEnabled bool, blurStrength, colorMode string) {
	if win == nil || win.IsDestroyed() {
		return
	}
	hwnd := win.NativeHandle()
	if hwnd == 0 {
		return
	}

	// Keep native Windows 11 dark/light titlebar/shadow mood synced.
	if procDwmSetAttr.Find() == nil {
		var darkVal uint32
		if colorMode != "light" {
			darkVal = 1
		}
		_, _, _ = procDwmSetAttr.Call(hwnd, dwmwaUseImmersiveDark, uintptr(unsafe.Pointer(&darkVal)), unsafe.Sizeof(darkVal))

		// Disable DWMWA_SYSTEMBACKDROP_TYPE (which Windows 11 turns opaque on window blur)
		// so it never conflicts with persistent WCA_ACCENT_POLICY.
		noneBackdrop := uint32(dwmsbtNone)
		_, _, _ = procDwmSetAttr.Call(hwnd, dwmwaSystemBackdropType, uintptr(unsafe.Pointer(&noneBackdrop)), unsafe.Sizeof(noneBackdrop))

		// Preserve crisp Windows 11 rounded corners.
		roundCorner := uint32(dwmwcpRound)
		_, _, _ = procDwmSetAttr.Call(hwnd, dwmwaWindowCornerPref, uintptr(unsafe.Pointer(&roundCorner)), unsafe.Sizeof(roundCorner))
	}

	if procDwmExtend.Find() == nil {
		margins := dwmMargins{Left: -1, Right: -1, Top: -1, Bottom: -1}
		_, _, _ = procDwmExtend.Call(hwnd, uintptr(unsafe.Pointer(&margins)))
	}

	if procSetWindowCompositionAttribute.Find() != nil {
		// Rare fallback if SetWindowCompositionAttribute is unavailable.
		win.SetVibrancy(vibrancyFor(glassEnabled, blurStrength))
		return
	}

	var policy accentPolicy
	if !glassEnabled || blurStrength == "off" {
		policy = accentPolicy{
			AccentState: accentDisabled,
		}
	} else {
		// Use near-transparent tint (alpha=0x01) so CSS rgba(var(--bg-rgb), var(--stage-opacity))
		// controls the exact theme tint & opacity without double-tinting, while Windows DWM
		// renders live frosted Acrylic blur in both focused AND unfocused states.
		// Format is 0xAABBGGRR.
		grad := uint32(0x0110141C)
		if colorMode == "light" {
			grad = uint32(0x01F6F8FC)
		}
		state := uint32(accentEnableAcrylicBlur)
		if blurStrength == "soft" {
			state = uint32(accentEnableBlurBehind)
		}
		policy = accentPolicy{
			AccentState:   state,
			AccentFlags:   0,
			GradientColor: grad,
		}
	}

	data := windowCompositionAttribData{
		Attrib: wcaAccentPolicy,
		PvData: unsafe.Pointer(&policy),
		CbData: unsafe.Sizeof(policy),
	}
	_, _, _ = procSetWindowCompositionAttribute.Call(hwnd, uintptr(unsafe.Pointer(&data)))
}
