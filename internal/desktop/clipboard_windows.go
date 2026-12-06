//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows/registry"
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
	procIsClipboardFormatAvailable = user32Clip.NewProc("IsClipboardFormatAvailable")
	procGlobalAlloc                = kernel32Clip.NewProc("GlobalAlloc")
	procGlobalLock                 = kernel32Clip.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32Clip.NewProc("GlobalUnlock")
	procGlobalFree                 = kernel32Clip.NewProc("GlobalFree")
	procGlobalSize                 = kernel32Clip.NewProc("GlobalSize")
	procRtlMoveMemory              = kernel32Clip.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// CopyTextToClipboard writes UTF-16 text directly into the Windows system clipboard without spawning any subprocess.
func CopyTextToClipboard(text string) error {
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
	procShellExecuteW            = shell32Open.NewProc("ShellExecuteW")
	procShellExecuteExW          = shell32Open.NewProc("ShellExecuteExW")
	procAllowSetForegroundWindow = user32Clip.NewProc("AllowSetForegroundWindow")
)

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

// OpenLocalFile opens any existing local file (PDF, Office doc, archive, image, log, etc.) using Windows' registered default application.
func OpenLocalFile(filePath string) error {
	p := strings.TrimSpace(filePath)
	if p == "" {
		return errors.New("文件路径为空")
	}
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(p)
	r, _, err := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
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
	verb, _ := syscall.UTF16PtrFromString("edit")
	target, _ := syscall.UTF16PtrFromString(p)
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
	if r > 32 {
		return nil
	}
	return RevealInExplorer(p)
}

// OpenDingTalk opens the local DingTalk desktop client via its registered URI scheme.
func OpenDingTalk() error {
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString("dingtalk://dingtalkclient/action/open_im")
	r, _, err := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
	if r <= 32 {
		return errors.New("无法拉起本地钉钉客户端: " + err.Error())
	}
	return nil
}

// OpenInExplorer opens a local directory in Windows Explorer and brings it to the foreground.
func OpenInExplorer(dir string) error {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" {
		return errors.New("目录路径为空")
	}
	verb, _ := syscall.UTF16PtrFromString("explore")
	target, _ := syscall.UTF16PtrFromString(clean)
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
	if r > 32 {
		return nil
	}
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: fmt.Sprintf(`explorer.exe "%s"`, clean)}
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
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: fmt.Sprintf(`explorer.exe /select,"%s"`, clean)}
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
// Tier 1 resolves the user's real default browser exe from Windows UserChoice and invokes it directly
// (completely immune to ShellExecuteW async CoUninitialize aborts and rundll32 SW_HIDE bugs).
// Tier 2 falls back to synchronous ShellExecuteExW(SEE_MASK_NOASYNC) for Store/AppX/custom handlers.
// Tier 3/4 fall back to installed Chromium/Firefox/Ego binaries and explorer.exe.
func OpenExternalURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" {
		return errors.New("仅允许打开 http/https 来源链接")
	}
	target := u.String()
	// Permit the launched or existing browser process to come to the foreground on top of StarHelm.
	const asfwAny = ^uintptr(0)
	_, _, _ = procAllowSetForegroundWindow.Call(asfwAny)

	var errs []string
	if defExe := resolveDefaultBrowserWindows(u.Scheme); defExe != "" {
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
