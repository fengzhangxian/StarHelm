package scheduler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestWave30_InlineImageSSRFGuard(t *testing.T) {
	// 1. Direct IP classification check: loopback, link-local/metadata, multicast, unspecified,
	//    and IPv4-mapped IPv6 variants MUST be blocked; RFC1918 intranet and public IPs MUST be allowed.
	blockedAddrs := []string{
		"127.0.0.1",
		"127.255.255.254",
		"::1",
		"::ffff:127.0.0.1",
		"169.254.169.254",
		"169.254.0.1",
		"::ffff:169.254.169.254",
		"fe80::1",
		"224.0.0.1",
		"ff02::1",
		"0.0.0.0",
		"::",
		"::ffff:0.0.0.0",
	}
	for _, raw := range blockedAddrs {
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			t.Fatalf("ParseAddr(%q): %v", raw, err)
		}
		if !isBlockedInlineImageAddr(addr) {
			t.Fatalf("expected %s to be blocked by SSRF guard", raw)
		}
	}
	if !isBlockedInlineImageAddr(netip.Addr{}) {
		t.Fatalf("expected invalid netip.Addr{} to be blocked")
	}

	allowedAddrs := []string{
		"10.0.0.1",
		"172.16.10.20",
		"192.168.1.50",
		"93.184.216.34",
		"2606:2800:220:1:248:1893:25c8:1946",
	}
	for _, raw := range allowedAddrs {
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			t.Fatalf("ParseAddr(%q): %v", raw, err)
		}
		if isBlockedInlineImageAddr(addr) {
			t.Fatalf("expected %s (RFC1918/public) to be allowed by SSRF guard", raw)
		}
	}

	// 2. Dial-time guard blocks loopback/metadata/unspecified directly (even bypassing URL check).
	ctx := context.Background()
	for _, target := range []string{
		"127.0.0.1:80",
		"[::1]:80",
		"169.254.169.254:80",
		"[::ffff:127.0.0.1]:80",
		"[::ffff:169.254.169.254]:80",
		"0.0.0.0:80",
		"[fe80::1]:80",
	} {
		conn, err := inlineImageSafeDialContext(ctx, "tcp", target)
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(err, errBlockedInlineImageTarget) {
			t.Fatalf("expected inlineImageSafeDialContext(%q) to return errBlockedInlineImageTarget, got %v", target, err)
		}
	}

	// 3. fetchStandaloneInlineImageURL blocks loopback, IPv6 loopback, cloud metadata, and invalid schemes.
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	for _, blockedURL := range []string{
		"http://127.0.0.1/secret.png",
		"http://127.0.0.1:8080/secret.png",
		"http://[::1]/secret.png",
		"http://[::1]:8080/secret.png",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::ffff:127.0.0.1]/secret.png",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://localhost/secret.png",
		"file:///etc/passwd",
	} {
		if _, err := sched.fetchStandaloneInlineImageURL(ctx, blockedURL, true); err == nil {
			t.Fatalf("expected fetchStandaloneInlineImageURL(%q) to be blocked, got nil error", blockedURL)
		}
	}

	// 4. Redirects to loopback / metadata / bad schemes / >5 hops MUST be blocked by CheckRedirect.
	redirectTargets := []struct {
		name     string
		location string
	}{
		{"ipv4-loopback", "http://127.0.0.1:9999/internal.png"},
		{"ipv6-loopback", "http://[::1]:9999/internal.png"},
		{"cloud-metadata", "http://169.254.169.254/latest/meta-data/iam/security-credentials/"},
		{"ipv4-mapped-metadata", "http://[::ffff:169.254.169.254]/latest/meta-data/"},
		{"file-scheme", "file:///etc/passwd"},
		{"empty-host", "http:///missing-host.png"},
	}
	for _, tc := range redirectTargets {
		t.Run("redirect_"+tc.name, func(t *testing.T) {
			var targetHit atomic.Int32
			sched.inlineImageClient = &http.Client{
				CheckRedirect: inlineImageCheckRedirect,
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if req.URL.Host == "cdn.example.com" {
						return &http.Response{
							StatusCode: http.StatusFound,
							Header:     http.Header{"Location": []string{tc.location}},
							Body:       io.NopCloser(strings.NewReader("")),
							Request:    req,
						}, nil
					}
					targetHit.Add(1)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"image/png"}},
						Body:       io.NopCloser(bytes.NewReader([]byte("should-never-be-fetched"))),
						Request:    req,
					}, nil
				}),
			}
			_, err := sched.fetchStandaloneInlineImageURL(ctx, "https://cdn.example.com/redir-"+tc.name, true)
			if err == nil {
				t.Fatalf("expected redirect to %q to be blocked", tc.location)
			}
			if targetHit.Load() != 0 {
				t.Fatalf("redirect target %q must never be contacted", tc.location)
			}
		})
	}

	// 5. Redirect hop cap: >5 hops must fail; 5 hops must succeed.
	t.Run("redirect_hop_limit", func(t *testing.T) {
		svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="8" height="8"><rect width="8" height="8"/></svg>`)
		sched.inlineImageClient = &http.Client{
			CheckRedirect: inlineImageCheckRedirect,
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/hop0":
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://cdn.example.com/hop1"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				case "/hop1":
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://cdn.example.com/hop2"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				case "/hop2":
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://cdn.example.com/hop3"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				case "/hop3":
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://cdn.example.com/hop4"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				case "/hop4":
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://cdn.example.com/hop5"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				case "/hop5":
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://cdn.example.com/hop6"}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				default:
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"image/svg+xml"}}, Body: io.NopCloser(bytes.NewReader(svgBytes)), Request: req}, nil
				}
			}),
		}
		if _, err := sched.fetchStandaloneInlineImageURL(ctx, "https://cdn.example.com/hop0", true); err == nil {
			t.Fatalf("expected 6 redirect hops to be rejected")
		}
		// Starting at /hop1 takes 5 redirects (/hop1 -> /hop2 -> /hop3 -> /hop4 -> /hop5 -> /hop6), which is <= 5 hops.
		res, err := sched.fetchStandaloneInlineImageURL(ctx, "https://cdn.example.com/hop1", true)
		if err != nil {
			t.Fatalf("expected 5 redirect hops to succeed, got %v", err)
		}
		if res["mimeType"] != "image/svg+xml" {
			t.Fatalf("expected image/svg+xml after 5 hops, got %q", res["mimeType"])
		}
	})
}

func TestWave30_InlineImageExtensionlessSVGGIFCacheHit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	svgBytes := []byte(`<?xml version="1.0" encoding="UTF-8"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><circle cx="8" cy="8" r="6"/></svg>`)
	// Minimal valid GIF89a 1x1 image
	gifBytes := []byte{
		'G', 'I', 'F', '8', '9', 'a',
		0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00,
		0x00, 0x00, 0x00, 0xFF, 0xFF, 0xFF,
		0x21, 0xF9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00,
		0x2C, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00,
		0x02, 0x02, 0x44, 0x01, 0x00, 0x3B,
	}

	var svgFetches atomic.Int32
	var gifFetches atomic.Int32
	sched.inlineImageClient = &http.Client{
		CheckRedirect: inlineImageCheckRedirect,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/cdn/asset/svg-no-ext":
				svgFetches.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
					Body:       io.NopCloser(bytes.NewReader(svgBytes)),
					Request:    req,
				}, nil
			case "/cdn/asset/gif-no-ext":
				gifFetches.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
					Body:       io.NopCloser(bytes.NewReader(gifBytes)),
					Request:    req,
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Body:       io.NopCloser(strings.NewReader("not found")),
					Request:    req,
				}, nil
			}
		}),
	}

	// Extensionless SVG: first load (miss) + second load (cache hit) MUST preserve image/svg+xml.
	svgURL := "https://cdn.example.com/cdn/asset/svg-no-ext"
	resSVG1, err := sched.fetchStandaloneInlineImageURL(ctx, svgURL, true)
	if err != nil {
		t.Fatalf("svg first load failed: %v", err)
	}
	if resSVG1["mimeType"] != "image/svg+xml" || !strings.HasPrefix(resSVG1["dataUrl"], "data:image/svg+xml;base64,") {
		t.Fatalf("svg first load unexpected mime/dataUrl: mime=%q dataUrl=%q", resSVG1["mimeType"], resSVG1["dataUrl"])
	}
	if !strings.HasSuffix(resSVG1["localPath"], ".img") {
		t.Fatalf("expected extensionless URL cached as .img, got %q", resSVG1["localPath"])
	}

	resSVG2, err := sched.fetchStandaloneInlineImageURL(ctx, svgURL, true)
	if err != nil {
		t.Fatalf("svg cache hit failed: %v", err)
	}
	if svgFetches.Load() != 1 {
		t.Fatalf("expected exactly 1 HTTP fetch for svg (second load must hit disk cache), got %d", svgFetches.Load())
	}
	if resSVG2["mimeType"] != "image/svg+xml" || !strings.HasPrefix(resSVG2["dataUrl"], "data:image/svg+xml;base64,") {
		t.Fatalf("svg cache hit lost image/svg+xml MIME: mime=%q dataUrl=%q", resSVG2["mimeType"], resSVG2["dataUrl"])
	}

	// Extensionless GIF: first load (miss) + second load (cache hit) MUST preserve image/gif.
	gifURL := "https://cdn.example.com/cdn/asset/gif-no-ext"
	resGIF1, err := sched.fetchStandaloneInlineImageURL(ctx, gifURL, true)
	if err != nil {
		t.Fatalf("gif first load failed: %v", err)
	}
	if resGIF1["mimeType"] != "image/gif" || !strings.HasPrefix(resGIF1["dataUrl"], "data:image/gif;base64,") {
		t.Fatalf("gif first load unexpected mime/dataUrl: mime=%q dataUrl=%q", resGIF1["mimeType"], resGIF1["dataUrl"])
	}
	if !strings.HasSuffix(resGIF1["localPath"], ".img") {
		t.Fatalf("expected extensionless URL cached as .img, got %q", resGIF1["localPath"])
	}

	resGIF2, err := sched.fetchStandaloneInlineImageURL(ctx, gifURL, true)
	if err != nil {
		t.Fatalf("gif cache hit failed: %v", err)
	}
	if gifFetches.Load() != 1 {
		t.Fatalf("expected exactly 1 HTTP fetch for gif (second load must hit disk cache), got %d", gifFetches.Load())
	}
	if resGIF2["mimeType"] != "image/gif" || !strings.HasPrefix(resGIF2["dataUrl"], "data:image/gif;base64,") {
		t.Fatalf("gif cache hit lost image/gif MIME: mime=%q dataUrl=%q", resGIF2["mimeType"], resGIF2["dataUrl"])
	}

	// Verify atomic write left no stray temporary files in thumb-cache.
	entries, err := os.ReadDir(filepath.Join(st.RootDir(), "thumb-cache"))
	if err != nil {
		t.Fatalf("ReadDir thumb-cache: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("unexpected leftover temp file in thumb-cache: %s", entry.Name())
		}
	}
}
