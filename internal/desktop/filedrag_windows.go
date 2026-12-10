//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"unsafe"
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	iidIShellFolder = winGUID{0x000214E6, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDataObject  = winGUID{0x0000010E, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

var (
	ole32Shell                     = syscall.NewLazyDLL("ole32.dll")
	procOleInitialize              = ole32Shell.NewProc("OleInitialize")
	procOleUninitialize            = ole32Shell.NewProc("OleUninitialize")
	procCoInitializeEx             = ole32Shell.NewProc("CoInitializeEx")
	procCoUninitialize             = ole32Shell.NewProc("CoUninitialize")
	procCoTaskMemFree              = ole32Shell.NewProc("CoTaskMemFree")
	procSHParseDisplayName         = shell32Open.NewProc("SHParseDisplayName")
	procSHBindToParent             = shell32Open.NewProc("SHBindToParent")
	procSHOpenFolderAndSelectItems = shell32Open.NewProc("SHOpenFolderAndSelectItems")
	procSHDoDragDrop               = shell32Open.NewProc("SHDoDragDrop")
	procGetAsyncKeyState           = user32Clip.NewProc("GetAsyncKeyState")
	procGetForegroundWindow        = user32Clip.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId   = user32Clip.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput          = user32Clip.NewProc("AttachThreadInput")
	procReleaseCapture             = user32Clip.NewProc("ReleaseCapture")
	procGetCursorPos               = user32Clip.NewProc("GetCursorPos")
	procWindowFromPoint            = user32Clip.NewProc("WindowFromPoint")
	procSendMessageTimeoutW        = user32Clip.NewProc("SendMessageTimeoutW")
	procGetCurrentThreadId         = kernel32Clip.NewProc("GetCurrentThreadId")
)

type winPoint struct {
	X int32
	Y int32
}

const (
	coinitApartmentThreaded = 0x2
	vkLButton               = 0x01
	wmCancelMode            = 0x001F
	smtoAbortIfHung         = 0x0002
	dropEffectNone          = 0
	dropEffectCopy          = 1
	dropEffectMove          = 2
	dropEffectLink          = 4
	dragDropSDrop           = 0x00040100
	dragDropSCancel         = 0x00040101
)

var nativeFileDragActive atomic.Bool

// IsNativeFileDragActive reports whether StarHelm is currently driving an outbound Windows OLE file drag.
func IsNativeFileDragActive() bool {
	return nativeFileDragActive.Load()
}

func comRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	if vtbl == 0 {
		return
	}
	releaseFn := *(*uintptr)(unsafe.Pointer(vtbl + 2*unsafe.Sizeof(uintptr(0))))
	if releaseFn != 0 {
		_, _, _ = syscall.SyscallN(releaseFn, obj)
	}
}

// buildShellFileDataObject builds a genuine Windows Shell IDataObject for the given local file
// (serving CF_HDROP, Shell IDList Array, FileNameW, and native Explorer drag ghost/thumbnail).
// Caller must invoke on an STA/OLE-initialized thread and call comRelease(pDataObj) when finished.
func buildShellFileDataObject(absPath string) (uintptr, error) {
	pathPtr, err := syscall.UTF16PtrFromString(absPath)
	if err != nil {
		return 0, err
	}
	var pidlFull uintptr
	hr, _, _ := procSHParseDisplayName.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		uintptr(unsafe.Pointer(&pidlFull)),
		0,
		0,
	)
	if int32(hr) < 0 || pidlFull == 0 {
		return 0, fmt.Errorf("SHParseDisplayName failed: 0x%08x", uint32(hr))
	}
	defer procCoTaskMemFree.Call(pidlFull)

	var pFolder uintptr
	var pidlChild uintptr
	hr, _, _ = procSHBindToParent.Call(
		pidlFull,
		uintptr(unsafe.Pointer(&iidIShellFolder)),
		uintptr(unsafe.Pointer(&pFolder)),
		uintptr(unsafe.Pointer(&pidlChild)),
	)
	if int32(hr) < 0 || pFolder == 0 || pidlChild == 0 {
		return 0, fmt.Errorf("SHBindToParent failed: 0x%08x", uint32(hr))
	}
	defer comRelease(pFolder)

	// IShellFolder::GetUIObjectOf is vtable index 10 (after IUnknown[0..2] + IShellFolder[3..9])
	vtbl := *(*uintptr)(unsafe.Pointer(pFolder))
	getUIObjectOf := *(*uintptr)(unsafe.Pointer(vtbl + 10*unsafe.Sizeof(uintptr(0))))
	var pDataObj uintptr
	hr, _, _ = syscall.SyscallN(
		getUIObjectOf,
		pFolder,
		0,
		1,
		uintptr(unsafe.Pointer(&pidlChild)),
		uintptr(unsafe.Pointer(&iidIDataObject)),
		0,
		uintptr(unsafe.Pointer(&pDataObj)),
	)
	if int32(hr) < 0 || pDataObj == 0 {
		return 0, fmt.Errorf("IShellFolder::GetUIObjectOf failed: 0x%08x", uint32(hr))
	}
	return pDataObj, nil
}

