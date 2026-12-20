package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
	"starhelm/internal/updater"
)

type stationUpdateMeta struct {
	LatestVersion  string
	DownloadURL    string
	InstallerURL   string
	InstallerName  string
	CanAutoInstall bool
	CanAutoUpdate  bool
	CheckedAt      time.Time
}

// StationActionResult reports what an install/update operation performed for a station.
type StationActionResult struct {
	Message       string `json:"message"`
	OpenURL       string `json:"openUrl,omitempty"`
	InstallerPath string `json:"installerPath,omitempty"`
	NeedReprobe   bool   `json:"needReprobe,omitempty"`
}

var (
	stationUpdMu    sync.RWMutex
	stationUpdCache = map[domain.StationID]stationUpdateMeta{}

	hasNpmMu        sync.RWMutex
	hasNpmCached    bool
	hasNpmCheckedAt time.Time

	probeRegistryHTTPClient = &http.Client{
		Timeout:   6 * time.Second,
		Transport: updater.NewProxyTransport(),
	}
	probeInstallerHTTPClient = &http.Client{
		Timeout:   180 * time.Second,
		Transport: updater.NewProxyTransportWithIdleTimeout(30 * time.Second),
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return validateHTTPSURL(r.URL.String())
		},
	}
)

const (
	stationUpdateCacheTTL = 15 * time.Minute
	hasNpmCacheTTL        = 60 * time.Second
)

func getHasNpmCached(force bool) bool {
	if !force {
		hasNpmMu.RLock()
		if !hasNpmCheckedAt.IsZero() && time.Since(hasNpmCheckedAt) < hasNpmCacheTTL {
			val := hasNpmCached
			hasNpmMu.RUnlock()
			return val
		}
		hasNpmMu.RUnlock()
	}
	val := resolveExecutable([]string{"npm.cmd", "npm.exe", "npm"}) != ""
	hasNpmMu.Lock()
	hasNpmCached = val
	hasNpmCheckedAt = time.Now()
	hasNpmMu.Unlock()
	return val
}

// InvalidateHasNpmCache clears the 60s cached npm availability check (e.g. on explicit reprobe).
func InvalidateHasNpmCache() {
	hasNpmMu.Lock()
	hasNpmCheckedAt = time.Time{}
	hasNpmMu.Unlock()
}

// ApplyCachedUpdates overlays any cached latest-version / install-capability metadata onto probed stations
// without performing any network calls (keeping startup fast and offline-safe).
func (p *Prober) ApplyCachedUpdates(stations []domain.StationProbe) []domain.StationProbe {
	hasNpm := getHasNpmCached(false)
	stationUpdMu.RLock()
	defer stationUpdMu.RUnlock()

	out := make([]domain.StationProbe, len(stations))
	for i, s := range stations {
		s = applyStaticStationCapabilities(s, hasNpm)
		if meta, ok := stationUpdCache[s.ID]; ok {
			s.UpdateChecked = true
			if meta.LatestVersion != "" {
				s.LatestVersion = meta.LatestVersion
				if s.Ready && isNewerStationVersion(s.Version, meta.LatestVersion) {
					s.HasUpdate = true
				}
			}
			if meta.DownloadURL != "" {
				s.DownloadURL = meta.DownloadURL
			}
			if meta.CanAutoInstall {
				s.CanAutoInstall = true
			}
			if meta.CanAutoUpdate {
				s.CanAutoUpdate = true
			}
		}
		// Bundled Codex Desktop CLI (Windows MSIX WindowsApps or macOS Codex.app) cannot be updated via `npm install -g @openai/codex`.
		if s.ID == domain.StationCodex {
			lowPath := strings.ToLower(filepath.ToSlash(s.EffectivePath))
			if strings.Contains(lowPath, "windowsapps") || strings.Contains(lowPath, ".app/") {
				s.CanAutoUpdate = false
			}
		}
		out[i] = s
	}
	return out
}

