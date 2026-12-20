package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	"starhelm/internal/updater"
)

func makeTinyTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, color.RGBA{R: 20, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestWave9_RenameSyncMemberPreservedAcrossSaveSettings(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mb := mailbox.NewMemoryMailbox(true)
	eng := synceng.NewEngine(synceng.EngineOptions{
		Store: st,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return mb, nil
		},
	})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("eng.Init: %v", err)
	}
	_, stCreated, err := eng.CreateSpace(ctx, synceng.CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	})
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	svc.SetSyncEngine(eng)

	selfHostID := stCreated.HostID
	renameRaw, _ := json.Marshal(map[string]any{
		"hostId":     selfHostID,
		"customName": "主力工作站-A",
	})
	if _, err := svc.Call(ctx, "renameSyncMember", renameRaw); err != nil {
		t.Fatalf("renameSyncMember failed: %v", err)
	}

	// Simulate Settings modal submitting a stale draft whose syncMemberAliases is omitted / empty!
	cfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if cfg.SyncMemberAliases[selfHostID] != "主力工作站-A" {
		t.Fatalf("expected alias saved before saveSettings, got %+v", cfg.SyncMemberAliases)
	}
	cfg.SyncMemberAliases = nil
	cfg.SplitMaxConcurrency = 5
	saveRaw, _ := json.Marshal(cfg)
	if _, err := svc.Call(ctx, "saveSettings", saveRaw); err != nil {
		t.Fatalf("saveSettings failed: %v", err)
	}

	after, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings after: %v", err)
	}
	if after.SyncMemberAliases[selfHostID] != "主力工作站-A" {
		t.Fatalf("expected SyncMemberAliases preserved after saveSettings, got %+v", after.SyncMemberAliases)
	}
	if after.SplitMaxConcurrency != 5 {
		t.Fatalf("expected SplitMaxConcurrency=5 persisted, got %d", after.SplitMaxConcurrency)
	}
}

