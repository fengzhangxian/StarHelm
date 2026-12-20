package connect

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func wave29Handshake(
	t *testing.T,
	ctx context.Context,
	baseURL string,
	hostID string,
	hostPub ed25519.PublicKey,
	devPub ed25519.PublicKey,
	devPriv ed25519.PrivateKey,
	bindReqNonce bool,
) (connectproto.HandshakeResponse, []byte, []byte) {
	t.Helper()
	devPubB64 := connectproto.EncodeB64(devPub)
	cXPriv, err := connectproto.GenerateX25519Keypair()
	if err != nil {
		t.Fatalf("GenerateX25519Keypair: %v", err)
	}
	cXPubBytes := cXPriv.PublicKey().Bytes()
	cXPubB64 := connectproto.EncodeB64(cXPubBytes)
	tsMs := time.Now().UnixMilli()
	nonce, err := connectproto.RandomToken(12)
	if err != nil {
		t.Fatalf("RandomToken: %v", err)
	}
	sigMsg := []byte(fmt.Sprintf("starhelm-hs-req-v1|%s|%s|%s|%d|%s", hostID, devPubB64, cXPubB64, tsMs, nonce))
	sig := ed25519.Sign(devPriv, sigMsg)
	reqBody, err := json.Marshal(connectproto.HandshakeRequest{
		HostID:        hostID,
		DevicePubKey:  devPubB64,
		ClientXPubB64: cXPubB64,
		TsMs:          tsMs,
		Nonce:         nonce,
		SignatureB64:  connectproto.EncodeB64(sig),
		BindReqNonce:  bindReqNonce,
	})
	if err != nil {
		t.Fatalf("marshal handshake req: %v", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/handshake", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("handshake POST: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("handshake status=%d body=%s", resp.StatusCode, string(raw))
	}
	var hsResp connectproto.HandshakeResponse
	if err := json.Unmarshal(raw, &hsResp); err != nil {
		t.Fatalf("unmarshal handshake resp: %v", err)
	}
	hXBytes, err := connectproto.DecodeB64(hsResp.HostXPubB64)
	if err != nil {
		t.Fatalf("decode hostXPub: %v", err)
	}
	hSigBytes, err := connectproto.DecodeB64(hsResp.HostSigB64)
	if err != nil {
		t.Fatalf("decode hostSig: %v", err)
	}
	th := connectproto.HandshakeTranscriptHashWithFlags(hostID, hostPub, devPub, cXPubBytes, hXBytes, tsMs, nonce, hsResp.BindReqNonce)
	if !ed25519.Verify(hostPub, th, hSigBytes) {
		t.Fatalf("host handshake signature verification failed")
	}
	hXPub, err := cXPriv.Curve().NewPublicKey(hXBytes)
	if err != nil {
		t.Fatalf("NewPublicKey: %v", err)
	}
	shared, err := cXPriv.ECDH(hXPub)
	if err != nil {
		t.Fatalf("ECDH: %v", err)
	}
	c2sKey, s2cKey, err := connectproto.DeriveSessionKeys(shared, th)
	if err != nil {
		t.Fatalf("DeriveSessionKeys: %v", err)
	}
	return hsResp, c2sKey, s2cKey
}

func wave29ReadDecryptedWSEvent(t *testing.T, ctx context.Context, conn *websocket.Conn, sessionID string, s2cKey []byte) connectproto.MobileWSEvent {
	t.Helper()
	_, rawFrame, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("ws Read: %v", err)
	}
	var frame connectproto.EncryptedWSFrame
	if err := json.Unmarshal(rawFrame, &frame); err != nil {
		t.Fatalf("unmarshal ws frame: %v", err)
	}
	ct, err := connectproto.DecodeB64(frame.CiphertextB64)
	if err != nil {
		t.Fatalf("decode ws frame ciphertext: %v", err)
	}
	nonce := connectproto.CounterNonce(connectproto.DirServerToClient, frame.Seq)
	pt, err := connectproto.DecryptAESGCM(s2cKey, nonce, ct, []byte(sessionID))
	if err != nil {
		t.Fatalf("decrypt ws frame seq=%d: %v", frame.Seq, err)
	}
	var ev connectproto.MobileWSEvent
	if err := json.Unmarshal(pt, &ev); err != nil {
		t.Fatalf("unmarshal MobileWSEvent: %v", err)
	}
	return ev
}

