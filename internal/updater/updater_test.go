package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/sysutil"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v0.2.0", "0.1.0", 1},
		{"0.1.0", "v0.1.0", 0},
		{"0.1.0-beta.1", "0.1.0", -1},
		{"1.0.0", "0.9.9", 1},
		{"0.1.10", "0.1.2", 1},
	}
	for _, tc := range cases {
		if got := CompareVersions(tc.a, tc.b); got != tc.want {
			t.Fatalf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSelectAssetPlatformModes(t *testing.T) {
	assets := []ghAsset{
		{Name: "StarHelm-v0.2.0-windows-amd64-setup.exe", BrowserDownloadURL: "https://github.com/fengzhangxian/StarHelm/releases/download/v0.2.0/StarHelm-v0.2.0-windows-amd64-setup.exe", Size: 100},
		{Name: "StarHelm-v0.2.0-windows-amd64-portable.zip", BrowserDownloadURL: "https://github.com/fengzhangxian/StarHelm/releases/download/v0.2.0/StarHelm-v0.2.0-windows-amd64-portable.zip", Size: 90},
		{Name: "StarHelm-v0.2.0-darwin-arm64.dmg", BrowserDownloadURL: "https://github.com/fengzhangxian/StarHelm/releases/download/v0.2.0/StarHelm-v0.2.0-darwin-arm64.dmg", Size: 80},
		{Name: "StarHelm-v0.2.0-darwin-arm64-portable.zip", BrowserDownloadURL: "https://github.com/fengzhangxian/StarHelm/releases/download/v0.2.0/StarHelm-v0.2.0-darwin-arm64-portable.zip", Size: 75},
		{Name: "checksums.txt", BrowserDownloadURL: "https://github.com/fengzhangxian/StarHelm/releases/download/v0.2.0/checksums.txt", Size: 10},
	}

	a, kind, csum := selectAsset(assets, "windows", "amd64", false)
	if a == nil || kind != "windows_setup" || csum == "" {
		t.Fatalf("win installed mismatch: a=%v kind=%s csum=%s", a, kind, csum)
	}
	a, kind, _ = selectAsset(assets, "windows", "amd64", true)
	if a == nil || kind != "windows_portable" {
		t.Fatalf("win portable mismatch: a=%v kind=%s", a, kind)
	}
	a, kind, _ = selectAsset(assets, "darwin", "arm64", false)
	if a == nil || kind != "macos_dmg" {
		t.Fatalf("mac dmg mismatch: a=%v kind=%s", a, kind)
	}
	a, kind, _ = selectAsset(assets, "darwin", "arm64", true)
	if a == nil || kind != "macos_portable" {
		t.Fatalf("mac portable mismatch: a=%v kind=%s", a, kind)
	}
}

func TestCheckAndChecksumParsing(t *testing.T) {
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, _ := zw.Create("StarHelm.exe")
	_, _ = fw.Write([]byte("FAKE-PE-BINARY"))
	_ = zw.Close()
	sum := sha256.Sum256(zipBuf.Bytes())
	sumHex := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/fengzhangxian/StarHelm/releases/latest":
			_ = json.NewEncoder(w).Encode(ghRelease{
				TagName:     "v0.2.0",
				Name:        "StarHelm v0.2.0",
				Body:        "### 新特性\n- 启动动画\n- 自动更新",
				HTMLURL:     "https://github.com/fengzhangxian/StarHelm/releases/tag/v0.2.0",
				PublishedAt: "2026-11-29T00:00:00Z",
				Assets: []ghAsset{
					{Name: "StarHelm-v0.2.0-windows-amd64-portable.zip", BrowserDownloadURL: srv.URL + "/dl/portable.zip", Size: int64(zipBuf.Len())},
					{Name: "checksums.txt", BrowserDownloadURL: srv.URL + "/dl/checksums.txt", Size: 120},
				},
			})
		case "/dl/portable.zip":
			_, _ = w.Write(zipBuf.Bytes())
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte(sumHex + "  StarHelm-v0.2.0-windows-amd64-portable.zip\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u := &Updater{
		apiBaseURL: srv.URL,
		repo:       "fengzhangxian/StarHelm",
		currentVer: "0.1.0",
		goos:       "windows",
		goarch:     "amd64",
		portable:   true,
		httpClient: srv.Client(),
	}
	res, err := u.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !res.HasUpdate || res.LatestVersion != "0.2.0" || res.InstallKind != "windows_portable" {
		t.Fatalf("unexpected CheckResult: %+v", res)
	}
	gotHash, err := u.downloadFile(context.Background(), res.AssetURL, filepath.Join(t.TempDir(), "portable.zip"), res.AssetSize, func(ProgressEvent) {})
	if err != nil {
		t.Fatalf("downloadFile failed: %v", err)
	}
	expHash, err := u.fetchExpectedChecksum(context.Background(), res.ChecksumURL, res.AssetName)
	if err != nil || expHash != sumHex || gotHash != sumHex {
		t.Fatalf("checksum verification failed: got=%s exp=%s want=%s err=%v", gotHash, expHash, sumHex, err)
	}

	// Verify zip extraction
	outExe := filepath.Join(t.TempDir(), "StarHelm.exe")
	tmpZip := filepath.Join(t.TempDir(), "in.zip")
	_ = os.WriteFile(tmpZip, zipBuf.Bytes(), 0o600)
	if err := extractSingleExeFromZip(tmpZip, outExe); err != nil {
		t.Fatalf("extractSingleExeFromZip: %v", err)
	}
	if b, err := os.ReadFile(outExe); err != nil || string(b) != "FAKE-PE-BINARY" {
		t.Fatalf("unexpected extracted exe: %q err=%v", string(b), err)
	}
	// Security regression: checksum lookup MUST fail closed on HTTP 404 or missing entry
	if _, err := u.fetchExpectedChecksum(context.Background(), srv.URL+"/dl/missing-checksums.txt", res.AssetName); err == nil {
		t.Fatalf("expected error on 404 checksums.txt")
	}
	if _, err := u.fetchExpectedChecksum(context.Background(), res.ChecksumURL, "NonExistentAsset.zip"); err == nil {
		t.Fatalf("expected error when asset is missing from checksums.txt")
	}
}

func TestResolveWindowsProxyURL(t *testing.T) {
	mkReq := func(rawURL string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatalf("NewRequest(%q): %v", rawURL, err)
		}
		return r
	}

	// Disabled proxy -> nil
	if got, err := resolveWindowsProxyURL(mkReq("https://api.github.com/repos/a/b"), 0, "127.0.0.1:7890", ""); err != nil || got != nil {
		t.Fatalf("expected nil when ProxyEnable=0, got %v err=%v", got, err)
	}

	// Simple single proxy address (Clash / FlClash / Mihomo style)
	got, err := resolveWindowsProxyURL(mkReq("https://api.github.com/repos/a/b"), 1, "127.0.0.1:7890", "localhost;127.*;10.*;<local>")
	if err != nil || got == nil || got.String() != "http://127.0.0.1:7890" {
		t.Fatalf("simple proxy mismatch: got=%v err=%v", got, err)
	}

	// Per-scheme mapping
	multi := "http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892"
	got, err = resolveWindowsProxyURL(mkReq("https://api.github.com/repos/a/b"), 1, multi, "")
	if err != nil || got == nil || got.String() != "http://127.0.0.1:7891" {
		t.Fatalf("https scheme proxy mismatch: got=%v err=%v", got, err)
	}
	got, err = resolveWindowsProxyURL(mkReq("http://example.com/a"), 1, multi, "")
	if err != nil || got == nil || got.String() != "http://127.0.0.1:7890" {
		t.Fatalf("http scheme proxy mismatch: got=%v err=%v", got, err)
	}

	// SOCKS-only mapping
	got, err = resolveWindowsProxyURL(mkReq("https://api.github.com/repos/a/b"), 1, "socks=127.0.0.1:1080", "")
	if err != nil || got == nil || got.String() != "socks5://127.0.0.1:1080" {
		t.Fatalf("socks proxy mismatch: got=%v err=%v", got, err)
	}

	// ProxyOverride bypass rules: localhost, 127.*, *.local, <local>
	ovr := "localhost;127.*;*.corp.local;<local>"
	for _, bypassURL := range []string{
		"http://localhost:8080/health",
		"http://127.0.0.1:9000/api",
		"https://git.corp.local/repo",
		"http://intranet/status",
	} {
		if p, err := resolveWindowsProxyURL(mkReq(bypassURL), 1, "127.0.0.1:7890", ovr); err != nil || p != nil {
			t.Fatalf("expected bypass for %s, got proxy=%v err=%v", bypassURL, p, err)
		}
	}
}

type flakyRoundTripper struct {
	failCount atomic.Int32
	base      http.RoundTripper
	failErr   error
}

func (f *flakyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.failCount.Add(-1) >= 0 {
		return nil, f.failErr
	}
	return f.base.RoundTrip(req)
}

func TestCheckCachedRetryAndFriendlyError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(ghRelease{
			TagName: "v0.2.5",
			Name:    "StarHelm v0.2.5",
			Body:    "Release notes",
			HTMLURL: "https://github.com/fengzhangxian/StarHelm/releases/tag/v0.2.5",
		})
	}))
	defer srv.Close()

	// 1. Transient first-attempt failure recovers cleanly on retry!
	flaky := &flakyRoundTripper{
		base:    srv.Client().Transport,
		failErr: errors.New(`dial tcp: lookup api.github.com: no such host`),
	}
	flaky.failCount.Store(1)

	u := &Updater{
		apiBaseURL: srv.URL,
		repo:       "fengzhangxian/StarHelm",
		currentVer: "0.2.0",
		goos:       "windows",
		goarch:     "amd64",
		cacheTTL:   60 * time.Second,
		httpClient: &http.Client{Transport: flaky, Timeout: 5 * time.Second},
	}

	if _, ok := u.LastCachedCheck(); ok {
		t.Fatalf("expected empty cache initially")
	}
	res1, err := u.CheckCached(context.Background(), false)
	if err != nil {
		t.Fatalf("expected retry to recover CheckCached, got err=%v", err)
	}
	if !res1.HasUpdate || res1.LatestVersion != "0.2.5" || hits.Load() != 1 {
		t.Fatalf("unexpected res1=%+v hits=%d", res1, hits.Load())
	}

	// 2. Subsequent CheckCached(false) within TTL uses cache (no extra HTTP hit).
	res2, err := u.CheckCached(context.Background(), false)
	if err != nil || res2.LatestVersion != "0.2.5" || hits.Load() != 1 {
		t.Fatalf("expected cache hit with hits=1, got res2=%+v hits=%d err=%v", res2, hits.Load(), err)
	}
	if cached, ok := u.LastCachedCheck(); !ok || cached.LatestVersion != "0.2.5" {
		t.Fatalf("LastCachedCheck mismatch: ok=%v res=%+v", ok, cached)
	}

	// 3. CheckCached(true) forces refresh.
	if _, err := u.CheckCached(context.Background(), true); err != nil || hits.Load() != 2 {
		t.Fatalf("expected forceRefresh to hit server (hits=2), got hits=%d err=%v", hits.Load(), err)
	}

	// 4. Persistent DNS failure returns friendly Chinese error without raw Go stack noise.
	flaky.failCount.Store(5)
	_, dnsErr := u.Check(context.Background())
	if dnsErr == nil {
		t.Fatalf("expected error on persistent DNS failure")
	}
	if !strings.Contains(dnsErr.Error(), "系统代理") || strings.Contains(dnsErr.Error(), "dial tcp") {
		t.Fatalf("expected friendly Chinese DNS error message, got: %q", dnsErr.Error())
	}
}

