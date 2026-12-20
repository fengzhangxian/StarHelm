package connect

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func decodePairQRFromURI(t *testing.T, pairURI string) connectproto.QRPairingPayload {
	t.Helper()
	b64 := strings.TrimPrefix(pairURI, "starhelm://pair?v=1&d=")
	raw, err := connectproto.DecodeB64(b64)
	if err != nil {
		t.Fatalf("DecodeB64 pairURI: %v", err)
	}
	var qr connectproto.QRPairingPayload
	if err := json.Unmarshal(raw, &qr); err != nil {
		t.Fatalf("unmarshal QRPairingPayload: %v", err)
	}
	return qr
}

func buildSignedPairEnvelope(t *testing.T, mgr *Manager, qr connectproto.QRPairingPayload, devPub ed25519.PublicKey, devPriv ed25519.PrivateKey, nonce string) []byte {
	t.Helper()
	devPubB64 := connectproto.EncodeB64(devPub)
	tsMs := mgr.nowMs()
	hostPairXBytes, err := connectproto.DecodeB64(qr.PairX25519Pub)
	if err != nil {
		t.Fatalf("decode PairX25519Pub: %v", err)
	}
	sigMsg := []byte(fmt.Sprintf("starhelm-pair-v1|%s|%s|%s|%s|%d|%s", qr.HostID, qr.PairCode, devPubB64, "", tsMs, nonce))
	sig := ed25519.Sign(devPriv, sigMsg)
	bodyBytes, _ := json.Marshal(connectproto.PairRequestBody{
		PairCode:     qr.PairCode,
		DevicePubKey: devPubB64,
		DeviceName:   "Test Phone",
		Platform:     "ios",
		TsMs:         tsMs,
		Nonce:        nonce,
		SignatureB64: connectproto.EncodeB64(sig),
	})
	cXPub, nonceB64, ctB64, err := connectproto.EncryptPairPayload(hostPairXBytes, qr.HostID, bodyBytes)
	if err != nil {
		t.Fatalf("EncryptPairPayload: %v", err)
	}
	envBytes, _ := json.Marshal(connectproto.PairRequestEnvelope{
		HostID:        qr.HostID,
		ClientXPubB64: cXPub,
		NonceB64:      nonceB64,
		CiphertextB64: ctB64,
	})
	return envBytes
}

func TestWave3BridgePairConcurrentRaceSingleUse(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg, _ := st.LoadSettings(ctx)
	cc := cfg.EffectiveConnectConfig()
	cc.Enabled = true
	cc.AllowLAN = true
	cc.AllowRelay = false
	cc.RequireConfirmCode = false
	cfg.Connect = &cc
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(Options{Store: st})
	defer mgr.Close()
	mgr.applyFromSettings(ctx)

	session, err := mgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	qr := decodePairQRFromURI(t, session.PairURI)

	handler := mgr.bridgeHandler()
	const contenders = 16
	var okCount atomic.Int32
	var rejectCount atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup

	for i := 0; i < contenders; i++ {
		devPub, devPriv, err := connectproto.GenerateEd25519Keypair()
		if err != nil {
			t.Fatal(err)
		}
		payload := buildSignedPairEnvelope(t, mgr, qr, devPub, devPriv, fmt.Sprintf("pair-race-nonce-%02d", i))
		wg.Add(1)
		go func(body []byte) {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/pair", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusForbidden:
				rejectCount.Add(1)
			default:
				t.Errorf("unexpected status code in /api/pair race: %d %s", rec.Code, rec.Body.String())
			}
		}(payload)
	}
	close(start)
	wg.Wait()

	if okCount.Load() != 1 || rejectCount.Load() != contenders-1 {
		t.Fatalf("single-use QR TOCTOU race! ok=%d reject=%d (want 1 ok, %d reject)", okCount.Load(), rejectCount.Load(), contenders-1)
	}

	// Also test requireCode6 == true: concurrent second /api/pair MUST return 409 Conflict!
	cfg.Connect.RequireConfirmCode = true
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	session2, err := mgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession #2: %v", err)
	}
	qr2 := decodePairQRFromURI(t, session2.PairURI)

	pub1, priv1, _ := connectproto.GenerateEd25519Keypair()
	pub2, priv2, _ := connectproto.GenerateEd25519Keypair()
	p1 := buildSignedPairEnvelope(t, mgr, qr2, pub1, priv1, "pair-code6-nonce-01")
	p2 := buildSignedPairEnvelope(t, mgr, qr2, pub2, priv2, "pair-code6-nonce-02")

	reqCtx1, cancel1 := context.WithCancel(ctx)
	defer cancel1()
	done1 := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/pair", bytes.NewReader(p1)).WithContext(reqCtx1)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		done1 <- rec.Code
	}()

	// Wait until pendingPair is registered.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.RLock()
		hasPending := mgr.pendingPair != nil
		mgr.mu.RUnlock()
		if hasPending {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/pair", bytes.NewReader(p2))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict while another requireCode6 pair is pending, got %d %s", rec2.Code, rec2.Body.String())
	}
	cancel1()
	<-done1
}

