package connect

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/relay"
	"starhelm/internal/store"
)

func TestWave10PeerRelayOnlyAutoTunnelAndRoleIsolation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	// Configure Mobile Connect OFF, Relay Sync Space ON.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = false
		cc.HostName = "PeerRelayOnly-Host"
		cc.AllowRelay = false // even if Connect's AllowRelay was false, Sync Relay still enables peerRelayOnly!
		s.Connect = &cc

		sc := domain.DefaultSyncConfig()
		sc.Enabled = true
		sc.MailboxKind = domain.SyncMailboxRelay
		sc.RelayURL = relayHTTP.URL
		s.Sync = &sc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	var relayEventsMu sync.Mutex
	var relayEvents []bool

	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "action": action}, nil
		},
		SnapFn: func(ctx context.Context) (domain.Snapshot, error) {
			return domain.Snapshot{Settings: domain.DefaultSettings()}, nil
		},
	})
	defer mgr.Close()
	mgr.SetOnRelayStateChanged(func(connected bool) {
		relayEventsMu.Lock()
		relayEvents = append(relayEvents, connected)
		relayEventsMu.Unlock()
	})

	go mgr.RunLoop(ctx)

	// 1. Automatically enters peerRelayOnly mode and connects to Relay.
	waitUntil(t, 5*time.Second, func() bool {
		return mgr.PeerTunnelReachable() && mgr.Status(ctx).RelayConnected
	}, "peerRelayOnly relay tunnel connects automatically")

	st0 := mgr.Status(ctx)
	if st0.Enabled {
		t.Fatalf("expected Status().Enabled == false when Mobile Connect is disabled")
	}
	if mgr.IsEnabled() {
		t.Fatalf("expected IsEnabled() == false in peerRelayOnly mode")
	}
	if mgr.LocalBridgeURL() != "" {
		t.Fatalf("expected NO local LAN HTTP listener in peerRelayOnly mode, got %q", mgr.LocalBridgeURL())
	}
	if st0.LANReachable || st0.TailscaleReachable {
		t.Fatalf("expected LANReachable=false & TailscaleReachable=false in peerRelayOnly mode")
	}
	if !mgr.PeerTunnelReachable() {
		t.Fatalf("expected PeerTunnelReachable() == true once relay is connected")
	}
	if urls := mgr.LocalRouteURLs(); len(urls) != 1 || !strings.HasPrefix(urls[0], relayHTTP.URL+"/h/") {
		t.Fatalf("expected LocalRouteURLs to contain only Relay route in peerRelayOnly mode, got %+v", urls)
	}

	// StartPairingSession must remain blocked while Mobile Connect is disabled.
	if _, err := mgr.StartPairingSession(ctx); err == nil {
		t.Fatalf("expected StartPairingSession to fail when Mobile Connect is disabled")
	}

	// Verify onRelayStateChanged fired with true.
	waitUntil(t, 2*time.Second, func() bool {
		relayEventsMu.Lock()
		defer relayEventsMu.Unlock()
		return len(relayEvents) > 0 && relayEvents[len(relayEvents)-1]
	}, "onRelayStateChanged(true) fired")

	hostID, hostPub, _ := mgr.HostIdentity()

	// 2. Authorize one desktop_peer and one mobile device in the store.
	peerPub, peerPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair peer: %v", err)
	}
	peerPubB64 := connectproto.EncodeB64(peerPub)
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_desktop_1",
		DevicePubKey: peerPubB64,
		Fingerprint:  connectproto.PubKeyFingerprint(peerPub),
		Name:         "Desktop-Peer-1",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_wave10",
		HostID:       connectproto.DeriveHostID(peerPub),
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedPeer desktop: %v", err)
	}

	mobPub, mobPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair mobile: %v", err)
	}
	mobPubB64 := connectproto.EncodeB64(mobPub)
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "mob_phone_1",
		DevicePubKey: mobPubB64,
		Fingerprint:  connectproto.PubKeyFingerprint(mobPub),
		Name:         "Phone-1",
		Platform:     "ios",
		Role:         PeerRoleMobile,
		SpaceID:      "space_wave10",
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedPeer mobile: %v", err)
	}
	mgr.syncStateToRelay(ctx)
	time.Sleep(80 * time.Millisecond)

	// 3. desktop_peer succeeds over Relay tunnel (handshake + encrypted RPC).
	pc := NewPeerClient(peerPub, peerPriv, &http.Client{Timeout: 5 * time.Second})
	defer pc.Close()
	relayTarget := PeerTarget{
		HostID:     hostID,
		HostPubKey: connectproto.EncodeB64(hostPub),
		Routes:     []string{relayHTTP.URL + "/h/" + hostID},
	}
	resp, statusCode, err := pc.CallRPC(ctx, relayTarget, "mobile.bootstrap", map[string]any{}, "w10-peer-bootstrap-1")
	if err != nil {
		t.Fatalf("expected desktop_peer RPC over peerRelayOnly tunnel to succeed, got err=%v", err)
	}
	if !resp.OK || statusCode != http.StatusOK {
		t.Fatalf("unexpected desktop_peer RPC response: ok=%v status=%d err=%q", resp.OK, statusCode, resp.Error)
	}

	// 4. mobile role is REJECTED on /api/handshake with 403 mobile_connect_disabled.
	mobXPriv, _ := connectproto.GenerateX25519Keypair()
	mobXPubB64 := connectproto.EncodeB64(mobXPriv.PublicKey().Bytes())
	tsMs := time.Now().UnixMilli()
	nonce := "w10-mob-hs-1"
	sigMsg := []byte("starhelm-hs-req-v1|" + hostID + "|" + mobPubB64 + "|" + mobXPubB64 + "|" + jsonInt64(tsMs) + "|" + nonce)
	hsBody, _ := json.Marshal(connectproto.HandshakeRequest{
		DevicePubKey:  mobPubB64,
		ClientXPubB64: mobXPubB64,
		TsMs:          tsMs,
		Nonce:         nonce,
		SignatureB64:  connectproto.EncodeB64(ed25519.Sign(mobPriv, sigMsg)),
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/handshake", bytes.NewReader(hsBody))
	mgr.bridgeHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mobile handshake in peerRelayOnly mode, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "mobile_connect_disabled") {
		t.Fatalf("expected code=mobile_connect_disabled, got body=%s", rec.Body.String())
	}

	// 5. /pair is REJECTED with 403 mobile_connect_disabled.
	pairRec := httptest.NewRecorder()
	pairReq := httptest.NewRequest(http.MethodPost, "/pair", strings.NewReader(`{}`))
	mgr.bridgeHandler().ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusForbidden || !strings.Contains(pairRec.Body.String(), "mobile_connect_disabled") {
		t.Fatalf("expected 403 mobile_connect_disabled on /pair, got %d body=%s", pairRec.Code, pairRec.Body.String())
	}

	// 6. Existing mobile session is REJECTED on /api/rpc and /ws with 403 mobile_connect_disabled.
	mgr.mu.Lock()
	mgr.sessions["stale_mob_sid"] = &mobileSession{
		sessionID:    "stale_mob_sid",
		token:        "stale_mob_tok",
		deviceID:     "mob_phone_1",
		devicePubKey: mobPubB64,
		role:         PeerRoleMobile,
		expiresAt:    time.Now().UTC().Add(time.Hour),
	}
	mgr.mu.Unlock()

	rpcEnv, _ := json.Marshal(connectproto.EncryptedHTTPEnvelope{
		SessionID:     "stale_mob_sid",
		TsMs:          time.Now().UnixMilli(),
		NonceB64:      connectproto.EncodeB64(make([]byte, 12)),
		CiphertextB64: connectproto.EncodeB64([]byte("dummy")),
	})
	rpcRec := httptest.NewRecorder()
	rpcReq := httptest.NewRequest(http.MethodPost, "/api/rpc", bytes.NewReader(rpcEnv))
	rpcReq.Header.Set("Authorization", "Bearer stale_mob_tok")
	mgr.bridgeHandler().ServeHTTP(rpcRec, rpcReq)
	if rpcRec.Code != http.StatusForbidden || !strings.Contains(rpcRec.Body.String(), "mobile_connect_disabled") {
		t.Fatalf("expected 403 mobile_connect_disabled on mobile /api/rpc, got %d body=%s", rpcRec.Code, rpcRec.Body.String())
	}

	wsRec := httptest.NewRecorder()
	wsReq := httptest.NewRequest(http.MethodGet, "/ws?sid=stale_mob_sid&token=stale_mob_tok", nil)
	mgr.bridgeHandler().ServeHTTP(wsRec, wsReq)
	if wsRec.Code != http.StatusForbidden || !strings.Contains(wsRec.Body.String(), "mobile_connect_disabled") {
		t.Fatalf("expected 403 mobile_connect_disabled on mobile /ws, got %d body=%s", wsRec.Code, wsRec.Body.String())
	}

	// 7. Mobile request through Relay edge is also rejected (mobile pubkey not synced in peerRelayOnly).
	edgeReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, relayHTTP.URL+"/h/"+hostID+"/api/handshake", bytes.NewReader(hsBody))
	testEdgeSign(mobPriv, mobPubB64, hostID, time.Now().UnixMilli(), "w10-edge-mob-1", edgeReq)
	edgeResp, err := http.DefaultClient.Do(edgeReq)
	if err != nil {
		t.Fatalf("relay edge mobile request: %v", err)
	}
	_ = edgeResp.Body.Close()
	if edgeResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 from Relay edge for mobile in peerRelayOnly mode, got %d", edgeResp.StatusCode)
	}

	// 8. Disabling Sync stops peerRelayOnly cleanly and fires onRelayStateChanged(false).
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		sc := s.EffectiveSyncConfig()
		sc.Enabled = false
		s.Sync = &sc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings disable sync: %v", err)
	}
	mgr.OnSettingsChanged(ctx)

	waitUntil(t, 4*time.Second, func() bool {
		return !mgr.PeerTunnelReachable() && !mgr.Status(ctx).RelayConnected
	}, "peerRelayOnly stops cleanly when Sync is disabled")

	waitUntil(t, 2*time.Second, func() bool {
		relayEventsMu.Lock()
		defer relayEventsMu.Unlock()
		return len(relayEvents) >= 2 && !relayEvents[len(relayEvents)-1]
	}, "onRelayStateChanged(false) fired on Sync disable")
}

