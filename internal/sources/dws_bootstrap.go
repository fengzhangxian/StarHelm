package sources

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
	"starhelm/internal/updater"
)

// dwsReleaseAPIs lists official DingTalk Workspace CLI release endpoints (Gitee China mirror first, then GitHub).
// Overridable in unit tests.
var dwsReleaseAPIs = []struct {
	name string
	url  string
}{
	{name: "Gitee 官方镜像", url: "https://gitee.com/api/v5/repos/DingTalk-Real-AI/dingtalk-workspace-cli/releases/latest"},
	{name: "GitHub Releases", url: "https://api.github.com/repos/DingTalk-Real-AI/dingtalk-workspace-cli/releases/latest"},
}

var (
	dwsLoginInFlight   atomic.Bool
	dwsLoginMu         sync.Mutex
	dwsLoginCancel     context.CancelFunc
	dwsInstallInFlight atomic.Bool

	dwsMetaHTTPClient = &http.Client{
		Timeout:   15 * time.Second,
		Transport: updater.NewProxyTransport(),
	}
	dwsDownloadHTTPClient = &http.Client{
		Timeout:   180 * time.Second,
		Transport: updater.NewProxyTransport(),
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("下载 dws 重定向次数过多")
			}
			return validateDWSDownloadURL(r.URL.String())
		},
	}
	dwsURLRe           = regexp.MustCompile(`https?://[^\s"'<>]+`)
	dwsANSIRe          = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

	// Overridable in unit tests.
	maxDWSArchiveBytes int64 = 160 << 20
	dwsRenameFile            = os.Rename
)

// ErrDWSLoginCancelled indicates the user cancelled an in-progress DingTalk dws QR login wait.
var ErrDWSLoginCancelled = errors.New("已取消钉钉扫码授权")

// CancelDWSLogin terminates an in-progress dws login subprocess so the user can retry immediately.
func CancelDWSLogin() bool {
	dwsLoginMu.Lock()
	cancel := dwsLoginCancel
	dwsLoginMu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

func extractFirstHTTPURL(line string) string {
	clean := dwsANSIRe.ReplaceAllString(line, "")
	m := dwsURLRe.FindString(clean)
	if m == "" {
		return ""
	}
	m = strings.TrimRight(m, ".,;)]}>\"'")
	u, err := url.Parse(m)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.String()
}

// ManagedDWSPath returns StarHelm's own app-managed dws binary path.
func ManagedDWSPath(dataRoot string) string {
	return sysutil.ManagedDWSPath(dataRoot)
}

// BundledDWSCandidates returns sibling paths next to StarHelm (including macOS .app Resources/parent) for portable distribution.
func BundledDWSCandidates() []string {
	return sysutil.BundledDWSCandidates()
}

// dwsReleaseAssetCandidates returns ordered official release archive names for a given OS/arch.
// DingTalk Workspace CLI publishes .zip on Windows and .tar.gz on macOS/Linux.
func dwsReleaseAssetCandidates(goos, arch string) []string {
	if arch != "arm64" {
		arch = "amd64"
	}
	switch goos {
	case "darwin", "linux":
		return []string{
			fmt.Sprintf("dws-%s-%s.tar.gz", goos, arch),
			fmt.Sprintf("dws-%s-%s.tgz", goos, arch),
			fmt.Sprintf("dws-%s-%s.zip", goos, arch),
		}
	default:
		return []string{
			fmt.Sprintf("dws-windows-%s.zip", arch),
		}
	}
}

// DWSInstallResult describes a completed automated dws binary installation.
type DWSInstallResult struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Source  string `json:"source"`
}

// StopDWSEventBus asks dws to cleanly shut down its background event bus daemon before binary upgrade.
func StopDWSEventBus(ctx context.Context, bin string) {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return
	}
	sCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _, _ = sysutil.RunHiddenProcess(sCtx, bin, []string{"event", "stop", "--all", "-y"}, "", nil, "")
}

