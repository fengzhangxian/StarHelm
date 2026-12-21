package mailbox

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"starhelm/internal/domain"
)

func TestWave51WebDAVListHandlesEmptyAndMalformedContentLength(t *testing.T) {
	const multistatusXML = `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>/dav/spaces/sp-w51/ops/</d:href>
    <d:propstat>
      <d:prop>
        <d:resourcetype><d:collection/></d:resourcetype>
        <d:getcontentlength/>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
    <d:propstat>
      <d:prop>
        <d:getcontentlength/>
        <d:getetag/>
      </d:prop>
      <d:status>HTTP/1.1 404 Not Found</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>/dav/spaces/sp-w51/ops/empty-len.enc</d:href>
    <d:propstat>
      <d:prop>
        <d:resourcetype/>
        <d:getcontentlength/>
        <d:getetag>"etag-empty"</d:getetag>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>/dav/spaces/sp-w51/ops/valid-len.enc</d:href>
    <d:propstat>
      <d:prop>
        <d:resourcetype/>
        <d:getcontentlength> 2048 </d:getcontentlength>
        <d:getetag>W/"etag-valid"</d:getetag>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>/dav/spaces/sp-w51/ops/bad-len.enc</d:href>
    <d:propstat>
      <d:prop>
        <d:resourcetype/>
        <d:getcontentlength>invalid-int</d:getcontentlength>
        <d:getetag>"etag-bad"</d:getetag>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(multistatusXML))
	}))
	defer srv.Close()

	mb := NewWebDAVMailbox(srv.URL+"/dav", "sp-w51", "u", "p")
	objs, err := mb.List(context.Background(), "ops")
	if err != nil {
		t.Fatalf("WebDAV List failed on RFC 4918 empty/malformed getcontentlength: %v", err)
	}
	if len(objs) != 3 {
		t.Fatalf("expected 3 objects, got %d: %+v", len(objs), objs)
	}

	byKey := make(map[string]MailboxObject, len(objs))
	for _, o := range objs {
		byKey[o.Key] = o
	}
	if got := byKey["ops/empty-len.enc"]; got.Size != 0 || got.ETag != "etag-empty" {
		t.Fatalf("unexpected empty-len.enc: %+v", got)
	}
	if got := byKey["ops/valid-len.enc"]; got.Size != 2048 || got.ETag != `W/"etag-valid"` {
		t.Fatalf("unexpected valid-len.enc: %+v", got)
	}
	if got := byKey["ops/bad-len.enc"]; got.Size != 0 || got.ETag != "etag-bad" {
		t.Fatalf("unexpected bad-len.enc: %+v", got)
	}
}

func TestWave51FormatRelayIfMatch(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{`""`, ""},
		{"*", "*"},
		{"  *  ", "*"},
		{`W/"abc"`, `W/"abc"`},
		{`w/"abc"`, `W/"abc"`},
		{`W/abc`, `W/"abc"`},
		{`W/""`, ""},
		{`"strong-1"`, `"strong-1"`},
		{`strong-1`, `"strong-1"`},
		{`  "trimmed"  `, `"trimmed"`},
	}
	for _, tc := range cases {
		if got := formatRelayIfMatch(tc.in); got != tc.want {
			t.Errorf("formatRelayIfMatch(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestWave51RelayMailboxETagHeadersAndNormalization(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	var (
		lastMethod      string
		lastIfMatch     string
		lastIfNoneMatch string
		nextETag        string
		initETag        string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastIfMatch = r.Header.Get("If-Match")
		lastIfNoneMatch = r.Header.Get("If-None-Match")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/sync/spaces/sp-w51/init" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"etag":       initETag,
				"quotaBytes": 1024 * 1024,
			})
			return
		}
		if r.Method == http.MethodPut {
			if nextETag != "" {
				w.Header().Set("ETag", nextETag)
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	mb := NewRelayMailbox(srv.URL, "sp-w51", priv)
	defer mb.Close()
	ctx := context.Background()

	// 1. InitSpace normalizes weak and strong ETags consistently.
	initETag = `w/"init-weak"`
	gotInit, _, err := mb.InitSpace(ctx, domain.SyncSpaceGroup{}, "")
	if err != nil {
		t.Fatalf("InitSpace weak: %v", err)
	}
	if gotInit != `W/"init-weak"` {
		t.Fatalf("InitSpace weak etag = %q, want %q", gotInit, `W/"init-weak"`)
	}
	initETag = `"init-strong"`
	gotInit, _, err = mb.InitSpace(ctx, domain.SyncSpaceGroup{}, "")
	if err != nil {
		t.Fatalf("InitSpace strong: %v", err)
	}
	if gotInit != "init-strong" {
		t.Fatalf("InitSpace strong etag = %q, want %q", gotInit, "init-strong")
	}

	// 2. PutWithOptions with weak ETag must send exact If-Match: W/"v1" and normalize returned weak ETag.
	nextETag = `w/"v2"`
	gotETag, err := mb.PutWithOptions(ctx, "leases/k1", []byte("data"), `W/"v1"`, true, PutOptions{})
	if err != nil {
		t.Fatalf("PutWithOptions weak: %v", err)
	}
	if lastMethod != http.MethodPut || lastIfMatch != `W/"v1"` || lastIfNoneMatch != "" {
		t.Fatalf("unexpected weak PUT headers: method=%q If-Match=%q If-None-Match=%q", lastMethod, lastIfMatch, lastIfNoneMatch)
	}
	if gotETag != `W/"v2"` {
		t.Fatalf("PutWithOptions returned ETag = %q, want %q", gotETag, `W/"v2"`)
	}

	// 3. PutWithOptions with wildcard "*" sends If-Match: *.
	nextETag = `"strong-v3"`
	gotETag, err = mb.PutWithOptions(ctx, "leases/k1", []byte("data2"), "*", true, PutOptions{})
	if err != nil {
		t.Fatalf("PutWithOptions wildcard: %v", err)
	}
	if lastIfMatch != "*" || lastIfNoneMatch != "" {
		t.Fatalf("unexpected wildcard PUT headers: If-Match=%q If-None-Match=%q", lastIfMatch, lastIfNoneMatch)
	}
	if gotETag != "strong-v3" {
		t.Fatalf("PutWithOptions strong ETag = %q, want %q", gotETag, "strong-v3")
	}

	// 4. PutWithOptions with strong unquoted ETag quotes it cleanly.
	nextETag = `"strong-v4"`
	_, err = mb.PutWithOptions(ctx, "leases/k1", []byte("data3"), "strong-v3", true, PutOptions{})
	if err != nil {
		t.Fatalf("PutWithOptions strong: %v", err)
	}
	if lastIfMatch != `"strong-v3"` {
		t.Fatalf("unexpected strong PUT If-Match=%q, want %q", lastIfMatch, `"strong-v3"`)
	}

	// 5. PutWithOptions with empty ETag sends If-None-Match: *.
	_, err = mb.PutWithOptions(ctx, "leases/k2", []byte("init"), "", true, PutOptions{})
	if err != nil {
		t.Fatalf("PutWithOptions create-only: %v", err)
	}
	if lastIfMatch != "" || lastIfNoneMatch != "*" {
		t.Fatalf("unexpected create-only PUT headers: If-Match=%q If-None-Match=%q", lastIfMatch, lastIfNoneMatch)
	}

	// 6. Delete formats weak, wildcard, strong, and empty ETags properly.
	for _, tc := range []struct {
		etag string
		want string
	}{
		{`W/"v2"`, `W/"v2"`},
		{`w/"v2"`, `W/"v2"`},
		{"*", "*"},
		{`"strong-v4"`, `"strong-v4"`},
		{`strong-v4`, `"strong-v4"`},
		{"", ""},
	} {
		if err := mb.Delete(ctx, "leases/k1", tc.etag); err != nil {
			t.Fatalf("Delete(%q): %v", tc.etag, err)
		}
		if lastMethod != http.MethodDelete || lastIfMatch != tc.want {
			t.Fatalf("Delete(%q): If-Match=%q, want %q", tc.etag, lastIfMatch, tc.want)
		}
	}
}
