package connect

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

func wave26Handshake(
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

func wave26ReadDecryptedWSEvent(t *testing.T, ctx context.Context, conn *websocket.Conn, sessionID string, s2cKey []byte) connectproto.MobileWSEvent {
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

func TestWave26_HandleBridgeWS_ReplayOrderingAndNoDeadlockUnderBurst(t *testing.T) {
	ctx := context.Background()
	st, mgr, cancel := mustOpenConnectManager(t, "Desktop-WS-Wave26", "", nil, nil)
	defer cancel()

	devPub, devPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	devPubB64 := connectproto.EncodeB64(devPub)
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_ws_1",
		DevicePubKey: devPubB64,
		Fingerprint:  connectproto.PubKeyFingerprint(devPub),
		Name:         "Wave26 Phone",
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

	// Part 1: Replay ordering when lastSeq=5 and 20 events exist, under concurrent live publishEvent burst.
	for i := 1; i <= 20; i++ {
		mgr.publishEvent("task:changed", map[string]any{"n": i})
	}

	hs1, _, s2c1 := wave26Handshake(t, ctx, baseURL, hostID, hostPub, devPub, devPriv, true)

	stopBurst := make(chan struct{})
	var burstWG sync.WaitGroup
	burstWG.Add(1)
	go func() {
		defer burstWG.Done()
		for i := 0; i < 300; i++ {
			select {
			case <-stopBurst:
				return
			default:
				mgr.publishEvent("task:changed", map[string]any{"burst": i})
			}
		}
	}()

	dialCtx, dialCancel := context.WithTimeout(ctx, 5*time.Second)
	defer dialCancel()
	wsBase := strings.Replace(baseURL, "http://", "ws://", 1)
	wsURL1 := fmt.Sprintf("%s/ws?sid=%s&token=%s&lastSeq=5", wsBase, url.QueryEscape(hs1.SessionID), url.QueryEscape(hs1.Token))
	wsConn1, _, err := websocket.Dial(dialCtx, wsURL1, nil)
	if err != nil {
		close(stopBurst)
		burstWG.Wait()
		t.Fatalf("ws dial #1 failed (possible deadlock): %v", err)
	}

	// Read the first 15 frames (or resync_required if burst pushed >128 events before missedEventsSince ran).
	var prevSeq uint64
	gotResync := false
	for i := 0; i < 15; i++ {
		readCtx, readCancel := context.WithTimeout(ctx, 3*time.Second)
		ev := wave26ReadDecryptedWSEvent(t, readCtx, wsConn1, hs1.SessionID, s2c1)
		readCancel()
		if ev.Type == "resync_required" {
			gotResync = true
			break
		}
		if ev.Type != "event" {
			continue
		}
		if i == 0 && ev.Seq != 6 {
			t.Fatalf("expected first replayed event seq=6, got seq=%d", ev.Seq)
		}
		if prevSeq > 0 && ev.Seq <= prevSeq {
			t.Fatalf("out-of-order replay/live event detected: prevSeq=%d currSeq=%d", prevSeq, ev.Seq)
		}
		prevSeq = ev.Seq
	}
	close(stopBurst)
	burstWG.Wait()
	_ = wsConn1.Close(websocket.StatusNormalClosure, "done")

	// Also verify deterministic strict replay-before-live ordering (without burst overflowing cap(sendCh)=128).
	mgr.evMu.Lock()
	startSeq := mgr.evSeq
	mgr.evMu.Unlock()
	for i := 1; i <= 10; i++ {
		mgr.publishEvent("task:changed", map[string]any{"order": i})
	}
	hsOrder, _, s2cOrder := wave26Handshake(t, ctx, baseURL, hostID, hostPub, devPub, devPriv, true)
	wsURLOrder := fmt.Sprintf("%s/ws?sid=%s&token=%s&lastSeq=%d", wsBase, url.QueryEscape(hsOrder.SessionID), url.QueryEscape(hsOrder.Token), startSeq)
	orderDialCtx, orderDialCancel := context.WithTimeout(ctx, 5*time.Second)
	wsConnOrder, _, err := websocket.Dial(orderDialCtx, wsURLOrder, nil)
	orderDialCancel()
	if err != nil {
		t.Fatalf("ws dial ordering check failed: %v", err)
	}
	// Immediately emit 5 live events right after connect.
	for i := 1; i <= 5; i++ {
		mgr.publishEvent("task:changed", map[string]any{"live": i})
	}
	var seqs []uint64
	for len(seqs) < 10 {
		rCtx, rCancel := context.WithTimeout(ctx, 3*time.Second)
		ev := wave26ReadDecryptedWSEvent(t, rCtx, wsConnOrder, hsOrder.SessionID, s2cOrder)
		rCancel()
		if ev.Type != "event" {
			t.Fatalf("unexpected non-event frame during clean replay: %+v", ev)
		}
		seqs = append(seqs, ev.Seq)
	}
	for i := 0; i < 10; i++ {
		want := startSeq + uint64(i+1)
		if seqs[i] != want {
			t.Fatalf("replay frame %d out of order: got seq=%d want=%d (all=%v)", i, seqs[i], want, seqs)
		}
	}
	_ = wsConnOrder.Close(websocket.StatusNormalClosure, "done")

	// Part 2: Gap / >cap(sendCh) resync_required under heavy concurrent event burst MUST NOT deadlock!
	for i := 0; i < 200; i++ {
		mgr.publishEvent("task:changed", map[string]any{"overflow": i})
	}
	hs2, _, s2c2 := wave26Handshake(t, ctx, baseURL, hostID, hostPub, devPub, devPriv, true)

	stopBurst2 := make(chan struct{})
	var burstWG2 sync.WaitGroup
	for g := 0; g < 4; g++ {
		burstWG2.Add(1)
		go func(gid int) {
			defer burstWG2.Done()
			for i := 0; i < 200; i++ {
				select {
				case <-stopBurst2:
					return
				default:
					mgr.publishEvent("task:changed", map[string]any{"g": gid, "i": i})
				}
			}
		}(g)
	}

	dialCtx2, dialCancel2 := context.WithTimeout(ctx, 5*time.Second)
	wsURL2 := fmt.Sprintf("%s/ws?sid=%s&token=%s&lastSeq=1", wsBase, url.QueryEscape(hs2.SessionID), url.QueryEscape(hs2.Token))
	wsConn2, _, err := websocket.Dial(dialCtx2, wsURL2, nil)
	dialCancel2()
	if err != nil {
		close(stopBurst2)
		burstWG2.Wait()
		t.Fatalf("ws dial #2 (resync burst) failed: %v", err)
	}
	readCtx2, readCancel2 := context.WithTimeout(ctx, 3*time.Second)
	firstEv := wave26ReadDecryptedWSEvent(t, readCtx2, wsConn2, hs2.SessionID, s2c2)
	readCancel2()
	close(stopBurst2)
	burstWG2.Wait()
	_ = wsConn2.Close(websocket.StatusNormalClosure, "done")

	if firstEv.Type != "resync_required" {
		t.Fatalf("expected first frame on overflow reconnect to be resync_required, got %+v (gotResync1=%v)", firstEv, gotResync)
	}
}

func TestWave26_BindReqNonce_RejectsResponseReplayAndKeepsLegacyCompat(t *testing.T) {
	ctx := context.Background()
	st, mgr, cancel := mustOpenConnectManager(t, "Desktop-AAD-Wave26", "", func(_ context.Context, action string, _ json.RawMessage) (any, error) {
		return map[string]any{"echoAction": action}, nil
	}, nil)
	defer cancel()

	peerPub, peerPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	peerPubB64 := connectproto.EncodeB64(peerPub)
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_aad_1",
		DevicePubKey: peerPubB64,
		Fingerprint:  connectproto.PubKeyFingerprint(peerPub),
		Name:         "Peer-AAD",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_aad",
		HostID:       connectproto.DeriveHostID(peerPub),
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedPeer: %v", err)
	}

	hostID := mgr.SelfHostID(ctx)
	mgr.mu.RLock()
	hostPub := append(ed25519.PublicKey(nil), mgr.hostPub...)
	mgr.mu.RUnlock()
	hostPubB64 := connectproto.EncodeB64(hostPub)
	realBaseURL := mgr.LocalBridgeURL()

	// 1. MITM proxy replays encrypted response #1 as the response to request #2 -> PeerClient MUST reject!
	var rpcCallCount atomic.Int32
	var cachedResp1 []byte
	var proxyMu sync.Mutex
	var tamperSessionID atomic.Bool

	mitm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/rpc" {
			n := rpcCallCount.Add(1)
			if n == 2 {
				proxyMu.Lock()
				replay := append([]byte(nil), cachedResp1...)
				proxyMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(replay)
				return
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
		if r.URL.Path == "/api/rpc" && rpcCallCount.Load() == 1 && upResp.StatusCode == http.StatusOK {
			proxyMu.Lock()
			cachedResp1 = append([]byte(nil), respBody...)
			proxyMu.Unlock()
		}
		if r.URL.Path == "/api/rpc" && tamperSessionID.Load() && upResp.StatusCode == http.StatusOK {
			var env connectproto.EncryptedHTTPEnvelope
			if json.Unmarshal(respBody, &env) == nil {
				env.SessionID = "forged-session-id"
				respBody, _ = json.Marshal(env)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(upResp.StatusCode)
		_, _ = w.Write(respBody)
	}))
	defer mitm.Close()

	pc := NewPeerClient(peerPub, peerPriv, nil)
	target := PeerTarget{
		HostID:     hostID,
		HostPubKey: hostPubB64,
		Routes:     []string{mitm.URL},
	}

	// Request #1 succeeds with BindReqNonce: true negotiated.
	resp1, status1, err := pc.CallRPC(ctx, target, "peer.listMobilePush", map[string]any{"spaceId": "space_aad"}, "")
	if err != nil || status1 != http.StatusOK || !resp1.OK {
		t.Fatalf("RPC #1 expected success, got status=%d resp=%+v err=%v", status1, resp1, err)
	}
	pc.mu.Lock()
	cachedSess := pc.sessions[hostID]
	pc.mu.Unlock()
	if cachedSess == nil || !cachedSess.bindReqNonce {
		t.Fatalf("expected PeerClient session to negotiate bindReqNonce=true, got %+v", cachedSess)
	}

	// Request #2 receives replayed encrypted response #1 -> MUST fail AEAD decryption!
	_, _, err = pc.CallRPC(ctx, target, "peer.listMobilePush", map[string]any{"spaceId": "space_aad"}, "")
	if err == nil {
		t.Fatalf("expected replayed encrypted HTTP RPC response #1 to be rejected for request #2, but decryption succeeded!")
	}

	// Request #3 with tampered outEnv.SessionID -> MUST be rejected before decryption!
	tamperSessionID.Store(true)
	_, _, err = pc.CallRPC(ctx, target, "peer.listMobilePush", map[string]any{"spaceId": "space_aad"}, "")
	if err == nil || !strings.Contains(err.Error(), "session mismatch") {
		t.Fatalf("expected session mismatch error when outEnv.SessionID is tampered, got err=%v", err)
	}

	// 2. Legacy client compatibility: handshake with BindReqNonce: false -> server echoes false and uses legacy AAD.
	legacyHS, c2sLegacy, s2cLegacy := wave26Handshake(t, ctx, realBaseURL, hostID, hostPub, peerPub, peerPriv, false)
	if legacyHS.BindReqNonce {
		t.Fatalf("expected legacy handshake BindReqNonce=false, got true")
	}
	reqPlain, _ := json.Marshal(connectproto.MobileRPCRequest{
		Action:  "peer.listMobilePush",
		Payload: json.RawMessage(`{"spaceId":"space_aad"}`),
	})
	reqNonce, _ := connectproto.RandomNonce96()
	reqTs := time.Now().UnixMilli()
	reqAAD := []byte(fmt.Sprintf("%s|%d", legacyHS.SessionID, reqTs))
	reqCT, err := connectproto.EncryptAESGCM(c2sLegacy, reqNonce, reqPlain, reqAAD)
	if err != nil {
		t.Fatalf("EncryptAESGCM legacy req: %v", err)
	}
	envBody, _ := json.Marshal(connectproto.EncryptedHTTPEnvelope{
		SessionID:     legacyHS.SessionID,
		TsMs:          reqTs,
		NonceB64:      connectproto.EncodeB64(reqNonce),
		CiphertextB64: connectproto.EncodeB64(reqCT),
	})
	httpReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, realBaseURL+"/api/rpc", bytes.NewReader(envBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+legacyHS.Token)
	httpResp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("legacy RPC POST: %v", err)
	}
	rawResp, _ := io.ReadAll(httpResp.Body)
	httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		t.Fatalf("legacy RPC status=%d body=%s", httpResp.StatusCode, string(rawResp))
	}
	var outEnv connectproto.EncryptedHTTPEnvelope
	if err := json.Unmarshal(rawResp, &outEnv); err != nil {
		t.Fatalf("unmarshal legacy outEnv: %v", err)
	}
	outNonce, _ := connectproto.DecodeB64(outEnv.NonceB64)
	outCT, _ := connectproto.DecodeB64(outEnv.CiphertextB64)
	legacyRespAAD := []byte(fmt.Sprintf("%s|%d", outEnv.SessionID, outEnv.TsMs))
	pt, err := connectproto.DecryptAESGCM(s2cLegacy, outNonce, outCT, legacyRespAAD)
	if err != nil {
		t.Fatalf("legacy response decryption with legacy AAD failed: %v", err)
	}
	var legacyRPCResp connectproto.MobileRPCResponse
	if err := json.Unmarshal(pt, &legacyRPCResp); err != nil || !legacyRPCResp.OK {
		t.Fatalf("unexpected legacy RPC response: %+v err=%v", legacyRPCResp, err)
	}
}