func TestWindowsPortableSwapScriptSafetyAndRollback(t *testing.T) {
	launchArgs := extractPortableRelaunchArgs([]string{"--autostart", "--data-dir", `C:\Users\me\data dir`, "--wait-relaunch", "--no-autostart-sync", "--mcp"})
	if len(launchArgs) != 3 || launchArgs[0] != "--data-dir" || launchArgs[1] != `C:\Users\me\data dir` || launchArgs[2] != "--no-autostart-sync" {
		t.Fatalf("unexpected preserved relaunch args: %#v", launchArgs)
	}

	script := buildWindowsPortableSwapScript(4242, `C:\Apps\StarHelm.exe`, `C:\Apps\StarHelm.exe.new`, launchArgs)
	// 1. Bounded waitloop (max 60 iterations)
	if !strings.Contains(script, "set wait_tries=0") || !strings.Contains(script, "if %wait_tries% GEQ 60 goto waitdone") {
		t.Fatalf("expected bounded 60-iter waitloop in script:\n%s", script)
	}
	// 2. Never delete .old when StarHelm.exe is missing (guard must precede del .old)
	guardIdx := strings.Index(script, `if not exist "C:\Apps\StarHelm.exe" goto backupdone`)
	delOldIdx := strings.Index(script, `if exist "C:\Apps\StarHelm.exe.old" del /f /q "C:\Apps\StarHelm.exe.old"`)
	if guardIdx < 0 || delOldIdx < 0 || guardIdx > delOldIdx {
		t.Fatalf("expected StarHelm.exe existence guard before deleting .old in script:\n%s", script)
	}
	// 3. Rollback restores .old -> StarHelm.exe if move .new fails after retries
	if !strings.Contains(script, ":rollback") || !strings.Contains(script, `if not exist "C:\Apps\StarHelm.exe" if exist "C:\Apps\StarHelm.exe.old" move /y "C:\Apps\StarHelm.exe.old" "C:\Apps\StarHelm.exe"`) {
		t.Fatalf("expected rollback handler in script:\n%s", script)
	}
	// 4. Clean up .old ONLY after StarHelm.exe is verified present
	if !strings.Contains(script, ":swapped") || !strings.Contains(script, `if exist "C:\Apps\StarHelm.exe" if exist "C:\Apps\StarHelm.exe.old" del /f /q "C:\Apps\StarHelm.exe.old"`) {
		t.Fatalf("expected post-swap .old cleanup guarded by StarHelm.exe existence:\n%s", script)
	}
	// 5. Preserve --data-dir and --no-autostart-sync on relaunch
	if !strings.Contains(script, `start "" "C:\Apps\StarHelm.exe" "--data-dir" "C:\Users\me\data dir" "--no-autostart-sync"`) {
		t.Fatalf("expected preserved launch args in start line:\n%s", script)
	}
}

