package sources

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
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
	dwsInstallInFlight atomic.Bool
)

// ManagedDWSPath returns StarHelm's own app-managed dws binary path.
func ManagedDWSPath(dataRoot string) string {
	root := strings.TrimSpace(dataRoot)
	if root == "" {
		if runtime.GOOS == "windows" {
			if local := os.Getenv("LOCALAPPDATA"); local != "" {
				root = filepath.Join(local, "StarHelm")
			}
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			root = filepath.Join(home, "Library", "Application Support", "StarHelm")
		}
	}
	if root == "" {
		return ""
	}
	binName := "dws"
	if runtime.GOOS == "windows" {
		binName = "dws.exe"
	}
	return filepath.Join(root, "bin", binName)
}

// BundledDWSCandidates returns sibling paths next to StarHelm.exe for zero-download portable distribution.
func BundledDWSCandidates() []string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return nil
	}
	dir := filepath.Dir(exe)
	return []string{
		filepath.Join(dir, "tools", "dws.exe"),
		filepath.Join(dir, "dws.exe"),
	}
}

// DWSInstallResult describes a completed automated dws binary installation.
type DWSInstallResult struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Source  string `json:"source"`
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

	arch := runtime.GOARCH
	if arch != "arm64" {
		arch = "amd64"
	}
	wantAsset := fmt.Sprintf("dws-windows-%s.zip", arch)

	var dlURL, tag, srcName string
	var lastErr error
	metaCli := &http.Client{Timeout: 15 * time.Second}
	for _, src := range dwsReleaseAPIs {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.url, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "StarHelm-Desktop/1.0")
		req.Header.Set("Accept", "application/json")
		resp, err := metaCli.Do(req)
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
		for _, a := range rel.Assets {
			if strings.EqualFold(strings.TrimSpace(a.Name), wantAsset) && strings.TrimSpace(a.BrowserDownloadURL) != "" {
				dlURL = strings.TrimSpace(a.BrowserDownloadURL)
				tag = strings.TrimSpace(rel.TagName)
				srcName = src.name
				break
			}
		}
		if dlURL != "" {
			break
		}
		lastErr = fmt.Errorf("%s 未找到安装包 %s", src.name, wantAsset)
	}
	if dlURL == "" {
		return DWSInstallResult{}, fmt.Errorf("获取 dws 官方下载地址失败: %v", lastErr)
	}

	dlCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		return DWSInstallResult{}, err
	}
	req.Header.Set("User-Agent", "StarHelm-Desktop/1.0")
	dlCli := &http.Client{Timeout: 180 * time.Second}
	resp, err := dlCli.Do(req)
	if err != nil {
		return DWSInstallResult{}, fmt.Errorf("下载 dws 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return DWSInstallResult{}, fmt.Errorf("下载 dws 失败: HTTP %d", resp.StatusCode)
	}

	zf, err := os.CreateTemp(filepath.Dir(target), "dws-*.download.zip")
	if err != nil {
		return DWSInstallResult{}, err
	}
	tmpZip := zf.Name()
	defer os.Remove(tmpZip)
	if _, err := io.Copy(zf, io.LimitReader(resp.Body, 160<<20)); err != nil {
		zf.Close()
		return DWSInstallResult{}, fmt.Errorf("写入下载包失败: %w", err)
	}
	if err := zf.Close(); err != nil {
		return DWSInstallResult{}, err
	}

	if err := extractDWSFromZip(tmpZip, target); err != nil {
		return DWSInstallResult{}, err
	}

	// Verify the extracted binary runs cleanly and invalidate probe cache
	InvalidateDWSProbeCache()
	ver := tag
	vCtx, vCancel := context.WithTimeout(ctx, 8*time.Second)
	defer vCancel()
	cmd := exec.CommandContext(vCtx, target, "--version")
	sysutil.HideCmdWindow(cmd)
	if out, err := cmd.CombinedOutput(); err == nil {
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

func extractDWSFromZip(zipPath, targetExe string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("解压 dws 安装包失败: %w", err)
	}
	defer zr.Close()

	var exeFile *zip.File
	for _, f := range zr.File {
		base := strings.ToLower(filepath.Base(f.Name))
		if !f.FileInfo().IsDir() && base == "dws.exe" {
			exeFile = f
			break
		}
	}
	if exeFile == nil {
		return errors.New("下载的压缩包内未找到 dws.exe")
	}

	rc, err := exeFile.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	out, err := os.CreateTemp(filepath.Dir(targetExe), "dws-*.exe.tmp")
	if err != nil {
		return err
	}
	tmpExe := out.Name()
	if _, err := io.Copy(out, io.LimitReader(rc, 160<<20)); err != nil {
		out.Close()
		_ = os.Remove(tmpExe)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpExe)
		return err
	}
	_ = os.Remove(targetExe)
	if err := os.Rename(tmpExe, targetExe); err != nil {
		_ = os.Remove(tmpExe)
		return fmt.Errorf("替换 dws.exe 失败: %w", err)
	}
	return nil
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
	bin := FindDWSBinary(cfg.DWSPath)
	if bin == "" {
		return errors.New("未检测到 dws 组件，请先点击「一键下载安装 dws」")
	}
	if !dwsLoginInFlight.CompareAndSwap(false, true) {
		return errors.New("钉钉扫码授权正在进行中，请在已打开的浏览器页面完成扫码确认")
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}

	go func() {
		defer dwsLoginInFlight.Store(false)
		lCtx, cancel := context.WithTimeout(parentCtx, 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(lCtx, bin, "auth", "login", "--recommend")
		sysutil.HideCmdWindow(cmd)
		out, err := cmd.CombinedOutput()
		if parentCtx.Err() != nil {
			return
		}
		InvalidateDWSProbeCache()
		st := ProbeDWS(parentCtx, cfg)
		if err != nil && !st.Ready {
			msg := parseDWSErrorHint(string(out), err)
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