// UpgradeExistingDWS runs `dws upgrade -y --skip-skills` on an existing standalone binary so both StarHelm
// and any user terminal invocations stay on the exact same latest version.
func UpgradeExistingDWS(ctx context.Context, bin string) (DWSInstallResult, error) {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return DWSInstallResult{}, errors.New("empty dws binary path")
	}
	if !dwsInstallInFlight.CompareAndSwap(false, true) {
		return DWSInstallResult{}, errors.New("正在下载安装 dws 组件，请稍候")
	}
	defer dwsInstallInFlight.Store(false)

	uCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	out, err := sysutil.RunHiddenCombinedOutput(uCtx, bin, []string{"upgrade", "-y", "--skip-skills"}, "", nil)
	if err != nil {
		msg := strings.TrimSpace(dwsANSIRe.ReplaceAllString(string(out), ""))
		if len(msg) > 220 {
			msg = msg[len(msg)-220:]
		}
		return DWSInstallResult{}, fmt.Errorf("dws 自更新失败: %v %s", err, msg)
	}
	InvalidateDWSProbeCache()
	ver := ""
	vCtx, vCancel := context.WithTimeout(ctx, 8*time.Second)
	defer vCancel()
	if vOut, vErr := sysutil.RunHiddenCombinedOutput(vCtx, bin, []string{"--version"}, "", nil); vErr == nil {
		for _, line := range strings.Split(string(vOut), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToLower(line), "dws version ") {
				fields := strings.Fields(line)
				if len(fields) >= 3 {
					ver = fields[2]
					break
				}
			}
		}
	}
	return DWSInstallResult{
		Path:    bin,
		Version: ver,
		Source:  "dws 官方自更新",
	}, nil
}

// InstallDWS downloads the official DingTalk Workspace CLI (dws.exe) for the current Windows arch
// from Gitee mirror (with GitHub fallback) and atomically extracts it into StarHelm's managed bin directory.
func InstallDWS(ctx context.Context, dataRoot string) (DWSInstallResult, error) {
	if !dwsInstallInFlight.CompareAndSwap(false, true) {
		return DWSInstallResult{}, errors.New("正在下载安装 dws 组件，请稍候")
	}
	defer dwsInstallInFlight.Store(false)

	target := ManagedDWSPath(dataRoot)
	if target == "" {
		return DWSInstallResult{}, errors.New("无法确定 StarHelm 本地工具目录")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return DWSInstallResult{}, fmt.Errorf("创建工具目录失败: %w", err)
	}

	wantAssets := dwsReleaseAssetCandidates(runtime.GOOS, runtime.GOARCH)

	var dlURL, matchedName, tag, srcName string
	var lastErr error
	for _, src := range dwsReleaseAPIs {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.url, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "StarHelm-Desktop/1.0")
		req.Header.Set("Accept", "application/json")
		resp, err := dwsMetaHTTPClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastErr = fmt.Errorf("%s HTTP %d", src.name, resp.StatusCode)
			continue
		}
		var rel struct {
			TagName string `json:"tag_name"`
			Assets  []struct {
				Name               string `json:"name"`
				BrowserDownloadURL string `json:"browser_download_url"`
			} `json:"assets"`
		}
		if err := json.Unmarshal(raw, &rel); err != nil {
			lastErr = err
			continue
		}
		for _, want := range wantAssets {
			for _, a := range rel.Assets {
				if strings.EqualFold(strings.TrimSpace(a.Name), want) && strings.TrimSpace(a.BrowserDownloadURL) != "" {
					dlURL = strings.TrimSpace(a.BrowserDownloadURL)
					matchedName = strings.TrimSpace(a.Name)
					tag = strings.TrimSpace(rel.TagName)
					srcName = src.name
					break
				}
			}
			if dlURL != "" {
				break
			}
		}
		if dlURL != "" {
			break
		}
		lastErr = fmt.Errorf("%s 未找到安装包 %s", src.name, wantAssets[0])
	}
	if dlURL == "" {
		return DWSInstallResult{}, fmt.Errorf("获取 dws 官方下载地址失败: %v", lastErr)
	}
	if err := validateDWSDownloadURL(dlURL); err != nil {
		return DWSInstallResult{}, err
	}

	dlCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		return DWSInstallResult{}, err
	}
	req.Header.Set("User-Agent", "StarHelm-Desktop/1.0")
	resp, err := dwsDownloadHTTPClient.Do(req)
	if err != nil {
		return DWSInstallResult{}, fmt.Errorf("下载 dws 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return DWSInstallResult{}, fmt.Errorf("下载 dws 失败: HTTP %d", resp.StatusCode)
	}

	tmpPattern := "dws-*.download.zip"
	if strings.HasSuffix(strings.ToLower(matchedName), ".tar.gz") || strings.HasSuffix(strings.ToLower(matchedName), ".tgz") {
		tmpPattern = "dws-*.download.tar.gz"
	}
	zf, err := os.CreateTemp(filepath.Dir(target), tmpPattern)
	if err != nil {
		return DWSInstallResult{}, err
	}
	tmpArchive := zf.Name()
	defer os.Remove(tmpArchive)
	limit := maxDWSArchiveBytes
	if limit <= 0 {
		limit = 160 << 20
	}
	n, err := io.Copy(zf, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		zf.Close()
		_ = os.Remove(tmpArchive)
		return DWSInstallResult{}, fmt.Errorf("写入下载包失败: %w", err)
	}
	if n > limit {
		zf.Close()
		_ = os.Remove(tmpArchive)
		return DWSInstallResult{}, fmt.Errorf("dws 安装包体积超出安全上限 (%d 字节)", limit)
	}
	if err := zf.Close(); err != nil {
		return DWSInstallResult{}, err
	}

	if err := extractDWSFromArchive(tmpArchive, matchedName, target); err != nil {
		return DWSInstallResult{}, err
	}
	if runtime.GOOS == "darwin" {
		// Best-effort clear macOS Gatekeeper quarantine xattr on freshly downloaded binary.
		qCtx, qCancel := context.WithTimeout(ctx, 3*time.Second)
		_ = exec.CommandContext(qCtx, "xattr", "-d", "com.apple.quarantine", target).Run()
		qCancel()
	}

	// Verify the extracted binary runs cleanly and invalidate probe cache
	InvalidateDWSProbeCache()
	ver := tag
	vCtx, vCancel := context.WithTimeout(ctx, 8*time.Second)
	defer vCancel()
	if out, err := sysutil.RunHiddenCombinedOutput(vCtx, target, []string{"--version"}, "", nil); err == nil {
		if s := strings.TrimSpace(string(out)); s != "" {
			ver = strings.Fields(s)[len(strings.Fields(s))-1]
		}
	}

	return DWSInstallResult{
		Path:    target,
		Version: ver,
		Source:  srcName,
	}, nil
}