// StartNativeFileDrag initiates a native Windows OLE file drag-and-drop operation (CF_HDROP)
// so the user can drag a local file directly out of StarHelm into DingTalk, WeChat, Explorer,
// Chrome, or any desktop application expecting an OS file drop.
func StartNativeFileDrag(filePath string) (string, error) {
	clean := strings.TrimSpace(filePath)
	if clean == "" {
		return "cancel", errors.New("文件路径为空")
	}
	absPath, err := filepath.Abs(filepath.Clean(clean))
	if err != nil {
		return "cancel", err
	}
	fi, err := os.Stat(absPath)
	if err != nil {
		return "cancel", errors.New("本地文件不存在: " + filepath.Base(absPath))
	}
	if fi.IsDir() {
		return "cancel", errors.New("仅支持拖拽单个本地文件")
	}
	// If the user already released the left mouse button before RPC arrived, cancel cleanly without hanging.
	ks, _, _ := procGetAsyncKeyState.Call(vkLButton)
	if (ks & 0x8000) == 0 {
		return "cancel", nil
	}
	if !nativeFileDragActive.CompareAndSwap(false, true) {
		return "cancel", nil
	}

	type dragRes struct {
		effect string
		err    error
	}
	resCh := make(chan dragRes, 1)
	go func() {
		defer nativeFileDragActive.Store(false)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hrOle, _, _ := procOleInitialize.Call(0)
		if int32(hrOle) < 0 {
			resCh <- dragRes{effect: "cancel", err: fmt.Errorf("OleInitialize failed: 0x%08x", uint32(hrOle))}
			return
		}
		defer procOleUninitialize.Call()

		pDataObj, dErr := buildShellFileDataObject(absPath)
		if dErr != nil {
			resCh <- dragRes{effect: "cancel", err: dErr}
			return
		}
		defer comRelease(pDataObj)

		// Attach to BOTH the foreground window's input queue AND the actual child HWND under the cursor
		// (WebView2's Chrome_WidgetWin_1 inside msedgewebview2.exe runs on its own thread/process).
		// Sending WM_CANCELMODE + ReleaseCapture cleanly drops WebView2's mouse/selection capture so
		// SHDoDragDrop tracks smoothly across StarHelm's own elements into DingTalk/Explorer/other apps.
		fgWnd, _, _ := procGetForegroundWindow.Call()
		curTid, _, _ := procGetCurrentThreadId.Call()
		var fgTid uintptr
		if fgWnd != 0 {
			fgTid, _, _ = procGetWindowThreadProcessId.Call(fgWnd, 0)
		}
		var cursorWnd uintptr
		var cursorTid uintptr
		if unsafe.Sizeof(uintptr(0)) == 8 {
			var pt winPoint
			if ok, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok != 0 {
				packedPt := uintptr(uint32(pt.X)) | (uintptr(uint32(pt.Y)) << 32)
				cursorWnd, _, _ = procWindowFromPoint.Call(packedPt)
				if cursorWnd != 0 {
					cursorTid, _, _ = procGetWindowThreadProcessId.Call(cursorWnd, 0)
				}
			}
		}
		if cursorWnd != 0 {
			var msgRes uintptr
			_, _, _ = procSendMessageTimeoutW.Call(cursorWnd, wmCancelMode, 0, 0, smtoAbortIfHung, 80, uintptr(unsafe.Pointer(&msgRes)))
		}
		if fgWnd != 0 && fgWnd != cursorWnd {
			var msgRes uintptr
			_, _, _ = procSendMessageTimeoutW.Call(fgWnd, wmCancelMode, 0, 0, smtoAbortIfHung, 80, uintptr(unsafe.Pointer(&msgRes)))
		}
		attachedFg := false
		if fgTid != 0 && curTid != 0 && fgTid != curTid {
			r, _, _ := procAttachThreadInput.Call(curTid, fgTid, 1)
			attachedFg = r != 0
		}
		if attachedFg {
			defer procAttachThreadInput.Call(curTid, fgTid, 0)
		}
		attachedCur := false
		if cursorTid != 0 && curTid != 0 && cursorTid != curTid && cursorTid != fgTid {
			r, _, _ := procAttachThreadInput.Call(curTid, cursorTid, 1)
			attachedCur = r != 0
		}
		if attachedCur {
			defer procAttachThreadInput.Call(curTid, cursorTid, 0)
		}
		procReleaseCapture.Call()

		// Re-check mouse button right before entering modal OLE drag loop
		ks2, _, _ := procGetAsyncKeyState.Call(vkLButton)
		if (ks2 & 0x8000) == 0 {
			resCh <- dragRes{effect: "cancel"}
			return
		}

		var dwEffect uint32
		hrDrag, _, _ := procSHDoDragDrop.Call(
			0,
			pDataObj,
			0,
			dropEffectCopy|dropEffectLink,
			uintptr(unsafe.Pointer(&dwEffect)),
		)
		switch uint32(hrDrag) {
		case dragDropSDrop:
			switch {
			case dwEffect&dropEffectCopy != 0:
				resCh <- dragRes{effect: "copy"}
			case dwEffect&dropEffectMove != 0:
				resCh <- dragRes{effect: "move"}
			case dwEffect&dropEffectLink != 0:
				resCh <- dragRes{effect: "link"}
			default:
				resCh <- dragRes{effect: "copy"}
			}
		case dragDropSCancel:
			resCh <- dragRes{effect: "cancel"}
		default:
			if int32(hrDrag) < 0 {
				resCh <- dragRes{effect: "cancel", err: fmt.Errorf("SHDoDragDrop failed: 0x%08x", uint32(hrDrag))}
			} else {
				resCh <- dragRes{effect: "cancel"}
			}
		}
	}()
	r := <-resCh
	return r.effect, r.err
}
