package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	synceng "starhelm/internal/sync"
	"starhelm/internal/sync/mailbox"
)

func TestWave33CrossHostLargeAttachmentBlobOffload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	sharedMB := mailbox.NewMemoryMailbox(true)
	mbFactory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return sharedMB, nil
	}

	// Boot Host B (owner/receiver) with real Sync Engine + real Connect HTTP listener.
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
	now := time.Now().UTC()
	if err := stB.SaveTask(ctx, domain.Task{
		ID:        "task_on_B",
		SyncKey:   "local:wave33-large-att-1",
		Source:    domain.SourceLocal,
		Title:     "Host B target task",
		Status:    domain.StatusRunning,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}
	engB := synceng.NewEngine(synceng.EngineOptions{Store: stB, MailboxFactory: mbFactory})
	if err := engB.Init(ctx); err != nil {
		t.Fatalf("engB.Init: %v", err)
	}
	defer engB.Close()

	schedB := scheduler.New(stB, probe.New(), sources.NewSyncer(stB), agents.NewRegistry(), nil, func(string, any) {})
	svcB := NewService(stB, schedB, nil, nil, true)
	svcB.SetSyncEngine(engB)

	var mu sync.Mutex
	var capturedPayloads []map[string]any
	mgrB := connect.NewManager(connect.Options{
		Store: stB,
		RPCFn: func(c context.Context, action string, raw json.RawMessage) (any, error) {
			if action == "attachBytes" {
				var mp map[string]any
				_ = json.Unmarshal(raw, &mp)
				mu.Lock()
				capturedPayloads = append(capturedPayloads, mp)
				mu.Unlock()
			}
			if action == "dispatch" {
				return map[string]any{"task": map[string]any{"id": "task_on_B", "status": "running", "ownerHostId": "host_B"}}, nil
			}
			return svcB.Call(c, action, raw)
		},
	})
	defer mgrB.Close()
	mgrB.OnSettingsChanged(ctx)
	svcB.SetConnectManager(mgrB)

	// Boot Host A (sender) with real Sync Engine + real Connect HTTP listener.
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
	engA := synceng.NewEngine(synceng.EngineOptions{Store: stA, MailboxFactory: mbFactory})
	if err := engA.Init(ctx); err != nil {
		t.Fatalf("engA.Init: %v", err)
	}
	defer engA.Close()

	if _, _, err := engA.CreateSpace(ctx, synceng.CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("engA.CreateSpace: %v", err)
	}
	joinID, err := engB.GetJoinIdentity(ctx)
	if err != nil {
		t.Fatalf("engB.GetJoinIdentity: %v", err)
	}
	if _, err := engA.ApproveJoinMember(ctx, domain.SyncGroupMember{
		HostID:       joinID.HostID,
		HostName:     joinID.HostName,
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       joinID.PubKey,
		X25519PubKey: joinID.X25519PubKey,
	}); err != nil {
		t.Fatalf("engA.ApproveJoinMember: %v", err)
	}
	pairSess, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("engA.StartPairing: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatalf("engB.JoinSpace: %v", err)
	}

	schedA := scheduler.New(stA, probe.New(), sources.NewSyncer(stA), agents.NewRegistry(), nil, func(string, any) {})
	svcA := NewService(stA, schedA, nil, nil, true)
	svcA.SetSyncEngine(engA)
	mgrA := connect.NewManager(connect.Options{Store: stA, RPCFn: svcA.Call, SnapFn: schedA.Snapshot})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)
	svcA.SetConnectManager(mgrA)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, _ := mgrB.HostIdentity()
	connOn := true
	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
	}
	coordA := &stubAppSyncCoord{
		enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_wave33",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_wave33", HostID: hostAID, HostName: "Desktop-A", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrB.LocalBridgeURL()}, LastHeartbeat: now},
			},
		},
	}
	coordB := &stubAppSyncCoord{enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_wave33"}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_wave33", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)
	svcA.syncStatusFn = coordA.Status

	if err := stA.SaveTask(ctx, domain.Task{
		ID:            "task_on_A",
		SyncKey:       "local:wave33-large-att-1",
		Source:        domain.SourceLocal,
		Title:         "Host A remote-owned task",
		Status:        domain.StatusRunning,
		OwnerHostID:   hostBID,
		OwnerHostName: "Desktop-B",
		CreatedAt:     now,
		UpdatedAt:     now,
	}); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}

	// 1. Forward a 3 MiB local file via forwardLocalFileToRemotePeer over REAL HTTP /api/rpc (4 MiB cap).
	// Direct inline base64 would double-wrap to ~5.3 MiB and fail HTTP 413; Sync Space offload must succeed!
	largeBytes1 := bytes.Repeat([]byte("W33A"), (3*1024*1024)/4)
	largeSum1 := sha256.Sum256(largeBytes1)
	largeSHA1 := hex.EncodeToString(largeSum1[:])
	localFile := filepath.Join(t.TempDir(), "trace_3mb.bin")
	if err := os.WriteFile(localFile, largeBytes1, 0o644); err != nil {
		t.Fatalf("write localFile: %v", err)
	}

	remote := &remoteTaskOwner{
		TaskID:      "task_on_A",
		SyncKey:     "local:wave33-large-att-1",
		OwnerHostID: hostBID,
		OwnerName:   "Desktop-B",
	}
	attRes, err := svcA.forwardLocalFileToRemotePeer(ctx, remote, localFile, false)
	if err != nil {
		t.Fatalf("forwardLocalFileToRemotePeer 3MiB failed: %v", err)
	}
	attMap, _ := attRes.(map[string]any)
	storedPath, _ := attMap["storedPath"].(string)
	if strings.TrimSpace(storedPath) == "" {
		t.Fatalf("expected Host B storedPath in attachment result, got %+v", attRes)
	}
	gotDiskBytes, err := os.ReadFile(storedPath)
	if err != nil {
		t.Fatalf("read Host B materialized file %q: %v", storedPath, err)
	}
	if !bytes.Equal(gotDiskBytes, largeBytes1) {
		t.Fatalf("Host B materialized bytes mismatch: got len=%d want len=%d", len(gotDiskBytes), len(largeBytes1))
	}

	mu.Lock()
	if len(capturedPayloads) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 peer.attachBytes RPC on Host B, got %d", len(capturedPayloads))
	}
	wirePayload := capturedPayloads[0]
	mu.Unlock()
	if b64, _ := wirePayload["dataBase64"].(string); b64 != "" {
		t.Fatalf("expected >2MiB peer.attachBytes to omit dataBase64, got len=%d", len(b64))
	}
	if sha, _ := wirePayload["blobSha256"].(string); !strings.EqualFold(sha, largeSHA1) {
		t.Fatalf("expected blobSha256=%s, got %q", largeSHA1, sha)
	}
	if sz, _ := wirePayload["sizeBytes"].(float64); int64(sz) != int64(len(largeBytes1)) {
		t.Fatalf("expected sizeBytes=%d, got %v", len(largeBytes1), wirePayload["sizeBytes"])
	}

	// 2. Also verify remote attachBytes RPC with 3 MiB dataBase64 offloads via Sync Space blob!
	largeBytes2 := bytes.Repeat([]byte("B33Z"), (3*1024*1024)/4)
	largeSum2 := sha256.Sum256(largeBytes2)
	largeSHA2 := hex.EncodeToString(largeSum2[:])
	attachRaw, _ := json.Marshal(map[string]any{
		"taskId":     "task_on_A",
		"name":       "pasted_3mb.bin",
		"mimeType":   "application/octet-stream",
		"dataBase64": base64.StdEncoding.EncodeToString(largeBytes2),
		"deliverNow": true,
	})
	res2, err := svcA.Call(ctx, "attachBytes", attachRaw)
	if err != nil {
		t.Fatalf("remote attachBytes 3MiB failed: %v", err)
	}
	res2Map, _ := res2.(map[string]any)
	sp2, _ := res2Map["storedPath"].(string)
	if sp2 == "" {
		t.Fatalf("expected storedPath from remote attachBytes 3MiB, got %+v", res2)
	}
	disk2, err := os.ReadFile(sp2)
	if err != nil || !bytes.Equal(disk2, largeBytes2) {
		t.Fatalf("expected exact 3MiB bytes materialized on Host B for remote attachBytes, err=%v len=%d", err, len(disk2))
	}
	attsB, _ := stB.ListAttachments(ctx, "task_on_B")
	foundSHA2 := false
	for _, a := range attsB {
		if strings.EqualFold(a.BlobSHA256, largeSHA2) {
			foundSHA2 = true
			break
		}
	}
	if !foundSHA2 {
		t.Fatalf("expected Host B attachment record stamped with blobSha256=%s, got %+v", largeSHA2, attsB)
	}

	// 2b. Verify widget preflight remote dispatch (submitDesktopWidgetPreflight) with a 3 MiB attachment
	// also offloads via Sync Space blob without exceeding 4 MiB /api/rpc limit.
	if err := stB.SaveTask(ctx, domain.Task{
		ID:        "task_preflight_B",
		SyncKey:   "local:wave33-preflight-1",
		Source:    domain.SourceLocal,
		Title:     "Preflight 3MiB target on B",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask preflight B: %v", err)
	}
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "task_preflight_A",
		SyncKey:   "local:wave33-preflight-1",
		Source:    domain.SourceLocal,
		Title:     "Preflight 3MiB test",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask preflight A: %v", err)
	}
	largeBytes3 := bytes.Repeat([]byte("P33F"), (3*1024*1024)/4)
	largeSum3 := sha256.Sum256(largeBytes3)
	largeSHA3 := hex.EncodeToString(largeSum3[:])
	pfRaw, _ := json.Marshal(map[string]any{
		"taskIds":      []string{"task_preflight_A"},
		"stationId":    string(domain.StationClaude),
		"strategy":     "single",
		"isCodeTask":   false,
		"targetHostId": hostBID,
		"attachments": []domain.AttachmentInput{
			{
				Name:       "preflight_3mb.bin",
				MimeType:   "application/octet-stream",
				DataBase64: base64.StdEncoding.EncodeToString(largeBytes3),
			},
		},
	})
	if _, err := svcA.Call(ctx, "submitDesktopWidgetPreflight", pfRaw); err != nil {
		t.Fatalf("submitDesktopWidgetPreflight 3MiB failed: %v", err)
	}
	attsBAfterPF, _ := stB.ListAttachments(ctx, "task_preflight_B")
	foundSHA3 := false
	for _, a := range attsBAfterPF {
		if strings.EqualFold(a.BlobSHA256, largeSHA3) {
			if b, rErr := os.ReadFile(a.StoredPath); rErr == nil && bytes.Equal(b, largeBytes3) {
				foundSHA3 = true
				break
			}
		}
	}
	if !foundSHA3 {
		t.Fatalf("expected preflight 3MiB attachment offloaded & materialized on Host B (sha=%s), got %+v", largeSHA3, attsBAfterPF)
	}

	// 3. Verify Host B rejects mismatched sizeBytes on blobSha256 attachBytes.
	badSizeReq, _ := json.Marshal(map[string]any{
		"taskId":     "task_on_B",
		"name":       "tampered.bin",
		"mimeType":   "application/octet-stream",
		"blobSha256": largeSHA2,
		"sizeBytes":  int64(12345),
		"deliverNow": true,
	})
	if _, err := svcB.Call(connect.WithIncomingPeerRPC(ctx), "attachBytes", badSizeReq); err == nil {
		t.Fatal("expected Host B attachBytes to reject mismatched sizeBytes")
	}

	// 4. Verify when Sync Space is DISABLED, forwarding a >2 MiB file returns a clear 2MB limit error
	// without attempting to push over /api/rpc.
	svcA.SetSyncEngine(nil)
	var rpcCalledAfterDisable atomic.Bool
	svcA.callRemoteOwnerActionFn = func(ctx context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error) {
		rpcCalledAfterDisable.Store(true)
		return connectproto.MobileRPCResponse{OK: true}, nil
	}
	_, err = svcA.forwardLocalFileToRemotePeer(ctx, remote, localFile, false)
	if err == nil {
		t.Fatal("expected 2 MiB limit error when Sync Space is disabled")
	}
	if !strings.Contains(err.Error(), "2MB") || !strings.Contains(err.Error(), "20MB") {
		t.Fatalf("expected actionable Chinese error mentioning 2MB and 20MB, got: %v", err)
	}
	if rpcCalledAfterDisable.Load() {
		t.Fatal("expected no /api/rpc call when >2MiB file is rejected with Sync Space disabled")
	}

	_, err = svcA.Call(ctx, "attachBytes", attachRaw)
	if err == nil {
		t.Fatal("expected remote attachBytes >2MiB to fail cleanly when Sync Space is disabled")
	}
	if !strings.Contains(err.Error(), "2MB") || !strings.Contains(err.Error(), "20MB") {
		t.Fatalf("expected actionable Chinese error mentioning 2MB and 20MB on attachBytes, got: %v", err)
	}
	if rpcCalledAfterDisable.Load() {
		t.Fatal("expected no /api/rpc call on attachBytes when >2MiB file is rejected with Sync Space disabled")
	}
}

