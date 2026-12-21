package relay

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"starhelm/internal/domain"
)

func TestWave52ETagMatchesStrongUnit(t *testing.T) {
	cases := []struct {
		name      string
		headerVal string
		etag      string
		want      bool
	}{
		{"exact_quoted", `"abc123"`, "abc123", true},
		{"exact_unquoted", `abc123`, "abc123", true},
		{"target_quoted", `"abc123"`, `"abc123"`, true},
		{"wildcard_exists", "*", "abc123", true},
		{"wildcard_missing", "*", "", false},
		{"empty_header", "", "abc123", false},
		{"empty_etag", `"abc123"`, "", false},
		{"weak_upper_quoted", `W/"abc123"`, "abc123", false},
		{"weak_lower_quoted", `w/"abc123"`, "abc123", false},
		{"weak_upper_unquoted", `W/abc123`, "abc123", false},
		{"weak_lower_unquoted", `w/abc123`, "abc123", false},
		{"weak_target", `"abc123"`, `W/"abc123"`, false},
		{"comma_list_match", `"deadbeef", "abc123", "cafebabe"`, "abc123", true},
		{"comma_list_weak_only", `W/"abc123", "other"`, "abc123", false},
		{"comma_list_weak_then_strong", `W/"abc123", "abc123"`, "abc123", true},
		{"comma_list_no_match", `"aaa", "bbb"`, "abc123", false},
		{"malformed_unclosed_quote", `"abc123`, "abc123", false},
		{"inner_whitespace_no_match", `" abc123 "`, "abc123", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := etagMatchesStrong(tc.headerVal, tc.etag)
			if got != tc.want {
				t.Fatalf("etagMatchesStrong(%q, %q) = %v, want %v", tc.headerVal, tc.etag, got, tc.want)
			}
		})
	}
}

func TestWave52SyncPreconditionsRFC9110StrongIfMatchAndMultiIfNoneMatch(t *testing.T) {
	env := newSyncTestEnv(t, "adm-wave52-etag", time.Minute)
	if err := env.srv.syncStore.SetRegistrationMode(RegistrationModeOpen); err != nil {
		t.Fatalf("SetRegistrationMode: %v", err)
	}
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	if _, err := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); err != nil {
		t.Fatalf("InitSpace: %v", err)
	}

	objPath := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/ops/w52_etag.bin"

	// 1. If-Match: * on missing object -> 412 Precondition Failed.
	resp, raw := env.signedReq(desk, http.MethodPut, objPath, []byte("v1"), map[string]string{
		"If-Match": "*",
	}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("PUT missing object with If-Match:* expected 412, got %d %s", resp.StatusCode, raw)
	}

	// 2. Create object -> 200 OK.
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("v1"), map[string]string{
		"If-None-Match": "*",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initial PUT expected 200, got %d %s", resp.StatusCode, raw)
	}
	etag1 := resp.Header.Get("ETag")
	if etag1 == "" {
		t.Fatalf("expected non-empty ETag header")
	}

	// 3. PUT with weak If-Match W/"..." and w/"..." -> 412 (RLock precheck fast path).
	for _, weakHdr := range []string{"W/" + etag1, "w/" + etag1} {
		resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("v2-weak"), map[string]string{
			"If-Match": weakHdr,
		}, nil, "")
		if resp.StatusCode != http.StatusPreconditionFailed {
			t.Fatalf("PUT with weak If-Match=%s expected 412, got %d %s", weakHdr, resp.StatusCode, raw)
		}
	}

	// 4. PUT with If-Match: * on existing object -> 200 OK.
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("v2"), map[string]string{
		"If-Match": "*",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT existing object with If-Match:* expected 200, got %d %s", resp.StatusCode, raw)
	}
	etag2 := resp.Header.Get("ETag")

	// 5. PUT with multi-value If-Match list containing matching strong ETag -> 200 OK.
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("v3"), map[string]string{
		"If-Match": `"stale-a", ` + etag2 + `, "stale-b"`,
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT with comma-separated strong If-Match expected 200, got %d %s", resp.StatusCode, raw)
	}
	etag3 := resp.Header.Get("ETag")

	// 6. PUT with If-None-Match comma-separated list containing matching ETag -> 412 Precondition Failed.
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("v4-blocked"), map[string]string{
		"If-None-Match": `"other-1", ` + etag3 + `, "other-2"`,
	}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("PUT with matching multi-value If-None-Match expected 412, got %d %s", resp.StatusCode, raw)
	}

	// 7. Also exercise handleSyncPutObject's own write-lock path (bypassing precheckSyncPutRLocked by clearing objectsLoaded).
	entry := env.srv.syncStore.getSpace(spaceID)
	entry.mu.Lock()
	entry.objectsLoaded = false
	entry.mu.Unlock()

	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("v4-weak-slowpath"), map[string]string{
		"If-Match": "W/" + etag3,
	}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("PUT write-lock path with weak If-Match expected 412, got %d %s", resp.StatusCode, raw)
	}

	entry.mu.Lock()
	entry.objectsLoaded = false
	entry.mu.Unlock()
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("v4-inm-slowpath"), map[string]string{
		"If-None-Match": `"miss", ` + etag3,
	}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("PUT write-lock path with multi-value If-None-Match expected 412, got %d %s", resp.StatusCode, raw)
	}

	// 8. PUT with non-matching multi-value If-None-Match -> 200 OK.
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("v4"), map[string]string{
		"If-None-Match": `"miss-1", "miss-2"`,
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT with non-matching multi-value If-None-Match expected 200, got %d %s", resp.StatusCode, raw)
	}
	etag4 := resp.Header.Get("ETag")

	// 9. DELETE with weak If-Match -> 412 Precondition Failed.
	resp, raw = env.signedReq(desk, http.MethodDelete, objPath, nil, map[string]string{
		"If-Match": "W/" + etag4,
	}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("DELETE with weak If-Match expected 412, got %d %s", resp.StatusCode, raw)
	}

	// 10. DELETE with comma-separated strong If-Match -> 204 No Content.
	resp, raw = env.signedReq(desk, http.MethodDelete, objPath, nil, map[string]string{
		"If-Match": `"other", ` + etag4,
	}, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE with comma-separated strong If-Match expected 204, got %d %s", resp.StatusCode, raw)
	}

	// 11. DELETE missing object with If-Match: * -> 412 Precondition Failed.
	resp, raw = env.signedReq(desk, http.MethodDelete, objPath, nil, map[string]string{
		"If-Match": "*",
	}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("DELETE missing object with If-Match:* expected 412, got %d %s", resp.StatusCode, raw)
	}
}

type closeTrackingConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *closeTrackingConn) Close() error {
	c.closed.Store(true)
	if c.Conn != nil {
		return c.Conn.Close()
	}
	return nil
}

func TestWave52HostSessionYamuxConfigTransportAndDialContextCancel(t *testing.T) {
	// 1. Verify yamux StreamOpenTimeout is bounded to 15s (not default 75s).
	yCfg := newHostYamuxConfig()
	if yCfg.StreamOpenTimeout != 15*time.Second {
		t.Fatalf("expected StreamOpenTimeout=15s, got %v", yCfg.StreamOpenTimeout)
	}

	// 2. Verify openYamuxStreamContext: pre-canceled ctx never calls openFn.
	preCtx, preCancel := context.WithCancel(context.Background())
	preCancel()
	var called atomic.Int32
	if _, err := openYamuxStreamContext(preCtx, func() (net.Conn, error) {
		called.Add(1)
		return nil, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on pre-canceled ctx, got %v", err)
	}
	if called.Load() != 0 {
		t.Fatalf("expected openFn not to be called on pre-canceled ctx")
	}

	// 3. Verify openYamuxStreamContext: late-opened stream after ctx cancel is closed automatically.
	releaseOpen := make(chan struct{})
	c1, c2 := net.Pipe()
	defer c2.Close()
	tracked := &closeTrackingConn{Conn: c1}

	waitCtx, waitCancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		waitCancel()
	}()

	start := time.Now()
	conn, err := openYamuxStreamContext(waitCtx, func() (net.Conn, error) {
		<-releaseOpen
		return tracked, nil
	})
	if !errors.Is(err, context.Canceled) || conn != nil {
		t.Fatalf("expected context.Canceled and nil conn, got conn=%v err=%v", conn, err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("openYamuxStreamContext took too long to return on cancel: %v", elapsed)
	}
	// Now let the late OpenStream return and verify the goroutine closes it.
	close(releaseOpen)
	deadline := time.Now().Add(time.Second)
	for !tracked.closed.Load() {
		if time.Now().After(deadline) {
			t.Fatalf("expected late-opened stream to be closed after ctx cancel")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 4. Verify newHostSession sets MaxIdleConnsPerHost=16 and DialContext respects ctx cancel on a stalled yamux session.
	srv, err := NewServer(ServerConfig{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	p1, p2 := net.Pipe()
	// Peer p2 never reads, so yamux.OpenStream will block writing the SYN frame on net.Pipe.
	ySess, err := yamux.Server(p1, newHostYamuxConfig())
	if err != nil {
		_ = p1.Close()
		_ = p2.Close()
		t.Fatalf("yamux.Server: %v", err)
	}
	defer func() {
		_ = p2.Close()
		_ = p1.Close()
		_ = ySess.Close()
	}()

	id := newTestIdentity(t)
	hs := srv.newHostSession(id.hostID, id.pub, "Host-W52", ySess)
	if hs.transport.MaxIdleConns != 16 || hs.transport.MaxIdleConnsPerHost != 16 {
		t.Fatalf("expected MaxIdleConns=16 and MaxIdleConnsPerHost=16, got %d / %d",
			hs.transport.MaxIdleConns, hs.transport.MaxIdleConnsPerHost)
	}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer dialCancel()
	dialStart := time.Now()
	dialConn, dialErr := hs.transport.DialContext(dialCtx, "tcp", "starhelm-host.local:80")
	if dialConn != nil {
		_ = dialConn.Close()
	}
	if !errors.Is(dialErr, context.DeadlineExceeded) && (dialErr == nil || !strings.Contains(dialErr.Error(), "deadline")) {
		t.Fatalf("expected DeadlineExceeded on stalled yamux DialContext, got %v", dialErr)
	}
	if elapsed := time.Since(dialStart); elapsed > time.Second {
		t.Fatalf("stalled yamux DialContext did not respect ctx timeout promptly: %v", elapsed)
	}
}
