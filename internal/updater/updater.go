package updater

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"starhelm/internal/buildinfo"
	"starhelm/internal/sysutil"
)

const (
	maxAssetBytes     = 256 << 20 // 256 MiB safety cap
	defaultCacheTTL   = 60 * time.Second
	checkRetryDelay   = 500 * time.Millisecond
	downloadIdleLimit = 30 * time.Second
)

type idleTimeoutConn struct {
	net.Conn
	idle time.Duration
}

func (c *idleTimeoutConn) Read(p []byte) (int, error) {
	if c.idle > 0 {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.idle))
	}
	return c.Conn.Read(p)
}

// NewProxyTransportWithIdleTimeout returns an http.Transport with WinINET proxy support and a per-read stall timeout.
func NewProxyTransportWithIdleTimeout(idle time.Duration) *http.Transport {
	tr := newUpdaterTransport()
	return applyTransportIdleTimeout(tr, idle)
}

func applyTransportIdleTimeout(tr *http.Transport, idle time.Duration) *http.Transport {
	if tr == nil || idle <= 0 {
		return tr
	}
	cloned := tr.Clone()
	baseDial := cloned.DialContext
	if baseDial == nil {
		d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		baseDial = d.DialContext
	}
	cloned.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := baseDial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &idleTimeoutConn{Conn: conn, idle: idle}, nil
	}
	return cloned
}

func wrapTransportIdleTimeout(rt http.RoundTripper, idle time.Duration) http.RoundTripper {
	if tr, ok := rt.(*http.Transport); ok && tr != nil {
		return applyTransportIdleTimeout(tr, idle)
	}
	return rt
}

// CheckResult holds the parsed GitHub Release metadata and matched installer/portable asset for this host.
type CheckResult struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	HasUpdate      bool   `json:"hasUpdate"`
	ReleaseName    string `json:"releaseName"`
	ReleaseNotes   string `json:"releaseNotes"`
	PublishedAt    string `json:"publishedAt"`
	ReleaseURL     string `json:"releaseUrl"`
	AssetName      string `json:"assetName,omitempty"`
	AssetURL       string `json:"assetUrl,omitempty"`
	AssetSize      int64  `json:"assetSize,omitempty"`
	ChecksumURL    string `json:"checksumUrl,omitempty"`
	InstallKind    string `json:"installKind"` // windows_setup | windows_portable | macos_dmg | macos_portable | browser_only
	Mode           string `json:"mode"`
}

// ProgressEvent reports download/verification/install progress to the UI.
type ProgressEvent struct {
	Stage      string `json:"stage"` // downloading | verifying | extracting | installing | done | error
	Percent    int    `json:"percent"`
	Downloaded int64  `json:"downloaded"`
	Total      int64  `json:"total"`
	Message    string `json:"message"`
}

