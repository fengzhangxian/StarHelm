//go:build windows

package desktop

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"
	"golang.org/x/sys/windows/registry"

	"starhelm/internal/domain"
)

var clipboardMu sync.Mutex

var (
	user32Clip          = syscall.NewLazyDLL("user32.dll")
	kernel32Clip        = syscall.NewLazyDLL("kernel32.dll")
	procOpenClipboard   = user32Clip.NewProc("OpenClipboard")
	procCloseClipboard  = user32Clip.NewProc("CloseClipboard")
	procEmptyClipboard             = user32Clip.NewProc("EmptyClipboard")
	procSetClipboard               = user32Clip.NewProc("SetClipboardData")
	procGetClipboardData           = user32Clip.NewProc("GetClipboardData")
	procIsClipboardFormatAvailable  = user32Clip.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFormatW    = user32Clip.NewProc("RegisterClipboardFormatW")
	procGlobalAlloc                 = kernel32Clip.NewProc("GlobalAlloc")
	procGlobalLock                 = kernel32Clip.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32Clip.NewProc("GlobalUnlock")
	procGlobalFree                 = kernel32Clip.NewProc("GlobalFree")
	procGlobalSize                 = kernel32Clip.NewProc("GlobalSize")
	procRtlMoveMemory              = kernel32Clip.NewProc("RtlMoveMemory")
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// CopyImageToClipboard decodes any supported raster image (PNG/JPEG/GIF/WebP/BMP) and writes both
// Windows CF_DIB (for universal paste into WeChat/DingTalk/browsers/apps) and PNG (for alpha fidelity)
// directly into the Windows system clipboard with zero subprocesses.
func CopyImageToClipboard(rawBytes []byte) error {
	if len(rawBytes) == 0 {
		return errors.New("图片内容为空")
	}
	img, _, err := image.Decode(bytes.NewReader(rawBytes))
	if err != nil {
		return fmt.Errorf("无法解析图片格式: %w", err)
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return errors.New("图片尺寸无效")
	}
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), img, bounds.Min, draw.Src)

	// Build 40-byte BITMAPINFOHEADER + bottom-up 32bpp BGRA pixel buffer for CF_DIB.
	const hdrSize = 40
	pixSize := w * h * 4
	dib := make([]byte, hdrSize+pixSize)
	binary.LittleEndian.PutUint32(dib[0:4], hdrSize)
	binary.LittleEndian.PutUint32(dib[4:8], uint32(w))
	binary.LittleEndian.PutUint32(dib[8:12], uint32(h)) // positive height = bottom-up DIB
	binary.LittleEndian.PutUint16(dib[12:14], 1)       // planes
	binary.LittleEndian.PutUint16(dib[14:16], 32)      // bitCount (BGRA)
	binary.LittleEndian.PutUint32(dib[16:20], 0)       // BI_RGB
	binary.LittleEndian.PutUint32(dib[20:24], uint32(pixSize))
	for y := 0; y < h; y++ {
		srcRow := y * rgba.Stride
		dstRow := hdrSize + (h-1-y)*w*4
		for x := 0; x < w; x++ {
			sp := srcRow + x*4
			dp := dstRow + x*4
			dib[dp+0] = rgba.Pix[sp+2] // B
			dib[dp+1] = rgba.Pix[sp+1] // G
			dib[dp+2] = rgba.Pix[sp+0] // R
			dib[dp+3] = rgba.Pix[sp+3] // A
		}
	}

	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, rgba)
	pngBytes := pngBuf.Bytes()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	clipboardMu.Lock()
	defer clipboardMu.Unlock()

	var r uintptr
	var openErr error
	for attempt := 0; attempt < 5; attempt++ {
		r, _, openErr = procOpenClipboard.Call(0)
		if r != 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if r == 0 {
		return errors.New("无法打开系统剪贴板: " + openErr.Error())
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()

	writeFormat := func(formatID uintptr, data []byte) error {
		if len(data) == 0 {
			return nil
		}
		hMem, _, allocErr := procGlobalAlloc.Call(gmemMoveable, uintptr(len(data)))
		if hMem == 0 {
			return errors.New("剪贴板内存分配失败: " + allocErr.Error())
		}
		ptr, _, lockErr := procGlobalLock.Call(hMem)
		if ptr == 0 {
			procGlobalFree.Call(hMem)
			return errors.New("剪贴板内存锁定失败: " + lockErr.Error())
		}
		procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
		procGlobalUnlock.Call(hMem)
		res, _, setErr := procSetClipboard.Call(formatID, hMem)
		if res == 0 {
			procGlobalFree.Call(hMem)
			return errors.New("写入系统剪贴板失败: " + setErr.Error())
		}
		return nil
	}

	if err := writeFormat(cfDIB, dib); err != nil {
		return err
	}
	if len(pngBytes) > 0 {
		if pngFmtName, err := syscall.UTF16PtrFromString("PNG"); err == nil {
			if pngFmtID, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(pngFmtName))); pngFmtID != 0 {
				_ = writeFormat(pngFmtID, pngBytes)
			}
		}
	}
	return nil
}

