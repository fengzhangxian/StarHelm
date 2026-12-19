package relay

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func doCookieReq(t *testing.T, baseURL, method, path string, body any, cookie *http.Cookie, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, baseURL+path, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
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

func loginForCookie(t *testing.T, baseURL, username, password string, headers map[string]string) (*http.Response, []byte, *http.Cookie) {
	t.Helper()
	resp, raw := doCookieReq(t, baseURL, http.MethodPost, "/admin/api/auth/login", map[string]string{
		"username": username,
		"password": password,
	}, nil, headers)
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == AdminSessionCookieName {
			sessionCookie = c
			break
		}
	}
	return resp, raw, sessionCookie
}

func TestAdminFirstBootGeneratedPasswordForceChangeAndPersistence(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	srv, err := NewServer(ServerConfig{
		SyncDataDir:  dir,
		AdminEnabled: true,
		AdminUser:    "rootops",
		NowFunc:      nowFn,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	initUser, initPw, generated := srv.InitialAdminCredentials()
	if !generated || initUser != "rootops" || len(initPw) != 16 {
		t.Fatalf("expected 16-char generated password for rootops, got user=%q len=%d gen=%v", initUser, len(initPw), generated)
	}

	// auth.json persisted on disk
	if _, err := os.Stat(filepath.Join(dir, "admin", "auth.json")); err != nil {
		t.Fatalf("expected persisted auth.json: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Login behind HTTPS proxy -> Secure + HttpOnly + SameSite=Lax cookie
	resp, raw, c1 := loginForCookie(t, ts.URL, "rootops", initPw, map[string]string{"X-Forwarded-Proto": "https"})
	if resp.StatusCode != http.StatusOK || c1 == nil {
		t.Fatalf("first-boot login failed: %d %s", resp.StatusCode, raw)
	}
	if !c1.HttpOnly || !c1.Secure || c1.SameSite != http.SameSiteLaxMode || c1.Path != "/" {
		t.Fatalf("unexpected cookie flags: HttpOnly=%v Secure=%v SameSite=%v Path=%q", c1.HttpOnly, c1.Secure, c1.SameSite, c1.Path)
	}

	// Second concurrent session to verify other-session revocation on password change
	resp, _, c2 := loginForCookie(t, ts.URL, "rootops", initPw, nil)
	if resp.StatusCode != http.StatusOK || c2 == nil {
		t.Fatalf("second session login failed: %d", resp.StatusCode)
	}

	// GET /auth/me succeeds with mustChangePassword=true
	resp, raw = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/auth/me", nil, c1, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"mustChangePassword":true`) {
		t.Fatalf("expected /auth/me mustChangePassword=true, got %d %s", resp.StatusCode, raw)
	}

	// Operational APIs blocked until password changed -> 403 password_change_required
	for _, ep := range []string{"/admin/api/overview", "/admin/api/spaces", "/admin/api/users"} {
		resp, raw = doCookieReq(t, ts.URL, http.MethodGet, ep, nil, c1, nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"password_change_required"`) {
			t.Fatalf("%s expected 403 password_change_required, got %d %s", ep, resp.StatusCode, raw)
		}
	}

	// Wrong current password -> 401
	resp, _ = doCookieReq(t, ts.URL, http.MethodPost, "/admin/api/auth/change-password", map[string]string{
		"currentPassword": "wrong-password",
		"newPassword":     "NewStrongPass!99",
	}, c1, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong current password expected 401, got %d", resp.StatusCode)
	}

	// Weak new password (< 8 chars) -> 400
	resp, _ = doCookieReq(t, ts.URL, http.MethodPost, "/admin/api/auth/change-password", map[string]string{
		"currentPassword": initPw,
		"newPassword":     "short",
	}, c1, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("weak password expected 400, got %d", resp.StatusCode)
	}

	// Valid password change -> 200, clears mustChangePassword, revokes c2, keeps c1 active!
	const finalPw = "UpdatedSuperPass#2026"
	resp, raw = doCookieReq(t, ts.URL, http.MethodPost, "/admin/api/auth/change-password", map[string]string{
		"currentPassword": initPw,
		"newPassword":     finalPw,
	}, c1, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"revokedSessions":1`) {
		t.Fatalf("change-password expected 200 revokedSessions=1, got %d %s", resp.StatusCode, raw)
	}

	// c1 now accesses /overview
	resp, _ = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/overview", nil, c1, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("c1 after password change expected 200, got %d", resp.StatusCode)
	}
	// c2 was revoked -> 401
	resp, _ = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/auth/me", nil, c2, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked c2 expected 401, got %d", resp.StatusCode)
	}

	// Logout c1 -> clears cookie and invalidates session
	resp, _ = doCookieReq(t, ts.URL, http.MethodPost, "/admin/api/auth/logout", nil, c1, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout expected 200, got %d", resp.StatusCode)
	}
	resp, _ = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/auth/me", nil, c1, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("c1 after logout expected 401, got %d", resp.StatusCode)
	}

	// Reload new server on same SyncDataDir -> persisted password works, no regenerated password, audit persisted
	srv2, err := NewServer(ServerConfig{
		SyncDataDir:  dir,
		AdminEnabled: true,
		NowFunc:      nowFn,
	})
	if err != nil {
		t.Fatalf("reload NewServer: %v", err)
	}
	defer srv2.Close()
	if _, _, gen2 := srv2.InitialAdminCredentials(); gen2 {
		t.Fatalf("reloaded server should not regenerate initial password")
	}
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()

	resp, raw, cReload := loginForCookie(t, ts2.URL, "rootops", finalPw, nil)
	if resp.StatusCode != http.StatusOK || cReload == nil {
		t.Fatalf("reloaded login with updated password failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doCookieReq(t, ts2.URL, http.MethodGet, "/admin/api/audit", nil, cReload, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"auth.change_password"`) {
		t.Fatalf("expected persisted audit entries after reload, got %d %s", resp.StatusCode, raw)
	}
}

func TestAdminRBACPermissionsCustomRolesAndSafetyGuards(t *testing.T) {
	env := newSyncTestEnv(t, "rbac-test-token", time.Minute)
	adminCookie := env.adminCookie

	// 1) Built-in roles cannot be modified or deleted
	resp, raw := doCookieReq(t, env.ts.URL, http.MethodDelete, "/admin/api/roles/super_admin", nil, adminCookie, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"builtin_role_locked"`) {
		t.Fatalf("deleting builtin role expected 403 builtin_role_locked, got %d %s", resp.StatusCode, raw)
	}
	resp, _ = doCookieReq(t, env.ts.URL, http.MethodPatch, "/admin/api/roles/viewer", map[string]any{"name": "hacked"}, adminCookie, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("patching builtin role expected 403, got %d", resp.StatusCode)
	}

	// 2) Last enabled super_admin cannot be deleted, disabled, or demoted
	resp, raw = doCookieReq(t, env.ts.URL, http.MethodGet, "/admin/api/users", nil, adminCookie, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list users: %d %s", resp.StatusCode, raw)
	}
	var usersRes struct {
		Users []AdminUserView `json:"users"`
	}
	_ = json.Unmarshal(raw, &usersRes)
	if len(usersRes.Users) != 1 {
		t.Fatalf("expected 1 initial admin user, got %d", len(usersRes.Users))
	}
	adminID := usersRes.Users[0].ID

	resp, raw = doCookieReq(t, env.ts.URL, http.MethodDelete, "/admin/api/users/"+adminID, nil, adminCookie, nil)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), `"last_super_admin"`) {
		t.Fatalf("delete last super_admin expected 409, got %d %s", resp.StatusCode, raw)
	}
	resp, _ = doCookieReq(t, env.ts.URL, http.MethodPatch, "/admin/api/users/"+adminID, map[string]any{"enabled": false}, adminCookie, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("disable last super_admin expected 409, got %d", resp.StatusCode)
	}
	resp, _ = doCookieReq(t, env.ts.URL, http.MethodPatch, "/admin/api/users/"+adminID, map[string]any{"roleId": RoleViewer}, adminCookie, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("demote last super_admin expected 409, got %d", resp.StatusCode)
	}

	// 3) Create viewer & operator users
	resp, raw = doCookieReq(t, env.ts.URL, http.MethodPost, "/admin/api/users", map[string]any{
		"username":           "auditor1",
		"displayName":        "只读审计员",
		"password":           "ViewerPass123!",
		"roleId":             RoleViewer,
		"mustChangePassword": false,
	}, adminCookie, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create viewer failed: %d %s", resp.StatusCode, raw)
	}
	var viewerUser AdminUserView
	_ = json.Unmarshal(raw, &viewerUser)

	resp, raw = doCookieReq(t, env.ts.URL, http.MethodPost, "/admin/api/users", map[string]any{
		"username":           "ops1",
		"displayName":        "运维小王",
		"password":           "OperatorPass123!",
		"roleId":             RoleOperator,
		"mustChangePassword": false,
	}, adminCookie, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create operator failed: %d %s", resp.StatusCode, raw)
	}
	var opsUser AdminUserView
	_ = json.Unmarshal(raw, &opsUser)

	// Viewer permissions check
	_, _, viewerCookie := loginForCookie(t, env.ts.URL, "auditor1", "ViewerPass123!", nil)
	for _, allowed := range []string{"/admin/api/overview", "/admin/api/spaces", "/admin/api/hosts", "/admin/api/invites", "/admin/api/push/status", "/admin/api/audit", "/admin/api/events", "/admin/api/system"} {
		r, _ := doCookieReq(t, env.ts.URL, http.MethodGet, allowed, nil, viewerCookie, nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("viewer GET %s expected 200, got %d", allowed, r.StatusCode)
		}
	}
	// Viewer denied writes & user management
	r, _ := doCookieReq(t, env.ts.URL, http.MethodPost, "/admin/api/invites", map[string]any{"note": "nope"}, viewerCookie, nil)
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer POST invites expected 403, got %d", r.StatusCode)
	}
	r, _ = doCookieReq(t, env.ts.URL, http.MethodGet, "/admin/api/users", nil, viewerCookie, nil)
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer GET users expected 403, got %d", r.StatusCode)
	}

	// Operator can create invite, cannot manage users or delete spaces
	_, _, opsCookie := loginForCookie(t, env.ts.URL, "ops1", "OperatorPass123!", nil)
	r, raw = doCookieReq(t, env.ts.URL, http.MethodPost, "/admin/api/invites", map[string]any{"note": "by-ops", "noExpiry": true}, opsCookie, nil)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("operator POST invites expected 201, got %d %s", r.StatusCode, raw)
	}
	r, _ = doCookieReq(t, env.ts.URL, http.MethodGet, "/admin/api/users", nil, opsCookie, nil)
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("operator GET users expected 403, got %d", r.StatusCode)
	}

	// 4) Custom role lifecycle + in-use protection + session revocation on role change & disable & reset-password
	r, raw = doCookieReq(t, env.ts.URL, http.MethodPost, "/admin/api/roles", map[string]any{
		"id":          "push_watcher",
		"name":        "推送监控员",
		"description": "仅查看推送和系统状态",
		"permissions": []string{PermPushRead, PermSystemRead},
	}, adminCookie, nil)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("create custom role expected 201, got %d %s", r.StatusCode, raw)
	}

	// Reassign viewerUser to push_watcher -> viewerCookie immediately revoked!
	r, _ = doCookieReq(t, env.ts.URL, http.MethodPatch, "/admin/api/users/"+viewerUser.ID, map[string]any{"roleId": "push_watcher"}, adminCookie, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("reassign role expected 200, got %d", r.StatusCode)
	}
	r, _ = doCookieReq(t, env.ts.URL, http.MethodGet, "/admin/api/push/status", nil, viewerCookie, nil)
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session after role change expected immediate 401, got %d", r.StatusCode)
	}

	// Re-login as auditor1 -> now has push:read, NOT overview:read
	_, _, viewerCookie2 := loginForCookie(t, env.ts.URL, "auditor1", "ViewerPass123!", nil)
	r, _ = doCookieReq(t, env.ts.URL, http.MethodGet, "/admin/api/push/status", nil, viewerCookie2, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("custom role push:read expected 200, got %d", r.StatusCode)
	}
	r, _ = doCookieReq(t, env.ts.URL, http.MethodGet, "/admin/api/overview", nil, viewerCookie2, nil)
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("custom role without overview:read expected 403, got %d", r.StatusCode)
	}

	// Cannot delete custom role while still assigned -> 409 role_in_use
	r, raw = doCookieReq(t, env.ts.URL, http.MethodDelete, "/admin/api/roles/push_watcher", nil, adminCookie, nil)
	if r.StatusCode != http.StatusConflict || !strings.Contains(string(raw), `"role_in_use"`) {
		t.Fatalf("delete in-use role expected 409 role_in_use, got %d %s", r.StatusCode, raw)
	}

	// Reset password for opsUser -> revokes opsCookie, issues temp password, sets mustChangePassword=true
	r, raw = doCookieReq(t, env.ts.URL, http.MethodPost, "/admin/api/users/"+opsUser.ID+"/reset-password", nil, adminCookie, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("reset-password expected 200, got %d %s", r.StatusCode, raw)
	}
	var resetRes struct {
		TemporaryPassword string `json:"temporaryPassword"`
	}
	_ = json.Unmarshal(raw, &resetRes)
	if len(resetRes.TemporaryPassword) < 12 {
		t.Fatalf("expected strong temp password, got %q", resetRes.TemporaryPassword)
	}
	r, _ = doCookieReq(t, env.ts.URL, http.MethodGet, "/admin/api/overview", nil, opsCookie, nil)
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("opsCookie after reset-password expected 401, got %d", r.StatusCode)
	}
	r, raw, opsTempCookie := loginForCookie(t, env.ts.URL, "ops1", resetRes.TemporaryPassword, nil)
	if r.StatusCode != http.StatusOK || opsTempCookie == nil || !strings.Contains(string(raw), `"mustChangePassword":true`) {
		t.Fatalf("login with temp password failed: %d %s", r.StatusCode, raw)
	}

	// Delete auditor1 -> custom role now deletable!
	r, _ = doCookieReq(t, env.ts.URL, http.MethodDelete, "/admin/api/users/"+viewerUser.ID, nil, adminCookie, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("delete user expected 200, got %d", r.StatusCode)
	}
	r, _ = doCookieReq(t, env.ts.URL, http.MethodDelete, "/admin/api/roles/push_watcher", nil, adminCookie, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("delete unused custom role expected 200, got %d", r.StatusCode)
	}

	// Login rate-limit brute-force protection on /admin/api/auth/login
	for i := 0; i < AdminAuthFailLimitPerMin; i++ {
		r, _, _ = loginForCookie(t, env.ts.URL, "admin", "WrongPassword!", map[string]string{"X-Forwarded-For": "10.88.0.7"})
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("bad login %d expected 401, got %d", i+1, r.StatusCode)
		}
	}
	r, raw, _ = loginForCookie(t, env.ts.URL, "admin", testAdminPassword, map[string]string{"X-Forwarded-For": "10.88.0.7"})
	if r.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw), `"rate_limited"`) {
		t.Fatalf("11th login attempt expected 429 rate_limited, got %d %s", r.StatusCode, raw)
	}
}

func TestAdminSpaceDetailSweepLeasesHostsPushAndSystem(t *testing.T) {
	// Mock FCM endpoint to verify real push dispatch counter & error recording without leaking secrets
	fcmCalled := 0
	fcmMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fcmCalled++
		if fcmCalled == 1 {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"projects/demo/messages/1"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`upstream failure`))
	}))
	defer fcmMock.Close()

	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	srv, err := NewServer(ServerConfig{
		SyncDataDir:        dir,
		AdminEnabled:       true,
		AdminUser:          "admin",
		AdminPassword:      "OpsSecretPass123!",
		LeaseSweepInterval: time.Hour,
		Push: PushConfig{
			FCMServerURL: fcmMock.URL,
			FCMBearer:    "super-secret-fcm-bearer-must-never-leak",
		},
		NowFunc: nowFn,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	_, _, adminCookie := loginForCookie(t, ts.URL, "admin", "OpsSecretPass123!", nil)

	// 1) Create invite & init space with desktop + mobile members + active lease + live WS
	resp, raw := doCookieReq(t, ts.URL, http.MethodPost, "/admin/api/invites", map[string]any{"note": "detail-test", "noExpiry": true}, adminCookie, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create invite: %d %s", resp.StatusCode, raw)
	}
	var inv SyncInviteToken
	_ = json.Unmarshal(raw, &inv)

	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	mob := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: now},
		{HostID: mob.hostID, Role: domain.SyncRoleMobileClient, PubKey: mob.pubB64, AddedAt: now},
	}, now)
	initBody, _ := json.Marshal(SyncSpaceInitRequest{Group: g, InviteToken: inv.Token})
	initResp, err := http.Post(ts.URL+"/v1/sync/spaces/"+spaceID+"/init", "application/json", bytes.NewReader(initBody))
	if err != nil || initResp.StatusCode != http.StatusCreated {
		t.Fatalf("init space failed: err=%v resp=%v", err, initResp)
	}
	initResp.Body.Close()

	// PUT a lease with 60s TTL + an ops file
	putSigned := func(key string, data []byte, extra map[string]string) {
		t.Helper()
		p := "/v1/sync/spaces/" + spaceID + "/objects/" + key
		tsMs := now.UnixMilli()
		nonce := "n-" + key
		sig := SignSyncRequest(desk.priv, http.MethodPut, p, data, tsMs, nonce)
		req, _ := http.NewRequest(http.MethodPut, ts.URL+p, bytes.NewReader(data))
		req.Header.Set("X-StarHelm-Pub", desk.pubB64)
		req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
		req.Header.Set("X-StarHelm-Nonce", nonce)
		req.Header.Set("X-StarHelm-Sig", sig)
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("PUT %s failed: err=%v resp=%v", key, err, r)
		}
		r.Body.Close()
	}
	putSigned("leases/lock1.lease.enc", []byte("enc-lease-payload"), map[string]string{"X-Lease-TTL-Sec": "60"})
	putSigned("hosts/"+desk.hostID+"/ops/0001.enc", bytes.Repeat([]byte("A"), 2048), nil)

	// Connect desktop WS so detail shows desk online=true, mob online=false
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http")
	wsPath := "/v1/sync/spaces/" + spaceID + "/ws"
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	tsMs := now.UnixMilli()
	sigWS := SignSyncRequest(desk.priv, http.MethodGet, wsPath, nil, tsMs, "ws-detail-1")
	wsConn, _, err := websocket.Dial(wsCtx, wsBase+wsPath, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"X-StarHelm-Pub":   []string{desk.pubB64},
			"X-StarHelm-Ts":    []string{strconv.FormatInt(tsMs, 10)},
			"X-StarHelm-Nonce": []string{"ws-detail-1"},
			"X-StarHelm-Sig":   []string{sigWS},
		},
	})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer wsConn.CloseNow()

	// Poll briefly until WS subscriber registered
	var detail SyncSpaceAdminDetail
	deadline := time.Now().Add(300 * time.Millisecond)
	for {
		resp, raw = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/spaces/"+spaceID+"/detail", nil, adminCookie, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("space detail: %d %s", resp.StatusCode, raw)
		}
		_ = json.Unmarshal(raw, &detail)
		if detail.OnlineDesktop == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected desk online in space detail, got %+v", detail)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if detail.InviteToken != inv.Token || len(detail.Members) != 2 || len(detail.ActiveLeases) != 1 || detail.ActiveLeases[0].RemainingSec != 60 {
		t.Fatalf("unexpected space detail: %+v", detail)
	}
	if len(detail.ObjectsSample) < 3 || detail.ObjectsSample[0].Key != "hosts/"+desk.hostID+"/ops/0001.enc" {
		t.Fatalf("expected largest object first in ObjectsSample, got %+v", detail.ObjectsSample)
	}

	// Advance clock 90s and manually sweep expired leases via admin API
	now = now.Add(90 * time.Second)
	resp, raw = doCookieReq(t, ts.URL, http.MethodPost, "/admin/api/spaces/"+spaceID+"/sweep-leases", nil, adminCookie, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"removed":1`) {
		t.Fatalf("sweep-leases expected removed=1, got %d %s", resp.StatusCode, raw)
	}

	// 2) Connect a real desktop host tunnel over WS + yamux -> inspect GET /admin/api/hosts -> force disconnect
	hostIDObj := newTestIdentity(t)
	hWS, _, err := websocket.Dial(wsCtx, wsBase+"/v1/host/connect", nil)
	if err != nil {
		t.Fatalf("host connect ws dial: %v", err)
	}
	defer hWS.CloseNow()
	_, chRaw, err := hWS.Read(wsCtx)
	if err != nil {
		t.Fatalf("read challenge: %v", err)
	}
	var ch connectproto.HostChallengePayload
	_ = json.Unmarshal(chRaw, &ch)
	authTs := now.UnixMilli()
	hostSig := ed25519.Sign(hostIDObj.priv, connectproto.HostChallengeMessage(ch.Challenge, authTs))
	authBytes, _ := json.Marshal(connectproto.HostAuthPayload{
		HostPubKeyB64: hostIDObj.pubB64,
		HostName:      "Workstation-Alpha",
		TsMs:          authTs,
		SignatureB64:  connectproto.EncodeB64(hostSig),
	})
	_ = hWS.Write(wsCtx, websocket.MessageText, authBytes)
	_, resRaw, err := hWS.Read(wsCtx)
	if err != nil {
		t.Fatalf("read auth result: %v", err)
	}
	var authRes connectproto.HostAuthResult
	_ = json.Unmarshal(resRaw, &authRes)
	if !authRes.OK {
		t.Fatalf("host auth failed: %+v", authRes)
	}

	netConn := websocket.NetConn(context.Background(), hWS, websocket.MessageBinary)
	yCfg := yamux.DefaultConfig()
	yCfg.LogOutput = io.Discard
	yClient, err := yamux.Client(netConn, yCfg)
	if err != nil {
		t.Fatalf("yamux client: %v", err)
	}
	defer yClient.Close()

	ctrlStream, err := yClient.OpenStream()
	if err != nil {
		t.Fatalf("open control stream: %v", err)
	}
	statePayload, _ := json.Marshal(connectproto.HostSyncState{
		HostName:             "Workstation-Alpha",
		Routes:               []connectproto.RouteCandidate{{Kind: connectproto.RouteLAN, BaseURL: "http://192.168.1.10:39000", Priority: 1}},
		AuthorizedDevicePubs: []string{"phone-pub-1", "phone-pub-2"},
	})
	_ = json.NewEncoder(ctrlStream).Encode(connectproto.ControlMessage{Type: "sync_state", Data: statePayload})

	// Poll /admin/api/hosts until stateSynced is reflected
	var hostsRes struct {
		Hosts []AdminHostSummary `json:"hosts"`
	}
	deadline = time.Now().Add(500 * time.Millisecond)
	for {
		resp, raw = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/hosts", nil, adminCookie, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /admin/api/hosts: %d %s", resp.StatusCode, raw)
		}
		_ = json.Unmarshal(raw, &hostsRes)
		if len(hostsRes.Hosts) == 1 && hostsRes.Hosts[0].StateSynced {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 1 synced host, got %+v", hostsRes.Hosts)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if hostsRes.Hosts[0].HostName != "Workstation-Alpha" || hostsRes.Hosts[0].PairedDevicesCount != 2 || hostsRes.Hosts[0].MaxStreams != MaxConcurrentStreamsPerHost {
		t.Fatalf("unexpected host telemetry: %+v", hostsRes.Hosts[0])
	}

	// Force disconnect host -> removed & audited
	resp, raw = doCookieReq(t, ts.URL, http.MethodPost, "/admin/api/hosts/"+authRes.HostID+"/disconnect", nil, adminCookie, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disconnect host failed: %d %s", resp.StatusCode, raw)
	}
	if srv.HostsOnline() != 0 {
		t.Fatalf("expected 0 hosts online after disconnect, got %d", srv.HostsOnline())
	}

	// 3) Push status: dispatch 1 success + 1 failure -> verify counters & ZERO secret leakage
	_ = srv.push.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{PushChannel: "fcm", PushToken: "tok-1", Title: "T", Body: "B"})
	_ = srv.push.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{PushChannel: "fcm", PushToken: "tok-2", Title: "T", Body: "B"})
	resp, raw = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/push/status", nil, adminCookie, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("push/status failed: %d %s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "super-secret-fcm-bearer-must-never-leak") {
		t.Fatalf("push/status leaked secret bearer token!")
	}
	var pushSt PushStatusResponse
	_ = json.Unmarshal(raw, &pushSt)
	if pushSt.TotalSent != 1 || pushSt.TotalFailed != 1 || len(pushSt.Channels) != 4 {
		t.Fatalf("unexpected push status: %+v", pushSt)
	}

	// 4) Runtime events & System health
	resp, raw = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/events", nil, adminCookie, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"host_force_disconnected"`) {
		t.Fatalf("events expected host_force_disconnected, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/system", nil, adminCookie, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"goVersion"`) || !strings.Contains(string(raw), `"maxConcurrentStreamsPerHost"`) {
		t.Fatalf("system health unexpected response: %d %s", resp.StatusCode, raw)
	}
}

func TestAdminStatelessModeWorksInMemory(t *testing.T) {
	srv, err := NewServer(ServerConfig{
		AdminEnabled:  true,
		AdminUser:     "memadmin",
		AdminPassword: "MemoryOnlyPass!9",
	})
	if err != nil {
		t.Fatalf("NewServer stateless with admin: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, raw, c := loginForCookie(t, ts.URL, "memadmin", "MemoryOnlyPass!9", nil)
	if resp.StatusCode != http.StatusOK || c == nil {
		t.Fatalf("stateless admin login failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doCookieReq(t, ts.URL, http.MethodGet, "/admin/api/overview", nil, c, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"syncEnabled":false`) {
		t.Fatalf("stateless overview expected syncEnabled=false, got %d %s", resp.StatusCode, raw)
	}
}