// ApplyResult indicates how the host UI should proceed after starting the update.
type ApplyResult struct {
	Started  bool   `json:"started"`
	NeedExit bool   `json:"needExit"`
	Message  string `json:"message"`
	FilePath string `json:"filePath,omitempty"`
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	PublishedAt string    `json:"published_at"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	Assets      []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// Updater checks GitHub Releases and downloads/applies verified updates for Windows and macOS.
type Updater struct {
	apiBaseURL  string
	repo        string
	currentVer  string
	goos        string
	goarch      string
	portable    bool
	httpClient  *http.Client
	inFlight    atomic.Bool
	cacheMu     sync.RWMutex
	lastCheck   CheckResult
	lastCheckAt time.Time
	cacheTTL    time.Duration
}

// NewProxyTransport returns an http.Transport configured with env + Windows WinINET system proxy detection.
func NewProxyTransport() *http.Transport {
	return newUpdaterTransport()
}

func newUpdaterTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr := base.Clone()
		tr.Proxy = systemProxyFunc
		return tr
	}
	return &http.Transport{
		Proxy: systemProxyFunc,
	}
}

// New creates an Updater bound to the running StarHelm binary's buildinfo.
func New() *Updater {
	info := buildinfo.Current("")
	u := &Updater{
		apiBaseURL: "https://api.github.com",
		repo:       info.Repo,
		currentVer: info.Version,
		goos:       info.GOOS,
		goarch:     info.GOARCH,
		portable:   info.Portable,
		cacheTTL:   defaultCacheTTL,
	}
	u.httpClient = &http.Client{
		Timeout:   25 * time.Second,
		Transport: newUpdaterTransport(),
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("检查更新重定向次数过多")
			}
			return u.validateDownloadURL(r.URL.String())
		},
	}
	return u
}

// LastCachedCheck returns the most recent successful CheckResult stored in memory, regardless of TTL.
func (u *Updater) LastCachedCheck() (CheckResult, bool) {
	u.cacheMu.RLock()
	defer u.cacheMu.RUnlock()
	if u.lastCheckAt.IsZero() {
		return CheckResult{}, false
	}
	return u.lastCheck, true
}

func (u *Updater) storeCheckCache(res CheckResult) {
	u.cacheMu.Lock()
	u.lastCheck = res
	u.lastCheckAt = time.Now()
	u.cacheMu.Unlock()
}

// CheckCached returns a cached CheckResult when within TTL (default 60s) unless forceRefresh is true.
func (u *Updater) CheckCached(ctx context.Context, forceRefresh bool) (CheckResult, error) {
	res, _, err := u.checkCachedWithSource(ctx, forceRefresh)
	return res, err
}

func (u *Updater) checkCachedWithSource(ctx context.Context, forceRefresh bool) (CheckResult, bool, error) {
	ttl := u.cacheTTL
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	if !forceRefresh {
		u.cacheMu.RLock()
		if !u.lastCheckAt.IsZero() && time.Since(u.lastCheckAt) < ttl {
			cached := u.lastCheck
			u.cacheMu.RUnlock()
			return cached, true, nil
		}
		u.cacheMu.RUnlock()
	}
	res, err := u.Check(ctx)
	return res, false, err
}

// Check queries the latest GitHub Release and determines if a newer version is available.
func (u *Updater) Check(ctx context.Context) (CheckResult, error) {
	mode := "installed"
	if u.portable {
		mode = "portable"
	}
	res := CheckResult{
		CurrentVersion: normalizeVer(u.currentVer),
		Mode:           mode,
		InstallKind:    "browser_only",
	}

	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", strings.TrimRight(u.apiBaseURL, "/"), u.repo)
	doReq := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "StarHelm/"+res.CurrentVersion)
		return u.httpClient.Do(req)
	}

	resp, err := doReq()
	if err != nil && ctx.Err() == nil {
		// Retry once after releasing idle connections to recover from transient DNS/proxy/socket blips.
		u.httpClient.CloseIdleConnections()
		timer := time.NewTimer(checkRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
			resp, err = doReq()
		}
	}
	if err != nil {
		return res, formatGitHubCheckError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		// Repository has no published release yet; treat gracefully as up-to-date.
		res.LatestVersion = res.CurrentVersion
		res.ReleaseURL = "https://github.com/" + u.repo + "/releases"
		u.storeCheckCache(res)
		return res, nil
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return res, errors.New("GitHub API 请求频率受限，请稍后再试或点击前往 Releases 页面查看")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return res, fmt.Errorf("GitHub 更新服务返回状态码 %d", resp.StatusCode)
	}

	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rel); err != nil {
		return res, fmt.Errorf("解析 GitHub Release 响应失败: %w", err)
	}

	latest := normalizeVer(rel.TagName)
	if latest == "" {
		latest = res.CurrentVersion
	}
	res.LatestVersion = latest
	res.HasUpdate = CompareVersions(latest, res.CurrentVersion) > 0
	res.ReleaseName = strings.TrimSpace(rel.Name)
	if res.ReleaseName == "" {
		res.ReleaseName = rel.TagName
	}
	res.ReleaseNotes = strings.TrimSpace(rel.Body)
	res.PublishedAt = strings.TrimSpace(rel.PublishedAt)
	res.ReleaseURL = strings.TrimSpace(rel.HTMLURL)
	if res.ReleaseURL == "" {
		res.ReleaseURL = "https://github.com/" + u.repo + "/releases"
	}

	asset, kind, csumURL := selectAsset(rel.Assets, u.goos, u.goarch, u.portable)
	res.InstallKind = kind
	res.ChecksumURL = csumURL
	if asset != nil {
		res.AssetName = asset.Name
		res.AssetURL = asset.BrowserDownloadURL
		res.AssetSize = asset.Size
	}
	u.storeCheckCache(res)
	return res, nil
}

func formatGitHubCheckError(err error) error {
	if err == nil {
		return nil
	}
	raw := strings.ToLower(err.Error())
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) || strings.Contains(raw, "no such host") || strings.Contains(raw, "lookup ") {
		return errors.New("无法连接 GitHub 检查更新：域名解析失败，请检查网络连接或系统代理设置后重试")
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) || strings.Contains(raw, "timeout") {
		return errors.New("连接 GitHub 检查更新超时，请检查网络连接或系统代理设置后重试")
	}
	if strings.Contains(raw, "proxyconnect") || strings.Contains(raw, "connection refused") ||
		strings.Contains(raw, "forcibly closed") || strings.Contains(raw, "eof") || strings.Contains(raw, "tls") {
		return errors.New("无法连接 GitHub 检查更新，请检查网络连接或确认系统代理运行正常后重试")
	}
	return errors.New("无法连接 GitHub 检查更新，请检查网络连接或系统代理后重试")
}

// DownloadAndInstall downloads the matched update asset, verifies its SHA-256 if checksums.txt exists,
// and launches the appropriate platform updater (Windows setup / Windows portable swap / macOS DMG or ZIP).
func (u *Updater) DownloadAndInstall(ctx context.Context, onProgress func(ProgressEvent)) (ApplyResult, error) {
	return u.DownloadAndInstallForVersion(ctx, "", onProgress)
}

// DownloadAndInstallForVersion downloads and installs the latest matching release, forcing a fresh
// GitHub release check whenever the cached check reports no update or lags behind targetVersion.
func (u *Updater) DownloadAndInstallForVersion(ctx context.Context, targetVersion string, onProgress func(ProgressEvent)) (ApplyResult, error) {
	if !u.inFlight.CompareAndSwap(false, true) {
		return ApplyResult{}, errors.New("已有更新任务正在进行中")
	}
	defer u.inFlight.Store(false)

	emit := func(ev ProgressEvent) {
		if onProgress != nil {
			onProgress(ev)
		}
	}

	targetVersion = strings.TrimSpace(targetVersion)
	chk, fromCache, err := u.checkCachedWithSource(ctx, false)
	if err != nil {
		return ApplyResult{}, err
	}
	if fromCache && (!chk.HasUpdate || (targetVersion != "" && CompareVersions(chk.LatestVersion, targetVersion) < 0)) {
		chk, err = u.CheckCached(ctx, true)
		if err != nil {
			return ApplyResult{}, err
		}
	}
	if !chk.HasUpdate {
		return ApplyResult{Message: "当前已是最新版本 v" + chk.CurrentVersion}, nil
	}
	if chk.AssetURL == "" || chk.InstallKind == "browser_only" {
		return ApplyResult{}, errors.New("最新 Release 中未找到适配当前系统架构的安装包，请前往 GitHub Releases 手动下载")
	}
	if err := u.validateDownloadURL(chk.AssetURL); err != nil {
		return ApplyResult{}, err
	}
	// Fail CLOSED when release lacks checksums.txt: never execute an unverified binary.
	if strings.TrimSpace(chk.ChecksumURL) == "" {
		return ApplyResult{}, errors.New("安全限制：当前 Release 缺少校验文件 checksums.txt，已拒绝自动安装")
	}
	if err := u.validateDownloadURL(chk.ChecksumURL); err != nil {
		return ApplyResult{}, err
	}

	safeVer := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(chk.LatestVersion))
	if safeVer == "" || strings.Contains(safeVer, "..") {
		return ApplyResult{}, errors.New("非法更新版本号")
	}
	updatesRoot := filepath.Join(os.TempDir(), "starhelm-updates")
	keepDirName := "v" + safeVer
	pruneStaleUpdateDirs(updatesRoot, keepDirName, 24*time.Hour)
	dlDir := filepath.Join(updatesRoot, keepDirName)
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		return ApplyResult{}, err
	}
	safeName := filepath.Base(strings.TrimSpace(chk.AssetName))
	if safeName == "" || safeName == "." || safeName == ".." || safeName == string(filepath.Separator) || strings.ContainsAny(safeName, "/\\") {
		return ApplyResult{}, errors.New("非法更新文件名")
	}
	dstPath := filepath.Join(dlDir, safeName)

	emit(ProgressEvent{Stage: "downloading", Percent: 0, Total: chk.AssetSize, Message: "正在下载 " + safeName})
	gotHash, err := u.downloadFile(ctx, chk.AssetURL, dstPath, chk.AssetSize, emit)
	if err != nil {
		emit(ProgressEvent{Stage: "error", Message: err.Error()})
		return ApplyResult{}, err
	}

	// Verify SHA-256 against checksums.txt (mandatory, fail closed).
	emit(ProgressEvent{Stage: "verifying", Percent: 100, Message: "正在校验安装包 SHA-256 完整性..."})
	expectedHash, sumErr := u.fetchExpectedChecksum(ctx, chk.ChecksumURL, safeName)
	if sumErr != nil {
		_ = os.Remove(dstPath)
		emit(ProgressEvent{Stage: "error", Message: sumErr.Error()})
		return ApplyResult{}, sumErr
	}
	if expectedHash == "" || !strings.EqualFold(expectedHash, gotHash) {
		_ = os.Remove(dstPath)
		expDisp := expectedHash
		if len(expDisp) > 12 {
			expDisp = expDisp[:12]
		}
		gotDisp := gotHash
		if len(gotDisp) > 12 {
			gotDisp = gotDisp[:12]
		}
		err := fmt.Errorf("安装包 SHA-256 校验不匹配（预期 %s，实际 %s），已取消安装", expDisp, gotDisp)
		emit(ProgressEvent{Stage: "error", Message: err.Error()})
		return ApplyResult{}, err
	}

	emit(ProgressEvent{Stage: "installing", Percent: 100, Message: "正在启动更新安装..."})
	res, err := u.applyDownloadedFile(dstPath, chk.InstallKind)
	if err != nil {
		emit(ProgressEvent{Stage: "error", Message: err.Error()})
		return ApplyResult{}, err
	}
	emit(ProgressEvent{Stage: "done", Percent: 100, Message: res.Message})
	return res, nil
}

func (u *Updater) validateDownloadURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("无效下载地址: %w", err)
	}
	host := strings.ToLower(parsed.Hostname())
	// Allow local test servers when apiBaseURL is overridden to loopback in unit tests.
	if (host == "127.0.0.1" || host == "localhost") && strings.HasPrefix(u.apiBaseURL, "http://127.0.0.1") {
		return nil
	}
	if parsed.Scheme != "https" {
		return errors.New("安全限制：仅允许 HTTPS 更新下载地址")
	}
	if host == "github.com" || strings.HasSuffix(host, ".github.com") ||
		host == "githubusercontent.com" || strings.HasSuffix(host, ".githubusercontent.com") {
		return nil
	}
	return fmt.Errorf("安全限制：拒绝非 GitHub 来源下载地址 (%s)", host)
}

func pruneStaleUpdateDirs(baseDir, keepDirName string, maxAge time.Duration) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	now := time.Now()
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasPrefix(name, "v") || name == keepDirName {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > maxAge {
			_ = os.RemoveAll(filepath.Join(baseDir, name))
		}
	}
}

func (u *Updater) downloadFile(ctx context.Context, rawURL, dstPath string, expectedSize int64, emit func(ProgressEvent)) (string, error) {
	var tr http.RoundTripper
	if u.httpClient != nil && u.httpClient.Transport != nil {
		tr = wrapTransportIdleTimeout(u.httpClient.Transport, downloadIdleLimit)
	} else {
		tr = NewProxyTransportWithIdleTimeout(downloadIdleLimit)
	}
	dlClient := &http.Client{
		Timeout:   10 * time.Minute,
		Transport: tr,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("下载更新重定向次数过多")
			}
			return u.validateDownloadURL(r.URL.String())
		},
	}
	defer dlClient.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "StarHelm/"+normalizeVer(u.currentVer))

	resp, err := dlClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载更新失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("下载更新返回状态码 %d", resp.StatusCode)
	}
	if resp.ContentLength > maxAssetBytes {
		return "", errors.New("更新文件超过 256MB 安全上限")
	}
	total := resp.ContentLength
	if total <= 0 {
		total = expectedSize
	}

	tmpPath := dstPath + ".part"
	f, err := os.Create(tmpPath)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	var downloaded int64
	buf := make([]byte, 32*1024)
	lastEmit := time.Now()

	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > maxAssetBytes {
				_ = f.Close()
				_ = os.Remove(tmpPath)
				return "", errors.New("更新文件超过 256MB 安全上限")
			}
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				_ = f.Close()
				_ = os.Remove(tmpPath)
				return "", wErr
			}
			_, _ = h.Write(buf[:n])
			if time.Since(lastEmit) >= 150*time.Millisecond {
				pct := 0
				if total > 0 {
					pct = int((downloaded * 100) / total)
					if pct > 99 {
						pct = 99
					}
				}
				emit(ProgressEvent{
					Stage:      "downloading",
					Percent:    pct,
					Downloaded: downloaded,
					Total:      total,
					Message:    fmt.Sprintf("已下载 %.1f / %.1f MB", float64(downloaded)/1048576, float64(maxInt64(total, downloaded))/1048576),
				})
				lastEmit = time.Now()
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			_ = f.Close()
			_ = os.Remove(tmpPath)
			return "", fmt.Errorf("下载中断: %w", rErr)
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if resp.ContentLength > 0 && downloaded != resp.ContentLength {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("下载文件不完整（预期 %d 字节，实际 %d 字节）", resp.ContentLength, downloaded)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (u *Updater) fetchExpectedChecksum(ctx context.Context, csumURL, targetName string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, csumURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "StarHelm/"+normalizeVer(u.currentVer))
	resp, err := u.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("获取校验文件 checksums.txt 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("获取校验文件 checksums.txt 返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return "", err
	}
	sum := parseChecksumLine(string(body), targetName)
	if sum == "" {
		return "", fmt.Errorf("校验文件 checksums.txt 中未找到 %s 的 SHA-256 记录", targetName)
	}
	return sum, nil
}

func parseChecksumLine(content, targetName string) string {
	want := strings.ToLower(strings.TrimSpace(targetName))
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		hash := strings.TrimSpace(fields[0])
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		name = filepath.Base(name)
		if strings.ToLower(name) == want && len(hash) == 64 {
			return hash
		}
	}
	return ""
}

func (u *Updater) applyDownloadedFile(dstPath, installKind string) (ApplyResult, error) {
	switch installKind {
	case "windows_setup":
		cmd := exec.Command(dstPath, "/SILENT", "/SUPPRESSMSGBOXES", "/NOCLOSEAPPLICATIONS", "/NORESTARTAPPLICATIONS", "/AUTOUPDATE")
		if err := cmd.Start(); err != nil {
			return ApplyResult{}, fmt.Errorf("无法启动安装程序: %w", err)
		}
		return ApplyResult{
			Started:  true,
			NeedExit: true,
			FilePath: dstPath,
			Message:  "已启动新版安装程序，星舵即将退出并自动完成升级",
		}, nil

	case "windows_portable":
		exePath, err := os.Executable()
		if err != nil {
			return ApplyResult{}, err
		}
		exePath = resolvePortableExePath(exePath)
		newExePath := exePath + ".new"
		if err := extractSingleExeFromZip(dstPath, newExePath); err != nil {
			return ApplyResult{}, err
		}
		if err := launchWindowsPortableSwap(os.Getpid(), exePath, newExePath, extractPortableRelaunchArgs(os.Args[1:])); err != nil {
			_ = os.Remove(newExePath)
			return ApplyResult{}, err
		}
		return ApplyResult{
			Started:  true,
			NeedExit: true,
			FilePath: dstPath,
			Message:  "新版便携程序已就绪，星舵将自动重启完成覆盖升级",
		}, nil

	case "macos_dmg":
		if runtime.GOOS == "darwin" {
			cmd := exec.Command("open", dstPath)
			if err := cmd.Start(); err != nil {
				return ApplyResult{}, fmt.Errorf("无法打开更新包: %w", err)
			}
			go func() { _ = cmd.Wait() }()
		}
		return ApplyResult{
			Started:  true,
			NeedExit: false,
			FilePath: dstPath,
			Message:  "已下载并打开新版 DMG 安装包，请将 StarHelm.app 拖入 Applications 完成替换",
		}, nil

	case "macos_portable":
		if runtime.GOOS == "darwin" {
			cmd := exec.Command("open", "-R", dstPath)
			if err := cmd.Start(); err != nil {
				return ApplyResult{}, fmt.Errorf("无法在访达中定位更新包: %w", err)
			}
			go func() { _ = cmd.Wait() }()
		}
		return ApplyResult{
			Started:  true,
			NeedExit: false,
			FilePath: dstPath,
			Message:  "已下载新版便携压缩包并在访达中定位，请解压后替换当前 StarHelm.app（保留同级 StarHelm.portable 与 data/ 目录）",
		}, nil

	default:
		return ApplyResult{}, errors.New("当前平台不支持自动安装，请手动下载")
	}
}

var (
	closeExtractedExeFn   = func(f *os.File) error { return f.Close() }
	startWindowsSwapCmdFn = func(cmd *exec.Cmd) error { return cmd.Start() }
)

func extractSingleExeFromZip(zipPath, outExePath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("解压便携更新包失败: %w", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Base(f.Name), "StarHelm.exe") {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			defer rc.Close()
			out, err := os.OpenFile(outExePath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
			if err != nil {
				return err
			}
			n, cpErr := io.Copy(out, io.LimitReader(rc, maxAssetBytes+1))
			clErr := closeExtractedExeFn(out)
			if cpErr != nil {
				_ = os.Remove(outExePath)
				return cpErr
			}
			if n > maxAssetBytes {
				_ = os.Remove(outExePath)
				return errors.New("便携更新包内的 StarHelm.exe 体积超出安全上限")
			}
			if clErr != nil {
				_ = os.Remove(outExePath)
				return clErr
			}
			return nil
		}
	}
	return errors.New("便携更新包中未找到 StarHelm.exe")
}

func escapeCmdPercent(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

func resolvePortableExePath(exePath string) string {
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil && strings.TrimSpace(resolved) != "" {
		exePath = resolved
	}
	return filepath.Clean(exePath)
}

func sanitizePortableDataDir(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = filepath.Clean(s)
	// Trim trailing backslashes on non-root Windows paths so closing quotes are never escaped in CRT argv parsing.
	for len(s) > 1 && strings.HasSuffix(s, `\`) {
		if len(s) == 3 && s[1] == ':' {
			break
		}
		s = strings.TrimSuffix(s, `\`)
	}
	return s
}

func extractPortableRelaunchArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch arg {
		case "--data-dir", "-data-dir":
			if i+1 < len(args) {
				if cleanDir := sanitizePortableDataDir(args[i+1]); cleanDir != "" {
					out = append(out, "--data-dir", cleanDir)
				}
				i++
			}
		case "--no-autostart-sync", "-no-autostart-sync":
			out = append(out, "--no-autostart-sync")
		default:
			if raw, ok := strings.CutPrefix(arg, "--data-dir="); ok {
				if cleanDir := sanitizePortableDataDir(raw); cleanDir != "" {
					out = append(out, "--data-dir", cleanDir)
				}
			} else if raw, ok := strings.CutPrefix(arg, "-data-dir="); ok {
				if cleanDir := sanitizePortableDataDir(raw); cleanDir != "" {
					out = append(out, "--data-dir", cleanDir)
				}
			}
		}
	}
	return out
}

func formatCmdLaunchArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	var b strings.Builder
	for _, a := range args {
		if strings.TrimSpace(a) == "" {
			continue
		}
		var arg strings.Builder
		slashes := 0
		for i := 0; i < len(a); i++ {
			switch a[i] {
			case '\\':
				slashes++
			case '"':
				for j := 0; j < slashes*2+1; j++ {
					arg.WriteByte('\\')
				}
				arg.WriteByte('"')
				slashes = 0
			default:
				for j := 0; j < slashes; j++ {
					arg.WriteByte('\\')
				}
				slashes = 0
				arg.WriteByte(a[i])
			}
		}
		// Double trailing backslashes (e.g. drive root C:\ -> C:\\) so Windows CRT argv parsing never escapes the closing quote.
		for j := 0; j < slashes*2; j++ {
			arg.WriteByte('\\')
		}
		safe := escapeCmdPercent(arg.String())
		b.WriteByte(' ')
		b.WriteByte('"')
		b.WriteString(safe)
		b.WriteByte('"')
	}
	return b.String()
}

func buildWindowsPortableSwapScript(pid int, exePath, newExePath string, launchArgs []string) string {
	oldExePath := escapeCmdPercent(exePath + ".old")
	exeEsc := escapeCmdPercent(exePath)
	newEsc := escapeCmdPercent(newExePath)
	extraArgs := formatCmdLaunchArgs(launchArgs)
	return fmt.Sprintf(`@echo off
chcp 65001 >nul
setlocal
set wait_tries=0
:waitloop
tasklist /FI "PID eq %d" 2>nul | find "%d" >nul
if errorlevel 1 goto waitdone
set /a wait_tries+=1
if %%wait_tries%% GEQ 60 goto waitdone
ping -n 2 127.0.0.1 >nul
goto waitloop
:waitdone
set tries=0
:swaploop
if not exist "%s" goto backupdone
if exist "%s" del /f /q "%s" >nul 2>&1
move /y "%s" "%s" >nul 2>&1
:backupdone
if exist "%s" move /y "%s" "%s" >nul 2>&1
if not exist "%s" if exist "%s" goto swapped
set /a tries+=1
if %%tries%% GEQ 12 goto rollback
ping -n 2 127.0.0.1 >nul
goto swaploop
:rollback
if not exist "%s" if exist "%s" move /y "%s" "%s" >nul 2>&1
if exist "%s" del /f /q "%s" >nul 2>&1
goto finish
:swapped
if exist "%s" if exist "%s" del /f /q "%s" >nul 2>&1
:finish
if exist "%s" start "" "%s"%s
del /f /q "%%~f0" >nul 2>&1
`,
		pid, pid,
		exeEsc,
		oldExePath, oldExePath,
		exeEsc, oldExePath,
		newEsc, newEsc, exeEsc,
		newEsc, exeEsc,
		exeEsc, oldExePath, oldExePath, exeEsc,
		newEsc, newEsc,
		exeEsc, oldExePath, oldExePath,
		exeEsc, exeEsc, extraArgs,
	)
}

func escapeWindowsCmdBatchArg(s string) string {
	s = strings.NewReplacer("\r", "", "\n", "", `"`, "").Replace(s)
	return strings.ReplaceAll(s, "%", "%%")
}

