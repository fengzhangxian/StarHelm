package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/connect"
	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

// TestChatSessionMultiHostSyncPreservesTargetAndIsolatesNativeHandle verifies that:
// 1. TargetHostID and RepoCanonicalID sync across hosts cleanly.
// 2. Host-local NativeSessionID/NativeEngine/RepoPath are NOT leaked to other hosts.
// 3. Receiving remote metadata updates preserves local NativeSessionID when engine/repo match,
//    and clears local NativeSessionID/RepoPath when RepoCanonicalID changes remotely.
func TestChatSessionMultiHostSyncPreservesTargetAndIsolatesNativeHandle(t *testing.T) {
	ctx := context.Background()
	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open A: %v", err)
	}
	defer stA.Close()
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open B: %v", err)
	}
	defer stB.Close()

	var hlcSeq int
	nextMonotonicHLC := func(host string) string {
		hlcSeq++
		return time.Date(2026, 12, 21, 10, 0, hlcSeq, 0, time.UTC).Format("2006-01-02T15:04:05.000Z") + "-0000-" + host
	}
	stA.SetSyncRecorder("host_A", func() string { return nextMonotonicHLC("host_A") })
	stB.SetSyncRecorder("host_B", func() string { return nextMonotonicHLC("host_B") })

	now := time.Now().UTC()
	sessA := domain.ChatSession{
		ID:                  "chat_sync_1",
		SyncKey:             "chat:chat_sync_1",
		Title:               "多端同步会话",
		StationID:           domain.StationAgy,
		RepoPath:            `D:\hostA\repo1`,
		RepoCanonicalID:     "github.com/acme/repo1",
		TargetHostID:        "host_B",
		NativeSessionID:     "native-uuid-on-host-a",
		NativeEngine:        "agy",
		IncludeWorkspaceCtx: true,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if err := stA.SaveChatSession(ctx, sessA); err != nil {
		t.Fatalf("SaveChatSession A: %v", err)
	}

	opsA, err := stA.ListPendingSyncOps(ctx, 100)
	if err != nil || len(opsA) == 0 {
		t.Fatalf("expected pending sync ops on A, got %d err=%v", len(opsA), err)
	}
	summary, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, opsA)
	if err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed B: %v", err)
	}
	if !summary.ChatsChanged {
		t.Fatalf("expected summary.ChatsChanged=true, got %+v", summary)
	}

	gotB, err := stB.GetChatSession(ctx, "chat_sync_1")
	if err != nil || gotB == nil {
		t.Fatalf("GetChatSession B: %+v err=%v", gotB, err)
	}
	if gotB.TargetHostID != "host_B" {
		t.Fatalf("expected TargetHostID=host_B on B, got %q", gotB.TargetHostID)
	}
	if gotB.RepoCanonicalID != "github.com/acme/repo1" {
		t.Fatalf("expected RepoCanonicalID preserved on B, got %q", gotB.RepoCanonicalID)
	}
	if gotB.RepoPath != "" || gotB.NativeSessionID != "" || gotB.NativeEngine != "" {
		t.Fatalf("expected host-local RepoPath/NativeSessionID/NativeEngine stripped on sync, got %+v", gotB)
	}

	// Simulate Host B having its own local RepoPath and local CLI NativeSessionID.
	gotB.RepoPath = `/Users/b/repo1`
	gotB.NativeSessionID = "native-uuid-on-host-b"
	gotB.NativeEngine = "agy"
	if err := stB.SaveChatSession(ctx, *gotB); err != nil {
		t.Fatalf("SaveChatSession B local handle: %v", err)
	}

	// Host A updates ONLY title (same station & repoCanonicalId) -> Host B must keep its local handle & RepoPath.
	sessA.Title = "改名后的多端同步会话"
	sessA.UpdatedAt = now.Add(2 * time.Second)
	if err := stA.SaveChatSession(ctx, sessA); err != nil {
		t.Fatalf("SaveChatSession A rename: %v", err)
	}
	opsA2, _ := stA.ListPendingSyncOps(ctx, 100)
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, opsA2[len(opsA2)-1:]); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed B #2: %v", err)
	}
	gotB2, _ := stB.GetChatSession(ctx, "chat_sync_1")
	if gotB2 == nil || gotB2.Title != "改名后的多端同步会话" {
		t.Fatalf("expected updated title on B, got %+v", gotB2)
	}
	if gotB2.RepoPath != `/Users/b/repo1` || gotB2.NativeSessionID != "native-uuid-on-host-b" {
		t.Fatalf("expected B local RepoPath & NativeSessionID preserved on metadata-only update, got %+v", gotB2)
	}

	// Host A switches RepoCanonicalID -> Host B must clear stale local RepoPath & NativeSessionID.
	sessA.RepoCanonicalID = "github.com/acme/repo2"
	sessA.UpdatedAt = now.Add(4 * time.Second)
	if err := stA.SaveChatSession(ctx, sessA); err != nil {
		t.Fatalf("SaveChatSession A repo change: %v", err)
	}
	opsA3, _ := stA.ListPendingSyncOps(ctx, 100)
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, opsA3[len(opsA3)-1:]); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed B #3: %v", err)
	}
	gotB3, _ := stB.GetChatSession(ctx, "chat_sync_1")
	if gotB3 == nil || gotB3.RepoCanonicalID != "github.com/acme/repo2" {
		t.Fatalf("expected RepoCanonicalID=repo2 on B, got %+v", gotB3)
	}
	if gotB3.RepoPath != "" || gotB3.NativeSessionID != "" {
		t.Fatalf("expected stale local RepoPath & NativeSessionID cleared when RepoCanonicalID changed, got %+v", gotB3)
	}
}