func TestWave26_UpsertSyncedMobilePush_PreventsUnauthorizedMinting(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mgr := NewManager(Options{Store: st})

	roguePub, _, _ := ed25519.GenerateKey(nil)
	roguePubB64 := connectproto.EncodeB64(roguePub)
	pairedPub, _, _ := ed25519.GenerateKey(nil)
	pairedPubB64 := connectproto.EncodeB64(pairedPub)
	syncMobPub, _, _ := ed25519.GenerateKey(nil)
	syncMobPubB64 := connectproto.EncodeB64(syncMobPub)
	deskPub, _, _ := ed25519.GenerateKey(nil)
	deskPubB64 := connectproto.EncodeB64(deskPub)

	// 1. Sync Space disabled: rogue pubkey MUST NOT be minted into paired_mobile_devices.
	if err := mgr.upsertSyncedMobilePush(ctx, PeerMobilePushRecord{
		DevicePubKey: roguePubB64,
		Name:         "Rogue Phone",
		Platform:     "android",
		SpaceID:      "space_sec",
		PushToken:    "rogue-token",
		PushChannel:  "fcm",
	}); err == nil {
		t.Fatalf("expected error when minting unknown mobile pubkey with Sync Space disabled")
	}
	if dev, _ := st.GetPairedMobileDeviceByPubKey(ctx, roguePubB64); dev != nil {
		t.Fatalf("unauthorized rogue mobile device was minted into DB: %+v", dev)
	}

	// 2. Locally paired mobile device (even with Sync Space disabled): updating push prefs MUST succeed
	//    while preserving original identity fields.
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:               "mob_local_1",
		DevicePubKey:     pairedPubB64,
		Fingerprint:      connectproto.PubKeyFingerprint(pairedPub),
		Name:             "My Local Phone",
		Platform:         "ios",
		Role:             PeerRoleMobile,
		NotifyCheckpoint: true,
		NotifyDone:       true,
		NotifyCodeReview: true,
		PairedAt:         time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed paired mobile: %v", err)
	}
	if err := mgr.upsertSyncedMobilePush(ctx, PeerMobilePushRecord{
		DevicePubKey:     pairedPubB64,
		Name:             "Spoofed Name",
		Platform:         "ios",
		PushToken:        "apns-token-updated",
		PushChannel:      "apns",
		NotifyCheckpoint: true,
		NotifyDone:       false,
		NotifyCodeReview: true,
		DNDStart:         "22:30",
		DNDEnd:           "07:00",
	}); err != nil {
		t.Fatalf("expected push update on locally paired mobile to succeed, got err=%v", err)
	}
	updated, err := st.GetPairedMobileDeviceByPubKey(ctx, pairedPubB64)
	if err != nil || updated == nil {
		t.Fatalf("GetPairedMobileDeviceByPubKey: %v", err)
	}
	if updated.PushToken != "apns-token-updated" || updated.PushChannel != "apns" || updated.NotifyDone || updated.DNDStart != "22:30" || updated.DNDEnd != "07:00" {
		t.Fatalf("push preferences were not updated properly: %+v", updated)
	}
	if updated.Name != "My Local Phone" || updated.ID != "mob_local_1" {
		t.Fatalf("locally paired device identity should be preserved, got %+v", updated)
	}

	// 3. Sync Space enabled: rogue pubkey not in group.Members MUST still be rejected by both
	//    upsertSyncedMobilePush and handlePeerSyncMobilePush!
	coord := &stubSyncCoord{
		enabled:      true,
		selfHostID:   "host_local",
		selfHostName: "Local-Desktop",
		spaceID:      "space_sec",
		status: &domain.SyncStatus{
			Enabled: true,
			SpaceID: "space_sec",
			Members: []domain.SyncGroupMember{
				{HostID: "host_peer", HostName: "Peer-Desktop", Role: domain.SyncRoleDesktopAdmin, PubKey: deskPubB64},
				{HostID: "mob_group_1", HostName: "Group Phone", Role: domain.SyncRoleMobileClient, PubKey: syncMobPubB64},
			},
		},
	}
	mgr.SetSyncCoordinator(coord)

	rogueRaw, _ := json.Marshal(PeerMobilePushRecord{
		DevicePubKey: roguePubB64,
		SpaceID:      "space_sec",
		PushToken:    "rogue-token-2",
		PushChannel:  "fcm",
	})
	rpcResp := mgr.handlePeerSyncMobilePush(ctx, rogueRaw)
	if rpcResp.OK || rpcResp.Code != "forbidden_device" {
		t.Fatalf("expected handlePeerSyncMobilePush to reject unauthorized pubkey with forbidden_device, got %+v", rpcResp)
	}
	if dev, _ := st.GetPairedMobileDeviceByPubKey(ctx, roguePubB64); dev != nil {
		t.Fatalf("unauthorized rogue pubkey minted despite Sync Space enabled: %+v", dev)
	}

	// Desktop admin pubkey in group.Members MUST NOT be minted as mobile either.
	if err := mgr.upsertSyncedMobilePush(ctx, PeerMobilePushRecord{
		DevicePubKey: deskPubB64,
		SpaceID:      "space_sec",
		PushToken:    "bad-desk-token",
		PushChannel:  "fcm",
	}); err == nil {
		t.Fatalf("expected desktop_admin member pubkey to be rejected for mobile push minting")
	}

	// Active mobile_client in group.Members with WRONG SpaceID MUST be rejected.
	if err := mgr.upsertSyncedMobilePush(ctx, PeerMobilePushRecord{
		DevicePubKey: syncMobPubB64,
		SpaceID:      "space_other",
		PushToken:    "valid-token",
		PushChannel:  "fcm",
	}); err == nil {
		t.Fatalf("expected wrong SpaceID to be rejected")
	}

	// Active mobile_client in group.Members with MATCHING SpaceID MUST be accepted.
	if err := mgr.upsertSyncedMobilePush(ctx, PeerMobilePushRecord{
		DevicePubKey:     syncMobPubB64,
		SpaceID:          "space_sec",
		Platform:         "android",
		PushToken:        "fcm-group-mob-token",
		PushChannel:      "fcm",
		NotifyCheckpoint: true,
		NotifyDone:       true,
		NotifyCodeReview: false,
	}); err != nil {
		t.Fatalf("expected verified sync-space mobile_client to succeed, got err=%v", err)
	}
	groupMob, err := st.GetPairedMobileDeviceByPubKey(ctx, syncMobPubB64)
	if err != nil || groupMob == nil || groupMob.PushToken != "fcm-group-mob-token" || groupMob.SpaceID != "space_sec" {
		t.Fatalf("unexpected verified group mobile record: %+v err=%v", groupMob, err)
	}
}

