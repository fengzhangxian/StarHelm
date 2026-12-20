package mailbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebDAVMultiPropstatAndWeakETag(t *testing.T) {
	ctx := context.Background()
	var lastPutIfMatch string
	var lastDeleteIfMatch string
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>/dav/spaces/sp1/ops/chunk1.enc</d:href>
    <d:propstat>
      <d:prop>
        <d:getcontentlength>1234</d:getcontentlength>
        <d:getetag>W/"weak-etag-1"</d:getetag>
        <d:getlastmodified>Mon, 02 Jan 2026 15:04:05 GMT</d:getlastmodified>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
    <d:propstat>
      <d:prop>
        <d:resourcetype/>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`))
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			w.Header().Set("ETag", `W/"weak-etag-1"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("payload-bytes"))
		case http.MethodPut:
			mu.Lock()
			lastPutIfMatch = r.Header.Get("If-Match")
			mu.Unlock()
			w.Header().Set("ETag", `W/"weak-etag-2"`)
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			mu.Lock()
			lastDeleteIfMatch = r.Header.Get("If-Match")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	mb := NewWebDAVMailbox(srv.URL+"/dav", "sp1", "", "")
	objs, err := mb.List(ctx, "ops")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(objs) != 1 {
		t.Fatalf("expected 1 object, got %d", len(objs))
	}
	if objs[0].Size != 1234 {
		t.Fatalf("multi-propstat clobbered Size: got %d, want 1234", objs[0].Size)
	}
	if objs[0].ETag != `W/"weak-etag-1"` {
		t.Fatalf("weak ETag mangled in PROPFIND: got %q, want %q", objs[0].ETag, `W/"weak-etag-1"`)
	}
	if objs[0].ModTime.IsZero() {
		t.Fatalf("multi-propstat clobbered ModTime")
	}

	_, gotETag, err := mb.Get(ctx, "ops/chunk1.enc")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if gotETag != `W/"weak-etag-1"` {
		t.Fatalf("weak ETag mangled in GET: got %q", gotETag)
	}

	newETag, err := mb.PutIfMatch(ctx, "ops/chunk1.enc", []byte("updated"), gotETag)
	if err != nil {
		t.Fatalf("PutIfMatch: %v", err)
	}
	if newETag != `W/"weak-etag-2"` {
		t.Fatalf("weak ETag mangled in PUT response: got %q", newETag)
	}
	mu.Lock()
	putHdr := lastPutIfMatch
	mu.Unlock()
	if putHdr != `W/"weak-etag-1"` {
		t.Fatalf("PUT If-Match malformed: got %q, want %q", putHdr, `W/"weak-etag-1"`)
	}

	if err := mb.Delete(ctx, "ops/chunk1.enc", newETag); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	mu.Lock()
	delHdr := lastDeleteIfMatch
	mu.Unlock()
	if delHdr != `W/"weak-etag-2"` {
		t.Fatalf("DELETE If-Match malformed: got %q, want %q", delHdr, `W/"weak-etag-2"`)
	}

	// Verify strong ETags still strip/wrap outer quotes cleanly.
	if got := normalizeWebDAVETag(`"strong-abc"`); got != "strong-abc" {
		t.Fatalf("normalizeWebDAVETag strong = %q", got)
	}
	if got := formatWebDAVIfMatch("strong-abc"); got != `"strong-abc"` {
		t.Fatalf("formatWebDAVIfMatch strong = %q", got)
	}
}

func TestWebDAVPut409InvalidatesKnownDirsAndRetries(t *testing.T) {
	ctx := context.Background()
	var mkcolCount atomic.Int32
	var putCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "MKCOL":
			mkcolCount.Add(1)
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			n := putCount.Add(1)
			if n == 2 {
				// Simulate directory deleted on server after first PUT cached knownDirs!
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.Header().Set("ETag", `"e1"`)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	mb := NewWebDAVMailbox(srv.URL+"/dav", "sp1", "", "")
	if _, err := mb.Put(ctx, "hosts/h1/ops/a.enc", []byte("1")); err != nil {
		t.Fatalf("first Put: %v", err)
	}
	mkcolAfterFirst := mkcolCount.Load()

	// Second PUT gets 409 Conflict, must invalidate knownDirs, re-run MKCOL, and succeed!
	if _, err := mb.Put(ctx, "hosts/h1/ops/b.enc", []byte("2")); err != nil {
		t.Fatalf("second Put (409 retry): %v", err)
	}
	if putCount.Load() != 3 {
		t.Fatalf("expected 3 total PUT attempts (1 + 409 + retry), got %d", putCount.Load())
	}
	if mkcolCount.Load() <= mkcolAfterFirst {
		t.Fatalf("expected MKCOL re-run after 409 invalidation: before=%d after=%d", mkcolAfterFirst, mkcolCount.Load())
	}
}

func TestWebDAVDepth1ParallelBFSAndMaxDirsFailClosed(t *testing.T) {
	ctx := context.Background()

	// 1. Parallel Depth:1 BFS across 18 subdirs with simulated latency verifies concurrency and completeness.
	var inFlight atomic.Int32
	var maxConcurrent atomic.Int32
	const numDirs = 18

	srvParallel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Depth") == "infinity" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		cur := inFlight.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		inFlight.Add(-1)

		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		p := strings.TrimSuffix(r.URL.Path, "/")
		if p == "/dav/spaces/sp1/hosts" {
			var sb strings.Builder
			sb.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">`)
			for i := 0; i < numDirs; i++ {
				sb.WriteString(fmt.Sprintf(`<d:response><d:href>/dav/spaces/sp1/hosts/h%02d/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, i))
			}
			sb.WriteString(`</d:multistatus>`)
			_, _ = w.Write([]byte(sb.String()))
			return
		}
		base := strings.TrimPrefix(p, "/dav/spaces/sp1/")
		_, _ = w.Write([]byte(fmt.Sprintf(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/spaces/sp1/%s/f.enc</d:href><d:propstat><d:prop><d:getcontentlength>42</d:getcontentlength><d:getetag>"t1"</d:getetag></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, base)))
	}))
	defer srvParallel.Close()

	mb := NewWebDAVMailbox(srvParallel.URL+"/dav", "sp1", "", "")
	objs, err := mb.List(ctx, "hosts")
	if err != nil {
		t.Fatalf("parallel Depth:1 List: %v", err)
	}
	if len(objs) != numDirs {
		t.Fatalf("expected %d files, got %d", numDirs, len(objs))
	}
	if maxConcurrent.Load() < 2 {
		t.Fatalf("expected parallel Depth:1 BFS concurrency >=2, got %d", maxConcurrent.Load())
	}

	// 2. Exceeding maxDirs (512) MUST fail closed with an explicit error!
	srvOverflow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Depth") == "infinity" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		var sb strings.Builder
		sb.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">`)
		for i := 0; i < 520; i++ {
			sb.WriteString(fmt.Sprintf(`<d:response><d:href>/dav/spaces/sp1/hosts/d%04d/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, i))
		}
		sb.WriteString(`</d:multistatus>`)
		_, _ = w.Write([]byte(sb.String()))
	}))
	defer srvOverflow.Close()

	mbOverflow := NewWebDAVMailbox(srvOverflow.URL+"/dav", "sp1", "", "")
	if _, err := mbOverflow.List(ctx, "hosts"); err == nil || !strings.Contains(err.Error(), "directory limit") {
		t.Fatalf("expected fail-closed directory limit error, got err=%v", err)
	}
}