func TestWave29_HandshakeTranscriptHashWithFlags_CompatAndMitMStrip(t *testing.T) {
	hostPub, _, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair host: %v", err)
	}
	devPub, _, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair dev: %v", err)
	}
	cXPriv, err := connectproto.GenerateX25519Keypair()
	if err != nil {
		t.Fatalf("GenerateX25519Keypair client: %v", err)
	}
	hXPriv, err := connectproto.GenerateX25519Keypair()
	if err != nil {
		t.Fatalf("GenerateX25519Keypair host: %v", err)
	}
	hostID := connectproto.DeriveHostID(hostPub)
	tsMs := int64(1760000000000)
	nonce := "wave29-nonce-0001"

	legacy := connectproto.HandshakeTranscriptHash(hostID, hostPub, devPub, cXPriv.PublicKey().Bytes(), hXPriv.PublicKey().Bytes(), tsMs, nonce)
	withFalse := connectproto.HandshakeTranscriptHashWithFlags(hostID, hostPub, devPub, cXPriv.PublicKey().Bytes(), hXPriv.PublicKey().Bytes(), tsMs, nonce, false)
	withTrue := connectproto.HandshakeTranscriptHashWithFlags(hostID, hostPub, devPub, cXPriv.PublicKey().Bytes(), hXPriv.PublicKey().Bytes(), tsMs, nonce, true)

	if !bytes.Equal(legacy, withFalse) {
		t.Fatalf("HandshakeTranscriptHashWithFlags(..., false) must equal HandshakeTranscriptHash byte-for-byte")
	}
	if bytes.Equal(withFalse, withTrue) {
		t.Fatalf("HandshakeTranscriptHashWithFlags(..., true) must differ from false")
	}

	shared, err := cXPriv.ECDH(hXPriv.PublicKey())
	if err != nil {
		t.Fatalf("ECDH: %v", err)
	}
	c2sFalse, s2cFalse, err := connectproto.DeriveSessionKeys(shared, withFalse)
	if err != nil {
		t.Fatalf("DeriveSessionKeys(false): %v", err)
	}
	c2sTrue, s2cTrue, err := connectproto.DeriveSessionKeys(shared, withTrue)
	if err != nil {
		t.Fatalf("DeriveSessionKeys(true): %v", err)
	}
	if bytes.Equal(c2sFalse, c2sTrue) || bytes.Equal(s2cFalse, s2cTrue) {
		t.Fatalf("expected derived session keys to differ when bindReqNonce flag differs")
	}

	// End-to-end: MitM strips "bindReqNonce": true from HandshakeResponse -> PeerClient MUST reject with ErrInvalidSignature!
	ctx := context.Background()
	st, mgr, cancel := mustOpenConnectManager(t, "Desktop-Wave29-MitMStrip", "", func(_ context.Context, action string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "action": action}, nil
	}, nil)
	defer cancel()

	peerPub, peerPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair peer: %v", err)
	}
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_w29_strip",
		DevicePubKey: connectproto.EncodeB64(peerPub),
		Fingerprint:  connectproto.PubKeyFingerprint(peerPub),
		Name:         "Peer-W29-Strip",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_w29",
		HostID:       connectproto.DeriveHostID(peerPub),
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedPeer: %v", err)
	}

	realHostID := mgr.SelfHostID(ctx)
	mgr.mu.RLock()
	realHostPub := append(ed25519.PublicKey(nil), mgr.hostPub...)
	mgr.mu.RUnlock()
	realBaseURL := mgr.LocalBridgeURL()

	// Legacy BindReqNonce=false client still verifies against HandshakeTranscriptHash(...).
	legacyHS, _, _ := wave29Handshake(t, ctx, realBaseURL, realHostID, realHostPub, peerPub, peerPriv, false)
	if legacyHS.BindReqNonce {
		t.Fatalf("expected legacy handshake BindReqNonce=false, got true")
	}

	// MitM proxy passes HandshakeRequest untouched (BindReqNonce: true),
	// then strips BindReqNonce from HandshakeResponse.
	mitmStripResp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		upReq, err := http.NewRequestWithContext(r.Context(), r.Method, realBaseURL+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upReq.Header = r.Header.Clone()
		upResp, err := http.DefaultClient.Do(upReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		respBody, _ := io.ReadAll(upResp.Body)
		upResp.Body.Close()

		if r.URL.Path == "/api/handshake" && upResp.StatusCode == http.StatusOK {
			var hs connectproto.HandshakeResponse
			if err := json.Unmarshal(respBody, &hs); err == nil {
				hs.BindReqNonce = false
				respBody, _ = json.Marshal(hs)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(upResp.StatusCode)
		_, _ = w.Write(respBody)
	}))
	defer mitmStripResp.Close()

	pc := NewPeerClient(peerPub, peerPriv, nil)
	target := PeerTarget{
		HostID:     realHostID,
		HostPubKey: connectproto.EncodeB64(realHostPub),
		Routes:     []string{mitmStripResp.URL},
	}
	_, _, err = pc.CallRPC(ctx, target, "peer.listMobilePush", map[string]any{"spaceId": "space_w29"}, "")
	if !errors.Is(err, connectproto.ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature when MitM strips bindReqNonce from HandshakeResponse, got: %v", err)
	}
}

