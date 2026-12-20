package relay

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func TestWave3ReplayGuardPreAuthDoSImmunity(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("dos-test", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	attacker := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("initSpace failed: %d %s", resp.StatusCode, raw)
	}

	handler := env.srv.Handler()
	nowMs := env.srv.nowMs()
	listURI := "/v1/sync/spaces/" + spaceID + "/objects"

	// Flood 200 unauthenticated (non-member) and bad-signature requests; replay guard must NOT consume their nonces.
	for i := 0; i < 100; i++ {
		nonce := fmt.Sprintf("attacker-nonmember-%04d", i)
		sig := SignSyncRequest(attacker.priv, http.MethodGet, listURI, nil, nowMs, nonce)
		req := httptest.NewRequest(http.MethodGet, listURI, nil)
		req.Header.Set("X-StarHelm-Pub", attacker.pubB64)
		req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-StarHelm-Nonce", nonce)
		req.Header.Set("X-StarHelm-Sig", sig)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-member, got %d", rec.Code)
		}
	}
	for i := 0; i < 100; i++ {
		nonce := fmt.Sprintf("attacker-badsig-%04d", i)
		req := httptest.NewRequest(http.MethodGet, listURI, nil)
		req.Header.Set("X-StarHelm-Pub", desk.pubB64)
		req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-StarHelm-Nonce", nonce)
		req.Header.Set("X-StarHelm-Sig", connectproto.EncodeB64(make([]byte, 64)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for bad sig, got %d", rec.Code)
		}
	}

	// Legitimate member reusing the exact same nonce that failed with a bad signature MUST still succeed!
	reusedNonce := "attacker-badsig-0001"
	sig := SignSyncRequest(desk.priv, http.MethodGet, listURI, nil, nowMs, reusedNonce)
	req := httptest.NewRequest(http.MethodGet, listURI, nil)
	req.Header.Set("X-StarHelm-Pub", desk.pubB64)
	req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
	req.Header.Set("X-StarHelm-Nonce", reusedNonce)
	req.Header.Set("X-StarHelm-Sig", sig)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("legit request after bad-sig DoS failed: %d %s", rec.Code, rec.Body.String())
	}

	// Replaying the authenticated nonce MUST be rejected.
	reqReplay := httptest.NewRequest(http.MethodGet, listURI, nil)
	reqReplay.Header.Set("X-StarHelm-Pub", desk.pubB64)
	reqReplay.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
	reqReplay.Header.Set("X-StarHelm-Nonce", reusedNonce)
	reqReplay.Header.Set("X-StarHelm-Sig", sig)
	recReplay := httptest.NewRecorder()
	handler.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on authenticated replay, got %d", recReplay.Code)
	}

	// Verify syncStore.syncReplay is separate from bridge s.replay.
	if env.srv.syncStore.syncReplay == env.srv.replay {
		t.Fatal("expected syncStore.syncReplay to be isolated from Server.replay")
	}
}

func TestWave3AdminCORSLoopbackGuard(t *testing.T) {
	cases := []struct {
		origin  string
		reqHost string
		want    bool
	}{
		{"https://relay.example.com", "relay.example.com", true},
		{"http://localhost:5173", "relay.example.com", false},
		{"http://127.0.0.1:8081", "relay.example.com", false},
		{"http://[::1]:5173", "relay.example.com", false},
		{"http://localhost:5173", "127.0.0.1:8080", true},
		{"http://127.0.0.1:8081", "localhost:8080", true},
		{"http://[::1]:5173", "[::1]:8080", true},
		{"https://evil.test", "127.0.0.1:8080", false},
		{"http://localhost:5173", "", false},
	}
	for _, tc := range cases {
		if got := isAllowedAdminOrigin(tc.origin, tc.reqHost); got != tc.want {
			t.Errorf("isAllowedAdminOrigin(%q, %q) = %v, want %v", tc.origin, tc.reqHost, got, tc.want)
		}
	}
}

