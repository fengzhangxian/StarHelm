package relay

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

type testIdentity struct {
	pub    ed25519.PublicKey
	priv   ed25519.PrivateKey
	pubB64 string
	hostID string
}

func newTestIdentity(t *testing.T) testIdentity {
	t.Helper()
	pub, priv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	return testIdentity{
		pub:    pub,
		priv:   priv,
		pubB64: connectproto.EncodeB64(pub),
		hostID: connectproto.DeriveHostID(pub),
	}
}

func makeSignedGroup(t *testing.T, root testIdentity, signer testIdentity, signerHostID string, epoch int, members []domain.SyncGroupMember, signedAt time.Time) domain.SyncSpaceGroup {
	t.Helper()
	g := domain.SyncSpaceGroup{
		ProtocolMajor: domain.SyncProtocolMajor,
		ProtocolMinor: domain.SyncProtocolMinor,
		SpaceID:       DeriveSpaceID(root.pub),
		SpacePubKey:   root.pubB64,
		RecoveryXPub:  "recovery-xpub-placeholder",
		Epoch:         epoch,
		Members:       members,
		WrappedEpochKeys: map[string]domain.WrappedEpochKey{
			"recovery": {EphemeralXPub: "e", Nonce: "n", Ciphertext: "c"},
		},
		SignerHostID: signerHostID,
		SignerPubKey: signer.pubB64,
		SignedAt:     signedAt.UTC(),
	}
	payload, err := CanonicalGroupSignPayload(g)
	if err != nil {
		t.Fatalf("CanonicalGroupSignPayload: %v", err)
	}
	g.Signature = connectproto.EncodeB64(ed25519.Sign(signer.priv, payload))
	return g
}

type syncTestEnv struct {
	t           *testing.T
	dir         string
	srv         *Server
	ts          *httptest.Server
	adminToken  string
	adminCookie *http.Cookie
	clockMu     sync.Mutex
	now         time.Time
	nonceSeq    atomic.Int64
}

const testAdminPassword = "AdminTestPass123!"