func TestWave29_PeerClient_BindReqNonceAntiDowngradePinning(t *testing.T) {
	ctx := context.Background()
	st, mgr, cancel := mustOpenConnectManager(t, "Desktop-Wave29-Pin", "", func(_ context.Context, action string, _ json.RawMessage) (any, error) {
		return map[string]any{"echoAction": action}, nil
	}, nil)
	defer cancel()

	peerPub, peerPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair peer: %v", err)
	}
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_w29_pin",
		DevicePubKey: connectproto.EncodeB64(peerPub),
		Fingerprint:  connectproto.PubKeyFingerprint(peerPub),
		Name:         "Peer-W29-Pin",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_w29_pin",
		HostID:       connectproto.DeriveHostID(peerPub),
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedPeer: %v", err)
	}

	hostID := mgr.SelfHostID(ctx)
	mgr.mu.RLock()
	hostPub := append(ed25519.PublicKey(nil), mgr.hostPub...)
	mgr.mu.RUnlock()
	realBaseURL := mgr.LocalBridgeURL()

	// Proxy allows handshake #1 cleanly (BindReqNonce: true), then on handshake #2 strips
	// BindReqNonce from HandshakeRequest so the server legitimately signs BindReqNonce: false.
	var stripReqBind atomic.Bool
	mitmDowngrade := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/handshake" && stripReqBind.Load() {
			var req connectproto.HandshakeRequest
			if err := json.Unmarshal(body, &req); err == nil {
				req.BindReqNonce = false
				body, _ = json.Marshal(req)
			}
		}
		upReq, err := http.NewRequestWithContext(r.Context(), r.Method, realBaseURL+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upReq.Header = r.Header.Clone()
		upResp, err := http.DefaultClient.Do(upReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		respBody, _ := io.ReadAll(upResp.Body)
		upResp.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(upResp.StatusCode)
		_, _ = w.Write(respBody)
	}))
	defer mitmDowngrade.Close()

	pc := NewPeerClient(peerPub, peerPriv, nil)
	target := PeerTarget{
		HostID:     hostID,
		HostPubKey: connectproto.EncodeB64(hostPub),
		Routes:     []string{mitmDowngrade.URL},
	}

	// Handshake #1 succeeds and pins BindReqNonce=true for hostID.
	resp1, status1, err := pc.CallRPC(ctx, target, "peer.listMobilePush", map[string]any{"spaceId": "space_w29_pin"}, "")
	if err != nil || status1 != http.StatusOK || !resp1.OK {
		t.Fatalf("initial RPC expected success, got status=%d resp=%+v err=%v", status1, resp1, err)
	}
	pc.mu.Lock()
	pinned := pc.pinnedBindReqNonce[strings.ToLower(strings.TrimSpace(hostID))]
	pc.mu.Unlock()
	if !pinned {
		t.Fatalf("expected pinnedBindReqNonce[%s]=true after BindReqNonce=true handshake", hostID)
	}

	// Force re-handshake under MitM request-downgrade -> MUST be rejected!
	pc.InvalidateSession(hostID)
	stripReqBind.Store(true)
	_, _, err = pc.CallRPC(ctx, target, "peer.listMobilePush", map[string]any{"spaceId": "space_w29_pin"}, "")
	if !errors.Is(err, ErrBindReqNonceDowngrade) {
		t.Fatalf("expected ErrBindReqNonceDowngrade on downgraded handshake, got: %v", err)
	}
}