func TestWave3SpaceDeleteVsPutRace(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("del-race", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("initSpace: %d %s", resp.StatusCode, raw)
	}

	handler := env.srv.Handler()
	nowMs := env.srv.nowMs()

	var wg sync.WaitGroup
	startCh := make(chan struct{})
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-startCh
			for i := 0; i < 20; i++ {
				uri := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/race_%d_%d.enc", spaceID, desk.hostID, worker, i)
				body := []byte(fmt.Sprintf("race-payload-%d-%d", worker, i))
				nonce := fmt.Sprintf("race-%d-%d-%d", worker, i, time.Now().UnixNano())
				sig := SignSyncRequest(desk.priv, http.MethodPut, uri, body, nowMs, nonce)
				req := httptest.NewRequest(http.MethodPut, uri, bytes.NewReader(body))
				req.Header.Set("X-StarHelm-Pub", desk.pubB64)
				req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
				req.Header.Set("X-StarHelm-Nonce", nonce)
				req.Header.Set("X-StarHelm-Sig", sig)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
					t.Errorf("unexpected status during delete race: %d %s", rec.Code, rec.Body.String())
				}
			}
		}(w)
	}

	close(startCh)
	time.Sleep(2 * time.Millisecond)
	if err := env.srv.syncStore.DeleteSpaceAdmin(spaceID); err != nil {
		t.Fatalf("DeleteSpaceAdmin: %v", err)
	}
	wg.Wait()

	// Verify space directory was NOT resurrected by any racing PUT.
	if _, err := os.Stat(env.srv.syncStore.spaceDir(spaceID)); !os.IsNotExist(err) {
		t.Fatalf("deleted space directory was resurrected! stat err=%v", err)
	}
}

func TestWave3WALIntegritySameSizeOverwrite(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("wal-etag", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("initSpace: %d %s", resp.StatusCode, raw)
	}

	key := fmt.Sprintf("hosts/%s/ops/same_size.enc", desk.hostID)
	bodyV1 := []byte("AAAAAAAA-16bytes")
	bodyV2 := []byte("BBBBBBBB-16bytes") // exact same length (16 bytes), different SHA-256 ETag!
	resp, raw = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+key, bodyV1, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT v1: %d %s", resp.StatusCode, raw)
	}

	// Simulate SIGKILL between pre-log WAL for bodyV2 and os.Rename (disk still holds bodyV1, WAL claims bodyV2).
	env.srv.syncStore.closeWALFilesWithoutCompaction()
	walPath := env.srv.syncStore.spaceIndexWALPath(spaceID)
	f, err := os.OpenFile(walPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open wal: %v", err)
	}
	fakeEntry, _ := json.Marshal(syncIndexWALEntry{
		Op:      "+",
		Key:     key,
		Size:    int64(len(bodyV2)),
		ETag:    sha256Hex(bodyV2),
		ModUnix: env.nowFunc().UTC().UnixNano(),
	})
	_, _ = f.Write(append(fakeEntry, '\n'))
	_ = f.Close()

	reopened, err := newSyncStore(env.dir, env.nowFunc, time.Minute)
	if err != nil {
		t.Fatalf("reopen syncStore: %v", err)
	}
	defer reopened.Close()

	entry := reopened.getSpace(spaceID)
	objs, _, _, _, _, err := reopened.listSpaceObjects(entry, "hosts/", "", "", env.nowFunc())
	if err != nil {
		t.Fatalf("listSpaceObjects: %v", err)
	}
	if reopened.diskFullWalkCount.Load() != 1 {
		t.Fatalf("expected full disk rebuild on same-size ETag mismatch, got diskFullWalkCount=%d", reopened.diskFullWalkCount.Load())
	}
	if len(objs) != 1 || objs[0].ETag != sha256Hex(bodyV1) {
		t.Fatalf("expected repaired ETag %s (bodyV1), got %+v", sha256Hex(bodyV1), objs)
	}
}

func TestWave3AppendAuditWALCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	st, err := newAdminAuthStore(dir, "admin", "StrongPass!123", func() time.Time { return now })
	if err != nil {
		t.Fatalf("newAdminAuthStore: %v", err)
	}

	for i := 0; i < 30; i++ {
		st.AppendAudit("admin", RoleSuperAdmin, fmt.Sprintf("action.%02d", i), "target", "127.0.0.1", "ok", "detail")
	}
	if _, err := os.Stat(st.auditWALPath()); err != nil {
		t.Fatalf("expected audit.wal to exist before compaction: %v", err)
	}
	// Simulate crash (close FD without running Close() compaction).
	st.mu.Lock()
	st.closeAuditWALFileLocked()
	st.mu.Unlock()

	// Append a torn line to audit.wal to verify crash-resilient replay.
	wf, err := os.OpenFile(st.auditWALPath(), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = wf.WriteString(`{"id":"torn-line`)
	_ = wf.Close()

	reopened, err := newAdminAuthStore(dir, "admin", "StrongPass!123", func() time.Time { return now })
	if err != nil {
		t.Fatalf("reopen adminAuthStore: %v", err)
	}
	defer reopened.Close()

	if got := reopened.AuditCount(); got != 30 {
		t.Fatalf("expected 30 audit entries recovered from WAL, got %d", got)
	}
	// Trigger compaction at exactly 256 WAL events (30 replayed + 226 new = 256).
	for i := 0; i < adminAuditWALCompactOps-30; i++ {
		reopened.AppendAudit("admin", RoleSuperAdmin, "bulk.op", "target", "127.0.0.1", "ok", "")
	}
	if _, err := os.Stat(reopened.auditWALPath()); !os.IsNotExist(err) {
		t.Fatalf("expected audit.wal to be removed after compaction, stat err=%v", err)
	}
	if _, err := os.Stat(reopened.auditPath()); err != nil {
		t.Fatalf("expected audit.json to exist after compaction: %v", err)
	}
}