func newSyncTestEnv(t *testing.T, adminToken string, sweepInterval time.Duration) *syncTestEnv {
	t.Helper()
	dir := t.TempDir()
	env := &syncTestEnv{
		t:          t,
		dir:        dir,
		adminToken: adminToken,
		now:        time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
	}
	cfg := ServerConfig{
		SyncDataDir:        dir,
		AdminToken:         adminToken,
		LeaseSweepInterval: sweepInterval,
		NowFunc:            env.nowFunc,
	}
	if strings.TrimSpace(adminToken) != "" {
		cfg.AdminEnabled = true
		cfg.AdminUser = "admin"
		cfg.AdminPassword = testAdminPassword
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	env.srv = srv
	env.ts = ts
	t.Cleanup(func() {
		ts.Close()
		_ = srv.Close()
	})
	if cfg.AdminEnabled {
		env.adminCookie = env.adminLogin("admin", testAdminPassword)
	}
	return env
}

func (e *syncTestEnv) adminLogin(username, password string) *http.Cookie {
	e.t.Helper()
	b, _ := json.Marshal(map[string]string{
		"username": username,
		"password": password,
	})
	resp, err := http.Post(e.ts.URL+"/admin/api/auth/login", "application/json", bytes.NewReader(b))
	if err != nil {
		e.t.Fatalf("admin login request: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("admin login failed: %d %s", resp.StatusCode, string(raw))
	}
	for _, c := range resp.Cookies() {
		if c.Name == AdminSessionCookieName {
			return c
		}
	}
	e.t.Fatalf("admin login did not set %s cookie", AdminSessionCookieName)
	return nil
}

func (e *syncTestEnv) nowFunc() time.Time {
	e.clockMu.Lock()
	defer e.clockMu.Unlock()
	return e.now
}

func (e *syncTestEnv) advance(d time.Duration) {
	e.clockMu.Lock()
	e.now = e.now.Add(d)
	e.clockMu.Unlock()
}

func (e *syncTestEnv) nextNonce() string {
	n := e.nonceSeq.Add(1)
	return fmt.Sprintf("nonce-%08d", n)
}

func (e *syncTestEnv) adminReq(method, path string, body any, token string) (*http.Response, []byte) {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, rdr)
	if err != nil {
		e.t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		if token == e.adminToken && e.adminCookie != nil {
			req.AddCookie(e.adminCookie)
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("Do(%s %s): %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func (e *syncTestEnv) createInvite(note string, ttlHours int, quotaBytes int64) SyncInviteToken {
	e.t.Helper()
	resp, raw := e.adminReq(http.MethodPost, "/admin/api/invites", map[string]any{
		"note":           note,
		"expiresInHours": ttlHours,
		"quotaBytes":     quotaBytes,
	}, e.adminToken)
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("create invite failed: %d %s", resp.StatusCode, string(raw))
	}
	var inv SyncInviteToken
	if err := json.Unmarshal(raw, &inv); err != nil {
		e.t.Fatalf("unmarshal invite: %v", err)
	}
	return inv
}

func (e *syncTestEnv) initSpace(spaceID string, g domain.SyncSpaceGroup, inviteToken string, xff string) (*http.Response, []byte) {
	e.t.Helper()
	b, err := json.Marshal(SyncSpaceInitRequest{
		Group:       g,
		InviteToken: inviteToken,
	})
	if err != nil {
		e.t.Fatalf("marshal init req: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, e.ts.URL+"/v1/sync/spaces/"+spaceID+"/init", bytes.NewReader(b))
	if err != nil {
		e.t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("Do init: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func (e *syncTestEnv) signedReq(id testIdentity, method, reqPath string, body []byte, extraHeaders map[string]string, customTsMs *int64, customNonce string) (*http.Response, []byte) {
	e.t.Helper()
	tsMs := e.nowFunc().UnixMilli()
	if customTsMs != nil {
		tsMs = *customTsMs
	}
	nonce := customNonce
	if nonce == "" {
		nonce = e.nextNonce()
	}
	sig := SignSyncRequest(id.priv, method, reqPath, body, tsMs, nonce)
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, e.ts.URL+reqPath, rdr)
	if err != nil {
		e.t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("X-StarHelm-Pub", id.pubB64)
	req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
	req.Header.Set("X-StarHelm-Nonce", nonce)
	req.Header.Set("X-StarHelm-Sig", sig)
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("Do(%s %s): %v", method, reqPath, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func TestSyncMailboxStatelessModeDisabled(t *testing.T) {
	srv, err := NewServer(ServerConfig{})
	if err != nil {
		t.Fatalf("NewServer stateless: %v", err)
	}
	defer srv.Close()
	if srv.syncStore != nil {
		t.Fatalf("expected nil syncStore in stateless mode")
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	root := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, nil, time.Now())
	body, _ := json.Marshal(SyncSpaceInitRequest{Group: g})

	resp, _ := http.Post(ts.URL+"/v1/sync/spaces/"+spaceID+"/init", "application/json", bytes.NewReader(body))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stateless init expected 404, got %d", resp.StatusCode)
	}

	resp, _ = http.Get(ts.URL + "/v1/sync/spaces/" + spaceID + "/objects")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stateless objects expected 404, got %d", resp.StatusCode)
	}

	resp, _ = http.Get(ts.URL + "/admin")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled admin expected 404, got %d", resp.StatusCode)
	}
}

func TestSyncInviteOnlyEnforcementAndRateLimit(t *testing.T) {
	env := newSyncTestEnv(t, "secret-admin-token", time.Minute)
	root1 := newTestIdentity(t)
	desk1 := newTestIdentity(t)
	space1 := DeriveSpaceID(root1.pub)

	g1 := makeSignedGroup(t, root1, root1, "root", 1, []domain.SyncGroupMember{
		{HostID: desk1.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk1.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	// 1) Missing invite token -> 403
	resp, raw := env.initSpace(space1, g1, "", "10.0.0.1")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without invite, got %d: %s", resp.StatusCode, raw)
	}

	// 2) Bad invite token -> 403
	resp, raw = env.initSpace(space1, g1, "sh_inv_bogus", "10.0.0.1")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 with bogus invite, got %d: %s", resp.StatusCode, raw)
	}

	// 3) Valid one-time invite with custom quota -> 201
	customQuota := int64(256 * 1024 * 1024)
	inv := env.createInvite("user-1", 24, customQuota)
	resp, raw = env.initSpace(space1, g1, inv.Token, "10.0.0.1")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 with valid invite, got %d: %s", resp.StatusCode, raw)
	}
	var initRes SyncSpaceInitResponse
	if err := json.Unmarshal(raw, &initRes); err != nil {
		t.Fatalf("unmarshal initRes: %v", err)
	}
	if !initRes.OK || initRes.SpaceID != space1 || initRes.ETag == "" || initRes.QuotaBytes != customQuota {
		t.Fatalf("unexpected initRes: %+v", initRes)
	}
	// Verify spaces/{spaceId}/group.json persisted on disk
	if _, err := os.Stat(filepath.Join(env.dir, "spaces", space1, "group.json")); err != nil {
		t.Fatalf("expected persisted group.json on disk: %v", err)
	}

	// 4) Duplicate spaceId -> 409 Conflict (and does NOT consume a fresh invite!)
	freshInv := env.createInvite("unused-check", 24, 0)
	resp, raw = env.initSpace(space1, g1, freshInv.Token, "10.0.0.2")
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 duplicate spaceId, got %d: %s", resp.StatusCode, raw)
	}

	// 5) Reuse consumed invite token on a new space -> 403
	root2 := newTestIdentity(t)
	space2 := DeriveSpaceID(root2.pub)
	g2 := makeSignedGroup(t, root2, root2, "root", 1, nil, env.nowFunc())
	resp, raw = env.initSpace(space2, g2, inv.Token, "10.0.0.2")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on reused invite, got %d: %s", resp.StatusCode, raw)
	}

	// Verify freshInv was NOT consumed by the 409 conflict and works for space2!
	resp, raw = env.initSpace(space2, g2, freshInv.Token, "10.0.0.2")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 using unconsumed freshInv, got %d: %s", resp.StatusCode, raw)
	}

	// 6) IP rate limit: 5 requests/min per client IP -> 6th returns 429
	root3 := newTestIdentity(t)
	space3 := DeriveSpaceID(root3.pub)
	g3 := makeSignedGroup(t, root3, root3, "root", 1, nil, env.nowFunc())
	for i := 0; i < 5; i++ {
		resp, _ = env.initSpace(space3, g3, "bad", "192.168.50.9")
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("req %d expected 403, got %d", i+1, resp.StatusCode)
		}
	}
	resp, raw = env.initSpace(space3, g3, "bad", "192.168.50.9")
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th req expected 429 rate_limited, got %d: %s", resp.StatusCode, raw)
	}
}

func TestSyncIsolationRolesAndAuthGuards(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	// Switch to open mode for easy multi-space setup
	resp, raw := env.adminReq(http.MethodPut, "/admin/api/config", map[string]any{"registrationMode": RegistrationModeOpen}, "adm")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set open mode: %d %s", resp.StatusCode, raw)
	}

	rootA := newTestIdentity(t)
	deskA1 := newTestIdentity(t)
	deskA2 := newTestIdentity(t)
	mobA := newTestIdentity(t)
	spaceA := DeriveSpaceID(rootA.pub)
	groupA := makeSignedGroup(t, rootA, rootA, "root", 1, []domain.SyncGroupMember{
		{HostID: deskA1.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: deskA1.pubB64, AddedAt: env.nowFunc()},
		{HostID: deskA2.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: deskA2.pubB64, AddedAt: env.nowFunc()},
		{HostID: mobA.hostID, Role: domain.SyncRoleMobileClient, PubKey: mobA.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw = env.initSpace(spaceA, groupA, "", "10.0.1.1")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init spaceA: %d %s", resp.StatusCode, raw)
	}

	rootB := newTestIdentity(t)
	deskB := newTestIdentity(t)
	spaceB := DeriveSpaceID(rootB.pub)
	groupB := makeSignedGroup(t, rootB, rootB, "root", 1, []domain.SyncGroupMember{
		{HostID: deskB.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: deskB.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw = env.initSpace(spaceB, groupB, "", "10.0.1.2")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init spaceB: %d %s", resp.StatusCode, raw)
	}

	// Cross-space isolation: deskA1 cannot read or write spaceB -> 403
	resp, _ = env.signedReq(deskA1, http.MethodGet, "/v1/sync/spaces/"+spaceB+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-space GET expected 403, got %d", resp.StatusCode)
	}
	resp, _ = env.signedReq(deskA1, http.MethodPut, "/v1/sync/spaces/"+spaceB+"/objects/hosts/"+deskA1.hostID+"/ops/1.enc", []byte("x"), nil, nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-space PUT expected 403, got %d", resp.StatusCode)
	}

	// Host write isolation: deskA1 cannot write into hosts/<deskA2>/... -> 403
	resp, _ = env.signedReq(deskA1, http.MethodPut, "/v1/sync/spaces/"+spaceA+"/objects/hosts/"+deskA2.hostID+"/ops/0001.enc", []byte("cipher"), nil, nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-host PUT expected 403, got %d", resp.StatusCode)
	}

	// deskA2 writes its own op chunk -> 200
	opKeyA2 := "/v1/sync/spaces/" + spaceA + "/objects/hosts/" + deskA2.hostID + "/ops/0001.enc"
	resp, _ = env.signedReq(deskA2, http.MethodPut, opKeyA2, []byte("cipher-a2"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("own-host PUT expected 200, got %d", resp.StatusCode)
	}

	// mobile_client: 403 forbidden_role on group.json and leases/*, allowed on hosts/<mobileId>/ops/*
	resp, raw = env.signedReq(mobA, http.MethodPut, "/v1/sync/spaces/"+spaceA+"/objects/group.json", []byte("{}"), nil, nil, "")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "forbidden_role") {
		t.Fatalf("mobile PUT group.json expected 403 forbidden_role, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(mobA, http.MethodPut, "/v1/sync/spaces/"+spaceA+"/objects/leases/task1.lease.enc", []byte("l"), nil, nil, "")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "forbidden_role") {
		t.Fatalf("mobile PUT leases/* expected 403 forbidden_role, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(mobA, http.MethodDelete, opKeyA2, nil, nil, nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("mobile DELETE other host expected 403, got %d %s", resp.StatusCode, raw)
	}
	mobOpPath := "/v1/sync/spaces/" + spaceA + "/objects/hosts/" + mobA.hostID + "/ops/0001.enc"
	resp, raw = env.signedReq(mobA, http.MethodPut, mobOpPath, []byte("mobile-quick-capture"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mobile PUT own ops expected 200, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(mobA, http.MethodGet, mobOpPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK || string(raw) != "mobile-quick-capture" {
		t.Fatalf("mobile GET own ops expected 200 + payload, got %d %s", resp.StatusCode, raw)
	}

	// desktop_admin CAN delete another host's ops chunk (for revocation old-chunk cleanup) -> 204
	resp, _ = env.signedReq(deskA1, http.MethodDelete, opKeyA2, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("desktop_admin DELETE other host expected 204, got %d", resp.StatusCode)
	}

	// Clock skew > 60s -> 401 clock_skew with serverTimeMs
	skewTs := env.nowFunc().Add(-90 * time.Second).UnixMilli()
	resp, raw = env.signedReq(deskA1, http.MethodGet, "/v1/sync/spaces/"+spaceA+"/objects", nil, nil, &skewTs, "")
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(raw), `"code":"clock_skew"`) || !strings.Contains(string(raw), `"serverTimeMs"`) {
		t.Fatalf("clock skew expected 401 clock_skew, got %d %s", resp.StatusCode, raw)
	}

	// Replay nonce -> 403
	fixedNonce := "replay-test-nonce-1234"
	resp, _ = env.signedReq(deskA1, http.MethodGet, "/v1/sync/spaces/"+spaceA+"/objects", nil, nil, nil, fixedNonce)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first nonce use expected 200, got %d", resp.StatusCode)
	}
	resp, _ = env.signedReq(deskA1, http.MethodGet, "/v1/sync/spaces/"+spaceA+"/objects", nil, nil, nil, fixedNonce)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("replayed nonce expected 403, got %d", resp.StatusCode)
	}

	// Path traversal in prefix rejected
	resp, _ = env.signedReq(deskA1, http.MethodGet, "/v1/sync/spaces/"+spaceA+"/objects?prefix=../other", nil, nil, nil, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("prefix traversal expected 400, got %d", resp.StatusCode)
	}
}

func TestSyncCASRaceSafety(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("cas", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	leasePath := "/v1/sync/spaces/" + spaceID + "/objects/leases/dispatch-lock.lease.enc"

	// Concurrent race with If-None-Match: * — strictly 1 winner (200), all others 412
	const workers = 10
	var wins, conflicts atomic.Int32
	var winETag sync.Map
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			r, _ := env.signedReq(desk, http.MethodPut, leasePath, []byte(fmt.Sprintf("claim-%d", idx)), map[string]string{
				"If-None-Match": "*",
			}, nil, "")
			switch r.StatusCode {
			case http.StatusOK:
				wins.Add(1)
				winETag.Store("etag", r.Header.Get("ETag"))
			case http.StatusPreconditionFailed:
				conflicts.Add(1)
			default:
				t.Errorf("unexpected status %d", r.StatusCode)
			}
		}(i)
	}
	wg.Wait()

	if wins.Load() != 1 || conflicts.Load() != workers-1 {
		t.Fatalf("expected 1 win and %d 412s, got wins=%d conflicts=%d", workers-1, wins.Load(), conflicts.Load())
	}

	etagVal, _ := winETag.Load("etag")
	etag := etagVal.(string)

	// If-Match wrong etag -> 412
	resp, _ = env.signedReq(desk, http.MethodPut, leasePath, []byte("renew"), map[string]string{"If-Match": "wrong-etag"}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("wrong If-Match expected 412, got %d", resp.StatusCode)
	}

	// If-Match correct etag -> 200 + updated ETag
	resp, _ = env.signedReq(desk, http.MethodPut, leasePath, []byte("renew-ok"), map[string]string{"If-Match": etag}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("matching If-Match expected 200, got %d", resp.StatusCode)
	}
	newETag := resp.Header.Get("ETag")
	if newETag == "" || newETag == etag {
		t.Fatalf("expected new ETag after update, old=%s new=%s", etag, newETag)
	}

	// DELETE with stale If-Match -> 412; with matching If-Match -> 204
	resp, _ = env.signedReq(desk, http.MethodDelete, leasePath, nil, map[string]string{"If-Match": etag}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("stale DELETE If-Match expected 412, got %d", resp.StatusCode)
	}
	resp, _ = env.signedReq(desk, http.MethodDelete, leasePath, nil, map[string]string{"If-Match": newETag}, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("matching DELETE If-Match expected 204, got %d", resp.StatusCode)
	}
}

func TestSyncQuotaExemptionsAndElasticCompaction(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	// Quota = 2000 bytes (group.json is ~400-500 bytes, leaving ~1500 bytes)
	const quota int64 = 2000
	inv := env.createInvite("small-quota", 24, quota)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	// Query current usedBytes
	resp, raw = env.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list: %d %s", resp.StatusCode, raw)
	}
	var listRes SyncObjectsListResponse
	_ = json.Unmarshal(raw, &listRes)
	if listRes.QuotaBytes != quota {
		t.Fatalf("expected quota %d, got %d", quota, listRes.QuotaBytes)
	}

	// Fill up to near quota: leave 50 bytes remaining
	fillSize := int(quota - listRes.UsedBytes - 50)
	if fillSize <= 0 {
		t.Fatalf("unexpected fillSize %d (used=%d)", fillSize, listRes.UsedBytes)
	}
	op1Path := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/ops/0001.enc"
	resp, raw = env.signedReq(desk, http.MethodPut, op1Path, bytes.Repeat([]byte("a"), fillSize), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fill PUT expected 200, got %d %s", resp.StatusCode, raw)
	}

	// Normal PUT of 150 bytes exceeds 2000 quota -> 507 quota_exceeded
	op2Path := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/ops/0002.enc"
	resp, raw = env.signedReq(desk, http.MethodPut, op2Path, bytes.Repeat([]byte("b"), 150), nil, nil, "")
	if resp.StatusCode != http.StatusInsufficientStorage || !strings.Contains(string(raw), `"code":"quota_exceeded"`) {
		t.Fatalf("over-quota PUT expected 507 quota_exceeded, got %d %s", resp.StatusCode, raw)
	}

	// leases/* PUT WITHOUT X-Lease-TTL-Sec is NOT quota-exempt -> 507
	leasePath := "/v1/sync/spaces/" + spaceID + "/objects/leases/exempt.lease.enc"
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, bytes.Repeat([]byte("L"), 200), nil, nil, "")
	if resp.StatusCode != http.StatusInsufficientStorage || !strings.Contains(string(raw), `"code":"quota_exceeded"`) {
		t.Fatalf("leases/* PUT without TTL should enforce quota (507), got %d %s", resp.StatusCode, raw)
	}

	// leases/* PUT with TTL > 3600s is NOT quota-exempt -> 507
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, bytes.Repeat([]byte("L"), 200), map[string]string{
		"X-Lease-TTL-Sec": "3601",
	}, nil, "")
	if resp.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("leases/* PUT with TTL>3600 should enforce quota (507), got %d %s", resp.StatusCode, raw)
	}

	// leases/* PUT > MaxLeaseObjectBytes (64KB) -> 413 Request Entity Too Large
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, bytes.Repeat([]byte("L"), MaxLeaseObjectBytes+1), map[string]string{
		"X-Lease-TTL-Sec": "60",
	}, nil, "")
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized leases/* PUT expected 413, got %d %s", resp.StatusCode, raw)
	}

	// leases/* PUT WITH valid X-Lease-TTL-Sec (<=3600) and <=64KB IS exempt from quota even when full!
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, bytes.Repeat([]byte("L"), 200), map[string]string{
		"X-Lease-TTL-Sec": "60",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("leases/* PUT with valid TTL should be quota-exempt, got %d %s", resp.StatusCode, raw)
	}
	// Delete lease so usedBytes is back to 1950 before compaction test
	resp, _ = env.signedReq(desk, http.MethodDelete, leasePath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete lease expected 204, got %d", resp.StatusCode)
	}

	// Compaction PUT (X-Sync-Compaction: 1) allows up to 110% of quota (2200 bytes): 1950 + 200 = 2150 <= 2200 -> 200!
	snapPath := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/snapshots/snap_1.enc"
	resp, raw = env.signedReq(desk, http.MethodPut, snapPath, bytes.Repeat([]byte("s"), 200), map[string]string{
		"X-Sync-Compaction": "1",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("compaction PUT within 10%% buffer expected 200, got %d %s", resp.StatusCode, raw)
	}

	// Compaction PUT exceeding 110% buffer (2150 + 100 = 2250 > 2200) -> 507
	snap2Path := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/snapshots/snap_2.enc"
	resp, _ = env.signedReq(desk, http.MethodPut, snap2Path, bytes.Repeat([]byte("s"), 100), map[string]string{
		"X-Sync-Compaction": "1",
	}, nil, "")
	if resp.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("compaction PUT above 110%% expected 507, got %d", resp.StatusCode)
	}

	// DELETE is ALWAYS exempt from quota (even while currently at 2150 > 2000!)
	resp, _ = env.signedReq(desk, http.MethodDelete, op1Path, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE while over quota expected 204, got %d", resp.StatusCode)
	}

	// After freeing op1, normal PUT succeeds again!
	resp, _ = env.signedReq(desk, http.MethodPut, op2Path, bytes.Repeat([]byte("b"), 150), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT after DELETE freeing space expected 200, got %d", resp.StatusCode)
	}
}

func TestSyncLeaseTTLExpiryCleanup(t *testing.T) {
	env := newSyncTestEnv(t, "adm", 25*time.Millisecond)
	inv := env.createInvite("lease-ttl", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	leaseKey := "leases/intake-auto-expire.lease.enc"
	leasePath := "/v1/sync/spaces/" + spaceID + "/objects/" + leaseKey
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, []byte("opaque-ciphertext-never-decrypted"), map[string]string{
		"X-Lease-TTL-Sec": "30",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lease PUT: %d %s", resp.StatusCode, raw)
	}

	// Still exists before TTL
	resp, _ = env.signedReq(desk, http.MethodGet, leasePath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lease GET before expiry expected 200, got %d", resp.StatusCode)
	}

	// Advance clock past 30s TTL and wait briefly for background sweeper to delete the file on disk
	env.advance(35 * time.Second)
	leaseDiskPath := filepath.Join(env.dir, "spaces", spaceID, filepath.FromSlash(leaseKey))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(leaseDiskPath); os.IsNotExist(err) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(leaseDiskPath); !os.IsNotExist(err) {
		t.Fatalf("expected background sweeper to remove expired lease file on disk")
	}

	// GET returns 404, and If-None-Match: * can immediately re-acquire!
	resp, _ = env.signedReq(desk, http.MethodGet, leasePath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expired lease GET expected 404, got %d", resp.StatusCode)
	}
	resp, _ = env.signedReq(desk, http.MethodPut, leasePath, []byte("new-holder"), map[string]string{
		"If-None-Match": "*",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-acquiring expired lease expected 200, got %d", resp.StatusCode)
	}
}

func TestSyncRootKeyRecoveryWithoutInvite(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("initial", 24, 0)
	root := newTestIdentity(t)
	oldDesk := newTestIdentity(t)
	newDesk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)

	// Note: root is NOT in Members, only SpacePubKey!
	g1 := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: oldDesk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: oldDesk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g1, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	// Old desktop uploads a snapshot
	snapPath := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + oldDesk.hostID + "/snapshots/snap_1.enc"
	resp, _ = env.signedReq(oldDesk, http.MethodPut, snapPath, []byte("encrypted-snapshot-data"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("oldDesk PUT snapshot: %d", resp.StatusCode)
	}

	// Registration mode is still invite_only (and no unused invites exist).
	// New desktop is NOT yet authorized (403).
	resp, _ = env.signedReq(newDesk, http.MethodGet, snapPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("newDesk before recovery expected 403, got %d", resp.StatusCode)
	}

	// Root key (24-word recovery) reads group.json + snapshot with zero inviteToken
	groupPath := "/v1/sync/spaces/" + spaceID + "/objects/group.json"
	resp, raw = env.signedReq(root, http.MethodGet, groupPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("root GET group.json expected 200, got %d %s", resp.StatusCode, raw)
	}
	groupETag := resp.Header.Get("ETag")

	resp, raw = env.signedReq(root, http.MethodGet, snapPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK || string(raw) != "encrypted-snapshot-data" {
		t.Fatalf("root GET snapshot expected 200 + data, got %d", resp.StatusCode)
	}

	// Epoch regression (epoch 1 <= 1) must be rejected -> 409
	gBadEpoch := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: newDesk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: newDesk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	gBadBytes, _ := json.Marshal(gBadEpoch)
	resp, _ = env.signedReq(root, http.MethodPut, groupPath, gBadBytes, map[string]string{"If-Match": groupETag}, nil, "")
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("epoch regression expected 409, got %d", resp.StatusCode)
	}

	// Root signs epoch 2 replacing oldDesk with newDesk using If-Match CAS -> 200
	g2 := makeSignedGroup(t, root, root, "root", 2, []domain.SyncGroupMember{
		{HostID: newDesk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: newDesk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	g2Bytes, _ := json.Marshal(g2)
	resp, raw = env.signedReq(root, http.MethodPut, groupPath, g2Bytes, map[string]string{"If-Match": groupETag}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("root PUT group.json epoch 2 expected 200, got %d %s", resp.StatusCode, raw)
	}

	// Member table updated atomically: newDesk succeeds, revoked oldDesk is now 403!
	resp, _ = env.signedReq(newDesk, http.MethodGet, snapPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("newDesk after recovery expected 200, got %d", resp.StatusCode)
	}
	resp, _ = env.signedReq(oldDesk, http.MethodGet, snapPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked oldDesk expected 403, got %d", resp.StatusCode)
	}
}

func TestSyncWSWakeAndOnlineTracking(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("ws", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	mob := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
		{HostID: mob.hostID, Role: domain.SyncRoleMobileClient, PubKey: mob.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	wsBase := "ws" + strings.TrimPrefix(env.ts.URL, "http")
	wsPath := "/v1/sync/spaces/" + spaceID + "/ws"

	// 1) Desktop connects via header auth
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tsMs1 := env.nowFunc().UnixMilli()
	nonce1 := env.nextNonce()
	sig1 := SignSyncRequest(desk.priv, http.MethodGet, wsPath, nil, tsMs1, nonce1)
	deskWS, _, err := websocket.Dial(ctx, wsBase+wsPath, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"X-StarHelm-Pub":   []string{desk.pubB64},
			"X-StarHelm-Ts":    []string{strconv.FormatInt(tsMs1, 10)},
			"X-StarHelm-Nonce": []string{nonce1},
			"X-StarHelm-Sig":   []string{sig1},
		},
	})
	if err != nil {
		t.Fatalf("desktop ws dial: %v", err)
	}
	defer deskWS.CloseNow()

	// 2) Mobile connects via query-param auth (pub, ts, nonce, sig)
	tsMs2 := env.nowFunc().UnixMilli()
	nonce2 := env.nextNonce()
	sig2 := SignSyncRequest(mob.priv, http.MethodGet, wsPath, nil, tsMs2, nonce2)
	q := url.Values{}
	q.Set("pub", mob.pubB64)
	q.Set("ts", strconv.FormatInt(tsMs2, 10))
	q.Set("nonce", nonce2)
	q.Set("sig", sig2)
	mobWS, _, err := websocket.Dial(ctx, wsBase+wsPath+"?"+q.Encode(), nil)
	if err != nil {
		t.Fatalf("mobile ws dial: %v", err)
	}
	defer mobWS.CloseNow()

	// Check admin overview sees 1 online desktop + 1 online mobile.
	// websocket.Dial returns as soon as HTTP 101 arrives, which can race slightly with
	// server-side subscriber registration under CI scheduling; poll briefly for convergence.
	var ov AdminOverviewResponse
	deadline := time.Now().Add(2 * time.Second)
	for {
		resp, raw = env.adminReq(http.MethodGet, "/admin/api/overview", nil, "adm")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("overview: %d %s", resp.StatusCode, raw)
		}
		ov = AdminOverviewResponse{}
		_ = json.Unmarshal(raw, &ov)
		if ov.OnlineDesktop == 1 && ov.OnlineMobile == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected onlineDesktop=1 onlineMobile=1, got %+v", ov)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Desktop PUTs an object -> both WS clients receive wake JSON
	opKey := "hosts/" + desk.hostID + "/ops/0001.enc"
	resp, _ = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+opKey, []byte("hello-wake"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT op: %d", resp.StatusCode)
	}

	for name, conn := range map[string]*websocket.Conn{"desktop": deskWS, "mobile": mobWS} {
		_, msgBytes, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("%s ws read wake: %v", name, err)
		}
		var ev SyncWakeEvent
		if err := json.Unmarshal(msgBytes, &ev); err != nil {
			t.Fatalf("%s unmarshal wake: %v", name, err)
		}
		if ev.Type != "wake" || ev.SpaceID != spaceID || ev.Key != opKey || ev.HostID != desk.hostID || ev.TsMs == 0 {
			t.Fatalf("%s unexpected wake event: %+v", name, ev)
		}
	}
}

func TestSyncAdminConsoleAndFreezeDeleteLifecycle(t *testing.T) {
	env := newSyncTestEnv(t, "super-secret-admin", time.Minute)

	// 1) Admin HTML served at /admin without header; API requires constant-time token auth
	resp, raw := env.adminReq(http.MethodGet, "/admin", nil, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "StarHelm Relay") {
		t.Fatalf("GET /admin expected 200 HTML, got %d", resp.StatusCode)
	}
	resp, _ = env.adminReq(http.MethodGet, "/admin/api/overview", nil, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin API expected 401, got %d", resp.StatusCode)
	}
	resp, _ = env.adminReq(http.MethodGet, "/admin/api/overview", nil, "wrong-token")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token admin API expected 401, got %d", resp.StatusCode)
	}

	// X-Admin-Token header also works
	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/admin/api/overview", nil)
	req.Header.Set("X-Admin-Token", "super-secret-admin")
	xResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("X-Admin-Token req: %v", err)
	}
	xResp.Body.Close()
	if xResp.StatusCode != http.StatusOK {
		t.Fatalf("X-Admin-Token expected 200, got %d", xResp.StatusCode)
	}

	// 2) Invite create + revoke enforcement
	invRevoked := env.createInvite("to-revoke", 24, 0)
	resp, raw = env.adminReq(http.MethodDelete, "/admin/api/invites/"+invRevoked.Token, nil, env.adminToken)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"revoked"`) {
		t.Fatalf("revoke invite failed: %d %s", resp.StatusCode, raw)
	}
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, _ = env.initSpace(spaceID, g, invRevoked.Token, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked invite expected 403, got %d", resp.StatusCode)
	}

	// 3) Mode switch: closed -> rejects even valid invite; open -> accepts without invite; back to invite_only
	invValid := env.createInvite("valid-inv", 24, 0)
	resp, _ = env.adminReq(http.MethodPut, "/admin/api/config", map[string]any{"registrationMode": RegistrationModeClosed}, env.adminToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set closed: %d", resp.StatusCode)
	}
	resp, _ = env.initSpace(spaceID, g, invValid.Token, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("closed mode expected 403, got %d", resp.StatusCode)
	}

	resp, _ = env.adminReq(http.MethodPut, "/admin/api/config", map[string]any{"registrationMode": RegistrationModeInviteOnly}, env.adminToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set invite_only: %d", resp.StatusCode)
	}
	resp, raw = env.initSpace(spaceID, g, invValid.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init with valid invite expected 201, got %d %s", resp.StatusCode, raw)
	}

	// Upload objects of each category to verify object breakdown stats
	env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/hosts/"+desk.hostID+"/ops/0001.enc", []byte("op1"), nil, nil, "")
	env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/hosts/"+desk.hostID+"/snapshots/snap_1.enc", []byte("sn1"), nil, nil, "")
	env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/blobs/abc.enc", []byte("bl1"), nil, nil, "")
	env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/leases/l1.lease.enc", []byte("ls1"), nil, nil, "")

	// 4) Remark + Quota edit
	newQuota := int64(2 * 1024 * 1024 * 1024)
	resp, raw = env.adminReq(http.MethodPatch, "/admin/api/spaces/"+spaceID, map[string]any{
		"remark":     "Main Workstation",
		"quotaBytes": newQuota,
	}, env.adminToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch space: %d %s", resp.StatusCode, raw)
	}
	var sum SyncSpaceAdminSummary
	_ = json.Unmarshal(raw, &sum)
	if sum.Remark != "Main Workstation" || sum.QuotaBytes != newQuota {
		t.Fatalf("unexpected updated summary: %+v", sum)
	}
	if sum.Objects.Ops != 1 || sum.Objects.Snapshots != 1 || sum.Objects.Blobs != 1 || sum.Objects.Leases != 1 {
		t.Fatalf("unexpected object breakdown: %+v", sum.Objects)
	}

	// 5) Freeze -> PUT returns 403 space_frozen; GET still works; Unfreeze -> PUT works again
	resp, _ = env.adminReq(http.MethodPost, "/admin/api/spaces/"+spaceID+"/freeze", nil, env.adminToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("freeze failed: %d", resp.StatusCode)
	}
	op2Path := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/ops/0002.enc"
	resp, raw = env.signedReq(desk, http.MethodPut, op2Path, []byte("blocked"), nil, nil, "")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"code":"space_frozen"`) {
		t.Fatalf("frozen PUT expected 403 space_frozen, got %d %s", resp.StatusCode, raw)
	}
	resp, _ = env.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("frozen GET expected 200, got %d", resp.StatusCode)
	}
	resp, _ = env.adminReq(http.MethodPost, "/admin/api/spaces/"+spaceID+"/unfreeze", nil, env.adminToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unfreeze failed: %d", resp.StatusCode)
	}
	resp, _ = env.signedReq(desk, http.MethodPut, op2Path, []byte("allowed-again"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unfrozen PUT expected 200, got %d", resp.StatusCode)
	}

	// 6) Verify persistence across server reload on same SyncDataDir
	srv2, err := NewServer(ServerConfig{
		SyncDataDir: env.dir,
		AdminToken:  env.adminToken,
		AdminAddr:   "127.0.0.1:8081", // also verify separate AdminAddr isolation!
		NowFunc:     env.nowFunc,
	})
	if err != nil {
		t.Fatalf("reload NewServer: %v", err)
	}
	defer srv2.Close()

	// When AdminAddr is set, public Handler() does NOT expose /admin, while AdminHandler() DOES!
	pubRec := httptest.NewRecorder()
	srv2.Handler().ServeHTTP(pubRec, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if pubRec.Code != http.StatusNotFound {
		t.Fatalf("public handler with AdminAddr set should return 404 on /admin, got %d", pubRec.Code)
	}
	admReq := httptest.NewRequest(http.MethodGet, "/admin/api/spaces", nil)
	admReq.Header.Set("Authorization", "Bearer "+env.adminToken)
	admRec := httptest.NewRecorder()
	srv2.AdminHandler().ServeHTTP(admRec, admReq)
	if admRec.Code != http.StatusOK || !strings.Contains(admRec.Body.String(), "Main Workstation") {
		t.Fatalf("reloaded AdminHandler expected persisted space remark, got %d %s", admRec.Code, admRec.Body.String())
	}

	// 7) Admin DELETE space cleans up disk and metadata
	resp, _ = env.adminReq(http.MethodDelete, "/admin/api/spaces/"+spaceID, nil, env.adminToken)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete space failed: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(env.dir, "spaces", spaceID)); !os.IsNotExist(err) {
		t.Fatalf("expected space directory deleted from disk")
	}
	resp, _ = env.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET deleted space expected 404, got %d", resp.StatusCode)
	}
}

func TestSyncGroupRecoveryXPubImmutableAndSignerPubKeyRequired(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	resp, raw := env.adminReq(http.MethodPut, "/admin/api/config", map[string]any{"registrationMode": RegistrationModeOpen}, "adm")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set open mode: %d %s", resp.StatusCode, raw)
	}

	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	members := []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}

	// 1) Init with empty SignerPubKey must be rejected (400) even with valid root signature
	gEmptySigner := makeSignedGroup(t, root, root, "root", 1, members, env.nowFunc())
	gEmptySigner.SignerPubKey = ""
	payload, err := CanonicalGroupSignPayload(gEmptySigner)
	if err != nil {
		t.Fatalf("CanonicalGroupSignPayload: %v", err)
	}
	gEmptySigner.Signature = connectproto.EncodeB64(ed25519.Sign(root.priv, payload))
	resp, raw = env.initSpace(spaceID, gEmptySigner, "", "10.0.2.1")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("init with empty SignerPubKey expected 400, got %d %s", resp.StatusCode, raw)
	}

	// 2) Valid init succeeds
	g1 := makeSignedGroup(t, root, root, "root", 1, members, env.nowFunc())
	resp, raw = env.initSpace(spaceID, g1, "", "10.0.2.1")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("valid init expected 201, got %d %s", resp.StatusCode, raw)
	}
	groupETag := resp.Header.Get("ETag")
	groupPath := "/v1/sync/spaces/" + spaceID + "/objects/group.json"

	// 3) PUT group.json with empty SignerPubKey must be rejected (400)
	g2EmptySigner := makeSignedGroup(t, root, desk, desk.hostID, 2, members, env.nowFunc())
	g2EmptySigner.SignerPubKey = ""
	p2, _ := CanonicalGroupSignPayload(g2EmptySigner)
	g2EmptySigner.Signature = connectproto.EncodeB64(ed25519.Sign(desk.priv, p2))
	b2Empty, _ := json.Marshal(g2EmptySigner)
	resp, raw = env.signedReq(desk, http.MethodPut, groupPath, b2Empty, map[string]string{"If-Match": groupETag}, nil, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT group.json with empty SignerPubKey expected 400, got %d %s", resp.StatusCode, raw)
	}

	// 4) PUT group.json attempting to mutate RecoveryXPub by desktop_admin must be rejected (403)
	g2BadRec := makeSignedGroup(t, root, desk, desk.hostID, 2, members, env.nowFunc())
	g2BadRec.RecoveryXPub = "attacker-controlled-recovery-xpub"
	pRec, _ := CanonicalGroupSignPayload(g2BadRec)
	g2BadRec.Signature = connectproto.EncodeB64(ed25519.Sign(desk.priv, pRec))
	b2Rec, _ := json.Marshal(g2BadRec)
	resp, raw = env.signedReq(desk, http.MethodPut, groupPath, b2Rec, map[string]string{"If-Match": groupETag}, nil, "")
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("mutating RecoveryXPub expected 400/403, got %d %s", resp.StatusCode, raw)
	}

	// 5) PUT group.json preserving RecoveryXPub and valid SignerPubKey succeeds (200)
	g2Ok := makeSignedGroup(t, root, desk, desk.hostID, 2, members, env.nowFunc())
	b2Ok, _ := json.Marshal(g2Ok)
	resp, raw = env.signedReq(desk, http.MethodPut, groupPath, b2Ok, map[string]string{"If-Match": groupETag}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid epoch 2 PUT expected 200, got %d %s", resp.StatusCode, raw)
	}
}

func TestSyncRevokedMemberWSDisconnectedImmediately(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("ws-revoke", 24, 0)
	root := newTestIdentity(t)
	desk1 := newTestIdentity(t)
	desk2 := newTestIdentity(t)
	mob := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)

	g1 := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk1.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk1.pubB64, AddedAt: env.nowFunc()},
		{HostID: desk2.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk2.pubB64, AddedAt: env.nowFunc()},
		{HostID: mob.hostID, Role: domain.SyncRoleMobileClient, PubKey: mob.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g1, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}
	groupETag := resp.Header.Get("ETag")

	wsBase := "ws" + strings.TrimPrefix(env.ts.URL, "http")
	wsPath := "/v1/sync/spaces/" + spaceID + "/ws"

	dialWS := func(id testIdentity) *websocket.Conn {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tsMs := env.nowFunc().UnixMilli()
		nonce := env.nextNonce()
		sig := SignSyncRequest(id.priv, http.MethodGet, wsPath, nil, tsMs, nonce)
		conn, _, err := websocket.Dial(ctx, wsBase+wsPath, &websocket.DialOptions{
			HTTPHeader: http.Header{
				"X-StarHelm-Pub":   []string{id.pubB64},
				"X-StarHelm-Ts":    []string{strconv.FormatInt(tsMs, 10)},
				"X-StarHelm-Nonce": []string{nonce},
				"X-StarHelm-Sig":   []string{sig},
			},
		})
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		return conn
	}

	wsDesk1 := dialWS(desk1)
	defer wsDesk1.CloseNow()
	wsDesk2 := dialWS(desk2)
	defer wsDesk2.CloseNow()
	wsMob := dialWS(mob)
	defer wsMob.CloseNow()

	// Confirm all 3 are online before revocation (poll briefly to avoid WS registration race)
	var ov AdminOverviewResponse
	deadline := time.Now().Add(300 * time.Millisecond)
	for {
		resp, raw = env.adminReq(http.MethodGet, "/admin/api/overview", nil, "adm")
		_ = json.Unmarshal(raw, &ov)
		if ov.OnlineDesktop == 2 && ov.OnlineMobile == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected onlineDesktop=2 onlineMobile=1 before revoke, got %+v", ov)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// desk1 updates group.json to epoch 2, revoking desk2 and mob
	g2 := makeSignedGroup(t, root, desk1, desk1.hostID, 2, []domain.SyncGroupMember{
		{HostID: desk1.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk1.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	g2Bytes, _ := json.Marshal(g2)
	resp, raw = env.signedReq(desk1, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/group.json", g2Bytes, map[string]string{
		"If-Match": groupETag,
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT group.json revoke failed: %d %s", resp.StatusCode, raw)
	}

	// Revoked subscribers' WS connections must close immediately with PolicyViolation (no wake leak!)
	for name, conn := range map[string]*websocket.Conn{"desk2": wsDesk2, "mob": wsMob} {
		rCtx, rCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, msg, err := conn.Read(rCtx)
		rCancel()
		if err == nil {
			t.Fatalf("%s expected immediate WS close after revocation, but received message: %s", name, string(msg))
		}
		if status := websocket.CloseStatus(err); status != websocket.StatusPolicyViolation {
			t.Fatalf("%s expected close status PolicyViolation, got %v (err=%v)", name, status, err)
		}
	}

	// Remaining member (desk1) stays connected and receives the wake event
	rCtx, rCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, msg, err := wsDesk1.Read(rCtx)
	rCancel()
	if err != nil {
		t.Fatalf("desk1 expected to stay connected and receive wake, got err: %v", err)
	}
	var ev SyncWakeEvent
	if err := json.Unmarshal(msg, &ev); err != nil || ev.Key != "group.json" {
		t.Fatalf("desk1 unexpected wake payload: %s", string(msg))
	}

	// Admin overview immediately shows only desk1 online
	resp, raw = env.adminReq(http.MethodGet, "/admin/api/overview", nil, "adm")
	_ = json.Unmarshal(raw, &ov)
	if ov.OnlineDesktop != 1 || ov.OnlineMobile != 0 {
		t.Fatalf("expected onlineDesktop=1 onlineMobile=0 after revoke, got %+v", ov)
	}
}

func TestSyncCachedListIndexAndThrottledMetaFlush(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("cache-perf", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	// PUT 5 objects -> fresh space already has in-memory index, so 0 disk scans
	for i := 0; i < 5; i++ {
		p := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/%04d.enc", spaceID, desk.hostID, i)
		resp, raw = env.signedReq(desk, http.MethodPut, p, []byte(fmt.Sprintf("payload-%d", i)), nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %d: %d %s", i, resp.StatusCode, raw)
		}
	}

	// Mark admin/spaces/<spaceId>.json with an old mtime to detect unnecessary rewrites on LIST
	metaPath := filepath.Join(env.dir, "admin", "spaces", spaceID+".json")
	sentinelTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(metaPath, sentinelTime, sentinelTime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// Run 50 LIST calls + Admin Overview calls within 30s -> ZERO disk scans & ZERO meta file rewrites
	env.advance(5 * time.Second)
	for i := 0; i < 50; i++ {
		resp, raw = env.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("LIST %d: %d %s", i, resp.StatusCode, raw)
		}
		var listRes SyncObjectsListResponse
		if err := json.Unmarshal(raw, &listRes); err != nil {
			t.Fatalf("unmarshal list: %v", err)
		}
		if len(listRes.Objects) != 6 { // group.json + 5 ops
			t.Fatalf("expected 6 objects, got %d", len(listRes.Objects))
		}
	}
	resp, _ = env.adminReq(http.MethodGet, "/admin/api/overview", nil, "adm")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview: %d", resp.StatusCode)
	}
	if scans := env.srv.syncStore.diskScanCount.Load(); scans != 0 {
		t.Fatalf("expected 0 disk scans on freshly initialized space, got %d", scans)
	}
	fi, err := os.Stat(metaPath)
	if err != nil {
		t.Fatalf("stat meta: %v", err)
	}
	if !fi.ModTime().UTC().Equal(sentinelTime) {
		t.Fatalf("expected admin space meta NOT rewritten on hot LIST within 30s, mtime changed to %v", fi.ModTime())
	}

	// Advance clock past 30s throttle -> next LIST flushes meta to disk once
	env.advance(31 * time.Second)
	resp, _ = env.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("LIST after 30s: %d", resp.StatusCode)
	}
	fi2, err := os.Stat(metaPath)
	if err != nil {
		t.Fatalf("stat meta after flush: %v", err)
	}
	if fi2.ModTime().UTC().Equal(sentinelTime) {
		t.Fatalf("expected admin space meta flushed after >30s throttle")
	}

	// Reload a brand new server on the same SyncDataDir -> lazy load ONCE on first access, then 0 scans thereafter!
	srv2, err := NewServer(ServerConfig{
		SyncDataDir: env.dir,
		AdminToken:  "adm",
		NowFunc:     env.nowFunc,
	})
	if err != nil {
		t.Fatalf("reload server: %v", err)
	}
	defer srv2.Close()
	if scans := srv2.syncStore.diskScanCount.Load(); scans != 0 {
		t.Fatalf("expected lazy load (0 scans at startup), got %d", scans)
	}

	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	env2 := &syncTestEnv{
		t:          t,
		dir:        env.dir,
		srv:        srv2,
		ts:         ts2,
		adminToken: "adm",
		now:        env.nowFunc(),
	}

	for i := 0; i < 20; i++ {
		resp, raw = env2.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects?prefix=hosts/", nil, nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("reloaded LIST %d: %d %s", i, resp.StatusCode, raw)
		}
		var listRes SyncObjectsListResponse
		_ = json.Unmarshal(raw, &listRes)
		if len(listRes.Objects) != 5 {
			t.Fatalf("reloaded LIST expected 5 host ops, got %d", len(listRes.Objects))
		}
	}
	resp, raw = env2.adminReq(http.MethodGet, "/admin/api/spaces", nil, "adm")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ops":5`) {
		t.Fatalf("reloaded admin spaces expected ops=5, got %d %s", resp.StatusCode, raw)
	}
	if scans := srv2.syncStore.diskScanCount.Load(); scans != 1 {
		t.Fatalf("expected exactly 1 lazy disk scan across 20 LISTs + Admin Spaces, got %d", scans)
	}
}

func TestSyncSubpathProxyURLSigning(t *testing.T) {
	if got := CanonicalSyncRequestURI("/starhelm-relay/v1/sync/spaces/abc/objects?prefix=hosts/"); got != "/v1/sync/spaces/abc/objects?prefix=hosts/" {
		t.Fatalf("unexpected canonical URI: %s", got)
	}
	if got := CanonicalSyncRequestURI("/v1/sync/spaces/abc/ws"); got != "/v1/sync/spaces/abc/ws" {
		t.Fatalf("unexpected root canonical URI: %s", got)
	}

	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("subpath", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	// Case 1: Client signs subpath URI (/starhelm-relay/v1/sync/spaces/...), reverse proxy strips prefix before forwarding
	canonicalPath := "/v1/sync/spaces/" + spaceID + "/objects?prefix=group"
	subpathURI := "/starhelm-relay" + canonicalPath
	tsMs := env.nowFunc().UnixMilli()
	nonce1 := env.nextNonce()
	sig1 := SignSyncRequest(desk.priv, http.MethodGet, subpathURI, nil, tsMs, nonce1)
	req1, _ := http.NewRequest(http.MethodGet, env.ts.URL+canonicalPath, nil)
	req1.Header.Set("X-StarHelm-Pub", desk.pubB64)
	req1.Header.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
	req1.Header.Set("X-StarHelm-Nonce", nonce1)
	req1.Header.Set("X-StarHelm-Sig", sig1)
	r1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("Do subpath stripped: %v", err)
	}
	r1.Body.Close()
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("subpath-signed request against stripped path expected 200, got %d", r1.StatusCode)
	}

	// Case 2: Non-stripping proxy forwards /starhelm-relay/v1/sync/spaces/... intact while client signed canonical /v1/sync/spaces/...
	nonce2 := env.nextNonce()
	rawCanonicalMsg := []byte(fmt.Sprintf("starhelm-sync-v1|GET|%s|%s|%d|%s", canonicalPath, sha256Hex(nil), tsMs, nonce2))
	sig2 := connectproto.EncodeB64(ed25519.Sign(desk.priv, rawCanonicalMsg))
	req2 := httptest.NewRequest(http.MethodGet, "https://www.fengzx.net"+subpathURI, nil)
	req2.Header.Set("X-StarHelm-Pub", desk.pubB64)
	req2.Header.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
	req2.Header.Set("X-StarHelm-Nonce", nonce2)
	req2.Header.Set("X-StarHelm-Sig", sig2)
	rec2 := httptest.NewRecorder()
	env.srv.handleSyncSpaces(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("non-stripping subpath request expected 200, got %d %s", rec2.Code, rec2.Body.String())
	}

	// Case 3: Query-param WS auth under subpath prefix
	nonce3 := env.nextNonce()
	wsCanonical := "/v1/sync/spaces/" + spaceID + "/ws"
	wsRawMsg := []byte(fmt.Sprintf("starhelm-sync-v1|GET|%s|%s|%d|%s", wsCanonical, sha256Hex(nil), tsMs, nonce3))
	sig3 := connectproto.EncodeB64(ed25519.Sign(desk.priv, wsRawMsg))
	q := url.Values{}
	q.Set("pub", desk.pubB64)
	q.Set("ts", strconv.FormatInt(tsMs, 10))
	q.Set("nonce", nonce3)
	q.Set("sig", sig3)
	req3 := httptest.NewRequest(http.MethodGet, "https://www.fengzx.net/starhelm-relay"+wsCanonical+"?"+q.Encode(), nil)
	_, caller, errStatus, errBody := env.srv.authenticateSyncRequest(req3, spaceID, nil, true)
	if errStatus != 0 || caller == nil {
		t.Fatalf("WS subpath query-param auth expected success, got status=%d body=%v", errStatus, errBody)
	}
}

func TestSyncAdminHardeningCORSBodyLimitAndAuthRateLimit(t *testing.T) {
	env := newSyncTestEnv(t, "hardened-admin-token", time.Minute)

	// 1) CORS: arbitrary Origin MUST NOT be reflected on either Handler() or AdminHandler()
	for name, h := range map[string]http.Handler{"Handler": env.srv.Handler(), "AdminHandler": env.srv.AdminHandler()} {
		evilReq := httptest.NewRequest(http.MethodGet, "http://relay.example.com/admin/api/overview", nil)
		evilReq.Header.Set("Origin", "https://evil.attacker.test")
		evilReq.Header.Set("Authorization", "Bearer hardened-admin-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, evilReq)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("%s reflected untrusted Origin: %q", name, got)
		}

		evilOpt := httptest.NewRequest(http.MethodOptions, "http://relay.example.com/admin/api/overview", nil)
		evilOpt.Header.Set("Origin", "https://evil.attacker.test")
		recOpt := httptest.NewRecorder()
		h.ServeHTTP(recOpt, evilOpt)
		if recOpt.Code != http.StatusForbidden || recOpt.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s evil OPTIONS expected 403 without ACAO, got %d ACAO=%q", name, recOpt.Code, recOpt.Header().Get("Access-Control-Allow-Origin"))
		}

		localPublicReq := httptest.NewRequest(http.MethodOptions, "http://relay.example.com/admin/api/overview", nil)
		localPublicReq.Header.Set("Origin", "http://127.0.0.1:8081")
		recLocalPublic := httptest.NewRecorder()
		h.ServeHTTP(recLocalPublic, localPublicReq)
		if recLocalPublic.Code != http.StatusForbidden || recLocalPublic.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s loopback Origin against public host expected 403 without ACAO, got %d ACAO=%q", name, recLocalPublic.Code, recLocalPublic.Header().Get("Access-Control-Allow-Origin"))
		}

		localReq := httptest.NewRequest(http.MethodOptions, "http://127.0.0.1:8080/admin/api/overview", nil)
		localReq.Header.Set("Origin", "http://127.0.0.1:8081")
		recLocal := httptest.NewRecorder()
		h.ServeHTTP(recLocal, localReq)
		if recLocal.Code != http.StatusNoContent || recLocal.Header().Get("Access-Control-Allow-Origin") != "http://127.0.0.1:8081" {
			t.Fatalf("%s loopback OPTIONS against loopback host expected 204 with ACAO, got %d ACAO=%q", name, recLocal.Code, recLocal.Header().Get("Access-Control-Allow-Origin"))
		}
	}

	// 2) Body size limit (> 1 MiB JSON rejected with 413)
	oversized := `{"note":"` + strings.Repeat("A", (1<<20)+128) + `"}`
	reqBig, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/admin/api/invites", strings.NewReader(oversized))
	reqBig.Header.Set("Authorization", "Bearer hardened-admin-token")
	reqBig.Header.Set("Content-Type", "application/json")
	respBig, err := http.DefaultClient.Do(reqBig)
	if err != nil {
		t.Fatalf("Do oversized admin body: %v", err)
	}
	respBig.Body.Close()
	if respBig.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized admin JSON body expected 413, got %d", respBig.StatusCode)
	}

	// 3) Per-IP failed auth rate limiter: 10 failures -> 401, 11th -> 429; valid requests don't trip it
	for i := 0; i < 15; i++ {
		reqOk, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/admin/api/overview", nil)
		reqOk.Header.Set("Authorization", "Bearer hardened-admin-token")
		reqOk.Header.Set("X-Forwarded-For", "10.99.0.1")
		r, err := http.DefaultClient.Do(reqOk)
		if err != nil {
			t.Fatalf("valid admin req %d: %v", i, err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("valid admin req %d expected 200, got %d", i+1, r.StatusCode)
		}
	}

	for i := 0; i < AdminAuthFailLimitPerMin; i++ {
		reqBad, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/admin/api/overview", nil)
		reqBad.Header.Set("Authorization", "Bearer wrong-token")
		reqBad.Header.Set("X-Forwarded-For", "10.99.0.2")
		r, err := http.DefaultClient.Do(reqBad)
		if err != nil {
			t.Fatalf("bad admin req %d: %v", i, err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("bad admin req %d expected 401, got %d", i+1, r.StatusCode)
		}
	}
	// 11th attempt from same IP -> 429 Too Many Requests (even with valid token)
	reqBlocked, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/admin/api/overview", nil)
	reqBlocked.Header.Set("Authorization", "Bearer hardened-admin-token")
	reqBlocked.Header.Set("X-Forwarded-For", "10.99.0.2")
	rBlocked, err := http.DefaultClient.Do(reqBlocked)
	if err != nil {
		t.Fatalf("blocked admin req: %v", err)
	}
	rBlocked.Body.Close()
	if rBlocked.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("11th attempt after brute force expected 429, got %d", rBlocked.StatusCode)
	}

	// Different IP is unaffected
	reqOther, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/admin/api/overview", nil)
	reqOther.Header.Set("Authorization", "Bearer hardened-admin-token")
	reqOther.Header.Set("X-Forwarded-For", "10.99.0.3")
	rOther, err := http.DefaultClient.Do(reqOther)
	if err != nil {
		t.Fatalf("other IP admin req: %v", err)
	}
	rOther.Body.Close()
	if rOther.StatusCode != http.StatusOK {
		t.Fatalf("other IP expected 200, got %d", rOther.StatusCode)
	}

	// After 1 minute window expires, blocked IP can authenticate again
	env.advance(61 * time.Second)
	reqRecovered, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/admin/api/overview", nil)
	reqRecovered.Header.Set("Authorization", "Bearer hardened-admin-token")
	reqRecovered.Header.Set("X-Forwarded-For", "10.99.0.2")
	rRecovered, err := http.DefaultClient.Do(reqRecovered)
	if err != nil {
		t.Fatalf("recovered IP admin req: %v", err)
	}
	rRecovered.Body.Close()
	if rRecovered.StatusCode != http.StatusOK {
		t.Fatalf("recovered IP after 61s expected 200, got %d", rRecovered.StatusCode)
	}

	// 4) Admin UI escapes inv.status fallback label
	appJSBytes, err := adminUIFS.ReadFile("admin_ui/app.js")
	if err != nil {
		t.Fatalf("read admin_ui/app.js: %v", err)
	}
	if !strings.Contains(string(appJSBytes), "esc(inv.status)") {
		t.Fatalf("expected admin_ui/app.js to escape inv.status fallback with esc(inv.status)")
	}
}

func TestSyncQuotedETagRFC7232(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("etag", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	// Init returns RFC 7232 quoted ETag
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}
	initETag := resp.Header.Get("ETag")
	if len(initETag) < 4 || !strings.HasPrefix(initETag, `"`) || !strings.HasSuffix(initETag, `"`) {
		t.Fatalf("init ETag expected RFC 7232 quoted string, got %q", initETag)
	}

	objPath := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/ops/0001.enc"
	resp, _ = env.signedReq(desk, http.MethodPut, objPath, []byte("v1"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT v1: %d", resp.StatusCode)
	}
	putETag := resp.Header.Get("ETag")
	if len(putETag) < 4 || !strings.HasPrefix(putETag, `"`) || !strings.HasSuffix(putETag, `"`) {
		t.Fatalf("PUT ETag expected RFC 7232 quoted string, got %q", putETag)
	}

	resp, _ = env.signedReq(desk, http.MethodGet, objPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET v1: %d", resp.StatusCode)
	}
	getETag := resp.Header.Get("ETag")
	if getETag != putETag {
		t.Fatalf("GET ETag %q != PUT ETag %q", getETag, putETag)
	}

	// Accept quoted If-Match
	resp, _ = env.signedReq(desk, http.MethodPut, objPath, []byte("v2"), map[string]string{"If-Match": getETag}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT with quoted If-Match expected 200, got %d", resp.StatusCode)
	}
	v2QuotedETag := resp.Header.Get("ETag")
	v2UnquotedETag := strings.Trim(v2QuotedETag, `"`)

	// Also accept unquoted If-Match on PUT and DELETE
	resp, _ = env.signedReq(desk, http.MethodPut, objPath, []byte("v3"), map[string]string{"If-Match": v2UnquotedETag}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT with unquoted If-Match expected 200, got %d", resp.StatusCode)
	}
	v3UnquotedETag := strings.Trim(resp.Header.Get("ETag"), `"`)
	resp, _ = env.signedReq(desk, http.MethodDelete, objPath, nil, map[string]string{"If-Match": v3UnquotedETag}, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE with unquoted If-Match expected 204, got %d", resp.StatusCode)
	}
}

func TestSyncLeaseTotalBytesQuotaCapAndTrustedProxyClientIP(t *testing.T) {
	// LOW #8c: clientIP ignores spoofed X-Forwarded-For from public RemoteAddr, honors from loopback.
	reqPublic, _ := http.NewRequest(http.MethodGet, "http://relay/healthz", nil)
	reqPublic.RemoteAddr = "203.0.113.5:5555"
	reqPublic.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := clientIP(reqPublic); got != "203.0.113.5" {
		t.Fatalf("expected public RemoteAddr to ignore XFF, got %q", got)
	}
	reqLoopback, _ := http.NewRequest(http.MethodGet, "http://relay/healthz", nil)
	reqLoopback.RemoteAddr = "127.0.0.1:5555"
	reqLoopback.Header.Set("X-Forwarded-For", "198.51.100.9, 127.0.0.1")
	if got := clientIP(reqLoopback); got != "198.51.100.9" {
		t.Fatalf("expected loopback reverse proxy to honor XFF, got %q", got)
	}

	// MEDIUM #5: Quota-exempt leases cannot bypass space quota beyond MaxExemptLeaseTotalBytes (2 MiB).
	env := newSyncTestEnv(t, "adm", time.Minute)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	// Give space a small 1 MiB quota so exceeding 2 MiB exempt cap hits 507 immediately.
	inv := env.createInvite("lease-cap", 24, 1)
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init space: %d %s", resp.StatusCode, raw)
	}
	payload60K := bytes.Repeat([]byte("L"), 60*1024)
	hitQuota := false
	for i := 0; i < 40; i++ {
		key := fmt.Sprintf("/v1/sync/spaces/%s/objects/leases/l%03d.lease.enc", spaceID, i)
		r, _ := env.signedReq(desk, http.MethodPut, key, payload60K, map[string]string{"X-Lease-TTL-Sec": "600"}, nil, "")
		if r.StatusCode == http.StatusInsufficientStorage {
			hitQuota = true
			break
		}
		if r.StatusCode != http.StatusOK {
			t.Fatalf("unexpected status on lease %d: %d", i, r.StatusCode)
		}
	}
	if !hitQuota {
		t.Fatal("MEDIUM #5: expected 507 quota_exceeded once total lease bytes exceeded MaxExemptLeaseTotalBytes")
	}
}

func TestSyncWSWakeSkipsProfileAndLeases(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("ws-filter", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	wsBase := "ws" + strings.TrimPrefix(env.ts.URL, "http")
	wsPath := "/v1/sync/spaces/" + spaceID + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tsMs := env.nowFunc().UnixMilli()
	nonce := env.nextNonce()
	sig := SignSyncRequest(desk.priv, http.MethodGet, wsPath, nil, tsMs, nonce)
	wsConn, _, err := websocket.Dial(ctx, wsBase+wsPath, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"X-StarHelm-Pub":   []string{desk.pubB64},
			"X-StarHelm-Ts":    []string{strconv.FormatInt(tsMs, 10)},
			"X-StarHelm-Nonce": []string{nonce},
			"X-StarHelm-Sig":   []string{sig},
		},
	})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer wsConn.CloseNow()

	// Wait until the server finishes registering the WS subscriber before emitting PUTs.
	regDeadline := time.Now().Add(2 * time.Second)
	for {
		rOv, rawOv := env.adminReq(http.MethodGet, "/admin/api/overview", nil, "adm")
		var ov AdminOverviewResponse
		if rOv.StatusCode == http.StatusOK {
			_ = json.Unmarshal(rawOv, &ov)
			if ov.OnlineDesktop >= 1 {
				break
			}
		}
		if time.Now().After(regDeadline) {
			t.Fatalf("expected desktop WS subscriber registered before PUTs, got %+v", ov)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// PUT profile.enc and leases/* -> neither should emit a SyncWakeEvent (prevents infinite ping-pong storm).
	profileKey := "hosts/" + desk.hostID + "/profile.enc"
	leaseKey := "leases/task-lock.lease.enc"
	resp, raw = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+profileKey, []byte("enc-profile"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT profile.enc: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+leaseKey, []byte("enc-lease"), map[string]string{
		"X-Lease-TTL-Sec": "60",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT lease: %d %s", resp.StatusCode, raw)
	}

	// Now PUT an ops chunk -> the VERY FIRST wake message received MUST be the ops chunk, not profile.enc or leases/*.
	opKey := "hosts/" + desk.hostID + "/ops/0001.enc"
	resp, raw = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+opKey, []byte("enc-op"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT ops: %d %s", resp.StatusCode, raw)
	}

	_, msgBytes, err := wsConn.Read(ctx)
	if err != nil {
		t.Fatalf("ws read wake: %v", err)
	}
	var ev SyncWakeEvent
	if err := json.Unmarshal(msgBytes, &ev); err != nil {
		t.Fatalf("unmarshal wake: %v", err)
	}
	if ev.Key != opKey {
		t.Fatalf("expected first wake key to be %q (skipping profile.enc and leases/*), got %q", opKey, ev.Key)
	}
}

func TestSyncGetObjectIfNoneMatch304AndStreaming(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("etag-304", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	payload := bytes.Repeat([]byte("starhelm-stream-check-"), 1024)
	objPath := "/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/snapshots/snap_01.enc"
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, payload, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT snapshot: %d %s", resp.StatusCode, raw)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("expected non-empty ETag on PUT")
	}

	// GET without If-None-Match streams full body with matching Content-Length and ETag
	resp, raw = env.signedReq(desk, http.MethodGet, objPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET expected 200, got %d", resp.StatusCode)
	}
	if !bytes.Equal(raw, payload) {
		t.Fatalf("GET streamed body mismatch: got %d bytes, want %d bytes", len(raw), len(payload))
	}
	if resp.Header.Get("ETag") != etag {
		t.Fatalf("GET ETag %q != PUT ETag %q", resp.Header.Get("ETag"), etag)
	}

	// GET with matching quoted If-None-Match -> 304 Not Modified with empty body
	resp, raw = env.signedReq(desk, http.MethodGet, objPath, nil, map[string]string{
		"If-None-Match": etag,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("GET matching quoted If-None-Match expected 304, got %d", resp.StatusCode)
	}
	if len(raw) != 0 {
		t.Fatalf("304 response must have empty body, got %d bytes", len(raw))
	}
	if resp.Header.Get("ETag") != etag {
		t.Fatalf("304 response expected ETag %q, got %q", etag, resp.Header.Get("ETag"))
	}

	// GET with matching unquoted If-None-Match -> 304 Not Modified
	resp, raw = env.signedReq(desk, http.MethodGet, objPath, nil, map[string]string{
		"If-None-Match": strings.Trim(etag, `"`),
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified || len(raw) != 0 {
		t.Fatalf("GET matching unquoted If-None-Match expected 304 empty body, got %d (%d bytes)", resp.StatusCode, len(raw))
	}

	// GET with mismatched If-None-Match -> 200 OK with full payload
	resp, raw = env.signedReq(desk, http.MethodGet, objPath, nil, map[string]string{
		"If-None-Match": `"deadbeef"`,
	}, nil, "")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(raw, payload) {
		t.Fatalf("GET mismatched If-None-Match expected 200 + payload, got %d (%d bytes)", resp.StatusCode, len(raw))
	}
}

type trackingBodyReader struct {
	reads atomic.Int32
}

func (r *trackingBodyReader) Read(p []byte) (int, error) {
	r.reads.Add(1)
	for i := range p {
		p[i] = 'X'
	}
	return len(p), nil
}

func (r *trackingBodyReader) Close() error { return nil }

func TestSyncUnauthenticatedOversizedPutRejectedBeforeBodyRead(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("dos-guard", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	outsider := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init: %d %s", resp.StatusCode, raw)
	}

	objURL := "http://relay.local/v1/sync/spaces/" + spaceID + "/objects/hosts/" + desk.hostID + "/ops/0001.enc"

	// Case 1: Declared Content-Length > MaxSyncObjectBytes -> rejected 413 without reading a single byte of body
	body1 := &trackingBodyReader{}
	req1 := httptest.NewRequest(http.MethodPut, objURL, body1)
	req1.ContentLength = MaxSyncObjectBytes + 1024
	rec1 := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized Content-Length PUT expected 413, got %d %s", rec1.Code, rec1.Body.String())
	}
	if body1.reads.Load() != 0 {
		t.Fatalf("expected 0 body Read() calls for oversized Content-Length, got %d", body1.reads.Load())
	}

	// Case 2: Unauthenticated chunked/streaming PUT (Content-Length = -1, missing headers) -> rejected 401 before body read
	body2 := &trackingBodyReader{}
	req2 := httptest.NewRequest(http.MethodPut, objURL, body2)
	req2.ContentLength = -1
	rec2 := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated streaming PUT expected 401, got %d %s", rec2.Code, rec2.Body.String())
	}
	if body2.reads.Load() != 0 {
		t.Fatalf("expected 0 body Read() calls for unauthenticated PUT, got %d", body2.reads.Load())
	}

	// Case 3: Non-member pubkey with huge streaming body -> rejected 403 before body read
	body3 := &trackingBodyReader{}
	req3 := httptest.NewRequest(http.MethodPut, objURL, body3)
	req3.ContentLength = 20 * 1024 * 1024
	tsMs := env.nowFunc().UnixMilli()
	nonce := env.nextNonce()
	req3.Header.Set("X-StarHelm-Pub", outsider.pubB64)
	req3.Header.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
	req3.Header.Set("X-StarHelm-Nonce", nonce)
	req3.Header.Set("X-StarHelm-Sig", SignSyncRequest(outsider.priv, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/hosts/"+desk.hostID+"/ops/0001.enc", nil, tsMs, nonce))
	rec3 := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("non-member streaming PUT expected 403, got %d %s", rec3.Code, rec3.Body.String())
	}
	if body3.reads.Load() != 0 {
		t.Fatalf("expected 0 body Read() calls for non-member PUT, got %d", body3.reads.Load())
	}
}

func TestSyncAdminSubpathRoutingAndCommercialUI(t *testing.T) {
	env := newSyncTestEnv(t, "subpath-admin-secret", time.Minute)

	// 1) Subpath routing works on both Handler() and AdminHandler()
	for name, h := range map[string]http.Handler{"Handler": env.srv.Handler(), "AdminHandler": env.srv.AdminHandler()} {
		// HTML entry at /starhelm-relay/admin
		htmlReq := httptest.NewRequest(http.MethodGet, "https://example.com/starhelm-relay/admin", nil)
		htmlRec := httptest.NewRecorder()
		h.ServeHTTP(htmlRec, htmlReq)
		if htmlRec.Code != http.StatusOK || !strings.Contains(htmlRec.Body.String(), "StarHelm Relay") {
			t.Fatalf("%s GET /starhelm-relay/admin expected 200 HTML, got %d", name, htmlRec.Code)
		}

		// API without auth -> 401
		unauthReq := httptest.NewRequest(http.MethodGet, "https://example.com/starhelm-relay/admin/api/overview", nil)
		unauthRec := httptest.NewRecorder()
		h.ServeHTTP(unauthRec, unauthReq)
		if unauthRec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauth /starhelm-relay/admin/api/overview expected 401, got %d", name, unauthRec.Code)
		}

		// API with Bearer token -> 200 JSON
		apiReq := httptest.NewRequest(http.MethodGet, "https://example.com/starhelm-relay/admin/api/overview", nil)
		apiReq.Header.Set("Authorization", "Bearer subpath-admin-secret")
		apiRec := httptest.NewRecorder()
		h.ServeHTTP(apiRec, apiReq)
		if apiRec.Code != http.StatusOK || !strings.Contains(apiRec.Body.String(), `"syncEnabled":true`) {
			t.Fatalf("%s auth /starhelm-relay/admin/api/overview expected 200 overview JSON, got %d %s", name, apiRec.Code, apiRec.Body.String())
		}
	}

	// Ensure canonicalAdminPath does NOT hijack /h/* tunnel or /v1/* sync routes containing /admin/
	if _, ok := canonicalAdminPath("/h/host1234/admin/api/overview"); ok {
		t.Fatalf("canonicalAdminPath must not hijack /h/* tunnel routes")
	}
	if _, ok := canonicalAdminPath("/v1/sync/spaces/abcdefghijklmnopqrst/objects/admin/foo"); ok {
		t.Fatalf("canonicalAdminPath must not hijack /v1/* sync routes")
	}

	// 2) Verify embedded admin_ui assets use dynamic ADMIN_BASE, cookie auth (no token login), and zero native dialogs
	htmlBytes, err := adminUIFS.ReadFile("admin_ui/index.html")
	if err != nil {
		t.Fatalf("read admin_ui/index.html: %v", err)
	}
	cssBytes, err := adminUIFS.ReadFile("admin_ui/app.css")
	if err != nil {
		t.Fatalf("read admin_ui/app.css: %v", err)
	}
	jsBytes, err := adminUIFS.ReadFile("admin_ui/app.js")
	if err != nil {
		t.Fatalf("read admin_ui/app.js: %v", err)
	}
	html := string(htmlBytes)
	css := string(cssBytes)
	js := string(jsBytes)

	// Subpath static assets (/starhelm-relay/admin/app.css and /app.js) also return 200
	for _, asset := range []struct {
		path string
		ct   string
	}{
		{"/starhelm-relay/admin/app.css", "text/css"},
		{"/starhelm-relay/admin/app.js", "application/javascript"},
	} {
		rec := httptest.NewRecorder()
		env.srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://example.com"+asset.path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), asset.ct) {
			t.Fatalf("GET %s expected 200 %s, got %d %q", asset.path, asset.ct, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	if !strings.Contains(js, "const ADMIN_BASE") {
		t.Fatalf("expected admin_ui/app.js to define dynamic ADMIN_BASE")
	}
	if !strings.Contains(js, "fetch(ADMIN_BASE + '/api/'") {
		t.Fatalf("expected admin_ui/app.js to call fetch(ADMIN_BASE + '/api/' + ...)")
	}
	if strings.Contains(js, "fetch('/admin/api/") {
		t.Fatalf("admin_ui/app.js must not hardcode fetch('/admin/api/...')")
	}
	if strings.Contains(js, "sessionStorage") || strings.Contains(js, "X-Admin-Token") || strings.Contains(html, "X-Admin-Token") {
		t.Fatalf("admin UI must not contain legacy token login or sessionStorage token auth")
	}
	for name, content := range map[string]string{"index.html": html, "app.css": css, "app.js": js} {
		if strings.Contains(content, "window.prompt") || strings.Contains(content, "prompt(") {
			t.Fatalf("%s must not use window.prompt / prompt()", name)
		}
		if strings.Contains(content, "window.confirm") || strings.Contains(content, "confirm(") {
			t.Fatalf("%s must not use window.confirm / confirm()", name)
		}
		if strings.Contains(content, "\uFFFD") {
			t.Fatalf("%s contains U+FFFD replacement character", name)
		}
	}
	if !strings.Contains(js, "noExpiry") {
		t.Fatalf("expected admin_ui/app.js to support permanent invites (noExpiry)")
	}
}

func TestReplayGuardBurstThrottledGCAndHardCap(t *testing.T) {
	rg := connectproto.NewReplayGuard(60_000)
	baseMs := int64(1_700_000_000_000)

	// Insert 5000 unique nonces within 100ms — should stay fast (no O(N^2) per-call full sweep)
	start := time.Now()
	for i := 0; i < 5000; i++ {
		nonce := fmt.Sprintf("burst-nonce-%06d", i)
		if err := rg.CheckAt(baseMs+int64(i%100), baseMs, nonce); err != nil {
			t.Fatalf("burst nonce %d failed: %v", i, err)
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("ReplayGuard burst took too long (possible O(N^2) GC regression): %v", elapsed)
	}
	// Duplicate inside window is still rejected
	if err := rg.CheckAt(baseMs+200, baseMs, "burst-nonce-000042"); err != connectproto.ErrReplayDetected {
		t.Fatalf("expected ErrReplayDetected on duplicate burst nonce, got %v", err)
	}
	// After advancing past 2*windowMs, expired entries are evicted and new nonces succeed
	if err := rg.CheckAt(baseMs+130_000, baseMs+130_000, "post-gc-nonce-0001"); err != nil {
		t.Fatalf("expected post-GC nonce accepted, got %v", err)
	}
}
