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

	// Configure Mobile Connect OFF, Relay Sync Space ON (with valid sync_space_meta).
	if err := st.SaveSyncSpaceMeta(ctx, domain.SyncSpaceMeta{
		SpaceID:     "space_wave10",
		MailboxKind: domain.SyncMailboxRelay,
		UpdatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveSyncSpaceMeta: %v", err)
	}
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

	// Start with Sync Relay ON (with valid sync_space_meta), Connect OFF -> peerRelayOnly.
	if err := st.SaveSyncSpaceMeta(ctx, domain.SyncSpaceMeta{
		SpaceID:     "space_wave10_trans",
		MailboxKind: domain.SyncMailboxRelay,
		UpdatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveSyncSpaceMeta: %v", err)
	}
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

type stubCompactSyncCoord struct {
	stubSyncCoord
	compactCalls int
	compactRes   map[string]any
	compactErr   error
}

func (s *stubCompactSyncCoord) CompactSnapshotOnly(ctx context.Context) (map[string]any, error) {
	s.compactCalls++
	if s.compactErr != nil {
		return nil, s.compactErr
	}
	if s.compactRes != nil {
		return s.compactRes, nil
	}
	return map[string]any{"ok": true, "reclaimedTasks": 2}, nil
}

func TestWave12PeerRelayOnlyRequiresSpaceMetaIdentityRotationAndRouteHygiene(t *testing.T) {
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

	// 1. Sync.Enabled=true + RelayURL WITHOUT sync_space_meta must NOT enter peerRelayOnly!
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = false
		cc.AllowRelay = false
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

	mgr := NewManager(Options{Store: st})
	defer mgr.Close()
	go mgr.RunLoop(ctx)

	time.Sleep(150 * time.Millisecond)
	if mgr.PeerTunnelReachable() || mgr.Status(ctx).RelayConnected {
		t.Fatalf("expected peerRelayOnly NOT to start without valid sync_space_meta")
	}
	if cands := mgr.LocalRouteCandidates(); len(cands) != 0 {
		t.Fatalf("expected LocalRouteCandidates() == nil when !m.running, got %+v", cands)
	}

	// 2. Once valid sync_space_meta exists, peerRelayOnly starts and connects.
	if err := st.SaveSyncSpaceMeta(ctx, domain.SyncSpaceMeta{
		SpaceID:     "space_wave12",
		MailboxKind: domain.SyncMailboxRelay,
		UpdatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveSyncSpaceMeta: %v", err)
	}
	mgr.OnSettingsChanged(ctx)
	waitUntil(t, 5*time.Second, func() bool {
		return mgr.PeerTunnelReachable() && mgr.Status(ctx).RelayConnected
	}, "peerRelayOnly connects after sync_space_meta is saved")

	// While peerRelayOnly && !relayConnected, LocalRouteCandidates() must return nil.
	mgr.mu.Lock()
	origConnected := mgr.relayConnected
	mgr.relayConnected = false
	mgr.mu.Unlock()
	if cands := mgr.LocalRouteCandidates(); len(cands) != 0 {
		t.Fatalf("expected LocalRouteCandidates() == nil when peerRelayOnly && !relayConnected, got %+v", cands)
	}
	mgr.mu.Lock()
	mgr.relayConnected = origConnected
	mgr.mu.Unlock()

	oldHostID, _, _ := mgr.HostIdentity()
	if oldHostID == "" {
		t.Fatalf("expected non-empty initial hostID")
	}

	// 3. Rotate ConnectHostIdentity on disk (simulating ResolveMachineClone("new_host") while Connect stays enabled):
	//    ensureIdentity / applyFromSettings must stop old services and reload the new identity!
	newPub, newPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	newHostID := connectproto.DeriveHostID(newPub)
	if err := st.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{
		HostID:     newHostID,
		PubKeyB64:  connectproto.EncodeB64(newPub),
		PrivKeyB64: connectproto.EncodeB64(newPriv),
		CreatedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveConnectHostIdentity: %v", err)
	}
	mgr.OnSettingsChanged(ctx)

	waitUntil(t, 5*time.Second, func() bool {
		curID, _, _ := mgr.HostIdentity()
		return curID == newHostID && mgr.Status(ctx).RelayConnected && strings.HasSuffix(mgr.Status(ctx).RelayEndpointURL, "/h/"+newHostID)
	}, "manager reloads rotated hostID and reconnects relay under new hostID")

	if curID, _, _ := mgr.HostIdentity(); curID == oldHostID || curID != newHostID {
		t.Fatalf("expected hostID rotated from %s to %s, got %s", oldHostID, newHostID, curID)
	}

	// 4. Switch to full Connect, verify applyFromSettings clears stale m.relayEndpointURL on AllowRelay=false or RelayURL change,
	//    and stopServices clears m.relayURL.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := s.EffectiveConnectConfig()
		cc.Enabled = true
		cc.AllowRelay = true
		cc.RelayURL = relayHTTP.URL
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings full connect: %v", err)
	}
	mgr.OnSettingsChanged(ctx)
	waitUntil(t, 5*time.Second, func() bool {
		return mgr.IsEnabled() && mgr.Status(ctx).RelayConnected && mgr.Status(ctx).RelayEndpointURL != ""
	}, "full connect relay endpoint populated")

	// Disable AllowRelay -> relayEndpointURL must be cleared immediately by applyFromSettings!
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := s.EffectiveConnectConfig()
		cc.AllowRelay = false
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings disable AllowRelay: %v", err)
	}
	mgr.OnSettingsChanged(ctx)
	if ep := mgr.Status(ctx).RelayEndpointURL; ep != "" {
		t.Fatalf("expected stale relayEndpointURL cleared when AllowRelay=false, got %q", ep)
	}

	// Re-enable AllowRelay and then change RelayURL -> stale relayEndpointURL must be cleared immediately.
	mgr.mu.Lock()
	mgr.relayEndpointURL = relayHTTP.URL + "/h/" + newHostID
	mgr.allowRelay = true
	mgr.relayURL = relayHTTP.URL
	mgr.mu.Unlock()
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := s.EffectiveConnectConfig()
		cc.AllowRelay = true
		cc.RelayURL = "http://127.0.0.1:1" // different relay URL
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings change RelayURL: %v", err)
	}
	mgr.OnSettingsChanged(ctx)
	if ep := mgr.Status(ctx).RelayEndpointURL; ep != "" {
		t.Fatalf("expected stale relayEndpointURL cleared on RelayURL change, got %q", ep)
	}

	// Disable both Connect & Sync -> stopServices must clear m.relayURL and LocalRouteCandidates() must return nil.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := s.EffectiveConnectConfig()
		cc.Enabled = false
		s.Connect = &cc
		sc := s.EffectiveSyncConfig()
		sc.Enabled = false
		s.Sync = &sc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings disable all: %v", err)
	}
	mgr.OnSettingsChanged(ctx)
	mgr.mu.RLock()
	relayURLAfterStop := mgr.relayURL
	mgr.mu.RUnlock()
	if relayURLAfterStop != "" {
		t.Fatalf("expected stopServices() to clear m.relayURL, got %q", relayURLAfterStop)
	}
	if cands := mgr.LocalRouteCandidates(); len(cands) != 0 {
		t.Fatalf("expected LocalRouteCandidates() == nil after stopServices(), got %+v", cands)
	}
}

