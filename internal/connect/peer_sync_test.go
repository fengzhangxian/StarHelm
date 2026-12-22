package connect

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	var coord *stubSyncCoord
	var handoffRoutedViaRPC bool

	st, mgr, _ := mustOpenConnectManager(t, "Desktop-Host", "", func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action == "dispatch" {
			_ = json.Unmarshal(raw, &capturedDispatch)
			return map[string]any{"ok": true}, nil
		}
		if action == "cancelCurrentTurn" {
			return map[string]any{"ok": true}, nil
		}
		if action == "handoffTaskToLocal" {
			handoffRoutedViaRPC = true
			var p struct {
				TaskID string `json:"taskId"`
			}
			_ = json.Unmarshal(raw, &p)
			wt, hc, err := coord.HandoffTaskToLocal(ctx, p.TaskID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"worktreePath": wt, "handoffContext": hc}, nil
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

	coord = &stubSyncCoord{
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
	if !handoffRoutedViaRPC || len(coord.handoffCalledTasks) != 1 || coord.handoffCalledTasks[0] != "t_local_1" {
		t.Fatalf("expected mobile.handoffTask to route via handoffTaskToLocal RPC for t_local_1, routed=%v called=%+v", handoffRoutedViaRPC, coord.handoffCalledTasks)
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

func TestPeerRemoteLiveOutputAndSyncKeyResolutionAndErrors(t *testing.T) {
	ctx := context.Background()

	type recordedCall struct {
		Action  string
		TaskID  string
		TaskIDs []string
		Text    string
	}
	var callsMu sync.Mutex
	var calls []recordedCall

	stA, mgrA, _ := mustOpenConnectManager(t, "Desktop-A", "", func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		var p struct {
			TaskID  string   `json:"taskId"`
			TaskIDs []string `json:"taskIds"`
			Text    string   `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		callsMu.Lock()
		calls = append(calls, recordedCall{
			Action:  action,
			TaskID:  p.TaskID,
			TaskIDs: append([]string(nil), p.TaskIDs...),
			Text:    p.Text,
		})
		callsMu.Unlock()

		switch action {
		case "getTaskScreen":
			return map[string]any{"taskId": p.TaskID, "screen": "HOST-A-LIVE-SCREEN:" + p.TaskID, "seq": 7, "live": true}, nil
		case "sendTerminalInput":
			return map[string]any{"ok": true, "screen": "HOST-A-AFTER-INPUT:" + p.Text}, nil
		case "adviseCheckpoint":
			return map[string]any{"recommended": "approve", "taskId": p.TaskID}, nil
		default:
			return map[string]any{"ok": true, "taskId": p.TaskID}, nil
		}
	}, nil)

	_, mgrB, _ := mustOpenConnectManager(t, "Desktop-B", "", nil, nil)

	// Seed Host A with the canonical task under Host A's local ID AND an unrelated colliding ID
	// matching Host B's local ID, proving syncKey resolution always targets the exact canonical task!
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "task_on_A_real",
		SyncKey:   "yunxiao:org1:SHARED-42",
		Source:    domain.SourceYunxiao,
		Title:     "Shared Cross-PC Task",
		Status:    domain.StatusRunning,
		StationID: domain.StationClaude,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host A canonical task: %v", err)
	}
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "task_on_B_local",
		SyncKey:   "local:unrelated-task-on-A",
		Source:    domain.SourceLocal,
		Title:     "Unrelated Local Task on A",
		Status:    domain.StatusInbox,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host A colliding ID task: %v", err)
	}

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, hostBPriv := mgrB.HostIdentity()

	coordA := &stubSyncCoord{
		enabled:      true,
		selfHostID:   hostAID,
		selfHostName: "Desktop-A",
		spaceID:      "space_remote_ctrl",
	}
	mgrA.SetSyncCoordinator(coordA)

	connOn := true
	coordB := &stubSyncCoord{
		enabled:      true,
		selfHostID:   hostBID,
		selfHostName: "Desktop-B",
		spaceID:      "space_remote_ctrl",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_remote_ctrl",
			HostID:      hostBID,
			HostName:    "Desktop-B",
			GroupEpoch:  1,
			MailboxKind: domain.SyncMailboxRelay,
			Members: []domain.SyncGroupMember{
				{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
				{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
			},
			Peers: []domain.SyncPeerProfile{
				{
					HostID:         hostAID,
					HostName:       "Desktop-A",
					Role:           domain.SyncRoleDesktopAdmin,
					Online:         true,
					ConnectEnabled: &connOn,
					ConnectRoutes:  []string{mgrA.LocalBridgeURL()},
					LastHeartbeat:  time.Now().UTC(),
				},
			},
		},
	}
	mgrB.SetSyncCoordinator(coordB)

	group := domain.SyncSpaceGroup{
		SpaceID: "space_remote_ctrl",
		Epoch:   1,
		Members: []domain.SyncGroupMember{
			{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
			{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		},
	}
	mgrA.SyncSpaceMembers(ctx, group)
	mgrB.SyncSpaceMembers(ctx, group)

	// 1. Direct PeerClient.GetTaskScreen with Host B's local ID + shared syncKey resolves to task_on_A_real!
	pc := NewPeerClient(hostBPub, hostBPriv, nil)
	targetA := PeerTarget{
		HostID:     hostAID,
		HostPubKey: connectproto.EncodeB64(hostAPub),
		Routes:     []string{mgrA.LocalBridgeURL()},
	}
	scrResp, err := pc.GetTaskScreen(ctx, targetA, "task_on_B_local", "yunxiao:org1:SHARED-42")
	if err != nil || !scrResp.OK {
		t.Fatalf("PeerClient.GetTaskScreen failed: resp=%+v err=%v", scrResp, err)
	}
	scrMap := scrResp.Data.(map[string]any)
	if scrMap["screen"] != "HOST-A-LIVE-SCREEN:task_on_A_real" {
		t.Fatalf("expected Host A live screen resolved via syncKey, got %+v", scrMap)
	}

	// 2. Manager.CallPeerAction round-trips across all in-place remote control actions using Host B's local ID + syncKey!
	steerResp, err := mgrB.CallPeerAction(ctx, hostAID, "mobile.sendSteer", map[string]any{
		"taskId":  "task_on_B_local",
		"syncKey": "yunxiao:org1:SHARED-42",
		"text":    "请补充单元测试",
	}, "req-steer-1")
	if err != nil || !steerResp.OK {
		t.Fatalf("CallPeerAction(mobile.sendSteer) failed: resp=%+v err=%v", steerResp, err)
	}

	cpResp, err := mgrB.CallPeerAction(ctx, hostAID, "mobile.replyCheckpoint", map[string]any{
		"taskId":  "task_on_B_local",
		"syncKey": "yunxiao:org1:SHARED-42",
		"answer":  "继续执行",
	}, "req-cp-1")
	if err != nil || !cpResp.OK {
		t.Fatalf("CallPeerAction(mobile.replyCheckpoint) failed: resp=%+v err=%v", cpResp, err)
	}

	termResp, err := mgrB.CallPeerAction(ctx, hostAID, "mobile.sendTerminalInput", map[string]any{
		"taskId":  "task_on_B_local",
		"syncKey": "yunxiao:org1:SHARED-42",
		"text":    "go test ./...",
		"enter":   true,
	}, "req-term-1")
	if err != nil || !termResp.OK {
		t.Fatalf("CallPeerAction(mobile.sendTerminalInput) failed: resp=%+v err=%v", termResp, err)
	}
	if termMap, ok := termResp.Data.(map[string]any); !ok || termMap["screen"] != "HOST-A-AFTER-INPUT:go test ./..." {
		t.Fatalf("unexpected sendTerminalInput response: %+v", termResp.Data)
	}

	dispResp, err := mgrB.CallPeerAction(ctx, hostAID, "mobile.dispatchTask", map[string]any{
		"taskIds":   []string{"task_on_B_local"},
		"syncKeys":  []string{"yunxiao:org1:SHARED-42"},
		"stationId": "claude",
	}, "req-disp-1")
	if err != nil || !dispResp.OK {
		t.Fatalf("CallPeerAction(mobile.dispatchTask) failed: resp=%+v err=%v", dispResp, err)
	}

	callsMu.Lock()
	gotCalls := append([]recordedCall(nil), calls...)
	callsMu.Unlock()
	if len(gotCalls) != 5 {
		t.Fatalf("expected 5 recorded calls on Host A, got %d: %+v", len(gotCalls), gotCalls)
	}
	for i, wantAct := range []string{"getTaskScreen", "sendSteer", "replyCheckpoint", "sendTerminalInput"} {
		if gotCalls[i].Action != wantAct || gotCalls[i].TaskID != "task_on_A_real" {
			t.Fatalf("call[%d]: expected action=%s taskId=task_on_A_real, got %+v", i, wantAct, gotCalls[i])
		}
	}
	if gotCalls[4].Action != "dispatch" || len(gotCalls[4].TaskIDs) != 1 || gotCalls[4].TaskIDs[0] != "task_on_A_real" {
		t.Fatalf("call[4]: expected dispatch with taskIds=[task_on_A_real], got %+v", gotCalls[4])
	}

	// 3. Calling self or empty targetHostID returns ErrPeerTargetIsSelf.
	if _, err := mgrB.CallPeerAction(ctx, "", "mobile.getTaskScreen", map[string]any{"taskId": "x"}, ""); !errors.Is(err, ErrPeerTargetIsSelf) {
		t.Fatalf("expected ErrPeerTargetIsSelf for empty targetHostID, got %v", err)
	}
	if _, err := mgrB.CallPeerAction(ctx, hostBID, "mobile.getTaskScreen", map[string]any{"taskId": "x"}, ""); !errors.Is(err, ErrPeerTargetIsSelf) {
		t.Fatalf("expected ErrPeerTargetIsSelf for self hostID, got %v", err)
	}

	// 4. Crisp Chinese error when Host A has ConnectEnabled = false.
	connOff := false
	coordB.mu.Lock()
	coordB.status.Peers[0].ConnectEnabled = &connOff
	coordB.mu.Unlock()
	_, err = mgrB.CallPeerAction(ctx, hostAID, "mobile.sendSteer", map[string]any{"taskId": "task_on_B_local"}, "")
	if err == nil {
		t.Fatalf("expected error when Host A has ConnectEnabled=false")
	}
	var unreachErr *PeerUnreachableError
	if !errors.As(err, &unreachErr) || unreachErr.Reason != "connect_disabled" {
		t.Fatalf("expected PeerUnreachableError(connect_disabled), got %T %v", err, err)
	}
	if !strings.Contains(err.Error(), "Desktop-A") || !strings.Contains(err.Error(), "接管到本机") {
		t.Fatalf("expected human-friendly Chinese error mentioning Desktop-A and 接管到本机, got: %s", err.Error())
	}

	// 5. Crisp Chinese error when Host A is offline.
	coordB.mu.Lock()
	coordB.status.Peers[0].ConnectEnabled = &connOn
	coordB.status.Peers[0].Online = false
	coordB.mu.Unlock()
	_, err = mgrB.CallPeerAction(ctx, hostAID, "mobile.getTaskScreen", map[string]any{"taskId": "task_on_B_local"}, "")
	if err == nil {
		t.Fatalf("expected error when Host A is offline")
	}
	if !errors.As(err, &unreachErr) || unreachErr.Reason != "offline" {
		t.Fatalf("expected PeerUnreachableError(offline), got %T %v", err, err)
	}
	if !strings.Contains(err.Error(), "Desktop-A") || !strings.Contains(err.Error(), "接管到本机") {
		t.Fatalf("expected human-friendly Chinese offline error, got: %s", err.Error())
	}
}

func TestPeerSyncKeyCollisionRejectedAndMobileCannotInvokePeerRPCs(t *testing.T) {
	ctx := context.Background()

	var calledTaskID string
	stA, mgrA, _ := mustOpenConnectManager(t, "Desktop-A", "", func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		var p struct {
			TaskID string `json:"taskId"`
		}
		_ = json.Unmarshal(raw, &p)
		calledTaskID = p.TaskID
		if strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("taskId 不能为空")
		}
		return map[string]any{"ok": true, "taskId": p.TaskID}, nil
	}, nil)

	// Host A has an unrelated local task whose ID happens to collide with Host B's local taskId,
	// with a DIFFERENT syncKey!
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "shared_colliding_id",
		SyncKey:   "local:unrelated-on-A",
		Source:    domain.SourceLocal,
		Title:     "Unrelated Local Task on A",
		Status:    domain.StatusRunning,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// Sending a different syncKey MUST reject the colliding local ID instead of mutating Host A's unrelated task!
	resp := mgrA.executePeerRPC(ctx, "peer_pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action:  "mobile.sendSteer",
		Payload: json.RawMessage(`{"taskId":"shared_colliding_id","syncKey":"yunxiao:org1:NONEXISTENT","text":"do not touch unrelated"}`),
	})
	if resp.OK || calledTaskID != "" {
		t.Fatalf("expected collision rejection (empty resolved taskId & error), got resp=%+v calledTaskID=%q", resp, calledTaskID)
	}

	// Mobile role MUST be strictly forbidden from calling desktop_peer-only alert/push sync RPCs!
	for _, act := range []string{"peer.relayMobileAlert", "peer.syncMobilePush", "peer.listMobilePush"} {
		if IsPeerActionAllowed(PeerRoleMobile, act) {
			t.Fatalf("expected mobile role forbidden for %s", act)
		}
		if !IsPeerActionAllowed(PeerRoleDesktopPeer, act) {
			t.Fatalf("expected desktop_peer role allowed for %s", act)
		}
		forb := mgrA.executeMobileRPC(ctx, "mob_pub", connectproto.MobileRPCRequest{
			Action:  act,
			Payload: json.RawMessage(`{}`),
		})
		if forb.OK || forb.Code != "forbidden_rpc" {
			t.Fatalf("expected forbidden_rpc for mobile calling %s, got %+v", act, forb)
		}
	}
}

func TestCrossPCMobileAlertRelayWhenOriginConnectOffAndSingleFallbackPush(t *testing.T) {
	ctx := context.Background()

	// Capture offline webhook pushes received by either Desktop B or Desktop C.
	var pushMu sync.Mutex
	var capturedPushes []connectproto.RelayPushDispatchRequest
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req connectproto.RelayPushDispatchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			pushMu.Lock()
			capturedPushes = append(capturedPushes, req)
			pushMu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	// Boot Desktop B and Desktop C with Connect ON + webhook push configured.
	stB, mgrB, _ := mustOpenConnectManager(t, "Desktop-B", "", nil, nil)
	stC, mgrC, _ := mustOpenConnectManager(t, "Desktop-C", "", nil, nil)
	testWH, _ := relay.NewPushDispatcher(relay.PushConfig{AllowPrivateWebhooks: true})
	mgrB.webhook = testWH
	mgrC.webhook = testWH
	for _, st := range []*store.Store{stB, stC} {
		_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
			cc := s.EffectiveConnectConfig()
			cc.WebhookPushURL = whSrv.URL
			s.Connect = &cc
			return nil
		})
	}

	// Boot Desktop A with Connect OFF (simulating user only having Connect enabled on B/C, not on A!).
	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open A: %v", err)
	}
	defer stA.Close()
	_, _ = stA.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = false
		cc.HostName = "Desktop-A"
		s.Connect = &cc
		return nil
	})
	mgrA := NewManager(Options{Store: stA})
	defer mgrA.Close()
	if err := mgrA.ensureIdentity(ctx, domain.DefaultConnectConfig()); err != nil {
		t.Fatalf("mgrA.ensureIdentity: %v", err)
	}
	if mgrA.IsEnabled() {
		t.Fatalf("expected Desktop A Connect to be OFF")
	}

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, _ := mgrB.HostIdentity()
	hostCID, hostCPub, _ := mgrC.HostIdentity()

	mobPub, _, _ := ed25519.GenerateKey(nil)
	mobPubB64 := connectproto.EncodeB64(mobPub)
	mobHostID := connectproto.DeriveHostID(mobPub)

	connOn := true
	connOff := false
	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostCPub)},
		{HostID: mobHostID, HostName: "Phone-1", Role: domain.SyncRoleMobileClient, PubKey: mobPubB64},
	}
	peers := []domain.SyncPeerProfile{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOff, LastHeartbeat: time.Now().UTC()},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrB.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrC.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
	}
	mkCoord := func(hid, hname string) *stubSyncCoord {
		return &stubSyncCoord{
			enabled:      true,
			selfHostID:   hid,
			selfHostName: hname,
			spaceID:      "space_alert_relay",
			status: &domain.SyncStatus{
				Enabled:     true,
				SpaceID:     "space_alert_relay",
				HostID:      hid,
				HostName:    hname,
				GroupEpoch:  1,
				MailboxKind: domain.SyncMailboxRelay,
				Members:     members,
				Peers:       peers,
			},
		}
	}
	mgrA.SetSyncCoordinator(mkCoord(hostAID, "Desktop-A"))
	mgrB.SetSyncCoordinator(mkCoord(hostBID, "Desktop-B"))
	mgrC.SetSyncCoordinator(mkCoord(hostCID, "Desktop-C"))

	grp := domain.SyncSpaceGroup{SpaceID: "space_alert_relay", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)
	mgrC.SyncSpaceMembers(ctx, grp)

	// Seed shared task with different local IDs on A and B.
	_ = stA.SaveTask(ctx, domain.Task{
		ID: "task_A_1", SyncKey: "local:shared-cp-1", Source: domain.SourceLocal,
		Title: "高危操作确认", Status: domain.StatusNeedsMe, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_ = stB.SaveTask(ctx, domain.Task{
		ID: "task_B_local", SyncKey: "local:shared-cp-1", Source: domain.SourceLocal,
		Title: "高危操作确认", Status: domain.StatusNeedsMe, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_ = stC.SaveTask(ctx, domain.Task{
		ID: "task_C_local", SyncKey: "local:shared-cp-1", Source: domain.SourceLocal,
		Title: "高危操作确认", Status: domain.StatusNeedsMe, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})

	// Case 1: Mobile has an active WS session attached to Desktop B (while Desktop A has Connect OFF!).
	wsCh := make(chan connectproto.MobileWSEvent, 8)
	mgrB.mu.Lock()
	mgrB.sessions["mob_ws_sess_1"] = &mobileSession{
		sessionID:    "mob_ws_sess_1",
		deviceID:     "mob_" + mobHostID,
		devicePubKey: mobPubB64,
		role:         PeerRoleMobile,
		spaceID:      "space_alert_relay",
		wsSendCh:     wsCh,
		connected:    true,
		expiresAt:    time.Now().Add(time.Hour),
	}
	mgrB.mu.Unlock()

	mgrA.NotifyMobileEvent(ctx, "checkpoint:new", map[string]any{
		"taskId":   "task_A_1",
		"title":    "高危操作确认",
		"message":  "是否执行生产迁移？",
		"station":  "claude",
		"highRisk": true,
	})

	select {
	case ev := <-wsCh:
		if ev.Event != "checkpoint:new" {
			t.Fatalf("expected checkpoint:new on Desktop B mobile WS, got %+v", ev)
		}
		mp, ok := ev.Payload.(map[string]any)
		if !ok {
			t.Fatalf("expected map payload, got %T", ev.Payload)
		}
		if mp["taskId"] != "task_B_local" || mp["syncKey"] != "local:shared-cp-1" || mp["originHostId"] != hostAID || mp["originHostName"] != "Desktop-A" || mp["alertId"] == "" {
			t.Fatalf("unexpected relayed WS payload: %+v", mp)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for cross-PC relayed alert on Desktop B mobile WS")
	}

	// Give any stray push goroutines a brief moment, confirm ZERO offline pushes fired while WS was active!
	time.Sleep(150 * time.Millisecond)
	pushMu.Lock()
	wsPushes := len(capturedPushes)
	pushMu.Unlock()
	if wsPushes != 0 {
		t.Fatalf("expected 0 offline pushes when Desktop B had active mobile WS, got %d", wsPushes)
	}

	// Case 2: Disconnect mobile WS on B -> now BOTH B and C have mobilePushCount == 1, A has Connect OFF.
	// Desktop A emits task:done -> EXACTLY ONE peer (not both!) dispatches a single offline push!
	mgrB.mu.Lock()
	delete(mgrB.sessions, "mob_ws_sess_1")
	mgrB.mu.Unlock()

	mgrA.NotifyMobileEvent(ctx, "task:done", map[string]any{
		"taskId":  "task_A_1",
		"title":   "数据库迁移完成",
		"message": "全部测试通过",
		"station": "claude",
	})

	waitUntil(t, 4*time.Second, func() bool {
		pushMu.Lock()
		defer pushMu.Unlock()
		return len(capturedPushes) >= 1
	}, "single fallback offline push received")

	time.Sleep(200 * time.Millisecond)
	pushMu.Lock()
	gotPushes := append([]connectproto.RelayPushDispatchRequest(nil), capturedPushes...)
	pushMu.Unlock()
	if len(gotPushes) != 1 {
		t.Fatalf("expected EXACTLY 1 fallback offline push across B & C, got %d: %+v", len(gotPushes), gotPushes)
	}
	if gotPushes[0].HostID != hostAID || gotPushes[0].EventType != "task_done" || (gotPushes[0].TargetID != "task_B_local" && gotPushes[0].TargetID != "task_C_local") || !strings.Contains(gotPushes[0].Title, "数据库迁移完成") {
		t.Fatalf("unexpected fallback push metadata: %+v", gotPushes[0])
	}

	// Duplicate relayOfflinePushOnly with the same alertId must be deduplicated!
	dupPayload := PeerMobileAlertRequest{
		AlertID:              "dup_alert_fixed_99",
		Event:                "task:done",
		OriginHostID:         hostAID,
		OriginHostName:       "Desktop-A",
		TargetType:           "task",
		TargetID:             "task_A_1",
		SyncKey:              "local:shared-cp-1",
		SpaceID:              "space_alert_relay",
		Title:                "去重测试",
		RelayOfflinePushOnly: true,
	}
	rawDup, _ := json.Marshal(dupPayload)
	r1 := mgrB.executePeerRPC(ctx, connectproto.EncodeB64(hostAPub), PeerRoleDesktopPeer, connectproto.MobileRPCRequest{Action: "peer.relayMobileAlert", Payload: rawDup})
	r2 := mgrB.executePeerRPC(ctx, connectproto.EncodeB64(hostAPub), PeerRoleDesktopPeer, connectproto.MobileRPCRequest{Action: "peer.relayMobileAlert", Payload: rawDup})
	if !r1.OK || !r2.OK {
		t.Fatalf("expected OK on relay dedup checks, got r1=%+v r2=%+v", r1, r2)
	}
	if mp2, ok := r2.Data.(map[string]any); !ok || mp2["deduped"] != true || mp2["pushed"] != false {
		t.Fatalf("expected second relayOfflinePushOnly with same alertId to be deduped, got %+v", r2.Data)
	}
}

func TestMobilePushTokenCrossPCSyncAndPullCatchUp(t *testing.T) {
	ctx := context.Background()

	stA, mgrA, _ := mustOpenConnectManager(t, "Desktop-A", "", nil, nil)
	stB, mgrB, _ := mustOpenConnectManager(t, "Desktop-B", "", nil, nil)
	stC, mgrC, _ := mustOpenConnectManager(t, "Desktop-C", "", nil, nil)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, _ := mgrB.HostIdentity()
	hostCID, hostCPub, _ := mgrC.HostIdentity()

	mobPub, _, _ := ed25519.GenerateKey(nil)
	mobPubB64 := connectproto.EncodeB64(mobPub)
	mobHostID := connectproto.DeriveHostID(mobPub)

	connOn := true
	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostCPub)},
		{HostID: mobHostID, HostName: "Phone-Sync", Role: domain.SyncRoleMobileClient, PubKey: mobPubB64},
	}
	peers := []domain.SyncPeerProfile{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrB.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
		// Desktop C is initially offline when mobile registers PushToken on A!
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, Online: false, ConnectEnabled: &connOn, LastHeartbeat: time.Now().Add(-10 * time.Minute).UTC()},
	}
	mkCoord := func(hid, hname string, ps []domain.SyncPeerProfile) *stubSyncCoord {
		return &stubSyncCoord{
			enabled:      true,
			selfHostID:   hid,
			selfHostName: hname,
			spaceID:      "space_push_sync",
			status: &domain.SyncStatus{
				Enabled:     true,
				SpaceID:     "space_push_sync",
				HostID:      hid,
				HostName:    hname,
				GroupEpoch:  1,
				MailboxKind: domain.SyncMailboxRelay,
				Members:     members,
				Peers:       ps,
			},
		}
	}
	mgrA.SetSyncCoordinator(mkCoord(hostAID, "Desktop-A", peers))
	mgrB.SetSyncCoordinator(mkCoord(hostBID, "Desktop-B", peers))

	grp := domain.SyncSpaceGroup{SpaceID: "space_push_sync", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)

	// 1. Mobile calls mobile.registerPush on Desktop A -> asynchronously syncs to online Desktop B!
	regRaw, _ := json.Marshal(connectproto.PushRegisterRequest{
		PushToken:        "fcm-token-xyz-999",
		Platform:         "android",
		PushChannel:      "fcm",
		NotifyCheckpoint: true,
		NotifyDone:       false,
		NotifyCodeReview: true,
		DNDStart:         "23:00",
		DNDEnd:           "07:30",
	})
	regResp := mgrA.executeMobileRPC(ctx, mobPubB64, connectproto.MobileRPCRequest{
		Action:  "mobile.registerPush",
		Payload: regRaw,
	})
	if !regResp.OK {
		t.Fatalf("mobile.registerPush on A failed: %+v", regResp)
	}

	waitUntil(t, 4*time.Second, func() bool {
		devB, err := stB.GetPairedMobileDeviceByPubKey(ctx, mobPubB64)
		return err == nil && devB != nil && devB.PushToken == "fcm-token-xyz-999"
	}, "Desktop B received synced PushToken via peer.syncMobilePush")

	devB, err := stB.GetPairedMobileDeviceByPubKey(ctx, mobPubB64)
	if err != nil || devB == nil || devB.PushChannel != "fcm" || !devB.NotifyCheckpoint || devB.NotifyDone || !devB.NotifyCodeReview || devB.DNDStart != "23:00" || devB.DNDEnd != "07:30" || normalizePeerRole(devB.Role) != PeerRoleMobile {
		t.Fatalf("unexpected synced mobile push record on Desktop B: %+v err=%v", devB, err)
	}

	// 2. Desktop C comes online later with empty PushToken -> SyncSpaceMembers / PullMissingMobilePushFromPeers catches up!
	peersC := []domain.SyncPeerProfile{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrB.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrC.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
	}
	mgrC.SetSyncCoordinator(mkCoord(hostCID, "Desktop-C", peersC))
	mgrC.SyncSpaceMembers(ctx, grp)

	waitUntil(t, 4*time.Second, func() bool {
		devC, err := stC.GetPairedMobileDeviceByPubKey(ctx, mobPubB64)
		return err == nil && devC != nil && devC.PushToken == "fcm-token-xyz-999"
	}, "Desktop C caught up missing PushToken via peer.listMobilePush")

	devC, _ := stC.GetPairedMobileDeviceByPubKey(ctx, mobPubB64)
	if devC == nil || devC.PushToken != "fcm-token-xyz-999" || devC.DNDStart != "23:00" || normalizePeerRole(devC.Role) != PeerRoleMobile {
		t.Fatalf("unexpected caught-up mobile push record on Desktop C: %+v", devC)
	}
	_ = stA
}

func TestPeerWorkspaceReviewAndAutomationRPCsSyncKeyAndRoleGuard(t *testing.T) {
	ctx := context.Background()

	type capturedCall struct {
		Action string
		TaskID string
		ID     string
	}
	var mu sync.Mutex
	var calls []capturedCall

	stA, mgrA, _ := mustOpenConnectManager(t, "Desktop-A", "", func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		var p struct {
			TaskID string `json:"taskId"`
			ID     string `json:"id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		calls = append(calls, capturedCall{Action: action, TaskID: p.TaskID, ID: p.ID})
		mu.Unlock()
		switch action {
		case "getTaskFileDiff":
			return domain.FileDiffResult{TaskID: p.TaskID, FilePath: "main.go", Diff: "+hello"}, nil
		case "refreshTaskGitChanges":
			return map[string]any{"files": []domain.FileChange{{Path: "main.go", Add: "+2", Del: "-1"}}, "branch": "feat/a", "snapshot": domain.Snapshot{}}, nil
		case "previewAgentRollback":
			return domain.RollbackPreview{TaskID: p.TaskID, Summary: "preview-ok"}, nil
		case "rollbackAgentChanges":
			return map[string]any{"result": domain.RollbackResult{TaskID: p.TaskID, Summary: "rolled-back"}, "snapshot": domain.Snapshot{}}, nil
		case "runCrossReview":
			return map[string]any{"findings": []domain.ReviewFinding{{ID: "f1", Title: "check"}}, "engine": "claude", "snapshot": domain.Snapshot{}}, nil
		case "sendLineReviewFeedback":
			return domain.Snapshot{}, nil
		case "getTaskDevOpsStatus":
			return map[string]any{"devOps": domain.DevOpsStatus{Branch: "feat/a", MRStatus: "opened"}, "snapshot": domain.Snapshot{}}, nil
		case "stageTaskRelease":
			return map[string]any{"release": &domain.ReleaseRecord{Stage: domain.ReleaseStagePendingProd}, "snapshot": domain.Snapshot{}}, nil
		case "generateReviewChecklist":
			return domain.ReviewChecklist{TaskID: p.TaskID, Summary: "checklist-ok"}, nil
		case "previewSourceMedia":
			return map[string]string{"dataUrl": "data:image/png;base64,AAA", "name": "shot.png"}, nil
		case "runAutomationNow":
			if strings.TrimSpace(p.ID) == "" {
				return nil, errors.New("规则 ID 不能为空")
			}
			return domain.AutomationRun{ID: "run_1", AutomationID: p.ID, Status: "completed"}, nil
		case "stopCodeReview":
			return map[string]any{"item": map[string]any{"id": p.ID}, "items": []any{}, "stats": map[string]any{}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}, nil)

	// Seed task & automation rule on Desktop A under local IDs different from caller's IDs.
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "task_on_A_peer",
		SyncKey:   "local:peer-ws-1",
		Source:    domain.SourceLocal,
		Title:     "Peer Workspace Task",
		Status:    domain.StatusReview,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := stA.SaveAutomation(ctx, domain.AutomationRule{
		ID:          "auto_on_A",
		SyncKey:     "auto:shared-rule-1",
		Name:        "Nightly Check",
		Enabled:     true,
		Prompt:      "run checks",
		StationID:   domain.StationClaude,
		RunOnHostID: "hostA",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}
	if err := stA.SaveAutomation(ctx, domain.AutomationRule{
		ID:        "auto_collide_id",
		SyncKey:   "auto:unrelated-A",
		Name:      "Unrelated Rule",
		Enabled:   true,
		Prompt:    "unrelated",
		StationID: domain.StationClaude,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveAutomation collide: %v", err)
	}

	newPeerActions := []string{
		"peer.getTaskFileDiff",
		"peer.refreshTaskGitChanges",
		"peer.previewAgentRollback",
		"peer.rollbackAgentChanges",
		"peer.runCrossReview",
		"peer.sendLineReviewFeedback",
		"peer.getTaskDevOpsStatus",
		"peer.stageTaskRelease",
		"peer.generateReviewChecklist",
		"peer.previewSourceMedia",
		"peer.runAutomationNow",
		"peer.stopCodeReview",
	}

	// 1. Mobile role MUST receive forbidden_rpc (403) for EVERY peer.* action, while existing mobile.* actions stay allowed.
	for _, act := range newPeerActions {
		if IsMobileActionAllowed(act) || IsPeerActionAllowed(PeerRoleMobile, act) {
			t.Fatalf("expected mobile role strictly forbidden for %s", act)
		}
		if !IsPeerActionAllowed(PeerRoleDesktopPeer, act) {
			t.Fatalf("expected desktop_peer allowed for %s", act)
		}
		resp := mgrA.executeMobileRPC(ctx, "mob_pub", connectproto.MobileRPCRequest{
			Action:  act,
			Payload: json.RawMessage(`{"taskId":"task_on_B","syncKey":"local:peer-ws-1","id":"auto_on_B"}`),
		})
		if resp.OK || resp.Code != "forbidden_rpc" {
			t.Fatalf("expected forbidden_rpc for mobile calling %s, got %+v", act, resp)
		}
	}
	for _, mobAct := range []string{"mobile.previewSourceMedia", "mobile.runAutomationNow", "mobile.stopCodeReview", "mobile.getCodeReviewFileDiff", "mobile.linkCodeReviewTask", "mobile.generateCodeReviewBrief"} {
		if !IsMobileActionAllowed(mobAct) || !IsPeerActionAllowed(PeerRoleMobile, mobAct) {
			t.Fatalf("existing mobile action %s must remain allowed", mobAct)
		}
	}

	// 2. Desktop peer calling all task-based peer.* RPCs resolves task_on_B -> task_on_A via syncKey,
	//    preserves payload fields, and strips bulky snapshot blobs where applicable.
	taskPeerCases := []struct {
		action        string
		desktopAction string
		expectNoSnap  bool
	}{
		{"peer.getTaskFileDiff", "getTaskFileDiff", false},
		{"peer.refreshTaskGitChanges", "refreshTaskGitChanges", true},
		{"peer.previewAgentRollback", "previewAgentRollback", false},
		{"peer.rollbackAgentChanges", "rollbackAgentChanges", true},
		{"peer.runCrossReview", "runCrossReview", true},
		{"peer.sendLineReviewFeedback", "sendLineReviewFeedback", true},
		{"peer.getTaskDevOpsStatus", "getTaskDevOpsStatus", true},
		{"peer.stageTaskRelease", "stageTaskRelease", true},
		{"peer.generateReviewChecklist", "generateReviewChecklist", false},
		{"peer.previewSourceMedia", "previewSourceMedia", false},
	}

	for _, tc := range taskPeerCases {
		resp := mgrA.executePeerRPC(ctx, "peer_pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
			Action:  tc.action,
			Payload: json.RawMessage(`{"taskId":"task_on_B","syncKey":"local:peer-ws-1","filePath":"main.go","mediaId":"m1","stage":"pending_prod"}`),
		})
		if !resp.OK {
			t.Fatalf("%s failed: %+v", tc.action, resp)
		}
		if tc.expectNoSnap {
			if mp, ok := resp.Data.(map[string]any); ok {
				if _, hasSnap := mp["snapshot"]; hasSnap {
					t.Fatalf("%s leaked bulky snapshot field: %+v", tc.action, mp)
				}
			}
		}
	}

	// 3. peer.runAutomationNow resolves id by syncKey (auto_on_B -> auto_on_A) and rejects colliding IDs.
	autoResp := mgrA.executePeerRPC(ctx, "peer_pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action:  "peer.runAutomationNow",
		Payload: json.RawMessage(`{"id":"auto_on_B","syncKey":"auto:shared-rule-1"}`),
	})
	if !autoResp.OK {
		t.Fatalf("peer.runAutomationNow failed: %+v", autoResp)
	}
	collideAuto := mgrA.executePeerRPC(ctx, "peer_pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action:  "peer.runAutomationNow",
		Payload: json.RawMessage(`{"id":"auto_collide_id","syncKey":"auto:nonexistent-other"}`),
	})
	if collideAuto.OK {
		t.Fatalf("expected automation syncKey collision to be rejected, got %+v", collideAuto)
	}

	// 4. peer.stopCodeReview forwards cleanly for desktop_peer.
	stopResp := mgrA.executePeerRPC(ctx, "peer_pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action:  "peer.stopCodeReview",
		Payload: json.RawMessage(`{"id":"cr_123"}`),
	})
	if !stopResp.OK {
		t.Fatalf("peer.stopCodeReview failed: %+v", stopResp)
	}

	mu.Lock()
	gotCalls := append([]capturedCall(nil), calls...)
	mu.Unlock()

	// Verify every task-based call got task_on_A_peer, runAutomationNow got auto_on_A (and "" on collision), stopCodeReview got cr_123.
	if len(gotCalls) != len(taskPeerCases)+3 {
		t.Fatalf("unexpected total forwarded calls: got %d (%+v)", len(gotCalls), gotCalls)
	}
	for i, tc := range taskPeerCases {
		if gotCalls[i].Action != tc.desktopAction || gotCalls[i].TaskID != "task_on_A_peer" {
			t.Fatalf("case[%d] (%s): want (%s, task_on_A_peer), got %+v", i, tc.action, tc.desktopAction, gotCalls[i])
		}
	}
	autoCall := gotCalls[len(taskPeerCases)]
	if autoCall.Action != "runAutomationNow" || autoCall.ID != "auto_on_A" {
		t.Fatalf("expected runAutomationNow resolved to auto_on_A, got %+v", autoCall)
	}
	collideCall := gotCalls[len(taskPeerCases)+1]
	if collideCall.Action != "runAutomationNow" || collideCall.ID != "" {
		t.Fatalf("expected collided runAutomationNow to clear id, got %+v", collideCall)
	}
	stopCall := gotCalls[len(taskPeerCases)+2]
	if stopCall.Action != "stopCodeReview" || stopCall.ID != "cr_123" {
		t.Fatalf("expected stopCodeReview with id=cr_123, got %+v", stopCall)
	}
}

func TestWave3_NewPeerActionsAllowlistSyncKeyTranslationAndIdempotentCreateTask(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	for _, tk := range []domain.Task{
		{ID: "main_A", SyncKey: "local:main-1", Source: domain.SourceLocal, Title: "Main", Status: domain.StatusRunning, CreatedAt: now, UpdatedAt: now},
		{ID: "sub1_A", SyncKey: "local:sub-1", Source: domain.SourceLocal, Title: "Sub1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
		{ID: "rel1_A", SyncKey: "local:rel-1", Source: domain.SourceLocal, Title: "Rel1", Status: domain.StatusDone, CreatedAt: now, UpdatedAt: now},
	} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}
	if err := st.SaveChatSession(ctx, domain.ChatSession{
		ID: "chat_A", SyncKey: "chat:shared-1", Title: "Chat", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}

	var mu sync.Mutex
	var captured []struct {
		Action string
		Body   map[string]any
	}
	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			var mp map[string]any
			_ = json.Unmarshal(raw, &mp)
			mu.Lock()
			captured = append(captured, struct {
				Action string
				Body   map[string]any
			}{Action: action, Body: mp})
			mu.Unlock()
			return map[string]any{"ok": true, "snapshot": map[string]any{"shouldBeStripped": true}}, nil
		},
	})
	defer mgr.Close()

	newPeerActions := []string{
		"peer.sendQueuedMessageNow", "peer.removeQueuedMessage", "peer.updateQueuedMessage",
		"peer.reorderQueuedMessages", "peer.attachBytes", "peer.updateTaskRunConfig",
		"peer.appendSubtasks", "peer.removeSubtask", "peer.previewLocalFile",
		"peer.previewLocalImage", "peer.previewInlineImage", "peer.runReleaseAutoRegression",
		"peer.stopChatTurn", "peer.syncDesktopSession", "peer.triggerSelfUpdate", "peer.getSelfUpdateStatus",
	}
	// 1. ALL 16 new peer.* actions must be rejected for mobile role (403 forbidden_rpc) and allowed for desktop_peer.
	for _, act := range newPeerActions {
		if IsPeerActionAllowed(PeerRoleMobile, act) {
			t.Fatalf("mobile role MUST NOT be allowed to call %s", act)
		}
		if !IsPeerActionAllowed(PeerRoleDesktopPeer, act) {
			t.Fatalf("desktop_peer role MUST be allowed to call %s", act)
		}
		mobResp := mgr.executePeerRPC(ctx, "mob_pub", PeerRoleMobile, connectproto.MobileRPCRequest{Action: act})
		if mobResp.OK || mobResp.Code != "forbidden_rpc" {
			t.Fatalf("expected forbidden_rpc for mobile calling %s, got %+v", act, mobResp)
		}
	}

	// 2. Verify syncKey translation across mobile.previewLocalFile, peer.appendSubtasks, peer.removeSubtask,
	//    mobile.reviewAccept (subtaskIds + markSourceReleasedIds), peer.runReleaseAutoRegression, peer.stopChatTurn,
	//    peer.triggerSelfUpdate, peer.getSelfUpdateStatus.
	callsToRun := []struct {
		role    string
		action  string
		payload string
	}{
		{PeerRoleMobile, "mobile.previewLocalFile", `{"taskId":"main_B","syncKey":"local:main-1","path":"README.md"}`},
		{PeerRoleDesktopPeer, "peer.appendSubtasks", `{"taskId":"main_B","syncKey":"local:main-1","addTaskIds":["sub1_B"],"addTaskSyncKeys":["local:sub-1"]}`},
		{PeerRoleDesktopPeer, "peer.removeSubtask", `{"taskId":"main_B","syncKey":"local:main-1","subtaskId":"sub1_B","subtaskSyncKey":"local:sub-1"}`},
		{PeerRoleDesktopPeer, "mobile.reviewAccept", `{"taskId":"main_B","syncKey":"local:main-1","subtaskIds":["sub1_B"],"subtaskSyncKeys":["local:sub-1"],"markSourceReleasedIds":["rel1_B"],"markSourceReleasedSyncKeys":["local:rel-1"]}`},
		{PeerRoleDesktopPeer, "peer.runReleaseAutoRegression", `{"deployTaskId":"main_B","deployTaskSyncKey":"local:main-1"}`},
		{PeerRoleDesktopPeer, "peer.stopChatTurn", `{"sessionId":"chat_B","sessionSyncKey":"chat:shared-1"}`},
		{PeerRoleDesktopPeer, "peer.triggerSelfUpdate", `{"targetVersion":"0.2.0","force":true}`},
		{PeerRoleDesktopPeer, "peer.getSelfUpdateStatus", `{}`},
	}
	for _, tc := range callsToRun {
		resp := mgr.executePeerRPC(ctx, "caller_pub", tc.role, connectproto.MobileRPCRequest{
			Action:  tc.action,
			Payload: json.RawMessage(tc.payload),
		})
		if !resp.OK {
			t.Fatalf("%s failed: %+v", tc.action, resp)
		}
	}

	// 3. mobile.createTask with clientRequestId injects deterministic syncKey "local:mob_<reqId>".
	createResp := mgr.executePeerRPC(ctx, "mob_pub", PeerRoleMobile, connectproto.MobileRPCRequest{
		Action:          "mobile.createTask",
		ClientRequestID: "req_failover_99",
		Payload:         json.RawMessage(`{"title":"Mobile Failover Task"}`),
	})
	if !createResp.OK {
		t.Fatalf("mobile.createTask failed: %+v", createResp)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != len(callsToRun)+1 {
		t.Fatalf("expected %d RPC invocations, got %d", len(callsToRun)+1, len(captured))
	}
	if captured[0].Action != "previewLocalFile" || captured[0].Body["taskId"] != "main_A" {
		t.Fatalf("mobile.previewLocalFile did not translate taskId: %+v", captured[0])
	}
	if captured[1].Action != "appendSubtasks" || captured[1].Body["taskId"] != "main_A" || captured[1].Body["addTaskIds"].([]any)[0] != "sub1_A" {
		t.Fatalf("peer.appendSubtasks did not translate IDs: %+v", captured[1])
	}
	if captured[2].Action != "removeSubtask" || captured[2].Body["taskId"] != "main_A" || captured[2].Body["subtaskId"] != "sub1_A" {
		t.Fatalf("peer.removeSubtask did not translate IDs: %+v", captured[2])
	}
	if captured[3].Action != "reviewAccept" || captured[3].Body["taskId"] != "main_A" ||
		captured[3].Body["subtaskIds"].([]any)[0] != "sub1_A" ||
		captured[3].Body["markSourceReleasedIds"].([]any)[0] != "rel1_A" {
		t.Fatalf("mobile.reviewAccept did not translate subtaskIds/markSourceReleasedIds: %+v", captured[3])
	}
	if captured[4].Action != "runReleaseAutoRegression" || captured[4].Body["deployTaskId"] != "main_A" {
		t.Fatalf("peer.runReleaseAutoRegression did not translate deployTaskId: %+v", captured[4])
	}
	if captured[5].Action != "stopChatTurn" || captured[5].Body["sessionId"] != "chat_A" {
		t.Fatalf("peer.stopChatTurn did not translate sessionId: %+v", captured[5])
	}
	if captured[6].Action != "peerTriggerSelfUpdate" || captured[6].Body["targetVersion"] != "0.2.0" {
		t.Fatalf("peer.triggerSelfUpdate mismatch: %+v", captured[6])
	}
	if captured[7].Action != "peerGetSelfUpdateStatus" {
		t.Fatalf("peer.getSelfUpdateStatus mismatch: %+v", captured[7])
	}
	if captured[8].Action != "createLocalTask" || captured[8].Body["syncKey"] != "local:mob_req_failover_99" {
		t.Fatalf("mobile.createTask did not inject deterministic syncKey: %+v", captured[8])
	}
}

func TestMobileBootstrapSyncSpaceCapabilitiesAndDispatchRepoCanonicalID(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		s.MaxConcurrency = 6
		s.StationOverrides = map[domain.StationID]domain.StationOverride{
			domain.StationClaude: {DefaultModel: "claude-opus-4-6"},
		}
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Home-PC"
		cc.AllowRelay = false
		cc.PreferredPort = 0
		s.Connect = &cc
		return nil
	})
	_ = st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: "sha256:self_repo_1",
		RepoName:        "starhelm",
		LocalPath:       t.TempDir(),
	})

	_ = st.SaveTask(ctx, domain.Task{
		ID:      "local_task_1",
		SyncKey: "local:shared_x3a_1",
		Source:  domain.SourceLocal,
		Title:   "Shared Task",
		Status:  domain.StatusInbox,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:      "verify_local_1",
		SyncKey: "local:verify_x3a_1",
		Source:  domain.SourceLocal,
		Title:   "Verify Task",
		Status:  domain.StatusReview,
	})

	var capturedDispatch domain.DispatchRequest
	var capturedRelease map[string]any
	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			switch action {
			case "dispatch":
				_ = json.Unmarshal(raw, &capturedDispatch)
				return map[string]any{"task": map[string]any{"id": capturedDispatch.TaskIDs[0], "st": "running"}}, nil
			case "createReleaseDeployTask":
				_ = json.Unmarshal(raw, &capturedRelease)
				return map[string]any{"task": map[string]any{"id": "rel_new_1"}, "snapshot": map[string]any{"bulky": true}}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgr.Close()
	mgr.OnSettingsChanged(ctx)
	mgr.SetBootstrapMetaProvider(func(ctx context.Context) (BootstrapMeta, error) {
		cfg, _ := st.LoadSettings(ctx)
		return BootstrapMeta{
			Settings:    cfg,
			HasSettings: true,
			Stations: []domain.StationProbe{
				{
					ID:    domain.StationClaude,
					Name:  "Claude Code",
					Ready: true,
					SubAgents: []domain.SubAgentOption{
						{ID: "planner", Name: "Planner"},
					},
				},
			},
		}, nil
	})

	selfID, selfPub, _ := mgr.HostIdentity()
	connOn := true
	mgr.SetSyncCoordinator(&stubSyncCoord{
		enabled:      true,
		selfHostID:   selfID,
		selfHostName: "Home-PC",
		spaceID:      "space_x3a",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_x3a",
			HostID:      selfID,
			HostName:    "Home-PC",
			GroupEpoch:  1,
			MailboxKind: domain.SyncMailboxRelay,
			Members: []domain.SyncGroupMember{
				{HostID: selfID, HostName: "Home-PC", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(selfPub)},
				{HostID: "host_office", HostName: "Office-PC", Role: domain.SyncRoleDesktopAdmin, PubKey: "office_pub"},
			},
			Peers: []domain.SyncPeerProfile{
				{
					HostID:         "host_office",
					HostName:       "Office-PC",
					Role:           domain.SyncRoleDesktopAdmin,
					Online:         true,
					ConnectEnabled: &connOn,
					ActiveRuns:     1,
					MaxConcurrency: 8,
					ReadyStations: []domain.SyncPeerStation{
						{ID: domain.StationCodex, Name: "Codex", Ready: true, DefaultModel: "gpt-5.4", SubAgents: []string{"code"}},
					},
					RepoEntries: []domain.SyncPeerRepo{
						{CanonicalID: "sha256:office_repo_1", Name: "starhelm"},
					},
					LastHeartbeat: time.Now().UTC(),
				},
			},
		},
	})

	// 1. mobile.bootstrap exposes maxConcurrency, readyStations, repoEntries for both remote peer & self!
	bootResp := mgr.executePeerRPC(ctx, "mob_pub", PeerRoleMobile, connectproto.MobileRPCRequest{
		Action:  "mobile.bootstrap",
		Payload: json.RawMessage(`{}`),
	})
	if !bootResp.OK {
		t.Fatalf("mobile.bootstrap failed: %+v", bootResp)
	}
	bootData, ok := bootResp.Data.(MobileBootstrapData)
	if !ok || bootData.SyncSpace == nil {
		t.Fatalf("expected MobileBootstrapData with SyncSpace, got %#v", bootResp.Data)
	}
	var officePeer, selfPeer *MobileSyncPeerInfo
	for i := range bootData.SyncSpace.Peers {
		p := &bootData.SyncSpace.Peers[i]
		if p.HostID == "host_office" {
			officePeer = p
		} else if p.HostID == selfID {
			selfPeer = p
		}
	}
	if officePeer == nil || officePeer.MaxConcurrency != 8 || len(officePeer.ReadyStations) != 1 || officePeer.ReadyStations[0].ID != domain.StationCodex || len(officePeer.RepoEntries) != 1 || officePeer.RepoEntries[0].CanonicalID != "sha256:office_repo_1" {
		t.Fatalf("expected officePeer capabilities populated, got %+v", officePeer)
	}
	if selfPeer == nil || selfPeer.MaxConcurrency != 6 || len(selfPeer.ReadyStations) != 1 || selfPeer.ReadyStations[0].DefaultModel != "claude-opus-4-6" || len(selfPeer.RepoEntries) != 1 || selfPeer.RepoEntries[0].CanonicalID != "sha256:self_repo_1" {
		t.Fatalf("expected selfPeer capabilities populated, got %+v", selfPeer)
	}

	// 2. mobile.dispatchTask parses repoCanonicalId and forwards it into DispatchRequest.
	dispResp := mgr.executePeerRPC(ctx, "peer_pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action:  "mobile.dispatchTask",
		Payload: json.RawMessage(`{"taskIds":["remote_id_1"],"syncKeys":["local:shared_x3a_1"],"stationId":"claude","repoCanonicalId":"sha256:self_repo_1"}`),
	})
	if !dispResp.OK {
		t.Fatalf("mobile.dispatchTask failed: %+v", dispResp)
	}
	if len(capturedDispatch.TaskIDs) != 1 || capturedDispatch.TaskIDs[0] != "local_task_1" {
		t.Fatalf("expected resolved local_task_1, got %+v", capturedDispatch.TaskIDs)
	}
	if capturedDispatch.RepoCanonicalID != "sha256:self_repo_1" || !capturedDispatch.IsCodeTask {
		t.Fatalf("expected RepoCanonicalID=sha256:self_repo_1 and IsCodeTask=true, got %+v", capturedDispatch)
	}

	// 3. peer.createReleaseDeployTask allowlist + syncKey rewriting + snapshot stripping!
	if IsMobileActionAllowed("peer.createReleaseDeployTask") || !IsPeerActionAllowed(PeerRoleDesktopPeer, "peer.createReleaseDeployTask") {
		t.Fatalf("peer.createReleaseDeployTask must be desktop_peer-only")
	}
	relResp := mgr.executePeerRPC(ctx, "peer_pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action: "peer.createReleaseDeployTask",
		Payload: json.RawMessage(`{
			"taskIds":["foreign_task_1"],
			"taskSyncKeys":["local:shared_x3a_1"],
			"fromVerifyTaskId":"foreign_verify_1",
			"fromVerifyTaskSyncKey":"local:verify_x3a_1",
			"mode":"deploy",
			"repoCanonicalId":"sha256:self_repo_1"
		}`),
	})
	if !relResp.OK {
		t.Fatalf("peer.createReleaseDeployTask failed: %+v", relResp)
	}
	if ids, _ := capturedRelease["taskIds"].([]any); len(ids) != 1 || ids[0] != "local_task_1" {
		t.Fatalf("expected rewritten taskIds=[local_task_1], got %+v", capturedRelease)
	}
	if capturedRelease["fromVerifyTaskId"] != "verify_local_1" {
		t.Fatalf("expected rewritten fromVerifyTaskId=verify_local_1, got %+v", capturedRelease)
	}
	if relMap, ok := relResp.Data.(map[string]any); !ok || relMap["snapshot"] != nil {
		t.Fatalf("expected bulky snapshot stripped from peer.createReleaseDeployTask response, got %+v", relResp.Data)
	}
}