// buildWindowsSwapCmdLine constructs a cmd.exe command line using /d /s /c ""path"".
// Under /s /c, cmd.exe strips the outer pair of quotes unconditionally, leaving "path"
// quoted so spaces and cmd metacharacters (&, (, ), ^, ,, ;) cannot break execution.
func buildWindowsSwapCmdLine(scriptPath string) string {
	return fmt.Sprintf(`cmd.exe /d /s /c ""%s""`, escapeWindowsCmdBatchArg(scriptPath))
}

func launchWindowsPortableSwap(pid int, exePath, newExePath string, launchArgs []string) error {
	scriptPath := filepath.Join(os.TempDir(), fmt.Sprintf("starhelm-swap-%d.cmd", pid))
	if strings.ContainsAny(scriptPath, "\r\n\"") {
		return errors.New("非法更新脚本路径")
	}
	script := buildWindowsPortableSwapScript(pid, exePath, newExePath, launchArgs)
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		return err
	}
	cmd := exec.Command("cmd.exe")
	sysutil.HideCmdWindowNoConsole(cmd)
	setWindowsSwapCmdLine(cmd, buildWindowsSwapCmdLine(scriptPath))
	if err := startWindowsSwapCmdFn(cmd); err != nil {
		_ = os.Remove(scriptPath)
		return err
	}
	return nil
}