func TestWave9_AttachBytesStoredPathInlineRewriteAndLargeBlobSync(t *testing.T) {
	ctx := context.Background()

	// Boot Host B (receiver with real scheduler so attachBytes writes actual files to Host B's disk).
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

	now := time.Now().UTC().Truncate(time.Second)
	if err := stB.SaveTask(ctx, domain.Task{
		ID:        "task_on_B",
		SyncKey:   "local:wave9-inline-1",
		Source:    domain.SourceLocal,
		Title:     "Inline path rewrite test",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}

	var mu sync.Mutex
	var capturedDispatchNotes []string
	var capturedSteerText string
	var peerAttachRespStoredPath string

	mgrB := connect.NewManager(connect.Options{
		Store: stB,
		RPCFn: func(c context.Context, action string, raw json.RawMessage) (any, error) {
			switch action {
			case "attachBytes":
				res, aErr := svcB.Call(c, "attachBytes", raw)
				if aErr == nil {
					if mp, ok := res.(map[string]any); ok {
						mu.Lock()
						if sp, _ := mp["storedPath"].(string); sp != "" {
							peerAttachRespStoredPath = sp
						}
						mu.Unlock()
					}
				}
				return res, aErr
			case "dispatch":
				var p struct {
					ExtraNotes string `json:"extraNotes"`
				}
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				capturedDispatchNotes = append(capturedDispatchNotes, p.ExtraNotes)
				mu.Unlock()
				return map[string]any{"task": map[string]any{"id": "task_on_B", "status": "running", "ownerHostId": "host_B"}}, nil
			case "sendSteer":
				var p struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				capturedSteerText = p.Text
				mu.Unlock()
				return map[string]any{"ok": true, "task": map[string]any{"id": "task_on_B", "status": "running"}}, nil
			default:
				return svcB.Call(c, action, raw)
			}
		},
	})
	defer mgrB.Close()
	mgrB.OnSettingsChanged(ctx)
	svcB.SetConnectManager(mgrB)

	// Boot Host A (sender with real synceng.Engine backed by MemoryMailbox).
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
	sharedMB := mailbox.NewMemoryMailbox(true)
	engA := synceng.NewEngine(synceng.EngineOptions{
		Store: stA,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return sharedMB, nil
		},
	})
	if err := engA.Init(ctx); err != nil {
		t.Fatalf("engA.Init: %v", err)
	}
	if _, _, err := engA.CreateSpace(ctx, synceng.CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("engA.CreateSpace: %v", err)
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
		enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_wave9",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_wave9", HostID: hostAID, HostName: "Desktop-A", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrB.LocalBridgeURL()}, LastHeartbeat: now},
			},
		},
	}
	coordB := &stubAppSyncCoord{enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_wave9"}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_wave9", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)
	svcA.syncStatusFn = coordA.Status

	// 1. Verify attachBytes returns storedPath on both first attach and deduplicated attach.
	directReq, _ := json.Marshal(map[string]any{
		"taskId":     "task_on_B",
		"name":       "verify_stored.txt",
		"mimeType":   "text/plain",
		"dataBase64": base64.StdEncoding.EncodeToString([]byte("stored-path-check")),
		"deliverNow": false,
	})
	attRes1, err := svcB.Call(connect.WithIncomingPeerRPC(ctx), "attachBytes", directReq)
	if err != nil {
		t.Fatalf("attachBytes #1 failed: %v", err)
	}
	sp1, _ := attRes1.(map[string]any)["storedPath"].(string)
	if strings.TrimSpace(sp1) == "" {
		t.Fatalf("expected attachBytes #1 to return non-empty storedPath, got %+v", attRes1)
	}
	attRes2, err := svcB.Call(connect.WithIncomingPeerRPC(ctx), "attachBytes", directReq)
	if err != nil {
		t.Fatalf("attachBytes #2 failed: %v", err)
	}
	sp2, _ := attRes2.(map[string]any)["storedPath"].(string)
	if sp2 != sp1 {
		t.Fatalf("expected deduped attachBytes #2 to return same storedPath %q, got %q", sp1, sp2)
	}

	// Prepare Host A local files for inline prompt test & large blob / SourceMedia sync test.
	tmpRoot := t.TempDir()
	localRepoDir := filepath.Join(tmpRoot, "my-repo")
	if err := os.MkdirAll(localRepoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	repoFile := filepath.Join(localRepoDir, "main.go")
	if err := os.WriteFile(repoFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write repoFile: %v", err)
	}

	extDirWithSpace := filepath.Join(tmpRoot, "my notes")
	if err := os.MkdirAll(extDirWithSpace, 0o755); err != nil {
		t.Fatalf("mkdir extDirWithSpace: %v", err)
	}
	smallPNGBytes := makeTinyTestPNG(t)
	extQuotedPNG := filepath.Join(extDirWithSpace, "shot 1.png")
	if err := os.WriteFile(extQuotedPNG, smallPNGBytes, 0o644); err != nil {
		t.Fatalf("write extQuotedPNG: %v", err)
	}
	extUnquotedLog := filepath.Join(tmpRoot, "err.log")
	if err := os.WriteFile(extUnquotedLog, []byte("panic: nil pointer"), 0o644); err != nil {
		t.Fatalf("write extUnquotedLog: %v", err)
	}
	extExe := filepath.Join(tmpRoot, "tool.exe")
	if err := os.WriteFile(extExe, []byte("MZ-not-allowed"), 0o644); err != nil {
		t.Fatalf("write extExe: %v", err)
	}
	nonExistentPath := filepath.Join(tmpRoot, "does_not_exist.png")

	largeBytes := bytes.Repeat([]byte("L"), 2*1024*1024+4096) // > 2MB
	largeSum := sha256.Sum256(largeBytes)
	largeSHA := hex.EncodeToString(largeSum[:])
	extLargeInline := filepath.Join(tmpRoot, "big_trace.bin")
	if err := os.WriteFile(extLargeInline, largeBytes, 0o644); err != nil {
		t.Fatalf("write extLargeInline: %v", err)
	}

	// Also attach a > 2MB task attachment and a local SourceMedia item (both with empty BlobSHA256) to task_on_A!
	largeAttBytes := bytes.Repeat([]byte("A"), 2*1024*1024+8192)
	largeAttSum := sha256.Sum256(largeAttBytes)
	largeAttSHA := hex.EncodeToString(largeAttSum[:])
	largeAttPath := filepath.Join(tmpRoot, "preattached_3mb.bin")
	if err := os.WriteFile(largeAttPath, largeAttBytes, 0o644); err != nil {
		t.Fatalf("write largeAttPath: %v", err)
	}

	srcMediaBytes := makeTinyTestPNG(t)
	srcMediaSum := sha256.Sum256(srcMediaBytes)
	srcMediaSHA := hex.EncodeToString(srcMediaSum[:])
	srcMediaPath := filepath.Join(tmpRoot, "dt_source_pic.png")
	if err := os.WriteFile(srcMediaPath, srcMediaBytes, 0o644); err != nil {
		t.Fatalf("write srcMediaPath: %v", err)
	}

	if err := stA.SaveTask(ctx, domain.Task{
		ID:       "task_on_A",
		SyncKey:  "local:wave9-inline-1",
		Source:   domain.SourceLocal,
		Title:    "Inline path rewrite test",
		Status:   domain.StatusInbox,
		RepoPath: localRepoDir,
		SourceMedia: []domain.SourceMedia{
			{
				ID:        "sm_local_1",
				Name:      "dt_source_pic.png",
				Kind:      "image",
				MimeType:  "image/png",
				LocalPath: srcMediaPath,
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}
	if err := stA.SaveAttachment(ctx, domain.Attachment{
		ID:         "att_large_A",
		TaskID:     "task_on_A",
		Name:       "preattached_3mb.bin",
		StoredPath: largeAttPath,
		SizeBytes:  int64(len(largeAttBytes)),
		MimeType:   "application/octet-stream",
	}); err != nil {
		t.Fatalf("SaveAttachment large A: %v", err)
	}

	// 2. Dispatch task_on_A from Host A -> Host B with inline prompt paths!
	notes := fmt.Sprintf(
		`请参考截图 "%s"，日志 %s，大文件 %s，仓库内文件 %s，不存在路径 %s，以及可执行文件 %s。`,
		extQuotedPNG, extUnquotedLog, extLargeInline, repoFile, nonExistentPath, extExe,
	)
	dispRaw, _ := json.Marshal(domain.DispatchRequest{
		TaskIDs:      []string{"task_on_A"},
		StationID:    domain.StationClaude,
		Strategy:     "single",
		RepoPath:     localRepoDir,
		IsCodeTask:   true,
		ExtraNotes:   notes,
		TargetHostID: hostBID,
	})
	if _, err := svcA.Call(ctx, "dispatch", dispRaw); err != nil {
		t.Fatalf("remote dispatch failed: %v", err)
	}

	mu.Lock()
	if len(capturedDispatchNotes) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 remote dispatch call on Host B, got %d", len(capturedDispatchNotes))
	}
	gotNotes := capturedDispatchNotes[0]
	gotPeerSP := peerAttachRespStoredPath
	mu.Unlock()

	if gotPeerSP == "" {
		t.Fatalf("expected peer.attachBytes to return storedPath")
	}
	// External <= 2MB paths MUST be rewritten away from Host A's paths to Host B's stored paths!
	if strings.Contains(gotNotes, extQuotedPNG) {
		t.Fatalf("expected quoted Host A PNG path to be rewritten, got notes: %s", gotNotes)
	}
	if strings.Contains(gotNotes, extUnquotedLog) {
		t.Fatalf("expected unquoted Host A log path to be rewritten, got notes: %s", gotNotes)
	}
	// Repo file, nonexistent path, and .exe MUST stay untouched!
	if !strings.Contains(gotNotes, repoFile) {
		t.Fatalf("expected repoFile %q to remain untouched, got notes: %s", repoFile, gotNotes)
	}
	if !strings.Contains(gotNotes, nonExistentPath) {
		t.Fatalf("expected nonexistent path %q to remain untouched, got notes: %s", nonExistentPath, gotNotes)
	}
	if !strings.Contains(gotNotes, extExe) {
		t.Fatalf("expected .exe path %q to remain untouched, got notes: %s", extExe, gotNotes)
	}
	// Large > 2MB inline file MUST be uploaded to Sync Space blob store + inline hint appended!
	if !strings.Contains(gotNotes, "(已跨端同步为附件: big_trace.bin)") {
		t.Fatalf("expected >2MB inline file hint in rewritten notes, got: %s", gotNotes)
	}
	dlLargeInline, err := engA.DownloadBlob(ctx, largeSHA)
	if err != nil || !bytes.Equal(dlLargeInline, largeBytes) {
		t.Fatalf("expected >2MB inline file uploaded to encrypted blob store, err=%v len=%d", err, len(dlLargeInline))
	}

	// Verify Host B actually materialized the transferred small files onto Host B's disk!
	attsOnB, _ := stB.ListAttachments(ctx, "task_on_B")
	foundPNGOnB := false
	foundLogOnB := false
	for _, a := range attsOnB {
		if a.Name == "shot 1.png" && strings.Contains(gotNotes, a.StoredPath) {
			if b, rErr := os.ReadFile(a.StoredPath); rErr == nil && bytes.Equal(b, smallPNGBytes) {
				foundPNGOnB = true
			}
		}
		if a.Name == "err.log" && strings.Contains(gotNotes, a.StoredPath) {
			if b, rErr := os.ReadFile(a.StoredPath); rErr == nil && string(b) == "panic: nil pointer" {
				foundLogOnB = true
			}
		}
	}
	if !foundPNGOnB || !foundLogOnB {
		t.Fatalf("expected Host B storedPaths in rewritten notes and bytes on disk: png=%v log=%v notes=%s attsB=%+v", foundPNGOnB, foundLogOnB, gotNotes, attsOnB)
	}

	// 3. Verify ensureTasksAndAttachmentsSyncedToPeer synchronously uploaded >2MB pre-existing attachment & SourceMedia blobs!
	dlLargeAtt, err := engA.DownloadBlob(ctx, largeAttSHA)
	if err != nil || !bytes.Equal(dlLargeAtt, largeAttBytes) {
		t.Fatalf("expected >2MB task attachment uploaded to blob store, err=%v len=%d", err, len(dlLargeAtt))
	}
	dlSrcMedia, err := engA.DownloadBlob(ctx, srcMediaSHA)
	if err != nil || !bytes.Equal(dlSrcMedia, srcMediaBytes) {
		t.Fatalf("expected SourceMedia blob uploaded to blob store, err=%v len=%d", err, len(dlSrcMedia))
	}
	tkA, _ := stA.GetTaskMeta(ctx, "task_on_A")
	if tkA == nil || len(tkA.SourceMedia) == 0 || tkA.SourceMedia[0].BlobSHA256 != srcMediaSHA {
		t.Fatalf("expected SourceMedia.BlobSHA256 stamped on task_on_A, got %+v", tkA)
	}

	// 4. Verify sendSteer to Host B-owned running task also rewrites inline Host A local paths!
	_, _ = stA.UpdateTask(ctx, "task_on_A", func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusRunning
		cur.OwnerHostID = hostBID
		return true, nil
	})
	steerFile := filepath.Join(tmpRoot, "steer_hint.txt")
	if err := os.WriteFile(steerFile, []byte("steer-context"), 0o644); err != nil {
		t.Fatalf("write steerFile: %v", err)
	}
	steerRaw, _ := json.Marshal(map[string]any{
		"taskId": "task_on_A",
		"text":   "请查看 " + steerFile + " 并修改 " + repoFile,
		"lean":   true,
	})
	if _, err := svcA.Call(ctx, "sendSteer", steerRaw); err != nil {
		t.Fatalf("sendSteer remote failed: %v", err)
	}
	mu.Lock()
	gotSteer := capturedSteerText
	mu.Unlock()
	if strings.Contains(gotSteer, steerFile) {
		t.Fatalf("expected steer inline path %q to be rewritten to Host B storedPath, got %q", steerFile, gotSteer)
	}
	if !strings.Contains(gotSteer, repoFile) {
		t.Fatalf("expected repoFile %q in steer text to remain untouched, got %q", repoFile, gotSteer)
	}

	// 5. Verify widget preflight remote dispatch (submitDesktopWidgetPreflight) also rewrites inline paths!
	_, _ = stA.UpdateTask(ctx, "task_on_A", func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusInbox
		cur.OwnerHostID = ""
		return true, nil
	})
	widgetFile := filepath.Join(tmpRoot, "widget_ref.md")
	if err := os.WriteFile(widgetFile, []byte("# widget spec"), 0o644); err != nil {
		t.Fatalf("write widgetFile: %v", err)
	}
	widgetRaw, _ := json.Marshal(map[string]any{
		"taskIds":      []string{"task_on_A"},
		"stationId":    string(domain.StationClaude),
		"strategy":     "single",
		"repoPath":     localRepoDir,
		"isCodeTask":   true,
		"extraNotes":   "参考文档 " + widgetFile,
		"targetHostId": hostBID,
	})
	if _, err := svcA.Call(ctx, "submitDesktopWidgetPreflight", widgetRaw); err != nil {
		t.Fatalf("submitDesktopWidgetPreflight remote failed: %v", err)
	}
	mu.Lock()
	if len(capturedDispatchNotes) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2nd remote dispatch call from widget preflight, got %d", len(capturedDispatchNotes))
	}
	gotWidgetNotes := capturedDispatchNotes[1]
	mu.Unlock()
	if strings.Contains(gotWidgetNotes, widgetFile) {
		t.Fatalf("expected widget preflight inline path %q to be rewritten, got %q", widgetFile, gotWidgetNotes)
	}
}

