package connect

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/relay"
	"starhelm/internal/store"
)

type stubSyncCoord struct {
	mu                 sync.Mutex
	enabled            bool
	selfHostID         string
	selfHostName       string
	spaceID            string
	status             *domain.SyncStatus
	heldLeases         map[string]bool
	ingestedOps        []domain.SyncOp
	publishedRuns      []domain.TaskRunProjection
	uploadBlobSHA      string
	uploadBaseCommit   string
	uploadRepoCanonID  string
	handoffWorktree    string
	handoffCtx         string
	handoffCalledTasks []string
}

func (s *stubSyncCoord) IsEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled
}

func (s *stubSyncCoord) SelfHostID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.selfHostID
}

func (s *stubSyncCoord) SelfHostName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.selfHostName
}

func (s *stubSyncCoord) SpaceID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spaceID
}

func (s *stubSyncCoord) Status(ctx context.Context) *domain.SyncStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != nil {
		cp := *s.status
		return &cp
	}
	return &domain.SyncStatus{
		Enabled:     s.enabled,
		SpaceID:     s.spaceID,
		HostID:      s.selfHostID,
		HostName:    s.selfHostName,
		GroupEpoch:  1,
		MailboxKind: domain.SyncMailboxRelay,
	}
}

func (s *stubSyncCoord) AcquireLease(ctx context.Context, logicalName, runID string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	return nil, true, nil
}
func (s *stubSyncCoord) RenewLease(ctx context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	return nil
}
func (s *stubSyncCoord) ReleaseLease(ctx context.Context, tok *domain.SyncLeaseToken) error {
	return nil
}

func (s *stubSyncCoord) IsLeaseHeldBySelf(logicalName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heldLeases != nil && s.heldLeases[logicalName]
}

func (s *stubSyncCoord) PublishTaskRun(ctx context.Context, run domain.TaskRunProjection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishedRuns = append(s.publishedRuns, run)
	return nil
}

func (s *stubSyncCoord) UploadWorkspaceDelta(ctx context.Context, repoDir string) (string, string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.uploadBlobSHA, s.uploadBaseCommit, s.uploadRepoCanonID, nil
}

func (s *stubSyncCoord) HandoffTaskToLocal(ctx context.Context, taskID string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handoffCalledTasks = append(s.handoffCalledTasks, taskID)
	return s.handoffWorktree, s.handoffCtx, nil
}

func (s *stubSyncCoord) IngestHotOps(ctx context.Context, ops []domain.SyncOp) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ingestedOps = append(s.ingestedOps, ops...)
	return len(ops), nil
}

func (s *stubSyncCoord) NotifyLocalWrite()                        {}
func (s *stubSyncCoord) FlushPendingOps(ctx context.Context) error { return nil }
func (s *stubSyncCoord) OnSystemWake(ctx context.Context)          {}

func mustOpenConnectManager(t *testing.T, hostName string, relayURL string, rpcFn RPCDispatcher, snapFn SnapshotProvider) (*store.Store, *Manager, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	st, err := store.Open(t.TempDir())
	if err != nil {
		cancel()
		t.Fatalf("store.Open: %v", err)
	}
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = hostName
		cc.PreferredPort = 0 // OS ephemeral port via fallback in startServices if < 1024; pick ephemeral listener below
		cc.AllowLAN = true
		cc.AllowTailscale = false
		cc.AllowRelay = relayURL != ""
		cc.RelayURL = relayURL
		s.Connect = &cc
		return nil
	})
	if err != nil {
		st.Close()
		cancel()
		t.Fatalf("UpdateSettings: %v", err)
	}
	mgr := NewManager(Options{
		Store:  st,
		RPCFn:  rpcFn,
		SnapFn: snapFn,
	})
	mgr.OnSettingsChanged(ctx)
	waitUntil(t, 4*time.Second, func() bool {
		return mgr.LocalBridgeURL() != ""
	}, "local connect bridge started")
	t.Cleanup(func() {
		mgr.Close()
		cancel()
		_ = st.Close()
	})
	return st, mgr, cancel
}

func directHandshake(t *testing.T, baseURL, hostID string, hostPub ed25519.PublicKey, clientPub ed25519.PublicKey, clientPriv ed25519.PrivateKey) (int, connectproto.HandshakeResponse, []byte, []byte) {
	t.Helper()
	clientPubB64 := connectproto.EncodeB64(clientPub)
	cXPriv, err := connectproto.GenerateX25519Keypair()
	if err != nil {
		t.Fatalf("GenerateX25519Keypair: %v", err)
	}
	cXPubB64 := connectproto.EncodeB64(cXPriv.PublicKey().Bytes())
	tsMs := time.Now().UnixMilli()
	nonce, _ := connectproto.RandomToken(12)
	sig := ed25519.Sign(clientPriv, []byte(fmt.Sprintf("starhelm-hs-req-v1|%s|%s|%s|%d|%s", hostID, clientPubB64, cXPubB64, tsMs, nonce)))
	reqBytes, _ := json.Marshal(connectproto.HandshakeRequest{
		HostID:        hostID,
		DevicePubKey:  clientPubB64,
		ClientXPubB64: cXPubB64,
		TsMs:          tsMs,
		Nonce:         nonce,
		SignatureB64:  connectproto.EncodeB64(sig),
	})
	resp, err := http.Post(baseURL+"/api/handshake", "application/json", bytes.NewReader(reqBytes))
	if err != nil {
		t.Fatalf("POST /api/handshake: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, connectproto.HandshakeResponse{}, nil, nil
	}
	var hs connectproto.HandshakeResponse
	if err := json.NewDecoder(resp.Body).Decode(&hs); err != nil {
		t.Fatalf("decode handshake resp: %v", err)
	}
	hXBytes, _ := connectproto.DecodeB64(hs.HostXPubB64)
	th := connectproto.HandshakeTranscriptHash(hostID, hostPub, clientPub, cXPriv.PublicKey().Bytes(), hXBytes, tsMs, nonce)
	hXPub, _ := cXPriv.Curve().NewPublicKey(hXBytes)
	shared, _ := cXPriv.ECDH(hXPub)
	c2sKey, s2cKey, err := connectproto.DeriveSessionKeys(shared, th)
	if err != nil {
		t.Fatalf("DeriveSessionKeys: %v", err)
	}
	return resp.StatusCode, hs, c2sKey, s2cKey
}

func directCallRPC(t *testing.T, baseURL string, hs connectproto.HandshakeResponse, c2sKey, s2cKey []byte, action string, payload any) (int, connectproto.MobileRPCResponse) {
	t.Helper()
	pRaw, _ := json.Marshal(payload)
	plain, _ := json.Marshal(connectproto.MobileRPCRequest{Action: action, Payload: pRaw})
	nonce, _ := connectproto.RandomNonce96()
	tsMs := time.Now().UnixMilli()
	aad := []byte(fmt.Sprintf("%s|%d", hs.SessionID, tsMs))
	ct, _ := connectproto.EncryptAESGCM(c2sKey, nonce, plain, aad)
	envBytes, _ := json.Marshal(connectproto.EncryptedHTTPEnvelope{
		SessionID:     hs.SessionID,
		TsMs:          tsMs,
		NonceB64:      connectproto.EncodeB64(nonce),
		CiphertextB64: connectproto.EncodeB64(ct),
	})
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/rpc", bytes.NewReader(envBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+hs.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/rpc %s: %v", action, err)
	}
	defer resp.Body.Close()
	var outEnv connectproto.EncryptedHTTPEnvelope
	if err := json.NewDecoder(resp.Body).Decode(&outEnv); err != nil {
		t.Fatalf("decode rpc env %s (status=%d): %v", action, resp.StatusCode, err)
	}
	rn, _ := connectproto.DecodeB64(outEnv.NonceB64)
	rct, _ := connectproto.DecodeB64(outEnv.CiphertextB64)
	pt, err := connectproto.DecryptAESGCM(s2cKey, rn, rct, []byte(fmt.Sprintf("%s|%d", outEnv.SessionID, outEnv.TsMs)))
	if err != nil {
		t.Fatalf("decrypt rpc resp %s: %v", action, err)
	}
	var rpcResp connectproto.MobileRPCResponse
	_ = json.Unmarshal(pt, &rpcResp)
	return resp.StatusCode, rpcResp
}

