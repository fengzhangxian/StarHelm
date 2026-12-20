package relay

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func dialSyncWSHelper(t *testing.T, env *syncTestEnv, id testIdentity, spaceID string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	tsMs := env.nowFunc().UnixMilli()
	nonce := env.nextNonce()
	wsPath := "/v1/sync/spaces/" + spaceID + "/ws"
	sig := SignSyncRequest(id.priv, http.MethodGet, wsPath, nil, tsMs, nonce)
	q := url.Values{}
	q.Set("pub", id.pubB64)
	q.Set("ts", strconv.FormatInt(tsMs, 10))
	q.Set("nonce", nonce)
	q.Set("sig", sig)
	wsURL := "ws" + strings.TrimPrefix(env.ts.URL, "http") + wsPath + "?" + q.Encode()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return websocket.Dial(ctx, wsURL, nil)
}

func TestFrozenSpaceRejectsDeleteAndWSAndDropsLiveWS(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("freeze-test", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}

	objPath := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/0001.enc", spaceID, desk.hostID)
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("hello-freeze"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT failed: %d %s", resp.StatusCode, raw)
	}

	// Open a live WS connection before freezing.
	wsConn, _, err := dialSyncWSHelper(t, env, desk, spaceID)
	if err != nil {
		t.Fatalf("initial WS dial failed: %v", err)
	}
	defer wsConn.CloseNow()

	// Wait until subscriber is registered.
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		entry := env.srv.syncStore.getSpace(spaceID)
		d, _ := entry.onlineCounts()
		if d == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for WS subscriber registration")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Freeze the space via UpdateSpaceAdmin.
	freeze := true
	summary, err := env.srv.syncStore.UpdateSpaceAdmin(spaceID, nil, nil, &freeze)
	if err != nil {
		t.Fatalf("UpdateSpaceAdmin(freeze=true) failed: %v", err)
	}
	if !summary.Frozen {
		t.Fatalf("expected summary.Frozen == true")
	}

	// Existing live WS subscriber must be dropped immediately.
	rCtx, rCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _, readErr := wsConn.Read(rCtx)
	rCancel()
	if readErr == nil {
		t.Fatalf("expected live WS to close immediately on space freeze")
	}

	// New WS connection must be rejected with 403 space_frozen.
	wsConn2, wsResp, dialErr := dialSyncWSHelper(t, env, desk, spaceID)
	if dialErr == nil {
		wsConn2.CloseNow()
		t.Fatalf("expected WS dial on frozen space to fail")
	}
	if wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
		status := 0
		if wsResp != nil {
			status = wsResp.StatusCode
		}
		t.Fatalf("expected HTTP 403 on frozen WS dial, got %d (err=%v)", status, dialErr)
	}

	// DELETE on frozen space must return 403 space_frozen.
	resp, raw = env.signedReq(desk, http.MethodDelete, objPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"space_frozen"`) {
		t.Fatalf("expected 403 space_frozen on DELETE, got %d %s", resp.StatusCode, raw)
	}

	// PUT on frozen space must also return 403 space_frozen.
	resp, raw = env.signedReq(desk, http.MethodPut, objPath, []byte("mutated"), nil, nil, "")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"space_frozen"`) {
		t.Fatalf("expected 403 space_frozen on PUT, got %d %s", resp.StatusCode, raw)
	}

	// Object must still be intact.
	resp, raw = env.signedReq(desk, http.MethodGet, objPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK || string(raw) != "hello-freeze" {
		t.Fatalf("expected frozen object intact, got %d %q", resp.StatusCode, string(raw))
	}

	// Unfreeze and confirm DELETE works again.
	unfreeze := false
	if _, err := env.srv.syncStore.UpdateSpaceAdmin(spaceID, nil, nil, &unfreeze); err != nil {
		t.Fatalf("UpdateSpaceAdmin(freeze=false) failed: %v", err)
	}
	resp, raw = env.signedReq(desk, http.MethodDelete, objPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 DELETE after unfreeze, got %d %s", resp.StatusCode, raw)
	}
}

