//go:build !windows

package desktop

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo"
)

const (
	hkModAlt     uint32 = 0x0001
	hkModControl uint32 = 0x0002
	hkModShift   uint32 = 0x0004
	hkModWin     uint32 = 0x0008
)

// GlobalHotkey manages a native OS global shortcut via mygo.GlobalShortcut on macOS/Linux.
type GlobalHotkey struct {
	mu   sync.Mutex
	acc  string
	done bool
}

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
		case "ALT", "OPTION", "OPT":
			mods |= hkModAlt
		case "CTRL", "CONTROL":
			mods |= hkModControl
		case "SHIFT":
			mods |= hkModShift
		case "WIN", "WINDOWS", "SUPER", "META", "CMD", "COMMAND":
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

func formatMyGoAccelerator(mods, vk uint32) string {
	var parts []string
	if mods&hkModControl != 0 {
		parts = append(parts, "Ctrl")
	}
	if mods&hkModAlt != 0 {
		parts = append(parts, "Alt")
	}
	if mods&hkModShift != 0 {
		parts = append(parts, "Shift")
	}
	if mods&hkModWin != 0 {
		if runtime.GOOS == "darwin" {
			parts = append(parts, "Cmd")
		} else {
			parts = append(parts, "Super")
		}
	}
	switch {
	case vk == 0x20:
		parts = append(parts, "Space")
	case vk >= 0x70 && vk <= 0x7B:
		parts = append(parts, fmt.Sprintf("F%d", vk-0x70+1))
	default:
		parts = append(parts, string(rune(vk)))
	}
	return strings.Join(parts, "+")
}

// StartGlobalHotkey registers a macOS/Linux system-wide shortcut via mygo.GlobalShortcut.
func StartGlobalHotkey(spec string, onTrigger func()) (*GlobalHotkey, error) {
	mods, vk, ok := ParseHotkeySpec(spec)
	if !ok {
		return nil, fmt.Errorf("无效的快捷键格式: %q", spec)
	}
	acc := formatMyGoAccelerator(mods, vk)
	if err := mygo.GlobalShortcut.Register(acc, func() {
		if onTrigger != nil {
			go onTrigger()
		}
	}); err != nil {
		return nil, err
	}
	return &GlobalHotkey{acc: acc}, nil
}

// Stop unregisters the macOS/Linux global shortcut.
func (h *GlobalHotkey) Stop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done || h.acc == "" {
		return
	}
	h.done = true
	mygo.GlobalShortcut.Unregister(h.acc)
}
