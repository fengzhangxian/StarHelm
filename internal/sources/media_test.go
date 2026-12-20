package sources

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"starhelm/internal/domain"
)

func enablePrivateMediaDownloadsForTest(t *testing.T) {
	t.Helper()
	prev := allowPrivateMediaDownloadsForTest.Swap(true)
	t.Cleanup(func() {
		allowPrivateMediaDownloadsForTest.Store(prev)
	})
}

type mediaRoundTripFunc func(*http.Request) (*http.Response, error)

func (f mediaRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestExtractEmbeddedMediaAndDownload(t *testing.T) {
	// 1. Yunxiao HTML JSON description with embedded screenshot and file ID
	rawYX := `{"htmlValue":"<p>测试环境截图：</p><img src=\"https://oss.example.com/files/abcdef0123456789abcdef0123456789/test-screen.png?Expires=123\" alt=\"测试环境截图.png\" data-file-id=\"abcdef0123456789abcdef0123456789\" /><p>方案文档：[demo-优化方案.md](https://oss.example.com/docs/demo-plan.md)</p>"}`
	media := ExtractEmbeddedMedia(rawYX, "yunxiao")
	if len(media) < 1 {
		t.Fatalf("expected embedded media from Yunxiao HTML, got %d", len(media))
	}
	if media[0].Kind != "image" || media[0].RemoteID != "abcdef0123456789abcdef0123456789" {
		t.Fatalf("unexpected first media: %+v", media[0])
	}

	// 2. Markdown image & file links
	md := "请看截图：![告警图](https://cdn.example.com/img/alert.png)\n详细文档：[方案文档.pdf](https://cdn.example.com/doc/spec.pdf)"
	mdMedia := ExtractEmbeddedMedia(md, "dida365")
	if len(mdMedia) != 2 || mdMedia[0].Kind != "image" || mdMedia[1].Kind != "file" || mdMedia[1].Name != "方案文档.pdf" {
		t.Fatalf("unexpected markdown media: %+v", mdMedia)
	}

	// 3. MergeSourceMedia preserves cached LocalPath
	merged := MergeSourceMedia(
		[]domain.SourceMedia{{ID: "m1", Name: "a.png", Kind: "image", RemoteID: "r1", LocalPath: `C:\cache\a.png`}},
		[]domain.SourceMedia{{ID: "m1", Name: "a.png", Kind: "image", RemoteID: "r1", RemoteURL: "https://new.url/a.png"}},
	)
	if len(merged) != 1 || merged[0].LocalPath != `C:\cache\a.png` || merged[0].RemoteURL != "https://new.url/a.png" {
		t.Fatalf("unexpected merged media: %+v", merged)
	}

	// 4. DownloadMediaFile atomic download
	enablePrivateMediaDownloadsForTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4})
	}))
	defer srv.Close()

	dir := t.TempDir()
	localPath, sz, mt, err := DownloadMediaFile(context.Background(), srv.URL+"/shot.png", "shot.png", "", dir)
	if err != nil {
		t.Fatalf("DownloadMediaFile failed: %v", err)
	}
	if sz != 12 || !strings.HasPrefix(mt, "image/png") || filepath.Dir(localPath) != dir {
		t.Fatalf("unexpected download result: path=%s sz=%d mt=%s", localPath, sz, mt)
	}
	if _, err := os.Stat(localPath); err != nil {
		t.Fatalf("downloaded file missing: %v", err)
	}

	// 5. Real Yunxiao fileIdentifier= URL extraction & auth-gate detection
	fiURL := "https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=890538ab171d42187ce471040c"
	if got := ExtractYunxiaoFileID(fiURL); got != "890538ab171d42187ce471040c" {
		t.Fatalf("expected fileIdentifier extraction, got %q", got)
	}
	if !IsYunxiaoAuthGateURL(fiURL) {
		t.Fatalf("expected IsYunxiaoAuthGateURL=true for fileIdentifier URL")
	}
	fiMedia := ExtractEmbeddedMedia(`<p><img src="`+fiURL+`" /></p>`, "yunxiao")
	if len(fiMedia) != 1 || fiMedia[0].RemoteID != "890538ab171d42187ce471040c" || !fiMedia[0].Inline {
		t.Fatalf("expected Inline=true & RemoteID from fileIdentifier HTML img, got %+v", fiMedia)
	}
	// 6. cleanRichDescription keeps inline <img> in exact original text position as Markdown ![alt](url)
	cleaned := cleanRichDescription(`{"htmlValue":"<p>预期结果：</p><p>测试环境截图：</p><img src=\"` + fiURL + `\" alt=\"测试截图.png\" /><p>实际结果：生产无数据</p>"}`)
	wantIdx1 := strings.Index(cleaned, "测试环境截图：")
	wantIdx2 := strings.Index(cleaned, "![测试截图.png]("+fiURL+")")
	wantIdx3 := strings.Index(cleaned, "实际结果：生产无数据")
	if !(wantIdx1 >= 0 && wantIdx2 > wantIdx1 && wantIdx3 > wantIdx2) {
		t.Fatalf("inline image position not preserved: %q", cleaned)
	}
}