// CopyTextToClipboard writes UTF-16 text directly into the Windows system clipboard without spawning any subprocess.
func CopyTextToClipboard(text string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	clipboardMu.Lock()
	defer clipboardMu.Unlock()

	encoded := utf16.Encode([]rune(text))
	encoded = append(encoded, 0)
	byteLen := uintptr(len(encoded) * 2)

	var r uintptr
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		r, _, err = procOpenClipboard.Call(0)
		if r != 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if r == 0 {
		return errors.New("无法打开系统剪贴板: " + err.Error())
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return errors.New("剪贴板内存分配失败: " + err.Error())
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("剪贴板内存锁定失败: " + err.Error())
	}
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&encoded[0])), byteLen)
	procGlobalUnlock.Call(hMem)

	res, _, err := procSetClipboard.Call(cfUnicodeText, hMem)
	if res == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("写入系统剪贴板失败: " + err.Error())
	}
	return nil
}

// ReadClipboardText reads UTF-16 plain text directly from the Windows system clipboard.
func ReadClipboardText() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	clipboardMu.Lock()
	defer clipboardMu.Unlock()

	avail, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText)
	if avail == 0 {
		return "", nil
	}

	var r uintptr
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		r, _, err = procOpenClipboard.Call(0)
		if r != 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if r == 0 {
		return "", errors.New("无法打开系统剪贴板: " + err.Error())
	}
	defer procCloseClipboard.Call()

	hMem, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if hMem == 0 {
		return "", nil
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return "", nil
	}
	defer procGlobalUnlock.Call(hMem)

	sizeBytes, _, _ := procGlobalSize.Call(hMem)
	maxUnits := int(sizeBytes / 2)
	if maxUnits <= 0 {
		return "", nil
	}
	const clipMaxUnits = 2 * 1024 * 1024
	if maxUnits > clipMaxUnits {
		maxUnits = clipMaxUnits
	}
	buf := make([]uint16, maxUnits)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, uintptr(maxUnits*2))
	for i, v := range buf {
		if v == 0 {
			buf = buf[:i]
			break
		}
	}
	return string(utf16.Decode(buf)), nil
}

var (
	shell32Open                  = syscall.NewLazyDLL("shell32.dll")
	advapi32IL                   = syscall.NewLazyDLL("advapi32.dll")
	procShellExecuteW            = shell32Open.NewProc("ShellExecuteW")
	procShellExecuteExW          = shell32Open.NewProc("ShellExecuteExW")
	procAllowSetForegroundWindow = user32Clip.NewProc("AllowSetForegroundWindow")
	procFindWindowW              = user32Clip.NewProc("FindWindowW")
	procGetCurrentProcess        = kernel32Clip.NewProc("GetCurrentProcess")
	procOpenProcess              = kernel32Clip.NewProc("OpenProcess")
	procCloseHandleIL            = kernel32Clip.NewProc("CloseHandle")
	procCreateToolhelp32Snapshot = kernel32Clip.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = kernel32Clip.NewProc("Process32FirstW")
	procProcess32NextW           = kernel32Clip.NewProc("Process32NextW")
	procOpenProcessToken         = advapi32IL.NewProc("OpenProcessToken")
	procGetTokenInformation      = advapi32IL.NewProc("GetTokenInformation")
	procGetSidSubAuthorityCount  = advapi32IL.NewProc("GetSidSubAuthorityCount")
	procGetSidSubAuthority       = advapi32IL.NewProc("GetSidSubAuthority")
)

const (
	ilLow    uint32 = 0x1000
	ilMedium uint32 = 0x2000
	ilHigh   uint32 = 0x3000
)

var relaunchDidNotElevate atomic.Bool

const privilegeNoticeCacheTTL = 30 * time.Second

type privilegeNoticeCacheEntry struct {
	checkedAt time.Time
	notice    *domain.DesktopPrivilegeNotice
}

var privilegeNoticeCache atomic.Pointer[privilegeNoticeCacheEntry]

func clonePrivilegeNotice(n *domain.DesktopPrivilegeNotice) *domain.DesktopPrivilegeNotice {
	if n == nil {
		return nil
	}
	cp := *n
	return &cp
}