func TestWave33StageDispatchInlinePromptPreservesConcurrentMutations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	tmpDir := t.TempDir()
	localRef := filepath.Join(tmpDir, "spec.md")
	if err := os.WriteFile(localRef, []byte("# wave33 spec"), 0o644); err != nil {
		t.Fatalf("write localRef: %v", err)
	}

	now := time.Now().UTC()
	for _, tk := range []domain.Task{
		{
			ID:         "task_multi_1",
			SyncKey:    "local:w33-multi-1",
			Source:     domain.SourceLocal,
			Title:      "Original Title 1",
			Status:     domain.StatusInbox,
			Phase:      "queued",
			Priority:   2,
			ExtraNotes: "请阅读 " + localRef,
			CreatedAt:  now,
			UpdatedAt:  now,
		},
		{
			ID:        "task_multi_2",
			SyncKey:   "local:w33-multi-2",
			Source:    domain.SourceLocal,
			Title:     "Original Title 2",
			Status:    domain.StatusInbox,
			CreatedAt: now,
			UpdatedAt: now,
		},
	} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	// Simulate a concurrent title/status/phase/priority mutation on task_multi_1
	// while stageInlinePromptPathsForRemotePeer is uploading the file to Host B.
	mutated := false
	svc.callRemoteOwnerActionFn = func(callCtx context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error) {
		if action == "peer.attachBytes" && !mutated {
			mutated = true
			if _, uErr := st.UpdateTask(callCtx, "task_multi_1", func(cur *domain.Task) (bool, error) {
				cur.Title = "Concurrently Updated Title"
				cur.Status = domain.StatusRunning
				cur.Phase = "executing"
				cur.Priority = 5
				return true, nil
			}); uErr != nil {
				t.Errorf("concurrent UpdateTask failed: %v", uErr)
			}
			return connectproto.MobileRPCResponse{
				OK:   true,
				Data: map[string]any{"storedPath": "/remote/hostB/attachments/att_1_spec.md"},
			}, nil
		}
		return connectproto.MobileRPCResponse{OK: true}, nil
	}

	req := domain.DispatchRequest{
		TaskIDs:  []string{"task_multi_1", "task_multi_2"},
		Strategy: "split",
	}
	svc.stageDispatchInlinePromptPathsForRemotePeer(
		ctx,
		&req,
		"host_B",
		[]string{"task_multi_1", "task_multi_2"},
		[]string{"local:w33-multi-1", "local:w33-multi-2"},
	)

	got, err := st.GetTask(ctx, "task_multi_1")
	if err != nil || got == nil {
		t.Fatalf("GetTask task_multi_1: %v", err)
	}
	if got.ExtraNotes != "请阅读 /remote/hostB/attachments/att_1_spec.md" {
		t.Fatalf("expected ExtraNotes rewritten to Host B storedPath, got %q", got.ExtraNotes)
	}
	if got.Title != "Concurrently Updated Title" {
		t.Fatalf("concurrent Title mutation was lost! got %q", got.Title)
	}
	if got.Status != domain.StatusRunning {
		t.Fatalf("concurrent Status mutation was lost! got %q", got.Status)
	}
	if got.Phase != "executing" {
		t.Fatalf("concurrent Phase mutation was lost! got %q", got.Phase)
	}
	if got.Priority != 5 {
		t.Fatalf("concurrent Priority mutation was lost! got %d", got.Priority)
	}
}