func TestWave26_RewritePayloadChatSessionIDBySyncKey_IDAndCollisionGuard(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	if err := st.SaveChatSession(ctx, domain.ChatSession{
		ID:        "local_chat_A",
		SyncKey:   "chat:sync-alpha",
		Title:     "Alpha Chat",
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveChatSession A: %v", err)
	}
	if err := st.SaveChatSession(ctx, domain.ChatSession{
		ID:        "local_chat_B",
		SyncKey:   "chat:sync-beta",
		Title:     "Beta Chat",
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveChatSession B: %v", err)
	}

	var capturedID string
	var capturedSessionID string
	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(_ context.Context, _ string, raw json.RawMessage) (any, error) {
			var mp map[string]any
			_ = json.Unmarshal(raw, &mp)
			capturedID, _ = mp["id"].(string)
			capturedSessionID, _ = mp["sessionId"].(string)
			return map[string]any{"ok": true}, nil
		},
	})

	// 1. Rewrites "id" for getChatSession / updateChatSession / deleteChatSession payloads.
	out1 := mgr.rewritePayloadChatSessionIDBySyncKey(ctx, json.RawMessage(`{"id":"foreign_host_id_1","syncKey":"chat:sync-alpha"}`))
	var mp1 map[string]any
	if err := json.Unmarshal(out1, &mp1); err != nil {
		t.Fatalf("unmarshal out1: %v", err)
	}
	if mp1["id"] != "local_chat_A" {
		t.Fatalf("expected id rewritten to local_chat_A, got %+v", mp1)
	}
	if _, hasSessionID := mp1["sessionId"]; hasSessionID {
		t.Fatalf("did not expect extraneous sessionId key when only id was supplied: %+v", mp1)
	}

	// 2. Rewrites "sessionId" for sendChatMessage / stopChatTurn payloads.
	out2 := mgr.rewritePayloadChatSessionIDBySyncKey(ctx, json.RawMessage(`{"sessionId":"foreign_host_id_2","sessionSyncKey":"chat:sync-alpha"}`))
	var mp2 map[string]any
	if err := json.Unmarshal(out2, &mp2); err != nil {
		t.Fatalf("unmarshal out2: %v", err)
	}
	if mp2["sessionId"] != "local_chat_A" {
		t.Fatalf("expected sessionId rewritten to local_chat_A, got %+v", mp2)
	}

	// 3. Rewrites BOTH "id" and "sessionId" when both are present.
	out3 := mgr.rewritePayloadChatSessionIDBySyncKey(ctx, json.RawMessage(`{"id":"foreign_1","sessionId":"foreign_2","syncKey":"chat:sync-alpha"}`))
	var mp3 map[string]any
	_ = json.Unmarshal(out3, &mp3)
	if mp3["id"] != "local_chat_A" || mp3["sessionId"] != "local_chat_A" {
		t.Fatalf("expected both id and sessionId rewritten to local_chat_A, got %+v", mp3)
	}

	// 4. Collision guard on "id": unmatched syncKey + colliding local session ID -> MUST clear "id" to "".
	out4 := mgr.rewritePayloadChatSessionIDBySyncKey(ctx, json.RawMessage(`{"id":"local_chat_B","syncKey":"chat:nonexistent-foreign"}`))
	var mp4 map[string]any
	_ = json.Unmarshal(out4, &mp4)
	if mp4["id"] != "" {
		t.Fatalf("expected colliding foreign id to be cleared to empty string, got %+v", mp4)
	}

	// 5. Collision guard on "sessionId": unmatched syncKey + colliding local session ID -> MUST clear "sessionId" to "".
	out5 := mgr.rewritePayloadChatSessionIDBySyncKey(ctx, json.RawMessage(`{"sessionId":"local_chat_B","sessionSyncKey":"chat:nonexistent-foreign"}`))
	var mp5 map[string]any
	_ = json.Unmarshal(out5, &mp5)
	if mp5["sessionId"] != "" {
		t.Fatalf("expected colliding foreign sessionId to be cleared to empty string, got %+v", mp5)
	}

	// 6. End-to-end mobile.deleteChatSession through executeMobileRPC clears colliding ID before forwarding.
	resp := mgr.executeMobileRPC(ctx, "mob_pub", connectproto.MobileRPCRequest{
		Action:  "mobile.deleteChatSession",
		Payload: json.RawMessage(`{"id":"local_chat_B","syncKey":"chat:other-host-only"}`),
	})
	if !resp.OK || capturedID != "" || capturedSessionID != "" {
		t.Fatalf("expected colliding deleteChatSession id cleared to empty, got resp=%+v id=%q sessionId=%q", resp, capturedID, capturedSessionID)
	}
}

