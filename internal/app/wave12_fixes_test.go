package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

func TestWave12_InlineLargeFileWithSchedulerPersistsBlobSHA256(t *testing.T) {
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
	if _, _, err := eng.CreateSpace(ctx, synceng.CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	svc.SetSyncEngine(eng)

	now := time.Now().UTC().Truncate(time.Second)
	if err := st.SaveTask(ctx, domain.Task{
		ID:        "task_w12_large",
		SyncKey:   "local:w12-large-1",
		Source:    domain.SourceLocal,
		Title:     "Large inline blob SHA256 persistence",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	tmpDir := t.TempDir()
	largeData := bytes.Repeat([]byte("W"), 2*1024*1024+4096)
	sum := sha256.Sum256(largeData)
	wantSHA := hex.EncodeToString(sum[:])
	largePath := filepath.Join(tmpDir, "dump_3mb.bin")
	if err := os.WriteFile(largePath, largeData, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	prompt := fmt.Sprintf("请分析日志文件 %s 中的异常", largePath)
	rewritten, transferred := svc.stageInlinePromptPathsForRemotePeer(ctx, "host_B", "task_w12_large", "local:w12-large-1", prompt, "")
	if transferred != 1 {
		t.Fatalf("expected transferred=1, got %d", transferred)
	}
	if !strings.Contains(rewritten, "(已跨端同步为附件: dump_3mb.bin)") {
		t.Fatalf("expected synced attachment hint in rewritten text, got: %s", rewritten)
	}

	atts, err := st.ListAttachments(ctx, "task_w12_large")
	if err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}
	if len(atts) != 1 {
		t.Fatalf("expected 1 attachment, got %d (%+v)", len(atts), atts)
	}
	if !strings.EqualFold(strings.TrimSpace(atts[0].BlobSHA256), wantSHA) {
		t.Fatalf("expected persisted attachment BlobSHA256=%q, got %q", wantSHA, atts[0].BlobSHA256)
	}

	// Second call with the same >2MB file must deduplicate via persisted BlobSHA256 and NOT add a duplicate attachment.
	_, transferred2 := svc.stageInlinePromptPathsForRemotePeer(ctx, "host_B", "task_w12_large", "local:w12-large-1", prompt, "")
	if transferred2 != 1 {
		t.Fatalf("expected second pass transferred=1 (hint still applied), got %d", transferred2)
	}
	atts2, err := st.ListAttachments(ctx, "task_w12_large")
	if err != nil {
		t.Fatalf("ListAttachments #2: %v", err)
	}
	if len(atts2) != 1 {
		t.Fatalf("expected dedupe to keep 1 attachment, got %d (%+v)", len(atts2), atts2)
	}
}

func TestWave12_ExtractInlineCandidatesIgnoresURLsWithWindowsDrivePaths(t *testing.T) {
	urlOnlyCases := []string{
		`file:///C:/Users/admin/Desktop/spec.png`,
		`"file:///C:/Users/admin/Desktop/spec.png"`,
		`https://example.com/C:/foo.png`,
		`"https://example.com/C:/foo.png"`,
		`http://example.com/download?path=C:/Users/admin/foo.png`,
		`https://example.com/C:\foo.png`,
		`\\fileserver\C:\shared\spec.png`,
		`file:C:/Users/admin/Desktop/spec.png`,
		`请看 file:///C:/Users/admin/Desktop/spec.png 和 https://example.com/C:/foo.png`,
	}
	for _, tc := range urlOnlyCases {
		cands := extractInlineLocalFileCandidates(tc)
		if len(cands) != 0 {
			t.Errorf("expected 0 candidates for URL/prefixed input %q, got %+v", tc, cands)
		}
	}

	// Mixed input containing both URLs and real Windows local paths: ONLY real local paths should be extracted.
	mixed := `先看链接 file:///C:/Users/admin/Desktop/spec.png 和 https://example.com/C:/foo.png，再看本地文件 C:/Users/admin/real.png 以及 "D:\my notes\shot 1.png"。`
	cands := extractInlineLocalFileCandidates(mixed)
	if len(cands) != 2 {
		t.Fatalf("expected 2 candidates from mixed text, got %d: %+v", len(cands), cands)
	}
	if cands[0].rawPath != `C:/Users/admin/real.png` {
		t.Fatalf("unexpected candidate[0]: %+v", cands[0])
	}
	if cands[1].rawPath != `D:\my notes\shot 1.png` || !cands[1].quoted {
		t.Fatalf("unexpected candidate[1]: %+v", cands[1])
	}
}

func TestWave12_InlineSymlinkSafetyAndRepoCanonicalFallback(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	svc := NewService(st, nil, nil, nil, true)

	// 1. resolveLocalRepoPathForInlineRewrite falls back to TaskRunProjection.RepoCanonicalID -> ListLocalRepoMappings when tk.RepoPath == "".
	tmpRoot := t.TempDir()
	mappedRepo := filepath.Join(tmpRoot, "mapped-repo")
	if err := os.MkdirAll(mappedRepo, 0o755); err != nil {
		t.Fatalf("mkdir mappedRepo: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.SaveTask(ctx, domain.Task{
		ID:        "task_w12_canon",
		SyncKey:   "local:w12-canon-1",
		Source:    domain.SourceLocal,
		Title:     "Canonical repo fallback test",
		Status:    domain.StatusRunning,
		RepoPath:  "",
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := st.UpsertTaskRun(ctx, domain.TaskRunProjection{
		RunID:           "run_w12_canon",
		SyncKey:         "local:w12-canon-1",
		OwnerHostID:     "host_B",
		OwnerHostName:   "Desktop-B",
		Status:          domain.StatusRunning,
		RepoCanonicalID: "git:github.com/starhelm/demo",
		HeartbeatAt:     now,
		UpdatedAt:       now,
	}); err != nil {
		t.Fatalf("UpsertTaskRun: %v", err)
	}
	if err := st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: "git:github.com/starhelm/demo",
		RepoName:        "demo",
		LocalPath:       mappedRepo,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}

	gotRepo := svc.resolveLocalRepoPathForInlineRewrite(ctx, "", "", "task_w12_canon")
	if gotRepo != mappedRepo {
		t.Fatalf("expected repo canonical fallback %q, got %q", mappedRepo, gotRepo)
	}

	// 2. Symlink safety checks (.git/config, .exe, and symlinked repo dir).
	gitDir := filepath.Join(tmpRoot, "real-repo", ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	gitConfig := filepath.Join(gitDir, "config")
	if err := os.WriteFile(gitConfig, []byte("[core]\n\trepositoryformatversion = 0\n"), 0o644); err != nil {
		t.Fatalf("write .git/config: %v", err)
	}
	exeFile := filepath.Join(tmpRoot, "payload.exe")
	if err := os.WriteFile(exeFile, []byte("MZ-payload"), 0o644); err != nil {
		t.Fatalf("write payload.exe: %v", err)
	}
	repoSrcFile := filepath.Join(tmpRoot, "real-repo", "main.go")
	if err := os.WriteFile(repoSrcFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	symlinkGit := filepath.Join(tmpRoot, "innocent_notes.txt")
	if err := os.Symlink(gitConfig, symlinkGit); err != nil {
		t.Skipf("os.Symlink unavailable in this environment (likely Windows without Developer Mode/admin): %v", err)
	}
	symlinkExe := filepath.Join(tmpRoot, "innocent_readme.txt")
	if err := os.Symlink(exeFile, symlinkExe); err != nil {
		t.Fatalf("symlink exe: %v", err)
	}
	symlinkRepoDir := filepath.Join(tmpRoot, "repo-alias")
	if err := os.Symlink(filepath.Join(tmpRoot, "real-repo"), symlinkRepoDir); err != nil {
		t.Fatalf("symlink repo dir: %v", err)
	}

	if !isInsideGitDir(symlinkGit) {
		t.Fatalf("expected symlink %q -> %q to be rejected by isInsideGitDir", symlinkGit, gitConfig)
	}
	if !isInlineBlockedSystemExecutable(symlinkExe) {
		t.Fatalf("expected symlink %q -> %q to be rejected by isInlineBlockedSystemExecutable", symlinkExe, exeFile)
	}
	if !isPathInsideDir(filepath.Join(symlinkRepoDir, "main.go"), filepath.Join(tmpRoot, "real-repo")) {
		t.Fatalf("expected file inside symlinked repo dir to match real repo dir via EvalSymlinks")
	}
	if !isPathInsideDir(repoSrcFile, symlinkRepoDir) {
		t.Fatalf("expected file inside real repo dir to match symlinked repo dir via EvalSymlinks")
	}

	// End-to-end check: stageInlinePromptPathsForRemotePeer must NOT upload symlinked .git/config or .exe!
	var attachCalls int32
	svc.callRemoteOwnerActionFn = func(ctx context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error) {
		atomic.AddInt32(&attachCalls, 1)
		return connectproto.MobileRPCResponse{OK: true, Data: map[string]any{"storedPath": "/remote/should_not_happen"}}, nil
	}
	text := fmt.Sprintf("检查 %s 和 %s 以及 %s", symlinkGit, symlinkExe, filepath.Join(symlinkRepoDir, "main.go"))
	rewritten, transferred := svc.stageInlinePromptPathsForRemotePeer(ctx, "host_B", "task_w12_canon", "local:w12-canon-1", text, filepath.Join(tmpRoot, "real-repo"))
	if transferred != 0 || atomic.LoadInt32(&attachCalls) != 0 {
		t.Fatalf("expected symlinked .git/config, .exe, and repo-alias files to be blocked (transferred=%d calls=%d rewritten=%s)",
			transferred, atomic.LoadInt32(&attachCalls), rewritten)
	}
	if rewritten != text {
		t.Fatalf("expected prompt untouched when all paths blocked, got %q", rewritten)
	}
}

func TestWave12_InlineRewriteInReplyCheckpointReviewReworkAppendSubtasksAndMultiTaskDispatch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Desktop-A"
		cc.AllowRelay = false
		cc.PreferredPort = reserveFreeLocalPort(t)
		s.Connect = &cc
		return nil
	})
	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	mgr := connect.NewManager(connect.Options{Store: st, RPCFn: svc.Call, SnapFn: sched.Snapshot})
	defer mgr.Close()
	mgr.OnSettingsChanged(ctx)
	svc.SetConnectManager(mgr)
	selfHostID, _, _ := mgr.HostIdentity()

	now := time.Now().UTC().Truncate(time.Second)
	for _, tk := range []domain.Task{
		{
			ID:            "task_remote_1",
			SyncKey:       "local:w12-remote-1",
			Source:        domain.SourceLocal,
			Title:         "Remote task 1",
			Status:        domain.StatusNeedsMe,
			OwnerHostID:   "host_B",
			OwnerHostName: "Desktop-B",
			TargetHostID:  "host_B",
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		{
			ID:         "task_sub_1",
			SyncKey:    "local:w12-sub-1",
			Source:     domain.SourceLocal,
			Title:      "Subtask 1",
			Status:     domain.StatusInbox,
			ExtraNotes: "",
			CreatedAt:  now,
			UpdatedAt:  now,
		},
		{
			ID:         "task_sub_2",
			SyncKey:    "local:w12-sub-2",
			Source:     domain.SourceLocal,
			Title:      "Subtask 2",
			Status:     domain.StatusInbox,
			ExtraNotes: "",
			CreatedAt:  now,
			UpdatedAt:  now,
		},
	} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	connOn := true
	svc.syncStatusFn = func(context.Context) *domain.SyncStatus {
		return &domain.SyncStatus{
			Enabled:  true,
			HostID:   selfHostID,
			HostName: "Desktop-A",
			Peers: []domain.SyncPeerProfile{
				{
					HostID:         "host_B",
					HostName:       "Desktop-B",
					Role:           domain.SyncRoleDesktopAdmin,
					Online:         true,
					ConnectEnabled: &connOn,
					LastHeartbeat:  now,
				},
			},
		}
	}

	tmpDir := t.TempDir()
	localSpec := filepath.Join(tmpDir, "spec.txt")
	if err := os.WriteFile(localSpec, []byte("hello spec"), 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	remoteStored := "/remote/hostB/attachments/spec.txt"

	var (
		mu              sync.Mutex
		capturedPayloads = make(map[string]map[string]any)
	)
	svc.callRemoteOwnerActionFn = func(ctx context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error) {
		if action == "peer.attachBytes" {
			return connectproto.MobileRPCResponse{
				OK:   true,
				Data: map[string]any{"storedPath": remoteStored},
			}, nil
		}
		mu.Lock()
		cp := make(map[string]any, len(payload))
		for k, v := range payload {
			cp[k] = v
		}
		capturedPayloads[action] = cp
		mu.Unlock()
		return connectproto.MobileRPCResponse{
			OK:   true,
			Data: map[string]any{"ok": true, "task": map[string]any{"id": "task_remote_1", "status": "running"}},
		}, nil
	}

	// 1. replyCheckpoint rewrites p.Answer
	replyRaw, _ := json.Marshal(map[string]any{
		"taskId": "task_remote_1",
		"answer": fmt.Sprintf("请按 %s 实现", localSpec),
		"lean":   true,
	})
	if _, err := svc.Call(ctx, "replyCheckpoint", replyRaw); err != nil {
		t.Fatalf("replyCheckpoint: %v", err)
	}
	if ans, _ := capturedPayloads["mobile.replyCheckpoint"]["answer"].(string); !strings.Contains(ans, remoteStored) || strings.Contains(ans, localSpec) {
		t.Fatalf("expected replyCheckpoint answer rewritten to %q, got %q", remoteStored, ans)
	}

	// 2. reviewRework rewrites p.Feedback
	reworkRaw, _ := json.Marshal(map[string]any{
		"taskId":   "task_remote_1",
		"feedback": fmt.Sprintf("按 %s 返工修复", localSpec),
		"lean":     true,
	})
	if _, err := svc.Call(ctx, "reviewRework", reworkRaw); err != nil {
		t.Fatalf("reviewRework: %v", err)
	}
	if fb, _ := capturedPayloads["mobile.reviewRework"]["feedback"].(string); !strings.Contains(fb, remoteStored) || strings.Contains(fb, localSpec) {
		t.Fatalf("expected reviewRework feedback rewritten to %q, got %q", remoteStored, fb)
	}

	// 3. appendSubtasks rewrites p.Note
	appendRaw, _ := json.Marshal(map[string]any{
		"taskId":     "task_remote_1",
		"addTaskIds": []string{"task_sub_1"},
		"note":       fmt.Sprintf("补充参考 %s", localSpec),
		"lean":       true,
	})
	if _, err := svc.Call(ctx, "appendSubtasks", appendRaw); err != nil {
		t.Fatalf("appendSubtasks: %v", err)
	}
	if nt, _ := capturedPayloads["peer.appendSubtasks"]["note"].(string); !strings.Contains(nt, remoteStored) || strings.Contains(nt, localSpec) {
		t.Fatalf("expected appendSubtasks note rewritten to %q, got %q", remoteStored, nt)
	}

	// 4. Multi-task stageDispatchInlinePromptPathsForRemotePeer persists rewritten tk.ExtraNotes (and appends for merge)
	for _, tid := range []string{"task_sub_1", "task_sub_2"} {
		tk, _ := st.GetTaskMeta(ctx, tid)
		tk.ExtraNotes = fmt.Sprintf("任务 %s 参考 %s", tid, localSpec)
		if err := st.SaveTask(ctx, *tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tid, err)
		}
	}
	mergeReq := domain.DispatchRequest{
		TaskIDs:  []string{"task_sub_1", "task_sub_2"},
		Strategy: "merge",
	}
	svc.stageDispatchInlinePromptPathsForRemotePeer(ctx, &mergeReq, "host_B", mergeReq.TaskIDs, []string{"local:w12-sub-1", "local:w12-sub-2"})
	for _, tid := range []string{"task_sub_1", "task_sub_2"} {
		tk, _ := st.GetTaskMeta(ctx, tid)
		if !strings.Contains(tk.ExtraNotes, remoteStored) || strings.Contains(tk.ExtraNotes, localSpec) {
			t.Fatalf("expected persisted ExtraNotes for %s to contain %q, got %q", tid, remoteStored, tk.ExtraNotes)
		}
	}
	if !strings.Contains(mergeReq.ExtraNotes, remoteStored) || strings.Contains(mergeReq.ExtraNotes, localSpec) {
		t.Fatalf("expected merge req.ExtraNotes to include rewritten path %q, got %q", remoteStored, mergeReq.ExtraNotes)
	}
}

type recordingCompactMailbox struct {
	*mailbox.MemoryMailbox
	armed   atomic.Bool
	onTouch func(op string)
}

func (m *recordingCompactMailbox) List(ctx context.Context, prefix string) ([]mailbox.MailboxObject, error) {
	if m.armed.Load() && m.onTouch != nil {
		m.onTouch("local.mailbox.List:" + prefix)
	}
	return m.MemoryMailbox.List(ctx, prefix)
}

func (m *recordingCompactMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	if m.armed.Load() && m.onTouch != nil {
		m.onTouch("local.mailbox.Put:" + key)
	}
	return m.MemoryMailbox.Put(ctx, key, data)
}

func (m *recordingCompactMailbox) PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (string, error) {
	if m.armed.Load() && m.onTouch != nil {
		m.onTouch("local.mailbox.PutIfMatch:" + key)
	}
	return m.MemoryMailbox.PutIfMatch(ctx, key, data, expectedETag)
}

func (m *recordingCompactMailbox) PutWithOptions(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool, opts mailbox.PutOptions) (string, error) {
	if m.armed.Load() && m.onTouch != nil {
		m.onTouch("local.mailbox.PutWithOptions:" + key)
	}
	return m.MemoryMailbox.PutWithOptions(ctx, key, data, expectedETag, checkCAS, opts)
}

type mockSnapshotCompactor struct {
	called bool
}

func (m *mockSnapshotCompactor) CompactSnapshotOnly(ctx context.Context) (map[string]any, error) {
	m.called = true
	return map[string]any{
		"reclaimedRefs": 12,
		"snapshotBytes": 2048,
	}, nil
}

func TestWave12_CoordinatedMultiHostSpaceCleanupAndPeerCompactSnapshot(t *testing.T) {
	ctx := context.Background()

	// 1. Verify compactSnapshotWithEngine helper works with snapshotCompactor interface & rejects non-implementors.
	mockComp := &mockSnapshotCompactor{}
	compRes, err := compactSnapshotWithEngine(ctx, mockComp)
	if err != nil {
		t.Fatalf("compactSnapshotWithEngine(mock): %v", err)
	}
	if !mockComp.called || compRes["ok"] != true || compRes["reclaimedRefs"] != 12 {
		t.Fatalf("unexpected compactSnapshotWithEngine result: %+v called=%v", compRes, mockComp.called)
	}
	if _, err := compactSnapshotWithEngine(ctx, struct{}{}); err == nil {
		t.Fatalf("expected error when engine does not implement snapshotCompactor")
	}

	// 2. Verify compactSyncSpaceNow fans out peer.compactSnapshot to online Connect-enabled desktop peers BEFORE local CompactAndGCNow.
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var (
		orderMu sync.Mutex
		events  []string
	)
	recordEvent := func(ev string) {
		orderMu.Lock()
		events = append(events, ev)
		orderMu.Unlock()
	}

	recMB := &recordingCompactMailbox{
		MemoryMailbox: mailbox.NewMemoryMailbox(true),
		onTouch: func(op string) {
			recordEvent(op)
		},
	}
	eng := synceng.NewEngine(synceng.EngineOptions{
		Store: st,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return recMB, nil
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
	selfID := stCreated.HostID

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	svc.SetSyncEngine(eng)

	connOn := true
	connOff := false
	now := time.Now().UTC()
	svc.syncStatusFn = func(context.Context) *domain.SyncStatus {
		return &domain.SyncStatus{
			Enabled:  true,
			SpaceID:  stCreated.SpaceID,
			HostID:   selfID,
			HostName: "Desktop-Self",
			Peers: []domain.SyncPeerProfile{
				{HostID: selfID, HostName: "Desktop-Self", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, LastHeartbeat: now},
				{HostID: "peer-online-ok", HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, LastHeartbeat: now},
				{HostID: "peer-online-fail", HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: nil, LastHeartbeat: now},
				{HostID: "peer-conn-off", HostName: "Desktop-D", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOff, LastHeartbeat: now},
				{HostID: "peer-offline", HostName: "Desktop-E", Role: domain.SyncRoleDesktopAdmin, Online: false, ConnectEnabled: &connOn, LastHeartbeat: now},
				{HostID: "peer-mobile", HostName: "iPhone", Role: domain.SyncRoleMobileClient, Online: true, ConnectEnabled: &connOn, LastHeartbeat: now},
			},
		}
	}

	var (
		calledMu    sync.Mutex
		calledPeers = make(map[string]string)
	)
	svc.callRemoteOwnerActionFn = func(ctx context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error) {
		calledMu.Lock()
		calledPeers[targetHostID] = action
		calledMu.Unlock()
		recordEvent("peer.start:" + targetHostID + ":" + action)
		time.Sleep(25 * time.Millisecond)
		recordEvent("peer.end:" + targetHostID + ":" + action)
		if targetHostID == "peer-online-fail" {
			return connectproto.MobileRPCResponse{}, errors.New("peer unreachable or older version")
		}
		return connectproto.MobileRPCResponse{OK: true, Data: map[string]any{"ok": true}}, nil
	}

	// Arm mailbox recorder right before invoking compactSyncSpaceNow!
	recMB.armed.Store(true)
	resAny, err := svc.Call(ctx, "compactSyncSpaceNow", json.RawMessage(`{}`))
	recMB.armed.Store(false)
	if err != nil {
		t.Fatalf("compactSyncSpaceNow failed: %v", err)
	}
	res, ok := resAny.(map[string]any)
	if !ok || res == nil {
		t.Fatalf("expected map result from compactSyncSpaceNow, got %T", resAny)
	}

	// Verify ONLY online Connect-enabled desktop peers (excluding self) were called with peer.compactSnapshot!
	calledMu.Lock()
	if len(calledPeers) != 2 || calledPeers["peer-online-ok"] != "peer.compactSnapshot" || calledPeers["peer-online-fail"] != "peer.compactSnapshot" {
		t.Fatalf("unexpected peer fan-out targets: %+v", calledPeers)
	}
	calledMu.Unlock()

	// Verify return fields: peerCount == 2, compactedPeers == ["peer-online-ok"].
	if pc, _ := res["peerCount"].(int); pc != 2 {
		t.Fatalf("expected peerCount=2, got %#v", res["peerCount"])
	}
	cp, _ := res["compactedPeers"].([]string)
	if len(cp) != 1 || cp[0] != "peer-online-ok" {
		t.Fatalf("expected compactedPeers=[peer-online-ok], got %#v", res["compactedPeers"])
	}

	// Verify strict ordering: ALL peer.compactSnapshot fan-out calls finished BEFORE local CompactAndGCNow touched the mailbox!
	orderMu.Lock()
	evs := append([]string(nil), events...)
	orderMu.Unlock()
	firstLocalIdx := -1
	lastPeerEndIdx := -1
	for i, ev := range evs {
		if strings.HasPrefix(ev, "local.mailbox.") && firstLocalIdx == -1 {
			firstLocalIdx = i
		}
		if strings.HasPrefix(ev, "peer.end:") {
			lastPeerEndIdx = i
		}
	}
	if firstLocalIdx == -1 {
		t.Fatalf("expected local CompactAndGCNow to touch mailbox, events=%v", evs)
	}
	if lastPeerEndIdx == -1 || lastPeerEndIdx >= firstLocalIdx {
		t.Fatalf("expected all peer.compactSnapshot calls to complete BEFORE local CompactAndGCNow (lastPeerEnd=%d firstLocal=%d events=%v)",
			lastPeerEndIdx, firstLocalIdx, evs)
	}
}