func TestWave10PeerRelayOnlyModeTransitions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	// Start with Sync Relay ON, Connect OFF -> peerRelayOnly.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = false
		cc.PreferredPort = 0
		cc.RelayURL = relayHTTP.URL
		cc.AllowRelay = true
		cc.AllowLAN = true
		s.Connect = &cc

		sc := domain.DefaultSyncConfig()
		sc.Enabled = true
		sc.MailboxKind = domain.SyncMailboxRelay
		sc.RelayURL = relayHTTP.URL
		s.Sync = &sc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings initial: %v", err)
	}

	mgr := NewManager(Options{Store: st})
	defer mgr.Close()
	go mgr.RunLoop(ctx)

	waitUntil(t, 5*time.Second, func() bool {
		return mgr.PeerTunnelReachable() && mgr.LocalBridgeURL() == ""
	}, "initial peerRelayOnly connected without LAN listener")

	// Toggle Mobile Connect ON -> switches to full mode with LAN listener.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := s.EffectiveConnectConfig()
		cc.Enabled = true
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings enable connect: %v", err)
	}
	mgr.OnSettingsChanged(ctx)

	waitUntil(t, 5*time.Second, func() bool {
		return mgr.IsEnabled() && mgr.Status(ctx).Enabled && mgr.LocalBridgeURL() != "" && mgr.PeerTunnelReachable()
	}, "transition peerRelayOnly -> full Connect")

	// Toggle Mobile Connect OFF -> drops LAN listener, returns to peerRelayOnly seamlessly.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := s.EffectiveConnectConfig()
		cc.Enabled = false
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings disable connect: %v", err)
	}
	mgr.OnSettingsChanged(ctx)

	waitUntil(t, 5*time.Second, func() bool {
		return !mgr.IsEnabled() && !mgr.Status(ctx).Enabled && mgr.LocalBridgeURL() == "" && mgr.PeerTunnelReachable() && mgr.Status(ctx).RelayConnected
	}, "transition full Connect -> peerRelayOnly")
}

func jsonInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
