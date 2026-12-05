//go:build !windows

package desktop

import (
	"strconv"
	"strings"
)

const (
	hkModAlt     uint32 = 0x0001
	hkModControl uint32 = 0x0002
	hkModShift   uint32 = 0x0004
	hkModWin     uint32 = 0x0008
)

// GlobalHotkey is a no-op stub on non-Windows platforms.
type GlobalHotkey struct{}

// ParseHotkeySpec parses shortcut strings such as "Alt+Shift+N", "Ctrl+Shift+Space", or "Win+F9"
// into modifier bitflags and virtual-key code.
func ParseHotkeySpec(spec string) (mods uint32, vk uint32, ok bool) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return 0, 0, false
	}
	parts := strings.Split(s, "+")
	for _, raw := range parts {
		tok := strings.ToUpper(strings.TrimSpace(raw))
		if tok == "" {
			return 0, 0, false
		}
		switch tok {
		case "ALT":
			mods |= hkModAlt
		case "CTRL", "CONTROL":
			mods |= hkModControl
		case "SHIFT":
			mods |= hkModShift
		case "WIN", "WINDOWS", "SUPER", "META", "CMD":
			mods |= hkModWin
		default:
			if vk != 0 {
				return 0, 0, false
			}
			parsedVK, valid := hkParseKeyToken(tok)
			if !valid {
				return 0, 0, false
			}
			vk = parsedVK
		}
	}
	if mods == 0 || vk == 0 {
		return 0, 0, false
	}
	return mods, vk, true
}

func hkParseKeyToken(tok string) (uint32, bool) {
	if tok == "SPACE" {
		return 0x20, true
	}
	if len(tok) == 1 {
		ch := tok[0]
		if ch >= 'A' && ch <= 'Z' {
			return uint32(ch), true
		}
		if ch >= '0' && ch <= '9' {
			return uint32(ch), true
		}
		return 0, false
	}
	if strings.HasPrefix(tok, "F") && len(tok) <= 3 {
		n, err := strconv.Atoi(tok[1:])
		if err == nil && n >= 1 && n <= 12 {
			return uint32(0x70 + (n - 1)), true
		}
	}
	return 0, false
}

// StartGlobalHotkey returns a no-op handle on non-Windows platforms.
func StartGlobalHotkey(spec string, onTrigger func()) (*GlobalHotkey, error) {
	return &GlobalHotkey{}, nil
}

// Stop is a no-op on non-Windows platforms.
func (h *GlobalHotkey) Stop() {}