func TestWave12PeerCompactSnapshotAllowlistAndDispatch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// 1. Strict allowlist: desktop_peer allowed, mobile rejected!
	if !IsPeerActionAllowed(PeerRoleDesktopPeer, "peer.compactSnapshot") {
		t.Fatalf("expected desktop_peer to allow peer.compactSnapshot")
	}
	if IsPeerActionAllowed(PeerRoleMobile, "peer.compactSnapshot") {
		t.Fatalf("expected mobile role to reject peer.compactSnapshot")
	}
	if IsMobileActionAllowed("peer.compactSnapshot") {
		t.Fatalf("expected IsMobileActionAllowed(peer.compactSnapshot) == false")
	}

	// 2. executePeerRPC rejects mobile role with forbidden_rpc and dispatches desktop_peer to CompactSnapshotOnly.
	coord := &stubCompactSyncCoord{
		stubSyncCoord: stubSyncCoord{enabled: true, selfHostID: "h1", spaceID: "s1"},
		compactRes:    map[string]any{"ok": true, "reclaimedTasks": 3},
	}
	mgr := NewManager(Options{Store: st})
	mgr.SetSyncCoordinator(coord)

	mobResp := mgr.executePeerRPC(ctx, "mob-pub", PeerRoleMobile, connectproto.MobileRPCRequest{
		Action: "peer.compactSnapshot",
	})
	if mobResp.OK || mobResp.Code != "forbidden_rpc" {
		t.Fatalf("expected forbidden_rpc for mobile calling peer.compactSnapshot, got %+v", mobResp)
	}

	peerResp := mgr.executePeerRPC(ctx, "peer-pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action: "peer.compactSnapshot",
	})
	if !peerResp.OK {
		t.Fatalf("expected desktop_peer peer.compactSnapshot to succeed, got %+v", peerResp)
	}
	if coord.compactCalls != 1 {
		t.Fatalf("expected CompactSnapshotOnly called once, got %d", coord.compactCalls)
	}
	dataMap, _ := peerResp.Data.(map[string]any)
	if dataMap["ok"] != true || dataMap["reclaimedTasks"] != 3 {
		t.Fatalf("unexpected peer.compactSnapshot response data: %+v", peerResp.Data)
	}
}