func extractDWSFromArchive(archivePath, assetName, targetExe string) error {
	low := strings.ToLower(strings.TrimSpace(assetName))
	if low == "" {
		low = strings.ToLower(archivePath)
	}
	if strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") {
		return extractDWSFromTarGz(archivePath, targetExe)
	}
	return extractDWSFromZip(archivePath, targetExe)
}

func writeDWSBinaryAtomically(rc io.Reader, targetExe, wantBin string) error {
	out, err := os.CreateTemp(filepath.Dir(targetExe), "dws-*.tmp")
	if err != nil {
		return err
	}
	tmpExe := out.Name()
	n, err := io.Copy(out, io.LimitReader(rc, (160<<20)+1))
	if err != nil {
		out.Close()
		_ = os.Remove(tmpExe)
		return err
	}
	if n > (160 << 20) {
		out.Close()
		_ = os.Remove(tmpExe)
		return errors.New("dws 安装包体积超出安全上限")
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpExe)
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpExe, 0o755)
	}
	if err := dwsRenameFile(tmpExe, targetExe); err != nil {
		if _, statErr := os.Stat(targetExe); statErr != nil {
			_ = os.Remove(tmpExe)
			return fmt.Errorf("替换 %s 失败: %w", wantBin, err)
		}
		bakPath := targetExe + ".bak"
		_ = os.Remove(bakPath)
		if bakErr := dwsRenameFile(targetExe, bakPath); bakErr != nil {
			_ = os.Remove(tmpExe)
			return fmt.Errorf("替换 %s 失败（备份旧版本失败）: %w", wantBin, bakErr)
		}
		if retryErr := dwsRenameFile(tmpExe, targetExe); retryErr != nil {
			_ = os.Remove(tmpExe)
			if restoreErr := dwsRenameFile(bakPath, targetExe); restoreErr != nil {
				return fmt.Errorf("替换 %s 失败: %w（且回滚旧版本失败: %v）", wantBin, retryErr, restoreErr)
			}
			return fmt.Errorf("替换 %s 失败: %w", wantBin, retryErr)
		}
		_ = os.Remove(bakPath)
	}
	return nil
}