func TestWave3BridgeReplayPreAuthDoSImmunity(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg, _ := st.LoadSettings(ctx)
	cc := cfg.EffectiveConnectConfig()
	cc.Enabled = true
	cc.AllowLAN = false
	cc.AllowRelay = false
	cfg.Connect = &cc
	_ = st.SaveSettings(ctx, cfg)

	mgr := NewManager(Options{Store: st})
	defer mgr.Close()
	mgr.applyFromSettings(ctx)

	handler := mgr.bridgeHandler()
	nowMs := mgr.nowMs()
	fakePub, _, _ := connectproto.GenerateEd25519Keypair()

	// Send 100 unauthorized /api/handshake + 100 invalid /api/rpc requests.
	for i := 0; i < 100; i++ {
		hsBody, _ := json.Marshal(connectproto.HandshakeRequest{
			DevicePubKey:  connectproto.EncodeB64(fakePub),
			ClientXPubB64: connectproto.EncodeB64(make([]byte, 32)),
			TsMs:          nowMs,
			Nonce:         fmt.Sprintf("unauth-hs-%04d", i),
			SignatureB64:  connectproto.EncodeB64(make([]byte, 64)),
		})
		req := httptest.NewRequest(http.MethodPost, "/api/handshake", bytes.NewReader(hsBody))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for unauth handshake, got %d", rec.Code)
		}

		rpcBody, _ := json.Marshal(connectproto.EncryptedHTTPEnvelope{
			SessionID:     "nonexistent-sess",
			TsMs:          nowMs,
			NonceB64:      connectproto.EncodeB64(make([]byte, 12)),
			CiphertextB64: connectproto.EncodeB64([]byte("garbage-ciphertext-bytes")),
		})
		req2 := httptest.NewRequest(http.MethodPost, "/api/rpc", bytes.NewReader(rpcBody))
		req2.Header.Set("Authorization", "Bearer bogus-token")
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for unauth rpc, got %d", rec2.Code)
		}
	}

	// Replay guard must NOT have consumed any of the unauthenticated nonces!
	if err := mgr.replay.CheckAt(nowMs, nowMs, "hs:unauth-hs-0001"); err != nil {
		t.Fatalf("unauthenticated handshake polluted ReplayGuard: %v", err)
	}
}