func TestTrackF3_Relay502BackoffHandoffQueuedAndAutomationRewrite(t *testing.T) {
	ctx := context.Background()

	// 1. RouteRelay 502, transport error, and timeout apply bounded 5s -> 30s exponential backoff; context.Canceled does not.
	pub, priv, _ := connectproto.GenerateEd25519Keypair()
	pc := NewPeerClient(pub, priv, nil)
	baseNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	pc.nowFn = func() time.Time { return baseNow }

	relayRoute := "https://relay.example.com/h/host_b"
	pc.markRouteFailed(relayRoute, errors.New("peer handshake https://relay.example.com/h/host_b failed (502): bad gateway"))
	pc.mu.Lock()
	bo1 := pc.routeBackoff[relayRoute]
	pc.mu.Unlock()
	if bo1.failures != 1 || bo1.until.Sub(baseNow) != 5*time.Second {
		t.Fatalf("expected 5s backoff on first relay 502, got %+v", bo1)
	}

	pc.markRouteFailed(relayRoute, context.DeadlineExceeded)
	pc.mu.Lock()
	bo2 := pc.routeBackoff[relayRoute]
	pc.mu.Unlock()
	if bo2.failures != 2 || bo2.until.Sub(baseNow) != 10*time.Second {
		t.Fatalf("expected 10s backoff on second relay timeout, got %+v", bo2)
	}

	pc.markRouteFailed(relayRoute, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")})
	pc.mu.Lock()
	bo3 := pc.routeBackoff[relayRoute]
	pc.mu.Unlock()
	if bo3.failures != 3 || bo3.until.Sub(baseNow) != 20*time.Second {
		t.Fatalf("expected 20s backoff on third relay dial error, got %+v", bo3)
	}

	// Fourth failure must cap at 30s.
	pc.markRouteFailed(relayRoute, errors.New("unexpected peer rpc response (502): upstream down"))
	pc.mu.Lock()
	bo4 := pc.routeBackoff[relayRoute]
	pc.mu.Unlock()
	if bo4.failures != 4 || bo4.until.Sub(baseNow) != 30*time.Second {
		t.Fatalf("expected 30s capped backoff on fourth relay 502, got %+v", bo4)
	}

	// context.Canceled must NOT advance backoff.
	pc.markRouteFailed(relayRoute, context.Canceled)
	pc.mu.Lock()
	bo5 := pc.routeBackoff[relayRoute]
	pc.mu.Unlock()
	if bo5.failures != 4 {
		t.Fatalf("expected context.Canceled not to advance backoff, got %+v", bo5)
	}

	// 2. truncatePeerErrorBody strictly caps error body strings to <= 512 bytes.
	hugeBody := bytes.Repeat([]byte("A"), 2048)
	trunc := truncatePeerErrorBody(hugeBody, 512)
	if len(trunc) > 512 || !strings.HasSuffix(trunc, "...") {
		t.Fatalf("expected truncated error body <= 512 bytes ending with '...', got len=%d", len(trunc))
	}

	// 3. handlePeerHandoffPrepare withdraws StatusQueued tasks and flushes task blobs synchronously.
	var withdrewTaskID string
	var flushedTaskID string
	var st *store.Store
	var mgr *Manager
	st, mgr, _ = mustOpenConnectManager(t, "Desktop-Handoff", "", func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action == "withdrawQueued" {
			var p struct {
				TaskID string `json:"taskId"`
			}
			_ = json.Unmarshal(raw, &p)
			withdrewTaskID = p.TaskID
			_, _ = st.UpdateTaskQuiet(ctx, p.TaskID, func(cur *domain.Task) (bool, error) {
				cur.Status = domain.StatusInbox
				return true, nil
			})
			return map[string]any{"ok": true}, nil
		}
		if action == "listAutomationRuns" || action == "saveAutomation" {
			var mp map[string]any
			_ = json.Unmarshal(raw, &mp)
			return mp, nil
		}
		return map[string]any{"ok": true}, nil
	}, nil)
	mgr.SetFlushTaskBlobsFn(func(_ context.Context, taskID string) {
		flushedTaskID = taskID
	})
	hostID, _, _ := mgr.HostIdentity()
	mgr.SetSyncCoordinator(&stubSyncCoord{enabled: true, selfHostID: hostID, selfHostName: "Desktop-Handoff", spaceID: "space_f3"})
	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID: "queued_handoff_1", SyncKey: "local:q_handoff_1", Source: domain.SourceLocal,
		Title: "Queued Handoff", Status: domain.StatusQueued, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	hpResp := mgr.executePeerRPC(ctx, "peer_pub", PeerRoleDesktopPeer, connectproto.MobileRPCRequest{
		Action:  "peer.handoffPrepare",
		Payload: json.RawMessage(`{"taskId":"foreign_q_id","syncKey":"local:q_handoff_1"}`),
	})
	if !hpResp.OK {
		t.Fatalf("peer.handoffPrepare failed: %+v", hpResp)
	}
	if withdrewTaskID != "queued_handoff_1" {
		t.Fatalf("expected peer.handoffPrepare to withdraw queued_handoff_1, got %q", withdrewTaskID)
	}
	if flushedTaskID != "queued_handoff_1" {
		t.Fatalf("expected peer.handoffPrepare to synchronously flush blobs for queued_handoff_1, got %q", flushedTaskID)
	}

	// 4. mobile.saveAutomation & mobile.listAutomationRuns rewrite id / automationId via syncKey!
	if err := st.SaveAutomation(ctx, domain.AutomationRule{
		ID: "auto_local_9", SyncKey: "auto:shared-rule-9", Name: "Rule 9", Enabled: true,
		Prompt: "run", StationID: domain.StationClaude, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}
	runsResp := mgr.executePeerRPC(ctx, "mob_pub", PeerRoleMobile, connectproto.MobileRPCRequest{
		Action:  "mobile.listAutomationRuns",
		Payload: json.RawMessage(`{"automationId":"foreign_auto_id","syncKey":"auto:shared-rule-9","limit":10}`),
	})
	if !runsResp.OK {
		t.Fatalf("mobile.listAutomationRuns failed: %+v", runsResp)
	}
	if mp, ok := runsResp.Data.(map[string]any); !ok || mp["automationId"] != "auto_local_9" {
		t.Fatalf("expected automationId rewritten to auto_local_9, got %+v", runsResp.Data)
	}
}

func TestWave6_MobileSyncSpaceSelfAliasAndRenameSyncMember(t *testing.T) {
	ctx := context.Background()

	var coord *stubSyncCoord
	_, mgr, _ := mustOpenConnectManager(t, "Raw-OS-HostName", "", func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action != "renameSyncMember" {
			return map[string]any{"ok": true}, nil
		}
		var p struct {
			HostID     string `json:"hostId"`
			CustomName string `json:"customName"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		coord.mu.Lock()
		if coord.status.MemberAliases == nil {
			coord.status.MemberAliases = map[string]string{}
		}
		if strings.TrimSpace(p.CustomName) == "" {
			delete(coord.status.MemberAliases, p.HostID)
		} else {
			coord.status.MemberAliases[p.HostID] = strings.TrimSpace(p.CustomName)
		}
		if p.HostID == coord.selfHostID {
			if strings.TrimSpace(p.CustomName) != "" {
				coord.status.HostName = strings.TrimSpace(p.CustomName)
				coord.selfHostName = strings.TrimSpace(p.CustomName)
			} else {
				coord.status.HostName = "Raw-OS-HostName"
				coord.selfHostName = "Raw-OS-HostName"
			}
		}
		for i := range coord.status.Members {
			if coord.status.Members[i].HostID == p.HostID {
				coord.status.Members[i].CustomName = strings.TrimSpace(p.CustomName)
			}
		}
		stCopy := *coord.status
		coord.mu.Unlock()
		return map[string]any{
			"ok":         true,
			"status":     &stCopy,
			"syncStatus": &stCopy,
			"snapshot":   domain.Snapshot{StateVersion: 99},
		}, nil
	}, nil)

	selfID, selfPub, _ := mgr.HostIdentity()
	selfPubB64 := connectproto.EncodeB64(selfPub)
	peerPub, _, _ := connectproto.GenerateEd25519Keypair()
	peerPubB64 := connectproto.EncodeB64(peerPub)
	peerID := connectproto.DeriveHostID(peerPub)

	coord = &stubSyncCoord{
		enabled:      true,
		selfHostID:   selfID,
		selfHostName: "家里主力台式机",
		spaceID:      "space_w6",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_w6",
			HostID:      selfID,
			HostName:    "家里主力台式机",
			GroupEpoch:  2,
			MailboxKind: domain.SyncMailboxRelay,
			Members: []domain.SyncGroupMember{
				{HostID: selfID, HostName: "Raw-OS-HostName", CustomName: "家里主力台式机", Role: domain.SyncRoleDesktopAdmin, PubKey: selfPubB64},
				{HostID: peerID, HostName: "Office-PC", Role: domain.SyncRoleDesktopAdmin, PubKey: peerPubB64},
			},
			MemberAliases: map[string]string{
				selfID: "家里主力台式机",
			},
		},
	}
	mgr.SetSyncCoordinator(coord)

	// 1. buildMobileSyncSpaceWithSelfStations must preserve self's custom alias over raw m.hostName.
	space := mgr.buildMobileSyncSpaceWithSelfStations(ctx, nil)
	if space == nil {
		t.Fatal("expected non-nil MobileSyncSpaceInfo")
	}
	var selfPeer *MobileSyncPeerInfo
	for i := range space.Peers {
		if space.Peers[i].HostID == selfID {
			selfPeer = &space.Peers[i]
			break
		}
	}
	if selfPeer == nil {
		t.Fatalf("missing self peer %s in %+v", selfID, space.Peers)
	}
	if selfPeer.HostName != "家里主力台式机" {
		t.Fatalf("expected self peer HostName to preserve custom alias 家里主力台式机 (not m.hostName Raw-OS-HostName), got %q", selfPeer.HostName)
	}
	if selfPeer.HostPubKey != selfPubB64 || len(selfPeer.Routes) == 0 {
		t.Fatalf("expected self peer hostPubKey and routes populated, got %+v", selfPeer)
	}

	// 2. mobile.renameSyncMember must be allowed for mobile, strip snapshot, and return enriched syncSpace!
	if !IsMobileActionAllowed("mobile.renameSyncMember") {
		t.Fatal("expected mobile.renameSyncMember to be in mobileAllowedActions")
	}
	renamePayload, _ := json.Marshal(map[string]any{
		"hostId":     selfID,
		"customName": "书房工作站",
	})
	resp := mgr.executePeerRPC(ctx, "mob_pub", PeerRoleMobile, connectproto.MobileRPCRequest{
		Action:  "mobile.renameSyncMember",
		Payload: renamePayload,
	})
	if !resp.OK {
		t.Fatalf("mobile.renameSyncMember failed: %+v", resp)
	}
	mp, ok := resp.Data.(map[string]any)
	if !ok || mp == nil {
		t.Fatalf("expected map response data, got %#v", resp.Data)
	}
	if _, hasSnap := mp["snapshot"]; hasSnap {
		t.Fatalf("expected snapshot stripped from mobile.renameSyncMember response, got %+v", mp)
	}
	syncSpace, ok := mp["syncSpace"].(*MobileSyncSpaceInfo)
	if !ok || syncSpace == nil {
		t.Fatalf("expected *MobileSyncSpaceInfo in resp.Data[\"syncSpace\"], got %#v", mp["syncSpace"])
	}
	if syncSpace.MemberAliases[selfID] != "书房工作站" {
		t.Fatalf("expected updated memberAliases[%s]=书房工作站, got %+v", selfID, syncSpace.MemberAliases)
	}
	if len(syncSpace.Members) != 2 {
		t.Fatalf("expected 2 members in syncSpace, got %+v", syncSpace.Members)
	}
	var updatedSelf *MobileSyncPeerInfo
	for i := range syncSpace.Peers {
		if syncSpace.Peers[i].HostID == selfID {
			updatedSelf = &syncSpace.Peers[i]
			break
		}
	}
	if updatedSelf == nil || updatedSelf.HostName != "书房工作站" || updatedSelf.HostPubKey != selfPubB64 || len(updatedSelf.Routes) == 0 {
		t.Fatalf("expected updated self peer with new alias, hostPubKey, and routes, got %+v", updatedSelf)
	}
}
