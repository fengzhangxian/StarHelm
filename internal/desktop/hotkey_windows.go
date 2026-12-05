//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	hkModAlt      uint32 = 0x0001
	hkModControl  uint32 = 0x0002
	hkModShift    uint32 = 0x0004
	hkModWin      uint32 = 0x0008
	hkModNoRepeat uint32 = 0x4000

	hkWMQuit     uint32 = 0x0012
	hkWMHotkey   uint32 = 0x0312
	hkPMNoRemove uint32 = 0x0000
)

var (
	hkUser32                 = syscall.NewLazyDLL("user32.dll")
	hkKernel32               = syscall.NewLazyDLL("kernel32.dll")
	hkProcGetCurrentThreadId = hkKernel32.NewProc("GetCurrentThreadId")
	hkProcRegisterHotKey     = hkUser32.NewProc("RegisterHotKey")
	hkProcUnregisterHotKey   = hkUser32.NewProc("UnregisterHotKey")
	hkProcGetMessageW        = hkUser32.NewProc("GetMessageW")
	hkProcPeekMessageW       = hkUser32.NewProc("PeekMessageW")
	hkProcPostThreadMessageW = hkUser32.NewProc("PostThreadMessageW")

	hkNextID atomic.Int32
)

type hkPoint struct {
	X int32
	Y int32
}

type hkMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      hkPoint
}

// GlobalHotkey manages a registered Windows global shortcut running on its own locked OS thread.
type GlobalHotkey struct {
	id       int32
	threadID uint32
	done     chan struct{}
	stopOnce sync.Once
}

// ParseHotkeySpec parses shortcut strings such as "Alt+Shift+N", "Ctrl+Shift+Space", or "Win+F9"
// into Win32 modifier bitflags and virtual-key code.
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
				// More than one primary key is invalid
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

// StartGlobalHotkey registers a Windows global hotkey and invokes onTrigger asynchronously on each press.
func StartGlobalHotkey(spec string, onTrigger func()) (*GlobalHotkey, error) {
	mods, vk, ok := ParseHotkeySpec(spec)
	if !ok {
		return nil, fmt.Errorf("无效的快捷键格式: %q", spec)
	}

	id := hkNextID.Add(1)
	if id <= 0 {
		id = 1
	}

	type hkInitResult struct {
		tid uint32
		err error
	}
	initCh := make(chan hkInitResult, 1)
	doneCh := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(doneCh)

		// Ensure this OS thread has a Win32 message queue before exposing threadID to Stop().
		var msg hkMsg
		_, _, _ = hkProcPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, uintptr(hkPMNoRemove))

		tid, _, _ := hkProcGetCurrentThreadId.Call()
		r, _, regErr := hkProcRegisterHotKey.Call(0, uintptr(id), uintptr(mods|hkModNoRepeat), uintptr(vk))
		if r == 0 {
			if regErr == nil || errors.Is(regErr, syscall.Errno(0)) {
				regErr = errors.New("RegisterHotKey 失败（可能已被其他程序占用）")
			}
			initCh <- hkInitResult{err: fmt.Errorf("注册全局快捷键 %s 失败: %w", spec, regErr)}
			return
		}
		defer hkProcUnregisterHotKey.Call(0, uintptr(id))

		initCh <- hkInitResult{tid: uint32(tid)}

		for {
			ret, _, _ := hkProcGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			if msg.Message == hkWMHotkey && msg.WParam == uintptr(id) {
				if onTrigger != nil {
					go onTrigger()
				}
			}
		}
	}()

	res := <-initCh
	if res.err != nil {
		<-doneCh
		return nil, res.err
	}

	return &GlobalHotkey{
		id:       id,
		threadID: res.tid,
		done:     doneCh,
	}, nil
}

// Stop unregisters the global hotkey and cleanly terminates its message-loop thread.
func (h *GlobalHotkey) Stop() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() {
		if h.threadID != 0 {
			_, _, _ = hkProcPostThreadMessageW.Call(uintptr(h.threadID), uintptr(hkWMQuit), 0, 0)
		}
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
		}
	})
}
