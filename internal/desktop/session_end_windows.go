//go:build windows

package desktop

import (
	"sync"
	"syscall"
)

const (
	wmNCDestroy       = 0x0082
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016

	sessionEndSubclassID uintptr = 0x53484553 // "SHES" (StarHelm EndSession)
)

var (
	comctl32SessionEnd       = syscall.NewLazyDLL("comctl32.dll")
	procSetWindowSubclass    = comctl32SessionEnd.NewProc("SetWindowSubclass")
	procRemoveWindowSubclass = comctl32SessionEnd.NewProc("RemoveWindowSubclass")
	procDefSubclassProc      = comctl32SessionEnd.NewProc("DefSubclassProc")

	sessionEndOnce sync.Once
	sessionEndCB   uintptr
	sessionEndMu   sync.Mutex
	sessionEndMap  = map[uintptr]func(){}
)

func initSessionEndCallback() {
	sessionEndOnce.Do(func() {
		sessionEndCB = syscall.NewCallback(func(hwnd, msg, wParam, lParam, idSubclass, refData uintptr) uintptr {
			switch msg {
			case wmQueryEndSession:
				// Always allow Windows shutdown/reboot/logoff cleanly without blocking OS exit.
				return 1
			case wmEndSession:
				if wParam != 0 {
					fn := unregisterSessionEndHandler(hwnd)
					_, _, _ = procRemoveWindowSubclass.Call(hwnd, sessionEndCB, idSubclass)
					if fn != nil {
						fn()
					}
					return 0
				}
			case wmNCDestroy:
				unregisterSessionEndHandler(hwnd)
				_, _, _ = procRemoveWindowSubclass.Call(hwnd, sessionEndCB, idSubclass)
			}
			ret, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
			return ret
		})
	})
}

func unregisterSessionEndHandler(hwnd uintptr) func() {
	sessionEndMu.Lock()
	fn := sessionEndMap[hwnd]
	delete(sessionEndMap, hwnd)
	sessionEndMu.Unlock()
	return fn
}

// installSessionEndHook subclasses the top-level main HWND so Windows WM_QUERYENDSESSION
// returns 1 (allow shutdown) and WM_ENDSESSION (wParam != 0) synchronously runs onEndSession
// (bypassing CloseToTray so PrepareQuit + FlushPendingOps execute before process termination).
func installSessionEndHook(hwnd uintptr, onEndSession func()) func() {
	if hwnd == 0 || onEndSession == nil {
		return func() {}
	}
	if procSetWindowSubclass.Find() != nil || procDefSubclassProc.Find() != nil || procRemoveWindowSubclass.Find() != nil {
		return func() {}
	}
	initSessionEndCallback()
	sessionEndMu.Lock()
	sessionEndMap[hwnd] = onEndSession
	sessionEndMu.Unlock()
	ok, _, _ := procSetWindowSubclass.Call(hwnd, sessionEndCB, sessionEndSubclassID, 0)
	if ok == 0 {
		unregisterSessionEndHandler(hwnd)
		return func() {}
	}
	var removeOnce sync.Once
	return func() {
		removeOnce.Do(func() {
			unregisterSessionEndHandler(hwnd)
			_, _, _ = procRemoveWindowSubclass.Call(hwnd, sessionEndCB, sessionEndSubclassID)
		})
	}
}