// TestChatRemoteHostRoutingEndToEnd verifies full E2EE peer routing between Desktop B and Desktop A:
// - Host B sends a message targeting remote Host A (including creating from draft with synced SyncKey).
// - Host B overlays live remote session detail via peer.getChatSession.
// - Host B routes queue edits and stopChatTurn to Host A via peer.*.
func TestChatRemoteHostRoutingEndToEnd(t *testing.T) {
	ctx := context.Background()

	// Boot Desktop A (remote execution target)
	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open A: %v", err)
	}
	defer stA.Close()
	portA := reserveFreeLocalPort(t)
	_, _ = stA.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Desktop-A"
		cc.AllowRelay = false
		cc.PreferredPort = portA
		s.Connect = &cc
		return nil
	})
	schedA := scheduler.New(stA, probe.New(), sources.NewSyncer(stA), agents.NewRegistry(), nil, func(string, any) {})
	svcA := NewService(stA, schedA, nil, nil, true)
	mgrA := connect.NewManager(connect.Options{
		Store:  stA,
		RPCFn:  svcA.Call,
		SnapFn: schedA.Snapshot,
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)
	svcA.SetConnectManager(mgrA)

	// Boot Desktop B (initiator)
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open B: %v", err)
	}
	defer stB.Close()
	portB := reserveFreeLocalPort(t)
	_, _ = stB.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Desktop-B"
		cc.AllowRelay = false
		cc.PreferredPort = portB
		s.Connect = &cc
		return nil
	})
	schedB := scheduler.New(stB, probe.New(), sources.NewSyncer(stB), agents.NewRegistry(), nil, func(string, any) {})
	svcB := NewService(stB, schedB, nil, nil, true)
	mgrB := connect.NewManager(connect.Options{
		Store:  stB,
		RPCFn:  svcB.Call,
		SnapFn: schedB.Snapshot,
	})
	defer mgrB.Close()
	mgrB.OnSettingsChanged(ctx)
	svcB.SetConnectManager(mgrB)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, _ := mgrB.HostIdentity()
	now := time.Now().UTC()
	connOn := true
	group := domain.SyncSpaceGroup{
		SpaceID: "space_chat_e2e",
		Epoch:   1,
		Members: []domain.SyncGroupMember{
			{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
			{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		},
	}
	coordA := &stubAppSyncCoord{
		enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_chat_e2e",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_chat_e2e", HostID: hostAID, HostName: "Desktop-A", GroupEpoch: 1,
			Members: group.Members,
		},
	}
	coordB := &stubAppSyncCoord{
		enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_chat_e2e",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_chat_e2e", HostID: hostBID, HostName: "Desktop-B", GroupEpoch: 1,
			Members: group.Members,
			Peers: []domain.SyncPeerProfile{
				{
					HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOn,
					ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: now,
				},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	mgrA.SyncSpaceMembers(ctx, group)
	mgrB.SyncSpaceMembers(ctx, group)
	svcB.syncStatusFn = func(context.Context) *domain.SyncStatus { return coordB.status }

	// 1. Send a new chat message from Host B targeting Host A.
	sendPayload, _ := json.Marshal(map[string]any{
		"content":             "帮我看看远端主机上的仓库状态",
		"targetHostId":        hostAID,
		"repoCanonicalId":     "github.com/acme/remote-repo",
		"includeWorkspaceCtx": true,
	})
	resRaw, err := svcB.Call(ctx, "sendChatMessage", sendPayload)
	if err != nil {
		t.Fatalf("sendChatMessage to remote Host A failed: %v", err)
	}
	resMap, ok := resRaw.(map[string]any)
	if !ok {
		t.Fatalf("expected map response, got %T", resRaw)
	}
	if gotRemote, _ := resMap["remoteHostId"].(string); gotRemote != hostAID {
		t.Fatalf("expected remoteHostId=%s, got %q", hostAID, gotRemote)
	}
	sessMap, _ := resMap["session"].(map[string]any)
	localSessID, _ := sessMap["id"].(string)
	syncKey, _ := sessMap["syncKey"].(string)
	if localSessID == "" || syncKey == "" {
		t.Fatalf("expected local session id & syncKey, got %+v", sessMap)
	}
	if targetHost, _ := sessMap["targetHostId"].(string); targetHost != hostAID {
		t.Fatalf("expected session.targetHostId=%s, got %q", hostAID, targetHost)
	}

	// Verify Host A actually created the matching session by SyncKey and persisted the user message!
	remoteSessID, err := stA.ResolveChatSessionIDBySyncKey(ctx, syncKey)
	if err != nil || remoteSessID == "" {
		t.Fatalf("expected Host A to have chat session for syncKey %q, got id=%q err=%v", syncKey, remoteSessID, err)
	}
	msgsA, err := stA.ListChatMessages(ctx, remoteSessID, 20)
	if err != nil || len(msgsA) == 0 {
		t.Fatalf("expected user message saved on Host A, got len=%d err=%v", len(msgsA), err)
	}
	if !strings.Contains(msgsA[0].Content, "远端主机") {
		t.Fatalf("unexpected user message content on Host A: %q", msgsA[0].Content)
	}

	// 2. Host B calls getChatSession -> overlays messages from Host A via peer.getChatSession!
	detRaw, err := svcB.Call(ctx, "getChatSession", json.RawMessage(`{"id":"`+localSessID+`"}`))
	if err != nil {
		t.Fatalf("getChatSession on Host B failed: %v", err)
	}
	det, ok := detRaw.(*domain.ChatSessionDetail)
	if !ok || det == nil {
		t.Fatalf("expected *domain.ChatSessionDetail, got %T", detRaw)
	}
	if len(det.Messages) == 0 || !strings.Contains(det.Messages[0].Content, "远端主机") {
		t.Fatalf("expected Host B getChatSession to overlay Host A messages, got %+v", det.Messages)
	}
	if det.Messages[0].SessionID != localSessID {
		t.Fatalf("expected overlaid message sessionId normalized to %s, got %s", localSessID, det.Messages[0].SessionID)
	}

	// 3. Host B calls stopChatTurn -> routes to Host A via peer.stopChatTurn!
	stopRaw, err := svcB.Call(ctx, "stopChatTurn", json.RawMessage(`{"sessionId":"`+localSessID+`"}`))
	if err != nil {
		t.Fatalf("stopChatTurn on Host B failed: %v", err)
	}
	stopMap, _ := stopRaw.(map[string]any)
	if gotRH, _ := stopMap["remoteHostId"].(string); gotRH != hostAID {
		t.Fatalf("expected stopChatTurn routed to %s, got %+v", hostAID, stopMap)
	}

	// 4. Verify peer allowlist permits all new chat peer actions for desktop_peer and denies them for mobile.
	for _, act := range []string{
		"peer.getChatSession", "peer.sendChatMessage", "peer.stopChatTurn",
		"peer.regenerateChatMessage", "peer.editAndResendChatMessage", "peer.generateChatTitle",
		"peer.updateChatQueuedMessage", "peer.removeChatQueuedMessage",
		"peer.reorderChatQueuedMessages", "peer.clearChatQueuedMessages",
		"peer.sendChatQueuedMessageNow",
	} {
		if !connect.IsPeerActionAllowed(connect.PeerRoleDesktopPeer, act) {
			t.Fatalf("expected desktop_peer allowed for %s", act)
		}
		if connect.IsPeerActionAllowed(connect.PeerRoleMobile, act) {
			t.Fatalf("expected mobile DENIED for %s", act)
		}
	}
}