func TestSyncSpaceMembersAutoTrustAndRevocation(t *testing.T) {
	ctx := context.Background()
	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	st, mgr, _ := mustOpenConnectManager(t, "Desktop-A", relayHTTP.URL, nil, nil)
	waitUntil(t, 5*time.Second, func() bool {
		return mgr.Status(ctx).RelayConnected
	}, "Desktop-A connected to relay")

	selfHostID, selfPub, _ := mgr.HostIdentity()
	selfPubB64 := connectproto.EncodeB64(selfPub)

	peerBPub, peerBPriv, _ := connectproto.GenerateEd25519Keypair()
	peerBPubB64 := connectproto.EncodeB64(peerBPub)
	peerBHostID := connectproto.DeriveHostID(peerBPub)

	peerCPub, _, _ := connectproto.GenerateEd25519Keypair()
	peerCPubB64 := connectproto.EncodeB64(peerCPub)
	peerCHostID := connectproto.DeriveHostID(peerCPub)

	mobPub, _, _ := connectproto.GenerateEd25519Keypair()
	mobPubB64 := connectproto.EncodeB64(mobPub)

	// Pre-seed a paired mobile device (must NOT be touched by SyncSpaceMembers).
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_keep",
		DevicePubKey: mobPubB64,
		Name:         "My iPhone",
		Platform:     "ios",
		Role:         PeerRoleMobile,
	}); err != nil {
		t.Fatalf("seed mobile: %v", err)
	}

	group1 := domain.SyncSpaceGroup{
		SpaceID: "space_alpha",
		Epoch:   1,
		Members: []domain.SyncGroupMember{
			{HostID: selfHostID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: selfPubB64},
			{HostID: peerBHostID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: peerBPubB64},
			{HostID: peerCHostID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, PubKey: peerCPubB64},
			{HostID: "mob_member_1", HostName: "Phone-Client", Role: domain.SyncRoleMobileClient, PubKey: "ignored_mobile_member_key"},
		},
	}
	mgr.SyncSpaceMembers(ctx, group1)

	desktopPeers, err := st.ListPairedPeersByRole(ctx, PeerRoleDesktopPeer)
	if err != nil {
		t.Fatalf("ListPairedPeersByRole: %v", err)
	}
	if len(desktopPeers) != 2 {
		t.Fatalf("expected 2 auto-trusted desktop peers (excluding self & mobile_client), got %d: %+v", len(desktopPeers), desktopPeers)
	}
	for _, p := range desktopPeers {
		if p.Role != PeerRoleDesktopPeer || p.Platform != "desktop" || p.SpaceID != "space_alpha" || p.HostID == "" {
			t.Fatalf("unexpected desktop peer metadata: %+v", p)
		}
		if p.HostID == selfHostID {
			t.Fatalf("self should never be stored as a peer")
		}
	}

	// Desktop-B can immediately handshake WITHOUT QR scanning!
	code, hsB, c2sB, s2cB := directHandshake(t, mgr.LocalBridgeURL(), selfHostID, selfPub, peerBPub, peerBPriv)
	if code != http.StatusOK || hsB.SessionID == "" {
		t.Fatalf("expected auto-trusted Desktop-B handshake 200, got %d", code)
	}
	// Verify Desktop-B is authorized at Relay edge too!
	waitUntil(t, 3*time.Second, func() bool {
		rtReq, _ := http.NewRequest(http.MethodGet, relayHTTP.URL+"/v1/hosts/"+selfHostID+"/routes", nil)
		testEdgeSign(peerBPriv, peerBPubB64, selfHostID, time.Now().UnixMilli(), "edge-b-"+fmt.Sprint(time.Now().UnixNano()), rtReq)
		resp, err := http.DefaultClient.Do(rtReq)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, "Desktop-B authorized at relay edge after SyncSpaceMembers")

	// Now remove Desktop-B from group.Members -> must be revoked immediately, active session dropped, and Relay updated!
	group2 := domain.SyncSpaceGroup{
		SpaceID: "space_alpha",
		Epoch:   2,
		Members: []domain.SyncGroupMember{
			{HostID: selfHostID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: selfPubB64},
			{HostID: peerCHostID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, PubKey: peerCPubB64},
		},
	}
	mgr.SyncSpaceMembers(ctx, group2)

	if devB, _ := st.GetPairedMobileDeviceByPubKey(ctx, peerBPubB64); devB != nil {
		t.Fatalf("expected Desktop-B deleted from store on revocation")
	}
	// Active session of Desktop-B must immediately fail with 401 session_expired!
	pRaw, _ := json.Marshal(map[string]any{})
	plain, _ := json.Marshal(connectproto.MobileRPCRequest{Action: "mobile.getSyncSpace", Payload: pRaw})
	nonce, _ := connectproto.RandomNonce96()
	tsMs := time.Now().UnixMilli()
	ct, _ := connectproto.EncryptAESGCM(c2sB, nonce, plain, []byte(fmt.Sprintf("%s|%d", hsB.SessionID, tsMs)))
	eb, _ := json.Marshal(connectproto.EncryptedHTTPEnvelope{
		SessionID:     hsB.SessionID,
		TsMs:          tsMs,
		NonceB64:      connectproto.EncodeB64(nonce),
		CiphertextB64: connectproto.EncodeB64(ct),
	})
	revReq, _ := http.NewRequest(http.MethodPost, mgr.LocalBridgeURL()+"/api/rpc", bytes.NewReader(eb))
	revReq.Header.Set("Content-Type", "application/json")
	revReq.Header.Set("Authorization", "Bearer "+hsB.Token)
	revResp, err := http.DefaultClient.Do(revReq)
	if err != nil {
		t.Fatalf("revoked rpc call: %v", err)
	}
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for immediately dropped Desktop-B session, got %d (s2c len=%d)", revResp.StatusCode, len(s2cB))
	}

	// Relay edge must also reject Desktop-B with 403!
	waitUntil(t, 3*time.Second, func() bool {
		rtReq, _ := http.NewRequest(http.MethodGet, relayHTTP.URL+"/v1/hosts/"+selfHostID+"/routes", nil)
		testEdgeSign(peerBPriv, peerBPubB64, selfHostID, time.Now().UnixMilli(), "edge-b-rev-"+fmt.Sprint(time.Now().UnixNano()), rtReq)
		resp, err := http.DefaultClient.Do(rtReq)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusForbidden
	}, "Desktop-B rejected at relay edge after revocation")

	// Paired mobile device and Desktop-C remain intact.
	if devM, _ := st.GetPairedMobileDeviceByPubKey(ctx, mobPubB64); devM == nil {
		t.Fatalf("expected paired mobile device untouched")
	}
	if devC, _ := st.GetPairedMobileDeviceByPubKey(ctx, peerCPubB64); devC == nil {
		t.Fatalf("expected Desktop-C still trusted")
	}
}

