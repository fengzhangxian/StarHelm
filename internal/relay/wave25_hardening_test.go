package relay

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func dialSyncSpaceWSTest(ctx context.Context, tsURL, spaceID string, id testIdentity, nowMs int64, nonce string) (*websocket.Conn, *http.Response, error) {
	wsBase := "ws" + strings.TrimPrefix(tsURL, "http")
	wsPath := "/v1/sync/spaces/" + spaceID + "/ws"
	sig := SignSyncRequest(id.priv, http.MethodGet, wsPath, nil, nowMs, nonce)
	hdr := http.Header{}
	hdr.Set("X-StarHelm-Pub", id.pubB64)
	hdr.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
	hdr.Set("X-StarHelm-Nonce", nonce)
	hdr.Set("X-StarHelm-Sig", sig)
	return websocket.Dial(ctx, wsBase+wsPath, &websocket.DialOptions{HTTPHeader: hdr})
}

func TestWave25DeleteSpaceAdminConcurrentInitAndSubscribers(t *testing.T) {
	env := newSyncTestEnv(t, "adm-wave25", time.Minute)
	if err := env.srv.syncStore.SetRegistrationMode(RegistrationModeOpen); err != nil {
		t.Fatalf("SetRegistrationMode: %v", err)
	}
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	mob := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
		{HostID: mob.hostID, Role: domain.SyncRoleMobileClient, PubKey: mob.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	// Part 1: Deterministic check that while a space is marked deleting and still present in st.spaces,
	// InitSpace rejects with errSyncSpaceDeleting (409 Conflict) rather than racing on disk.
	if _, err := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); err != nil {
		t.Fatalf("initial InitSpace: %v", err)
	}
	entry0 := env.srv.syncStore.getSpace(spaceID)
	if entry0 == nil {
		t.Fatalf("expected space entry in map")
	}
	entry0.deleting.Store(true)
	if _, err := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); !errors.Is(err, errSyncSpaceDeleting) {
		t.Fatalf("expected errSyncSpaceDeleting while deleting flag is set, got %v", err)
	}
	initResp, initRaw := env.initSpace(spaceID, g, "", "198.51.100.1")
	if initResp.StatusCode != http.StatusConflict || !strings.Contains(string(initRaw), `"space_deleting"`) {
		t.Fatalf("expected 409 space_deleting on HTTP init during delete, got %d %s", initResp.StatusCode, string(initRaw))
	}
	entry0.deleting.Store(false)

	// Part 2: Repeated concurrent DeleteSpaceAdmin + WS subscriber joins + InitSpace retries.
	// Verify:
	//   (a) zero dangling WS subscribers left on the deleted entry;
	//   (b) all previously connected WS subscribers are closed;
	//   (c) a newly initialized space is never wiped by the completing DeleteSpaceAdmin.
	for round := 0; round < 5; round++ {
		oldEntry := env.srv.syncStore.getSpace(spaceID)
		if oldEntry == nil {
			if _, err := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); err != nil {
				t.Fatalf("round %d InitSpace: %v", round, err)
			}
			oldEntry = env.srv.syncStore.getSpace(spaceID)
		}

		wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
		activeWS, _, err := dialSyncSpaceWSTest(wsCtx, env.ts.URL, spaceID, desk, env.nowFunc().UnixMilli(), fmt.Sprintf("active-ws-%d", round))
		if err != nil {
			wsCancel()
			t.Fatalf("round %d dial active WS: %v", round, err)
		}

		// Wait until active subscriber is registered on oldEntry.
		deadline := time.Now().Add(time.Second)
		for {
			oldEntry.subMu.RLock()
			cnt := len(oldEntry.subs)
			oldEntry.subMu.RUnlock()
			if cnt >= 1 {
				break
			}
			if time.Now().After(deadline) {
				wsCancel()
				t.Fatalf("round %d timed out waiting for subscriber registration", round)
			}
			time.Sleep(5 * time.Millisecond)
		}

		var wg sync.WaitGroup
		startCh := make(chan struct{})
		var reinitSucceeded atomic.Bool

		// Goroutines racing WS subscriber registrations during deletion.
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				<-startCh
				cCtx, cCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cCancel()
				for i := 0; i < 4; i++ {
					conn, _, dErr := dialSyncSpaceWSTest(cCtx, env.ts.URL, spaceID, mob, env.nowFunc().UnixMilli(), fmt.Sprintf("race-ws-%d-%d-%d", round, worker, i))
					if dErr == nil && conn != nil {
						// Drain briefly until closed or canceled.
						rCtx, rCancel := context.WithTimeout(cCtx, 150*time.Millisecond)
						_, _, _ = conn.Read(rCtx)
						rCancel()
						_ = conn.CloseNow()
					}
				}
			}(w)
		}

		// Goroutine racing InitSpace continuously until deletion completes and re-init succeeds.
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			retryDeadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(retryDeadline) {
				_, initErr := env.srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g})
				if initErr == nil {
					reinitSucceeded.Store(true)
					return
				}
				if !errors.Is(initErr, errSyncSpaceExists) && !errors.Is(initErr, errSyncSpaceDeleting) {
					t.Errorf("round %d unexpected InitSpace error during delete race: %v", round, initErr)
					return
				}
				time.Sleep(2 * time.Millisecond)
			}
		}()

		close(startCh)
		time.Sleep(2 * time.Millisecond)
		if err := env.srv.syncStore.DeleteSpaceAdmin(spaceID); err != nil {
			wsCancel()
			t.Fatalf("round %d DeleteSpaceAdmin: %v", round, err)
		}

		// Active WS subscriber must be closed promptly by DeleteSpaceAdmin.
		readCtx, readCancel := context.WithTimeout(wsCtx, 2*time.Second)
		_, _, readErr := activeWS.Read(readCtx)
		readCancel()
		_ = activeWS.CloseNow()
		wsCancel()
		if readErr == nil {
			t.Fatalf("round %d expected active WS subscriber to be closed on space deletion", round)
		}

		wg.Wait()

		// Zero dangling subscribers on the deleted entry.
		oldEntry.subMu.RLock()
		dangling := len(oldEntry.subs)
		oldEntry.subMu.RUnlock()
		if dangling != 0 {
			t.Fatalf("round %d leaked %d dangling subscribers on deleted space entry", round, dangling)
		}

		// Verify concurrent re-init succeeded and its on-disk files were NOT wiped by DeleteSpaceAdmin.
		if !reinitSucceeded.Load() {
			t.Fatalf("round %d expected concurrent InitSpace to succeed after DeleteSpaceAdmin finished", round)
		}
		newEntry := env.srv.syncStore.getSpace(spaceID)
		if newEntry == nil || newEntry == oldEntry {
			t.Fatalf("round %d expected a fresh space entry after re-init", round)
		}
		groupPath := filepath.Join(env.srv.syncStore.spaceDir(spaceID), "group.json")
		if _, err := os.Stat(groupPath); err != nil {
			t.Fatalf("round %d newly initialized space group.json missing (wiped by delete race!): %v", round, err)
		}
		metaPath := env.srv.syncStore.spaceAdminMetaPath(spaceID)
		if _, err := os.Stat(metaPath); err != nil {
			t.Fatalf("round %d newly initialized space admin meta missing (wiped by delete race!): %v", round, err)
		}
	}
}