func TestWave3ListObjectsCachedResponse(t *testing.T) {
	srv, spaceID, desk, _ := setupBenchRelaySpace2000(t)
	handler := srv.Handler()
	nowMs := srv.nowMs()
	listURI := fmt.Sprintf("/v1/sync/spaces/%s/objects", spaceID)

	doList := func(nonce string, acceptGzip bool) (*httptest.ResponseRecorder, SyncObjectsListResponse) {
		sig := SignSyncRequest(desk.priv, http.MethodGet, listURI, nil, nowMs, nonce)
		req := httptest.NewRequest(http.MethodGet, listURI, nil)
		req.Header.Set("X-StarHelm-Pub", desk.pubB64)
		req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-StarHelm-Nonce", nonce)
		req.Header.Set("X-StarHelm-Sig", sig)
		if acceptGzip {
			req.Header.Set("Accept-Encoding", "gzip")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("LIST failed: %d %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.Bytes()
		if rec.Header().Get("Content-Encoding") == "gzip" {
			gr, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				t.Fatalf("gzip reader: %v", err)
			}
			body, err = io.ReadAll(gr)
			_ = gr.Close()
			if err != nil {
				t.Fatalf("gzip read: %v", err)
			}
		}
		var out SyncObjectsListResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("unmarshal list: %v", err)
		}
		return rec, out
	}

	rec1, list1 := doList("list-cache-1", false)
	rec2, list2 := doList("list-cache-2", false)
	rec3, list3 := doList("list-cache-3", true)
	if len(list1.Objects) != 2001 || len(list2.Objects) != 2001 || len(list3.Objects) != 2001 {
		t.Fatalf("expected 2001 objects, got %d / %d / %d", len(list1.Objects), len(list2.Objects), len(list3.Objects))
	}
	if !bytes.Equal(rec1.Body.Bytes(), rec2.Body.Bytes()) {
		t.Fatal("cached raw JSON response differed from initial response")
	}
	if rec3.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("expected gzip encoding on Accept-Encoding: gzip")
	}

	// Mutate space (PUT a new object) -> cache MUST auto-invalidate and return 2002 objects!
	putURI := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/new_cached_inval.enc", spaceID, desk.hostID)
	putBody := []byte("invalidate-cache-body")
	putSig := SignSyncRequest(desk.priv, http.MethodPut, putURI, putBody, nowMs, "put-inval-001")
	putReq := httptest.NewRequest(http.MethodPut, putURI, bytes.NewReader(putBody))
	putReq.Header.Set("X-StarHelm-Pub", desk.pubB64)
	putReq.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
	putReq.Header.Set("X-StarHelm-Nonce", "put-inval-001")
	putReq.Header.Set("X-StarHelm-Sig", putSig)
	putReq.Header.Set("If-None-Match", "*")
	putRec := httptest.NewRecorder()
	handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT invalidation object failed: %d %s", putRec.Code, putRec.Body.String())
	}

	_, list4 := doList("list-cache-4", false)
	if len(list4.Objects) != 2002 {
		t.Fatalf("expected 2002 objects after cache invalidation, got %d", len(list4.Objects))
	}
}