func TestSeparateConcurrencyQuotasDesktopPeersNeverStarveMobile(t *testing.T) {
	ctx := context.Background()
	st, mgr, _ := mustOpenConnectManager(t, "Quota-PC", "", nil, nil)
	hostID, hostPub, _ := mgr.HostIdentity()
	baseURL := mgr.LocalBridgeURL()

	// 1. Connect MaxConcurrentDesktopPeers (8) desktop peers -> all 8 succeed!
	for i := 0; i < MaxConcurrentDesktopPeers; i++ {
		pub, priv, _ := connectproto.GenerateEd25519Keypair()
		pubB64 := connectproto.EncodeB64(pub)
		_ = st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
			ID:           fmt.Sprintf("peer_%d", i),
			DevicePubKey: pubB64,
			Name:         fmt.Sprintf("Desktop-%d", i),
			Platform:     "desktop",
			Role:         PeerRoleDesktopPeer,
			SpaceID:      "space_q",
			HostID:       connectproto.DeriveHostID(pub),
		})
		code, _, _, _ := directHandshake(t, baseURL, hostID, hostPub, pub, priv)
		if code != http.StatusOK {
			t.Fatalf("desktop peer %d handshake failed: %d", i, code)
		}
	}

	// 2. 9th desktop peer MUST be rejected with 429 max_devices_reached!
	pub9, priv9, _ := connectproto.GenerateEd25519Keypair()
	_ = st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_overflow",
		DevicePubKey: connectproto.EncodeB64(pub9),
		Name:         "Desktop-Overflow",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_q",
		HostID:       connectproto.DeriveHostID(pub9),
	})
	if code, _, _, _ := directHandshake(t, baseURL, hostID, hostPub, pub9, priv9); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 9th desktop peer, got %d", code)
	}

	// 3. Even with all 8 desktop peer slots occupied, all 5 mobile devices (including legacy empty Role!) succeed!
	for i := 0; i < MaxConcurrentMobileDevices; i++ {
		pub, priv, _ := connectproto.GenerateEd25519Keypair()
		role := PeerRoleMobile
		if i == 0 {
			role = "" // legacy empty role defaults to "mobile"
		}
		_ = st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
			ID:           fmt.Sprintf("mob_%d", i),
			DevicePubKey: connectproto.EncodeB64(pub),
			Name:         fmt.Sprintf("Phone-%d", i),
			Platform:     "ios",
			Role:         role,
		})
		code, _, _, _ := directHandshake(t, baseURL, hostID, hostPub, pub, priv)
		if code != http.StatusOK {
			t.Fatalf("mobile device %d handshake failed despite separate quota: %d", i, code)
		}
	}

	// 4. 6th mobile device MUST be rejected with 429!
	mob6Pub, mob6Priv, _ := connectproto.GenerateEd25519Keypair()
	_ = st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_overflow",
		DevicePubKey: connectproto.EncodeB64(mob6Pub),
		Name:         "Phone-Overflow",
		Platform:     "android",
		Role:         PeerRoleMobile,
	})
	if code, _, _, _ := directHandshake(t, baseURL, hostID, hostPub, mob6Pub, mob6Priv); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 6th mobile device, got %d", code)
	}
}