type wave25CountingReader struct {
	remaining int64
	readBytes atomic.Int64
}

func (r *wave25CountingReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.remaining {
		n = int(r.remaining)
	}
	for i := 0; i < n; i++ {
		p[i] = 'a'
	}
	r.remaining -= int64(n)
	r.readBytes.Add(int64(n))
	return n, nil
}

func connectTestHostTunnel(t *testing.T, tsURL string, hostIDObj testIdentity, nowMs int64, authorizedPubs []string, backendHandler http.Handler) (string, func()) {
	t.Helper()
	wsBase := "ws" + strings.TrimPrefix(tsURL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hWS, _, err := websocket.Dial(ctx, wsBase+"/v1/host/connect", nil)
	if err != nil {
		t.Fatalf("host connect ws dial: %v", err)
	}
	_, chRaw, err := hWS.Read(ctx)
	if err != nil {
		_ = hWS.CloseNow()
		t.Fatalf("read challenge: %v", err)
	}
	var ch connectproto.HostChallengePayload
	if err := json.Unmarshal(chRaw, &ch); err != nil {
		_ = hWS.CloseNow()
		t.Fatalf("unmarshal challenge: %v", err)
	}
	hostSig := ed25519.Sign(hostIDObj.priv, connectproto.HostChallengeMessage(ch.Challenge, nowMs))
	authBytes, _ := json.Marshal(connectproto.HostAuthPayload{
		HostPubKeyB64: hostIDObj.pubB64,
		HostName:      "Wave25-Host",
		TsMs:          nowMs,
		SignatureB64:  connectproto.EncodeB64(hostSig),
	})
	if err := hWS.Write(ctx, websocket.MessageText, authBytes); err != nil {
		_ = hWS.CloseNow()
		t.Fatalf("write auth: %v", err)
	}
	_, resRaw, err := hWS.Read(ctx)
	if err != nil {
		_ = hWS.CloseNow()
		t.Fatalf("read auth result: %v", err)
	}
	var authRes connectproto.HostAuthResult
	if err := json.Unmarshal(resRaw, &authRes); err != nil || !authRes.OK {
		_ = hWS.CloseNow()
		t.Fatalf("host auth failed: err=%v res=%+v", err, authRes)
	}

	netConn := websocket.NetConn(context.Background(), hWS, websocket.MessageBinary)
	yCfg := yamux.DefaultConfig()
	yCfg.LogOutput = io.Discard
	yClient, err := yamux.Client(netConn, yCfg)
	if err != nil {
		_ = netConn.Close()
		t.Fatalf("yamux client: %v", err)
	}

	ctrlStream, err := yClient.OpenStream()
	if err != nil {
		_ = yClient.Close()
		t.Fatalf("open control stream: %v", err)
	}
	statePayload, _ := json.Marshal(connectproto.HostSyncState{
		HostName:             "Wave25-Host",
		AuthorizedDevicePubs: authorizedPubs,
	})
	if err := json.NewEncoder(ctrlStream).Encode(connectproto.ControlMessage{Type: "sync_state", Data: statePayload}); err != nil {
		_ = ctrlStream.Close()
		_ = yClient.Close()
		t.Fatalf("send sync_state: %v", err)
	}

	var backendSrv *http.Server
	if backendHandler != nil {
		backendSrv = &http.Server{Handler: backendHandler}
		go func() {
			_ = backendSrv.Serve(yClient)
		}()
	}

	cleanup := func() {
		if backendSrv != nil {
			_ = backendSrv.Close()
		}
		_ = ctrlStream.Close()
		_ = yClient.Close()
		_ = hWS.CloseNow()
	}
	return authRes.HostID, cleanup
}

func TestWave25HostTunnelProxyMaxBytesWithBogusUpgrade(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	srv, err := NewServer(ServerConfig{
		NowFunc: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer func() {
		ts.Close()
		_ = srv.Close()
	}()

	hostIDObj := newTestIdentity(t)
	deviceIDObj := newTestIdentity(t)

	var backendMu sync.Mutex
	backendByCase := make(map[string]int64)
	backendHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		caseKey := r.Header.Get("X-Wave25-Case")
		backendMu.Lock()
		backendByCase[caseKey] += n
		backendMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	hostID, cleanup := connectTestHostTunnel(t, ts.URL, hostIDObj, now.UnixMilli(), []string{deviceIDObj.pubB64}, backendHandler)
	defer cleanup()

	// Wait until host state is synced on relay.
	deadline := time.Now().Add(time.Second)
	for {
		hs := srv.getHost(hostID)
		if hs != nil && hs.isStateSynced() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("host %s never synced state", hostID)
		}
		time.Sleep(10 * time.Millisecond)
	}

	signEdge := func(req *http.Request, nonce string) {
		tsMs := now.UnixMilli()
		sig := connectproto.SignEdgeAuth(deviceIDObj.priv, hostID, tsMs, nonce)
		req.Header.Set("X-StarHelm-Device-Pub", deviceIDObj.pubB64)
		req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(tsMs, 10))
		req.Header.Set("X-StarHelm-Nonce", nonce)
		req.Header.Set("X-StarHelm-Sig", sig)
	}

	cases := []struct {
		name          string
		upgradeHeader string
	}{
		{name: "bogus_upgrade_header", upgradeHeader: "bogus"},
		{name: "websocket_upgrade_on_non_ws_path", upgradeHeader: "websocket"},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Use a streaming reader with ContentLength == -1 so MaxBytesReader itself (not just ContentLength pre-check) is enforced.
			oversize := int64(connectproto.MaxHTTPBodyBytes) + 128*1024
			streamBody := &wave25CountingReader{remaining: oversize}

			req, err := http.NewRequest(http.MethodPost, ts.URL+"/h/"+hostID+"/api/upload", streamBody)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			req.ContentLength = -1
			req.Header.Set("Upgrade", tc.upgradeHeader)
			req.Header.Set("X-Wave25-Case", tc.name)
			signEdge(req, fmt.Sprintf("wave25-upgrade-%d", i))

			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatalf("Do request: %v", err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode != http.StatusRequestEntityTooLarge {
				t.Fatalf("expected 413 Request Entity Too Large with Upgrade=%q, got %d body=%s", tc.upgradeHeader, resp.StatusCode, string(raw))
			}
			backendMu.Lock()
			got := backendByCase[tc.name]
			backendMu.Unlock()
			if got > connectproto.MaxHTTPBodyBytes {
				t.Fatalf("backend received %d bytes (> %d ceiling) despite MaxBytesReader", got, connectproto.MaxHTTPBodyBytes)
			}
		})
	}
}