func invalidatePrivilegeNoticeCache() {
	privilegeNoticeCache.Store(nil)
}

// MarkRelaunchDidNotElevate records that a `--wait-relaunch` restart did not change integrity level
// (e.g. UAC EnableLUA=0), so UI switches from a relaunch loop to one-click Quit-and-Reopen guidance.
func MarkRelaunchDidNotElevate() {
	relaunchDidNotElevate.Store(true)
	invalidatePrivilegeNoticeCache()
}

func isWindowsUACEnabled() bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`, registry.QUERY_VALUE)
	if err != nil {
		return true
	}
	defer k.Close()
	val, _, err := k.GetIntegerValue("EnableLUA")
	if err != nil {
		return true
	}
	return val != 0
}

type processEntry32W struct {
	Size              uint32
	Usage             uint32
	ProcessID         uint32
	DefaultHeapID     uintptr
	ModuleID          uint32
	Threads           uint32
	ParentProcessID   uint32
	PriClassBase      int32
	Flags             uint32
	ExeFile           [260]uint16
}

type shellExecuteInfoW struct {
	cbSize         uint32
	fMask          uint32
	hwnd           uintptr
	lpVerb         *uint16
	lpFile         *uint16
	lpParameters   *uint16
	lpDirectory    *uint16
	nShow          int32
	hInstApp       uintptr
	lpIDList       uintptr
	lpClass        *uint16
	hkeyClass      uintptr
	dwHotKey       uint32
	hIconOrMonitor uintptr
	hProcess       uintptr
}

const coinitDisableOle1DDE = 0x4

func shellExecuteSTA(verb, target string) (uintptr, error) {
	type execRes struct {
		r   uintptr
		err error
	}
	ch := make(chan execRes, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hrInit, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOle1DDE)
		// S_OK (0) and S_FALSE (1) both require a matching CoUninitialize on this thread.
		if hrInit == 0 || hrInit == 1 {
			defer procCoUninitialize.Call()
		}
		verbPtr, err := syscall.UTF16PtrFromString(verb)
		if err != nil {
			ch <- execRes{err: err}
			return
		}
		targetPtr, err := syscall.UTF16PtrFromString(target)
		if err != nil {
			ch <- execRes{err: err}
			return
		}
		r, _, callErr := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verbPtr)), uintptr(unsafe.Pointer(targetPtr)), 0, 0, 1)
		ch <- execRes{r: r, err: callErr}
	}()
	out := <-ch
	return out.r, out.err
}

// OpenLocalFile opens any existing local file (PDF, Office doc, archive, image, log, etc.) using Windows' registered default application.
func OpenLocalFile(filePath string) error {
	p := strings.TrimSpace(filePath)
	if p == "" {
		return errors.New("文件路径为空")
	}
	r, err := shellExecuteSTA("open", p)
	if r <= 32 {
		return errors.New("无法用本地默认工具打开文件: " + err.Error())
	}
	return nil
}

// OpenTextScriptSafe opens text source scripts (such as .js/.mjs/.cjs) safely with the Windows "edit" verb
// (never executing via WSH "open"), falling back to revealing the file in Windows Explorer.
func OpenTextScriptSafe(filePath string) error {
	p := strings.TrimSpace(filePath)
	if p == "" {
		return errors.New("文件路径为空")
	}
	r, _ := shellExecuteSTA("edit", p)
	if r > 32 {
		return nil
	}
	return RevealInExplorer(p)
}

// OpenDingTalk opens the local DingTalk desktop client via its registered URI scheme.
func OpenDingTalk() error {
	r, err := shellExecuteSTA("open", "dingtalk://dingtalkclient/action/open_im")
	if r <= 32 {
		return errors.New("无法拉起本地钉钉客户端: " + err.Error())
	}
	return nil
}

// buildExplorerCmdLine safely constructs a Windows explorer.exe command line for OpenInExplorer
// and RevealInExplorer, rejecting control/quote characters and preventing trailing-backslash
// quote-escape corruption on drive roots (e.g. `D:\`).
func buildExplorerCmdLine(selectTarget bool, path string) (string, error) {
	if strings.ContainsAny(path, "\r\n\"\x00") {
		return "", errors.New("路径包含非法控制或引号字符")
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", errors.New("路径为空")
	}
	clean := filepath.Clean(trimmed)
	if clean == "" {
		return "", errors.New("路径为空")
	}

	isDriveRoot := len(clean) == 3 &&
		((clean[0] >= 'a' && clean[0] <= 'z') || (clean[0] >= 'A' && clean[0] <= 'Z')) &&
		clean[1] == ':' && clean[2] == '\\'

	var arg string
	switch {
	case isDriveRoot:
		// Drive roots like `D:\` contain no spaces or commas; keeping them unquoted avoids
		// Windows CommandLineToArgvW treating `\"` as an escaped quote while preserving
		// exact root semantics for both `explorer.exe D:\` and `explorer.exe /select,D:\`.
		arg = clean
	case strings.HasSuffix(clean, `\`):
		// Any other path ending in `\` (e.g. `\` or `\\?\D:\`) appends `.` inside quotes
		// so the closing quote is never escaped by a trailing backslash.
		arg = `"` + clean + `."`
	default:
		arg = `"` + clean + `"`
	}

	if selectTarget {
		return `explorer.exe /select,` + arg, nil
	}
	return `explorer.exe ` + arg, nil
}

// OpenInExplorer opens a local directory in Windows Explorer and brings it to the foreground.
func OpenInExplorer(dir string) error {
	cmdLine, err := buildExplorerCmdLine(false, dir)
	if err != nil {
		return err
	}
	clean := filepath.Clean(strings.TrimSpace(dir))
	r, _ := shellExecuteSTA("explore", clean)
	if r > 32 {
		return nil
	}
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: cmdLine}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// RevealInExplorer opens Windows Explorer with the specified local file or directory highlighted.
// Primary path uses native Shell API `SHOpenFolderAndSelectItems` (immune to path-quoting / HideWindow bugs);
// fallback spawns `explorer.exe /select,"<path>"` visibly without HideWindow or CREATE_NO_WINDOW.
func RevealInExplorer(targetPath string) error {
	if strings.ContainsAny(targetPath, "\r\n\"\x00") {
		return errors.New("路径包含非法控制或引号字符")
	}
	p := strings.TrimSpace(targetPath)
	if p == "" {
		return errors.New("文件路径为空")
	}
	clean, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		clean = filepath.Clean(p)
	}
	if _, err := os.Stat(clean); err != nil {
		return errors.New("本地文件或目录不存在: " + clean)
	}
	if err := revealViaShellSelect(clean); err == nil {
		return nil
	}
	cmdLine, err := buildExplorerCmdLine(true, clean)
	if err != nil {
		return err
	}
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: cmdLine}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func revealViaShellSelect(absPath string) error {
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hrInit, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded)
		if int32(hrInit) >= 0 {
			defer procCoUninitialize.Call()
		}
		pathPtr, err := syscall.UTF16PtrFromString(absPath)
		if err != nil {
			errCh <- err
			return
		}
		var pidl uintptr
		hr, _, _ := procSHParseDisplayName.Call(
			uintptr(unsafe.Pointer(pathPtr)),
			0,
			uintptr(unsafe.Pointer(&pidl)),
			0,
			0,
		)
		if int32(hr) < 0 || pidl == 0 {
			errCh <- fmt.Errorf("SHParseDisplayName failed: 0x%08x", uint32(hr))
			return
		}
		defer procCoTaskMemFree.Call(pidl)

		hrSel, _, _ := procSHOpenFolderAndSelectItems.Call(pidl, 0, 0, 0)
		if int32(hrSel) < 0 {
			errCh <- fmt.Errorf("SHOpenFolderAndSelectItems failed: 0x%08x", uint32(hrSel))
			return
		}
		errCh <- nil
	}()
	return <-errCh
}

// OpenExternalURL opens a validated http/https source link in the system default browser (§4.2).
// Handles all 4 Windows integrity-level combinations:
//  1. StarHelm < running browser/desktop (UIPI blocks WM_COPYDATA): returns a clear actionable error instead of fake success.
//  2. StarHelm > desktop (e.g. elevated StarHelm on normal desktop): prefers explorer.exe handoff to medium-integrity shell first.
//  3. Same integrity (normal or both elevated): resolves UserChoice default browser exe directly -> ShellExecuteExW(SEE_MASK_NOASYNC) -> fallback browsers -> explorer.exe.
func OpenExternalURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" {
		return errors.New("仅允许打开 http/https 来源链接")
	}
	target := u.String()
	const asfwAny = ^uintptr(0)
	_, _, _ = procAllowSetForegroundWindow.Call(asfwAny)

	defExe := resolveDefaultBrowserWindows(u.Scheme)
	selfIL, hasSelf := getCurrentProcessIntegrityLevel()
	desktopIL, hasDesktop := getDesktopTrayIntegrityLevel(selfIL)

	if hasSelf && selfIL < ilHigh {
		fixHint := "请点击顶部「权限不一致 · 一键重启修复」，或复制链接手动打开"
		if !isWindowsUACEnabled() || relaunchDidNotElevate.Load() {
			fixHint = "请点击顶部「权限不一致 · 退出并从桌面重开」，退出后双击桌面「星舵 StarHelm」图标重开，或复制链接手动打开"
		}
		if defExe != "" && isRunningExeHigherIntegrity(defExe, selfIL) {
			return fmt.Errorf("检测到默认浏览器（%s）以管理员权限运行，而星舵当前为普通权限，Windows 权限隔离拦截了自动打开网页。%s", filepath.Base(defExe), fixHint)
		}
		if hasDesktop && desktopIL >= ilHigh {
			return fmt.Errorf("检测到当前桌面为管理员权限而星舵为普通权限，Windows 权限隔离拦截了系统托盘与打开浏览器。%s", fixHint)
		}
	}

	var errs []string
	// Reverse case: StarHelm is elevated (HIGH) while desktop shell is normal (MEDIUM) -> hand off via explorer.exe first
	// so the URL opens smoothly inside the user's normal-integrity browser without profile lock clashes.
	if hasSelf && hasDesktop && selfIL >= ilHigh && desktopIL < ilHigh {
		cmd := exec.Command("explorer.exe", target)
		if err := cmd.Start(); err == nil {
			go func() { _ = cmd.Wait() }()
			return nil
		} else {
			errs = append(errs, "explorer(de-elev): "+err.Error())
		}
	}

	if defExe != "" {
		if err := startBrowserProcess(defExe, target); err == nil {
			return nil
		} else {
			errs = append(errs, fmt.Sprintf("default(%s): %v", filepath.Base(defExe), err))
		}
	}
	if err := openURLViaShellExecuteEx(target); err == nil {
		return nil
	} else {
		errs = append(errs, err.Error())
	}
	if browserExe := findInstalledBrowserWindows(); browserExe != "" {
		if err := startBrowserProcess(browserExe, target); err == nil {
			return nil
		} else {
			errs = append(errs, fmt.Sprintf("fallback(%s): %v", filepath.Base(browserExe), err))
		}
	}
	cmd := exec.Command("explorer.exe", target)
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
		return nil
	} else {
		errs = append(errs, "explorer: "+err.Error())
	}
	return fmt.Errorf("无法自动拉起系统浏览器（%s），请复制授权链接手动在浏览器打开", strings.Join(errs, "; "))
}

// IsDesktopUIPIBlocked performs a fast (<0.2ms) check of whether StarHelm is running at a strictly
// lower Windows integrity level than explorer.exe (Shell_TrayWnd), avoiding a full OS process-table scan at cold boot.
func IsDesktopUIPIBlocked() bool {
	selfIL, ok := getCurrentProcessIntegrityLevel()
	if !ok || selfIL >= ilHigh {
		return false
	}
	desktopIL, hasDesk := getDesktopTrayIntegrityLevel(selfIL)
	return hasDesk && desktopIL >= ilHigh
}

// CheckDesktopPrivilegeNotice checks whether StarHelm is running at a strictly lower Windows integrity level
// than explorer.exe (Shell_TrayWnd) or the running default browser, which causes Windows UIPI to block
// both the system tray icon and browser link handoff.
func CheckDesktopPrivilegeNotice() *domain.DesktopPrivilegeNotice {
	if cached := privilegeNoticeCache.Load(); cached != nil && time.Since(cached.checkedAt) < privilegeNoticeCacheTTL {
		return clonePrivilegeNotice(cached.notice)
	}
	notice := computeDesktopPrivilegeNotice()
	privilegeNoticeCache.Store(&privilegeNoticeCacheEntry{
		checkedAt: time.Now(),
		notice:    clonePrivilegeNotice(notice),
	})
	return notice
}

func computeDesktopPrivilegeNotice() *domain.DesktopPrivilegeNotice {
	selfIL, ok := getCurrentProcessIntegrityLevel()
	if !ok || selfIL >= ilHigh {
		return nil
	}
	canAutoRelaunch := isWindowsUACEnabled() && !relaunchDidNotElevate.Load()
	if desktopIL, hasDesk := getDesktopTrayIntegrityLevel(selfIL); hasDesk && desktopIL >= ilHigh {
		detail := "当前桌面与浏览器以管理员权限运行，而星舵为普通权限（常见于从浏览器下载栏直接安装启动），导致 Windows 安全隔离拦截了系统托盘图标和自动打开浏览器。点击「一键重启对齐权限」即可永久恢复。"
		if !canAutoRelaunch {
			detail = "当前电脑关闭了 Windows UAC，软件内无法自动提升权限。请点击下方按钮彻底退出星舵，再双击桌面「星舵 StarHelm」图标（或开始菜单）重开，托盘图标和浏览器打开即可永久恢复。"
		}
		return &domain.DesktopPrivilegeNotice{
			Code:         "uipi_lower_than_desktop",
			Title:        "权限不一致",
			Detail:       detail,
			SelfLevel:    formatIntegrityLevel(selfIL),
			DesktopLevel: formatIntegrityLevel(desktopIL),
			CanRelaunch:  canAutoRelaunch,
		}
	}
	if defExe := resolveDefaultBrowserWindows("https"); defExe != "" && isRunningExeHigherIntegrity(defExe, selfIL) {
		name := filepath.Base(defExe)
		detail := fmt.Sprintf("检测到默认浏览器（%s）以管理员权限运行，而星舵为普通权限，Windows 安全隔离会拦截自动打开网页与扫码授权。点击「一键重启对齐权限」即可恢复。", name)
		if !canAutoRelaunch {
			detail = fmt.Sprintf("当前电脑关闭了 Windows UAC，且默认浏览器（%s）为管理员权限。请点击下方按钮彻底退出星舵，再双击桌面「星舵 StarHelm」图标（或开始菜单）重开即可恢复。", name)
		}
		return &domain.DesktopPrivilegeNotice{
			Code:         "uipi_lower_than_browser",
			Title:        "权限不一致",
			Detail:       detail,
			SelfLevel:    formatIntegrityLevel(selfIL),
			DesktopLevel: "medium",
			BrowserName:  name,
			CanRelaunch:  canAutoRelaunch,
		}
	}
	return nil
}

// RelaunchElevated launches a new instance of the current StarHelm executable via Windows' official
// ShellExecuteW("runas") verb so the user can align StarHelm's integrity level with an elevated desktop/browser.
func RelaunchElevated(extraArgs []string) error {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return errors.New("无法定位星舵程序路径")
	}
	workDir := filepath.Dir(exe)
	var quoted []string
	for _, a := range extraArgs {
		if strings.TrimSpace(a) == "" {
			continue
		}
		quoted = append(quoted, syscall.EscapeArg(a))
	}
	params := strings.Join(quoted, " ")

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hrInit, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|0x4)
		if int32(hrInit) >= 0 {
			defer procCoUninitialize.Call()
		}
		verbPtr, err := syscall.UTF16PtrFromString("runas")
		if err != nil {
			errCh <- err
			return
		}
		filePtr, err := syscall.UTF16PtrFromString(exe)
		if err != nil {
			errCh <- err
			return
		}
		var paramPtr *uint16
		if params != "" {
			paramPtr, err = syscall.UTF16PtrFromString(params)
			if err != nil {
				errCh <- err
				return
			}
		}
		dirPtr, _ := syscall.UTF16PtrFromString(workDir)
		const swShowNormal = 1
		r, _, callErr := procShellExecuteW.Call(
			0,
			uintptr(unsafe.Pointer(verbPtr)),
			uintptr(unsafe.Pointer(filePtr)),
			uintptr(unsafe.Pointer(paramPtr)),
			uintptr(unsafe.Pointer(dirPtr)),
			swShowNormal,
		)
		if r <= 32 {
			if r == 5 || errors.Is(callErr, syscall.Errno(1223)) {
				errCh <- errors.New("已取消权限对齐重启")
				return
			}
			errCh <- fmt.Errorf("重启星舵失败（code=%d）: %v", r, callErr)
			return
		}
		errCh <- nil
	}()
	return <-errCh
}

func formatIntegrityLevel(il uint32) string {
	switch {
	case il >= ilHigh:
		return "high"
	case il >= ilMedium:
		return "medium"
	default:
		return "low"
	}
}

func getCurrentProcessIntegrityLevel() (uint32, bool) {
	hp, _, _ := procGetCurrentProcess.Call()
	il, ok, _ := getIntegrityFromProcessHandle(hp)
	return il, ok
}

func getDesktopTrayIntegrityLevel(selfIL uint32) (uint32, bool) {
	clsPtr, err := syscall.UTF16PtrFromString("Shell_TrayWnd")
	if err != nil {
		return 0, false
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(clsPtr)), 0)
	if hwnd == 0 {
		return 0, false
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return 0, false
	}
	il, ok, denied := getProcessIntegrityLevelByPID(pid)
	if ok {
		return il, true
	}
	if denied && selfIL < ilHigh {
		// Opening explorer.exe with PROCESS_QUERY_LIMITED_INFORMATION failed with ACCESS_DENIED from a non-high process -> explorer.exe is higher integrity.
		return ilHigh, true
	}
	return 0, false
}

func isRunningExeHigherIntegrity(exePath string, selfIL uint32) bool {
	want := strings.ToLower(strings.TrimSpace(filepath.Base(exePath)))
	if want == "" {
		return false
	}
	const th32csSnapProcess = 0x00000002
	snap, _, _ := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == ^uintptr(0) {
		return false
	}
	defer procCloseHandleIL.Call(snap)

	var entry processEntry32W
	entry.Size = uint32(unsafe.Sizeof(entry))
	r, _, _ := procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	for r != 0 {
		name := strings.ToLower(syscall.UTF16ToString(entry.ExeFile[:]))
		if name == want && entry.ProcessID != 0 {
			il, ok, denied := getProcessIntegrityLevelByPID(entry.ProcessID)
			if (ok && il > selfIL) || (denied && selfIL < ilHigh) {
				return true
			}
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		r, _, _ = procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	}
	return false
}

func getProcessIntegrityLevelByPID(pid uint32) (uint32, bool, bool) {
	const processQueryLimitedInformation = 0x1000
	hp, _, err := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if hp == 0 {
		return 0, false, errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer procCloseHandleIL.Call(hp)
	return getIntegrityFromProcessHandle(hp)
}

func getIntegrityFromProcessHandle(hp uintptr) (uint32, bool, bool) {
	const (
		tokenQuery          = 0x0008
		tokenIntegrityLevel = 25
	)
	var ht uintptr
	ok, _, err := procOpenProcessToken.Call(hp, tokenQuery, uintptr(unsafe.Pointer(&ht)))
	if ok == 0 || ht == 0 {
		return 0, false, errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer procCloseHandleIL.Call(ht)

	var need uint32
	_, _, _ = procGetTokenInformation.Call(ht, tokenIntegrityLevel, 0, 0, uintptr(unsafe.Pointer(&need)))
	if need == 0 || need > 4096 {
		return 0, false, false
	}
	buf := make([]byte, need)
	defer runtime.KeepAlive(buf)
	ok2, _, err2 := procGetTokenInformation.Call(ht, tokenIntegrityLevel, uintptr(unsafe.Pointer(&buf[0])), uintptr(need), uintptr(unsafe.Pointer(&need)))
	if ok2 == 0 {
		return 0, false, errors.Is(err2, syscall.ERROR_ACCESS_DENIED)
	}
	// TOKEN_MANDATORY_LABEL starts with SID_AND_ATTRIBUTES { PSID Sid; DWORD Attributes; }
	sid := *(*uintptr)(unsafe.Pointer(&buf[0]))
	if sid == 0 {
		return 0, false, false
	}
	cntPtr, _, _ := procGetSidSubAuthorityCount.Call(sid)
	if cntPtr == 0 {
		return 0, false, false
	}
	cnt := *(*byte)(unsafe.Pointer(cntPtr))
	if cnt == 0 {
		return 0, false, false
	}
	subPtr, _, _ := procGetSidSubAuthority.Call(sid, uintptr(cnt-1))
	if subPtr == 0 {
		return 0, false, false
	}
	rid := *(*uint32)(unsafe.Pointer(subPtr))
	runtime.KeepAlive(buf)
	return rid, true, false
}

func startBrowserProcess(exePath, targetURL string) error {
	cmd := exec.Command(exePath, targetURL)
	if err := cmd.Start(); err != nil {
		return err
	}
	// Release child handle asynchronously; existing Chromium instances exit 0 quickly after IPC handoff.
	go func() { _ = cmd.Wait() }()
	return nil
}

func resolveDefaultBrowserWindows(scheme string) string {
	if scheme != "http" && scheme != "https" {
		scheme = "https"
	}
	progID := readUserChoiceProgID(scheme)
	if progID == "" && scheme == "http" {
		progID = readUserChoiceProgID("https")
	}
	if progID != "" {
		for _, root := range []struct {
			key  registry.Key
			path string
		}{
			{registry.CURRENT_USER, `Software\Classes\` + progID + `\shell\open\command`},
			{registry.LOCAL_MACHINE, `Software\Classes\` + progID + `\shell\open\command`},
			{registry.CLASSES_ROOT, progID + `\shell\open\command`},
		} {
			if rawCmd := readRegDefaultString(root.key, root.path); rawCmd != "" {
				if exe := parseBrowserExeFromCommand(rawCmd); exe != "" {
					return exe
				}
			}
		}
	}
	if rawCmd := readRegDefaultString(registry.CLASSES_ROOT, scheme+`\shell\open\command`); rawCmd != "" {
		if exe := parseBrowserExeFromCommand(rawCmd); exe != "" {
			return exe
		}
	}
	return ""
}

func readUserChoiceProgID(scheme string) string {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\Shell\Associations\UrlAssociations\`+scheme+`\UserChoice`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	val, _, err := k.GetStringValue("ProgId")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(val)
}

func readRegDefaultString(root registry.Key, subkey string) string {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	val, _, err := k.GetStringValue("")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(val)
}

func parseBrowserExeFromCommand(rawCmd string) string {
	s := strings.TrimSpace(rawCmd)
	if s == "" {
		return ""
	}
	var exe string
	if strings.HasPrefix(s, `"`) {
		if end := strings.Index(s[1:], `"`); end > 0 {
			exe = s[1 : 1+end]
		}
	} else {
		low := strings.ToLower(s)
		if idx := strings.Index(low, ".exe"); idx > 0 {
			exe = s[:idx+4]
		} else if fields := strings.Fields(s); len(fields) > 0 {
			exe = fields[0]
		}
	}
	exe = strings.TrimSpace(expandWindowsEnvVars(exe))
	if exe == "" {
		return ""
	}
	base := strings.ToLower(filepath.Base(exe))
	switch base {
	case "rundll32.exe", "cmd.exe", "powershell.exe", "pwsh.exe", "openwith.exe", "explorer.exe", "iexplore.exe":
		return ""
	}
	if fi, err := os.Stat(exe); err == nil && !fi.IsDir() {
		return exe
	}
	return ""
}