func TestTieredRPCAllowlistAndSyncEnrichedMobileRPCs(t *testing.T) {
	ctx := context.Background()
	var capturedDispatch domain.DispatchRequest

	st, mgr, _ := mustOpenConnectManager(t, "Desktop-Host", "", func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action == "dispatch" {
			_ = json.Unmarshal(raw, &capturedDispatch)
			return map[string]any{"ok": true}, nil
		}
		if action == "cancelCurrentTurn" {
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true, "action": action}, nil
	}, func(ctx context.Context) (domain.Snapshot, error) {
		return domain.Snapshot{
			Settings: domain.DefaultSettings(),
			Tasks: []domain.Task{
				{
					ID:            "t_sync_1",
					SyncKey:       "yunxiao:org1:REQ-99",
					Title:         "分布式同步任务",
					Status:        domain.StatusRunning,
					OwnerHostID:   "host_remote_a",
					OwnerHostName: "公司台式机",
					TargetHostID:  "host_remote_a",
					UpdatedAt:     time.Now().UTC(),
					CreatedAt:     time.Now().UTC(),
				},
			},
		}, nil
	})

	hostID, hostPub, _ := mgr.HostIdentity()
	baseURL := mgr.LocalBridgeURL()

	// Seed task in store so peer.handoffPrepare / peer.fetchWorkspaceDelta can locate it.
	if err := st.SaveTask(ctx, domain.Task{
		ID:             "t_local_1",
		SyncKey:        "local:t_local_1",
		Source:         domain.SourceLocal,
		Title:          "本地待接力任务",
		Status:         domain.StatusRunning,
		RepoPath:       t.TempDir(),
		Summary:        "已完成接口定义",
		HandoffContext: "上下文：继续补全单测",
	}); err != nil {
		t.Fatalf("UpsertTask: %v", err)
	}

	coord := &stubSyncCoord{
		enabled:           true,
		selfHostID:        hostID,
		selfHostName:      "Desktop-Host",
		spaceID:           "space_tiered",
		uploadBlobSHA:     "sha256_delta_abc",
		uploadBaseCommit:  "deadbeef01",
		uploadRepoCanonID: "github.com/acme/starhelm",
		handoffWorktree:   "/tmp/wt_t_local_1",
		handoffCtx:        "上下文：继续补全单测",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_tiered",
			HostID:      hostID,
			HostName:    "Desktop-Host",
			GroupEpoch:  3,
			MailboxKind: domain.SyncMailboxRelay,
			Members: []domain.SyncGroupMember{
				{HostID: hostID, HostName: "Desktop-Host", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostPub)},
				{HostID: "host_remote_a", HostName: "公司台式机", Role: domain.SyncRoleDesktopAdmin, PubKey: "remote_pub_a"},
			},
			Peers: []domain.SyncPeerProfile{
				{
					HostID:        "host_remote_a",
					HostName:      "公司台式机",
					Role:          domain.SyncRoleDesktopAdmin,
					Online:        true,
					ActiveRuns:    2,
					ConnectRoutes: []string{"http://192.168.1.88:19876"},
					LastHeartbeat: time.Now().UTC(),
				},
			},
		},
	}
	mgr.SetSyncCoordinator(coord)

	// Register 1 mobile device & 1 desktop_peer
	mobPub, mobPriv, _ := connectproto.GenerateEd25519Keypair()
	_ = st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_1",
		DevicePubKey: connectproto.EncodeB64(mobPub),
		Name:         "iPhone",
		Platform:     "ios",
		Role:         PeerRoleMobile,
	})
	peerPub, peerPriv, _ := connectproto.GenerateEd25519Keypair()
	_ = st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_1",
		DevicePubKey: connectproto.EncodeB64(peerPub),
		Name:         "Home-PC",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_tiered",
		HostID:       connectproto.DeriveHostID(peerPub),
	})

	_, hsMob, c2sMob, s2cMob := directHandshake(t, baseURL, hostID, hostPub, mobPub, mobPriv)
	_, hsPeer, c2sPeer, s2cPeer := directHandshake(t, baseURL, hostID, hostPub, peerPub, peerPriv)

	// 1. Mobile MUST be rejected with 403 forbidden_rpc on peer-only actions!
	for _, peerOnly := range []string{"peer.pushHotOps", "peer.handoffPrepare", "peer.fetchWorkspaceDelta"} {
		code, resp := directCallRPC(t, baseURL, hsMob, c2sMob, s2cMob, peerOnly, map[string]any{})
		if code != http.StatusForbidden || resp.OK || resp.Code != "forbidden_rpc" {
			t.Fatalf("expected mobile 403 forbidden_rpc on %s, got %d %+v", peerOnly, code, resp)
		}
	}

	// 2. Desktop peer SUCCEEDS on peer.pushHotOps, peer.handoffPrepare, peer.fetchWorkspaceDelta!
	code, pushResp := directCallRPC(t, baseURL, hsPeer, c2sPeer, s2cPeer, "peer.pushHotOps", map[string]any{
		"ops": []domain.SyncOp{
			{OpID: "op_1", HLC: "100-0-peer", HostID: "other_host", EntityType: "task", EntityKey: "local:t1", Field: "title", OpKind: "set", ValueJSON: `"hi"`},
		},
	})
	if code != http.StatusOK || !pushResp.OK {
		t.Fatalf("desktop_peer peer.pushHotOps failed: %d %+v", code, pushResp)
	}
	if len(coord.ingestedOps) != 1 || coord.ingestedOps[0].OpID != "op_1" {
		t.Fatalf("expected 1 ingested hot op, got %+v", coord.ingestedOps)
	}

	code, prepResp := directCallRPC(t, baseURL, hsPeer, c2sPeer, s2cPeer, "peer.handoffPrepare", map[string]any{"taskId": "t_local_1"})
	if code != http.StatusOK || !prepResp.OK {
		t.Fatalf("desktop_peer peer.handoffPrepare failed: %d %+v", code, prepResp)
	}
	prepData := prepResp.Data.(map[string]any)
	if prepData["blobSHA256"] != "sha256_delta_abc" || prepData["baseCommitSHA"] != "deadbeef01" || prepData["handoffContext"] != "上下文：继续补全单测" {
		t.Fatalf("unexpected handoffPrepare data: %+v", prepData)
	}

	code, deltaResp := directCallRPC(t, baseURL, hsPeer, c2sPeer, s2cPeer, "peer.fetchWorkspaceDelta", map[string]any{"taskId": "t_local_1"})
	if code != http.StatusOK || !deltaResp.OK {
		t.Fatalf("desktop_peer peer.fetchWorkspaceDelta failed: %d %+v", code, deltaResp)
	}

	// 3. BOTH mobile AND desktop_peer MUST STILL be rejected with 403 forbidden_rpc on high-risk actions!
	for _, forbidden := range []string{"saveSettings", "confirmQuit", "relaunchElevated", "installOrUpdateStation", "deleteTasks"} {
		cMob, rMob := directCallRPC(t, baseURL, hsMob, c2sMob, s2cMob, forbidden, map[string]any{})
		if cMob != http.StatusForbidden || rMob.OK || rMob.Code != "forbidden_rpc" {
			t.Fatalf("mobile should be rejected 403 on %s, got %d %+v", forbidden, cMob, rMob)
		}
		cPeer, rPeer := directCallRPC(t, baseURL, hsPeer, c2sPeer, s2cPeer, forbidden, map[string]any{})
		if cPeer != http.StatusForbidden || rPeer.OK || rPeer.Code != "forbidden_rpc" {
			t.Fatalf("desktop_peer should be rejected 403 on %s, got %d %+v", forbidden, cPeer, rPeer)
		}
	}

	// 4. Mobile allowed sync RPCs: mobile.bootstrap (with syncSpace), mobile.getSyncSpace, mobile.listTasks (with sync fields),
	//    mobile.dispatchTask (targetHostId pass-through), mobile.handoffTask!
	code, bsResp := directCallRPC(t, baseURL, hsMob, c2sMob, s2cMob, "mobile.bootstrap", map[string]any{})
	if code != http.StatusOK || !bsResp.OK {
		t.Fatalf("mobile.bootstrap failed: %d %+v", code, bsResp)
	}
	bsJSON, _ := json.Marshal(bsResp.Data)
	var bsData MobileBootstrapData
	_ = json.Unmarshal(bsJSON, &bsData)
	if bsData.SyncSpace == nil || bsData.SyncSpace.SpaceID != "space_tiered" || bsData.SyncSpace.GroupEpoch != 3 || len(bsData.SyncSpace.Peers) != 2 {
		t.Fatalf("expected enriched syncSpace in mobile.bootstrap, got %+v", bsData.SyncSpace)
	}

	code, spResp := directCallRPC(t, baseURL, hsMob, c2sMob, s2cMob, "mobile.getSyncSpace", map[string]any{})
	if code != http.StatusOK || !spResp.OK {
		t.Fatalf("mobile.getSyncSpace failed: %d %+v", code, spResp)
	}

	code, ltResp := directCallRPC(t, baseURL, hsMob, c2sMob, s2cMob, "mobile.listTasks", map[string]any{})
	if code != http.StatusOK || !ltResp.OK {
		t.Fatalf("mobile.listTasks failed: %d %+v", code, ltResp)
	}
	ltMap := ltResp.Data.(map[string]any)
	tasksRaw, _ := json.Marshal(ltMap["tasks"])
	var tasks []MobileTaskSummary
	_ = json.Unmarshal(tasksRaw, &tasks)
	if len(tasks) != 1 || tasks[0].SyncKey != "yunxiao:org1:REQ-99" || tasks[0].OwnerHostID != "host_remote_a" || tasks[0].OwnerHostName != "公司台式机" || tasks[0].TargetHostID != "host_remote_a" {
		t.Fatalf("expected enriched sync fields on mobile.listTasks, got %+v", tasks)
	}

	code, dispResp := directCallRPC(t, baseURL, hsMob, c2sMob, s2cMob, "mobile.dispatchTask", map[string]any{
		"taskId":       "t_sync_1",
		"stationId":    "claude",
		"targetHostId": "host_remote_a",
	})
	if code != http.StatusOK || !dispResp.OK || capturedDispatch.TargetHostID != "host_remote_a" {
		t.Fatalf("expected targetHostId pass-through in mobile.dispatchTask, got code=%d resp=%+v req=%+v", code, dispResp, capturedDispatch)
	}

	code, hoResp := directCallRPC(t, baseURL, hsMob, c2sMob, s2cMob, "mobile.handoffTask", map[string]any{"taskId": "t_local_1"})
	if code != http.StatusOK || !hoResp.OK {
		t.Fatalf("mobile.handoffTask failed: %d %+v", code, hoResp)
	}
	if len(coord.handoffCalledTasks) != 1 || coord.handoffCalledTasks[0] != "t_local_1" {
		t.Fatalf("expected HandoffTaskToLocal called for t_local_1, got %+v", coord.handoffCalledTasks)
	}
}