func TestPutGroupRequiresIfMatch(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("group-cas", 24, 0)
	root := newTestIdentity(t)
	desk1 := newTestIdentity(t)
	desk2 := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g1 := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk1.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk1.pubB64, AddedAt: env.nowFunc()},
		{HostID: desk2.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk2.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g1, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}
	var initRes SyncSpaceInitResponse
	_ = json.Unmarshal(raw, &initRes)

	g2 := makeSignedGroup(t, root, desk1, desk1.hostID, 2, []domain.SyncGroupMember{
		{HostID: desk1.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk1.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())
	g2Bytes, _ := json.Marshal(g2)
	groupPath := "/v1/sync/spaces/" + spaceID + "/objects/group.json"

	// Missing If-Match -> 412 Precondition Failed.
	resp, raw = env.signedReq(desk1, http.MethodPut, groupPath, g2Bytes, nil, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("PUT group.json without If-Match expected 412, got %d %s", resp.StatusCode, raw)
	}

	// Wrong If-Match -> 412 Precondition Failed.
	resp, raw = env.signedReq(desk1, http.MethodPut, groupPath, g2Bytes, map[string]string{
		"If-Match": `"wrong-etag"`,
	}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("PUT group.json with wrong If-Match expected 412, got %d %s", resp.StatusCode, raw)
	}

	// Matching If-Match -> 200 OK.
	resp, raw = env.signedReq(desk1, http.MethodPut, groupPath, g2Bytes, map[string]string{
		"If-Match": initRes.ETag,
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT group.json with matching If-Match expected 200, got %d %s", resp.StatusCode, raw)
	}

	// Revoked desk2 cannot PUT or DELETE anymore.
	opPath := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/0001.enc", spaceID, desk2.hostID)
	resp, _ = env.signedReq(desk2, http.MethodPut, opPath, []byte("stale"), nil, nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked member PUT expected 403, got %d", resp.StatusCode)
	}
	resp, _ = env.signedReq(desk2, http.MethodDelete, opPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked member DELETE expected 403, got %d", resp.StatusCode)
	}
}

func TestSyncListAfterCursorAndETag304(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("list-cursor", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}

	var firstOpETag string
	firstOpKey := fmt.Sprintf("hosts/%s/ops/0000.enc", desk.hostID)
	for i := 0; i < 5; i++ {
		p := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/%04d.enc", spaceID, desk.hostID, i)
		resp, raw = env.signedReq(desk, http.MethodPut, p, []byte(fmt.Sprintf("op-%d", i)), nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %d failed: %d %s", i, resp.StatusCode, raw)
		}
		if i == 0 {
			firstOpETag = resp.Header.Get("ETag")
		}
	}

	// Internal _index.json cannot be accessed as an object key.
	resp, _ = env.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects/_index.json", nil, nil, nil, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET _index.json expected 400, got %d", resp.StatusCode)
	}

	// Full prefix list returns weak ETag and 5 ops (no _index.json).
	listPath := "/v1/sync/spaces/" + spaceID + "/objects?prefix=hosts/"
	resp, raw = env.signedReq(desk, http.MethodGet, listPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("LIST failed: %d %s", resp.StatusCode, raw)
	}
	listETag := resp.Header.Get("ETag")
	if !strings.HasPrefix(listETag, `W/"v`) || !strings.HasSuffix(listETag, `:hosts/:"`) {
		t.Fatalf("unexpected list ETag format: %q", listETag)
	}
	var listRes SyncObjectsListResponse
	if err := json.Unmarshal(raw, &listRes); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listRes.Objects) != 5 {
		t.Fatalf("expected 5 objects, got %d", len(listRes.Objects))
	}

	// Repeat LIST with matching If-None-Match -> 304 Not Modified.
	resp, raw = env.signedReq(desk, http.MethodGet, listPath, nil, map[string]string{
		"If-None-Match": listETag,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("LIST with matching If-None-Match expected 304, got %d %s", resp.StatusCode, raw)
	}
	if len(raw) != 0 {
		t.Fatalf("expected empty body on 304, got %d bytes", len(raw))
	}

	// Incremental cursor ?after=... returns strictly keys > after.
	afterKey := fmt.Sprintf("hosts/%s/ops/0001.enc", desk.hostID)
	cursorPath := "/v1/sync/spaces/" + spaceID + "/objects?prefix=hosts/&after=" + url.QueryEscape(afterKey)
	resp, raw = env.signedReq(desk, http.MethodGet, cursorPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cursor LIST failed: %d %s", resp.StatusCode, raw)
	}
	cursorETag := resp.Header.Get("ETag")
	var cursorRes SyncObjectsListResponse
	if err := json.Unmarshal(raw, &cursorRes); err != nil {
		t.Fatalf("unmarshal cursor list: %v", err)
	}
	if len(cursorRes.Objects) != 3 {
		t.Fatalf("expected 3 objects strictly after %s, got %d", afterKey, len(cursorRes.Objects))
	}
	for idx, want := range []string{"0002.enc", "0003.enc", "0004.enc"} {
		if !strings.HasSuffix(cursorRes.Objects[idx].Key, want) {
			t.Fatalf("cursor object[%d] = %s, want suffix %s", idx, cursorRes.Objects[idx].Key, want)
		}
	}

	// Cursor LIST with matching If-None-Match -> 304.
	resp, _ = env.signedReq(desk, http.MethodGet, cursorPath, nil, map[string]string{
		"If-None-Match": cursorETag,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("cursor LIST matching If-None-Match expected 304, got %d", resp.StatusCode)
	}

	// PUT a new object bumps listVersion -> old ETag now returns 200 with updated list.
	p5 := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/0005.enc", spaceID, desk.hostID)
	resp, _ = env.signedReq(desk, http.MethodPut, p5, []byte("op-5"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT 5 failed: %d", resp.StatusCode)
	}
	resp, raw = env.signedReq(desk, http.MethodGet, cursorPath, nil, map[string]string{
		"If-None-Match": cursorETag,
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cursor LIST after PUT expected 200, got %d %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("ETag") == cursorETag {
		t.Fatalf("expected list ETag to advance after PUT, stayed %q", cursorETag)
	}
	var cursorRes2 SyncObjectsListResponse
	_ = json.Unmarshal(raw, &cursorRes2)
	if len(cursorRes2.Objects) != 4 {
		t.Fatalf("expected 4 objects after PUT 0005.enc, got %d", len(cursorRes2.Objects))
	}

	// GET object with matching If-None-Match -> 304 Not Modified without reading disk file.
	objPath := "/v1/sync/spaces/" + spaceID + "/objects/" + firstOpKey
	resp, raw = env.signedReq(desk, http.MethodGet, objPath, nil, map[string]string{
		"If-None-Match": firstOpETag,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified || len(raw) != 0 {
		t.Fatalf("GET object matching If-None-Match expected 304 empty body, got %d (%d bytes)", resp.StatusCode, len(raw))
	}
}

func TestDiskIndexManifestReloadAvoidsRehashing(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("manifest-test", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}

	for i := 0; i < 5; i++ {
		p := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/%04d.enc", spaceID, desk.hostID, i)
		resp, raw = env.signedReq(desk, http.MethodPut, p, []byte(fmt.Sprintf("manifest-payload-%d", i)), nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT op %d failed: %d %s", i, resp.StatusCode, raw)
		}
	}
	leasePath := fmt.Sprintf("/v1/sync/spaces/%s/objects/leases/task-1.json", spaceID)
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, []byte(`{"holder":"desk"}`), map[string]string{
		"X-Lease-TTL-Sec": "600",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT lease failed: %d %s", resp.StatusCode, raw)
	}

	indexPath := filepath.Join(env.dir, "spaces", spaceID, syncSpaceIndexFilename)
	if _, err := os.Stat(indexPath); err != nil {
		t.Fatalf("expected %s persisted on disk: %v", syncSpaceIndexFilename, err)
	}

	// Reload server #2 on same SyncDataDir: must load from _index.json with ZERO full disk walks!
	srv2, err := NewServer(ServerConfig{
		SyncDataDir: env.dir,
		AdminToken:  "adm",
		NowFunc:     env.nowFunc,
	})
	if err != nil {
		t.Fatalf("NewServer #2: %v", err)
	}
	defer srv2.Close()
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

	resp, raw = env2.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reloaded LIST failed: %d %s", resp.StatusCode, raw)
	}
	var listRes SyncObjectsListResponse
	if err := json.Unmarshal(raw, &listRes); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	// group.json + 5 ops + 1 lease = 7 objects (never includes _index.json)
	if len(listRes.Objects) != 7 {
		t.Fatalf("expected 7 objects after manifest reload, got %d", len(listRes.Objects))
	}
	for _, obj := range listRes.Objects {
		if obj.Key == syncSpaceIndexFilename {
			t.Fatalf("_index.json leaked into LIST response")
		}
	}
	if hits := srv2.syncStore.indexManifestHits.Load(); hits != 1 {
		t.Fatalf("expected 1 manifest hit on reload, got %d", hits)
	}
	if walks := srv2.syncStore.diskFullWalkCount.Load(); walks != 0 {
		t.Fatalf("expected 0 full disk walks (re-hashes) on valid manifest reload, got %d", walks)
	}
	entry2 := srv2.syncStore.getSpace(spaceID)
	entry2.mu.RLock()
	leaseCount := entry2.activeLeaseCount
	entry2.mu.RUnlock()
	if leaseCount != 1 {
		t.Fatalf("expected activeLeaseCount == 1 after manifest reload, got %d", leaseCount)
	}

	// Corrupt _index.json and reload server #3: must gracefully fall back to full walk & rewrite manifest!
	if err := os.WriteFile(indexPath, []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatalf("corrupt index: %v", err)
	}
	srv3, err := NewServer(ServerConfig{
		SyncDataDir: env.dir,
		AdminToken:  "adm",
		NowFunc:     env.nowFunc,
	})
	if err != nil {
		t.Fatalf("NewServer #3: %v", err)
	}
	defer srv3.Close()
	ts3 := httptest.NewServer(srv3.Handler())
	defer ts3.Close()
	env3 := &syncTestEnv{
		t:          t,
		dir:        env.dir,
		srv:        srv3,
		ts:         ts3,
		adminToken: "adm",
		now:        env.nowFunc(),
	}
	resp, raw = env3.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fallback LIST failed: %d %s", resp.StatusCode, raw)
	}
	var listRes3 SyncObjectsListResponse
	_ = json.Unmarshal(raw, &listRes3)
	if len(listRes3.Objects) != 7 {
		t.Fatalf("expected 7 objects after fallback walk, got %d", len(listRes3.Objects))
	}
	if walks := srv3.syncStore.diskFullWalkCount.Load(); walks != 1 {
		t.Fatalf("expected 1 full disk walk on corrupt manifest, got %d", walks)
	}
	if hits := srv3.syncStore.indexManifestHits.Load(); hits != 0 {
		t.Fatalf("expected 0 manifest hits on corrupt manifest, got %d", hits)
	}
	// Verify _index.json was repaired on disk.
	repairedRaw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read repaired index: %v", err)
	}
	var repaired syncSpaceIndexFile
	if err := json.Unmarshal(repairedRaw, &repaired); err != nil || len(repaired.Objects) != 7 {
		t.Fatalf("expected repaired _index.json with 7 objects, err=%v count=%d", err, len(repaired.Objects))
	}
}

func TestSilentWidgetSyncPushPayloadsAndWebhookSSRF(t *testing.T) {
	// 1) Expo Push silent widget_sync payload
	var expoPayload map[string]any
	expoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&expoPayload); err != nil {
			t.Errorf("decode expo payload: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{"status":"ok"}}`))
	}))
	defer expoSrv.Close()

	// 2) FCM v1 silent widget_sync payload
	var fcmPayload map[string]any
	fcmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&fcmPayload); err != nil {
			t.Errorf("decode fcm payload: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"name":"projects/demo/messages/1"}`))
	}))
	defer fcmSrv.Close()

	disp, err := NewPushDispatcher(PushConfig{
		ExpoPushURL:  expoSrv.URL,
		FCMServerURL: fcmSrv.URL,
		FCMBearer:    "test-static-bearer",
		HTTPClient:   expoSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher: %v", err)
	}

	// Even if a caller accidentally supplies a visible title/body, silent widget_sync must omit them!
	err = disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		SpaceID:     "space-abc",
		HostID:      "host-1",
		PushChannel: "expo",
		PushToken:   "ExponentPushToken[test-token-123]",
		EventType:   "widget_sync",
		TargetType:  "task",
		TargetID:    "task-99",
		SyncKey:     "hosts/host-1/ops/0009.enc",
		Title:       "星舵有新通知",
		Body:        "不应该出现在静默推送中",
		Silent:      true,
	})
	if err != nil {
		t.Fatalf("expo silent dispatch failed: %v", err)
	}
	for _, forbidden := range []string{"title", "body", "sound", "channelId"} {
		if _, exists := expoPayload[forbidden]; exists {
			t.Fatalf("expo silent push must omit %q, got payload=%#v", forbidden, expoPayload)
		}
	}
	if expoPayload["to"] != "ExponentPushToken[test-token-123]" {
		t.Fatalf("expo silent to mismatch: %#v", expoPayload["to"])
	}
	if expoPayload["priority"] != "high" {
		t.Fatalf("expo silent priority expected high, got %#v", expoPayload["priority"])
	}
	if expoPayload["_contentAvailable"] != true {
		t.Fatalf("expo silent _contentAvailable expected true, got %#v", expoPayload["_contentAvailable"])
	}
	expoData, _ := expoPayload["data"].(map[string]any)
	if expoData["eventType"] != "widget_sync" || expoData["silent"] != true ||
		expoData["spaceId"] != "space-abc" || expoData["hostId"] != "host-1" ||
		expoData["targetType"] != "task" || expoData["targetId"] != "task-99" ||
		expoData["syncKey"] != "hosts/host-1/ops/0009.enc" {
		t.Fatalf("unexpected expo silent data: %#v", expoData)
	}

	// Test FCM v1 silent push triggered by EventType == "widget_sync" (even with Silent: false).
	err = disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		SpaceID:     "space-abc",
		HostID:      "host-1",
		PushChannel: "fcm",
		PushToken:   "fcm-token-xyz",
		EventType:   "widget_sync",
		TargetType:  "task",
		TargetID:    "task-100",
		SyncKey:     "hosts/host-1/ops/0010.enc",
		Title:       "星舵有新通知",
		Body:        "不应该出现",
	})
	if err != nil {
		t.Fatalf("fcm silent dispatch failed: %v", err)
	}
	msg, _ := fcmPayload["message"].(map[string]any)
	if _, hasNotif := msg["notification"]; hasNotif {
		t.Fatalf("fcm silent push must omit message.notification, got %#v", msg)
	}
	fcmAndroid, _ := msg["android"].(map[string]any)
	if _, hasAndroidNotif := fcmAndroid["notification"]; hasAndroidNotif {
		t.Fatalf("fcm silent push must omit message.android.notification, got %#v", fcmAndroid)
	}
	if fcmAndroid["priority"] != "HIGH" {
		t.Fatalf("fcm silent android.priority expected HIGH, got %#v", fcmAndroid["priority"])
	}
	if fcmAndroid["collapse_key"] != "starhelm_widget_sync" {
		t.Fatalf("fcm silent android.collapse_key expected starhelm_widget_sync, got %#v", fcmAndroid["collapse_key"])
	}
	fcmData, _ := msg["data"].(map[string]any)
	if fcmData["eventType"] != "widget_sync" || fcmData["silent"] != "true" ||
		fcmData["spaceId"] != "space-abc" || fcmData["hostId"] != "host-1" ||
		fcmData["targetType"] != "task" || fcmData["targetId"] != "task-100" ||
		fcmData["syncKey"] != "hosts/host-1/ops/0010.enc" {
		t.Fatalf("unexpected fcm silent data: %#v", fcmData)
	}

	// 2b) APNs silent push headers & payload (background, priority 5, content-available: 1, no alert/sound).
	apnsKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate apns key: %v", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(apnsKey)
	if err != nil {
		t.Fatalf("marshal apns pkcs8: %v", err)
	}
	apnsKeyPath := filepath.Join(t.TempDir(), "apns.p8")
	if err := os.WriteFile(apnsKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), 0o600); err != nil {
		t.Fatalf("write apns key: %v", err)
	}
	var apnsPushType, apnsPriority string
	var apnsPayload map[string]any
	apnsClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			apnsPushType = r.Header.Get("apns-push-type")
			apnsPriority = r.Header.Get("apns-priority")
			rawBody, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(rawBody, &apnsPayload)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(nil)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	apnsDisp, err := NewPushDispatcher(PushConfig{
		APNsKeyPath:  apnsKeyPath,
		APNsKeyID:    "KEY1234567",
		APNsTeamID:   "TEAM123456",
		APNsBundleID: "dev.starhelm.mobile",
		HTTPClient:   apnsClient,
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher(APNs): %v", err)
	}
	if err := apnsDisp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		SpaceID:     "space-abc",
		HostID:      "host-1",
		PushChannel: "apns",
		PushToken:   "apns-device-token",
		EventType:   "widget_sync",
		TargetType:  "task",
		TargetID:    "task-101",
		SyncKey:     "hosts/host-1/ops/0011.enc",
		Title:       "星舵有新通知",
		Body:        "不应该出现",
		Silent:      true,
	}); err != nil {
		t.Fatalf("apns silent dispatch failed: %v", err)
	}
	if apnsPushType != "background" || apnsPriority != "5" {
		t.Fatalf("unexpected APNs silent headers: push-type=%q priority=%q", apnsPushType, apnsPriority)
	}
	aps, _ := apnsPayload["aps"].(map[string]any)
	if aps["content-available"] != float64(1) {
		t.Fatalf("expected aps.content-available == 1, got %#v", aps)
	}
	if _, hasAlert := aps["alert"]; hasAlert {
		t.Fatalf("apns silent push must omit aps.alert, got %#v", aps)
	}
	if _, hasSound := aps["sound"]; hasSound {
		t.Fatalf("apns silent push must omit aps.sound, got %#v", aps)
	}
	if apnsPayload["eventType"] != "widget_sync" || apnsPayload["silent"] != true || apnsPayload["syncKey"] != "hosts/host-1/ops/0011.enc" {
		t.Fatalf("unexpected apns silent top-level data: %#v", apnsPayload)
	}

	// 3) Webhook SSRF protection: blocks loopback/private/link-local/metadata IPs by default.
	var webhookHits atomic.Int32
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	for _, blockedURL := range []string{
		whSrv.URL,
		"http://127.0.0.1:8080/hook",
		"http://localhost:8080/hook",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://192.168.1.1/hook",
		"file:///etc/passwd",
	} {
		err := disp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
			HostID:      "host-1",
			PushChannel: "webhook",
			WebhookURL:  blockedURL,
			Title:       "Alert",
			Body:        "Test",
		})
		if err == nil {
			t.Fatalf("expected SSRF block for webhook URL %q, but dispatch succeeded", blockedURL)
		}
	}
	if webhookHits.Load() != 0 {
		t.Fatalf("expected 0 hits on blocked localhost webhook, got %d", webhookHits.Load())
	}

	// Opt-in AllowPrivateWebhooks allows localhost test server.
	allowDisp, err := NewPushDispatcher(PushConfig{
		AllowPrivateWebhooks: true,
		HTTPClient:           whSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher(AllowPrivateWebhooks): %v", err)
	}
	if err := allowDisp.Dispatch(context.Background(), connectproto.RelayPushDispatchRequest{
		HostID:      "host-1",
		PushChannel: "webhook",
		WebhookURL:  whSrv.URL,
		Title:       "Alert",
		Body:        "Allowed in tests",
	}); err != nil {
		t.Fatalf("expected AllowPrivateWebhooks dispatch to succeed, got %v", err)
	}
	if webhookHits.Load() != 1 {
		t.Fatalf("expected 1 webhook hit when AllowPrivateWebhooks=true, got %d", webhookHits.Load())
	}
}