func TestWave3WebhookProviderHostnameAndFCMSingleflight(t *testing.T) {
	// 1) Hostname-only webhook provider detection (path/query spoofing cannot trick provider selection).
	providerCases := []struct {
		rawURL string
		want   string
	}{
		{"https://oapi.dingtalk.com/robot/send?access_token=abc", "dingtalk"},
		{"https://evil.example/oapi.dingtalk.com/robot/send", "generic"},
		{"https://ntfy.sh/my-topic", "ntfy"},
		{"https://ntfy.internal.example/topic", "ntfy"},
		{"https://evil.example/?ref=ntfy.sh", "generic"},
		{"https://api.day.app/key/title/body", "generic"},
	}
	for _, tc := range providerCases {
		u, err := url.Parse(tc.rawURL)
		if err != nil {
			t.Fatal(err)
		}
		if got := detectWebhookProvider(u); got != tc.want {
			t.Errorf("detectWebhookProvider(%q) = %q, want %q", tc.rawURL, got, tc.want)
		}
	}

	// 2) Concurrent getFCMBearer calls deduplicate into a SINGLE OAuth HTTP request.
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})

	var oauthCalls atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oauthCalls.Add(1)
		time.Sleep(40 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"singleflight-token","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	saJSON, _ := json.Marshal(map[string]string{
		"project_id":   "proj-1",
		"client_email": "bot@proj-1.iam.gserviceaccount.com",
		"token_uri":    oauthSrv.URL,
		"private_key":  string(pemBytes),
	})
	disp, err := NewPushDispatcher(PushConfig{
		FCMServiceAccountJSON: string(saJSON),
		HTTPClient:            oauthSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewPushDispatcher: %v", err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			tok, gErr := disp.getFCMBearer(context.Background())
			if gErr != nil || tok != "singleflight-token" {
				t.Errorf("getFCMBearer: tok=%q err=%v", tok, gErr)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := oauthCalls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight OAuth call across 16 concurrent callers, got %d", got)
	}
}

func BenchmarkWave3RelayListFull2000ObjectsCached(b *testing.B) {
	srv, spaceID, _, _ := setupBenchRelaySpace2000(b)
	entry := srv.syncStore.getSpace(spaceID)
	now := srv.nowFn().UTC()

	// Warm both raw and gzip caches.
	if _, _, _, _, err := srv.syncStore.listSpaceObjectsEncoded(entry, "", "", "", false, now); err != nil {
		b.Fatal(err)
	}
	if _, _, _, _, err := srv.syncStore.listSpaceObjectsEncoded(entry, "", "", "", true, now); err != nil {
		b.Fatal(err)
	}

	b.Run("RawJSON_2000Objects_CacheHit", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			raw, isGz, _, nm, err := srv.syncStore.listSpaceObjectsEncoded(entry, "", "", "", false, now)
			if err != nil || nm || isGz || len(raw) == 0 {
				b.Fatalf("unexpected cached raw list: len=%d gz=%v nm=%v err=%v", len(raw), isGz, nm, err)
			}
		}
	})

	b.Run("GzipJSON_2000Objects_CacheHit", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			gz, isGz, _, nm, err := srv.syncStore.listSpaceObjectsEncoded(entry, "", "", "", true, now)
			if err != nil || nm || !isGz || len(gz) == 0 {
				b.Fatalf("unexpected cached gzip list: len=%d gz=%v nm=%v err=%v", len(gz), isGz, nm, err)
			}
		}
	})
}

func BenchmarkWave3RelayPutWriteOnceOpsExcl(b *testing.B) {
	srv, spaceID, desk, _ := setupBenchRelaySpace2000(b)
	handler := srv.Handler()
	payload := []byte(`{"op":"benchmark-put-encrypted-envelope-payload-128bytes-0123456789abcdef0123456789abcdef0123456789abcdef"}`)
	nowMs := srv.nowMs()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		seq := benchNonceSeq.Add(1)
		uri := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/wo_%010d.enc", spaceID, desk.hostID, seq)
		nonce := "bench-wo-" + strconv.FormatInt(seq, 10)
		sig := SignSyncRequest(desk.priv, http.MethodPut, uri, payload, nowMs, nonce)

		req := httptest.NewRequest(http.MethodPut, uri, bytes.NewReader(payload))
		req.Header.Set("X-StarHelm-Pub", desk.pubB64)
		req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-StarHelm-Nonce", nonce)
		req.Header.Set("X-StarHelm-Sig", sig)
		req.Header.Set("If-None-Match", "*")

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("write-once PUT failed at iter %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
}

func BenchmarkWave3AdminAppendAuditWAL(b *testing.B) {
	dir := b.TempDir()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	st, err := newAdminAuthStore(dir, "admin", "StrongPass!123", func() time.Time { return now })
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st.AppendAudit("admin", RoleSuperAdmin, "space.update", "space-1", "127.0.0.1", "ok", "quota updated")
	}
}
