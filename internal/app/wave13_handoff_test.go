package app

import (
	"context"
	"encoding/json"
	"errors"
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
)

func setupWave13HandoffTestService(t *testing.T, ownerOnline bool) (*Service, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	svc := NewService(st, sched, nil, nil, true)
	connMgr := connect.NewManager(connect.Options{Store: st})
	svc.SetConnectManager(connMgr)

	eng := synceng.NewEngine(synceng.EngineOptions{Store: st})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("eng.Init: %v", err)
	}
	svc.SetSyncEngine(eng)
	sched.SetSyncCoordinator(eng)
	connMgr.SetSyncCoordinator(eng)

	taskID := "task-wave13-handoff"
	if err := st.SaveTask(ctx, domain.Task{
		ID:            taskID,
		SyncKey:       "local:" + taskID,
		Source:        domain.SourceLocal,
		Title:         "跨机代码任务",
		Status:        domain.StatusPaused,
		OwnerHostID:   "peer_b_host",
		OwnerHostName: "Peer-B",
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	connectOn := true
	svc.syncStatusFn = func(context.Context) *domain.SyncStatus {
		return &domain.SyncStatus{
			Enabled:  true,
			HostID:   eng.SelfHostID(),
			HostName: eng.SelfHostName(),
			Peers: []domain.SyncPeerProfile{
				{
					HostID:         "peer_b_host",
					HostName:       "Peer-B",
					Online:         ownerOnline,
					ConnectEnabled: &connectOn,
				},
			},
		}
	}
	return svc, st, taskID
}

func TestWave13HandoffTaskToLocalAbortsWhenOnlinePeerPrepareFails(t *testing.T) {
	ctx := context.Background()
	svc, st, taskID := setupWave13HandoffTestService(t, true)

	var mu sync.Mutex
	var gotAction string
	var gotTimeout time.Duration
	svc.callRemoteOwnerActionFn = func(_ context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error) {
		mu.Lock()
		gotAction = action
		gotTimeout = timeout
		mu.Unlock()
		return connectproto.MobileRPCResponse{}, errors.New("context deadline exceeded")
	}

	// 1. Default handoffTaskToLocal MUST abort when online Peer B fails peer.handoffPrepare.
	reqRaw, _ := json.Marshal(map[string]any{"taskId": taskID})
	_, err := svc.Call(ctx, "handoffTaskToLocal", reqRaw)
	if err == nil {
		t.Fatalf("expected handoffTaskToLocal to abort when online peer.handoffPrepare fails")
	}
	if !strings.Contains(err.Error(), "无法从原执行主机获取最新工作区改动") || !strings.Contains(err.Error(), "已中止接管") {
		t.Fatalf("unexpected abort error message: %v", err)
	}
	mu.Lock()
	if gotAction != "peer.handoffPrepare" {
		mu.Unlock()
		t.Fatalf("expected action peer.handoffPrepare, got %q", gotAction)
	}
	if gotTimeout != 20*time.Second {
		mu.Unlock()
		t.Fatalf("expected peer.handoffPrepare timeout 20s, got %v", gotTimeout)
	}
	mu.Unlock()

	// Ownership must NOT have been stolen on abort.
	tk, err := st.GetTaskMeta(ctx, taskID)
	if err != nil || tk == nil {
		t.Fatalf("GetTaskMeta: %v", err)
	}
	if tk.OwnerHostID != "peer_b_host" {
		t.Fatalf("expected ownerHostId to remain peer_b_host after abort, got %q", tk.OwnerHostID)
	}

	// 2. Explicit forceWithoutDelta=true MUST bypass the online prepare failure and complete handoff.
	forceRaw, _ := json.Marshal(map[string]any{"taskId": taskID, "forceWithoutDelta": true})
	if _, err := svc.Call(ctx, "handoffTaskToLocal", forceRaw); err != nil {
		t.Fatalf("expected forceWithoutDelta=true handoff to succeed, got: %v", err)
	}
	tkAfter, err := st.GetTaskMeta(ctx, taskID)
	if err != nil || tkAfter == nil {
		t.Fatalf("GetTaskMeta after force: %v", err)
	}
	if tkAfter.OwnerHostID != svc.currentSelfHostID(ctx) {
		t.Fatalf("expected ownerHostId to transfer to self %q after force handoff, got %q", svc.currentSelfHostID(ctx), tkAfter.OwnerHostID)
	}
}

func TestWave13HandoffTaskToLocalAllowsOfflinePeerWithoutForce(t *testing.T) {
	ctx := context.Background()
	svc, st, taskID := setupWave13HandoffTestService(t, false)

	called := false
	svc.callRemoteOwnerActionFn = func(_ context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error) {
		called = true
		return connectproto.MobileRPCResponse{}, errors.New("should not call offline peer")
	}

	reqRaw, _ := json.Marshal(map[string]any{"taskId": taskID})
	if _, err := svc.Call(ctx, "handoffTaskToLocal", reqRaw); err != nil {
		t.Fatalf("expected offline peer handoff to succeed without forceWithoutDelta, got: %v", err)
	}
	if called {
		t.Fatalf("expected offline peer.handoffPrepare to be skipped")
	}
	tkAfter, err := st.GetTaskMeta(ctx, taskID)
	if err != nil || tkAfter == nil {
		t.Fatalf("GetTaskMeta: %v", err)
	}
	if tkAfter.OwnerHostID != svc.currentSelfHostID(ctx) {
		t.Fatalf("expected ownerHostId to transfer to self %q, got %q", svc.currentSelfHostID(ctx), tkAfter.OwnerHostID)
	}
}

func TestWave13HandoffTaskToLocalAllowsNonGitWorkspacePeerPrepare(t *testing.T) {
	ctx := context.Background()
	svc, st, taskID := setupWave13HandoffTestService(t, true)

	svc.callRemoteOwnerActionFn = func(_ context.Context, targetHostID, action string, payload map[string]any, timeout time.Duration) (connectproto.MobileRPCResponse, error) {
		return connectproto.MobileRPCResponse{
			OK:    false,
			Code:  "rpc_error",
			Error: "sync: detect repo identity: git rev-parse --show-toplevel: fatal: not a git repository (or any of the parent directories): .git",
		}, nil
	}

	reqRaw, _ := json.Marshal(map[string]any{"taskId": taskID})
	if _, err := svc.Call(ctx, "handoffTaskToLocal", reqRaw); err != nil {
		t.Fatalf("expected non-git workspace handoff to succeed without forceWithoutDelta, got: %v", err)
	}
	tkAfter, err := st.GetTaskMeta(ctx, taskID)
	if err != nil || tkAfter == nil {
		t.Fatalf("GetTaskMeta: %v", err)
	}
	if tkAfter.OwnerHostID != svc.currentSelfHostID(ctx) {
		t.Fatalf("expected ownerHostId to transfer to self %q, got %q", svc.currentSelfHostID(ctx), tkAfter.OwnerHostID)
	}
}

func TestWave13HandoffTaskToLocalRestoresFolderWorkspaceAndDefaultWorkspace(t *testing.T) {
	ctx := context.Background()
	svc, st, taskID := setupWave13HandoffTestService(t, false)

	wsRoot := t.TempDir()
	namedDir := filepath.Join(wsRoot, "赢他科技")
	defaultDir := filepath.Join(wsRoot, "默认工作区")
	if err := os.MkdirAll(namedDir, 0o755); err != nil {
		t.Fatalf("MkdirAll namedDir: %v", err)
	}
	if err := os.MkdirAll(defaultDir, 0o755); err != nil {
		t.Fatalf("MkdirAll defaultDir: %v", err)
	}
	if _, err := st.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
		cfg.DefaultWorkspace = defaultDir
		cfg.Repos = []domain.RepoEntry{
			{Name: "赢他科技", Path: namedDir, IsGit: false},
		}
		return nil
	}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	// Case A: RepoLabel matches a local non-Git folder in settings.Repos -> resolves to namedDir!
	if _, err := st.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		cur.RepoLabel = "赢他科技"
		cur.RepoPath = ""
		cur.WorkspacePath = ""
		cur.IsCodeTask = false
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask A: %v", err)
	}
	reqRaw, _ := json.Marshal(map[string]any{"taskId": taskID})
	if _, err := svc.Call(ctx, "handoffTaskToLocal", reqRaw); err != nil {
		t.Fatalf("handoffTaskToLocal A: %v", err)
	}
	tkA, err := st.GetTask(ctx, taskID)
	if err != nil || tkA == nil {
		t.Fatalf("GetTask A: %v", err)
	}
	if filepath.Clean(tkA.RepoPath) != filepath.Clean(namedDir) || filepath.Clean(tkA.WorkspacePath) != filepath.Clean(namedDir) {
		t.Fatalf("expected named folder workspace %q, got repoPath=%q workspacePath=%q", namedDir, tkA.RepoPath, tkA.WorkspacePath)
	}

	// Case B: RepoLabel is "独立非代码目录" -> falls back to configured DefaultWorkspace!
	taskID2 := "task-wave13-handoff-default-ws"
	if err := st.SaveTask(ctx, domain.Task{
		ID:            taskID2,
		SyncKey:       "local:" + taskID2,
		Source:        domain.SourceLocal,
		Title:         "整理推荐引擎计划",
		Status:        domain.StatusReview,
		RepoLabel:     "独立非代码目录",
		IsCodeTask:    false,
		OwnerHostID:   "peer_b_host",
		OwnerHostName: "Peer-B",
	}); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}
	reqRaw2, _ := json.Marshal(map[string]any{"taskId": taskID2})
	if _, err := svc.Call(ctx, "handoffTaskToLocal", reqRaw2); err != nil {
		t.Fatalf("handoffTaskToLocal B: %v", err)
	}
	tkB, err := st.GetTask(ctx, taskID2)
	if err != nil || tkB == nil {
		t.Fatalf("GetTask B: %v", err)
	}
	if filepath.Clean(tkB.RepoPath) != filepath.Clean(defaultDir) || filepath.Clean(tkB.WorkspacePath) != filepath.Clean(defaultDir) {
		t.Fatalf("expected DefaultWorkspace %q, got repoPath=%q workspacePath=%q", defaultDir, tkB.RepoPath, tkB.WorkspacePath)
	}
	if tkB.RepoLabel != "默认工作区" {
		t.Fatalf("expected RepoLabel updated to 默认工作区, got %q", tkB.RepoLabel)
	}
}
