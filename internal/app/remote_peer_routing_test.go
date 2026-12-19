package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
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
	"starhelm/internal/updater"
)

type stubAppSyncCoord struct {
	mu           sync.Mutex
	enabled      bool
	selfHostID   string
	selfHostName string
	spaceID      string
	status       *domain.SyncStatus
}

func (s *stubAppSyncCoord) IsEnabled() bool      { return s.enabled }
func (s *stubAppSyncCoord) SelfHostID() string   { return s.selfHostID }
func (s *stubAppSyncCoord) SelfHostName() string { return s.selfHostName }
func (s *stubAppSyncCoord) SpaceID() string      { return s.spaceID }
func (s *stubAppSyncCoord) Status(ctx context.Context) *domain.SyncStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status == nil {
		return nil
	}
	cp := *s.status
	cp.Peers = append([]domain.SyncPeerProfile(nil), s.status.Peers...)
	cp.Members = append([]domain.SyncGroupMember(nil), s.status.Members...)
	return &cp
}
func (s *stubAppSyncCoord) AcquireLease(ctx context.Context, logicalName, runID string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	return nil, true, nil
}
func (s *stubAppSyncCoord) RenewLease(ctx context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	return nil
}
func (s *stubAppSyncCoord) ReleaseLease(ctx context.Context, tok *domain.SyncLeaseToken) error {
	return nil
}
func (s *stubAppSyncCoord) IsLeaseHeldBySelf(logicalName string) bool { return false }
func (s *stubAppSyncCoord) PublishTaskRun(ctx context.Context, run domain.TaskRunProjection) error {
	return nil
}
func (s *stubAppSyncCoord) UploadWorkspaceDelta(ctx context.Context, repoDir string) (string, string, string, error) {
	return "", "", "", nil
}
func (s *stubAppSyncCoord) HandoffTaskToLocal(ctx context.Context, taskID string) (string, string, error) {
	return "", "", nil
}
func (s *stubAppSyncCoord) IngestHotOps(ctx context.Context, ops []domain.SyncOp) (int, error) {
	return len(ops), nil
}
func (s *stubAppSyncCoord) NotifyLocalWrite()                        {}
func (s *stubAppSyncCoord) FlushPendingOps(ctx context.Context) error { return nil }
func (s *stubAppSyncCoord) OnSystemWake(ctx context.Context)         {}

func reserveFreeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func TestServiceRemoteOwnerLiveScreenAndInPlaceActions(t *testing.T) {
	ctx := context.Background()

	// Boot Desktop A (owner/executor host) with a live E2EE Connect bridge.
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

	type hostACall struct {
		Action  string
		TaskID  string
		TaskIDs []string
		Raw     string
	}
	var callsMu sync.Mutex
	var hostACalls []hostACall

	mgrA := connect.NewManager(connect.Options{
		Store: stA,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			var p struct {
				TaskID  string   `json:"taskId"`
				TaskIDs []string `json:"taskIds"`
				Text    string   `json:"text"`
			}
			_ = json.Unmarshal(raw, &p)
			callsMu.Lock()
			hostACalls = append(hostACalls, hostACall{
				Action:  action,
				TaskID:  p.TaskID,
				TaskIDs: append([]string(nil), p.TaskIDs...),
				Raw:     string(raw),
			})
			callsMu.Unlock()
			switch action {
			case "getTaskScreen":
				return map[string]any{
					"taskId":     p.TaskID,
					"screen":     "live-output-from-host-A:" + p.TaskID,
					"dockScreen": "dock-A",
					"seq":        12,
					"live":       true,
				}, nil
			case "sendTerminalInput":
				return map[string]any{"ok": true, "screen": "after-term-input-on-A:" + p.Text}, nil
			case "adviseCheckpoint":
				return map[string]any{"summary": "host-A-advice", "recommended": "approve"}, nil
			case "reviewAccept":
				return map[string]any{"hint": "accepted-on-A", "markedReleasedCount": 1}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)
	if mgrA.LocalBridgeURL() == "" {
		t.Fatalf("expected Desktop A Connect bridge URL")
	}

	// Seed Desktop A's task with its own local ID ("task_on_A") and shared SyncKey.
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "task_on_A",
		SyncKey:   "local:shared-task-1",
		Source:    domain.SourceLocal,
		Title:     "Distributed Task",
		Status:    domain.StatusRunning,
		StationID: domain.StationClaude,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host A task: %v", err)
	}

	// Boot Desktop B (viewer/controller host) with real Service + Scheduler + Connect Manager.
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

	connOn := true
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_app_rt"}
	coordB := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   hostBID,
		selfHostName: "Desktop-B",
		spaceID:      "space_app_rt",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_app_rt",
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
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)

	group := domain.SyncSpaceGroup{
		SpaceID: "space_app_rt",
		Epoch:   1,
		Members: []domain.SyncGroupMember{
			{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
			{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		},
	}
	mgrA.SyncSpaceMembers(ctx, group)
	mgrB.SyncSpaceMembers(ctx, group)

	// Seed Desktop B's task under a DIFFERENT local ID ("task_on_B") owned by Desktop A!
	if err := stB.SaveTask(ctx, domain.Task{
		ID:            "task_on_B",
		SyncKey:       "local:shared-task-1",
		Source:        domain.SourceLocal,
		Title:         "Distributed Task",
		Status:        domain.StatusRunning,
		StationID:     domain.StationClaude,
		OwnerHostID:   hostAID,
		OwnerHostName: "Desktop-A",
		CreatedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host B task: %v", err)
	}
	if err := stB.SaveTaskScreen(ctx, "task_on_B", "local-stale-snapshot-B"); err != nil {
		t.Fatalf("SaveTaskScreen B: %v", err)
	}

	// 1. getTaskScreen on Desktop B transparently fetches Desktop A's live screen!
	res, err := svcB.Call(ctx, "getTaskScreen", json.RawMessage(`{"taskId":"task_on_B"}`))
	if err != nil {
		t.Fatalf("svcB getTaskScreen: %v", err)
	}
	scrMap := res.(map[string]any)
	if scrMap["screen"] != "live-output-from-host-A:task_on_A" || scrMap["dockScreen"] != "dock-A" || scrMap["remoteReachable"] != true || scrMap["remoteHostName"] != "Desktop-A" {
		t.Fatalf("unexpected remote getTaskScreen result: %+v", scrMap)
	}

	// 2. All in-place continuation actions route transparently to Desktop A!
	if _, err := svcB.Call(ctx, "sendSteer", json.RawMessage(`{"taskId":"task_on_B","text":"继续修复"}`)); err != nil {
		t.Fatalf("svcB sendSteer: %v", err)
	}
	if _, err := svcB.Call(ctx, "replyCheckpoint", json.RawMessage(`{"taskId":"task_on_B","answer":"同意"}`)); err != nil {
		t.Fatalf("svcB replyCheckpoint: %v", err)
	}
	advRes, err := svcB.Call(ctx, "adviseCheckpoint", json.RawMessage(`{"taskId":"task_on_B","useAi":true}`))
	if err != nil {
		t.Fatalf("svcB adviseCheckpoint: %v", err)
	}
	if advMap, ok := advRes.(map[string]any); !ok || advMap["summary"] != "host-A-advice" {
		t.Fatalf("unexpected remote adviseCheckpoint result: %+v", advRes)
	}
	termRes, err := svcB.Call(ctx, "sendTerminalInput", json.RawMessage(`{"taskId":"task_on_B","text":"ls -la","enter":true}`))
	if err != nil {
		t.Fatalf("svcB sendTerminalInput: %v", err)
	}
	if termMap, ok := termRes.(map[string]any); !ok || termMap["screen"] != "after-term-input-on-A:ls -la" {
		t.Fatalf("unexpected remote sendTerminalInput result: %+v", termRes)
	}
	if _, err := svcB.Call(ctx, "abortTask", json.RawMessage(`{"taskId":"task_on_B"}`)); err != nil {
		t.Fatalf("svcB abortTask: %v", err)
	}
	if _, err := svcB.Call(ctx, "reviewRework", json.RawMessage(`{"taskId":"task_on_B","feedback":"补测试"}`)); err != nil {
		t.Fatalf("svcB reviewRework: %v", err)
	}
	accRes, err := svcB.Call(ctx, "reviewAccept", json.RawMessage(`{"taskId":"task_on_B","note":"LGTM"}`))
	if err != nil {
		t.Fatalf("svcB reviewAccept: %v", err)
	}
	if accMap, ok := accRes.(map[string]any); !ok || accMap["hint"] != "accepted-on-A" {
		t.Fatalf("unexpected remote reviewAccept result: %+v", accRes)
	}
	if _, err := svcB.Call(ctx, "dispatch", json.RawMessage(`{"taskIds":["task_on_B"],"stationId":"claude","strategy":"single"}`)); err != nil {
		t.Fatalf("svcB remote dispatch: %v", err)
	}

	callsMu.Lock()
	recorded := append([]hostACall(nil), hostACalls...)
	callsMu.Unlock()

	wantOrder := []string{"getTaskScreen", "sendSteer", "replyCheckpoint", "adviseCheckpoint", "sendTerminalInput", "abortTask", "reviewRework", "reviewAccept", "dispatch"}
	if len(recorded) != len(wantOrder) {
		t.Fatalf("expected %d remote calls on Host A, got %d: %+v", len(wantOrder), len(recorded), recorded)
	}
	for i, wantAct := range wantOrder {
		if recorded[i].Action != wantAct {
			t.Fatalf("call[%d]: want action %s, got %+v", i, wantAct, recorded[i])
		}
		if wantAct == "dispatch" {
			if len(recorded[i].TaskIDs) != 1 || recorded[i].TaskIDs[0] != "task_on_A" {
				t.Fatalf("dispatch call expected resolved taskIds=[task_on_A], got %+v", recorded[i])
			}
		} else if recorded[i].TaskID != "task_on_A" {
			t.Fatalf("call[%d] (%s): expected resolved taskId=task_on_A, got %+v", i, wantAct, recorded[i])
		}
	}

	// 3. dispatch with forceLocal=true stays on Desktop B (never forwarded to Host A).
	callsBeforeForce := len(recorded)
	_, _ = svcB.Call(ctx, "dispatch", json.RawMessage(`{"taskIds":["task_on_B"],"stationId":"claude","strategy":"single","forceLocal":true}`))
	callsMu.Lock()
	callsAfterForce := len(hostACalls)
	callsMu.Unlock()
	if callsAfterForce != callsBeforeForce {
		t.Fatalf("expected forceLocal=true dispatch NOT to forward to Host A (calls %d -> %d)", callsBeforeForce, callsAfterForce)
	}

	// 4. Incoming peer RPC context never re-forwards (loop prevention!).
	localRes, err := svcB.Call(connect.WithIncomingPeerRPC(ctx), "getTaskScreen", json.RawMessage(`{"taskId":"task_on_B"}`))
	if err != nil {
		t.Fatalf("incoming peer ctx getTaskScreen: %v", err)
	}
	if localMap := localRes.(map[string]any); localMap["screen"] != "local-stale-snapshot-B" {
		t.Fatalf("expected incoming peer ctx to read local screen, got %+v", localMap)
	}

	// 5. When Host A goes offline: getTaskScreen falls back cleanly to local persisted snapshot,
	//    and write actions return the crisp Chinese error guiding the user to 「接管到本机」!
	coordB.mu.Lock()
	coordB.status.Peers[0].Online = false
	coordB.mu.Unlock()

	offScrRes, err := svcB.Call(ctx, "getTaskScreen", json.RawMessage(`{"taskId":"task_on_B"}`))
	if err != nil {
		t.Fatalf("expected getTaskScreen offline fallback without error, got %v", err)
	}
	offScrMap := offScrRes.(map[string]any)
	if offScrMap["screen"] != "local-stale-snapshot-B" || offScrMap["remoteReachable"] != false {
		t.Fatalf("expected offline fallback to local snapshot + remoteReachable=false, got %+v", offScrMap)
	}
	if !strings.Contains(offScrMap["remoteError"].(string), "Desktop-A") || !strings.Contains(offScrMap["remoteError"].(string), "接管到本机") {
		t.Fatalf("expected crisp Chinese remoteError, got %+v", offScrMap["remoteError"])
	}

	if _, err := svcB.Call(ctx, "sendSteer", json.RawMessage(`{"taskId":"task_on_B","text":"offline steer"}`)); err == nil || !strings.Contains(err.Error(), "Desktop-A") || !strings.Contains(err.Error(), "接管到本机") {
		t.Fatalf("expected crisp Chinese offline error on sendSteer, got %v", err)
	}
}

func TestServiceRemoteRoutingAuditFixes(t *testing.T) {
	ctx := context.Background()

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

	var dispatchMu sync.Mutex
	var lastDispatchReq domain.DispatchRequest
	var dispatchCount int

	mgrA := connect.NewManager(connect.Options{
		Store: stA,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			switch action {
			case "dispatch":
				var req domain.DispatchRequest
				_ = json.Unmarshal(raw, &req)
				dispatchMu.Lock()
				lastDispatchReq = req
				dispatchCount++
				dispatchMu.Unlock()
				// Return Host A's own task ID and Host A's absolute workspacePath to test Fix #3 normalization!
				return map[string]any{
					"task": map[string]any{
						"id":            "task_on_A",
						"workspacePath": `C:\HostA\private\worktree`,
						"repoPath":      `C:\HostA\private\repo`,
						"st":            "running",
					},
				}, nil
			case "sendSteer", "enqueueTaskMessage":
				return map[string]any{
					"ok": true,
					"task": map[string]any{
						"id":            "task_on_A",
						"workspacePath": `C:\HostA\private\worktree`,
						"repoPath":      `C:\HostA\private\repo`,
					},
				}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)

	_ = stA.SaveTask(ctx, domain.Task{
		ID: "task_on_A", SyncKey: "local:shared-audit-1", Source: domain.SourceLocal, Title: "Audit Task",
		Status: domain.StatusPaused, StationID: domain.StationClaude, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_ = stA.SaveTask(ctx, domain.Task{
		ID: "dep_on_A", SyncKey: "local:shared-dep-1", Source: domain.SourceLocal, Title: "Dep Task",
		Status: domain.StatusRunning, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})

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
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_audit"}
	coordB := &stubAppSyncCoord{
		enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_audit",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_audit", HostID: hostBID, HostName: "Desktop-B", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_audit", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)

	_ = stB.SaveTask(ctx, domain.Task{
		ID: "task_on_B", SyncKey: "local:shared-audit-1", Source: domain.SourceLocal, Title: "Audit Task",
		Status: domain.StatusPaused, StationID: domain.StationClaude, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
		WorkspacePath: `D:\HostB\local\wt`, RepoPath: `D:\HostB\local\repo`,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_ = stB.SaveTask(ctx, domain.Task{
		ID: "dep_on_B", SyncKey: "local:shared-dep-1", Source: domain.SourceLocal, Title: "Dep Task",
		Status: domain.StatusRunning, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_ = stB.SaveTask(ctx, domain.Task{
		ID: "local_only_B", SyncKey: "local:only-B", Source: domain.SourceLocal, Title: "Local Only B",
		Status: domain.StatusInbox, OwnerHostID: hostBID, OwnerHostName: "Desktop-B",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_ = stB.SaveTaskScreen(ctx, "local_only_B", "local-screen-text")

	// Fix #3 + #4: Remote dispatch rewrites returned task.id -> "task_on_B", strips Host A's workspacePath,
	// omits Host B's local repoPath on wire, and resolves dependsOnTaskId via dependsOnSyncKey -> "dep_on_A"!
	dispRes, err := svcB.Call(ctx, "dispatch", json.RawMessage(`{"taskIds":["task_on_B"],"stationId":"claude","strategy":"single","repoPath":"D:\\HostB\\local\\repo","isCodeTask":true,"dependsOnTaskId":"dep_on_B"}`))
	if err != nil {
		t.Fatalf("remote dispatch failed: %v", err)
	}
	dispTask := dispRes.(map[string]any)["task"].(map[string]any)
	if dispTask["id"] != "task_on_B" {
		t.Fatalf("Fix #3 failed: expected task.id rewritten to task_on_B, got %+v", dispTask)
	}
	if dispTask["workspacePath"] == `C:\HostA\private\worktree` {
		t.Fatalf("Fix #3 failed: Host A workspacePath leaked into Desktop B UI response: %+v", dispTask)
	}
	dispatchMu.Lock()
	gotDisp := lastDispatchReq
	dispatchMu.Unlock()
	if gotDisp.RepoPath != "" {
		t.Fatalf("Fix #4 failed: expected Desktop B local repoPath omitted on remote dispatch, got %q", gotDisp.RepoPath)
	}
	if gotDisp.DependsOnTaskID != "dep_on_A" {
		t.Fatalf("Fix #4 failed: expected dependsOnTaskId resolved via syncKey to dep_on_A, got %q", gotDisp.DependsOnTaskID)
	}

	// Fix #3 on sendSteer & enqueueTaskMessage with returnDetail=true!
	for _, act := range []string{"sendSteer", "enqueueTaskMessage"} {
		res, err := svcB.Call(ctx, act, json.RawMessage(`{"taskId":"task_on_B","text":"hi","returnDetail":true}`))
		if err != nil {
			t.Fatalf("%s failed: %v", act, err)
		}
		tk := res.(map[string]any)["task"].(map[string]any)
		if tk["id"] != "task_on_B" || tk["workspacePath"] == `C:\HostA\private\worktree` {
			t.Fatalf("Fix #3 failed on %s: got %+v", act, tk)
		}
	}

	// Fix #4: Mixed-ownership batch dispatch (local_only_B + task_on_B) MUST fail with clear Chinese error!
	_, mixErr := svcB.Call(ctx, "dispatch", json.RawMessage(`{"taskIds":["local_only_B","task_on_B"],"stationId":"claude","strategy":"merge"}`))
	if mixErr == nil || !strings.Contains(mixErr.Error(), "归属不同主机") {
		t.Fatalf("Fix #4 failed: expected clear Chinese mixed-ownership error, got %v", mixErr)
	}

	// Fix #9: Incoming Connect RPC getTaskScreen uses GetLiveOrStoredScreenReadOnly and does NOT mutate local seq!
	_, seqBefore := schedB.GetLiveOrStoredScreenWithSeq(ctx, "local_only_B")
	roRes, err := svcB.Call(connect.WithIncomingConnectRPC(ctx), "getTaskScreen", json.RawMessage(`{"taskId":"local_only_B"}`))
	if err != nil {
		t.Fatalf("incoming read-only getTaskScreen: %v", err)
	}
	roMap := roRes.(map[string]any)
	if roMap["screen"] != "local-screen-text" || roMap["seq"].(uint64) != seqBefore {
		t.Fatalf("Fix #9 failed: expected read-only screen with unchanged seq=%d, got %+v", seqBefore, roMap)
	}
	// Calling again should STILL see exact same seqBefore (no monotonic cursor drift!).
	_, seqAfterRO := schedB.GetLiveOrStoredScreenReadOnly(ctx, "local_only_B")
	if seqAfterRO != seqBefore {
		t.Fatalf("Fix #9 failed: read-only poll mutated seq %d -> %d", seqBefore, seqAfterRO)
	}
}

func TestServiceRemoteWorkspaceReviewFallbacksLifecycleAndAutomation(t *testing.T) {
	ctx := context.Background()

	// Boot Desktop A (remote owner/executor) with live E2EE Connect bridge.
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

	type hostACall struct {
		Action string
		TaskID string
		ID     string
		Raw    string
	}
	var callsMu sync.Mutex
	var hostACalls []hostACall
	recordCall := func(action, taskID, id string, raw json.RawMessage) {
		callsMu.Lock()
		hostACalls = append(hostACalls, hostACall{Action: action, TaskID: taskID, ID: id, Raw: string(raw)})
		callsMu.Unlock()
	}

	mgrA := connect.NewManager(connect.Options{
		Store: stA,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			var p struct {
				TaskID    string `json:"taskId"`
				ID        string `json:"id"`
				FilePath  string `json:"filePath"`
				FilesOnly bool   `json:"filesOnly"`
				MediaID   string `json:"mediaId"`
			}
			_ = json.Unmarshal(raw, &p)
			recordCall(action, p.TaskID, p.ID, raw)
			switch action {
			case "getTaskFileDiff":
				return domain.FileDiffResult{TaskID: p.TaskID, FilePath: p.FilePath, Diff: "+from-host-A", Additions: 3}, nil
			case "refreshTaskGitChanges":
				return map[string]any{
					"files":  []domain.FileChange{{Path: "pkg/a.go", Add: "+5", Del: "-1"}},
					"branch": "feat/remote-a",
					"task": map[string]any{
						"id":            p.TaskID,
						"workspacePath": `C:\HostA\secret\wt`,
						"branchName":    "feat/remote-a",
					},
					"snapshot": domain.Snapshot{},
				}, nil
			case "previewAgentRollback":
				return domain.RollbackPreview{TaskID: p.TaskID, ToRevert: []string{"pkg/a.go"}, Summary: "preview-A"}, nil
			case "rollbackAgentChanges":
				return map[string]any{
					"result":   domain.RollbackResult{TaskID: p.TaskID, RevertedFiles: []string{"pkg/a.go"}, Summary: "rolled-A"},
					"snapshot": domain.Snapshot{},
				}, nil
			case "runCrossReview":
				return map[string]any{
					"findings": []domain.ReviewFinding{{ID: "rf1", Severity: "high", Title: "remote finding"}},
					"engine":   "claude-A",
					"snapshot": domain.Snapshot{},
				}, nil
			case "sendLineReviewFeedback":
				return domain.Snapshot{}, nil
			case "getTaskDevOpsStatus":
				if p.FilesOnly {
					return map[string]any{
						"files":    []domain.FileChange{{Path: "pkg/live.go", Add: "+9", Del: "0"}},
						"branch":   "feat/remote-a",
						"snapshot": domain.Snapshot{},
					}, nil
				}
				return map[string]any{
					"devOps":   domain.DevOpsStatus{Branch: "feat/remote-a", MRStatus: "opened", PipelineStatus: "success"},
					"snapshot": domain.Snapshot{},
				}, nil
			case "stageTaskRelease":
				return map[string]any{
					"release":  &domain.ReleaseRecord{Stage: domain.ReleaseStagePendingProd, Batch: "b-remote"},
					"snapshot": domain.Snapshot{},
				}, nil
			case "generateReviewChecklist":
				return domain.ReviewChecklist{TaskID: p.TaskID, Summary: "checklist-from-A", Engine: "remote"}, nil
			case "previewSourceMedia":
				return map[string]string{"dataUrl": "data:image/png;base64,HOST_A_IMG", "name": p.MediaID + ".png"}, nil
			case "getTaskDetail":
				return map[string]any{
					"task": &domain.Task{
						ID:     p.TaskID,
						Status: domain.StatusNeedsMe,
						ActiveCheckpoint: &domain.Checkpoint{
							ID:     "cp_remote_1",
							TaskID: p.TaskID,
							Kind:   "question",
							Title:  "是否继续发布？",
							Prompt: "请确认远端构建参数",
						},
					},
				}, nil
			case "runAutomationNow":
				return domain.AutomationRun{ID: "run_from_A", AutomationID: p.ID, Status: "completed", Summary: "ran-on-A"}, nil
			case "abortTask":
				return domain.Snapshot{}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)

	// Seed Host A tasks & automation rule with Host A local IDs.
	for _, tk := range []domain.Task{
		{ID: "task_on_A", SyncKey: "local:ws-shared-1", Source: domain.SourceLocal, Title: "Main Remote Task", Status: domain.StatusReview, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "needs_on_A", SyncKey: "local:ws-needs-1", Source: domain.SourceLocal, Title: "NeedsMe Remote Task", Status: domain.StatusNeedsMe, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "run_close_A", SyncKey: "local:abort-close", Source: domain.SourceLocal, Title: "Close Running", Status: domain.StatusRunning, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "run_shelve_A", SyncKey: "local:abort-shelve", Source: domain.SourceLocal, Title: "Shelve NeedsMe", Status: domain.StatusNeedsMe, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "run_archive_A", SyncKey: "local:abort-archive", Source: domain.SourceLocal, Title: "Archive Queued", Status: domain.StatusQueued, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "run_delete_A", SyncKey: "local:abort-delete", Source: domain.SourceLocal, Title: "Delete Running", Status: domain.StatusRunning, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "run_bclose_A", SyncKey: "local:abort-bclose", Source: domain.SourceLocal, Title: "BatchClose Running", Status: domain.StatusRunning, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "rev_close_A", SyncKey: "local:noabort-review", Source: domain.SourceLocal, Title: "Close Review", Status: domain.StatusReview, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
	} {
		if err := stA.SaveTask(ctx, tk); err != nil {
			t.Fatalf("seed Host A task %s: %v", tk.ID, err)
		}
	}

	// Boot Desktop B (viewer/controller).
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
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_ws_rt"}
	coordB := &stubAppSyncCoord{
		enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_ws_rt",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_ws_rt", HostID: hostBID, HostName: "Desktop-B", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: time.Now().UTC()},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_ws_rt", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)

	// Seed automation rules on Host A & Host B with different local IDs and same SyncKey, pinned to Host A.
	_ = stA.SaveAutomation(ctx, domain.AutomationRule{
		ID: "auto_on_A", SyncKey: "auto:pinned-rule-1", Name: "Pinned On A", Enabled: true,
		Prompt: "check", StationID: domain.StationClaude, RunOnHostID: hostAID,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	_ = stB.SaveAutomation(ctx, domain.AutomationRule{
		ID: "auto_on_B", SyncKey: "auto:pinned-rule-1", Name: "Pinned On A", Enabled: true,
		Prompt: "check", StationID: domain.StationClaude, RunOnHostID: hostAID,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})

	syncedFiles := []domain.FileChange{{Path: "synced/file.go", Add: "+12", Del: "-3"}}
	emptyLocalDir := t.TempDir()
	for _, tk := range []domain.Task{
		{
			ID: "task_on_B", SyncKey: "local:ws-shared-1", Source: domain.SourceLocal, Title: "Main Remote Task",
			Status: domain.StatusReview, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
			BranchName: "feat/synced-branch", Files: syncedFiles, WorkspacePath: emptyLocalDir,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		},
		{
			ID: "needs_on_B", SyncKey: "local:ws-needs-1", Source: domain.SourceLocal, Title: "NeedsMe Remote Task",
			Status: domain.StatusNeedsMe, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		},
		{ID: "run_close_B", SyncKey: "local:abort-close", Source: domain.SourceLocal, Title: "Close Running", Status: domain.StatusRunning, OwnerHostID: hostAID, OwnerHostName: "Desktop-A", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "run_shelve_B", SyncKey: "local:abort-shelve", Source: domain.SourceLocal, Title: "Shelve NeedsMe", Status: domain.StatusNeedsMe, OwnerHostID: hostAID, OwnerHostName: "Desktop-A", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "run_delete_B", SyncKey: "local:abort-delete", Source: domain.SourceLocal, Title: "Delete Running", Status: domain.StatusRunning, OwnerHostID: hostAID, OwnerHostName: "Desktop-A", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "run_bclose_B", SyncKey: "local:abort-bclose", Source: domain.SourceLocal, Title: "BatchClose Running", Status: domain.StatusRunning, OwnerHostID: hostAID, OwnerHostName: "Desktop-A", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
		{ID: "rev_close_B", SyncKey: "local:noabort-review", Source: domain.SourceLocal, Title: "Close Review", Status: domain.StatusReview, OwnerHostID: hostAID, OwnerHostName: "Desktop-A", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()},
	} {
		if err := stB.SaveTask(ctx, tk); err != nil {
			t.Fatalf("seed Host B task %s: %v", tk.ID, err)
		}
	}

	// === PART 1: Online forced-remote forwarding (6 actions) ===
	diffRes, err := svcB.Call(ctx, "getTaskFileDiff", json.RawMessage(`{"taskId":"task_on_B","filePath":"pkg/a.go"}`))
	if err != nil {
		t.Fatalf("getTaskFileDiff: %v", err)
	}
	if mp := diffRes.(map[string]any); mp["taskId"] != "task_on_B" || mp["diff"] != "+from-host-A" {
		t.Fatalf("unexpected getTaskFileDiff result: %+v", mp)
	}

	gitRes, err := svcB.Call(ctx, "refreshTaskGitChanges", json.RawMessage(`{"taskId":"task_on_B","forceRefresh":true,"lean":true}`))
	if err != nil {
		t.Fatalf("refreshTaskGitChanges: %v", err)
	}
	if mp := gitRes.(map[string]any); mp["branch"] != "feat/remote-a" || mp["task"].(map[string]any)["id"] != "task_on_B" || mp["task"].(map[string]any)["workspacePath"] == `C:\HostA\secret\wt` {
		t.Fatalf("unexpected refreshTaskGitChanges result: %+v", mp)
	}

	prevRbRes, err := svcB.Call(ctx, "previewAgentRollback", json.RawMessage(`{"taskId":"task_on_B"}`))
	if err != nil {
		t.Fatalf("previewAgentRollback: %v", err)
	}
	if mp := prevRbRes.(map[string]any); mp["taskId"] != "task_on_B" || mp["summary"] != "preview-A" {
		t.Fatalf("unexpected previewAgentRollback result: %+v", mp)
	}

	rbRes, err := svcB.Call(ctx, "rollbackAgentChanges", json.RawMessage(`{"taskId":"task_on_B"}`))
	if err != nil {
		t.Fatalf("rollbackAgentChanges: %v", err)
	}
	if rbMap := rbRes.(map[string]any)["result"].(map[string]any); rbMap["taskId"] != "task_on_B" || rbMap["summary"] != "rolled-A" {
		t.Fatalf("unexpected rollbackAgentChanges result: %+v", rbRes)
	}

	crRes, err := svcB.Call(ctx, "runCrossReview", json.RawMessage(`{"taskId":"task_on_B","useAi":true}`))
	if err != nil {
		t.Fatalf("runCrossReview: %v", err)
	}
	if mp := crRes.(map[string]any); mp["engine"] != "claude-A" || mp["remoteHostName"] != "Desktop-A" {
		t.Fatalf("unexpected runCrossReview result: %+v", mp)
	}

	if _, err := svcB.Call(ctx, "sendLineReviewFeedback", json.RawMessage(`{"taskId":"task_on_B","filePath":"pkg/a.go","line":12,"comment":"fix nil"}`)); err != nil {
		t.Fatalf("sendLineReviewFeedback: %v", err)
	}

	// === PART 2: Online remote-first graceful-degradation actions (5 actions) ===
	devFilesRes, err := svcB.Call(ctx, "getTaskDevOpsStatus", json.RawMessage(`{"taskId":"task_on_B","filesOnly":true,"forceRefresh":true}`))
	if err != nil {
		t.Fatalf("getTaskDevOpsStatus filesOnly online: %v", err)
	}
	if mp := devFilesRes.(map[string]any); mp["branch"] != "feat/remote-a" || mp["remoteReachable"] != true {
		t.Fatalf("unexpected online filesOnly devOps result: %+v", mp)
	}

	devFullRes, err := svcB.Call(ctx, "getTaskDevOpsStatus", json.RawMessage(`{"taskId":"task_on_B","filesOnly":false,"forceRefresh":true}`))
	if err != nil {
		t.Fatalf("getTaskDevOpsStatus full online: %v", err)
	}
	if mp := devFullRes.(map[string]any); mp["remoteReachable"] != true || mp["devOps"].(map[string]any)["mrStatus"] != "opened" {
		t.Fatalf("unexpected online full devOps result: %+v", mp)
	}

	stageRes, err := svcB.Call(ctx, "stageTaskRelease", json.RawMessage(`{"taskId":"task_on_B","stage":"pending_prod","batch":"b-remote"}`))
	if err != nil {
		t.Fatalf("stageTaskRelease online: %v", err)
	}
	if rel := stageRes.(map[string]any)["release"].(map[string]any); rel["batch"] != "b-remote" {
		t.Fatalf("unexpected online stageTaskRelease result: %+v", stageRes)
	}

	chkRes, err := svcB.Call(ctx, "generateReviewChecklist", json.RawMessage(`{"taskId":"task_on_B","useAi":false}`))
	if err != nil {
		t.Fatalf("generateReviewChecklist online: %v", err)
	}
	if mp := chkRes.(map[string]any); mp["taskId"] != "task_on_B" || mp["summary"] != "checklist-from-A" {
		t.Fatalf("unexpected online generateReviewChecklist result: %+v", mp)
	}

	// previewSourceMedia: Host B has no media -> falls back to Host A via peer.previewSourceMedia!
	mediaRes, err := svcB.Call(ctx, "previewSourceMedia", json.RawMessage(`{"taskId":"task_on_B","mediaId":"med_99","thumb":false}`))
	if err != nil {
		t.Fatalf("previewSourceMedia remote fallback failed: %v", err)
	}
	if mp := mediaRes.(map[string]any); mp["dataUrl"] != "data:image/png;base64,HOST_A_IMG" {
		t.Fatalf("unexpected previewSourceMedia fallback result: %+v", mp)
	}

	// getTaskDetail: remote needs_me task without local ActiveCheckpoint hydrates from Host A & normalizes cp.TaskID!
	detRes, err := svcB.Call(ctx, "getTaskDetail", json.RawMessage(`{"taskId":"needs_on_B"}`))
	if err != nil {
		t.Fatalf("getTaskDetail online hydrate: %v", err)
	}
	detTask := detRes.(map[string]any)["task"].(*domain.Task)
	if detTask.ActiveCheckpoint == nil || detTask.ActiveCheckpoint.ID != "cp_remote_1" || detTask.ActiveCheckpoint.TaskID != "needs_on_B" {
		t.Fatalf("expected hydrated & normalized ActiveCheckpoint, got %+v", detTask.ActiveCheckpoint)
	}

	// === PART 3: Lifecycle close/shelve/archive/delete/batchClose auto-abort active remote tasks ===
	if _, err := svcB.Call(ctx, "closeTask", json.RawMessage(`{"taskId":"run_close_B","note":"done"}`)); err != nil {
		t.Fatalf("closeTask active remote: %v", err)
	}
	if _, err := svcB.Call(ctx, "shelveTask", json.RawMessage(`{"taskId":"run_shelve_B"}`)); err != nil {
		t.Fatalf("shelveTask active remote: %v", err)
	}
	// Seed queued task right before archiveTask so earlier closeTask's queue pump does not dequeue it first.
	if err := stB.SaveTask(ctx, domain.Task{
		ID: "run_archive_B", SyncKey: "local:abort-archive", Source: domain.SourceLocal, Title: "Archive Queued",
		Status: domain.StatusQueued, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed run_archive_B: %v", err)
	}
	if _, err := svcB.Call(ctx, "archiveTask", json.RawMessage(`{"taskId":"run_archive_B"}`)); err != nil {
		t.Fatalf("archiveTask active remote: %v", err)
	}
	if _, err := svcB.Call(ctx, "deleteTask", json.RawMessage(`{"taskId":"run_delete_B"}`)); err != nil {
		t.Fatalf("deleteTask active remote: %v", err)
	}
	if _, err := svcB.Call(ctx, "batchCloseTasks", json.RawMessage(`{"items":[{"taskId":"run_bclose_B","note":"batch"}]}`)); err != nil {
		t.Fatalf("batchCloseTasks active remote: %v", err)
	}
	// Closing a non-active (review) remote task MUST NOT trigger abortTask!
	if _, err := svcB.Call(ctx, "closeTask", json.RawMessage(`{"taskId":"rev_close_B","note":"done"}`)); err != nil {
		t.Fatalf("closeTask review remote: %v", err)
	}

	// === PART 4: runAutomationNow pinned to Host A via RunOnHostID ===
	autoRes, err := svcB.Call(ctx, "runAutomationNow", json.RawMessage(`{"id":"auto_on_B"}`))
	if err != nil {
		t.Fatalf("runAutomationNow remote forward: %v", err)
	}
	if mp := autoRes.(map[string]any); mp["id"] != "run_from_A" || mp["automationId"] != "auto_on_A" {
		t.Fatalf("unexpected remote runAutomationNow result: %+v", mp)
	}

	// Verify exact remote calls received by Host A so far!
	callsMu.Lock()
	recorded := append([]hostACall(nil), hostACalls...)
	callsMu.Unlock()

	abortedTargets := map[string]bool{}
	foundAutoOnA := false
	for _, c := range recorded {
		if c.Action == "abortTask" {
			abortedTargets[c.TaskID] = true
		}
		if c.Action == "runAutomationNow" && c.ID == "auto_on_A" {
			foundAutoOnA = true
		}
	}
	for _, wantAborted := range []string{"run_close_A", "run_shelve_A", "run_archive_A", "run_delete_A", "run_bclose_A"} {
		if !abortedTargets[wantAborted] {
			t.Fatalf("expected lifecycle action to send abortTask for %s, got aborted=%+v", wantAborted, abortedTargets)
		}
	}
	if abortedTargets["rev_close_A"] {
		t.Fatalf("expected non-active review task NOT to send abortTask, got %+v", abortedTargets)
	}
	if !foundAutoOnA {
		t.Fatalf("expected runAutomationNow forwarded to Host A with resolved id=auto_on_A, calls=%+v", recorded)
	}

	// Incoming peer RPC context MUST NOT loop back to Host A.
	callsBeforeLoop := len(recorded)
	_, _ = svcB.Call(connect.WithIncomingPeerRPC(ctx), "getTaskFileDiff", json.RawMessage(`{"taskId":"task_on_B","filePath":"pkg/a.go"}`))
	_, _ = svcB.Call(connect.WithIncomingPeerRPC(ctx), "runAutomationNow", json.RawMessage(`{"id":"auto_on_B"}`))
	callsMu.Lock()
	callsAfterLoop := len(hostACalls)
	callsMu.Unlock()
	if callsAfterLoop != callsBeforeLoop {
		t.Fatalf("expected WithIncomingPeerRPC NOT to forward back to Host A (%d -> %d)", callsBeforeLoop, callsAfterLoop)
	}

	// === PART 5: Offline behavior (forced errors vs graceful fallbacks vs non-blocking close vs automation offline error) ===
	coordB.mu.Lock()
	coordB.status.Peers[0].Online = false
	coordB.mu.Unlock()

	// 5a. All 6 forced-remote actions return crisp Chinese error mentioning Desktop-A and 「接管到本机」!
	forcedOfflineCases := []struct {
		action string
		raw    string
	}{
		{"getTaskFileDiff", `{"taskId":"task_on_B","filePath":"pkg/a.go"}`},
		{"refreshTaskGitChanges", `{"taskId":"task_on_B","forceRefresh":true}`},
		{"previewAgentRollback", `{"taskId":"task_on_B"}`},
		{"rollbackAgentChanges", `{"taskId":"task_on_B"}`},
		{"runCrossReview", `{"taskId":"task_on_B","useAi":true}`},
		{"sendLineReviewFeedback", `{"taskId":"task_on_B","filePath":"pkg/a.go","line":1,"comment":"x"}`},
	}
	for _, tc := range forcedOfflineCases {
		_, err := svcB.Call(ctx, tc.action, json.RawMessage(tc.raw))
		if err == nil || !strings.Contains(err.Error(), "Desktop-A") || !strings.Contains(err.Error(), "接管到本机") {
			t.Fatalf("%s offline: expected crisp Chinese error mentioning Desktop-A and 接管到本机, got %v", tc.action, err)
		}
	}

	// 5b. getTaskDevOpsStatus(filesOnly=true) offline returns existing synced Files without clearing DB!
	offFilesRes, err := svcB.Call(ctx, "getTaskDevOpsStatus", json.RawMessage(`{"taskId":"task_on_B","filesOnly":true,"forceRefresh":true}`))
	if err != nil {
		t.Fatalf("getTaskDevOpsStatus filesOnly offline should not error: %v", err)
	}
	offFilesMap := offFilesRes.(map[string]any)
	gotFiles, _ := offFilesMap["files"].([]domain.FileChange)
	if offFilesMap["remoteReachable"] != false || len(gotFiles) != 1 || gotFiles[0].Path != "synced/file.go" {
		t.Fatalf("expected offline filesOnly to preserve synced Files snapshot, got %+v", offFilesMap)
	}
	if storedTk, _ := stB.GetTask(ctx, "task_on_B"); storedTk == nil || len(storedTk.Files) != 1 || storedTk.Files[0].Path != "synced/file.go" {
		t.Fatalf("expected DB Files preserved after offline filesOnly, got %+v", storedTk)
	}

	// 5c. getTaskDevOpsStatus(filesOnly=false, forceRefresh=true) offline falls back locally AND preserves synced Files!
	offFullRes, err := svcB.Call(ctx, "getTaskDevOpsStatus", json.RawMessage(`{"taskId":"task_on_B","filesOnly":false,"forceRefresh":true,"lean":true}`))
	if err != nil {
		t.Fatalf("getTaskDevOpsStatus full offline should gracefully degrade: %v", err)
	}
	offFullMap := offFullRes.(map[string]any)
	if offFullMap["remoteReachable"] != false {
		t.Fatalf("expected remoteReachable=false on offline full devOps fallback, got %+v", offFullMap)
	}
	if storedTk, _ := stB.GetTask(ctx, "task_on_B"); storedTk == nil || len(storedTk.Files) != 1 || storedTk.Files[0].Path != "synced/file.go" {
		t.Fatalf("expected DB synced Files strictly preserved after offline full devOps fallback, got %+v", storedTk)
	}

	// 5d. stageTaskRelease offline falls back to local execution!
	offStageRes, err := svcB.Call(ctx, "stageTaskRelease", json.RawMessage(`{"taskId":"task_on_B","stage":"pending_prod","batch":"b-local-fallback"}`))
	if err != nil {
		t.Fatalf("stageTaskRelease offline fallback failed: %v", err)
	}
	if rel, ok := offStageRes.(map[string]any)["release"].(*domain.ReleaseRecord); !ok || rel == nil || rel.Batch != "b-local-fallback" {
		t.Fatalf("expected local stageTaskRelease fallback result, got %+v", offStageRes)
	}

	// 5e. generateReviewChecklist offline falls back to local execution!
	offChkRes, err := svcB.Call(ctx, "generateReviewChecklist", json.RawMessage(`{"taskId":"task_on_B","useAi":false}`))
	if err != nil {
		t.Fatalf("generateReviewChecklist offline fallback failed: %v", err)
	}
	if chk, ok := offChkRes.(domain.ReviewChecklist); !ok || chk.TaskID != "task_on_B" {
		t.Fatalf("expected local generateReviewChecklist fallback result, got %T %+v", offChkRes, offChkRes)
	}

	// 5f. getTaskDetail on remote needs_me task when Host A is offline still returns local detail without error!
	offDetRes, err := svcB.Call(ctx, "getTaskDetail", json.RawMessage(`{"taskId":"needs_on_B"}`))
	if err != nil {
		t.Fatalf("getTaskDetail offline should not error: %v", err)
	}
	if tk := offDetRes.(map[string]any)["task"].(*domain.Task); tk.ID != "needs_on_B" || tk.ActiveCheckpoint != nil {
		t.Fatalf("unexpected offline getTaskDetail result: %+v", tk)
	}

	// 5g. closeTask on active remote task when Host A is offline MUST NOT block or fail!
	_ = stB.SaveTask(ctx, domain.Task{
		ID: "run_off_close_B", SyncKey: "local:abort-off-close", Source: domain.SourceLocal, Title: "Offline Close Running",
		Status: domain.StatusRunning, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	if _, err := svcB.Call(ctx, "closeTask", json.RawMessage(`{"taskId":"run_off_close_B","note":"force close offline"}`)); err != nil {
		t.Fatalf("closeTask when remote host offline should still succeed locally: %v", err)
	}

	// 5h. runAutomationNow when pinned host is offline returns crisp Chinese error!
	_, autoOffErr := svcB.Call(ctx, "runAutomationNow", json.RawMessage(`{"id":"auto_on_B"}`))
	if autoOffErr == nil || !strings.Contains(autoOffErr.Error(), "该规则绑定在「Desktop-A」执行，当前离线") {
		t.Fatalf("expected crisp Chinese offline automation error, got %v", autoOffErr)
	}
}

func TestWave3_RemainingRemoteRoutingAndMultiHostUpdate(t *testing.T) {
	ctx := context.Background()

	// Boot Desktop A with real Service + Scheduler + Connect Manager so we exercise real peer.triggerSelfUpdate & routing!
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

	type hostARec struct {
		Action string
		Body   map[string]any
	}
	var callsMu sync.Mutex
	var hostACalls []hostARec

	schedA := scheduler.New(stA, probe.New(), sources.NewSyncer(stA), agents.NewRegistry(), nil, func(string, any) {})
	svcA := NewService(stA, schedA, nil, nil, true)
	quitCalled := make(chan struct{}, 1)
	svcA.updDownloadInstallFn = func(ctx context.Context, onProgress func(updater.ProgressEvent)) (updater.ApplyResult, error) {
		if onProgress != nil {
			onProgress(updater.ProgressEvent{Stage: "downloading", Percent: 50, Message: "downloading"})
			onProgress(updater.ProgressEvent{Stage: "installing", Percent: 95, Message: "installing"})
		}
		return updater.ApplyResult{Started: true, NeedExit: true, Message: "ready"}, nil
	}
	svcA.updQuitFn = func() {
		select {
		case quitCalled <- struct{}{}:
		default:
		}
	}

	mgrA := connect.NewManager(connect.Options{
		Store: stA,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			var mp map[string]any
			_ = json.Unmarshal(raw, &mp)
			callsMu.Lock()
			hostACalls = append(hostACalls, hostARec{Action: action, Body: mp})
			callsMu.Unlock()
			switch action {
			case "peerTriggerSelfUpdate", "peerGetSelfUpdateStatus":
				return svcA.Call(ctx, action, raw)
			case "previewLocalFile":
				return map[string]any{"kind": "code", "name": "remote.go", "content": "package main"}, nil
			case "stopChatTurn":
				return map[string]any{"ok": true, "stopped": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)
	svcA.SetConnectManager(mgrA)

	now := time.Now().UTC()
	_ = stA.SaveTask(ctx, domain.Task{
		ID: "task_A", SyncKey: "local:w3-main", Source: domain.SourceLocal, Title: "Main",
		Status: domain.StatusRunning, CreatedAt: now, UpdatedAt: now,
	})
	_ = stA.SaveTask(ctx, domain.Task{
		ID: "sub_A", SyncKey: "local:w3-sub", Source: domain.SourceLocal, Title: "Sub",
		Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	})
	_ = stA.SaveChatSession(ctx, domain.ChatSession{
		ID: "chat_A", SyncKey: "chat:w3-1", Title: "Chat", CreatedAt: now, UpdatedAt: now,
	})

	// Boot Desktop B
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
	svcB.updCheckFn = func(ctx context.Context) (updater.CheckResult, error) {
		return updater.CheckResult{
			CurrentVersion: "0.1.221",
			LatestVersion:  "0.1.225",
			HasUpdate:      true,
			ReleaseNotes:   "Multi-host update test",
		}, nil
	}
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
	connOn := true
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_w3"}
	coordB := &stubAppSyncCoord{
		enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_w3",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_w3", HostID: hostBID, HostName: "Desktop-B", GroupEpoch: 1,
			Members: []domain.SyncGroupMember{
				{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
				{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
			},
			Peers: []domain.SyncPeerProfile{
				{
					HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOn, AppVersion: "0.1.223", ActiveRuns: 1,
					ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: now,
				},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	group := domain.SyncSpaceGroup{
		SpaceID: "space_w3", Epoch: 1,
		Members: []domain.SyncGroupMember{
			{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
			{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		},
	}
	mgrA.SyncSpaceMembers(ctx, group)
	mgrB.SyncSpaceMembers(ctx, group)

	_ = stB.SaveTask(ctx, domain.Task{
		ID: "task_B", SyncKey: "local:w3-main", Source: domain.SourceLocal, Title: "Main",
		Status: domain.StatusRunning, OwnerHostID: hostAID, OwnerHostName: "Desktop-A",
		CreatedAt: now, UpdatedAt: now,
	})
	_ = stB.SaveTask(ctx, domain.Task{
		ID: "sub_B", SyncKey: "local:w3-sub", Source: domain.SourceLocal, Title: "Sub",
		Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	})
	_ = stB.SaveChatSession(ctx, domain.ChatSession{
		ID: "chat_B", SyncKey: "chat:w3-1", Title: "Chat", ActiveHostID: hostAID, CreatedAt: now, UpdatedAt: now,
	})

	// 1. Test remaining remote peer routed actions from B -> A.
	routedActions := []struct {
		action string
		raw    string
	}{
		{"sendQueuedMessageNow", `{"taskId":"task_B","msgId":"q1"}`},
		{"removeQueuedMessage", `{"taskId":"task_B","msgId":"q1"}`},
		{"updateQueuedMessage", `{"taskId":"task_B","msgId":"q1","text":"hi"}`},
		{"reorderQueuedMessages", `{"taskId":"task_B","orderedIds":["q2","q1"]}`},
		{"attachBytes", `{"taskId":"task_B","name":"a.txt","mimeType":"text/plain","dataBase64":"aGk=","deliverNow":true}`},
		{"attachText", `{"taskId":"task_B","name":"note.txt","content":"hello"}`},
		{"updateTaskRunConfig", `{"taskId":"task_B","model":"opus","applyNow":true}`},
		{"appendSubtasks", `{"taskId":"task_B","addTaskIds":["sub_B"],"note":"add"}`},
		{"removeSubtask", `{"taskId":"task_B","subtaskId":"sub_B","note":"rm"}`},
		{"syncDesktopSession", `{"taskId":"task_B"}`},
		{"previewLocalFile", `{"taskId":"task_B","path":"nonexistent-on-b.go"}`},
		{"runReleaseAutoRegression", `{"deployTaskId":"task_B"}`},
		{"stopChatTurn", `{"sessionId":"chat_B"}`},
		{"resetTaskToInbox", `{"taskId":"task_B"}`},
	}
	for _, tc := range routedActions {
		if _, err := svcB.Call(ctx, tc.action, json.RawMessage(tc.raw)); err != nil {
			t.Fatalf("routed action %s failed: %v", tc.action, err)
		}
	}
	// Verify task_B ownership was cleared by resetTaskToInbox!
	if resetB, _ := stB.GetTask(ctx, "task_B"); resetB == nil || resetB.OwnerHostID != "" || resetB.Status != domain.StatusInbox {
		t.Fatalf("expected resetTaskToInbox to clear OwnerHostID and reset status, got %+v", resetB)
	}

	// 2. Test createLocalTask idempotency by syncKey.
	if _, err := svcB.Call(ctx, "createLocalTask", json.RawMessage(`{"title":"Dedup Task","syncKey":"local:mob_dedup_1"}`)); err != nil {
		t.Fatalf("createLocalTask #1: %v", err)
	}
	if _, err := svcB.Call(ctx, "createLocalTask", json.RawMessage(`{"title":"Dedup Task","syncKey":"local:mob_dedup_1"}`)); err != nil {
		t.Fatalf("createLocalTask #2: %v", err)
	}
	allB, _ := stB.ListTasksLight(ctx)
	dedupCount := 0
	for _, tk := range allB {
		if tk.SyncKey == "local:mob_dedup_1" {
			dedupCount++
		}
	}
	if dedupCount != 1 {
		t.Fatalf("expected exactly 1 task for idempotent syncKey, got %d", dedupCount)
	}

	// 3. Test Multi-Host Update: checkMultiHostUpdates + busy guard + force update over Connect!
	chkRaw, err := svcB.Call(ctx, "checkMultiHostUpdates", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("checkMultiHostUpdates: %v", err)
	}
	chkRes := chkRaw.(MultiHostUpdateCheckResult)
	if !chkRes.HasAnyUpdate || chkRes.LatestVersion != "0.1.225" || !chkRes.SelfNeedsUpdate {
		t.Fatalf("unexpected checkMultiHostUpdates result: %+v", chkRes)
	}

	// Desktop A currently has 1 running task ("task_A") -> trigger without force MUST return busy=true!
	busyRaw, err := svcB.Call(ctx, "triggerRemotePeerUpdate", json.RawMessage(`{"hostId":"`+hostAID+`","targetVersion":"0.1.225","force":false}`))
	if err != nil {
		t.Fatalf("triggerRemotePeerUpdate busy: %v", err)
	}
	busyRes := busyRaw.(MultiHostPeerTriggerResult)
	if busyRes.Accepted || !busyRes.Busy || busyRes.ActiveRuns != 1 {
		t.Fatalf("expected busy=true activeRuns=1 when Host A has running task, got %+v", busyRes)
	}

	// Trigger with force=true via triggerMultiHostUpdate -> accepted over Connect and triggers Host A quit hook!
	batchRaw, err := svcB.Call(ctx, "triggerMultiHostUpdate", json.RawMessage(`{"hostIds":["`+hostAID+`"],"includeSelf":true,"targetVersion":"0.1.225","force":true}`))
	if err != nil {
		t.Fatalf("triggerMultiHostUpdate force: %v", err)
	}
	batchRes := batchRaw.(MultiHostBatchUpdateResult)
	if batchRes.AcceptedCount != 1 || !batchRes.IncludeSelf || len(batchRes.Results) != 1 || batchRes.Results[0].Channel != "connect" {
		t.Fatalf("unexpected triggerMultiHostUpdate result: %+v", batchRes)
	}
	select {
	case <-quitCalled:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected Host A controlled self-update to complete and invoke quit hook")
	}

	// 4. HandleRemoteUpdateCommand ignores expired commands and deduplicates RequestID.
	expiredCmd := domain.RemoteUpdateCommand{
		RequestID:     "cmd_expired",
		TargetHostID:  hostBID,
		TargetVersion: "0.1.225",
		Force:         true,
		ExpiresAt:     time.Now().UTC().Add(-time.Minute),
	}
	svcB.HandleRemoteUpdateCommand(ctx, expiredCmd)
	stSelf := svcB.GetSelfUpdateStatus(ctx)
	if stSelf["inFlight"] == true {
		t.Fatalf("expected expired RemoteUpdateCommand to be ignored, got %+v", stSelf)
	}
}

func TestMultiHostUpdates_PollOnlyCacheAndUnsupportedOldVersion(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	var ghCalls atomic.Int32
	var failGH atomic.Bool
	svc.updCheckFn = func(ctx context.Context) (updater.CheckResult, error) {
		ghCalls.Add(1)
		if failGH.Load() {
			return updater.CheckResult{}, errors.New("无法连接 GitHub 检查更新：域名解析失败，请检查网络连接或系统代理设置后重试")
		}
		return updater.CheckResult{
			CurrentVersion: "0.1.224",
			LatestVersion:  "0.1.225",
			HasUpdate:      true,
			ReleaseNotes:   "v0.1.225 notes",
		}, nil
	}

	now := time.Now().UTC()
	connOn := true
	coord := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   "host_self",
		selfHostName: "Self-PC",
		spaceID:      "space_upd_test",
		status: &domain.SyncStatus{
			Enabled:  true,
			SpaceID:  "space_upd_test",
			HostID:   "host_self",
			HostName: "Self-PC",
			Members: []domain.SyncGroupMember{
				{HostID: "host_self", HostName: "Self-PC", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "host_old", HostName: "Old-PC", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "host_new", HostName: "New-PC", Role: domain.SyncRoleDesktopAdmin},
			},
			Peers: []domain.SyncPeerProfile{
				{
					HostID: "host_old", HostName: "Old-PC", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOn, AppVersion: "0.1.222", LastHeartbeat: now,
				},
				{
					HostID: "host_new", HostName: "New-PC", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOn, AppVersion: "0.1.223", LastHeartbeat: now,
					UpdateState: "downloading", UpdateProgress: 42,
				},
			},
		},
	}
	mgr := connect.NewManager(connect.Options{Store: st, RPCFn: svc.Call, SnapFn: sched.Snapshot})
	defer mgr.Close()
	mgr.SetSyncCoordinator(coord)
	svc.SetConnectManager(mgr)
	svc.syncStatusFn = coord.Status

	// 1. pollOnly=true MUST NOT hit GitHub API at all (0 calls), and still populates peers & version compatibility!
	pollRaw, err := svc.Call(ctx, "checkMultiHostUpdates", json.RawMessage(`{"pollOnly":true}`))
	if err != nil {
		t.Fatalf("pollOnly checkMultiHostUpdates failed: %v", err)
	}
	if ghCalls.Load() != 0 {
		t.Fatalf("expected 0 GitHub API calls in pollOnly mode, got %d", ghCalls.Load())
	}
	pollRes := pollRaw.(MultiHostUpdateCheckResult)
	if !pollRes.FromCache {
		t.Fatalf("expected FromCache=true on pollOnly result")
	}

	// 2. Non-poll check hits GitHub once, populates cache, and marks host_old (< v0.1.223) as SupportsRemoteUpdate=false.
	fullRaw, err := svc.Call(ctx, "checkMultiHostUpdates", json.RawMessage(`{"pollOnly":false,"forceRefresh":false}`))
	if err != nil {
		t.Fatalf("full checkMultiHostUpdates failed: %v", err)
	}
	if ghCalls.Load() != 1 {
		t.Fatalf("expected 1 GitHub API call, got %d", ghCalls.Load())
	}
	fullRes := fullRaw.(MultiHostUpdateCheckResult)
	var oldPeer, newPeer *MultiHostPeerUpdateInfo
	for i := range fullRes.Peers {
		switch fullRes.Peers[i].HostID {
		case "host_old":
			oldPeer = &fullRes.Peers[i]
		case "host_new":
			newPeer = &fullRes.Peers[i]
		}
	}
	if oldPeer == nil || oldPeer.SupportsRemoteUpdate || !strings.Contains(oldPeer.RemoteUpdateHint, "v0.1.223+") {
		t.Fatalf("expected host_old (0.1.222) SupportsRemoteUpdate=false with v0.1.223+ hint, got %+v", oldPeer)
	}
	if newPeer == nil || !newPeer.SupportsRemoteUpdate || newPeer.UpdateState != "downloading" || newPeer.UpdateProgress != 42 {
		t.Fatalf("expected host_new (0.1.223) SupportsRemoteUpdate=true with live progress, got %+v", newPeer)
	}

	// 3. Second non-poll call within 60s reuses cache (ghCalls stays 1); pollOnly also reuses cached LatestVersion (0.1.225).
	if _, err := svc.Call(ctx, "checkMultiHostUpdates", json.RawMessage(`{"pollOnly":false}`)); err != nil {
		t.Fatalf("cached checkMultiHostUpdates failed: %v", err)
	}
	if ghCalls.Load() != 1 {
		t.Fatalf("expected 60s cache hit (ghCalls=1), got %d", ghCalls.Load())
	}
	pollAfterRaw, err := svc.Call(ctx, "checkMultiHostUpdates", json.RawMessage(`{"pollOnly":true}`))
	if err != nil {
		t.Fatalf("pollOnly after cache failed: %v", err)
	}
	if pollAfter := pollAfterRaw.(MultiHostUpdateCheckResult); pollAfter.LatestVersion != "0.1.225" || ghCalls.Load() != 1 {
		t.Fatalf("expected pollOnly to reuse cached latestVersion=0.1.225 with 0 extra calls, got %+v calls=%d", pollAfter, ghCalls.Load())
	}

	// 4. forceRefresh=true when GitHub temporarily fails degrades gracefully using cache + CheckWarning!
	failGH.Store(true)
	warnRaw, err := svc.Call(ctx, "checkMultiHostUpdates", json.RawMessage(`{"pollOnly":false,"forceRefresh":true}`))
	if err != nil {
		t.Fatalf("expected graceful degradation with CheckWarning instead of error, got %v", err)
	}
	warnRes := warnRaw.(MultiHostUpdateCheckResult)
	if ghCalls.Load() != 2 || warnRes.LatestVersion != "0.1.225" || warnRes.CheckWarning == "" {
		t.Fatalf("expected CheckWarning with cached latestVersion=0.1.225, got %+v calls=%d", warnRes, ghCalls.Load())
	}

	// 5. triggerRemotePeerUpdate on host_old (< v0.1.223) immediately returns status=unsupported_version without RPC/mailbox!
	trigRaw, err := svc.Call(ctx, "triggerRemotePeerUpdate", json.RawMessage(`{"hostId":"host_old","targetVersion":"0.1.225","force":true}`))
	if err != nil {
		t.Fatalf("triggerRemotePeerUpdate unsupported version should return structured result, got err=%v", err)
	}
	trigRes := trigRaw.(MultiHostPeerTriggerResult)
	if trigRes.Accepted || trigRes.Status != "unsupported_version" || !strings.Contains(trigRes.Message, "v0.1.223+") {
		t.Fatalf("expected unsupported_version result for 0.1.222 peer, got %+v", trigRes)
	}
}