func selectAsset(assets []ghAsset, goos, goarch string, portable bool) (*ghAsset, string, string) {
	var csumURL string
	for _, a := range assets {
		low := strings.ToLower(a.Name)
		if low == "checksums.txt" || low == "sha256sums.txt" {
			csumURL = a.BrowserDownloadURL
		}
	}

	find := func(pred func(low string) bool) *ghAsset {
		for i := range assets {
			if pred(strings.ToLower(assets[i].Name)) {
				return &assets[i]
			}
		}
		return nil
	}

	arch := strings.ToLower(goarch)
	switch goos {
	case "windows":
		isSetup := func(l string) bool {
			return strings.Contains(l, "windows") && strings.Contains(l, arch) && strings.HasSuffix(l, ".exe") && strings.Contains(l, "setup")
		}
		isPortable := func(l string) bool {
			return strings.Contains(l, "windows") && strings.Contains(l, arch) && strings.HasSuffix(l, ".zip")
		}
		if portable {
			if a := find(isPortable); a != nil {
				return a, "windows_portable", csumURL
			}
			if a := find(isSetup); a != nil {
				return a, "windows_setup", csumURL
			}
		} else {
			if a := find(isSetup); a != nil {
				return a, "windows_setup", csumURL
			}
			if a := find(isPortable); a != nil {
				return a, "windows_portable", csumURL
			}
		}
	case "darwin":
		isDMG := func(l string) bool {
			return (strings.Contains(l, "darwin") || strings.Contains(l, "macos")) && (strings.Contains(l, arch) || strings.Contains(l, "universal")) && strings.HasSuffix(l, ".dmg")
		}
		isZip := func(l string) bool {
			return (strings.Contains(l, "darwin") || strings.Contains(l, "macos")) && (strings.Contains(l, arch) || strings.Contains(l, "universal")) && strings.HasSuffix(l, ".zip")
		}
		if portable {
			if a := find(isZip); a != nil {
				return a, "macos_portable", csumURL
			}
			if a := find(isDMG); a != nil {
				return a, "macos_dmg", csumURL
			}
		} else {
			if a := find(isDMG); a != nil {
				return a, "macos_dmg", csumURL
			}
			if a := find(isZip); a != nil {
				return a, "macos_portable", csumURL
			}
		}
	}
	return nil, "browser_only", csumURL
}