func TestSingleSourcePushEnforcement(t *testing.T) {
	ctx := context.Background()
	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	var pushMu sync.Mutex
	var captured []connectproto.RelayPushDispatchRequest
	relaySrv.SetPushObserver(func(req connectproto.RelayPushDispatchRequest) {
		pushMu.Lock()
		captured = append(captured, req)
		pushMu.Unlock()
	})

	st, mgr, _ := mustOpenConnectManager(t, "Desktop-Owner", relayHTTP.URL, nil, nil)
	waitUntil(t, 5*time.Second, func() bool {
		return mgr.Status(ctx).RelayConnected
	}, "connected to relay for push test")

	selfHostID, _, _ := mgr.HostIdentity()

	coord := &stubSyncCoord{
		enabled:      true,
		selfHostID:   selfHostID,
		selfHostName: "Desktop-Owner",
		spaceID:      "space_push_1",
		heldLeases:   map[string]bool{},
	}
	mgr.SetSyncCoordinator(coord)

	// Pair 1 mobile device + 1 desktop_peer (intentionally give desktop_peer a PushToken to prove it NEVER gets pushes!).
	mobPub, _, _ := connectproto.GenerateEd25519Keypair()
	peerPub, _, _ := connectproto.GenerateEd25519Keypair()
	_ = st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:               "mob_push_1",
		DevicePubKey:     connectproto.EncodeB64(mobPub),
		Name:             "My Phone",
		Platform:         "ios",
		Role:             PeerRoleMobile,
		PushToken:        "ExpoToken[mobile-1]",
		PushChannel:      "apns",
		NotifyCheckpoint: true,
		NotifyDone:       true,
		NotifyCodeReview: true,
	})
	_ = st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:               "peer_no_push",
		DevicePubKey:     connectproto.EncodeB64(peerPub),
		Name:             "Other Desktop",
		Platform:         "desktop",
		Role:             PeerRoleDesktopPeer,
		SpaceID:          "space_push_1",
		HostID:           "other_desktop_host",
		PushToken:        "ShouldNeverReceivePush",
		PushChannel:      "apns",
		NotifyCheckpoint: true,
		NotifyDone:       true,
		NotifyCodeReview: true,
	})

	// Seed tasks:
	// 1) Task owned by another host -> execution pushes MUST be suppressed!
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "t_remote_owned",
		SyncKey:     "yunxiao:org1:REQ-REMOTE",
		Source:      domain.SourceYunxiao,
		Title:       "远端正在跑的任务",
		Status:      domain.StatusRunning,
		OwnerHostID: "other_desktop_host",
	})
	// 2) Task owned by self host -> execution pushes MUST be sent with SpaceID & SyncKey!
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "t_self_owned",
		SyncKey:     "yunxiao:org1:REQ-SELF",
		Source:      domain.SourceYunxiao,
		Title:       "本机正在跑的任务",
		Status:      domain.StatusReview,
		OwnerHostID: selfHostID,
	})
	// 3) Incoming DingTalk task
	_ = st.SaveTask(ctx, domain.Task{
		ID:      "t_dt_in",
		SyncKey: "dingtalk:msg:1001",
		Source:  domain.SourceDingTalkDida,
		Title:   "钉钉新任务",
		Status:  domain.StatusInbox,
	})

	// A. Non-owner host suppresses task_done & checkpoint pushes
	mgr.DispatchPushEvent(ctx, "task_done", "task", "t_remote_owned", "Done", "Should be suppressed")
	mgr.DispatchPushEvent(ctx, "checkpoint", "task", "t_remote_owned", "CP", "Should be suppressed")
	// B. Non-lease holder suppresses external task_incoming push
	mgr.DispatchPushEvent(ctx, "task_incoming", "task", "t_dt_in", "Incoming", "Should be suppressed")
	time.Sleep(150 * time.Millisecond)

	pushMu.Lock()
	if len(captured) != 0 {
		t.Fatalf("expected 0 pushes for non-owner/non-lease-holder, got %+v", captured)
	}
	pushMu.Unlock()

	// C. Owner host dispatches task_done with SpaceID + SyncKey, ONLY to mobile device (never desktop_peer!)
	mgr.DispatchPushEvent(ctx, "task_done", "task", "t_self_owned", "待验收 · 本机任务", "已完成单测")
	waitUntil(t, 3*time.Second, func() bool {
		pushMu.Lock()
		defer pushMu.Unlock()
		return len(captured) == 1
	}, "owner host push received")

	pushMu.Lock()
	p0 := captured[0]
	pushMu.Unlock()
	if p0.DeviceID != "mob_push_1" {
		t.Fatalf("expected push only to mobile device mob_push_1, got %s", p0.DeviceID)
	}
	if p0.SpaceID != "space_push_1" || p0.SyncKey != "yunxiao:org1:REQ-SELF" {
		t.Fatalf("expected SpaceID=space_push_1 and SyncKey=yunxiao:org1:REQ-SELF, got space=%q syncKey=%q", p0.SpaceID, p0.SyncKey)
	}

	// D. When self holds worker:dingtalk_intake lease, task_incoming push IS sent with SpaceID & SyncKey!
	coord.mu.Lock()
	coord.heldLeases["worker:dingtalk_intake"] = true
	coord.mu.Unlock()
	mgr.DispatchPushEvent(ctx, "task_incoming", "task", "t_dt_in", "钉钉新待办", "请排查接口")
	waitUntil(t, 3*time.Second, func() bool {
		pushMu.Lock()
		defer pushMu.Unlock()
		return len(captured) == 2
	}, "intake lease holder push received")

	pushMu.Lock()
	defer pushMu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("expected exactly 2 pushes (never desktop_peer), got %d: %+v", len(captured), captured)
	}
	if captured[1].DeviceID != "mob_push_1" || captured[1].SpaceID != "space_push_1" || captured[1].SyncKey != "dingtalk:msg:1001" {
		t.Fatalf("unexpected incoming push payload: %+v", captured[1])
	}
}

