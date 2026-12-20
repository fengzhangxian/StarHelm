package relay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/domain"
)

func TestAdminCSRFAndContentTypeProtection(t *testing.T) {
	const bearerToken = "headless-api-token-wave9"
	env := newSyncTestEnv(t, bearerToken, time.Hour)

	sendRaw := func(method, path string, body string, cookie *http.Cookie, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, env.ts.URL+path, rdr)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("Do %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp, raw
	}

	// 1. Foreign Origin on state-changing Admin API request -> 403 Forbidden
	resp, raw := sendRaw(http.MethodPost, "/admin/api/invites", `{"note":"evil"}`, env.adminCookie, map[string]string{
		"Origin":       "https://evil.example",
		"Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign Origin POST, got %d %s", resp.StatusCode, raw)
	}

	// 2. Origin: null on state-changing request -> 403 Forbidden
	resp, raw = sendRaw(http.MethodPost, "/admin/api/invites", `{"note":"null-origin"}`, env.adminCookie, map[string]string{
		"Origin":       "null",
		"Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for Origin: null POST, got %d %s", resp.StatusCode, raw)
	}

	// 3. Sec-Fetch-Site: cross-site on state-changing request -> 403 Forbidden
	resp, raw = sendRaw(http.MethodPost, "/admin/api/invites", `{"note":"cross-site"}`, env.adminCookie, map[string]string{
		"Sec-Fetch-Site": "cross-site",
		"Content-Type":   "application/json",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site POST, got %d %s", resp.StatusCode, raw)
	}

	// 4. GET with foreign Origin / cross-site Sec-Fetch-Site is NOT blocked by CSRF check
	resp, raw = sendRaw(http.MethodGet, "/admin/api/overview", "", env.adminCookie, map[string]string{
		"Origin":         "https://evil.example",
		"Sec-Fetch-Site": "cross-site",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for GET overview, got %d %s", resp.StatusCode, raw)
	}

	// 5. Same-origin POST with application/json succeeds
	resp, raw = sendRaw(http.MethodPost, "/admin/api/invites", `{"note":"same-origin"}`, env.adminCookie, map[string]string{
		"Origin":         env.ts.URL,
		"Sec-Fetch-Site": "same-origin",
		"Content-Type":   "APPLICATION/JSON; charset=utf-8",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for same-origin JSON POST, got %d %s", resp.StatusCode, raw)
	}

	// 6. Cookie-authenticated non-empty body with text/plain -> 415 Unsupported Media Type
	resp, raw = sendRaw(http.MethodPost, "/admin/api/invites", `{"note":"text-plain"}`, env.adminCookie, map[string]string{
		"Content-Type": "text/plain; charset=utf-8",
	})
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for cookie POST with text/plain, got %d %s", resp.StatusCode, raw)
	}

	// 7. Cookie-authenticated non-empty body with missing Content-Type -> 415 Unsupported Media Type
	resp, raw = sendRaw(http.MethodPost, "/admin/api/invites", `{"note":"missing-ct"}`, env.adminCookie, nil)
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for cookie POST with missing Content-Type, got %d %s", resp.StatusCode, raw)
	}

	// 8. Cookie-authenticated empty body on allowEmpty endpoint (POST /invites) without Content-Type -> 201 Created
	resp, raw = sendRaw(http.MethodPost, "/admin/api/invites", "", env.adminCookie, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for cookie POST with empty body, got %d %s", resp.StatusCode, raw)
	}

	// 9. Bearer token API client with non-empty body and no Content-Type still works seamlessly
	resp, raw = sendRaw(http.MethodPost, "/admin/api/invites", `{"note":"bearer-no-ct"}`, nil, map[string]string{
		"Authorization": "Bearer " + bearerToken,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for Bearer API client without Content-Type, got %d %s", resp.StatusCode, raw)
	}

	// 10. Bearer token API client with text/plain Content-Type still works seamlessly
	resp, raw = sendRaw(http.MethodPost, "/admin/api/invites", `{"note":"bearer-text"}`, nil, map[string]string{
		"Authorization": "Bearer " + bearerToken,
		"Content-Type":  "text/plain",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for Bearer API client with text/plain, got %d %s", resp.StatusCode, raw)
	}
}

func TestSyncWSSubscriberPerHostAndPerSpaceCaps(t *testing.T) {
	// Part A: Unit test per-host cap (4) and per-space cap (64) on syncSpaceEntry.addSubscriber.
	entry := &syncSpaceEntry{
		spaceID: "testspace",
		subs:    make(map[*syncWSSubscriber]struct{}),
	}

	var closedIDs []string
	makeSub := func(hostID, label string) *syncWSSubscriber {
		return &syncWSSubscriber{
			hostID: hostID,
			ch:     make(chan []byte, 1),
			close: func(_ websocket.StatusCode, _ string) {
				closedIDs = append(closedIDs, label)
			},
		}
	}

	// Register 4 subscribers for host-a: none evicted.
	for i := 1; i <= MaxWSSubscribersPerHost; i++ {
		evicted, ok := entry.addSubscriber(makeSub("host-a", fmt.Sprintf("host-a-%d", i)))
		if !ok || len(evicted) != 0 {
			t.Fatalf("sub %d: expected ok=true evicted=0, got ok=%v evicted=%d", i, ok, len(evicted))
		}
	}
	// 5th subscriber for host-a evicts oldest (host-a-1).
	evicted, ok := entry.addSubscriber(makeSub("host-a", "host-a-5"))
	if !ok || len(evicted) != 1 {
		t.Fatalf("5th sub for host-a: expected ok=true evicted=1, got ok=%v evicted=%d", ok, len(evicted))
	}
	for _, s := range evicted {
		s.close(websocket.StatusGoingAway, "evicted")
	}
	if len(closedIDs) != 1 || closedIDs[0] != "host-a-1" {
		t.Fatalf("expected oldest subscriber host-a-1 evicted, got %v", closedIDs)
	}
	if got := len(entry.subs); got != MaxWSSubscribersPerHost {
		t.Fatalf("expected %d subscribers for host-a, got %d", MaxWSSubscribersPerHost, got)
	}

	// Fill remaining slots across other hosts up to MaxWSSubscribersPerSpace (64).
	for i := MaxWSSubscribersPerHost; i < MaxWSSubscribersPerSpace; i++ {
		ev, added := entry.addSubscriber(makeSub(fmt.Sprintf("host-%d", i), fmt.Sprintf("sub-%d", i)))
		if !added || len(ev) != 0 {
			t.Fatalf("fill slot %d failed: added=%v evicted=%d", i, added, len(ev))
		}
	}
	if len(entry.subs) != MaxWSSubscribersPerSpace {
		t.Fatalf("expected %d subscribers, got %d", MaxWSSubscribersPerSpace, len(entry.subs))
	}
	if !entry.wouldExceedSubscriberCap("host-overflow") {
		t.Fatalf("expected wouldExceedSubscriberCap=true for new host when space is full")
	}
	if ev, added := entry.addSubscriber(makeSub("host-overflow", "overflow")); added || len(ev) != 0 {
		t.Fatalf("expected overflow host rejected, got added=%v evicted=%d", added, len(ev))
	}
	// Existing host at per-host cap can still replace its oldest without exceeding space cap.
	if entry.wouldExceedSubscriberCap("host-a") {
		t.Fatalf("expected wouldExceedSubscriberCap=false for host-a at per-host cap (evicts oldest)")
	}

	// Part B: End-to-end HTTP/WS test on Server verifying oldest eviction & HTTP 429 on full space.
	env := newSyncTestEnv(t, "admin-tok", time.Hour)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	other := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	inv := env.createInvite("ws-cap-test", 24, 0)

	group := makeSignedGroup(t, root, root, root.hostID, 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
		{HostID: other.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: other.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, body := env.initSpace(spaceID, group, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init space failed: %d %s", resp.StatusCode, body)
	}

	wsBase := "ws" + strings.TrimPrefix(env.ts.URL, "http")
	wsPath := "/v1/sync/spaces/" + spaceID + "/ws"

	dialWS := func(id testIdentity) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tsMs := env.nowFunc().UnixMilli()
		nonce := env.nextNonce()
		sig := SignSyncRequest(id.priv, http.MethodGet, wsPath, nil, tsMs, nonce)
		return websocket.Dial(ctx, wsBase+wsPath, &websocket.DialOptions{
			HTTPHeader: http.Header{
				"X-StarHelm-Pub":   []string{id.pubB64},
				"X-StarHelm-Ts":    []string{fmt.Sprintf("%d", tsMs)},
				"X-StarHelm-Nonce": []string{nonce},
				"X-StarHelm-Sig":   []string{sig},
			},
		})
	}

	var conns []*websocket.Conn
	defer func() {
		for _, c := range conns {
			_ = c.CloseNow()
		}
	}()
	spaceEntry := env.srv.syncStore.getSpace(spaceID)
	if spaceEntry == nil {
		t.Fatalf("getSpace(%s) returned nil", spaceID)
	}
	waitSubCount := func(want int) {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			spaceEntry.subMu.RLock()
			n := len(spaceEntry.subs)
			spaceEntry.subMu.RUnlock()
			if n == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		spaceEntry.subMu.RLock()
		got := len(spaceEntry.subs)
		spaceEntry.subMu.RUnlock()
		t.Fatalf("timed out waiting for %d WS subscribers (got %d)", want, got)
	}
	for i := 0; i < MaxWSSubscribersPerHost; i++ {
		c, _, err := dialWS(desk)
		if err != nil {
			t.Fatalf("dial %d failed: %v", i+1, err)
		}
		conns = append(conns, c)
		// Wait sequentially so conns[0] is deterministically the oldest registered subscriber.
		waitSubCount(i + 1)
	}

	// Dial 5th connection for same host -> oldest connection (conns[0]) must be closed by server.
	c5, _, err := dialWS(desk)
	if err != nil {
		t.Fatalf("5th dial failed: %v", err)
	}
	conns = append(conns, c5)

	readCtx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer readCancel()
	if _, _, readErr := conns[0].Read(readCtx); readErr == nil || errors.Is(readErr, context.DeadlineExceeded) {
		t.Fatalf("expected oldest WS connection to be evicted and closed on 5th connection, got err=%v", readErr)
	}
	waitSubCount(MaxWSSubscribersPerHost)

	// Fill the remaining slots up to MaxWSSubscribersPerSpace directly, then verify HTTP 429 for `other`.
	spaceEntry.mu.Lock()
	spaceEntry.subMu.Lock()
	for len(spaceEntry.subs) < MaxWSSubscribersPerSpace {
		spaceEntry.subSeq++
		spaceEntry.subs[&syncWSSubscriber{
			hostID: fmt.Sprintf("synthetic-%d", spaceEntry.subSeq),
			seq:    spaceEntry.subSeq,
			ch:     make(chan []byte, 1),
		}] = struct{}{}
	}
	spaceEntry.subMu.Unlock()
	spaceEntry.mu.Unlock()

	_, wsResp, wsErr := dialWS(other)
	if wsErr == nil {
		t.Fatalf("expected 65th WS subscriber from another host to be rejected")
	}
	if wsResp == nil || wsResp.StatusCode != http.StatusTooManyRequests {
		code := 0
		if wsResp != nil {
			code = wsResp.StatusCode
		}
		t.Fatalf("expected HTTP 429 Too Many Requests when space WS cap reached, got status=%d err=%v", code, wsErr)
	}
}

func TestAdminSessionPerUserCap(t *testing.T) {
	// Keep PBKDF2 fast inside this unit test so 35+ logins run in milliseconds.
	prevIters := adminPBKDF2Iterations
	adminPBKDF2Iterations = 1000
	t.Cleanup(func() { adminPBKDF2Iterations = prevIters })

	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	store, err := newAdminAuthStore(t.TempDir(), "capadmin", "StrongPass123!", func() time.Time { return now })
	if err != nil {
		t.Fatalf("newAdminAuthStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Create a second user to verify session cap is per-user and doesn't evict other users.
	if _, err := store.CreateUser("otheruser", "Other", "OtherPass123!", RoleViewer, true); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	_, otherTok, err := store.AuthenticateLogin("otheruser", "OtherPass123!", "127.0.0.1")
	if err != nil {
		t.Fatalf("otheruser login: %v", err)
	}

	const totalLogins = MaxAdminSessionsPerUser + 5
	tokens := make([]string, 0, totalLogins)
	for i := 0; i < totalLogins; i++ {
		now = now.Add(time.Second)
		_, tok, err := store.AuthenticateLogin("capadmin", "StrongPass123!", "127.0.0.1")
		if err != nil {
			t.Fatalf("login %d failed: %v", i+1, err)
		}
		tokens = append(tokens, tok)
	}

	// Oldest 5 sessions must be evicted.
	for i := 0; i < 5; i++ {
		if p := store.ValidateSession(tokens[i]); p != nil {
			t.Fatalf("expected oldest session #%d to be evicted", i+1)
		}
	}
	// Latest 32 sessions must remain valid.
	for i := 5; i < totalLogins; i++ {
		if p := store.ValidateSession(tokens[i]); p == nil {
			t.Fatalf("expected recent session #%d to remain valid", i+1)
		}
	}
	// Other user's session must remain untouched.
	if p := store.ValidateSession(otherTok); p == nil {
		t.Fatalf("expected otheruser session to remain valid")
	}
}

func TestWave12AdminCSRFReverseProxyDefaultPortsAndPublicBaseURL(t *testing.T) {
	// Direct unit matrix for isAllowedAdminOrigin with default ports & PublicBaseURL.
	cases := []struct {
		origin        string
		reqHost       string
		publicBaseURL string
		want          bool
	}{
		{"https://www.fengzx.net", "www.fengzx.net:443", "", true},
		{"https://www.fengzx.net:443", "www.fengzx.net", "", true},
		{"http://www.fengzx.net", "www.fengzx.net:80", "", true},
		{"http://www.fengzx.net:80", "www.fengzx.net", "", true},
		{"http://www.fengzx.net", "www.fengzx.net:443", "", false},
		{"https://www.fengzx.net:8443", "www.fengzx.net:443", "", false},
		{"https://www.fengzx.net", "127.0.0.1:8788", "https://www.fengzx.net/starhelm-relay", true},
		{"https://www.fengzx.net:443", "127.0.0.1:8788", "https://www.fengzx.net/starhelm-relay", true},
		{"http://www.fengzx.net", "127.0.0.1:8788", "https://www.fengzx.net/starhelm-relay", false},
		{"https://evil.example", "127.0.0.1:8788", "https://www.fengzx.net/starhelm-relay", false},
		{"https://www.fengzx.net.evil.example", "127.0.0.1:8788", "https://www.fengzx.net/starhelm-relay", false},
	}
	for _, tc := range cases {
		if got := isAllowedAdminOrigin(tc.origin, tc.reqHost, tc.publicBaseURL); got != tc.want {
			t.Errorf("isAllowedAdminOrigin(%q, %q, %q) = %v, want %v", tc.origin, tc.reqHost, tc.publicBaseURL, got, tc.want)
		}
	}

	// End-to-end HTTP CSRF checks behind reverse proxies.
	const bearerToken = "wave12-reverse-proxy-tok"
	srv, err := NewServer(ServerConfig{
		SyncDataDir:   t.TempDir(),
		AdminEnabled:  true,
		AdminToken:    bearerToken,
		AdminUser:     "admin",
		AdminPassword: testAdminPassword,
		PublicBaseURL: "https://www.fengzx.net/starhelm-relay",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	handler := srv.Handler()

	// Login to obtain a real HttpOnly session cookie.
	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8788/starhelm-relay/admin/api/auth/login",
		strings.NewReader(`{"username":"admin","password":"`+testAdminPassword+`"}`))
	loginReq.Host = "127.0.0.1:8788"
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "https://www.fengzx.net")
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reverse-proxy login via PublicBaseURL, got %d %s", loginRec.Code, loginRec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == AdminSessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil {
		t.Fatalf("expected session cookie after login")
	}

	postInvite := func(reqHost, origin string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "http://"+reqHost+"/starhelm-relay/admin/api/invites",
			strings.NewReader(`{"note":"proxy-test"}`))
		req.Host = reqHost
		req.AddCookie(sessionCookie)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Reverse proxy forwarding explicit default HTTPS port Host: www.fengzx.net:443 -> 201 Created.
	if rec := postInvite("www.fengzx.net:443", "https://www.fengzx.net"); rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for Host www.fengzx.net:443 + Origin https://www.fengzx.net, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Nginx proxying to loopback Host: 127.0.0.1:8788 while PublicBaseURL=https://www.fengzx.net/starhelm-relay -> 201 Created.
	if rec := postInvite("127.0.0.1:8788", "https://www.fengzx.net"); rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for Nginx Host 127.0.0.1:8788 matching PublicBaseURL, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. Cross-site Origin https://evil.example -> STILL blocked with 403 csrf_forbidden!
	recEvil := postInvite("127.0.0.1:8788", "https://evil.example")
	if recEvil.Code != http.StatusForbidden || !strings.Contains(recEvil.Body.String(), "csrf_forbidden") {
		t.Fatalf("expected 403 csrf_forbidden for https://evil.example, got %d %s", recEvil.Code, recEvil.Body.String())
	}

	// 4. Reverse proxy without PublicBaseURL still allows Host: www.fengzx.net:443 via default port normalization
	//    and rejects https://evil.example with 403 csrf_forbidden.
	srvNoPub, err := NewServer(ServerConfig{
		SyncDataDir:   t.TempDir(),
		AdminEnabled:  true,
		AdminToken:    bearerToken,
		AdminUser:     "admin",
		AdminPassword: testAdminPassword,
	})
	if err != nil {
		t.Fatalf("NewServer no PublicBaseURL: %v", err)
	}
	t.Cleanup(func() { _ = srvNoPub.Close() })
	hNoPub := srvNoPub.Handler()

	recPort := httptest.NewRecorder()
	reqPort := httptest.NewRequest(http.MethodPost, "http://www.fengzx.net:443/admin/api/invites", strings.NewReader(`{"note":"port443"}`))
	reqPort.Host = "www.fengzx.net:443"
	reqPort.Header.Set("Authorization", "Bearer "+bearerToken)
	reqPort.Header.Set("Content-Type", "application/json")
	reqPort.Header.Set("Origin", "https://www.fengzx.net")
	hNoPub.ServeHTTP(recPort, reqPort)
	if recPort.Code != http.StatusCreated {
		t.Fatalf("expected 201 for Host www.fengzx.net:443 without PublicBaseURL, got %d %s", recPort.Code, recPort.Body.String())
	}

	recEvilNoPub := httptest.NewRecorder()
	reqEvilNoPub := httptest.NewRequest(http.MethodPost, "http://www.fengzx.net:443/admin/api/invites", strings.NewReader(`{"note":"evil"}`))
	reqEvilNoPub.Host = "www.fengzx.net:443"
	reqEvilNoPub.Header.Set("Authorization", "Bearer "+bearerToken)
	reqEvilNoPub.Header.Set("Content-Type", "application/json")
	reqEvilNoPub.Header.Set("Origin", "https://evil.example")
	hNoPub.ServeHTTP(recEvilNoPub, reqEvilNoPub)
	if recEvilNoPub.Code != http.StatusForbidden || !strings.Contains(recEvilNoPub.Body.String(), "csrf_forbidden") {
		t.Fatalf("expected 403 csrf_forbidden for evil origin on Host www.fengzx.net:443, got %d %s", recEvilNoPub.Code, recEvilNoPub.Body.String())
	}
}