func TestWave3WSReconnectReplayOverflowSendsResyncRequired(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(Options{Store: st})
	defer mgr.Close()
	mgr.mu.Lock()
	mgr.running = true
	mgr.mu.Unlock()

	c2sKey := bytes.Repeat([]byte{0x11}, 32)
	s2cKey := bytes.Repeat([]byte{0x22}, 32)
	rxAEAD, _ := connectproto.NewAESGCMAEAD(c2sKey)
	txAEAD, _ := connectproto.NewAESGCMAEAD(s2cKey)
	sess := &mobileSession{
		sessionID:    "sess-ws-overflow",
		token:        "tok-ws-overflow",
		deviceID:     "mob-1",
		devicePubKey: "pub-1",
		role:         PeerRoleMobile,
		c2sKey:       c2sKey,
		s2cKey:       s2cKey,
		rxAEAD:       rxAEAD,
		txAEAD:       txAEAD,
		expiresAt:    time.Now().Add(time.Hour),
	}
	mgr.mu.Lock()
	mgr.sessions[sess.sessionID] = sess
	mgr.mu.Unlock()

	// Publish 160 events (> sendCh cap of 128, but < evRing cap of 500 -> missedEventsSince returns gap=false, len=159).
	for i := 1; i <= 160; i++ {
		mgr.publishEvent("task:updated", map[string]any{"n": i})
	}

	ts := httptest.NewServer(mgr.bridgeHandler())
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?sid=" + url.QueryEscape(sess.sessionID) + "&token=" + url.QueryEscape(sess.token) + "&lastSeq=1"
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer wsConn.CloseNow()

	rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, rawFrame, err := wsConn.Read(rCtx)
	if err != nil {
		t.Fatalf("wsConn.Read: %v", err)
	}
	var frame connectproto.EncryptedWSFrame
	if err := json.Unmarshal(rawFrame, &frame); err != nil {
		t.Fatalf("unmarshal frame: %v", err)
	}
	ct, err := connectproto.DecodeB64(frame.CiphertextB64)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := connectproto.DecryptWithAEAD(txAEAD, connectproto.CounterNonce(connectproto.DirServerToClient, frame.Seq), ct, []byte(sess.sessionID))
	if err != nil {
		t.Fatalf("decrypt frame: %v", err)
	}
	var ev connectproto.MobileWSEvent
	if err := json.Unmarshal(pt, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Type != "resync_required" {
		t.Fatalf("expected resync_required on replay overflow (>128 events), got event type=%q", ev.Type)
	}
}

func TestWave3PeerClientDeadLANBackoffImmediateRelayFailover(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	peerPub, peerPriv, _ := connectproto.GenerateEd25519Keypair()
	peerPubB64 := connectproto.EncodeB64(peerPub)

	cfg, _ := st.LoadSettings(ctx)
	cc := cfg.EffectiveConnectConfig()
	cc.Enabled = true
	cc.AllowLAN = false
	cc.AllowRelay = false
	cfg.Connect = &cc
	_ = st.SaveSettings(ctx, cfg)

	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			return map[string]any{"pong": true}, nil
		},
	})
	defer mgr.Close()
	mgr.applyFromSettings(ctx)

	now := time.Now().UTC()
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "peer-dev-1",
		DevicePubKey: peerPubB64,
		Name:         "Peer Desktop",
		Role:         PeerRoleDesktopPeer,
		PairedAt:     now,
	}); err != nil {
		t.Fatal(err)
	}

	hostID, hostPub, _ := mgr.HostIdentity()
	lanSrv := httptest.NewServer(mgr.bridgeHandler())
	relaySrv := httptest.NewServer(mgr.bridgeHandler())
	defer relaySrv.Close()

	pc := NewPeerClient(peerPub, peerPriv, nil)
	defer pc.Close()

	// Route 1 is LAN (127.0.0.1), Route 2 mimics Relay URL (/h/<hostId> prefix stripped by relay proxy).
	relayProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r2.URL.Path, "/h/"+hostID)
		mgr.bridgeHandler().ServeHTTP(w, r2)
	}))
	defer relayProxy.Close()

	relayRoute := relayProxy.URL + "/h/" + hostID
	target := PeerTarget{
		HostID:     hostID,
		HostPubKey: connectproto.EncodeB64(hostPub),
		Routes:     []string{lanSrv.URL, relayRoute},
	}

	// First RPC succeeds over LAN and caches the LAN session.
	resp1, status1, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "req-1")
	if err != nil || status1 != http.StatusOK || !resp1.OK {
		t.Fatalf("first RPC over LAN failed: status=%d resp=%+v err=%v", status1, resp1, err)
	}

	// Kill the LAN server! Next CallRPC must mark lanSrv.URL in routeBackoff and fail over immediately to Relay.
	lanSrv.Close()

	resp2, status2, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "req-2")
	if err != nil || status2 != http.StatusOK || !resp2.OK {
		t.Fatalf("failover RPC to Relay failed: status=%d resp=%+v err=%v", status2, resp2, err)
	}

	pc.mu.Lock()
	bo, hasBackoff := pc.routeBackoff[lanSrv.URL]
	pc.mu.Unlock()
	if !hasBackoff || !bo.until.After(time.Now()) {
		t.Fatalf("expected dead LAN route %q to be placed in routeBackoff after sendEncryptedRPC transport error, got %+v", lanSrv.URL, bo)
	}
}