func extractDWSFromTarGz(tarGzPath, targetExe string) error {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return fmt.Errorf("打开 dws 安装包失败: %w", err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("解压 dws gzip 失败: %w", err)
	}
	defer gr.Close()

	wantBin := "dws"
	if strings.HasSuffix(strings.ToLower(targetExe), ".exe") {
		wantBin = "dws.exe"
	}
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("读取 dws tar 安装包失败: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		base := strings.ToLower(path.Base(strings.ReplaceAll(hdr.Name, "\\", "/")))
		if base == wantBin {
			return writeDWSBinaryAtomically(tr, targetExe, wantBin)
		}
	}
	return fmt.Errorf("下载的压缩包内未找到 %s", wantBin)
}

func extractDWSFromZip(zipPath, targetExe string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("解压 dws 安装包失败: %w", err)
	}
	defer zr.Close()

	wantBin := "dws"
	if strings.HasSuffix(strings.ToLower(targetExe), ".exe") || runtime.GOOS == "windows" {
		wantBin = "dws.exe"
	}
	var exeFile *zip.File
	for _, f := range zr.File {
		base := strings.ToLower(path.Base(strings.ReplaceAll(f.Name, "\\", "/")))
		if !f.FileInfo().IsDir() && base == wantBin {
			exeFile = f
			break
		}
	}
	if exeFile == nil {
		return fmt.Errorf("下载的压缩包内未找到 %s", wantBin)
	}

	rc, err := exeFile.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	return writeDWSBinaryAtomically(rc, targetExe, wantBin)
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func hasLoopbackDWSReleaseAPI() bool {
	for _, src := range dwsReleaseAPIs {
		u, err := url.Parse(strings.TrimSpace(src.url))
		if err != nil {
			continue
		}
		if isLoopbackHost(u.Hostname()) {
			return true
		}
	}
	return false
}

func validateDWSDownloadURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("无效 dws 下载地址: %w", err)
	}
	host := strings.ToLower(u.Hostname())
	if isLoopbackHost(host) {
		if (u.Scheme == "http" || u.Scheme == "https") && hasLoopbackDWSReleaseAPI() {
			return nil
		}
		return fmt.Errorf("安全限制：拒绝本地回环地址下载 dws (%s)", host)
	}
	if u.Scheme != "https" {
		return errors.New("安全限制：仅允许 HTTPS 下载 dws 组件")
	}
	if host == "gitee.com" || strings.HasSuffix(host, ".gitee.com") ||
		host == "github.com" || strings.HasSuffix(host, ".github.com") ||
		host == "githubusercontent.com" || strings.HasSuffix(host, ".githubusercontent.com") {
		return nil
	}
	return fmt.Errorf("安全限制：拒绝非官方来源 dws 下载地址 (%s)", host)
}

// InvalidateDWSProbeCache clears the cached DWS status so the next probe inspects live auth state immediately.
func InvalidateDWSProbeCache() {
	dwsProbeMu.Lock()
	dwsProbeAt = time.Time{}
	dwsProbeMu.Unlock()
}

// StartDWSLogin launches `dws auth login --recommend` in the background so the user's browser opens
// directly to DingTalk's QR scan authorization page. When login finishes, onDone is invoked with the fresh DWSStatus.
func StartDWSLogin(parentCtx context.Context, cfg domain.AppSettings, onDone func(st domain.DWSStatus, err error)) error {
	return StartDWSLoginWithHooks(parentCtx, cfg, nil, nil, onDone)
}