func TestExtractAndMergeYunxiaoMembers(t *testing.T) {
	wi := map[string]any{
		"assignedTo": map[string]any{"id": "6a7ac6bddfcb465c20a097bb", "name": "张工"},
		"creator":    map[string]any{"id": "6ad833ccb35b66ae73f4daa4", "name": "keyman"},
		"verifier":   map[string]any{"id": "6ad833ccb35b66ae73f4daa4", "name": "keyman"},
		"modifier":   map[string]any{"id": "691c536e22061217a21985ff", "name": "李婷婷"},
		"participants": []any{
			map[string]any{"id": "6551bc9044c44519acfec2b6", "name": "陈念鹏"},
		},
	}
	extracted := extractYunxiaoWorkitemMembers(wi)
	merged := MergeMemberOptions(
		[]domain.TaskMemberOption{{ID: "keyman", Name: "keyman", Role: "提出人"}},
		extracted,
		[]domain.TaskMemberOption{{ID: "我", Name: "我"}, {ID: "693785e91a2f30e9eb839233", Name: "邵德", Role: "本项目成员"}},
	)
	if len(merged) != 5 {
		t.Fatalf("expected 5 unique members (excluding '我'), got %d: %+v", len(merged), merged)
	}
	// Bare-name ID for keyman must be upgraded to real Yunxiao user ID while keeping priority position
	if merged[0].Name != "keyman" || merged[0].ID != "6ad833ccb35b66ae73f4daa4" || merged[0].Role != "提出人" {
		t.Fatalf("expected keyman ID upgraded and role kept, got %+v", merged[0])
	}
}

func TestForwardedChatMediaOuterMsgIDAndTruncatedTokenCleanup(t *testing.T) {
	outerMID := "msgOuterGroupFwd123=="
	innerMID := "msgInnerDM456=="
	resID := "@lQDPKH5UB7goRvHNBQDNAk-w2Che1rM_rWgK3d3i2b5KAA"
	objs := []map[string]any{
		{
			"messageId":      outerMID,
			"conversationId": "cidGroup1==",
			"resourceRefs": []any{
				map[string]any{
					"resourceId":     resID,
					"resourceIdType": "mediaId",
					"download": map[string]any{
						"arguments": map[string]any{
							"message-id":           innerMID,
							"open-conversation-id": "cidPrivateDM==",
							"resource-id":          resID,
							"type":                 "mediaId",
						},
					},
				},
			},
		},
	}
	exact := map[string]dtResourceOwnerHit{}
	clean := map[string]dtResourceOwnerHit{}
	indexDingTalkOwnerMessages(objs, exact, clean)
	hit, ok := exact[resID]
	if !ok || hit.MsgID != innerMID || hit.OuterMsgID != outerMID {
		t.Fatalf("expected MsgID=%q OuterMsgID=%q, got %+v (ok=%v)", innerMID, outerMID, hit, ok)
	}

	// Verify CleanDingTalkTextLinks removes dangling truncated `[图片消息](mediaId=...` when complete token exists
	raw := "[图片消息](mediaId=$iwEcAqNqcGcDAQTRDAAF0RAABrC1S6rXuX... [图片消息](mediaId=$iwEcAqNqcGcDAQTRDAAF0RAABrC1S6rXuX_full_id)"
	cleaned := CleanDingTalkTextLinks(raw)
	if cleaned != "[图片消息](mediaId=$iwEcAqNqcGcDAQTRDAAF0RAABrC1S6rXuX_full_id)" {
		t.Fatalf("expected dangling truncated mediaId token removed, got %q", cleaned)
	}
}