func TestRateLimiterSweepThrottled(t *testing.T) {
	rl := newRateLimiter(5, time.Minute)
	baseMs := int64(1_700_000_000_000)
	// Fill > 4096 stale entries.
	for i := 0; i < 4100; i++ {
		rl.buckets[fmt.Sprintf("stale-%d", i)] = []int64{baseMs - 120_000}
	}
	// First Allow triggers sweep and clears stale buckets.
	rl.Allow("fresh-1", baseMs)
	if len(rl.buckets) != 1 {
		t.Fatalf("expected initial sweep to clear stale buckets, got %d", len(rl.buckets))
	}
	// Refill > 4096 stale entries within 10s (< 30s throttle): sweep must NOT run yet.
	for i := 0; i < 4100; i++ {
		rl.buckets[fmt.Sprintf("stale2-%d", i)] = []int64{baseMs - 120_000}
	}
	rl.Allow("fresh-2", baseMs+10_000)
	if len(rl.buckets) <= 4096 {
		t.Fatalf("expected sweep to be throttled within 30s, buckets shrunk to %d", len(rl.buckets))
	}
	// Advance past 30s -> next Allow sweeps again.
	rl.Allow("fresh-3", baseMs+31_000)
	if len(rl.buckets) > 10 {
		t.Fatalf("expected sweep after 30s throttle, got %d buckets", len(rl.buckets))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
