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
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