func TestDownloadMediaFileSSRFAndRedirectGuard(t *testing.T) {
	// Ensure default fail-closed SSRF mode for this test.
	prevAllow := allowPrivateMediaDownloadsForTest.Swap(false)
	t.Cleanup(func() { allowPrivateMediaDownloadsForTest.Store(prevAllow) })

	// 1. Direct loopback (127.0.0.1) and cloud metadata (169.254.169.254) are blocked without writing any file.
	var loopbackHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		loopbackHits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	}))
	defer srv.Close()

	blockedURLs := []string{
		srv.URL + "/shot.png",
		"http://127.0.0.1:8080/internal.png",
		"http://[::1]:8080/internal.png",
		"http://localhost:8080/internal.png",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/secret.png",
		"http://172.16.0.1/secret.png",
		"http://192.168.1.1/secret.png",
		"http://100.64.0.1/cgnat.png",
		"http://0.1.2.3/unspecified.png",
		"http://[fc00::1]/ula.png",
		"file:///etc/passwd",
	}
	for _, rawURL := range blockedURLs {
		dir := t.TempDir()
		if _, _, _, err := DownloadMediaFile(context.Background(), rawURL, "blocked.png", "", dir); err == nil {
			t.Fatalf("expected DownloadMediaFile(%q) to be blocked, got nil error", rawURL)
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			t.Fatalf("ReadDir(%s): %v", dir, readErr)
		}
		if len(entries) != 0 {
			t.Fatalf("blocked DownloadMediaFile(%q) must not write any files, found %d", rawURL, len(entries))
		}
	}
	if loopbackHits.Load() != 0 {
		t.Fatalf("expected loopback server never to be contacted, got %d hits", loopbackHits.Load())
	}

	// 2. Public/redirecting URL -> loopback 302 redirect (and metadata / >5 hops) is blocked without writing any file.
	origTransport := mediaHTTPClient.Transport
	t.Cleanup(func() { mediaHTTPClient.Transport = origTransport })

	var redirectTargetHits atomic.Int32
	mediaHTTPClient.Transport = mediaRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "cdn.example.com" {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{srv.URL + "/secret.png"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		}
		redirectTargetHits.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader([]byte{0x89, 'P', 'N', 'G'})),
			Request:    req,
		}, nil
	})
	redirDir := t.TempDir()
	if _, _, _, err := DownloadMediaFile(context.Background(), "https://cdn.example.com/start.png", "start.png", "", redirDir); err == nil {
		t.Fatalf("expected 302 redirect to loopback to be blocked")
	}
	if redirectTargetHits.Load() != 0 {
		t.Fatalf("redirect target must never be contacted, got %d hits", redirectTargetHits.Load())
	}
	if entries, _ := os.ReadDir(redirDir); len(entries) != 0 {
		t.Fatalf("blocked redirect must not write any file, found %d", len(entries))
	}

	// 3. Authorization & Cookie headers are stripped on cross-host (or scheme-change) redirects.
	var receivedAuth, receivedCookie string
	mediaHTTPClient.Transport = mediaRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "api.dida365.com":
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://files.othercdn.example/payload.png"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		case "files.othercdn.example":
			receivedAuth = req.Header.Get("Authorization")
			receivedCookie = req.Header.Get("Cookie")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"image/png"}},
				Body:       io.NopCloser(bytes.NewReader([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})),
				Request:    req,
			}, nil
		default:
			t.Fatalf("unexpected host: %s", req.URL.Host)
			return nil, nil
		}
	})
	authDir := t.TempDir()
	if _, _, _, err := DownloadMediaFile(context.Background(), "https://api.dida365.com/att/1", "att.png", "secret-token-123", authDir); err != nil {
		t.Fatalf("expected valid public cross-host redirect to succeed, got %v", err)
	}
	if receivedAuth != "" {
		t.Fatalf("expected Authorization header stripped on cross-host redirect, got %q", receivedAuth)
	}
	if receivedCookie != "" {
		t.Fatalf("expected Cookie header stripped on cross-host redirect, got %q", receivedCookie)
	}

	// Direct mediaCheckRedirect check for Cookie stripping on cross-host & scheme downgrade, and preservation on same-origin.
	origURL, _ := url.Parse("https://api.dida365.com/a")
	crossHostURL, _ := url.Parse("https://sub.dida365.com/b")
	downgradeURL, _ := url.Parse("http://api.dida365.com/a")
	sameOriginURL, _ := url.Parse("https://api.dida365.com/b")

	for _, tc := range []struct {
		name       string
		target     *url.URL
		wantStripped bool
	}{
		{"cross-host", crossHostURL, true},
		{"scheme-downgrade", downgradeURL, true},
		{"same-origin", sameOriginURL, false},
	} {
		req := &http.Request{
			URL: tc.target,
			Header: http.Header{
				"Authorization": []string{"Bearer tok"},
				"Cookie":        []string{"sid=xyz"},
			},
		}
		via := []*http.Request{{URL: origURL}}
		if err := mediaCheckRedirect(req, via); err != nil {
			t.Fatalf("mediaCheckRedirect(%s) unexpected error: %v", tc.name, err)
		}
		if tc.wantStripped {
			if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
				t.Fatalf("%s: expected Authorization & Cookie stripped, got auth=%q cookie=%q", tc.name, req.Header.Get("Authorization"), req.Header.Get("Cookie"))
			}
		} else {
			if req.Header.Get("Authorization") != "Bearer tok" || req.Header.Get("Cookie") != "sid=xyz" {
				t.Fatalf("%s: expected headers preserved on same-origin redirect", tc.name)
			}
		}
	}

	// 4. 198.18.0.1 fake-IP (Clash/Mihomo/FlClash TUN range) MUST NOT be classified as blocked.
	for _, allowed := range []string{"198.18.0.1", "198.19.255.254", "8.8.8.8", "2606:4700:4700::1111"} {
		addr := netip.MustParseAddr(allowed)
		if isBlockedMediaIP(addr) {
			t.Fatalf("expected %s NOT to be blocked by isBlockedMediaIP", allowed)
		}
	}
	for _, blocked := range []string{
		"127.0.0.1", "::1", "0.0.0.0", "0.1.2.3", "::",
		"169.254.169.254", "fe80::1",
		"10.0.0.1", "172.16.0.1", "192.168.1.1",
		"fc00::1", "fd12:3456::1",
		"100.64.0.1", "224.0.0.1", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254",
	} {
		addr := netip.MustParseAddr(blocked)
		if !isBlockedMediaIP(addr) {
			t.Fatalf("expected %s to be blocked by isBlockedMediaIP", blocked)
		}
	}
}