func normalizeVer(v string) string {
	s := strings.TrimSpace(v)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	return s
}

// CompareVersions compares two semver strings (returns 1 if a > b, -1 if a < b, 0 if equal).
func CompareVersions(a, b string) int {
	pa, preA := splitSemver(a)
	pb, preB := splitSemver(b)
	for i := 0; i < 3; i++ {
		if pa[i] > pb[i] {
			return 1
		}
		if pa[i] < pb[i] {
			return -1
		}
	}
	if preA == "" && preB != "" {
		return 1
	}
	if preA != "" && preB == "" {
		return -1
	}
	if preA > preB {
		return 1
	}
	if preA < preB {
		return -1
	}
	return 0
}

func splitSemver(v string) ([3]int, string) {
	s := normalizeVer(v)
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	var nums [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
		nums[i] = n
	}
	return nums, pre
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// resolveWindowsProxyURL parses Windows WinINET registry proxy configuration
// (ProxyEnable, ProxyServer, ProxyOverride) for a given HTTP request.
func resolveWindowsProxyURL(req *http.Request, proxyEnable uint64, proxyServer, proxyOverride string) (*url.URL, error) {
	if proxyEnable == 0 || req == nil || req.URL == nil {
		return nil, nil
	}
	proxyServer = strings.TrimSpace(proxyServer)
	if proxyServer == "" {
		return nil, nil
	}
	if shouldBypassWindowsProxy(req.URL, proxyOverride) {
		return nil, nil
	}

	reqScheme := strings.ToLower(strings.TrimSpace(req.URL.Scheme))
	if reqScheme == "" {
		reqScheme = "https"
	}

	var (
		chosenAddr   string
		chosenScheme string
	)
	if strings.Contains(proxyServer, "=") {
		byScheme := make(map[string]string)
		fallback := ""
		for _, part := range strings.Split(proxyServer, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if eq := strings.IndexByte(part, '='); eq > 0 {
				k := strings.ToLower(strings.TrimSpace(part[:eq]))
				v := strings.TrimSpace(part[eq+1:])
				if v != "" {
					byScheme[k] = v
				}
			} else if fallback == "" {
				fallback = part
			}
		}
		var order []string
		switch reqScheme {
		case "https":
			order = []string{"https", "http", "socks"}
		case "http":
			order = []string{"http", "socks"}
		default:
			order = []string{reqScheme, "http", "socks"}
		}
		for _, k := range order {
			if v := byScheme[k]; v != "" {
				chosenScheme = k
				chosenAddr = v
				break
			}
		}
		if chosenAddr == "" && fallback != "" {
			chosenAddr = fallback
		}
	} else {
		chosenAddr = proxyServer
	}

	chosenAddr = strings.TrimSpace(chosenAddr)
	if chosenAddr == "" {
		return nil, nil
	}
	if !strings.Contains(chosenAddr, "://") {
		if strings.HasPrefix(chosenScheme, "socks") {
			chosenAddr = "socks5://" + chosenAddr
		} else {
			chosenAddr = "http://" + chosenAddr
		}
	}
	parsed, err := url.Parse(chosenAddr)
	if err != nil || parsed.Host == "" {
		return nil, nil
	}
	return parsed, nil
}

func shouldBypassWindowsProxy(u *url.URL, proxyOverride string) bool {
	if u == nil {
		return false
	}
	proxyOverride = strings.TrimSpace(proxyOverride)
	if proxyOverride == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	hostPort := strings.ToLower(strings.TrimSpace(u.Host))
	if host == "" {
		return false
	}

	for _, rawRule := range strings.Split(proxyOverride, ";") {
		rule := strings.ToLower(strings.TrimSpace(rawRule))
		if rule == "" {
			continue
		}
		if rule == "<local>" {
			if !strings.Contains(host, ".") || host == "localhost" || host == "127.0.0.1" || host == "::1" {
				return true
			}
			continue
		}
		if idx := strings.Index(rule, "://"); idx >= 0 {
			rule = rule[idx+3:]
		}
		if matchWildcardPattern(rule, host) || matchWildcardPattern(rule, hostPort) {
			return true
		}
	}
	return false
}

// matchWildcardPattern matches simple Windows ProxyOverride glob patterns (supporting '*' and '?').
func matchWildcardPattern(pattern, target string) bool {
	if pattern == "*" {
		return true
	}
	pIdx, tIdx := 0, 0
	starIdx, matchIdx := -1, 0
	for tIdx < len(target) {
		if pIdx < len(pattern) && (pattern[pIdx] == '?' || pattern[pIdx] == target[tIdx]) {
			pIdx++
			tIdx++
		} else if pIdx < len(pattern) && pattern[pIdx] == '*' {
			starIdx = pIdx
			matchIdx = tIdx
			pIdx++
		} else if starIdx != -1 {
			pIdx = starIdx + 1
			matchIdx++
			tIdx = matchIdx
		} else {
			return false
		}
	}
	for pIdx < len(pattern) && pattern[pIdx] == '*' {
		pIdx++
	}
	return pIdx == len(pattern)
}
