//go:build windows

package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

type winFormatEtc struct {
	cfFormat uint16
	_        uint16
	_        uint32
	ptd      uintptr
	dwAspect uint32
	lindex   int32
	tymed    uint32
	_        uint32
}

func TestBuildShellFileDataObjectSupportsCFHDROP(t *testing.T) {
	dir := t.TempDir()
	// Include Chinese characters & spaces to verify UTF-16 Shell parsing works cleanly
	sample := filepath.Join(dir, "oona-v1.2.0 服务端接口-APP对接文档.md")
	if err := os.WriteFile(sample, []byte("# test\n"), 0o644); err != nil {
		t.Fatalf("write sample file: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hrOle, _, _ := procOleInitialize.Call(0)
		if int32(hrOle) < 0 {
			errCh <- syscall.Errno(hrOle)
			return
		}
		defer procOleUninitialize.Call()

		pDataObj, err := buildShellFileDataObject(sample)
		if err != nil {
			errCh <- err
			return
		}
		defer comRelease(pDataObj)

		// IDataObject::QueryGetData is vtable index 5; CF_HDROP = 15, DVASPECT_CONTENT = 1, TYMED_HGLOBAL = 1
		vtbl := *(*uintptr)(unsafe.Pointer(pDataObj))
		queryGetData := *(*uintptr)(unsafe.Pointer(vtbl + 5*unsafe.Sizeof(uintptr(0))))
		fetc := winFormatEtc{
			cfFormat: 15, // CF_HDROP
			dwAspect: 1,  // DVASPECT_CONTENT
			lindex:   -1,
			tymed:    1,  // TYMED_HGLOBAL
		}
		hr, _, _ := syscall.SyscallN(queryGetData, pDataObj, uintptr(unsafe.Pointer(&fetc)))
		if int32(hr) != 0 {
			errCh <- syscall.Errno(hr)
			return
		}
		errCh <- nil
	}()
	if err := <-errCh; err != nil {
		t.Fatalf("expected Shell IDataObject to serve CF_HDROP for Chinese-named file, got error: %v", err)
	}
}