func TestWave25HostConnectRateLimitAndHandshakeSem(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	srv, err := NewServer(ServerConfig{NowFunc: nowFn})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	handler := srv.Handler()

	// 1) Exhaust per-IP rate limit on /v1/host/connect.
	for i := 0; i < HostConnectRateLimitPerMin; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/host/connect", nil)
		req.RemoteAddr = "203.0.113.10:50000"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("request %d unexpectedly rate-limited before cap (%d)", i+1, HostConnectRateLimitPerMin)
		}
	}

	// Next request from same IP must return 429 Too Many Requests.
	reqOver := httptest.NewRequest(http.MethodGet, "/v1/host/connect", nil)
	reqOver.RemoteAddr = "203.0.113.10:50001"
	recOver := httptest.NewRecorder()
	handler.ServeHTTP(recOver, reqOver)
	if recOver.Code != http.StatusTooManyRequests || !strings.Contains(recOver.Body.String(), `"rate_limited"`) {
		t.Fatalf("expected 429 rate_limited after exhausting burst, got %d %s", recOver.Code, recOver.Body.String())
	}

	// A different IP must NOT be rate-limited.
	reqOther := httptest.NewRequest(http.MethodGet, "/v1/host/connect", nil)
	reqOther.RemoteAddr = "203.0.113.11:50002"
	recOther := httptest.NewRecorder()
	handler.ServeHTTP(recOther, reqOther)
	if recOther.Code == http.StatusTooManyRequests {
		t.Fatalf("different IP should not be rate-limited, got 429 %s", recOther.Body.String())
	}

	// Verify semaphore was cleanly released on every failed websocket.Accept.
	if got := len(srv.hostHandshakeSem); got != 0 {
		t.Fatalf("expected hostHandshakeSem to be empty after failed upgrades, got %d", got)
	}

	// 2) Saturate hostHandshakeSem -> must immediately return 503 Service Unavailable.
	for i := 0; i < MaxConcurrentHostHandshakes; i++ {
		srv.hostHandshakeSem <- struct{}{}
	}
	reqBusy := httptest.NewRequest(http.MethodGet, "/v1/host/connect", nil)
	reqBusy.RemoteAddr = "203.0.113.12:50003"
	recBusy := httptest.NewRecorder()
	handler.ServeHTTP(recBusy, reqBusy)
	if recBusy.Code != http.StatusServiceUnavailable || !strings.Contains(recBusy.Body.String(), `"handshake_busy"`) {
		t.Fatalf("expected 503 handshake_busy when semaphore full, got %d %s", recBusy.Code, recBusy.Body.String())
	}
	for i := 0; i < MaxConcurrentHostHandshakes; i++ {
		<-srv.hostHandshakeSem
	}

	// 3) Advance clock past window -> original IP is allowed again, and a live tunnel releases
	// its handshake semaphore slot BEFORE entering the long-lived tunnel loop.
	clockMu.Lock()
	now = now.Add(61 * time.Second)
	clockMu.Unlock()

	ts := httptest.NewServer(handler)
	defer ts.Close()
	hostIDObj := newTestIdentity(t)
	_, cleanup := connectTestHostTunnel(t, ts.URL, hostIDObj, nowFn().UnixMilli(), nil, nil)
	defer cleanup()

	deadline := time.Now().Add(time.Second)
	for srv.HostsOnline() < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("expected host to become online after handshake")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := len(srv.hostHandshakeSem); got != 0 {
		t.Fatalf("expected hostHandshakeSem to be released before entering tunnel loop, got %d held", got)
	}
}