func TestPeerClientE2EEHandshakeAndPushHotOpsToPeers(t *testing.T) {
	ctx := context.Background()

	// Boot two real live Desktop Connect Managers: Desktop A (receiver) and Desktop B (sender).
	var screenRequested string
	_, mgrA, _ := mustOpenConnectManager(t, "Desktop-A", "", func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action == "getTaskScreen" {
			var p map[string]string
			_ = json.Unmarshal(raw, &p)
			screenRequested = p["taskId"]
			return map[string]any{"taskId": p["taskId"], "screen": "live-terminal-output-from-A"}, nil
		}
		if action == "replyCheckpoint" {
			return map[string]any{"ok": true, "replied": true}, nil
		}
		return map[string]any{"ok": true}, nil
	}, nil)

	_, mgrB, _ := mustOpenConnectManager(t, "Desktop-B", "", nil, nil)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, hostBPriv := mgrB.HostIdentity()

	coordA := &stubSyncCoord{
		enabled:      true,
		selfHostID:   hostAID,
		selfHostName: "Desktop-A",
		spaceID:      "space_lan_hot",
	}
	mgrA.SetSyncCoordinator(coordA)

	coordB := &stubSyncCoord{
		enabled:      true,
		selfHostID:   hostBID,
		selfHostName: "Desktop-B",
		spaceID:      "space_lan_hot",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_lan_hot",
			HostID:      hostBID,
			HostName:    "Desktop-B",
			GroupEpoch:  1,
			MailboxKind: domain.SyncMailboxRelay,
			Peers: []domain.SyncPeerProfile{
				{
					HostID:        hostAID,
					HostName:      "Desktop-A",
					Role:          domain.SyncRoleDesktopAdmin,
					Online:        true,
					ConnectRoutes: []string{mgrA.LocalBridgeURL()},
					LastHeartbeat: time.Now().UTC(),
				},
			},
		},
	}
	mgrB.SetSyncCoordinator(coordB)

	// Mutual auto-trust via SyncSpaceMembers on both desktops!
	group := domain.SyncSpaceGroup{
		SpaceID: "space_lan_hot",
		Epoch:   1,
		Members: []domain.SyncGroupMember{
			{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
			{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		},
	}
	mgrA.SyncSpaceMembers(ctx, group)
	mgrB.SyncSpaceMembers(ctx, group)

	// 1. Direct PeerClient E2EE handshake + peer.pushHotOps + mobile.getTaskScreen + mobile.replyCheckpoint + forbidden check!
	pc := NewPeerClient(hostBPub, hostBPriv, nil)
	targetA := PeerTarget{
		HostID:     hostAID,
		HostPubKey: connectproto.EncodeB64(hostAPub),
		Routes:     []string{"https://unreachable.example/h/" + hostAID, mgrA.LocalBridgeURL()}, // verifies LAN/loopback prioritized over Relay!
	}

	applied, err := pc.PushHotOps(ctx, targetA, []domain.SyncOp{
		{OpID: "hot_1", HLC: "200-0-" + hostBID, HostID: hostBID, EntityType: "task", EntityKey: "local:t1", Field: "title", OpKind: "set", ValueJSON: `"LAN热同步"`},
		{OpID: "hot_2", HLC: "200-1-" + hostBID, HostID: hostBID, EntityType: "task", EntityKey: "local:t1", Field: "priority", OpKind: "set", ValueJSON: `5`},
	})
	if err != nil || applied != 2 {
		t.Fatalf("PeerClient.PushHotOps failed: applied=%d err=%v", applied, err)
	}

	scrResp, err := pc.GetTaskScreen(ctx, targetA, "task_live_42")
	if err != nil || !scrResp.OK || screenRequested != "task_live_42" {
		t.Fatalf("PeerClient.GetTaskScreen failed: resp=%+v err=%v req=%q", scrResp, err, screenRequested)
	}

	cpResp, err := pc.ReplyCheckpoint(ctx, targetA, map[string]any{"taskId": "task_live_42", "decision": "approve"}, "req_cp_1")
	if err != nil || !cpResp.OK {
		t.Fatalf("PeerClient.ReplyCheckpoint failed: resp=%+v err=%v", cpResp, err)
	}

	forbResp, forbStatus, err := pc.CallRPC(ctx, targetA, "saveSettings", map[string]any{"hacked": true}, "")
	if err != nil || forbStatus != http.StatusForbidden || forbResp.OK || forbResp.Code != "forbidden_rpc" {
		t.Fatalf("expected 403 forbidden_rpc via PeerClient on saveSettings, got status=%d resp=%+v err=%v", forbStatus, forbResp, err)
	}

	// 2. Manager.PushHotOpsToPeers pushes ops from Desktop B -> Desktop A end-to-end!
	mgrB.PushHotOpsToPeers(ctx, []domain.SyncOp{
		{OpID: "hot_3", HLC: "201-0-" + hostBID, HostID: hostBID, EntityType: "task", EntityKey: "local:t2", Field: "title", OpKind: "set", ValueJSON: `"via PushHotOpsToPeers"`},
	})

	coordA.mu.Lock()
	gotOps := append([]domain.SyncOp(nil), coordA.ingestedOps...)
	coordA.mu.Unlock()
	if len(gotOps) != 3 || gotOps[2].OpID != "hot_3" {
		t.Fatalf("expected 3 total hot ops received by Desktop A (2 direct + 1 PushHotOpsToPeers), got %d: %+v", len(gotOps), gotOps)
	}

	// 3. PeerClient.Close() clears cached sessions and Manager.stopServices() invokes it cleanly.
	mgrB.peerClientMu.Lock()
	mgrPC := mgrB.peerClient
	mgrB.peerClientMu.Unlock()
	if mgrPC == nil {
		t.Fatalf("expected mgrB.peerClient to be initialized after PushHotOpsToPeers")
	}
	mgrPC.mu.Lock()
	cachedBefore := len(mgrPC.sessions)
	mgrPC.mu.Unlock()
	if cachedBefore == 0 {
		t.Fatalf("expected cached peer session before stopServices")
	}
	mgrB.stopServices()
	mgrPC.mu.Lock()
	cachedAfter := len(mgrPC.sessions)
	mgrPC.mu.Unlock()
	if cachedAfter != 0 {
		t.Fatalf("expected stopServices to invoke PeerClient.Close() and clear cached sessions, got %d", cachedAfter)
	}
	mgrB.peerClientMu.Lock()
	if mgrB.peerClient != nil {
		mgrB.peerClientMu.Unlock()
		t.Fatalf("expected mgrB.peerClient to be cleared on stopServices")
	}
	mgrB.peerClientMu.Unlock()
}

func TestStatusOnlineDevicesExcludesDesktopPeers(t *testing.T) {
	ctx := context.Background()
	st, mgr, _ := mustOpenConnectManager(t, "Status-PC", "", nil, nil)
	hostID, hostPub, _ := mgr.HostIdentity()
	baseURL := mgr.LocalBridgeURL()

	// 1. Handshake one desktop_peer session and mark it connected -> OnlineDevices must stay 0.
	peerPub, peerPriv, _ := connectproto.GenerateEd25519Keypair()
	peerPubB64 := connectproto.EncodeB64(peerPub)
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_online_1",
		DevicePubKey: peerPubB64,
		Name:         "Desktop-Peer",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_online",
		HostID:       connectproto.DeriveHostID(peerPub),
	}); err != nil {
		t.Fatalf("UpsertPairedPeer desktop_peer: %v", err)
	}
	code, _, _, _ := directHandshake(t, baseURL, hostID, hostPub, peerPub, peerPriv)
	if code != http.StatusOK {
		t.Fatalf("desktop_peer handshake failed: %d", code)
	}

	mgr.mu.RLock()
	for _, s := range mgr.sessions {
		if s.devicePubKey == peerPubB64 {
			s.mu.Lock()
			s.connected = true
			s.mu.Unlock()
		}
	}
	mgr.mu.RUnlock()

	if got := mgr.Status(ctx).OnlineDevices; got != 0 {
		t.Fatalf("expected OnlineDevices=0 when only desktop_peer is connected, got %d", got)
	}

	// 2. Connect one explicit mobile session + one legacy empty-role session -> OnlineDevices must be 2 (excluding desktop_peer).
	mobPub, mobPriv, _ := connectproto.GenerateEd25519Keypair()
	mobPubB64 := connectproto.EncodeB64(mobPub)
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_online_1",
		DevicePubKey: mobPubB64,
		Name:         "iPhone",
		Platform:     "ios",
		Role:         PeerRoleMobile,
	}); err != nil {
		t.Fatalf("UpsertPairedMobileDevice mobile: %v", err)
	}
	if code, _, _, _ := directHandshake(t, baseURL, hostID, hostPub, mobPub, mobPriv); code != http.StatusOK {
		t.Fatalf("mobile handshake failed: %d", code)
	}

	legPub, legPriv, _ := connectproto.GenerateEd25519Keypair()
	legPubB64 := connectproto.EncodeB64(legPub)
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_legacy_1",
		DevicePubKey: legPubB64,
		Name:         "Legacy-Phone",
		Platform:     "android",
		Role:         "", // legacy empty role
	}); err != nil {
		t.Fatalf("UpsertPairedMobileDevice legacy: %v", err)
	}
	if code, _, _, _ := directHandshake(t, baseURL, hostID, hostPub, legPub, legPriv); code != http.StatusOK {
		t.Fatalf("legacy mobile handshake failed: %d", code)
	}

	mgr.mu.RLock()
	for _, s := range mgr.sessions {
		if s.devicePubKey == mobPubB64 || s.devicePubKey == legPubB64 {
			if s.devicePubKey == legPubB64 {
				s.role = "" // explicitly verify empty legacy role on session struct is counted
			}
			s.mu.Lock()
			s.connected = true
			s.mu.Unlock()
		}
	}
	mgr.mu.RUnlock()

	if got := mgr.Status(ctx).OnlineDevices; got != 2 {
		t.Fatalf("expected OnlineDevices=2 (mobile + legacy empty role, excluding desktop_peer), got %d", got)
	}
}