func TestWave9_CancelSplitJobRemoteMirrorAndDownloadTargetVersionAndSpaceRPCs(t *testing.T) {
	ctx := context.Background()

	// Boot Host A (split job owner).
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
	mgrA := connect.NewManager(connect.Options{
		Store: stA,
		RPCFn: func(_ context.Context, action string, raw json.RawMessage) (any, error) {
			if action == "cancelSplitJob" {
				return map[string]any{
					"cancelled": true,
					"job": map[string]any{
						"taskId": "remote_split_A_id",
						"status": string(domain.SplitJobCancelled),
					},
				}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)

	// Boot Host B with a locally mirrored remote-owned running split job!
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
	now := time.Now().UTC().Truncate(time.Second)
	if err := stB.SaveTask(ctx, domain.Task{
		ID:        "local_split_B_id",
		SyncKey:   "yunxiao:org1:SPLIT-900",
		Source:    domain.SourceYunxiao,
		Title:     "Remote Split Job Test",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}
	schedB := scheduler.New(stB, probe.New(), sources.NewSyncer(stB), agents.NewRegistry(), nil, func(string, any) {})
	svcB := NewService(stB, schedB, nil, nil, true)
	mgrB := connect.NewManager(connect.Options{Store: stB, RPCFn: svcB.Call, SnapFn: schedB.Snapshot})
	defer mgrB.Close()
	mgrB.OnSettingsChanged(ctx)
	svcB.SetConnectManager(mgrB)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, _ := mgrB.HostIdentity()
	connOn := true
	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
	}
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_split_cancel"}
	coordB := &stubAppSyncCoord{
		enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_split_cancel",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_split_cancel", HostID: hostBID, HostName: "Desktop-B", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: now},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_split_cancel", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)
	svcB.syncStatusFn = coordB.Status

	// Seed local mirror of remote-owned running split job via split_jobs_v1 KV.
	mirroredJobs := []domain.SplitJob{
		{
			TaskID:      "local_split_B_id",
			TaskSyncKey: "yunxiao:org1:SPLIT-900",
			TaskTitle:   "Remote Split Job Test",
			OwnerHostID: hostAID,
			Status:      domain.SplitJobAnalyzing,
			Stage:       "远端分析中",
			CreatedAt:   now,
			UpdatedAt:   now,
		},
	}
	rawJobs, _ := json.Marshal(mirroredJobs)
	if err := stB.SetKV(ctx, "split_jobs_v1", string(rawJobs)); err != nil {
		t.Fatalf("SetKV split_jobs_v1: %v", err)
	}
	schedB.ReloadSplitJobsFromStore(ctx)

	// 1. cancelSplitJob forwards to Host A, cancels Host B's local mirror BEFORE ListSplitJobSummaries, and rewrites job.taskId!
	cancelResRaw, err := svcB.Call(ctx, "cancelSplitJob", json.RawMessage(`{"taskId":"local_split_B_id"}`))
	if err != nil {
		t.Fatalf("cancelSplitJob remote failed: %v", err)
	}
	cancelMap := cancelResRaw.(map[string]any)
	if cancelled, _ := cancelMap["cancelled"].(bool); !cancelled {
		t.Fatalf("expected cancelled=true, got %+v", cancelMap)
	}
	jobMap, _ := cancelMap["job"].(map[string]any)
	if jobMap["taskId"] != "local_split_B_id" {
		t.Fatalf("expected rewritten job.taskId=local_split_B_id, got %+v", jobMap)
	}
	localJob, found := schedB.GetSplitJob("local_split_B_id")
	if !found || localJob.Status != domain.SplitJobCancelled {
		t.Fatalf("expected local mirror split job cancelled, got found=%v status=%q", found, localJob.Status)
	}

	// 2. downloadAndInstallUpdate forwards optional targetVersion to runUpdaterDownloadAndInstallForVersion.
	var gotTargetVer string
	svcB.updDownloadInstallForVersionFn = func(_ context.Context, tv string, _ func(updater.ProgressEvent)) (updater.ApplyResult, error) {
		gotTargetVer = tv
		return updater.ApplyResult{Started: true, NeedExit: false, Message: "ok"}, nil
	}
	if _, err := svcB.Call(ctx, "downloadAndInstallUpdate", json.RawMessage(`{"targetVersion":"v2.8.1"}`)); err != nil {
		t.Fatalf("downloadAndInstallUpdate failed: %v", err)
	}
	if gotTargetVer != "v2.8.1" {
		t.Fatalf("expected targetVersion=v2.8.1 forwarded, got %q", gotTargetVer)
	}

	// 3. getSyncSpaceUsage and compactSyncSpaceNow return helpful error when sync is disabled.
	if _, err := svcB.Call(ctx, "getSyncSpaceUsage", nil); err == nil || !strings.Contains(err.Error(), "多端同步未启用") {
		t.Fatalf("expected disabled sync error for getSyncSpaceUsage, got %v", err)
	}
	if _, err := svcB.Call(ctx, "compactSyncSpaceNow", nil); err == nil || !strings.Contains(err.Error(), "多端同步未启用") {
		t.Fatalf("expected disabled sync error for compactSyncSpaceNow, got %v", err)
	}
}

func TestWave9_PreviewSourceMediaCrossDeviceFallbackHints(t *testing.T) {
	ctx := context.Background()

	// Boot Host A with a real local PNG for task_media_A under ID "dt_f_A_001" and RemoteID "dt_res_shared_77".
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
	pngPath := filepath.Join(t.TempDir(), "cdn_issue.png")
	if err := os.WriteFile(pngPath, makeTinyTestPNG(t), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := stA.SaveTask(ctx, domain.Task{
		ID:      "task_media_A",
		SyncKey: "dingtalk:cdn-task-1",
		Source:  domain.SourceDingTalkDida,
		Title:   "跟进私有桶资源CDN加速问题解决",
		Status:  domain.StatusInbox,
		SourceMedia: []domain.SourceMedia{
			{
				ID:        "dt_f_A_001",
				Name:      "cdn_issue.png",
				Kind:      "image",
				MimeType:  "image/png",
				Source:    "dingtalk",
				RemoteID:  "dt_res_shared_77",
				LocalPath: pngPath,
			},
		},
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

	// Boot Host B where the synced task has a DIFFERENT SourceMedia.ID ("dt_in_B_999") for the same RemoteID!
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
	if err := stB.SaveTask(ctx, domain.Task{
		ID:      "task_media_B",
		SyncKey: "dingtalk:cdn-task-1",
		Source:  domain.SourceDingTalkDida,
		Title:   "跟进私有桶资源CDN加速问题解决",
		Status:  domain.StatusInbox,
		SourceMedia: []domain.SourceMedia{
			{
				ID:       "dt_in_B_999",
				Name:     "cdn_issue.png",
				Kind:     "image",
				MimeType: "image/png",
				Source:   "dingtalk",
				RemoteID: "dt_res_shared_77",
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}
	schedB := scheduler.New(stB, probe.New(), sources.NewSyncer(stB), agents.NewRegistry(), nil, func(string, any) {})
	svcB := NewService(stB, schedB, nil, nil, true)
	mgrB := connect.NewManager(connect.Options{Store: stB, RPCFn: svcB.Call, SnapFn: schedB.Snapshot})
	defer mgrB.Close()
	mgrB.OnSettingsChanged(ctx)
	svcB.SetConnectManager(mgrB)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, _ := mgrB.HostIdentity()
	connOn := true
	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
	}
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_media_hint"}
	coordB := &stubAppSyncCoord{
		enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_media_hint",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_media_hint", HostID: hostBID, HostName: "Desktop-B", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: now},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_media_hint", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)
	svcB.syncStatusFn = coordB.Status

	// Host B clicks the image with only mediaId="dt_in_B_999":
	// resolveSourceMediaHint enriches payload with remoteId="dt_res_shared_77" & name="cdn_issue.png",
	// peer.previewSourceMedia reaches Host A, and Host A matches dt_f_A_001 cleanly!
	res, err := svcB.Call(ctx, "previewSourceMedia", json.RawMessage(`{"taskId":"task_media_B","mediaId":"dt_in_B_999","thumb":false}`))
	if err != nil {
		t.Fatalf("previewSourceMedia cross-device hint fallback failed: %v", err)
	}
	mp, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("expected map response, got %T (%+v)", res, res)
	}
	dataURL, _ := mp["dataUrl"].(string)
	if !strings.HasPrefix(dataURL, "data:image/png;base64,") {
		t.Fatalf("expected PNG dataUrl from Host A, got %q", dataURL)
	}
}