func expandWindowsEnvVars(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '%' {
			if j := strings.IndexByte(s[i+1:], '%'); j > 0 {
				name := s[i+1 : i+1+j]
				if val := os.Getenv(name); val != "" {
					b.WriteString(val)
					i += j + 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func openURLViaShellExecuteEx(target string) error {
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// COINIT_APARTMENTTHREADED (0x2) | COINIT_DISABLE_OLE1DDE (0x4) + SEE_MASK_NOASYNC (0x100)
		// ensures ShellExecuteExW finishes COM/DelegateExecute activation BEFORE CoUninitialize runs.
		hrInit, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|0x4)
		if int32(hrInit) >= 0 {
			defer procCoUninitialize.Call()
		}
		verbPtr, err := syscall.UTF16PtrFromString("open")
		if err != nil {
			errCh <- err
			return
		}
		targetPtr, err := syscall.UTF16PtrFromString(target)
		if err != nil {
			errCh <- err
			return
		}
		const (
			seeMaskNoAsync  = 0x00000100
			seeMaskFlagNoUI = 0x00000400
			swShowNormal    = 1
		)
		sei := shellExecuteInfoW{
			cbSize: uint32(unsafe.Sizeof(shellExecuteInfoW{})),
			fMask:  seeMaskNoAsync | seeMaskFlagNoUI,
			lpVerb: verbPtr,
			lpFile: targetPtr,
			nShow:  swShowNormal,
		}
		ok, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
		if ok == 0 {
			errCh <- fmt.Errorf("ShellExecuteExW hInst=%d err=%v", sei.hInstApp, callErr)
			return
		}
		errCh <- nil
	}()
	return <-errCh
}

func findInstalledBrowserWindows() string {
	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	localApp := os.Getenv("LOCALAPPDATA")
	candidates := []string{}
	add := func(base, rel string) {
		if strings.TrimSpace(base) != "" {
			candidates = append(candidates, filepath.Join(base, rel))
		}
	}
	add(pf, `Citro Labs\ego lite\Application\ego.exe`)
	add(localApp, `Citro Labs\ego lite\Application\ego.exe`)
	add(pf, `Google\Chrome\Application\chrome.exe`)
	add(pf86, `Google\Chrome\Application\chrome.exe`)
	add(localApp, `Google\Chrome\Application\chrome.exe`)
	add(pf86, `Microsoft\Edge\Application\msedge.exe`)
	add(pf, `Microsoft\Edge\Application\msedge.exe`)
	add(pf, `Mozilla Firefox\firefox.exe`)
	add(pf86, `Mozilla Firefox\firefox.exe`)
	add(pf, `BraveSoftware\Brave-Browser\Application\brave.exe`)
	add(localApp, `BraveSoftware\Brave-Browser\Application\brave.exe`)
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	for _, name := range []string{"ego.exe", "chrome.exe", "msedge.exe", "firefox.exe", "brave.exe"} {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return p
		}
	}
	return ""
}