func TestWave26_IdempotencyCache_ActionIsolationSizeLimitAndHardCap(t *testing.T) {
	ctx := context.Background()
	curTime := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
	var timeMu sync.Mutex
	var dispatchCalls []string

	mgr := NewManager(Options{
		NowFunc: func() time.Time {
			timeMu.Lock()
			defer timeMu.Unlock()
			return curTime
		},
		RPCFn: func(_ context.Context, action string, _ json.RawMessage) (any, error) {
			dispatchCalls = append(dispatchCalls, action)
			return map[string]any{"action": action, "n": len(dispatchCalls)}, nil
		},
	})

	// 1. Action isolation: same (devicePubKey, clientRequestId) across two different actions MUST NOT collide.
	mgr.putIdempotentResp("dev-1", "mobile.createTask", "req-shared", connectproto.MobileRPCResponse{OK: true, Data: "from-create"})
	if _, hit := mgr.getIdempotentResp("dev-1", "mobile.dispatchTask", "req-shared"); hit {
		t.Fatalf("idempotency lookup across different action MUST NOT hit")
	}
	if got, hit := mgr.getIdempotentResp("dev-1", "mobile.createTask", "req-shared"); !hit || got.Data != "from-create" {
		t.Fatalf("expected hit for matching action, got hit=%v resp=%+v", hit, got)
	}

	// End-to-end check through executePeerRPC with two actions sharing ClientRequestID.
	r1 := mgr.executePeerRPC(ctx, "dev-rpc", PeerRoleMobile, connectproto.MobileRPCRequest{
		Action:          "mobile.listAutomations",
		ClientRequestID: "same-req-id",
	})
	r2 := mgr.executePeerRPC(ctx, "dev-rpc", PeerRoleMobile, connectproto.MobileRPCRequest{
		Action:          "mobile.listChatSessions",
		ClientRequestID: "same-req-id",
	})
	r1Repeat := mgr.executePeerRPC(ctx, "dev-rpc", PeerRoleMobile, connectproto.MobileRPCRequest{
		Action:          "mobile.listAutomations",
		ClientRequestID: "same-req-id",
	})
	if !r1.OK || !r2.OK || !r1Repeat.OK {
		t.Fatalf("expected all RPCs OK: r1=%+v r2=%+v r1Repeat=%+v", r1, r2, r1Repeat)
	}
	if len(dispatchCalls) != 2 {
		t.Fatalf("expected 2 distinct dispatches (action isolation + repeat cache hit), got %d (%v)", len(dispatchCalls), dispatchCalls)
	}

	// 2. Oversized responses (> 256 KB) MUST NOT be cached.
	bigPayload := strings.Repeat("A", MaxIdempotencyRespBytes+1024)
	mgr.putIdempotentResp("dev-big", "mobile.listTasks", "req-big", connectproto.MobileRPCResponse{
		OK:   true,
		Data: bigPayload,
	})
	if _, hit := mgr.getIdempotentResp("dev-big", "mobile.listTasks", "req-big"); hit {
		t.Fatalf("oversized response (>256 KB) must not be cached")
	}
	smallPayload := strings.Repeat("B", 1024)
	mgr.putIdempotentResp("dev-big", "mobile.listTasks", "req-small", connectproto.MobileRPCResponse{
		OK:   true,
		Data: smallPayload,
	})
	if _, hit := mgr.getIdempotentResp("dev-big", "mobile.listTasks", "req-small"); !hit {
		t.Fatalf("normal-sized response (<256 KB) should be cached")
	}

	// 3. Hard cap at <= 1024 entries under 5-minute burst (all non-expired), evicting oldest entries first.
	mgr2 := NewManager(Options{
		NowFunc: func() time.Time {
			timeMu.Lock()
			defer timeMu.Unlock()
			return curTime
		},
	})
	const totalBurst = 1500
	for i := 0; i < totalBurst; i++ {
		timeMu.Lock()
		curTime = curTime.Add(time.Millisecond)
		timeMu.Unlock()
		mgr2.putIdempotentResp("dev-burst", "mobile.createTask", fmt.Sprintf("req-%04d", i), connectproto.MobileRPCResponse{
			OK:   true,
			Data: i,
		})
		mgr2.mu.RLock()
		sz := len(mgr2.idemp)
		mgr2.mu.RUnlock()
		if sz > MaxIdempotencyEntries {
			t.Fatalf("idempotency cache exceeded hard cap at insert %d: len=%d > %d", i, sz, MaxIdempotencyEntries)
		}
	}
	mgr2.mu.RLock()
	finalLen := len(mgr2.idemp)
	mgr2.mu.RUnlock()
	if finalLen != MaxIdempotencyEntries {
		t.Fatalf("expected final idemp len=%d, got %d", MaxIdempotencyEntries, finalLen)
	}
	// Oldest entry (req-0000) MUST have been evicted; newest entry (req-1499) MUST remain cached.
	if _, hit := mgr2.getIdempotentResp("dev-burst", "mobile.createTask", "req-0000"); hit {
		t.Fatalf("expected oldest entry req-0000 to be evicted")
	}
	if _, hit := mgr2.getIdempotentResp("dev-burst", "mobile.createTask", fmt.Sprintf("req-%04d", totalBurst-MaxIdempotencyEntries-1)); hit {
		t.Fatalf("expected entry just outside cap window to be evicted")
	}
	if got, hit := mgr2.getIdempotentResp("dev-burst", "mobile.createTask", fmt.Sprintf("req-%04d", totalBurst-MaxIdempotencyEntries)); !hit || got.Data != totalBurst-MaxIdempotencyEntries {
		t.Fatalf("expected oldest retained entry to remain cached, got hit=%v resp=%+v", hit, got)
	}
	if got, hit := mgr2.getIdempotentResp("dev-burst", "mobile.createTask", fmt.Sprintf("req-%04d", totalBurst-1)); !hit || got.Data != totalBurst-1 {
		t.Fatalf("expected newest entry to remain cached, got hit=%v resp=%+v", hit, got)
	}
}