func TestSyncSpaceMembersAuthorizesMobileClientAcrossHostsAndRevokes(t *testing.T) {
	ctx := context.Background()
	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	st, mgr, _ := mustOpenConnectManager(t, "Desktop-B", relayHTTP.URL, nil, nil)
	waitUntil(t, 5*time.Second, func() bool {
		return mgr.Status(ctx).RelayConnected
	}, "Desktop-B connected to relay")

	selfHostID, selfPub, _ := mgr.HostIdentity()
	selfPubB64 := connectproto.EncodeB64(selfPub)

	// Locally paired mobile device (SpaceID == "") must remain untouched across SyncSpaceMembers updates.
	localMobPub, _, _ := connectproto.GenerateEd25519Keypair()
	localMobPubB64 := connectproto.EncodeB64(localMobPub)
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "mob_local_keep",
		DevicePubKey: localMobPubB64,
		Name:         "Local iPad",
		Platform:     "ios",
		Role:         PeerRoleMobile,
	}); err != nil {
		t.Fatalf("seed local mobile: %v", err)
	}

	// Space-synced mobile_client originally paired on another desktop (Desktop-A).
	spaceMobPub, spaceMobPriv, _ := connectproto.GenerateEd25519Keypair()
	spaceMobPubB64 := connectproto.EncodeB64(spaceMobPub)

	group1 := domain.SyncSpaceGroup{
		SpaceID: "space_mob_auto",
		Epoch:   1,
		Members: []domain.SyncGroupMember{
			{HostID: selfHostID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: selfPubB64},
			{HostID: "mob_phone_1", HostName: "iPhone 16 Pro", Role: domain.SyncRoleMobileClient, PubKey: spaceMobPubB64},
		},
	}
	mgr.SyncSpaceMembers(ctx, group1)

	// 1. Mobile member is persisted with Role=PeerRoleMobile and SpaceID=space_mob_auto.
	dev, err := st.GetPairedMobileDeviceByPubKey(ctx, spaceMobPubB64)
	if err != nil || dev == nil {
		t.Fatalf("expected space mobile_client persisted in paired_mobile_devices, got %+v err=%v", dev, err)
	}
	if dev.Role != PeerRoleMobile || dev.SpaceID != "space_mob_auto" {
		t.Fatalf("unexpected space mobile metadata: %+v", dev)
	}

	// 2. Mobile can immediately handshake with Desktop-B WITHOUT QR scanning!
	code, hsMob, c2sMob, _ := directHandshake(t, mgr.LocalBridgeURL(), selfHostID, selfPub, spaceMobPub, spaceMobPriv)
	if code != http.StatusOK || hsMob.SessionID == "" {
		t.Fatalf("expected space mobile_client handshake 200 on Desktop-B, got %d", code)
	}

	// 3. Mobile is immediately authorized at Relay edge via syncStateToRelay!
	waitUntil(t, 3*time.Second, func() bool {
		rtReq, _ := http.NewRequest(http.MethodGet, relayHTTP.URL+"/v1/hosts/"+selfHostID+"/routes", nil)
		testEdgeSign(spaceMobPriv, spaceMobPubB64, selfHostID, time.Now().UnixMilli(), "edge-mob-"+fmt.Sprint(time.Now().UnixNano()), rtReq)
		resp, err := http.DefaultClient.Do(rtReq)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, "space mobile_client authorized at relay edge")

	// 4. Remove mobile_client from group.Members -> revoked immediately, session dropped, Relay rejects!
	group2 := domain.SyncSpaceGroup{
		SpaceID: "space_mob_auto",
		Epoch:   2,
		Members: []domain.SyncGroupMember{
			{HostID: selfHostID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: selfPubB64},
		},
	}
	mgr.SyncSpaceMembers(ctx, group2)

	if revoked, _ := st.GetPairedMobileDeviceByPubKey(ctx, spaceMobPubB64); revoked != nil {
		t.Fatalf("expected removed space mobile_client deleted, got %+v", revoked)
	}
	if kept, _ := st.GetPairedMobileDeviceByPubKey(ctx, localMobPubB64); kept == nil {
		t.Fatalf("expected locally paired mobile without SpaceID to remain intact")
	}

	// Dropped active session returns 401.
	pRaw, _ := json.Marshal(map[string]any{})
	plain, _ := json.Marshal(connectproto.MobileRPCRequest{Action: "mobile.getSyncSpace", Payload: pRaw})
	nonce, _ := connectproto.RandomNonce96()
	tsMs := time.Now().UnixMilli()
	ct, _ := connectproto.EncryptAESGCM(c2sMob, nonce, plain, []byte(fmt.Sprintf("%s|%d", hsMob.SessionID, tsMs)))
	eb, _ := json.Marshal(connectproto.EncryptedHTTPEnvelope{
		SessionID:     hsMob.SessionID,
		TsMs:          tsMs,
		NonceB64:      connectproto.EncodeB64(nonce),
		CiphertextB64: connectproto.EncodeB64(ct),
	})
	revReq, _ := http.NewRequest(http.MethodPost, mgr.LocalBridgeURL()+"/api/rpc", bytes.NewReader(eb))
	revReq.Header.Set("Content-Type", "application/json")
	revReq.Header.Set("Authorization", "Bearer "+hsMob.Token)
	revResp, err := http.DefaultClient.Do(revReq)
	if err != nil {
		t.Fatalf("revoked mobile rpc call: %v", err)
	}
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked mobile session, got %d", revResp.StatusCode)
	}

	waitUntil(t, 3*time.Second, func() bool {
		rtReq, _ := http.NewRequest(http.MethodGet, relayHTTP.URL+"/v1/hosts/"+selfHostID+"/routes", nil)
		testEdgeSign(spaceMobPriv, spaceMobPubB64, selfHostID, time.Now().UnixMilli(), "edge-mob-rev-"+fmt.Sprint(time.Now().UnixNano()), rtReq)
		resp, err := http.DefaultClient.Do(rtReq)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusForbidden
	}, "revoked space mobile_client rejected at relay edge")
}