func TestWave25BodyReadDeadlineHelper(t *testing.T) {
	// Safe no-op on httptest.ResponseRecorder.
	rec := httptest.NewRecorder()
	cleanup := withBodyReadDeadline(rec, 100*time.Millisecond)
	cleanup()

	// Real TCP slowloris body stall: client sends headers with Content-Length: 1024
	// and never sends body bytes; handler with 120ms body deadline must time out promptly.
	errCh := make(chan error, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clearDeadline := withBodyReadDeadline(w, 120*time.Millisecond)
		_, err := io.ReadAll(r.Body)
		errCh <- err
		if err != nil && os.IsTimeout(err) {
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusRequestTimeout)
			return
		}
		clearDeadline()
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	conn, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("dial test server: %v", err)
	}
	defer conn.Close()

	rawReq := "POST /slow HTTP/1.1\r\nHost: localhost\r\nContent-Length: 1024\r\n\r\npart"
	if _, err := conn.Write([]byte(rawReq)); err != nil {
		t.Fatalf("write partial request: %v", err)
	}

	select {
	case readErr := <-errCh:
		if readErr == nil || !os.IsTimeout(readErr) {
			t.Fatalf("expected timeout error from stalled body read, got %v", readErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("handler hung instead of timing out slowloris body read")
	}

	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	respLine, _ := bufio.NewReader(conn).ReadString('\n')
	if !strings.Contains(respLine, "408") {
		t.Fatalf("expected 408 response line, got %q", respLine)
	}
}