func TestDownloadAndInstallFailClosedWithoutChecksumAndReuseCache(t *testing.T) {
	var releaseHits atomic.Int32
	var assetHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/fengzhangxian/StarHelm/releases/latest":
			releaseHits.Add(1)
			_ = json.NewEncoder(w).Encode(ghRelease{
				TagName: "v0.9.0",
				Name:    "StarHelm v0.9.0",
				HTMLURL: "https://github.com/fengzhangxian/StarHelm/releases/tag/v0.9.0",
				Assets: []ghAsset{
					{Name: "StarHelm-v0.9.0-windows-amd64-setup.exe", BrowserDownloadURL: srv.URL + "/dl/setup.exe", Size: 16},
				},
			})
		case "/dl/setup.exe":
			assetHits.Add(1)
			_, _ = w.Write([]byte("0123456789abcdef"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u := &Updater{
		apiBaseURL: srv.URL,
		repo:       "fengzhangxian/StarHelm",
		currentVer: "0.1.0",
		goos:       "windows",
		goarch:     "amd64",
		portable:   false,
		cacheTTL:   60 * time.Second,
		httpClient: srv.Client(),
	}
	// Prime CheckCached first; DownloadAndInstall must reuse cache (no second GitHub API call)
	// and fail CLOSED because ChecksumURL == "".
	if _, err := u.CheckCached(context.Background(), false); err != nil {
		t.Fatalf("CheckCached failed: %v", err)
	}
	if _, err := u.DownloadAndInstall(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "checksums.txt") {
		t.Fatalf("expected fail-closed checksums.txt error, got err=%v", err)
	}
	if releaseHits.Load() != 1 {
		t.Fatalf("expected DownloadAndInstall to reuse cached CheckResult (1 API hit), got %d", releaseHits.Load())
	}
	if assetHits.Load() != 0 {
		t.Fatalf("expected fail-closed check to abort before downloading asset, got %d hits", assetHits.Load())
	}
}

func TestDownloadFileRejectsContentLengthMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Claim 1024 bytes via Content-Length, write only 10 bytes, then hijack/close prematurely.
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("short-body"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer srv.Close()

	u := &Updater{
		apiBaseURL: srv.URL,
		currentVer: "0.1.0",
		httpClient: srv.Client(),
	}
	dst := filepath.Join(t.TempDir(), "truncated.zip")
	if _, err := u.downloadFile(context.Background(), srv.URL+"/truncated.zip", dst, 1024, func(ProgressEvent) {}); err == nil {
		t.Fatalf("expected error on truncated download / Content-Length mismatch")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("expected dst file not to be created on truncated download")
	}
}

func TestPruneStaleUpdateDirs(t *testing.T) {
	root := t.TempDir()
	oldDir := filepath.Join(root, "v0.1.0")
	keepDir := filepath.Join(root, "v0.2.0")
	freshDir := filepath.Join(root, "v0.1.9")
	otherDir := filepath.Join(root, "misc")
	for _, d := range []string{oldDir, keepDir, freshDir, otherDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	staleTime := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(oldDir, staleTime, staleTime)
	_ = os.Chtimes(keepDir, staleTime, staleTime)
	_ = os.Chtimes(otherDir, staleTime, staleTime)

	pruneStaleUpdateDirs(root, "v0.2.0", 24*time.Hour)

	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale v0.1.0 dir to be pruned")
	}
	for _, preserved := range []string{keepDir, freshDir, otherDir} {
		if _, err := os.Stat(preserved); err != nil {
			t.Fatalf("expected %s to be preserved, got err=%v", preserved, err)
		}
	}
}

func TestDownloadAndInstallForVersionBypassesStaleCache(t *testing.T) {
	var hits atomic.Int32
	var latestTag atomic.Value
	latestTag.Store("v0.1.0")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		tag := latestTag.Load().(string)
		_ = json.NewEncoder(w).Encode(ghRelease{
			TagName: tag,
			Name:    "StarHelm " + tag,
			HTMLURL: "https://github.com/fengzhangxian/StarHelm/releases/tag/" + tag,
		})
	}))
	defer srv.Close()

	u := &Updater{
		apiBaseURL: srv.URL,
		repo:       "fengzhangxian/StarHelm",
		currentVer: "0.1.0",
		goos:       "windows",
		goarch:     "amd64",
		cacheTTL:   60 * time.Second,
		httpClient: srv.Client(),
	}

	// 1. Seed 60s cache with no update (v0.1.0 == currentVer).
	chk0, err := u.CheckCached(context.Background(), false)
	if err != nil || chk0.HasUpdate || hits.Load() != 1 {
		t.Fatalf("initial CheckCached mismatch: chk=%+v err=%v hits=%d", chk0, err, hits.Load())
	}

	// 2. Server publishes v0.2.0 within the 60s cache window; DownloadAndInstallForVersion
	// MUST bypass the stale !HasUpdate cache and discover v0.2.0 (failing on browser_only assets,
	// not returning a silent no-op).
	latestTag.Store("v0.2.0")
	_, err = u.DownloadAndInstallForVersion(context.Background(), "v0.2.0", nil)
	if err == nil || !strings.Contains(err.Error(), "未找到适配当前系统架构的安装包") {
		t.Fatalf("expected browser_only error after fresh check for v0.2.0, got err=%v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected stale !HasUpdate cache to be refreshed (hits=2), got %d", hits.Load())
	}
	cached, ok := u.LastCachedCheck()
	if !ok || cached.LatestVersion != "0.2.0" || !cached.HasUpdate {
		t.Fatalf("expected cache updated to v0.2.0, got ok=%v chk=%+v", ok, cached)
	}

	// 3. Requesting targetVersion v0.3.0 when cache only has v0.2.0 MUST also force a fresh check.
	latestTag.Store("v0.3.0")
	_, err = u.DownloadAndInstallForVersion(context.Background(), "v0.3.0", nil)
	if err == nil || !strings.Contains(err.Error(), "未找到适配当前系统架构的安装包") {
		t.Fatalf("expected browser_only error after fresh check for v0.3.0, got err=%v", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected lagging cache (0.2.0 < 0.3.0) to force refresh (hits=3), got %d", hits.Load())
	}
	cached, _ = u.LastCachedCheck()
	if cached.LatestVersion != "0.3.0" {
		t.Fatalf("expected cache updated to 0.3.0, got %+v", cached)
	}

	// 4. Requesting targetVersion v0.3.0 when cache already has v0.3.0 with HasUpdate=true reuses cache.
	_, err = u.DownloadAndInstallForVersion(context.Background(), "v0.3.0", nil)
	if err == nil || !strings.Contains(err.Error(), "未找到适配当前系统架构的安装包") {
		t.Fatalf("expected browser_only error from fresh v0.3.0 cache, got err=%v", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected matching v0.3.0 cache to be reused (hits=3), got %d", hits.Load())
	}
}

func TestDownloadAndInstallForVersionRejectsInvalidAssetNames(t *testing.T) {
	var dlHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dlHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	badNames := []string{"..", "a/..", "../..", ".", "", "   "}
	for _, bad := range badNames {
		u := &Updater{
			apiBaseURL: srv.URL,
			repo:       "fengzhangxian/StarHelm",
			currentVer: "0.1.0",
			goos:       "windows",
			goarch:     "amd64",
			portable:   true,
			cacheTTL:   60 * time.Second,
			httpClient: srv.Client(),
		}
		u.storeCheckCache(CheckResult{
			CurrentVersion: "0.1.0",
			LatestVersion:  "0.2.0",
			HasUpdate:      true,
			InstallKind:    "windows_portable",
			AssetName:      bad,
			AssetURL:       srv.URL + "/dl/asset.zip",
			ChecksumURL:    srv.URL + "/dl/checksums.txt",
		})
		_, err := u.DownloadAndInstallForVersion(context.Background(), "0.2.0", nil)
		if err == nil || !strings.Contains(err.Error(), "非法更新文件名") {
			t.Fatalf("AssetName=%q: expected 非法更新文件名 error, got err=%v", bad, err)
		}
	}
	if dlHits.Load() != 0 {
		t.Fatalf("expected zero download requests for invalid AssetName, got %d", dlHits.Load())
	}
}

func TestBuildWindowsSwapCmdLineAndExecution(t *testing.T) {
	// 1. Pure formatting checks (run on all OSes).
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "spaces_amp_parens",
			in:   `C:\Users\R&D (1)\Temp\swap.cmd`,
			want: `cmd.exe /d /s /c ""C:\Users\R&D (1)\Temp\swap.cmd""`,
		},
		{
			name: "metachars_and_percent",
			in:   `C:\Users\R&D (1)^a,b;c\100%Temp\swap.cmd`,
			want: `cmd.exe /d /s /c ""C:\Users\R&D (1)^a,b;c\100%%Temp\swap.cmd""`,
		},
		{
			name: "strips_crlf_and_quotes",
			in:   "C:\\Temp\\bad\"\r\n&whoami.cmd",
			want: `cmd.exe /d /s /c ""C:\Temp\bad&whoami.cmd""`,
		},
	}
	for _, tc := range cases {
		if got := buildWindowsSwapCmdLine(tc.in); got != tc.want {
			t.Fatalf("%s: buildWindowsSwapCmdLine(%q) =\n  got:  %s\n  want: %s", tc.name, tc.in, got, tc.want)
		}
	}

	// 2. Real end-to-end execution on Windows inside a directory with spaces, '&', and '()'.
	if runtime.GOOS != "windows" {
		return
	}
	specialDir := filepath.Join(t.TempDir(), "R&D (1)")
	if err := os.MkdirAll(specialDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q): %v", specialDir, err)
	}
	scriptPath := filepath.Join(specialDir, "swap.cmd")
	markerPath := filepath.Join(specialDir, "marker.txt")
	scriptBody := "@echo off\r\necho swap-ok>\"%~dp0marker.txt\"\r\n"
	if err := os.WriteFile(scriptPath, []byte(scriptBody), 0o600); err != nil {
		t.Fatalf("WriteFile(%q): %v", scriptPath, err)
	}

	cmd := exec.Command("cmd.exe")
	sysutil.HideCmdWindowNoConsole(cmd)
	setWindowsSwapCmdLine(cmd, buildWindowsSwapCmdLine(scriptPath))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cmd.exe failed for %q: err=%v output=%q", scriptPath, err, string(out))
	}
	gotBytes, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("expected marker file %q to be created by swap.cmd: %v", markerPath, err)
	}
	if strings.TrimSpace(string(gotBytes)) != "swap-ok" {
		t.Fatalf("unexpected marker contents: %q", string(gotBytes))
	}
}