func TestMobileSyncPeerInfoRouteCandidatesAndOnMobileDevicePaired(t *testing.T) {
	ctx := context.Background()
	st, mgr, _ := mustOpenConnectManager(t, "Desktop-Main", "https://relay.example.com", nil, nil)
	_, _ = st.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
		sc := cfg.EffectiveSyncConfig()
		sc.RelayURL = "https://relay.example.com"
		cfg.Sync = &sc
		return nil
	})
	hostID, hostPub, _ := mgr.HostIdentity()
	baseURL := mgr.LocalBridgeURL()

	// Verify LocalRouteCandidates & LocalRouteURLs return structured candidates including relay fallback.
	cands := mgr.LocalRouteCandidates()
	urls := mgr.LocalRouteURLs()
	if len(cands) == 0 || len(cands) != len(urls) {
		t.Fatalf("expected non-empty matching LocalRouteCandidates (%d) and LocalRouteURLs (%d)", len(cands), len(urls))
	}
	hasLocalRelay := false
	for _, c := range cands {
		if c.Kind == connectproto.RouteRelay && c.BaseURL == "https://relay.example.com/h/"+hostID && c.Priority == 3 {
			hasLocalRelay = true
		}
	}
	if !hasLocalRelay {
		t.Fatalf("expected relay route candidate in LocalRouteCandidates, got %+v", cands)
	}

	coord := &stubSyncCoord{
		enabled:      true,
		selfHostID:   hostID,
		selfHostName: "Desktop-Main",
		spaceID:      "space_routes",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_routes",
			HostID:      hostID,
			HostName:    "Desktop-Main",
			GroupEpoch:  1,
			MailboxKind: domain.SyncMailboxRelay,
			Members: []domain.SyncGroupMember{
				{HostID: hostID, HostName: "Desktop-Main", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostPub)},
				{HostID: "host_office", HostName: "Office-PC", Role: domain.SyncRoleDesktopAdmin, PubKey: "pub_office"},
			},
			Peers: []domain.SyncPeerProfile{
				{
					HostID:        "host_office",
					HostName:      "Office-PC",
					Role:          domain.SyncRoleDesktopAdmin,
					Online:        true,
					ConnectRoutes: []string{"http://100.64.0.9:19876", "http://192.168.1.50:19876"},
					LastHeartbeat: time.Now().UTC(),
				},
			},
		},
	}
	mgr.SetSyncCoordinator(coord)

	// Test SetOnMobileDevicePaired fires on /pair approval!
	var pairedMu sync.Mutex
	var pairedDevs []domain.PairedMobileDevice
	mgr.SetOnMobileDevicePaired(func(_ context.Context, dev domain.PairedMobileDevice) {
		pairedMu.Lock()
		pairedDevs = append(pairedDevs, dev)
		pairedMu.Unlock()
	})

	sess, err := mgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	const prefix = "starhelm://pair?v=1&d="
	rawQR, err := connectproto.DecodeB64(sess.PairURI[len(prefix):])
	if err != nil {
		t.Fatalf("DecodeB64 QR: %v", err)
	}
	var qr connectproto.QRPairingPayload
	if err := json.Unmarshal(rawQR, &qr); err != nil {
		t.Fatalf("Unmarshal QR: %v", err)
	}
	hostPairXPub, err := connectproto.DecodeB64(qr.PairX25519Pub)
	if err != nil {
		t.Fatalf("DecodeB64 PairX25519Pub: %v", err)
	}

	mobPub, mobPriv, _ := connectproto.GenerateEd25519Keypair()
	mobPubB64 := connectproto.EncodeB64(mobPub)
	mobXPriv, _ := connectproto.GenerateX25519Keypair()
	mobXPubB64 := connectproto.EncodeB64(mobXPriv.PublicKey().Bytes())
	tsMs := time.Now().UnixMilli()
	nonceStr := "pair-nonce-cb-1"
	sigMsg := []byte(fmt.Sprintf("starhelm-pair-v1|%s|%s|%s|%s|%d|%s", qr.HostID, qr.PairCode, mobPubB64, mobXPubB64, tsMs, nonceStr))
	bodyBytes, _ := json.Marshal(connectproto.PairRequestBody{
		PairCode:      qr.PairCode,
		DeviceName:    "Pixel 9",
		Platform:      "android",
		DevicePubKey:  mobPubB64,
		ClientXPubB64: mobXPubB64,
		TsMs:          tsMs,
		Nonce:         nonceStr,
		SignatureB64:  connectproto.EncodeB64(ed25519.Sign(mobPriv, sigMsg)),
	})
	encX, nonceB64, ctB64, err := connectproto.EncryptPairPayload(hostPairXPub, qr.HostID, bodyBytes)
	if err != nil {
		t.Fatalf("EncryptPairPayload: %v", err)
	}
	envBytes, _ := json.Marshal(connectproto.PairRequestEnvelope{
		HostID:        qr.HostID,
		DevicePubKey:  mobPubB64,
		ClientXPubB64: encX,
		NonceB64:      nonceB64,
		CiphertextB64: ctB64,
	})
	pairResp, err := http.Post(baseURL+"/pair", "application/json", bytes.NewReader(envBytes))
	if err != nil {
		t.Fatalf("POST /pair: %v", err)
	}
	pairResp.Body.Close()
	if pairResp.StatusCode != http.StatusOK {
		t.Fatalf("expected /pair 200, got %d", pairResp.StatusCode)
	}
	pairedMu.Lock()
	gotPaired := append([]domain.PairedMobileDevice(nil), pairedDevs...)
	pairedMu.Unlock()
	if len(gotPaired) != 1 || gotPaired[0].DevicePubKey != mobPubB64 || gotPaired[0].Name != "Pixel 9" {
		t.Fatalf("expected OnMobileDevicePaired invoked with Pixel 9, got %+v", gotPaired)
	}

	// Verify mobile.getSyncSpace returns structured []connectproto.RouteCandidate for peers!
	_, hsMob, c2sMob, s2cMob := directHandshake(t, baseURL, hostID, hostPub, mobPub, mobPriv)
	code, spResp := directCallRPC(t, baseURL, hsMob, c2sMob, s2cMob, "mobile.getSyncSpace", map[string]any{})
	if code != http.StatusOK || !spResp.OK {
		t.Fatalf("mobile.getSyncSpace failed: %d %+v", code, spResp)
	}
	dataMap := spResp.Data.(map[string]any)
	rawSS, _ := json.Marshal(dataMap["syncSpace"])
	var ss MobileSyncSpaceInfo
	if err := json.Unmarshal(rawSS, &ss); err != nil {
		t.Fatalf("unmarshal MobileSyncSpaceInfo: %v", err)
	}
	var officePeer *MobileSyncPeerInfo
	for i := range ss.Peers {
		if ss.Peers[i].HostID == "host_office" {
			officePeer = &ss.Peers[i]
		}
	}
	if officePeer == nil {
		t.Fatalf("expected host_office in syncSpace.Peers, got %+v", ss.Peers)
	}
	if len(officePeer.Routes) != 3 {
		t.Fatalf("expected 3 structured RouteCandidates (lan, tailscale, fallback relay), got %+v", officePeer.Routes)
	}
	if officePeer.Routes[0].Kind != connectproto.RouteLAN || officePeer.Routes[0].BaseURL != "http://192.168.1.50:19876" || officePeer.Routes[0].Priority != 1 {
		t.Fatalf("expected LAN priority 1 first, got %+v", officePeer.Routes[0])
	}
	if officePeer.Routes[1].Kind != connectproto.RouteTailscale || officePeer.Routes[1].BaseURL != "http://100.64.0.9:19876" || officePeer.Routes[1].Priority != 2 {
		t.Fatalf("expected Tailscale priority 2 second, got %+v", officePeer.Routes[1])
	}
	if officePeer.Routes[2].Kind != connectproto.RouteRelay || officePeer.Routes[2].BaseURL != "https://relay.example.com/h/host_office" || officePeer.Routes[2].Priority != 3 {
		t.Fatalf("expected fallback Relay priority 3 third, got %+v", officePeer.Routes[2])
	}
	_ = st
}
