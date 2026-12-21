//go:build windows

package app

import (
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type systemFontInfo struct {
	Name string `json:"name"`
	Mono bool   `json:"mono"`
}

var (
	sysFontsOnce  sync.Once
	sysFontsCache []systemFontInfo
)

const (
	lfFaceSize       = 32
	defaultCharset   = 1
	fixedPitchMask   = 0x03
	fixedPitchValue  = 1
)

type winLogFontW struct {
	Height         int32
	Width          int32
	Escapement     int32
	Orientation    int32
	Weight         int32
	Italic         byte
	Underline      byte
	StrikeOut      byte
	CharSet        byte
	OutPrecision   byte
	ClipPrecision  byte
	Quality        byte
	PitchAndFamily byte
	FaceName       [lfFaceSize]uint16
}

var (
	modUser32            = windows.NewLazySystemDLL("user32.dll")
	modGdi32             = windows.NewLazySystemDLL("gdi32.dll")
	procGetDC            = modUser32.NewProc("GetDC")
	procReleaseDC        = modUser32.NewProc("ReleaseDC")
	procEnumFontFamilies = modGdi32.NewProc("EnumFontFamiliesExW")
)

func listSystemFonts() []systemFontInfo {
	sysFontsOnce.Do(func() {
		seen := make(map[string]bool, 128)
		monoMap := make(map[string]bool, 128)

		hdc, _, _ := procGetDC.Call(0)
		if hdc != 0 {
			defer procReleaseDC.Call(0, hdc)
			var lf winLogFontW
			lf.CharSet = defaultCharset

			cb := syscall.NewCallback(func(lpelfe uintptr, _ uintptr, _ uint32, _ uintptr) uintptr {
				if lpelfe == 0 {
					return 1
				}
				entry := (*winLogFontW)(unsafe.Pointer(lpelfe))
				name := strings.TrimSpace(windows.UTF16ToString(entry.FaceName[:]))
				if name == "" || strings.HasPrefix(name, "@") {
					return 1
				}
				seen[name] = true
				if (entry.PitchAndFamily & fixedPitchMask) == fixedPitchValue {
					monoMap[name] = true
				}
				return 1
			})

			_, _, _ = procEnumFontFamilies.Call(
				hdc,
				uintptr(unsafe.Pointer(&lf)),
				cb,
				0,
				0,
			)
		}

		out := make([]systemFontInfo, 0, len(seen))
		for name := range seen {
			isMono := monoMap[name]
			if !isMono {
				low := strings.ToLower(name)
				if strings.Contains(low, "mono") || strings.Contains(low, "code") ||
					low == "consolas" || low == "menlo" || low == "courier new" ||
					strings.Contains(low, "sarasa") && strings.Contains(low, "term") {
					isMono = true
				}
			}
			out = append(out, systemFontInfo{Name: name, Mono: isMono})
		}
		sort.Slice(out, func(i, j int) bool {
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		})
		sysFontsCache = out
	})
	cp := make([]systemFontInfo, len(sysFontsCache))
	copy(cp, sysFontsCache)
	return cp
}