func TestWave29_HandleBridgeWS_ReplayToLiveHandoffWindow(t *testing.T) {
	ctx := context.Background()
	st, mgr, cancel := mustOpenConnectManager(t, "Desktop-Wave29-WS", "", nil, nil)
	defer cancel()

	devPub, devPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_w29_ws",
		DevicePubKey: connectproto.EncodeB64(devPub),
		Fingerprint:  connectproto.PubKeyFingerprint(devPub),
		Name:         "Wave29 Phone",
		Platform:     "ios",
		Role:         PeerRoleMobile,
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedMobileDevice: %v", err)
	}

	hostID := mgr.SelfHostID(ctx)
	mgr.mu.RLock()
	hostPub := append(ed25519.PublicKey(nil), mgr.hostPub...)
	mgr.mu.RUnlock()
	baseURL := mgr.LocalBridgeURL()
	wsBase := strings.Replace(baseURL, "http://", "ws://", 1)

	// Publish initial events 1..5.
	for i := 1; i <= 5; i++ {
		mgr.publishEvent("task:changed", map[string]any{"n": i})
	}

	// Subcase 1: Event publishes during the replay-to-live handoff window (after missedEventsSince,
	// before sess.wsSendCh attachment) with non-empty replay (lastSeq=2 -> replays 3, 4, 5).
	var hookFired atomic.Int32
	mgr.mu.Lock()
	mgr.wsReplayHandoffHook = func() {
		if hookFired.Add(1) == 1 {
			mgr.publishEvent("task:changed", map[string]any{"handoff_window": 1})
		}
	}
	mgr.mu.Unlock()

	hs1, _, s2c1 := wave29Handshake(t, ctx, baseURL, hostID, hostPub, devPub, devPriv, true)
	dialCtx1, dialCancel1 := context.WithTimeout(ctx, 5*time.Second)
	wsURL1 := fmt.Sprintf("%s/ws?sid=%s&token=%s&lastSeq=2", wsBase, url.QueryEscape(hs1.SessionID), url.QueryEscape(hs1.Token))
	wsConn1, _, err := websocket.Dial(dialCtx1, wsURL1, nil)
	dialCancel1()
	if err != nil {
		t.Fatalf("ws dial #1: %v", err)
	}

	var gotSeqs []uint64
	gotResync := false
	for i := 0; i < 4; i++ {
		rCtx, rCancel := context.WithTimeout(ctx, 3*time.Second)
		ev := wave29ReadDecryptedWSEvent(t, rCtx, wsConn1, hs1.SessionID, s2c1)
		rCancel()
		if ev.Type == "resync_required" {
			gotResync = true
			break
		}
		if ev.Type == "event" {
			gotSeqs = append(gotSeqs, ev.Seq)
		}
	}
	_ = wsConn1.Close(websocket.StatusNormalClosure, "done")

	if hookFired.Load() != 1 {
		t.Fatalf("expected handoff hook to fire once, fired=%d", hookFired.Load())
	}
	if len(gotSeqs) != 3 || gotSeqs[0] != 3 || gotSeqs[1] != 4 || gotSeqs[2] != 5 {
		t.Fatalf("expected replayed seqs [3 4 5] before resync_required, got %v", gotSeqs)
	}
	if !gotResync {
		t.Fatalf("expected resync_required after handoff-window event publish, got none")
	}

	// Subcase 2: Up-to-date client (lastSeq == current evSeq -> missed is empty),
	// and an event publishes in the handoff window -> MUST still emit resync_required!
	mgr.evMu.Lock()
	curSeq := mgr.evSeq
	mgr.evMu.Unlock()

	var hookFired2 atomic.Int32
	mgr.mu.Lock()
	mgr.wsReplayHandoffHook = func() {
		if hookFired2.Add(1) == 1 {
			mgr.publishEvent("task:changed", map[string]any{"handoff_window_empty_replay": 1})
		}
	}
	mgr.mu.Unlock()

	hs2, _, s2c2 := wave29Handshake(t, ctx, baseURL, hostID, hostPub, devPub, devPriv, true)
	dialCtx2, dialCancel2 := context.WithTimeout(ctx, 5*time.Second)
	wsURL2 := fmt.Sprintf("%s/ws?sid=%s&token=%s&lastSeq=%d", wsBase, url.QueryEscape(hs2.SessionID), url.QueryEscape(hs2.Token), curSeq)
	wsConn2, _, err := websocket.Dial(dialCtx2, wsURL2, nil)
	dialCancel2()
	if err != nil {
		t.Fatalf("ws dial #2: %v", err)
	}
	rCtx2, rCancel2 := context.WithTimeout(ctx, 3*time.Second)
	ev2 := wave29ReadDecryptedWSEvent(t, rCtx2, wsConn2, hs2.SessionID, s2c2)
	rCancel2()
	_ = wsConn2.Close(websocket.StatusNormalClosure, "done")

	if ev2.Type != "resync_required" {
		t.Fatalf("expected resync_required when event publishes during empty-replay handoff window, got %+v", ev2)
	}

	// Subcase 3: Clean handoff (no event fires during handoff window) -> NO spurious resync_required.
	mgr.mu.Lock()
	mgr.wsReplayHandoffHook = nil
	mgr.mu.Unlock()

	mgr.evMu.Lock()
	cleanStart := mgr.evSeq
	mgr.evMu.Unlock()
	mgr.publishEvent("task:changed", map[string]any{"clean_replay": 1})
	mgr.publishEvent("task:changed", map[string]any{"clean_replay": 2})

	hs3, _, s2c3 := wave29Handshake(t, ctx, baseURL, hostID, hostPub, devPub, devPriv, true)
	dialCtx3, dialCancel3 := context.WithTimeout(ctx, 5*time.Second)
	wsURL3 := fmt.Sprintf("%s/ws?sid=%s&token=%s&lastSeq=%d", wsBase, url.QueryEscape(hs3.SessionID), url.QueryEscape(hs3.Token), cleanStart)
	wsConn3, _, err := websocket.Dial(dialCtx3, wsURL3, nil)
	dialCancel3()
	if err != nil {
		t.Fatalf("ws dial #3: %v", err)
	}
	for want := cleanStart + 1; want <= cleanStart+2; want++ {
		rCtx3, rCancel3 := context.WithTimeout(ctx, 3*time.Second)
		ev3 := wave29ReadDecryptedWSEvent(t, rCtx3, wsConn3, hs3.SessionID, s2c3)
		rCancel3()
		if ev3.Type != "event" || ev3.Seq != want {
			t.Fatalf("expected clean replay event seq=%d, got %+v", want, ev3)
		}
	}
	// Now emit a live event after WS is attached and confirm it arrives cleanly without resync_required.
	mgr.publishEvent("task:changed", map[string]any{"clean_live": 1})
	rCtxLive, rCancelLive := context.WithTimeout(ctx, 3*time.Second)
	evLive := wave29ReadDecryptedWSEvent(t, rCtxLive, wsConn3, hs3.SessionID, s2c3)
	rCancelLive()
	_ = wsConn3.Close(websocket.StatusNormalClosure, "done")
	if evLive.Type != "event" || evLive.Seq != cleanStart+3 {
		t.Fatalf("expected clean live event seq=%d, got %+v", cleanStart+3, evLive)
	}
}
