package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func sendSignedRoutesReq(t *testing.T, baseURL string, dev testIdentity, hostID string, tsMs int64, nonce string) (*http.Response, []byte) {
	t.Helper()
	sig := connectproto.SignEdgeAuth(dev.priv, hostID, tsMs, nonce)
	req, err := http.NewRequest(http.MethodGet, baseURL+"/v1/hosts/"+hostID+"/routes", nil)
	if err != nil {
		t.Fatalf("NewRequest routes: %v", err)
	}
	req.Header.Set("X-StarHelm-Device-Pub", dev.pubB64)
	req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
	req.Header.Set("X-StarHelm-Nonce", nonce)
	req.Header.Set("X-StarHelm-Sig", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do routes: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func TestWave42RequestBreakdown24h(t *testing.T) {
	env := newSyncTestEnv(t, "adm-w42-breakdown", time.Hour)
	inv := env.createInvite("w42-breakdown", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	device := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	// 1) Space init -> syncObject (+1)
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}

	// 2) GET /objects (200 + 304) -> syncList (+2)
	listPath := fmt.Sprintf("/v1/sync/spaces/%s/objects", spaceID)
	resp, raw = env.signedReq(desk, http.MethodGet, listPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET objects #1 failed: %d %s", resp.StatusCode, raw)
	}
	listETag := resp.Header.Get("ETag")
	if listETag == "" {
		t.Fatalf("expected non-empty list ETag")
	}
	resp, raw = env.signedReq(desk, http.MethodGet, listPath, nil, map[string]string{
		"If-None-Match": listETag,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("GET objects #2 (304) failed: %d %s", resp.StatusCode, raw)
	}

	// 3) PUT / GET(200) / GET(304) / DELETE / GET(404) on leases/test.lease.enc -> syncLease (+5)
	leasePath := fmt.Sprintf("/v1/sync/spaces/%s/objects/leases/test.lease.enc", spaceID)
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, []byte("lease-enc-payload"), map[string]string{
		"X-Lease-TTL-Sec": "60",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT lease failed: %d %s", resp.StatusCode, raw)
	}
	leaseETag := resp.Header.Get("ETag")

	resp, raw = env.signedReq(desk, http.MethodGet, leasePath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET lease #1 failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(desk, http.MethodGet, leasePath, nil, map[string]string{
		"If-None-Match": leaseETag,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("GET lease #2 (304) failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(desk, http.MethodDelete, leasePath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE lease failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(desk, http.MethodGet, leasePath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET deleted lease (404) failed: %d %s", resp.StatusCode, raw)
	}

	// 4) PUT / GET(200) / GET(304) / DELETE on hosts/{desk.hostID}/ops/0001.enc -> syncObject (+4; total syncObject=5)
	objPath := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/0001.enc", spaceID, desk.hostID)
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("op-ciphertext"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT object failed: %d %s", resp.StatusCode, raw)
	}
	objETag := resp.Header.Get("ETag")

	resp, raw = env.signedReq(desk, http.MethodGet, objPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET object #1 failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(desk, http.MethodGet, objPath, nil, map[string]string{
		"If-None-Match": objETag,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("GET object #2 (304) failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(desk, http.MethodDelete, objPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE object failed: %d %s", resp.StatusCode, raw)
	}

	// 5) GET /v1/hosts/h1/routes (2 calls) -> connectProxy (+2)
	for i := 0; i < 2; i++ {
		resp, raw = sendSignedRoutesReq(t, env.ts.URL, device, "h1", env.nowFunc().UnixMilli(), env.nextNonce())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /v1/hosts/h1/routes #%d failed: %d %s", i+1, resp.StatusCode, raw)
		}
	}

	// 6) Fetch /admin/api/overview and verify exact breakdown & sum
	resp, raw = env.adminReq(http.MethodGet, "/admin/api/overview", nil, env.adminToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/api/overview failed: %d %s", resp.StatusCode, raw)
	}
	var ov AdminOverviewResponse
	if err := json.Unmarshal(raw, &ov); err != nil {
		t.Fatalf("unmarshal overview: %v (raw=%s)", err, raw)
	}
	if ov.RequestBreakdown24h == nil {
		t.Fatalf("expected non-nil requestBreakdown24h in overview response: %s", raw)
	}
	b := ov.RequestBreakdown24h
	if b.SyncList != 2 {
		t.Errorf("syncList: want 2, got %d", b.SyncList)
	}
	if b.SyncLease != 5 {
		t.Errorf("syncLease: want 5, got %d", b.SyncLease)
	}
	if b.SyncObject != 5 {
		t.Errorf("syncObject: want 5 (1 init + 4 object ops), got %d", b.SyncObject)
	}
	if b.ConnectProxy != 2 {
		t.Errorf("connectProxy: want 2, got %d", b.ConnectProxy)
	}
	sum := b.SyncList + b.SyncLease + b.SyncObject + b.ConnectProxy
	if ov.Requests24h != sum || ov.Requests24h != 14 {
		t.Errorf("requests24h mismatch: requests24h=%d, breakdownSum=%d, breakdown=%+v", ov.Requests24h, sum, *b)
	}

	// 7) Advance clock 25 hours and verify rolling 24h window expires all buckets cleanly
	env.advance(25 * time.Hour)
	env.adminCookie = env.adminLogin("admin", testAdminPassword)
	resp, raw = env.adminReq(http.MethodGet, "/admin/api/overview", nil, env.adminToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/api/overview after 25h failed: %d %s", resp.StatusCode, raw)
	}
	ov = AdminOverviewResponse{}
	if err := json.Unmarshal(raw, &ov); err != nil {
		t.Fatalf("unmarshal overview after 25h: %v", err)
	}
	if ov.RequestBreakdown24h == nil {
		t.Fatalf("expected non-nil requestBreakdown24h after 25h")
	}
	if ov.Requests24h != 0 || ov.RequestBreakdown24h.SyncList != 0 || ov.RequestBreakdown24h.SyncLease != 0 ||
		ov.RequestBreakdown24h.SyncObject != 0 || ov.RequestBreakdown24h.ConnectProxy != 0 {
		t.Fatalf("expected all 24h counters rolled to 0 after 25h, got reqs=%d breakdown=%+v", ov.Requests24h, *ov.RequestBreakdown24h)
	}
}

func TestWave42RequestBreakdownConnectOnly(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	srv, err := NewServer(ServerConfig{
		AdminEnabled:  true,
		AdminUser:     "admin",
		AdminPassword: testAdminPassword,
		NowFunc:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Login to admin
	loginBody, _ := json.Marshal(map[string]string{
		"username": "admin",
		"password": testAdminPassword,
	})
	loginResp, err := http.Post(ts.URL+"/admin/api/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	defer loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("admin login status: %d", loginResp.StatusCode)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == AdminSessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil {
		t.Fatalf("missing admin session cookie")
	}

	// Send 1 signed routes request
	dev := newTestIdentity(t)
	resp, raw := sendSignedRoutesReq(t, ts.URL, dev, "h1", now.UnixMilli(), "nonce-connect-only-1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("routes failed: %d %s", resp.StatusCode, raw)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/admin/api/overview", nil)
	req.AddCookie(sessionCookie)
	ovResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("overview req: %v", err)
	}
	defer ovResp.Body.Close()
	ovRaw, _ := io.ReadAll(ovResp.Body)
	if ovResp.StatusCode != http.StatusOK {
		t.Fatalf("overview status: %d %s", ovResp.StatusCode, ovRaw)
	}
	var ov AdminOverviewResponse
	if err := json.Unmarshal(ovRaw, &ov); err != nil {
		t.Fatalf("unmarshal overview: %v", err)
	}
	if ov.RequestBreakdown24h == nil {
		t.Fatalf("expected requestBreakdown24h even when syncStore is nil")
	}
	if ov.Requests24h != 1 || ov.RequestBreakdown24h.ConnectProxy != 1 ||
		ov.RequestBreakdown24h.SyncList != 0 || ov.RequestBreakdown24h.SyncLease != 0 || ov.RequestBreakdown24h.SyncObject != 0 {
		t.Fatalf("unexpected connect-only breakdown: reqs=%d breakdown=%+v", ov.Requests24h, *ov.RequestBreakdown24h)
	}
}