func applyStaticStationCapabilities(s domain.StationProbe, hasNpm bool) domain.StationProbe {
	switch s.ID {
	case domain.StationClaude:
		s.DownloadURL = "https://docs.anthropic.com/en/docs/claude-code/overview"
		s.CanAutoInstall = hasNpm
		s.CanAutoUpdate = true
	case domain.StationOrca:
		s.DownloadURL = "https://github.com/stablyai/orca/releases"
		s.CanAutoInstall = true
		s.CanAutoUpdate = true
	case domain.StationT3Code:
		s.DownloadURL = "https://github.com/pingdotgg/t3code/releases"
		s.CanAutoInstall = true
		s.CanAutoUpdate = true
	case domain.StationAgy:
		s.DownloadURL = "https://antigravity.google"
		s.CanAutoInstall = false
		s.CanAutoUpdate = true
	case domain.StationCodex:
		s.DownloadURL = "https://openai.com/codex"
		s.CanAutoInstall = hasNpm
		s.CanAutoUpdate = hasNpm
	case domain.StationCursor:
		s.DownloadURL = "https://cursor.com/cli"
		s.CanAutoInstall = false
		s.CanAutoUpdate = true
	case domain.StationDeepSeekHarness:
		s.DownloadURL = "https://github.com/deepseek-ai/deepseek-harness"
		s.CanAutoInstall = false
		s.CanAutoUpdate = false
	}
	return s
}

// CheckStationUpdates concurrently queries official registries/releases for all 4 stations (cached 15m unless force=true).
func (p *Prober) CheckStationUpdates(ctx context.Context, stations []domain.StationProbe, force bool) []domain.StationProbe {
	hasNpm := getHasNpmCached(force)
	now := time.Now()
	var wg sync.WaitGroup
	for _, s := range stations {
		st := s
		if !force {
			stationUpdMu.RLock()
			cached, ok := stationUpdCache[st.ID]
			stationUpdMu.RUnlock()
			if ok && now.Sub(cached.CheckedAt) < stationUpdateCacheTTL {
				continue
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			qCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
			defer cancel()
			meta, ok := fetchStationUpdateMeta(qCtx, st.ID, hasNpm)
			if !ok {
				return
			}
			meta.CheckedAt = time.Now()
			stationUpdMu.Lock()
			stationUpdCache[st.ID] = meta
			stationUpdMu.Unlock()
		}()
	}
	wg.Wait()
	return p.ApplyCachedUpdates(stations)
}

func fetchStationUpdateMeta(ctx context.Context, id domain.StationID, hasNpm bool) (stationUpdateMeta, bool) {
	switch id {
	case domain.StationClaude:
		meta := stationUpdateMeta{
			DownloadURL:    "https://docs.anthropic.com/en/docs/claude-code/overview",
			CanAutoInstall: hasNpm,
			CanAutoUpdate:  true,
		}
		if ver, err := fetchNPMRegistryLatest(ctx, "@anthropic-ai/claude-code"); err == nil && ver != "" {
			meta.LatestVersion = "v" + strings.TrimPrefix(ver, "v")
			return meta, true
		}
		return meta, false

	case domain.StationOrca:
		meta := stationUpdateMeta{
			DownloadURL:    "https://github.com/stablyai/orca/releases",
			CanAutoInstall: true,
			CanAutoUpdate:  true,
		}
		if rel, err := fetchGitHubLatestRelease(ctx, "stablyai", "orca"); err == nil && rel.Tag != "" {
			meta.LatestVersion = "v" + strings.TrimPrefix(rel.Tag, "v")
			if rel.HTMLURL != "" {
				meta.DownloadURL = rel.HTMLURL
			}
			meta.InstallerURL = rel.AssetURL
			meta.InstallerName = rel.AssetName
			return meta, true
		}
		return meta, false

	case domain.StationT3Code:
		meta := stationUpdateMeta{
			DownloadURL:    "https://github.com/pingdotgg/t3code/releases",
			CanAutoInstall: true,
			CanAutoUpdate:  true,
		}
		if rel, err := fetchGitHubLatestRelease(ctx, "pingdotgg", "t3code"); err == nil && rel.Tag != "" {
			meta.LatestVersion = "v" + strings.TrimPrefix(rel.Tag, "v")
			if rel.HTMLURL != "" {
				meta.DownloadURL = rel.HTMLURL
			}
			meta.InstallerURL = rel.AssetURL
			meta.InstallerName = rel.AssetName
			return meta, true
		}
		return meta, false

	case domain.StationAgy:
		return stationUpdateMeta{
			DownloadURL:    "https://antigravity.google",
			CanAutoInstall: false,
			CanAutoUpdate:  true,
		}, true

	case domain.StationCodex:
		meta := stationUpdateMeta{
			DownloadURL:    "https://openai.com/codex",
			CanAutoInstall: hasNpm,
			CanAutoUpdate:  hasNpm,
		}
		if ver, err := fetchNPMRegistryLatest(ctx, "@openai/codex"); err == nil && ver != "" {
			meta.LatestVersion = "v" + strings.TrimPrefix(ver, "v")
			return meta, true
		}
		return meta, false

	case domain.StationCursor:
		return stationUpdateMeta{
			DownloadURL:    "https://cursor.com/cli",
			CanAutoInstall: false,
			CanAutoUpdate:  true,
		}, true

	case domain.StationDeepSeekHarness:
		meta := stationUpdateMeta{
			DownloadURL:    "https://github.com/deepseek-ai/deepseek-harness",
			CanAutoInstall: false,
			CanAutoUpdate:  false,
		}
		if rel, err := fetchGitHubLatestRelease(ctx, "deepseek-ai", "deepseek-harness"); err == nil && rel.Tag != "" {
			meta.LatestVersion = "v" + strings.TrimPrefix(rel.Tag, "v")
			if rel.HTMLURL != "" {
				meta.DownloadURL = rel.HTMLURL
			}
			return meta, true
		}
		return meta, false
	}
	return stationUpdateMeta{}, false
}

func fetchNPMRegistryLatest(ctx context.Context, pkg string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://registry.npmjs.org/"+pkg+"/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "StarHelm-StationProbe")
	resp, err := probeRegistryHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("npm status %d", resp.StatusCode)
	}
	var obj struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&obj); err != nil {
		return "", err
	}
	return strings.TrimSpace(obj.Version), nil
}