func TestWave33GetRemoteTaskScreenMonotonicPersistenceAndFTS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Boot Host B serving controlled mobile.getTaskScreen responses over real Connect HTTP.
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

	type screenResp struct {
		screen string
		seq    uint64
		live   bool
		gate   chan struct{}
	}
	var respMu sync.Mutex
	var nextResp screenResp
	var queuedResps []screenResp

	mgrB := connect.NewManager(connect.Options{
		Store: stB,
		RPCFn: func(c context.Context, action string, raw json.RawMessage) (any, error) {
			if action == "getTaskScreen" {
				respMu.Lock()
				cur := nextResp
				if len(queuedResps) > 0 {
					cur = queuedResps[0]
					queuedResps = queuedResps[1:]
				}
				respMu.Unlock()
				if cur.gate != nil {
					select {
					case <-cur.gate:
					case <-c.Done():
						return nil, c.Err()
					}
				}
				return map[string]any{
					"screen": cur.screen,
					"seq":    cur.seq,
					"live":   cur.live,
				}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	defer mgrB.Close()
	mgrB.OnSettingsChanged(ctx)

	// Boot Host A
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
	now := time.Now().UTC()
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "task_scr_1",
		SyncKey:   "local:w33-scr-1",
		Source:    domain.SourceLocal,
		Title:     "Remote screen monotonic test",
		Status:    domain.StatusRunning,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}

	schedA := scheduler.New(stA, probe.New(), sources.NewSyncer(stA), agents.NewRegistry(), nil, func(string, any) {})
	svcA := NewService(stA, schedA, nil, nil, true)
	mgrA := connect.NewManager(connect.Options{Store: stA, RPCFn: svcA.Call, SnapFn: schedA.Snapshot})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)
	svcA.SetConnectManager(mgrA)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, _ := mgrB.HostIdentity()
	connOn := true
	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
	}
	coordA := &stubAppSyncCoord{
		enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_w33_scr",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_w33_scr", HostID: hostAID, HostName: "Desktop-A", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrB.LocalBridgeURL()}, LastHeartbeat: now},
			},
		},
	}
	coordB := &stubAppSyncCoord{enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_w33_scr"}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_w33_scr", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)
	svcA.syncStatusFn = coordA.Status

	remote := &remoteTaskOwner{
		TaskID:      "task_scr_1",
		SyncKey:     "local:w33-scr-1",
		OwnerHostID: hostBID,
		OwnerName:   "Desktop-B",
		Task:        &domain.Task{ID: "task_scr_1", Status: domain.StatusRunning},
	}

	// 1. Newer seq=20 persists cleanly.
	respMu.Lock()
	nextResp = screenResp{screen: "NEWER_SCREEN_SEQ_20", seq: 20, live: true}
	respMu.Unlock()
	res1 := svcA.getRemoteTaskScreen(ctx, remote)
	if res1["screen"] != "NEWER_SCREEN_SEQ_20" {
		t.Fatalf("unexpected screen res1: %+v", res1)
	}
	svcA.remoteScreenPersistWG.Wait()
	gotScr, err := stA.GetTaskScreen(ctx, "task_scr_1")
	if err != nil || gotScr != "NEWER_SCREEN_SEQ_20" {
		t.Fatalf("expected persisted screen NEWER_SCREEN_SEQ_20, got %q (err=%v)", gotScr, err)
	}

	// 2. Stale lower seq=10 MUST NOT overwrite NEWER_SCREEN_SEQ_20.
	respMu.Lock()
	nextResp = screenResp{screen: "STALE_SCREEN_SEQ_10", seq: 10, live: true}
	respMu.Unlock()
	_ = svcA.getRemoteTaskScreen(ctx, remote)
	svcA.remoteScreenPersistWG.Wait()
	gotScr, err = stA.GetTaskScreen(ctx, "task_scr_1")
	if err != nil || gotScr != "NEWER_SCREEN_SEQ_20" {
		t.Fatalf("stale lower seq=10 regressed persisted screen! got %q (err=%v)", gotScr, err)
	}

	// 3. Concurrent out-of-order responses: slow request (seq=22) starts first, fast request (seq=25) finishes first,
	// then slow request unblocks -> persisted screen MUST remain SEQ_25.
	slowGate := make(chan struct{})
	respMu.Lock()
	queuedResps = []screenResp{
		{screen: "SLOWER_SCREEN_SEQ_22", seq: 22, live: true, gate: slowGate},
		{screen: "FASTER_SCREEN_SEQ_25", seq: 25, live: true},
	}
	respMu.Unlock()

	var slowDone sync.WaitGroup
	slowDone.Add(1)
	go func() {
		defer slowDone.Done()
		_ = svcA.getRemoteTaskScreen(ctx, remote)
	}()
	// Give the slow request a moment to reach Host B handler before issuing the faster request.
	time.Sleep(60 * time.Millisecond)
	_ = svcA.getRemoteTaskScreen(ctx, remote)
	svcA.remoteScreenPersistWG.Wait()

	close(slowGate)
	slowDone.Wait()
	svcA.remoteScreenPersistWG.Wait()

	gotScr, err = stA.GetTaskScreen(ctx, "task_scr_1")
	if err != nil || gotScr != "FASTER_SCREEN_SEQ_25" {
		t.Fatalf("out-of-order slower seq=22 regressed seq=25! got %q (err=%v)", gotScr, err)
	}

	// 4. Final !live screen (seq=30) must persist AND trigger IndexTaskScreenFTS so SearchTaskLogs finds it!
	remoteDone := &remoteTaskOwner{
		TaskID:      "task_scr_1",
		SyncKey:     "local:w33-scr-1",
		OwnerHostID: hostBID,
		OwnerName:   "Desktop-B",
		Task:        &domain.Task{ID: "task_scr_1", Status: domain.StatusReview},
	}
	respMu.Lock()
	nextResp = screenResp{screen: "FINAL_COMPLETED_W33_FTS_MARKER", seq: 30, live: false}
	respMu.Unlock()
	_ = svcA.getRemoteTaskScreen(ctx, remoteDone)
	svcA.remoteScreenPersistWG.Wait()

	gotScr, err = stA.GetTaskScreen(ctx, "task_scr_1")
	if err != nil || gotScr != "FINAL_COMPLETED_W33_FTS_MARKER" {
		t.Fatalf("expected final screen persisted, got %q (err=%v)", gotScr, err)
	}
	hits, err := stA.SearchTaskLogs(ctx, "FINAL_COMPLETED_W33_FTS_MARKER", 10)
	if err != nil {
		t.Fatalf("SearchTaskLogs: %v", err)
	}
	if len(hits["task_scr_1"]) == 0 {
		t.Fatalf("expected !live remote screen to be indexed via IndexTaskScreenFTS, got hits=%v", hits)
	}
}