// StartDWSLoginWithHooks launches `dws auth login --recommend --no-browser`, streams its stdout/stderr to capture
// the exact DingTalk OAuth URL immediately, opens it via StarHelm's native openBrowser hook (bypassing dws's
// hidden-console rundll32 launch issues on Windows), and emits onURL so the UI can offer Copy/Reopen/Cancel fallback.
func StartDWSLoginWithHooks(
	parentCtx context.Context,
	cfg domain.AppSettings,
	openBrowser func(string) error,
	onURL func(authURL string, openErr error),
	onDone func(st domain.DWSStatus, err error),
) error {
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return errors.New("未检测到 dws 组件，请先点击「一键下载安装 dws」")
	}
	if !dwsLoginInFlight.CompareAndSwap(false, true) {
		return errors.New("钉钉扫码授权正在进行中，请在已打开的浏览器页面完成扫码确认，或点击「取消」重试")
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	var userCancelled atomic.Bool
	flowCtx, flowCancel := context.WithCancel(parentCtx)
	dwsLoginMu.Lock()
	dwsLoginCancel = func() {
		userCancelled.Store(true)
		flowCancel()
	}
	dwsLoginMu.Unlock()

	runOnce := func(ctx context.Context, suppressBrowser bool) (string, bool, error) {
		args := []string{"auth", "login", "--recommend"}
		if suppressBrowser {
			args = append(args, "--no-browser")
		}
		proc, err := sysutil.StartHiddenProcess(ctx, bin, args, "", nil)
		if err != nil {
			return "", false, err
		}
		_ = proc.Stdin.Close()
		stopKill := context.AfterFunc(ctx, func() {
			_ = proc.Kill()
		})
		defer stopKill()

		var bufMu sync.Mutex
		var buf bytes.Buffer
		var urlSeen bool
		scanStream := func(r io.ReadCloser) {
			defer r.Close()
			sc := bufio.NewScanner(r)
			sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
			for sc.Scan() {
				ln := sc.Text()
				bufMu.Lock()
				if buf.Len() < 64*1024 {
					buf.WriteString(ln)
					buf.WriteByte('\n')
				}
				shouldHandleURL := !urlSeen
				var authURL string
				if shouldHandleURL {
					authURL = extractFirstHTTPURL(ln)
					if authURL != "" {
						urlSeen = true
					}
				}
				bufMu.Unlock()
				if authURL != "" {
					var openErr error
					if suppressBrowser && openBrowser != nil {
						openErr = openBrowser(authURL)
					}
					if onURL != nil {
						onURL(authURL, openErr)
					}
				}
			}
		}

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); scanStream(proc.Stdout) }()
		go func() { defer wg.Done(); scanStream(proc.Stderr) }()

		// Drain stdout/stderr pipes to EOF before calling proc.Wait() so Go's os/exec pipe contract
		// (and HiddenStreamProcess.Wait closing pipes) never truncates fast-exiting stderr output.
		wg.Wait()
		waitErr := proc.Wait()
		bufMu.Lock()
		outText := buf.String()
		seen := urlSeen
		bufMu.Unlock()
		return outText, seen, waitErr
	}

	go func() {
		defer func() {
			dwsLoginMu.Lock()
			dwsLoginCancel = nil
			dwsLoginMu.Unlock()
			flowCancel()
			dwsLoginInFlight.Store(false)
		}()

		lCtx, cancel := context.WithTimeout(flowCtx, 3*time.Minute)
		defer cancel()

		useNoBrowser := openBrowser != nil
		out, urlSeen, err := runOnce(lCtx, useNoBrowser)
		if useNoBrowser && !urlSeen && err != nil && !userCancelled.Load() &&
			strings.Contains(strings.ToLower(out), "unknown flag") && strings.Contains(out, "--no-browser") {
			// Backward-compatible fallback for older dws binaries without --no-browser
			out, _, err = runOnce(lCtx, false)
		}

		if parentCtx.Err() != nil {
			return
		}
		if userCancelled.Load() {
			InvalidateDWSProbeCache()
			st := ProbeDWS(parentCtx, cfg)
			if onDone != nil {
				onDone(st, ErrDWSLoginCancelled)
			}
			return
		}
		InvalidateDWSProbeCache()
		st := ProbeDWS(parentCtx, cfg)
		if err != nil && !st.Ready {
			msg := parseDWSErrorHint(out, err)
			if onDone != nil {
				onDone(st, fmt.Errorf("钉钉扫码登录未完成：%s", msg))
			}
			return
		}
		if onDone != nil {
			onDone(st, nil)
		}
	}()
	return nil
}