type ghReleaseInfo struct {
	Tag       string
	HTMLURL   string
	AssetURL  string
	AssetName string
}

func fetchGitHubLatestRelease(ctx context.Context, owner, repo string) (ghReleaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("https://api.github.com/repos/%s/%s/releases?per_page=6", owner, repo), nil)
	if err != nil {
		return ghReleaseInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "StarHelm-StationProbe")
	resp, err := probeRegistryHTTPClient.Do(req)
	if err != nil {
		return ghReleaseInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ghReleaseInfo{}, fmt.Errorf("github status %d", resp.StatusCode)
	}
	var list []struct {
		TagName    string `json:"tag_name"`
		HTMLURL    string `json:"html_url"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&list); err != nil {
		return ghReleaseInfo{}, err
	}
	// Prefer first non-draft release (stable first if available, else newest prerelease like T3 Nightly)
	pickIdx := -1
	for i, r := range list {
		if r.Draft {
			continue
		}
		if pickIdx == -1 {
			pickIdx = i
		}
		if !r.Prerelease {
			pickIdx = i
			break
		}
	}
	if pickIdx == -1 {
		return ghReleaseInfo{}, errors.New("no release found")
	}
	r := list[pickIdx]
	info := ghReleaseInfo{Tag: strings.TrimSpace(r.TagName), HTMLURL: strings.TrimSpace(r.HTMLURL)}
	for _, a := range r.Assets {
		if matchesPlatformInstaller(a.Name) {
			info.AssetName = a.Name
			info.AssetURL = a.BrowserDownloadURL
			break
		}
	}
	return info, nil
}

func matchesPlatformInstaller(name string) bool {
	lo := strings.ToLower(strings.TrimSpace(name))
	if lo == "" || strings.HasSuffix(lo, ".blockmap") || strings.HasSuffix(lo, ".yml") || strings.HasSuffix(lo, ".yaml") || strings.HasSuffix(lo, ".sig") || strings.HasSuffix(lo, ".sha256") {
		return false
	}
	switch runtime.GOOS {
	case "windows":
		if !strings.HasSuffix(lo, ".exe") && !strings.HasSuffix(lo, ".msi") {
			return false
		}
		if runtime.GOARCH == "amd64" && (strings.Contains(lo, "arm64") || strings.Contains(lo, "aarch64")) {
			return false
		}
		if runtime.GOARCH == "arm64" && !strings.Contains(lo, "arm64") && !strings.Contains(lo, "aarch64") {
			return false
		}
		return true
	case "darwin":
		if !strings.HasSuffix(lo, ".dmg") {
			return false
		}
		if runtime.GOARCH == "arm64" && (strings.Contains(lo, "x64") || strings.Contains(lo, "amd64")) {
			return false
		}
		if runtime.GOARCH == "amd64" && (strings.Contains(lo, "arm64") || strings.Contains(lo, "aarch64")) {
			return false
		}
		return true
	default:
		return strings.HasSuffix(lo, ".appimage") || strings.HasSuffix(lo, ".deb")
	}
}

// InstallOrUpdateStation performs official CLI install/update or downloads the official desktop installer.
func (p *Prober) InstallOrUpdateStation(ctx context.Context, st domain.StationProbe, mode string) (StationActionResult, error) {
	isUpdate := strings.EqualFold(strings.TrimSpace(mode), "update")
	switch st.ID {
	case domain.StationClaude:
		if isUpdate && st.EffectivePath != "" && !strings.HasSuffix(strings.ToLower(st.EffectivePath), ".cmd") {
			uCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
			out, err := sysutil.RunHiddenCombinedOutput(uCtx, st.EffectivePath, []string{"update"}, "", nil)
			cancel()
			outStr := strings.TrimSpace(string(out))
			if err == nil && !strings.Contains(strings.ToLower(outStr), "package manager") {
				return StationActionResult{
					Message:     fallbackMsg(firstLine(outStr), "Claude Code 更新完成"),
					NeedReprobe: true,
				}, nil
			}
			if ctx.Err() != nil {
				return StationActionResult{}, ctx.Err()
			}
		}
		npmBin := resolveExecutable([]string{"npm.cmd", "npm.exe", "npm"})
		if npmBin == "" {
			return StationActionResult{
				Message: "本机未检测到 npm，已打开 Claude Code 官方安装说明页",
				OpenURL: "https://docs.anthropic.com/en/docs/claude-code/overview",
			}, nil
		}
		iCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
		defer cancel()
		out, err := sysutil.RunHiddenCombinedOutput(iCtx, npmBin, []string{"install", "-g", "@anthropic-ai/claude-code@latest"}, "", nil)
		if err != nil {
			detail := firstLine(string(out))
			return StationActionResult{}, fmt.Errorf("npm 安装/更新 Claude Code 失败: %v%s", err, suffixParen(detail))
		}
		verb := "安装"
		if isUpdate {
			verb = "更新"
		}
		return StationActionResult{
			Message:     fmt.Sprintf("Claude Code 已通过 npm %s到最新版本", verb),
			NeedReprobe: true,
		}, nil

	case domain.StationAgy:
		if isUpdate && st.EffectivePath != "" {
			uCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
			defer cancel()
			out, err := sysutil.RunHiddenCombinedOutput(uCtx, st.EffectivePath, []string{"update"}, "", nil)
			if err != nil {
				return StationActionResult{}, fmt.Errorf("Antigravity CLI 更新失败: %v%s", err, suffixParen(firstLine(string(out))))
			}
			return StationActionResult{
				Message:     fallbackMsg(firstLine(string(out)), "Antigravity CLI 已更新检查完成"),
				NeedReprobe: true,
			}, nil
		}
		return StationActionResult{
			Message: "已打开 Antigravity 官方页面，安装完成后点击「重新检测」即可启用",
			OpenURL: "https://antigravity.google",
		}, nil

	case domain.StationOrca, domain.StationT3Code:
		owner, repo, label := "stablyai", "orca", "Orca"
		if st.ID == domain.StationT3Code {
			owner, repo, label = "pingdotgg", "t3code", "T3 Code"
		}
		rel, err := fetchGitHubLatestRelease(ctx, owner, repo)
		if err != nil || rel.AssetURL == "" {
			url := fmt.Sprintf("https://github.com/%s/%s/releases", owner, repo)
			if rel.HTMLURL != "" {
				url = rel.HTMLURL
			}
			return StationActionResult{
				Message: fmt.Sprintf("已打开 %s 官方发布页，下载安装包完成安装后点击「重新检测」即可", label),
				OpenURL: url,
			}, nil
		}
		dst, dlErr := downloadStationInstaller(ctx, rel.AssetURL, rel.AssetName)
		if dlErr != nil {
			url := rel.HTMLURL
			if url == "" {
				url = fmt.Sprintf("https://github.com/%s/%s/releases", owner, repo)
			}
			return StationActionResult{
				Message: fmt.Sprintf("自动下载失败，已为你打开 %s 官方发布页手动下载", label),
				OpenURL: url,
			}, nil
		}
		verb := "安装"
		if isUpdate {
			verb = "更新"
		}
		return StationActionResult{
			Message:       fmt.Sprintf("已下载 %s %s 安装包并启动%s向导，完成后点击「重新检测」即可", label, rel.Tag, verb),
			InstallerPath: dst,
		}, nil

	case domain.StationCodex:
		lowPath := strings.ToLower(st.EffectivePath)
		if isUpdate && (strings.Contains(lowPath, "windowsapps") || strings.Contains(lowPath, ".app/")) {
			return StationActionResult{
				Message: "当前使用桌面端内置 Codex CLI，请通过应用商店或 Codex 桌面端更新（已打开官方页面）",
				OpenURL: "https://openai.com/codex",
			}, nil
		}
		npmBin := resolveExecutable([]string{"npm.cmd", "npm.exe", "npm"})
		if npmBin == "" {
			return StationActionResult{
				Message: "本机未检测到 npm，已打开 Codex 官方页面",
				OpenURL: "https://openai.com/codex",
			}, nil
		}
		iCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
		defer cancel()
		out, err := sysutil.RunHiddenCombinedOutput(iCtx, npmBin, []string{"install", "-g", "@openai/codex@latest"}, "", nil)
		if err != nil {
			return StationActionResult{}, fmt.Errorf("npm 安装/更新 Codex CLI 失败: %v%s", err, suffixParen(firstLine(string(out))))
		}
		verb := "安装"
		if isUpdate {
			verb = "更新"
		}
		return StationActionResult{
			Message:     fmt.Sprintf("Codex CLI 已通过 npm %s到最新版本", verb),
			NeedReprobe: true,
		}, nil

	case domain.StationCursor:
		if isUpdate && st.EffectivePath != "" {
			uCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
			defer cancel()
			var runExe string
			var runArgs []string
			if strings.HasSuffix(strings.ToLower(st.EffectivePath), ".js") {
				nodeName := "node"
				if runtime.GOOS == "windows" {
					nodeName = "node.exe"
				}
				nodeExe := filepath.Join(filepath.Dir(st.EffectivePath), nodeName)
				if !sysutil.IsExecutableFile(nodeExe) {
					nodeExe = resolveExecutable([]string{"node.exe", "node"})
				}
				if nodeExe == "" {
					return StationActionResult{}, errors.New("未找到运行 Cursor CLI 所需的 Node.js")
				}
				runExe = nodeExe
				runArgs = []string{st.EffectivePath, "update"}
			} else {
				runExe = st.EffectivePath
				runArgs = []string{"update"}
			}
			out, err := sysutil.RunHiddenCombinedOutput(uCtx, runExe, runArgs, "", nil)
			if err != nil {
				return StationActionResult{}, fmt.Errorf("Cursor CLI 更新失败: %v%s", err, suffixParen(firstLine(string(out))))
			}
			return StationActionResult{
				Message:     fallbackMsg(firstLine(string(out)), "Cursor CLI 更新完成"),
				NeedReprobe: true,
			}, nil
		}
		return StationActionResult{
			Message: "已打开 Cursor CLI 官方安装页面，安装并登录后点击「重新检测」即可",
			OpenURL: "https://cursor.com/cli",
		}, nil

	case domain.StationDeepSeekHarness:
		return StationActionResult{
			Message: "已打开 DeepSeek Harness 官方仓库，安装 dsh 后点击「重新检测」即可",
			OpenURL: "https://github.com/deepseek-ai/deepseek-harness",
		}, nil
	}
	return StationActionResult{}, fmt.Errorf("不支持的工位类型：%s", st.ID)
}

func sanitizeInstallerFilename(fileName string) (string, error) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(fileName), "\\", "/")
	safeName := path.Base(cleaned)
	if safeName == "" || safeName == "." || safeName == ".." || safeName == "/" {
		return "", errors.New("invalid installer filename")
	}
	if strings.ContainsAny(safeName, "<>:\"/\\|?*") {
		return "", errors.New("unsafe characters in installer filename")
	}
	for _, r := range safeName {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("control character in installer filename")
		}
	}
	if !matchesPlatformInstaller(safeName) {
		return "", errors.New("unsupported installer extension")
	}
	return safeName, nil
}

var trustedInstallerDomains = []string{
	"github.com",
	"githubusercontent.com",
	"npmjs.org",
	"anthropic.com",
	"claude.ai",
	"openai.com",
	"cursor.com",
	"cursor.sh",
	"stably.ai",
	"orca.so",
	"t3.gg",
	"ping.gg",
	"antigravity.google",
	"google.com",
	"googleapis.com",
	"aliyuncs.com",
	"aliyun.com",
	"dingtalk.com",
	"deepseek.com",
}

func isTrustedInstallerHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	for _, dom := range trustedInstallerDomains {
		if h == dom || strings.HasSuffix(h, "."+dom) {
			return true
		}
	}
	return false
}

func validateHTTPSURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return errors.New("installer URL must use https")
	}
	if !isTrustedInstallerHost(u.Hostname()) {
		return fmt.Errorf("untrusted installer download host: %s", u.Hostname())
	}
	return nil
}

func downloadStationInstaller(ctx context.Context, assetURL, fileName string) (string, error) {
	if err := validateHTTPSURL(assetURL); err != nil {
		return "", err
	}
	safeName, err := sanitizeInstallerFilename(fileName)
	if err != nil {
		return "", err
	}
	dir := filepath.Clean(filepath.Join(os.TempDir(), "starhelm-installers"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, safeName)
	if filepath.Dir(dst) != dir {
		return "", errors.New("installer destination escapes target directory")
	}
	dCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(dCtx, http.MethodGet, assetURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "StarHelm-StationInstaller")
	resp, err := probeInstallerHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download status %d", resp.StatusCode)
	}
	const maxSize int64 = 512 * 1024 * 1024
	if resp.ContentLength > maxSize {
		return "", fmt.Errorf("installer exceeds %d MiB limit", maxSize/(1024*1024))
	}
	f, err := os.CreateTemp(dir, safeName+".*.part")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_ = f.Chmod(0o755)
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxSize+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n > maxSize {
		_ = os.Remove(tmp)
		if n > maxSize {
			return "", fmt.Errorf("installer exceeds %d MiB limit", maxSize/(1024*1024))
		}
		if copyErr != nil {
			return "", copyErr
		}
		return "", closeErr
	}
	if resp.ContentLength > 0 && n != resp.ContentLength {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("installer download incomplete: got %d of %d bytes", n, resp.ContentLength)
	}
	_ = os.Remove(dst)
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

// isNewerStationVersion returns true iff latest parses as a strictly greater semver than current.
func isNewerStationVersion(current, latest string) bool {
	cNums, cOK := parseSemverParts(current)
	lNums, lOK := parseSemverParts(latest)
	if !cOK || !lOK {
		return false
	}
	for i := 0; i < 3; i++ {
		if lNums[i] != cNums[i] {
			return lNums[i] > cNums[i]
		}
	}
	return false
}

func parseSemverParts(raw string) ([3]int, bool) {
	var out [3]int
	m := semverRe.FindString(strings.TrimSpace(raw))
	if m == "" {
		return out, false
	}
	// Strip prerelease suffix before splitting numbers
	if idx := strings.IndexByte(m, '-'); idx >= 0 {
		m = m[:idx]
	}
	parts := strings.Split(m, ".")
	if len(parts) < 2 {
		return out, false
	}
	for i := 0; i < len(parts) && i < 3; i++ {
		v, err := strconv.Atoi(parts[i])
		if err != nil {
			return out, false
		}
		out[i] = v
	}
	return out, true
}

func fallbackMsg(s, def string) string {
	if strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return def
}

func suffixParen(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return "（" + strings.TrimSpace(s) + "）"
}
