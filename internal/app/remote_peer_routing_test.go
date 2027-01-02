package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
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
	// Re-seed local snapshot to distinguish local DB read from live Host-A fetch (since step 1 async-cached Host A's screen locally).
	if err := stB.SaveTaskScreen(ctx, "task_on_B", "local-stale-snapshot-B"); err != nil {
		t.Fatalf("re-seed local screen B: %v", err)
	}
	callsBeforeLoop := callsAfterForce
	localRes, err := svcB.Call(connect.WithIncomingPeerRPC(ctx), "getTaskScreen", json.RawMessage(`{"taskId":"task_on_B"}`))
	if err != nil {
		t.Fatalf("incoming peer ctx getTaskScreen: %v", err)
	}
	callsMu.Lock()
	callsAfterLoop := len(hostACalls)
	callsMu.Unlock()
	if callsAfterLoop != callsBeforeLoop {
		t.Fatalf("expected incoming peer ctx NOT to forward to Host A (calls %d -> %d)", callsBeforeLoop, callsAfterLoop)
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
	shelvedTargets := map[string]bool{}
	foundAutoOnA := false
	for _, c := range recorded {
		if c.Action == "abortTask" {
			abortedTargets[c.TaskID] = true
		}
		if c.Action == "shelveTask" {
			shelvedTargets[c.TaskID] = true
		}
		if c.Action == "runAutomationNow" && c.ID == "auto_on_A" {
			foundAutoOnA = true
		}
	}
	for _, wantAborted := range []string{"run_close_A", "run_archive_A", "run_delete_A", "run_bclose_A"} {
		if !abortedTargets[wantAborted] {
			t.Fatalf("expected lifecycle action to send abortTask for %s, got aborted=%+v", wantAborted, abortedTargets)
		}
	}
	if !shelvedTargets["run_shelve_A"] {
		t.Fatalf("expected shelveTask to forward peer.shelveTask for run_shelve_A, got shelved=%+v", shelvedTargets)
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

func TestUniversalPeerFallbackAndDownloadInFlightGuard(t *testing.T) {
	ctx := context.Background()

	// === 1. Setup Host A (has terminal screen + source media) and Host B (unowned tasks, empty local cache) ===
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

	// Seed Host A with the legacy review task (matching syncKey) + inbox task with source media.
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "legacy_on_A",
		SyncKey:   "local:legacy-review-1",
		Source:    domain.SourceLocal,
		Title:     "复核OONA首轮压测性能指标",
		Status:    domain.StatusReview,
		StationID: domain.StationClaude,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host A legacy task: %v", err)
	}
	if err := stA.SaveTaskScreen(ctx, "legacy_on_A", "OONA-BENCH-OUTPUT-FROM-HOST-A"); err != nil {
		t.Fatalf("SaveTaskScreen A: %v", err)
	}
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "inbox_on_A",
		SyncKey:   "local:inbox-media-1",
		Source:    domain.SourceLocal,
		Title:     "Inbox Media Task",
		Status:    domain.StatusInbox,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host A inbox task: %v", err)
	}

	pngBytes := []byte("\x89PNG\r\n\x1a\nFAKE_PNG_BYTES_123456")
	pngDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	var steerHitOnA atomic.Int32
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "legacy_steer_A",
		SyncKey:   "local:legacy-steer-1",
		Source:    domain.SourceLocal,
		Title:     "Legacy Steer Task",
		Status:    domain.StatusReview,
		StationID: domain.StationClaude,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host A legacy steer task: %v", err)
	}
	if err := stA.SaveTaskScreen(ctx, "legacy_steer_A", "HOST-A-STEER-SCREEN"); err != nil {
		t.Fatalf("SaveTaskScreen steer A: %v", err)
	}

	mgrA := connect.NewManager(connect.Options{
		Store: stA,
		RPCFn: func(c context.Context, action string, raw json.RawMessage) (any, error) {
			var mp map[string]any
			_ = json.Unmarshal(raw, &mp)
			switch action {
			case "getTaskScreen":
				tid, _ := mp["taskId"].(string)
				scr, _ := stA.GetTaskScreen(c, tid)
				return map[string]any{"taskId": tid, "screen": scr, "seq": float64(7), "live": false}, nil
			case "sendSteer":
				steerHitOnA.Add(1)
				tid, _ := mp["taskId"].(string)
				return map[string]any{"ok": true, "task": map[string]any{"id": tid, "st": "running"}}, nil
			case "previewSourceMedia":
				return map[string]any{
					"dataUrl":  pngDataURL,
					"name":     "bench_chart.png",
					"mimeType": "image/png",
				}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)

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
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_univ_fb"}
	coordB := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   hostBID,
		selfHostName: "Desktop-B",
		spaceID:      "space_univ_fb",
		status: &domain.SyncStatus{
			Enabled:  true,
			SpaceID:  "space_univ_fb",
			HostID:   hostBID,
			HostName: "Desktop-B",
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
	svcB.syncStatusFn = coordB.Status
	group := domain.SyncSpaceGroup{
		SpaceID: "space_univ_fb",
		Epoch:   1,
		Members: coordB.status.Members,
	}
	mgrA.SyncSpaceMembers(ctx, group)
	mgrB.SyncSpaceMembers(ctx, group)

	// Seed Host B with legacy review task (OwnerHostID == "") and NO local screen!
	if err := stB.SaveTask(ctx, domain.Task{
		ID:          "legacy_on_B",
		SyncKey:     "local:legacy-review-1",
		Source:      domain.SourceLocal,
		Title:       "复核OONA首轮压测性能指标",
		Status:      domain.StatusReview,
		StationID:   domain.StationClaude,
		OwnerHostID: "",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host B legacy task: %v", err)
	}
	// Seed Host B with inbox task (OwnerHostID == "") + SourceMedia without LocalPath!
	if err := stB.SaveTask(ctx, domain.Task{
		ID:          "inbox_on_B",
		SyncKey:     "local:inbox-media-1",
		Source:      domain.SourceLocal,
		Title:       "Inbox Media Task",
		Status:      domain.StatusInbox,
		OwnerHostID: "",
		SourceMedia: []domain.SourceMedia{
			{ID: "med_inbox_1", Name: "bench_chart.png", Kind: "image", Source: "yunxiao"},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host B inbox task: %v", err)
	}

	// 1a. getTaskScreen with OwnerHostID == "" falls back to online peer Host A and persists locally!
	scrRaw, err := svcB.Call(ctx, "getTaskScreen", json.RawMessage(`{"taskId":"legacy_on_B"}`))
	if err != nil {
		t.Fatalf("getTaskScreen peer fallback failed: %v", err)
	}
	scrMap := scrRaw.(map[string]any)
	if scrMap["screen"] != "OONA-BENCH-OUTPUT-FROM-HOST-A" || scrMap["remoteReachable"] != true || scrMap["remoteHostId"] != hostAID {
		t.Fatalf("unexpected getTaskScreen peer fallback result: %+v", scrMap)
	}
	savedScr, err := stB.GetTaskScreen(ctx, "legacy_on_B")
	if err != nil || savedScr != "OONA-BENCH-OUTPUT-FROM-HOST-A" {
		t.Fatalf("expected peer screen persisted locally, got %q (err=%v)", savedScr, err)
	}
	metaAfterScr, err := stB.GetTaskMeta(ctx, "legacy_on_B")
	if err != nil || metaAfterScr == nil || metaAfterScr.OwnerHostID != hostAID {
		t.Fatalf("expected OwnerHostID=%s persisted on legacy_on_B after discovery, got %+v (err=%v)", hostAID, metaAfterScr, err)
	}

	// 1a2. sendSteer on unowned legacy review task discovers Host A, persists OwnerHostID, and executes on Host A!
	if err := stB.SaveTask(ctx, domain.Task{
		ID:          "legacy_steer_B",
		SyncKey:     "local:legacy-steer-1",
		Source:      domain.SourceLocal,
		Title:       "Legacy Steer Task",
		Status:      domain.StatusReview,
		StationID:   domain.StationClaude,
		OwnerHostID: "",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed Host B legacy steer task: %v", err)
	}
	if _, err := svcB.Call(ctx, "sendSteer", json.RawMessage(`{"taskId":"legacy_steer_B","text":"continue on host A","lean":true}`)); err != nil {
		t.Fatalf("sendSteer discovery fallback failed: %v", err)
	}
	if steerHitOnA.Load() != 1 {
		t.Fatalf("expected sendSteer to execute on Host A (1 hit), got %d", steerHitOnA.Load())
	}
	steerMeta, err := stB.GetTaskMeta(ctx, "legacy_steer_B")
	if err != nil || steerMeta == nil || steerMeta.OwnerHostID != hostAID {
		t.Fatalf("expected OwnerHostID=%s persisted on legacy_steer_B, got %+v", hostAID, steerMeta)
	}

	// 1b. previewSourceMedia with OwnerHostID == "" (StatusInbox) falls back to Host A AND caches locally to source_media!
	medRaw, err := svcB.Call(ctx, "previewSourceMedia", json.RawMessage(`{"taskId":"inbox_on_B","mediaId":"med_inbox_1","thumb":false}`))
	if err != nil {
		t.Fatalf("previewSourceMedia peer fallback failed: %v", err)
	}
	if mp := medRaw.(map[string]any); mp["dataUrl"] != pngDataURL {
		t.Fatalf("unexpected previewSourceMedia fallback result: %+v", mp)
	}
	tkAfter, err := stB.GetTask(ctx, "inbox_on_B")
	if err != nil || tkAfter == nil || len(tkAfter.SourceMedia) != 1 || tkAfter.SourceMedia[0].LocalPath == "" {
		t.Fatalf("expected SourceMedia.LocalPath to be persisted after peer fallback, got %+v (err=%v)", tkAfter, err)
	}
	diskBytes, err := os.ReadFile(tkAfter.SourceMedia[0].LocalPath)
	if err != nil || string(diskBytes) != string(pngBytes) {
		t.Fatalf("expected cached media bytes on disk to match, err=%v len=%d", err, len(diskBytes))
	}

	// === 2. downloadAndInstallUpdate selfUpdInFlight guard ===
	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	svcB.updDownloadInstallFn = func(_ context.Context, _ func(updater.ProgressEvent)) (updater.ApplyResult, error) {
		close(startedCh)
		<-releaseCh
		return updater.ApplyResult{}, errors.New("simulated download error")
	}

	dlDone := make(chan error, 1)
	go func() {
		_, callErr := svcB.Call(ctx, "downloadAndInstallUpdate", json.RawMessage(`{}`))
		dlDone <- callErr
	}()

	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("downloadAndInstallUpdate did not start")
	}

	stDuring := svcB.GetSelfUpdateStatus(ctx)
	if stDuring["inFlight"] != true || stDuring["updateState"] != "downloading" {
		t.Fatalf("expected inFlight=true and updateState=downloading during local download, got %+v", stDuring)
	}
	// Concurrent peerTriggerSelfUpdate must see alreadyInProgress=true and NOT corrupt state!
	peerTrigRaw, err := svcB.Call(ctx, "peerTriggerSelfUpdate", json.RawMessage(`{"targetVersion":"9.9.9","force":true}`))
	if err != nil {
		t.Fatalf("peerTriggerSelfUpdate returned error: %v", err)
	}
	if mp := peerTrigRaw.(map[string]any); mp["alreadyInProgress"] != true {
		t.Fatalf("expected alreadyInProgress=true while local downloadAndInstallUpdate is running, got %+v", mp)
	}
	// Concurrent second downloadAndInstallUpdate must be rejected cleanly!
	if _, dupErr := svcB.Call(ctx, "downloadAndInstallUpdate", json.RawMessage(`{}`)); dupErr == nil {
		t.Fatalf("expected concurrent downloadAndInstallUpdate to be rejected")
	}

	close(releaseCh)
	if callErr := <-dlDone; callErr == nil || !strings.Contains(callErr.Error(), "simulated download error") {
		t.Fatalf("expected simulated download error, got %v", callErr)
	}
	stAfter := svcB.GetSelfUpdateStatus(ctx)
	if stAfter["inFlight"] != false || stAfter["updateState"] != "failed" {
		t.Fatalf("expected inFlight=false and updateState=failed after error, got %+v", stAfter)
	}
}

func TestCrossDeviceX3A_RoutingCapabilitiesPayloadStampingAndActions(t *testing.T) {
	ctx := context.Background()

	// === 1. Boot Desktop A (remote executor host) with live E2EE Connect bridge ===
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

	_ = stA.SaveTask(ctx, domain.Task{
		ID:        "task_on_A_1",
		SyncKey:   "local:x3a-task-1",
		Source:    domain.SourceLocal,
		Title:     "Cross-Host Dispatch Task 1",
		Status:    domain.StatusInbox,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	_ = stA.SaveTask(ctx, domain.Task{
		ID:        "task_on_A_2",
		SyncKey:   "local:x3a-task-2",
		Source:    domain.SourceLocal,
		Title:     "Cross-Host Widget Task 2",
		Status:    domain.StatusInbox,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	_ = stA.SaveTask(ctx, domain.Task{
		ID:        "task_on_A_review",
		SyncKey:   "local:x3a-review-1",
		Source:    domain.SourceLocal,
		Title:     "Cross-Review Task",
		Status:    domain.StatusReview,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	_ = stA.SaveAutomation(ctx, domain.AutomationRule{
		ID:          "auto_on_A",
		SyncKey:     "auto:x3a-rule-1",
		Name:        "Nightly Check",
		Enabled:     true,
		Prompt:      "check",
		StationID:   domain.StationClaude,
		RunOnHostID: "placeholder",
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	})

	type hostACall struct {
		Action string
		Body   map[string]any
	}
	var callsMu sync.Mutex
	var hostACalls []hostACall

	mgrA := connect.NewManager(connect.Options{
		Store: stA,
		RPCFn: func(c context.Context, action string, raw json.RawMessage) (any, error) {
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			callsMu.Lock()
			hostACalls = append(hostACalls, hostACall{Action: action, Body: body})
			callsMu.Unlock()
			switch action {
			case "dispatch":
				ids, _ := body["taskIds"].([]any)
				tid := ""
				if len(ids) > 0 {
					tid, _ = ids[0].(string)
				}
				// For task_on_A_1 return explicit running status; for task_on_A_2 omit task to verify queued fallback!
				if tid == "task_on_A_1" {
					return map[string]any{
						"task": map[string]any{
							"id": tid,
							"st": "running",
						},
					}, nil
				}
				return map[string]any{"ok": true}, nil
			case "runAutomationNow":
				return map[string]any{"id": "run_on_A", "status": "ok"}, nil
			case "createReleaseDeployTask":
				return map[string]any{
					"task":     map[string]any{"id": "deploy_task_on_A", "title": "生产发布"},
					"analysis": map[string]any{"scopeLabel": "batch-x3a"},
				}, nil
			case "runCrossReview":
				return map[string]any{
					"findings": []map[string]any{{"severity": "medium", "title": "remote finding"}},
					"engine":   "codex",
				}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)

	// === 2. Boot Desktop B (controller host) ===
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open B: %v", err)
	}
	defer stB.Close()

	portB := reserveFreeLocalPort(t)
	_, _ = stB.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		s.MaxConcurrency = 7
		s.StationOverrides = map[domain.StationID]domain.StationOverride{
			domain.StationClaude: {DefaultModel: "claude-sonnet-4-6"},
		}
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Desktop-B"
		cc.AllowRelay = false
		cc.PreferredPort = portB
		s.Connect = &cc
		return nil
	})

	localRepoDir := filepath.Join(t.TempDir(), "starhelm-repo")
	if err := os.MkdirAll(localRepoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	const repoCanonical = "sha256:canonical_starhelm_x3a"
	if err := stB.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: repoCanonical,
		RepoName:        "StarHelm",
		LocalPath:       localRepoDir,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}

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
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_x3a_app"}
	coordB := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   hostBID,
		selfHostName: "Desktop-B",
		spaceID:      "space_x3a_app",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_x3a_app",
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
					MaxConcurrency: 5,
					ReadyStations: []domain.SyncPeerStation{
						{ID: domain.StationClaude, Name: "Claude Code", Ready: true, DefaultModel: "claude-opus-4-6"},
					},
					RepoEntries: []domain.SyncPeerRepo{
						{CanonicalID: repoCanonical, Name: "StarHelm"},
					},
					ConnectRoutes: []string{mgrA.LocalBridgeURL()},
					LastHeartbeat: time.Now().UTC(),
				},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	group := domain.SyncSpaceGroup{
		SpaceID: "space_x3a_app",
		Epoch:   1,
		Members: []domain.SyncGroupMember{
			{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
			{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		},
	}
	mgrA.SyncSpaceMembers(ctx, group)
	mgrB.SyncSpaceMembers(ctx, group)

	// Seed Desktop B local tasks with DIFFERENT local IDs sharing SyncKeys with Desktop A.
	_ = stB.SaveTask(ctx, domain.Task{
		ID:        "task_on_B_1",
		SyncKey:   "local:x3a-task-1",
		Source:    domain.SourceLocal,
		Title:     "Cross-Host Dispatch Task 1",
		Status:    domain.StatusInbox,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	_ = stB.SaveTask(ctx, domain.Task{
		ID:        "task_on_B_2",
		SyncKey:   "local:x3a-task-2",
		Source:    domain.SourceLocal,
		Title:     "Cross-Host Widget Task 2",
		Status:    domain.StatusInbox,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	_ = stB.SaveTask(ctx, domain.Task{
		ID:        "task_on_B_review",
		SyncKey:   "local:x3a-review-1",
		Source:    domain.SourceLocal,
		Title:     "Cross-Review Task",
		Status:    domain.StatusReview,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	_ = stB.SaveAutomation(ctx, domain.AutomationRule{
		ID:          "auto_on_B",
		SyncKey:     "auto:x3a-rule-1",
		Name:        "Nightly Check",
		Enabled:     true,
		Prompt:      "check",
		StationID:   domain.StationClaude,
		RunOnHostID: "desktop-a", // test case-insensitive hostName resolution too!
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	})

	// === 3. hostCapabilitiesSnapshot reports configured MaxConcurrency + stations ===
	maxConc, stations := svcB.hostCapabilitiesSnapshot()
	if maxConc != 7 {
		t.Fatalf("expected maxConcurrency=7, got %d", maxConc)
	}
	foundClaude := false
	for _, st := range stations {
		if st.ID == domain.StationClaude {
			foundClaude = true
			if st.DefaultModel != "claude-sonnet-4-6" {
				t.Fatalf("expected claude defaultModel=claude-sonnet-4-6, got %+v", st)
			}
		}
	}
	if !foundClaude {
		t.Fatalf("expected claude in hostCapabilitiesSnapshot stations, got %+v", stations)
	}

	// === 4. resolveRemoteDispatchTarget resolves by hostId AND hostName, and returns local for self ===
	hID, hName, _, isRemote, rErr := svcB.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:      []string{"task_on_B_1"},
		TargetHostID: strings.ToUpper(hostAID),
	}, false)
	if rErr != nil || !isRemote || hID != hostAID || hName != "Desktop-A" {
		t.Fatalf("resolve by hostId failed: id=%q name=%q isRemote=%v err=%v", hID, hName, isRemote, rErr)
	}
	hID, hName, _, isRemote, rErr = svcB.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:      []string{"task_on_B_1"},
		TargetHostID: "desktop-a",
	}, false)
	if rErr != nil || !isRemote || hID != hostAID || hName != "Desktop-A" {
		t.Fatalf("resolve by hostName failed: id=%q name=%q isRemote=%v err=%v", hID, hName, isRemote, rErr)
	}
	// Self hostId & self hostName both execute locally!
	_, _, _, isRemote, rErr = svcB.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:      []string{"task_on_B_1"},
		TargetHostID: hostBID,
	}, false)
	if rErr != nil || isRemote {
		t.Fatalf("expected self hostId to execute locally, got isRemote=%v err=%v", isRemote, rErr)
	}
	_, _, _, isRemote, rErr = svcB.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:      []string{"task_on_B_1"},
		TargetHostID: "DESKTOP-B",
	}, false)
	if rErr != nil || isRemote {
		t.Fatalf("expected self hostName to execute locally, got isRemote=%v err=%v", isRemote, rErr)
	}

	// === 5. buildRemoteDispatchPayload carries repoCanonicalId without leaking local repoPath ===
	pMapped := svcB.buildRemoteDispatchPayload(ctx, domain.DispatchRequest{
		TaskIDs:  []string{"task_on_B_1"},
		RepoPath: localRepoDir + string(os.PathSeparator) + ".",
	}, hostAID, []string{"local:x3a-task-1"})
	if pMapped["repoCanonicalId"] != repoCanonical {
		t.Fatalf("expected repoCanonicalId=%q from local_repo_mappings, got %+v", repoCanonical, pMapped)
	}
	if _, leaked := pMapped["repoPath"]; leaked {
		t.Fatalf("local repoPath must NOT be leaked in remote dispatch payload: %+v", pMapped)
	}
	pExplicit := svcB.buildRemoteDispatchPayload(ctx, domain.DispatchRequest{
		TaskIDs:         []string{"task_on_B_1"},
		RepoPath:        `C:\secret\local\only`,
		RepoCanonicalID: "sha256:explicit_id",
	}, hostAID, []string{"local:x3a-task-1"})
	if pExplicit["repoCanonicalId"] != "sha256:explicit_id" {
		t.Fatalf("expected explicit repoCanonicalId, got %+v", pExplicit)
	}
	if _, leaked := pExplicit["repoPath"]; leaked {
		t.Fatalf("local repoPath must NOT be leaked when explicit repoCanonicalId is set: %+v", pExplicit)
	}
	pNonCode := svcB.buildRemoteDispatchPayload(ctx, domain.DispatchRequest{
		TaskIDs:  []string{"task_on_B_1"},
		RepoPath: "__noncode__",
	}, hostAID, []string{"local:x3a-task-1"})
	if pNonCode["repoPath"] != "__noncode__" || pNonCode["repoCanonicalId"] != nil {
		t.Fatalf("expected __noncode__ preserved without repoCanonicalId, got %+v", pNonCode)
	}

	// === 6. dispatch to remote peer (by hostName) immediately stamps local OwnerHostID/OwnerHostName/TargetHostID ===
	dispRaw, err := svcB.Call(ctx, "dispatch", json.RawMessage(`{
		"taskIds":["task_on_B_1"],
		"stationId":"claude",
		"strategy":"single",
		"targetHostId":"Desktop-A",
		"repoPath":`+mustJSONString(t, localRepoDir)+`
	}`))
	if err != nil {
		t.Fatalf("remote dispatch failed: %v", err)
	}
	dispMap := dispRaw.(map[string]any)
	if dispMap["remoteHostId"] != hostAID || dispMap["remoteHostName"] != "Desktop-A" {
		t.Fatalf("unexpected remote dispatch metadata: %+v", dispMap)
	}
	stamped1, err := stB.GetTaskMeta(ctx, "task_on_B_1")
	if err != nil || stamped1 == nil {
		t.Fatalf("GetTaskMeta task_on_B_1: %v", err)
	}
	if stamped1.OwnerHostID != hostAID || stamped1.OwnerHostName != "Desktop-A" || stamped1.TargetHostID != hostAID || stamped1.Status != domain.StatusRunning {
		t.Fatalf("expected immediate local stamp (owner=%s, name=Desktop-A, target=%s, st=running), got %+v", hostAID, hostAID, stamped1)
	}

	// === 7. submitDesktopWidgetPreflight carries repoCanonicalId and immediately stamps local task (queued fallback) ===
	pfSubmitRaw, err := svcB.Call(ctx, "submitDesktopWidgetPreflight", json.RawMessage(`{
		"taskIds":["task_on_B_2"],
		"stationId":"claude",
		"strategy":"single",
		"targetHostId":"Desktop-A",
		"repoCanonicalId":"sha256:widget_repo_1"
	}`))
	if err != nil {
		t.Fatalf("submitDesktopWidgetPreflight remote failed: %v", err)
	}
	if pfMap := pfSubmitRaw.(map[string]any); pfMap["remoteHostId"] != hostAID {
		t.Fatalf("expected remoteHostId=%s, got %+v", hostAID, pfMap)
	}
	stamped2, err := stB.GetTaskMeta(ctx, "task_on_B_2")
	if err != nil || stamped2 == nil {
		t.Fatalf("GetTaskMeta task_on_B_2: %v", err)
	}
	if stamped2.OwnerHostID != hostAID || stamped2.OwnerHostName != "Desktop-A" || stamped2.TargetHostID != hostAID || stamped2.Status != domain.StatusQueued {
		t.Fatalf("expected widget preflight immediate local stamp (queued fallback), got %+v", stamped2)
	}

	// === 8. openWidgetDispatchPreflight includes selfHostId, selfHostName, peers ===
	_ = stB.SaveTask(ctx, domain.Task{
		ID:        "task_on_B_pf",
		SyncKey:   "local:x3a-pf-1",
		Source:    domain.SourceLocal,
		Title:     "Preflight Task",
		Status:    domain.StatusInbox,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	pfOpen := svcB.openWidgetDispatchPreflight(ctx, []string{"task_on_B_pf"}, "claude")
	if pfOpen["selfHostId"] != hostBID || pfOpen["selfHostName"] != "Desktop-B" {
		t.Fatalf("expected selfHostId=%s selfHostName=Desktop-B in preflight, got %+v", hostBID, pfOpen)
	}
	pfPeers, ok := pfOpen["peers"].([]domain.SyncPeerProfile)
	if !ok || len(pfPeers) != 1 || pfPeers[0].HostID != hostAID || pfPeers[0].MaxConcurrency != 5 {
		t.Fatalf("expected peers with Desktop-A capabilities in preflight, got %#v", pfOpen["peers"])
	}

	// === 9. runAutomationNow forwards peer.runAutomationNow when rule.RunOnHostID is remote ===
	autoRes, err := svcB.Call(ctx, "runAutomationNow", json.RawMessage(`{"id":"auto_on_B"}`))
	if err != nil {
		t.Fatalf("runAutomationNow forward failed: %v", err)
	}
	if autoMap, ok := autoRes.(map[string]any); !ok || autoMap["id"] != "run_on_A" {
		t.Fatalf("unexpected runAutomationNow remote result: %+v", autoRes)
	}

	// === 10. createReleaseDeployTask forwards peer.createReleaseDeployTask stripping local repoPath ===
	relRes, err := svcB.Call(ctx, "createReleaseDeployTask", json.RawMessage(`{
		"taskIds":["task_on_B_1"],
		"mode":"deploy",
		"targetHostId":"Desktop-A",
		"repoPath":`+mustJSONString(t, localRepoDir)+`
	}`))
	if err != nil {
		t.Fatalf("createReleaseDeployTask remote failed: %v", err)
	}
	relMap := relRes.(map[string]any)
	if relMap["remoteHostId"] != hostAID || relMap["remoteHostName"] != "Desktop-A" || relMap["task"] == nil || relMap["snapshot"] == nil {
		t.Fatalf("unexpected remote createReleaseDeployTask result: %+v", relMap)
	}
	if snap, ok := relMap["snapshot"].(domain.Snapshot); !ok {
		t.Fatalf("expected domain.Snapshot in createReleaseDeployTask response, got %T", relMap["snapshot"])
	} else {
		foundCreated := false
		for _, tk := range snap.Tasks {
			if tk.ID == "deploy_task_on_A" {
				foundCreated = true
				break
			}
		}
		if !foundCreated {
			t.Fatalf("expected deploy_task_on_A to exist immediately in createReleaseDeployTask snapshot.tasks")
		}
	}

	// === 11. runCrossReview with explicit targetHostId forwards peer.runCrossReview ===
	crRes, err := svcB.Call(ctx, "runCrossReview", json.RawMessage(`{
		"taskId":"task_on_B_review",
		"targetHostId":"Desktop-A",
		"useAi":true
	}`))
	if err != nil {
		t.Fatalf("runCrossReview remote failed: %v", err)
	}
	crMap := crRes.(map[string]any)
	if crMap["remoteHostId"] != hostAID || crMap["engine"] != "codex" {
		t.Fatalf("unexpected remote runCrossReview result: %+v", crMap)
	}

	// Inspect all calls received on Host A!
	callsMu.Lock()
	recorded := append([]hostACall(nil), hostACalls...)
	callsMu.Unlock()

	if len(recorded) != 5 {
		t.Fatalf("expected 5 calls on Host A (dispatch, widget dispatch, runAutomationNow, createReleaseDeployTask, runCrossReview), got %d: %+v", len(recorded), recorded)
	}
	// Call 0: dispatch carried repoCanonicalId and NO local repoPath
	if recorded[0].Action != "dispatch" || recorded[0].Body["repoCanonicalId"] != repoCanonical || recorded[0].Body["repoPath"] != "" && recorded[0].Body["repoPath"] != nil {
		t.Fatalf("call[0] dispatch mismatch: %+v", recorded[0])
	}
	// Call 1: widget preflight dispatch carried repoCanonicalId
	if recorded[1].Action != "dispatch" || recorded[1].Body["repoCanonicalId"] != "sha256:widget_repo_1" {
		t.Fatalf("call[1] widget dispatch mismatch: %+v", recorded[1])
	}
	// Call 2: runAutomationNow resolved automation ID via syncKey
	if recorded[2].Action != "runAutomationNow" || recorded[2].Body["id"] != "auto_on_A" {
		t.Fatalf("call[2] runAutomationNow mismatch: %+v", recorded[2])
	}
	// Call 3: createReleaseDeployTask stripped local repoPath, passed repoCanonicalId, and rewrote taskIds
	if recorded[3].Action != "createReleaseDeployTask" || recorded[3].Body["repoCanonicalId"] != repoCanonical {
		t.Fatalf("call[3] createReleaseDeployTask mismatch: %+v", recorded[3])
	}
	if _, hasPath := recorded[3].Body["repoPath"]; hasPath {
		t.Fatalf("call[3] createReleaseDeployTask leaked local repoPath: %+v", recorded[3].Body)
	}
	if ids, _ := recorded[3].Body["taskIds"].([]any); len(ids) != 1 || ids[0] != "task_on_A_1" {
		t.Fatalf("call[3] createReleaseDeployTask did not translate taskIds: %+v", recorded[3].Body)
	}
	// Call 4: runCrossReview resolved taskId via syncKey
	if recorded[4].Action != "runCrossReview" || recorded[4].Body["taskId"] != "task_on_A_review" {
		t.Fatalf("call[4] runCrossReview mismatch: %+v", recorded[4])
	}

	// === 12. runAutomationNow returns helpful error when peer has ConnectEnabled=false ===
	connOff := false
	coordB.mu.Lock()
	coordB.status.Peers[0].ConnectEnabled = &connOff
	coordB.mu.Unlock()
	_, connOffErr := svcB.Call(ctx, "runAutomationNow", json.RawMessage(`{"id":"auto_on_B"}`))
	if connOffErr == nil || !strings.Contains(connOffErr.Error(), "Desktop-A") || !strings.Contains(connOffErr.Error(), "移动直连") {
		t.Fatalf("expected helpful connect_disabled error for runAutomationNow, got %v", connOffErr)
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func TestServiceWidgetCrossHostAndRemoteReleaseFixes(t *testing.T) {
	ctx := context.Background()

	// Boot Desktop A (remote peer) with live Connect bridge.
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
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			switch action {
			case "createReleaseDeployTask":
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				mode, _ := p["mode"].(string)
				if mode == "verify" {
					// Return a task whose syncKey already exists locally on Desktop B under a different ID!
					return map[string]any{
						"task": map[string]any{
							"id":            "verify_on_A",
							"syncKey":       "local:shared-release-verify-1",
							"title":         "发版前核对",
							"st":            "inbox",
							"repoPath":      `C:\HostA\private\repo`,
							"workspacePath": `C:\HostA\private\wt`,
						},
					}, nil
				}
				return map[string]any{
					"task": map[string]any{
						"id":            "deploy_new_on_A",
						"syncKey":       "local:deploy-new-on-A",
						"title":         "生产发布：新任务",
						"st":            "inbox",
						"repoPath":      `C:\HostA\private\repo`,
						"workspacePath": `C:\HostA\private\wt`,
					},
					"analysis": map[string]any{"scopeLabel": "batch-new"},
				}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)

	// Boot Desktop B (local controller) with real Store, Scheduler, Connect Manager, and SyncCoordinator.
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

	localRepoDir := filepath.Join(t.TempDir(), "starhelm-widget-repo")
	if err := os.MkdirAll(localRepoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	const repoCanonical = "sha256:widget_canonical_repo_1"
	if err := stB.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: repoCanonical,
		RepoName:        "StarHelm",
		LocalPath:       localRepoDir,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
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
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_widget_fix"}
	coordB := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   hostBID,
		selfHostName: "Desktop-B",
		spaceID:      "space_widget_fix",
		status: &domain.SyncStatus{
			Enabled:     true,
			SpaceID:     "space_widget_fix",
			HostID:      hostBID,
			HostName:    "Desktop-B",
			GroupEpoch:  1,
			MailboxKind: domain.SyncMailboxRelay,
			Members:     members,
			Peers: []domain.SyncPeerProfile{
				{
					HostID:         hostAID,
					HostName:       "Desktop-A",
					Role:           domain.SyncRoleDesktopAdmin,
					Online:         true,
					ConnectEnabled: &connOn,
					ActiveRuns:     1,
					MaxConcurrency: 4,
					ConnectRoutes:  []string{mgrA.LocalBridgeURL()},
					LastHeartbeat:  time.Now().UTC(),
				},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	schedB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_widget_fix", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)

	schedAt := time.Now().UTC().Add(30 * time.Minute).Truncate(time.Second)
	if err := stB.SaveTask(ctx, domain.Task{
		ID:                  "task_widget_remote_owned",
		SyncKey:             "local:widget-remote-1",
		Source:              domain.SourceLocal,
		Title:               "Remote Owned Widget Task",
		Status:              domain.StatusInbox,
		OwnerHostID:         hostAID,
		OwnerHostName:       "Desktop-A",
		TargetHostID:        hostAID,
		RepoPath:            localRepoDir,
		IsCodeTask:          true,
		ScheduledDispatchAt: &schedAt,
		ScheduledDispatch: &domain.DispatchRequest{
			TaskIDs:         []string{"task_widget_remote_owned"},
			StationID:       domain.StationClaude,
			TargetHostID:    hostAID,
			RepoCanonicalID: "sha256:explicit_sched_repo",
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveTask widget remote: %v", err)
	}
	if err := stB.SaveTask(ctx, domain.Task{
		ID:         "task_widget_mapped_repo",
		SyncKey:    "local:widget-mapped-2",
		Source:     domain.SourceLocal,
		Title:      "Mapped Repo Preflight Task",
		Status:     domain.StatusInbox,
		RepoPath:   localRepoDir,
		IsCodeTask: true,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveTask widget mapped: %v", err)
	}
	if err := stB.SaveTask(ctx, domain.Task{
		ID:        "verify_local_B",
		SyncKey:   "local:shared-release-verify-1",
		Source:    domain.SourceLocal,
		Title:     "Existing Local Verify Mirror",
		Status:    domain.StatusInbox,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveTask verify mirror: %v", err)
	}

	// === Defect #2: getDesktopWidgetState returns ownerHostId/ownerHostName/targetHostId/scheduledDispatch + syncStatus/selfHostId/selfHostName/peers + invalidates unchanged on peer status change ===
	wsRaw1, err := svcB.Call(ctx, "getDesktopWidgetState", json.RawMessage(`{"sinceVersion":0,"sinceHolidaysVersion":0}`))
	if err != nil {
		t.Fatalf("getDesktopWidgetState initial: %v", err)
	}
	ws1Bytes, _ := json.Marshal(wsRaw1)
	var ws1 struct {
		Unchanged       bool                     `json:"unchanged"`
		StateVersion    uint64                   `json:"stateVersion"`
		HolidaysVersion uint64                   `json:"holidaysVersion"`
		PeerSig         string                   `json:"peerSig"`
		SelfHostID      string                   `json:"selfHostId"`
		SelfHostName    string                   `json:"selfHostName"`
		SyncStatus      *domain.SyncStatus       `json:"syncStatus"`
		Peers           []domain.SyncPeerProfile `json:"peers"`
		Tasks           []struct {
			ID                string                  `json:"id"`
			OwnerHostID       string                  `json:"ownerHostId"`
			OwnerHostName     string                  `json:"ownerHostName"`
			TargetHostID      string                  `json:"targetHostId"`
			ScheduledDispatch *domain.DispatchRequest `json:"scheduledDispatch"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(ws1Bytes, &ws1); err != nil {
		t.Fatalf("unmarshal ws1: %v", err)
	}
	if ws1.Unchanged || ws1.SelfHostID != hostBID || ws1.SelfHostName != "Desktop-B" || ws1.SyncStatus == nil || !ws1.SyncStatus.Enabled || len(ws1.Peers) != 1 || ws1.Peers[0].HostID != hostAID {
		t.Fatalf("Defect #2: missing sync/peer fields in getDesktopWidgetState: %+v", ws1)
	}
	if ws1.PeerSig == "" {
		t.Fatalf("Defect #2: expected non-empty peerSig in getDesktopWidgetState")
	}
	foundRemoteTask := false
	for _, tk := range ws1.Tasks {
		if tk.ID == "task_widget_remote_owned" {
			foundRemoteTask = true
			if tk.OwnerHostID != hostAID || tk.OwnerHostName != "Desktop-A" || tk.TargetHostID != hostAID || tk.ScheduledDispatch == nil || tk.ScheduledDispatch.TargetHostID != hostAID {
				t.Fatalf("Defect #2: task missing cross-host fields: %+v", tk)
			}
		}
	}
	if !foundRemoteTask {
		t.Fatalf("Defect #2: task_widget_remote_owned not returned in getDesktopWidgetState")
	}

	// Polling again with matching stateVersion + holidaysVersion + sincePeerSig returns unchanged=true.
	unchangedReq, _ := json.Marshal(map[string]any{
		"sinceVersion":         ws1.StateVersion,
		"sinceHolidaysVersion": ws1.HolidaysVersion,
		"sincePeerSig":         ws1.PeerSig,
	})
	wsRaw2, err := svcB.Call(ctx, "getDesktopWidgetState", unchangedReq)
	if err != nil {
		t.Fatalf("getDesktopWidgetState unchanged check: %v", err)
	}
	if m2 := wsRaw2.(map[string]any); m2["unchanged"] != true {
		t.Fatalf("Defect #2: expected unchanged=true when state & peerSig match, got %+v", m2)
	}

	// Flip peer online -> false WITHOUT mutating DB/stateVersion; unchanged MUST be invalidated!
	coordB.mu.Lock()
	coordB.status.Peers[0].Online = false
	coordB.status.Peers[0].ActiveRuns = 0
	coordB.mu.Unlock()

	wsRaw3, err := svcB.Call(ctx, "getDesktopWidgetState", unchangedReq)
	if err != nil {
		t.Fatalf("getDesktopWidgetState after peer offline: %v", err)
	}
	m3 := wsRaw3.(map[string]any)
	if m3["unchanged"] == true {
		t.Fatalf("Defect #2: expected unchanged invalidated when peer went offline, got %+v", m3)
	}
	if m3["peerSig"] == ws1.PeerSig {
		t.Fatalf("Defect #2: expected peerSig to change when peer went offline: %q", m3["peerSig"])
	}
	if peers3, ok := m3["peers"].([]domain.SyncPeerProfile); !ok || len(peers3) != 1 || peers3[0].Online {
		t.Fatalf("Defect #2: expected refreshed offline peer in response, got %#v", m3["peers"])
	}

	// Restore peer online for remaining tests.
	coordB.mu.Lock()
	coordB.status.Peers[0].Online = true
	coordB.mu.Unlock()

	// === Defect #3A: openWidgetDispatchPreflight includes ownerHostId, ownerHostName, targetHostId, scheduledDispatch, repoCanonicalId ===
	pfOpen := svcB.openWidgetDispatchPreflight(ctx, []string{"task_widget_remote_owned", "task_widget_mapped_repo"}, "claude")
	pfTasks, ok := pfOpen["tasks"].([]map[string]any)
	if !ok || len(pfTasks) != 2 {
		t.Fatalf("Defect #3A: expected 2 validTasks in openWidgetDispatchPreflight, got %#v", pfOpen["tasks"])
	}
	if pfTasks[0]["ownerHostId"] != hostAID || pfTasks[0]["ownerHostName"] != "Desktop-A" || pfTasks[0]["targetHostId"] != hostAID || pfTasks[0]["repoCanonicalId"] != "sha256:explicit_sched_repo" || pfTasks[0]["scheduledDispatch"] == nil {
		t.Fatalf("Defect #3A: first task missing preflight cross-host fields: %+v", pfTasks[0])
	}
	if pfTasks[1]["repoCanonicalId"] != repoCanonical {
		t.Fatalf("Defect #3A: second task expected repoCanonicalId=%q resolved from local_repo_mappings, got %+v", repoCanonical, pfTasks[1])
	}

	// === Defect #3B: submitDesktopWidgetPreflight with scheduleRunAt != "" + remote targetHostId + station NOT ready locally succeeds ===
	futureISO := time.Now().UTC().Add(20 * time.Minute).Format(time.RFC3339)
	schedPreflightReq, _ := json.Marshal(map[string]any{
		"taskIds":         []string{"task_widget_mapped_repo"},
		"stationId":       "remote_only_unready_station",
		"strategy":        "single",
		"targetHostId":    "Desktop-A", // test hostName -> hostID normalization too!
		"repoPath":        localRepoDir,
		"isCodeTask":      true,
		"scheduleRunAt":   futureISO,
	})
	schedPfRes, err := svcB.Call(ctx, "submitDesktopWidgetPreflight", schedPreflightReq)
	if err != nil {
		t.Fatalf("Defect #3B: remote scheduled widget preflight with non-local station failed: %v", err)
	}
	schedPfMap := schedPfRes.(map[string]any)
	if schedPfMap["scheduled"] != true || schedPfMap["remoteHostId"] != hostAID {
		t.Fatalf("Defect #3B: unexpected remote scheduled preflight response: %+v", schedPfMap)
	}
	schedTk, err := stB.GetTask(ctx, "task_widget_mapped_repo")
	if err != nil || schedTk == nil {
		t.Fatalf("GetTask after remote schedule: %v", err)
	}
	if schedTk.TargetHostID != hostAID || schedTk.ScheduledDispatch == nil || schedTk.ScheduledDispatch.TargetHostID != hostAID || schedTk.ScheduledDispatch.StationID != "remote_only_unready_station" || schedTk.ScheduledDispatch.RepoCanonicalID != repoCanonical {
		t.Fatalf("Defect #3B: persisted scheduled task mismatch: target=%q sched=%+v", schedTk.TargetHostID, schedTk.ScheduledDispatch)
	}

	// Local scheduled preflight with non-existent/unready station MUST still be rejected!
	localUnreadyReq, _ := json.Marshal(map[string]any{
		"taskIds":       []string{"task_widget_mapped_repo"},
		"stationId":     "remote_only_unready_station",
		"strategy":      "single",
		"targetHostId":  hostBID,
		"scheduleRunAt": futureISO,
	})
	if _, localErr := svcB.Call(ctx, "submitDesktopWidgetPreflight", localUnreadyReq); localErr == nil {
		t.Fatalf("Defect #3B: expected local scheduled preflight with unready station to fail")
	}

	// === Defect #4: remote createReleaseDeployTask ensures created.id exists in returned snapshot.tasks ===
	relNewRes, err := svcB.Call(ctx, "createReleaseDeployTask", json.RawMessage(`{
		"taskIds":["task_widget_mapped_repo"],
		"mode":"deploy",
		"targetHostId":"Desktop-A"
	}`))
	if err != nil {
		t.Fatalf("Defect #4: remote createReleaseDeployTask (new) failed: %v", err)
	}
	relNewMap := relNewRes.(map[string]any)
	createdTask, ok := relNewMap["task"].(*domain.Task)
	if !ok || createdTask == nil || createdTask.ID != "deploy_new_on_A" {
		t.Fatalf("Defect #4: expected *domain.Task id=deploy_new_on_A, got %#v", relNewMap["task"])
	}
	if createdTask.OwnerHostID != hostAID || createdTask.TargetHostID != hostAID || createdTask.RepoPath != "" || createdTask.WorkspacePath != "" {
		t.Fatalf("Defect #4: unexpected owner/path fields on upserted remote release task: %+v", createdTask)
	}
	relSnap, ok := relNewMap["snapshot"].(domain.Snapshot)
	if !ok {
		t.Fatalf("Defect #4: expected domain.Snapshot, got %T", relNewMap["snapshot"])
	}
	inSnap := false
	for _, tk := range relSnap.Tasks {
		if tk.ID == createdTask.ID {
			inSnap = true
			if tk.OwnerHostID != hostAID || tk.TargetHostID != hostAID {
				t.Fatalf("Defect #4: snapshot task missing remote host metadata: %+v", tk)
			}
			break
		}
	}
	if !inSnap {
		t.Fatalf("Defect #4: created task %q missing from returned snapshot.tasks", createdTask.ID)
	}

	// SyncKey match case: when local mirror already exists under verify_local_B, returned task.id matches verify_local_B in snapshot!
	relMirrorRes, err := svcB.Call(ctx, "createReleaseDeployTask", json.RawMessage(`{
		"taskIds":["task_widget_mapped_repo"],
		"mode":"verify",
		"targetHostId":"Desktop-A"
	}`))
	if err != nil {
		t.Fatalf("Defect #4: remote createReleaseDeployTask (syncKey match) failed: %v", err)
	}
	relMirrorMap := relMirrorRes.(map[string]any)
	mirrorTask, ok := relMirrorMap["task"].(*domain.Task)
	if !ok || mirrorTask == nil || mirrorTask.ID != "verify_local_B" {
		t.Fatalf("Defect #4: expected syncKey-resolved local id=verify_local_B, got %#v", relMirrorMap["task"])
	}
	mirrorSnap := relMirrorMap["snapshot"].(domain.Snapshot)
	mirrorInSnap := false
	for _, tk := range mirrorSnap.Tasks {
		if tk.ID == "verify_local_B" {
			mirrorInSnap = true
			break
		}
	}
	if !mirrorInSnap {
		t.Fatalf("Defect #4: verify_local_B missing from returned snapshot.tasks")
	}
}

func TestTrackF3_ShelvedDiscoveryRemoteMergeMirrorAndOfflineReviewAccept(t *testing.T) {
	ctx := context.Background()

	// Boot Desktop A (remote execution host).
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
	var mgrA *connect.Manager
	mgrA = connect.NewManager(connect.Options{
		Store:  stA,
		SnapFn: schedA.Snapshot,
		ScreenFn: func(_ context.Context, taskID string) (string, uint64) {
			if taskID == "shelved_on_A" {
				return "shelved terminal output from Desktop-A", 7
			}
			return "", 0
		},
		RPCFn: func(_ context.Context, action string, raw json.RawMessage) (any, error) {
			switch action {
			case "dispatch":
				var req domain.DispatchRequest
				_ = json.Unmarshal(raw, &req)
				if req.Strategy == "merge" && len(req.TaskIDs) == 2 {
					return map[string]any{
						"task": &domain.Task{
							ID:            "batch_on_A",
							SyncKey:       "batch:merge_f3_1",
							Source:        domain.SourceLocal,
							Title:         "合并批次（2项）",
							Status:        domain.StatusRunning,
							StationID:     req.StationID,
							RepoPath:      `D:\remote-pc-a\repo`,
							WorkspacePath: `D:\remote-pc-a\wt\batch`,
							SessionID:     "sess_remote_a",
							ActiveRunID:   "run_remote_a",
							Subtasks: []domain.BatchSubtask{
								{TaskID: "merge_sub_1_A", Title: "Merge Sub 1"},
								{TaskID: "merge_sub_2_A", Title: "Merge Sub 2"},
							},
						},
					}, nil
				}
				return map[string]any{
					"task": map[string]any{
						"id":        req.TaskIDs[0],
						"status":    string(domain.StatusRunning),
						"phase":     "执行中",
						"stationId": string(req.StationID),
					},
				}, nil
			case "getTaskScreen":
				var p struct {
					TaskID string `json:"taskId"`
				}
				_ = json.Unmarshal(raw, &p)
				if p.TaskID == "shelved_on_A" {
					return map[string]any{"taskId": p.TaskID, "screen": "shelved terminal output from Desktop-A", "seq": 7, "live": false}, nil
				}
				return map[string]any{"taskId": p.TaskID, "screen": "", "seq": 0, "live": false}, nil
			case "attachBytes":
				return map[string]any{"attachment": domain.Attachment{ID: "att_remote_1", Name: "spec.txt"}}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)

	now := time.Now().UTC()
	for _, tk := range []domain.Task{
		{ID: "shelved_on_A", SyncKey: "local:f3-shelved", Source: domain.SourceLocal, Title: "Shelved Task", Status: domain.StatusShelved, CreatedAt: now, UpdatedAt: now},
		{ID: "merge_sub_1_A", SyncKey: "local:f3-merge-1", Source: domain.SourceLocal, Title: "Merge Sub 1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
		{ID: "merge_sub_2_A", SyncKey: "local:f3-merge-2", Source: domain.SourceLocal, Title: "Merge Sub 2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
		{ID: "split_1_A", SyncKey: "local:f3-split-1", Source: domain.SourceLocal, Title: "Split 1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
		{ID: "split_2_A", SyncKey: "local:f3-split-2", Source: domain.SourceLocal, Title: "Split 2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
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
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_f3"}
	coordB := &stubAppSyncCoord{
		enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_f3",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_f3", HostID: hostBID, HostName: "Desktop-B", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: now},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_f3", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)

	for _, tk := range []domain.Task{
		{ID: "shelved_on_B", SyncKey: "local:f3-shelved", Source: domain.SourceLocal, Title: "Shelved Task", Status: domain.StatusShelved, CreatedAt: now, UpdatedAt: now},
		{ID: "merge_sub_1_B", SyncKey: "local:f3-merge-1", Source: domain.SourceLocal, Title: "Merge Sub 1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
		{ID: "merge_sub_2_B", SyncKey: "local:f3-merge-2", Source: domain.SourceLocal, Title: "Merge Sub 2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
		{ID: "split_1_B", SyncKey: "local:f3-split-1", Source: domain.SourceLocal, Title: "Split 1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
		{ID: "split_2_B", SyncKey: "local:f3-split-2", Source: domain.SourceLocal, Title: "Split 2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
		{ID: "review_offline_B", SyncKey: "local:f3-review-off", Source: domain.SourceLocal, Title: "Finished On A", Status: domain.StatusReview, OwnerHostID: hostAID, OwnerHostName: "Desktop-A", CreatedAt: now, UpdatedAt: now},
	} {
		if err := stB.SaveTask(ctx, tk); err != nil {
			t.Fatalf("seed Host B task %s: %v", tk.ID, err)
		}
	}

	// 1. Live Bug C: resolveOrDiscoverRemoteTaskOwner discovers shelved task owned by Host A even with empty OwnerHostID & StationID!
	discovered, ok := svcB.resolveOrDiscoverRemoteTaskOwner(ctx, "shelved_on_B")
	if !ok || discovered == nil || discovered.OwnerHostID != hostAID {
		t.Fatalf("expected resolveOrDiscoverRemoteTaskOwner to discover shelved task on Desktop-A, got ok=%v owner=%+v", ok, discovered)
	}
	if cachedScr, _ := stB.GetTaskScreen(ctx, "shelved_on_B"); cachedScr != "shelved terminal output from Desktop-A" {
		t.Fatalf("expected discovered shelved task screen cached locally, got %q", cachedScr)
	}

	// 2. Auditor 1 P0-3: Remote merge dispatch mirrors batch locally, strips PC A paths/session, remaps subtasks, and archives PC B subtasks!
	mergePayload, _ := json.Marshal(domain.DispatchRequest{
		TaskIDs:      []string{"merge_sub_1_B", "merge_sub_2_B"},
		StationID:    domain.StationClaude,
		Strategy:     "merge",
		TargetHostID: hostAID,
	})
	mergeRes, err := svcB.Call(ctx, "dispatch", mergePayload)
	if err != nil {
		t.Fatalf("remote merge dispatch failed: %v", err)
	}
	mergeMap := mergeRes.(map[string]any)
	mirroredBatch, ok := mergeMap["task"].(*domain.Task)
	if !ok || mirroredBatch == nil || mirroredBatch.ID != "batch_on_A" {
		t.Fatalf("expected mirrored *domain.Task id=batch_on_A, got %#v", mergeMap["task"])
	}
	if mirroredBatch.RepoPath != "" || mirroredBatch.WorkspacePath != "" || mirroredBatch.SessionID != "" || mirroredBatch.ActiveRunID != "" {
		t.Fatalf("expected remote machine-specific paths/sessions stripped, got %+v", mirroredBatch)
	}
	if mirroredBatch.OwnerHostID != hostAID || mirroredBatch.TargetHostID != hostAID {
		t.Fatalf("expected batch owned/targeted to Desktop-A, got owner=%q target=%q", mirroredBatch.OwnerHostID, mirroredBatch.TargetHostID)
	}
	if len(mirroredBatch.Subtasks) != 2 || mirroredBatch.Subtasks[0].TaskID != "merge_sub_1_B" || mirroredBatch.Subtasks[1].TaskID != "merge_sub_2_B" {
		t.Fatalf("expected subtasks remapped to local IDs, got %+v", mirroredBatch.Subtasks)
	}
	for _, subID := range []string{"merge_sub_1_B", "merge_sub_2_B"} {
		subTk, _ := stB.GetTaskMeta(ctx, subID)
		if subTk == nil || subTk.Status != domain.StatusArchived || subTk.ParentBatchID != "batch_on_A" {
			t.Fatalf("expected local subtask %s archived under batch_on_A, got %+v", subID, subTk)
		}
	}

	// 3. Auditor 1 P2-1: Remote split dispatch stamps taskIDs[0] as running and taskIDs[1] as queued!
	splitPayload, _ := json.Marshal(domain.DispatchRequest{
		TaskIDs:      []string{"split_1_B", "split_2_B"},
		StationID:    domain.StationClaude,
		Strategy:     "split",
		TargetHostID: hostAID,
	})
	if _, err := svcB.Call(ctx, "dispatch", splitPayload); err != nil {
		t.Fatalf("remote split dispatch failed: %v", err)
	}
	sp1, _ := stB.GetTaskMeta(ctx, "split_1_B")
	sp2, _ := stB.GetTaskMeta(ctx, "split_2_B")
	if sp1 == nil || sp1.Status != domain.StatusRunning || sp2 == nil || sp2.Status != domain.StatusQueued {
		t.Fatalf("expected split_1_B=running and split_2_B=queued, got sp1=%+v sp2=%+v", sp1, sp2)
	}

	// 4. Auditor 1 P0-1: attachBytes deduplicates identical attachment on second call!
	attReq := json.RawMessage(`{"taskId":"split_1_B","name":"dup.txt","mimeType":"text/plain","dataBase64":"aGVsbG8td29ybGQ=","deliverNow":false}`)
	// Force local by using incoming peer RPC context.
	att1Res, err := svcB.Call(connect.WithIncomingPeerRPC(ctx), "attachBytes", attReq)
	if err != nil {
		t.Fatalf("attachBytes #1 failed: %v", err)
	}
	att2Res, err := svcB.Call(connect.WithIncomingPeerRPC(ctx), "attachBytes", attReq)
	if err != nil {
		t.Fatalf("attachBytes #2 failed: %v", err)
	}
	a1 := att1Res.(map[string]any)["attachment"].(domain.Attachment)
	a2 := att2Res.(map[string]any)["attachment"].(domain.Attachment)
	if a1.ID != a2.ID {
		t.Fatalf("expected attachBytes deduplication to return same attachment ID, got %q vs %q", a1.ID, a2.ID)
	}
	if atts, _ := stB.ListAttachments(ctx, "split_1_B"); len(atts) != 1 {
		t.Fatalf("expected 1 attachment row after duplicate attachBytes, got %d", len(atts))
	}

	// 5. Auditor 1 P1-1: Offline reviewAccept falls back to local ReviewAcceptWithSubtaskStatuses & clears OwnerHostID!
	coordB.mu.Lock()
	coordB.status.Peers[0].Online = false
	coordB.mu.Unlock()

	if _, err := svcB.Call(ctx, "reviewAccept", json.RawMessage(`{"taskId":"review_offline_B","writeback":false,"note":"offline accept ok"}`)); err != nil {
		t.Fatalf("offline reviewAccept fallback failed: %v", err)
	}
	accTk, _ := stB.GetTaskMeta(ctx, "review_offline_B")
	if accTk == nil || accTk.Status != domain.StatusDone || accTk.OwnerHostID != "" {
		t.Fatalf("expected offline reviewAccept to mark task done & clear OwnerHostID, got %+v", accTk)
	}
}

func TestWave6_LocalDoneNoProbeNegativeCacheSingleProbeAndAttachmentDedupe(t *testing.T) {
	ctx := context.Background()

	// Boot Desktop A (online peer returning empty screen for probe requests).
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
	var peerScreenProbes atomic.Int32
	var peerAttachPushes atomic.Int32
	mgrA := connect.NewManager(connect.Options{
		Store: stA,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			if action == "getTaskScreen" {
				peerScreenProbes.Add(1)
				return map[string]any{"taskId": "x", "screen": "", "dockScreen": "", "seq": 0, "live": false}, nil
			}
			if action == "attachBytes" {
				peerAttachPushes.Add(1)
				select {
				case <-time.After(250 * time.Millisecond):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	defer mgrA.Close()
	mgrA.OnSettingsChanged(ctx)

	// Boot Desktop B (local host).
	dataDirB := t.TempDir()
	stB, err := store.Open(dataDirB)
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
	now := time.Now().UTC().Truncate(time.Second)
	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
	}
	coordA := &stubAppSyncCoord{enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: "space_w6"}
	coordB := &stubAppSyncCoord{
		enabled: true, selfHostID: hostBID, selfHostName: "Desktop-B", spaceID: "space_w6",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_w6", HostID: hostBID, HostName: "Desktop-B", GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay,
			Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: now},
			},
		},
	}
	mgrA.SetSyncCoordinator(coordA)
	mgrB.SetSyncCoordinator(coordB)
	grp := domain.SyncSpaceGroup{SpaceID: "space_w6", Epoch: 1, Members: members}
	mgrA.SyncSpaceMembers(ctx, grp)
	mgrB.SyncSpaceMembers(ctx, grp)

	// Seed tasks on Desktop B:
	// 1. done_from_inbox: closed straight from inbox (zero execution history).
	// 2. cancelled_from_inbox: cancelled straight from inbox (zero execution history).
	// 3. done_executed: done task WITH execution indicator (StationID set), no local screen.
	// 4. att_task: task for attachment dedupe & materialization error tests.
	for _, tk := range []domain.Task{
		{ID: "done_from_inbox", SyncKey: "local:w6-done-inbox", Source: domain.SourceLocal, Title: "Done From Inbox", Status: domain.StatusDone, CreatedAt: now, UpdatedAt: now},
		{ID: "cancelled_from_inbox", SyncKey: "local:w6-cancel-inbox", Source: domain.SourceLocal, Title: "Cancelled From Inbox", Status: domain.StatusCancelled, CreatedAt: now, UpdatedAt: now},
		{ID: "done_executed", SyncKey: "local:w6-done-exec", Source: domain.SourceLocal, Title: "Done Executed", Status: domain.StatusDone, StationID: domain.StationClaude, CreatedAt: now, UpdatedAt: now},
		{ID: "att_task", SyncKey: "local:w6-att", Source: domain.SourceLocal, Title: "Attachment Task", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now},
	} {
		if err := stB.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	// P1-1a: Closed-from-inbox done & cancelled tasks must make ZERO peer probes!
	if _, err := svcB.Call(ctx, "getTaskScreen", json.RawMessage(`{"taskId":"done_from_inbox"}`)); err != nil {
		t.Fatalf("getTaskScreen done_from_inbox: %v", err)
	}
	if _, err := svcB.Call(ctx, "getTaskScreen", json.RawMessage(`{"taskId":"cancelled_from_inbox"}`)); err != nil {
		t.Fatalf("getTaskScreen cancelled_from_inbox: %v", err)
	}
	if got := peerScreenProbes.Load(); got != 0 {
		t.Fatalf("expected 0 peer probes for closed-from-inbox tasks, got %d", got)
	}

	// P1-1b: Executed done task with empty local screen probes online peers AT MOST ONCE
	// (never a second time via fetchScreenFromOnlinePeers!), and negative cache prevents repeat probes!
	if _, err := svcB.Call(ctx, "getTaskScreen", json.RawMessage(`{"taskId":"done_executed"}`)); err != nil {
		t.Fatalf("getTaskScreen done_executed #1: %v", err)
	}
	if got := peerScreenProbes.Load(); got != 1 {
		t.Fatalf("expected exactly 1 peer probe on first getTaskScreen (no double probe), got %d", got)
	}
	// Second call with identical UpdatedAt must hit negative cache -> 0 additional probes!
	if _, err := svcB.Call(ctx, "getTaskScreen", json.RawMessage(`{"taskId":"done_executed"}`)); err != nil {
		t.Fatalf("getTaskScreen done_executed #2: %v", err)
	}
	if got := peerScreenProbes.Load(); got != 1 {
		t.Fatalf("expected negative cache to suppress repeat peer probe, got total %d probes", got)
	}
	// Bumping UpdatedAt invalidates the miss key -> probes once again.
	if _, err := stB.UpdateTaskQuiet(ctx, "done_executed", func(cur *domain.Task) (bool, error) {
		cur.UpdatedAt = now.Add(2 * time.Second)
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTaskQuiet bump UpdatedAt: %v", err)
	}
	if _, err := svcB.Call(ctx, "getTaskScreen", json.RawMessage(`{"taskId":"done_executed"}`)); err != nil {
		t.Fatalf("getTaskScreen done_executed #3: %v", err)
	}
	if got := peerScreenProbes.Load(); got != 2 {
		t.Fatalf("expected 1 new probe after UpdatedAt changed (total 2), got %d", got)
	}

	// P2-1a: dedupeOrMaterializeLocalAttachment must NOT collapse two distinct files
	// with the same Name and same SizeBytes when their non-empty BlobSHA256 differs!
	dataA := []byte("aaaaa")
	dataB := []byte("bbbbb")
	sumA := sha256.Sum256(dataA)
	sumB := sha256.Sum256(dataB)
	shaA := hex.EncodeToString(sumA[:])
	shaB := hex.EncodeToString(sumB[:])

	attA, err := schedB.AttachBytes(ctx, "att_task", domain.AttachmentInput{
		Name:       "same.txt",
		MimeType:   "text/plain",
		DataBase64: base64.StdEncoding.EncodeToString(dataA),
	}, false)
	if err != nil {
		t.Fatalf("AttachBytes A: %v", err)
	}
	if attA.BlobSHA256 == "" {
		// Ensure DB row carries BlobSHA256 explicitly if store did not auto-fill.
		attA.BlobSHA256 = shaA
		if err := stB.SaveAttachment(ctx, attA); err != nil {
			t.Fatalf("SaveAttachment A sha: %v", err)
		}
	}
	// Different content, same name & size, different non-empty BlobSHA256 -> must NOT dedupe!
	_, skipped, dErr := svcB.dedupeOrMaterializeLocalAttachment(
		ctx,
		"att_task",
		"same.txt",
		"text/plain",
		base64.StdEncoding.EncodeToString(dataB),
		shaB,
		false,
	)
	if dErr != nil {
		t.Fatalf("unexpected error for distinct BlobSHA256: %v", dErr)
	}
	if skipped {
		t.Fatal("expected distinct BlobSHA256 files with same name+size NOT to be collapsed")
	}

	// P2-1b: When an existing synced attachment record has a missing local file and
	// MaterializeAttachmentBytes fails, dedupeOrMaterializeLocalAttachment must return (zero, false, err)!
	missingTask := domain.Task{
		ID: "att_mat_fail", SyncKey: "local:w6-mat-fail", Source: domain.SourceLocal,
		Title: "Materialize Fail Task", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	}
	if err := stB.SaveTask(ctx, missingTask); err != nil {
		t.Fatalf("SaveTask att_mat_fail: %v", err)
	}
	if err := stB.SaveAttachment(ctx, domain.Attachment{
		ID:         "att_missing_1",
		TaskID:     "att_mat_fail",
		Name:       "missing.txt",
		MimeType:   "text/plain",
		SizeBytes:  int64(len(dataA)),
		BlobSHA256: shaA,
		StoredPath: filepath.Join(dataDirB, "does-not-exist", "missing.txt"),
	}); err != nil {
		t.Fatalf("SaveAttachment missing: %v", err)
	}
	// Block MaterializeAttachmentBytes by placing a regular file where AttachDir("att_mat_fail") wants a directory.
	blockingDir := filepath.Join(dataDirB, "tasks", "att_mat_fail")
	if err := os.MkdirAll(blockingDir, 0o755); err != nil {
		t.Fatalf("MkdirAll blockingDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blockingDir, "attachments"), []byte("not-a-dir"), 0o644); err != nil {
		t.Fatalf("WriteFile blocking attachments file: %v", err)
	}
	_, skippedFail, matErr := svcB.dedupeOrMaterializeLocalAttachment(
		ctx,
		"att_mat_fail",
		"missing.txt",
		"text/plain",
		base64.StdEncoding.EncodeToString(dataA),
		shaA,
		false,
	)
	if matErr == nil || skippedFail {
		t.Fatalf("expected materialization error and skipped=false, got skipped=%v err=%v", skippedFail, matErr)
	}

	// P2-3: ensureTasksAndAttachmentsSyncedToPeer aborts remaining attachment pushes on first timeout/transport error!
	if err := stB.SaveTask(ctx, domain.Task{
		ID: "att_push_abort", SyncKey: "local:w6-push-abort", Source: domain.SourceLocal,
		Title: "Push Abort Task", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask att_push_abort: %v", err)
	}
	for i, name := range []string{"f1.txt", "f2.txt", "f3.txt"} {
		if _, err := schedB.AttachBytes(ctx, "att_push_abort", domain.AttachmentInput{
			Name:       name,
			MimeType:   "text/plain",
			DataBase64: base64.StdEncoding.EncodeToString([]byte{byte('a' + i), 'b', 'c'}),
		}, false); err != nil {
			t.Fatalf("AttachBytes %s: %v", name, err)
		}
	}
	// Warm handshake with mgrA already established from earlier probe; bound push with 150ms so 1st slow attach times out.
	shortCtx, shortCancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer shortCancel()
	svcB.ensureTasksAndAttachmentsSyncedToPeer(shortCtx, hostAID, []string{"att_push_abort"}, []string{"local:w6-push-abort"})
	if got := peerAttachPushes.Load(); got > 1 {
		t.Fatalf("expected ensureTasksAndAttachmentsSyncedToPeer to abort remaining pushes on timeout, got %d pushes", got)
	}
}

func TestResolveRemoteDispatchTargetHonorsExecPolicy(t *testing.T) {
	ctx := context.Background()
	stHome, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer stHome.Close()
	now := time.Now().UTC()
	if err := stHome.SaveTask(ctx, domain.Task{
		ID:        "task_home_inbox",
		SyncKey:   "local:home-policy-1",
		Source:    domain.SourceLocal,
		Title:     "需要按顺序优先派发的任务",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	sched := scheduler.New(stHome, probe.New(), sources.NewSyncer(stHome), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(stHome, sched, nil, nil, true)
	mgr := connect.NewManager(connect.Options{Store: stHome, RPCFn: svc.Call, SnapFn: sched.Snapshot})
	defer mgr.Close()
	svc.SetConnectManager(mgr)

	homeID := "host-home-2"
	companyID := "host-company-1"
	laptopID := "host-laptop-3"
	connTrue := true
	connFalse := false

	curStatus := &domain.SyncStatus{
		Enabled:          true,
		HostID:           homeID,
		HostName:         "DESKTOP-HOME",
		ExecMode:         domain.SyncExecModeOrdered,
		ExecHostOrder:    []string{companyID, homeID, laptopID},
		ActiveExecHostID: companyID,
		MemberAliases: map[string]string{
			companyID: "公司主机",
			homeID:    "家里主机",
			laptopID:  "笔记本",
		},
		Peers: []domain.SyncPeerProfile{
			{HostID: companyID, HostName: "DESKTOP-COMPANY", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connTrue},
			{HostID: laptopID, HostName: "LAPTOP", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connTrue},
		},
	}
	coordHome := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   homeID,
		selfHostName: "DESKTOP-HOME",
		spaceID:      "space_policy_test",
		status:       curStatus,
	}
	mgr.SetSyncCoordinator(coordHome)
	svc.syncStatusFn = func(context.Context) *domain.SyncStatus { return curStatus }

	// 1. All 3 online, ordered [company, home(self), laptop]: implicit dispatch from home MUST route to #1 company host!
	hid, hname, _, isRemote, rErr := svc.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:   []string{"task_home_inbox"},
		StationID: domain.StationClaude,
		Strategy:  "single",
	}, false)
	if rErr != nil || !isRemote || hid != companyID || hname != "公司主机" {
		t.Fatalf("expected ordered policy to route to #1 公司主机, got hid=%q hname=%q isRemote=%v err=%v", hid, hname, isRemote, rErr)
	}

	// 2. Explicit forceLocal=true MUST stay on home host even when #1 company host is online!
	hid, _, _, isRemote, rErr = svc.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:   []string{"task_home_inbox"},
		StationID: domain.StationClaude,
		Strategy:  "single",
	}, true)
	if rErr != nil || isRemote || hid != "" {
		t.Fatalf("expected forceLocal=true to stay local, got hid=%q isRemote=%v err=%v", hid, isRemote, rErr)
	}

	// 3. Explicit targetHostId=homeID (self) MUST stay local!
	hid, _, _, isRemote, rErr = svc.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:      []string{"task_home_inbox"},
		StationID:    domain.StationClaude,
		Strategy:     "single",
		TargetHostID: homeID,
	}, false)
	if rErr != nil || isRemote || hid != "" {
		t.Fatalf("expected explicit self targetHostId to stay local, got hid=%q isRemote=%v err=%v", hid, isRemote, rErr)
	}

	// 4. When #1 company host has direct connect disabled, ordered policy falls through to #2 home (self -> local)!
	curStatus.Peers[0].ConnectEnabled = &connFalse
	hid, _, _, isRemote, rErr = svc.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:   []string{"task_home_inbox"},
		StationID: domain.StationClaude,
		Strategy:  "single",
	}, false)
	if rErr != nil || isRemote || hid != "" {
		t.Fatalf("expected failover to #2 self when #1 connect disabled, got hid=%q isRemote=%v err=%v", hid, isRemote, rErr)
	}

	// 5. When order is [company(offline), laptop(online), home(self)], failover routes to #2 laptop!
	curStatus.Peers[0].Online = false
	curStatus.Peers[0].ConnectEnabled = &connTrue
	curStatus.ExecHostOrder = []string{companyID, laptopID, homeID}
	curStatus.ActiveExecHostID = laptopID
	hid, hname, _, isRemote, rErr = svc.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:   []string{"task_home_inbox"},
		StationID: domain.StationClaude,
		Strategy:  "single",
	}, false)
	if rErr != nil || !isRemote || hid != laptopID || hname != "笔记本" {
		t.Fatalf("expected failover to #2 笔记本, got hid=%q hname=%q isRemote=%v err=%v", hid, hname, isRemote, rErr)
	}

	// 6. Auto mode stays local for manual dispatch.
	curStatus.ExecMode = domain.SyncExecModeAuto
	curStatus.Peers[0].Online = true
	hid, _, _, isRemote, rErr = svc.resolveRemoteDispatchTarget(ctx, domain.DispatchRequest{
		TaskIDs:   []string{"task_home_inbox"},
		StationID: domain.StationClaude,
		Strategy:  "single",
	}, false)
	if rErr != nil || isRemote || hid != "" {
		t.Fatalf("expected auto mode to stay local, got hid=%q isRemote=%v err=%v", hid, isRemote, rErr)
	}
}

func TestRunAutomationNowFollowsSyncExecPolicy(t *testing.T) {
	ctx := context.Background()
	stHome, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer stHome.Close()

	homeID := "host-home-2"
	companyID := "host-company-1"
	laptopID := "host-laptop-3"
	connTrue := true
	connFalse := false

	rules := []domain.AutomationRule{
		{
			ID:        "auto_unbound",
			SyncKey:   "sk_auto_unbound",
			Name:      "定时同步跟踪表",
			Enabled:   true,
			StationID: domain.StationOrca,
			Prompt:    "同步跟踪表",
		},
		{
			ID:          "auto_pinned_self",
			SyncKey:     "sk_auto_pinned_self",
			Name:        "本机绑定规则",
			Enabled:     true,
			StationID:   domain.StationOrca,
			Prompt:      "仅本机",
			RunOnHostID: homeID,
		},
		{
			ID:          "auto_pinned_company",
			SyncKey:     "sk_auto_pinned_company",
			Name:        "公司绑定规则",
			Enabled:     true,
			StationID:   domain.StationOrca,
			Prompt:      "仅公司",
			RunOnHostID: companyID,
		},
	}
	for _, r := range rules {
		if err := stHome.SaveAutomation(ctx, r); err != nil {
			t.Fatalf("SaveAutomation %s: %v", r.ID, err)
		}
	}

	sched := scheduler.New(stHome, probe.New(), sources.NewSyncer(stHome), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(stHome, sched, nil, nil, true)
	mgr := connect.NewManager(connect.Options{Store: stHome, RPCFn: svc.Call, SnapFn: sched.Snapshot})
	defer mgr.Close()
	svc.SetConnectManager(mgr)

	curStatus := &domain.SyncStatus{
		Enabled:          true,
		HostID:           homeID,
		HostName:         "DESKTOP-HOME",
		ExecMode:         domain.SyncExecModeOrdered,
		ExecHostOrder:    []string{companyID, homeID, laptopID},
		ActiveExecHostID: companyID,
		MemberAliases: map[string]string{
			companyID: "公司主机",
			homeID:    "家里主机",
			laptopID:  "笔记本",
		},
		Peers: []domain.SyncPeerProfile{
			{HostID: companyID, HostName: "DESKTOP-COMPANY", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connTrue},
			{HostID: laptopID, HostName: "LAPTOP", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connTrue},
		},
	}
	coordHome := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   homeID,
		selfHostName: "DESKTOP-HOME",
		spaceID:      "space_auto_policy_test",
		status:       curStatus,
	}
	mgr.SetSyncCoordinator(coordHome)
	svc.syncStatusFn = func(context.Context) *domain.SyncStatus { return curStatus }

	type remoteCall struct {
		target  string
		action  string
		payload map[string]any
	}
	var calls []remoteCall
	var mockErr error
	svc.callRemoteOwnerActionFn = func(_ context.Context, targetHostID, action string, payload map[string]any, _ time.Duration) (connectproto.MobileRPCResponse, error) {
		calls = append(calls, remoteCall{target: targetHostID, action: action, payload: payload})
		if mockErr != nil {
			return connectproto.MobileRPCResponse{}, mockErr
		}
		return connectproto.MobileRPCResponse{
			OK: true,
			Data: map[string]any{
				"id":           "arun_remote_1",
				"automationId": payload["id"],
				"hostId":       targetHostID,
				"status":       "running",
			},
		}, nil
	}

	// 1. Unbound rule under ordered policy [company, home(self), laptop] routes manual run to #1 company host!
	res, handled, err := svc.tryForwardRunAutomationNow(ctx, "auto_unbound", "manual", "")
	if err != nil || !handled {
		t.Fatalf("expected unbound rule to forward to #1 company host, handled=%v err=%v", handled, err)
	}
	if len(calls) != 1 || calls[0].target != companyID || calls[0].action != "peer.runAutomationNow" || calls[0].payload["syncKey"] != "sk_auto_unbound" {
		t.Fatalf("unexpected remote call: %+v", calls)
	}
	if mp, ok := res.(map[string]any); !ok || mp["hostId"] != companyID {
		t.Fatalf("unexpected remote response: %+v", res)
	}

	// 2. Incoming peer RPC MUST NOT re-forward (prevents ping-pong loop).
	calls = nil
	if _, handled, err := svc.tryForwardRunAutomationNow(connect.WithIncomingPeerRPC(ctx), "auto_unbound", "manual", ""); handled || err != nil || len(calls) != 0 {
		t.Fatalf("incoming peer RPC should stay local, handled=%v err=%v calls=%+v", handled, err, calls)
	}

	// 3. Explicitly pinned to self stays local even when ordered policy prefers company host.
	calls = nil
	if _, handled, err := svc.tryForwardRunAutomationNow(ctx, "auto_pinned_self", "manual", ""); handled || err != nil || len(calls) != 0 {
		t.Fatalf("self-pinned rule should stay local, handled=%v err=%v calls=%+v", handled, err, calls)
	}

	// 4. Policy-routed mid-flight PeerUnreachableError falls back cleanly to local execution.
	calls = nil
	mockErr = &connect.PeerUnreachableError{HostID: companyID, Reason: "offline"}
	if _, handled, err := svc.tryForwardRunAutomationNow(ctx, "auto_unbound", "manual", ""); handled || err != nil || len(calls) != 1 {
		t.Fatalf("policy-routed unreachable should fall back to local, handled=%v err=%v calls=%+v", handled, err, calls)
	}

	// 5. Explicitly pinned remote rule with PeerUnreachableError returns crisp error (no silent local fallback).
	calls = nil
	if _, handled, err := svc.tryForwardRunAutomationNow(ctx, "auto_pinned_company", "manual", ""); !handled || err == nil || !strings.Contains(err.Error(), "DESKTOP-COMPANY") {
		t.Fatalf("pinned unreachable rule should return crisp error, handled=%v err=%v", handled, err)
	}

	// 6. Policy-routed real application error from remote host is propagated (not masked by local fallback).
	calls = nil
	mockErr = errors.New("规则正在执行中，已跳过")
	if _, handled, err := svc.tryForwardRunAutomationNow(ctx, "auto_unbound", "manual", ""); !handled || err == nil || !strings.Contains(err.Error(), "已跳过") {
		t.Fatalf("real remote error should propagate, handled=%v err=%v", handled, err)
	}
	mockErr = nil

	// 7. When #1 company has connect disabled, ordered [company, home(self), laptop] falls over to #2 self (local).
	calls = nil
	curStatus.Peers[0].ConnectEnabled = &connFalse
	if _, handled, err := svc.tryForwardRunAutomationNow(ctx, "auto_unbound", "manual", ""); handled || err != nil || len(calls) != 0 {
		t.Fatalf("expected failover to #2 self when #1 connect disabled, handled=%v err=%v calls=%+v", handled, err, calls)
	}

	// 8. When order is [company(offline), laptop(online), home(self)], failover routes to #2 laptop!
	calls = nil
	curStatus.Peers[0].Online = false
	curStatus.Peers[0].ConnectEnabled = &connTrue
	curStatus.ExecHostOrder = []string{companyID, laptopID, homeID}
	curStatus.ActiveExecHostID = laptopID
	if _, handled, err := svc.tryForwardRunAutomationNow(ctx, "auto_unbound", "manual", ""); err != nil || !handled || len(calls) != 1 || calls[0].target != laptopID {
		t.Fatalf("expected failover to #2 laptop, handled=%v err=%v calls=%+v", handled, err, calls)
	}

	// 9. Auto mode stays local for unbound rules.
	calls = nil
	curStatus.ExecMode = domain.SyncExecModeAuto
	curStatus.Peers[0].Online = true
	if _, handled, err := svc.tryForwardRunAutomationNow(ctx, "auto_unbound", "manual", ""); handled || err != nil || len(calls) != 0 {
		t.Fatalf("expected auto mode to stay local, handled=%v err=%v calls=%+v", handled, err, calls)
	}
}

func TestAllManualScenariosFollowSyncExecPolicy(t *testing.T) {
	ctx := context.Background()
	stHome, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer stHome.Close()

	homeID := "host-home-2"
	companyID := "host-company-1"
	connTrue := true

	// Seed an unowned inbox task, a local-workspace task, a deploy task, a code review item, and a local CLI chat session.
	_ = stHome.SaveTask(ctx, domain.Task{
		ID:      "tsk_unowned",
		SyncKey: "sk_unowned",
		Source:  domain.SourceLocal,
		Title:   "未归属需求",
		Status:  domain.StatusInbox,
	})
	_ = stHome.SaveTask(ctx, domain.Task{
		ID:            "tsk_local_ws",
		SyncKey:       "sk_local_ws",
		Source:        domain.SourceLocal,
		Title:         "本机已有工作区任务",
		Status:        domain.StatusReview,
		WorkspacePath: `D:\local\repo`,
	})
	_ = stHome.SaveTask(ctx, domain.Task{
		ID:      "tsk_deploy_1",
		SyncKey: "sk_deploy_1",
		Source:  domain.SourceLocal,
		Title:   "发版任务",
		Status:  domain.StatusFailed,
	})
	_ = stHome.SaveTask(ctx, domain.Task{
		ID:          "tsk_deploy_self",
		SyncKey:     "sk_deploy_self",
		Source:      domain.SourceLocal,
		Title:       "本机发版任务",
		Status:      domain.StatusFailed,
		OwnerHostID: homeID,
	})
	_ = stHome.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID:       "cr_local_1",
		RepoID:   "repo-1",
		RepoName: "bffoona",
		LocalID:  "473",
		Status:   domain.CRStatusQueued,
	})

	sched := scheduler.New(stHome, probe.New(), sources.NewSyncer(stHome), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(stHome, sched, nil, nil, true)
	mgr := connect.NewManager(connect.Options{Store: stHome, RPCFn: svc.Call, SnapFn: sched.Snapshot})
	defer mgr.Close()
	svc.SetConnectManager(mgr)

	localCliSess, err := sched.CreateChatSessionWithOptions(ctx, scheduler.CreateChatSessionOptions{Title: "已有本机会话"})
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}
	localCliSess.NativeSessionID = "native-cli-uuid-1"
	_ = stHome.SaveChatSession(ctx, localCliSess)

	curStatus := &domain.SyncStatus{
		Enabled:          true,
		HostID:           homeID,
		HostName:         "DESKTOP-HOME",
		ExecMode:         domain.SyncExecModeOrdered,
		ExecHostOrder:    []string{companyID, homeID},
		ActiveExecHostID: companyID,
		MemberAliases: map[string]string{
			companyID: "公司主机",
			homeID:    "家里主机",
		},
		Peers: []domain.SyncPeerProfile{
			{HostID: companyID, HostName: "DESKTOP-COMPANY", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connTrue},
		},
	}
	coordHome := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   homeID,
		selfHostName: "DESKTOP-HOME",
		spaceID:      "space_all_policy_test",
		status:       curStatus,
	}
	mgr.SetSyncCoordinator(coordHome)
	svc.syncStatusFn = func(context.Context) *domain.SyncStatus { return curStatus }

	type remoteCall struct {
		target  string
		action  string
		payload map[string]any
	}
	var calls []remoteCall
	var mockErr error
	svc.callRemoteOwnerActionFn = func(_ context.Context, targetHostID, action string, payload map[string]any, _ time.Duration) (connectproto.MobileRPCResponse, error) {
		calls = append(calls, remoteCall{target: targetHostID, action: action, payload: payload})
		if mockErr != nil {
			return connectproto.MobileRPCResponse{}, mockErr
		}
		switch action {
		case "mobile.triggerCodeReview", "mobile.rerunCodeReview", "mobile.generateCodeReviewBrief":
			return connectproto.MobileRPCResponse{
				OK: true,
				Data: map[string]any{
					"item": map[string]any{
						"id":       "cr_remote_473",
						"repoId":   "repo-1",
						"repoName": "bffoona",
						"localId":  "473",
						"status":   string(domain.CRStatusQueued),
					},
				},
			}, nil
		case "peer.createReleaseDeployTask", "peer.resumeReleaseDeploy", "peer.createReleaseRollback":
			return connectproto.MobileRPCResponse{
				OK: true,
				Data: map[string]any{
					"task": map[string]any{
						"id":          "tsk_remote_rel",
						"syncKey":     "sk_remote_rel",
						"title":       "远端发版单",
						"ownerHostId": targetHostID,
					},
				},
			}, nil
		case "peer.sendChatMessage":
			return connectproto.MobileRPCResponse{
				OK: true,
				Data: map[string]any{
					"session": map[string]any{
						"id":           payload["sessionId"],
						"activeHostId": targetHostID,
						"running":      true,
					},
					"running": true,
				},
			}, nil
		case "mobile.startSplitJob", "mobile.retrySplitJob":
			return connectproto.MobileRPCResponse{
				OK: true,
				Data: map[string]any{
					"job": map[string]any{
						"taskId":      "tsk_remote_id",
						"taskSyncKey": payload["syncKey"],
						"status":      string(domain.SplitJobQueued),
						"ownerHostId": targetHostID,
					},
				},
			}, nil
		case "mobile.batchStartSplitJobs":
			return connectproto.MobileRPCResponse{
				OK: true,
				Data: map[string]any{
					"started": []map[string]any{{
						"taskId":      "tsk_remote_batch_1",
						"taskSyncKey": "sk_unowned",
						"status":      string(domain.SplitJobQueued),
						"ownerHostId": targetHostID,
					}},
					"skipped": []string{},
					"errors":  map[string]string{},
				},
			}, nil
		case "mobile.splitTaskProposal":
			return connectproto.MobileRPCResponse{
				OK:   true,
				Data: map[string]any{"rationale": "remote-split-ok"},
			}, nil
		case "peer.runCrossReview":
			return connectproto.MobileRPCResponse{
				OK:   true,
				Data: map[string]any{"findings": []any{}, "engine": "remote-ai"},
			}, nil
		default:
			return connectproto.MobileRPCResponse{OK: true, Data: map[string]any{}}, nil
		}
	}

	// 1. Code Review: triggerCodeReview, rerunCodeReview, generateCodeReviewBrief all route to #1 company host!
	for _, tc := range []struct {
		rpc        string
		raw        string
		wantAction string
	}{
		{"triggerCodeReview", `{"input":"bffoona #473"}`, "mobile.triggerCodeReview"},
		{"rerunCodeReview", `{"id":"cr_local_1","extraInstruction":"focus on nil"}`, "mobile.rerunCodeReview"},
		{"generateCodeReviewBrief", `{"id":"cr_local_1"}`, "mobile.generateCodeReviewBrief"},
	} {
		calls = nil
		res, err := svc.Call(ctx, tc.rpc, json.RawMessage(tc.raw))
		if err != nil {
			t.Fatalf("%s failed: %v", tc.rpc, err)
		}
		if len(calls) != 1 || calls[0].target != companyID || calls[0].action != tc.wantAction || calls[0].payload["lean"] != true {
			t.Fatalf("%s unexpected remote call: %+v", tc.rpc, calls)
		}
		if mp, ok := res.(map[string]any); !ok || mp["remoteHostId"] != companyID {
			t.Fatalf("%s expected remoteHostId=%s, got %+v", tc.rpc, companyID, res)
		}
	}
	// Verify mirroring remote CodeReviewItem preserved local ID cr_local_1 without creating a duplicate row!
	allCRs, _ := stHome.ListCodeReviews(ctx, 20)
	if len(allCRs) != 1 || allCRs[0].ID != "cr_local_1" {
		t.Fatalf("expected 1 deduplicated CodeReviewItem cr_local_1, got %d (%+v)", len(allCRs), allCRs)
	}

	// 2. Release Center: createReleaseDeployTask (empty targetHostId), resumeReleaseDeploy, createReleaseRollback route to #1 company host!
	for _, tc := range []struct {
		rpc        string
		raw        string
		wantAction string
	}{
		{"createReleaseDeployTask", `{"version":"1.5.0","serviceName":"bffoona","taskIds":["tsk_unowned"]}`, "peer.createReleaseDeployTask"},
		{"resumeReleaseDeploy", `{"deployTaskId":"tsk_deploy_1"}`, "peer.resumeReleaseDeploy"},
		{"createReleaseRollback", `{"deployTaskId":"tsk_deploy_1","reason":"test"}`, "peer.createReleaseRollback"},
	} {
		calls = nil
		res, err := svc.Call(ctx, tc.rpc, json.RawMessage(tc.raw))
		if err != nil {
			t.Fatalf("%s failed: %v", tc.rpc, err)
		}
		if len(calls) != 1 || calls[0].target != companyID || calls[0].action != tc.wantAction {
			t.Fatalf("%s unexpected remote call: %+v", tc.rpc, calls)
		}
		if mp, ok := res.(map[string]any); !ok || mp["remoteHostId"] != companyID {
			t.Fatalf("%s expected remoteHostId=%s, got %+v", tc.rpc, companyID, res)
		}
	}
	// Verify newly created remote release/rollback task is immediately mirrored in local SQLite for frame-0 openDispatchModal!
	if mirroredRel, _ := stHome.GetTaskMeta(ctx, "tsk_remote_rel"); mirroredRel == nil || mirroredRel.OwnerHostID != companyID {
		t.Fatalf("expected remote release/rollback task tsk_remote_rel mirrored locally with owner=%s, got %+v", companyID, mirroredRel)
	}
	// Self-owned deploy task must stay local on resume/rollback (never hijacked by remote policy host)!
	calls = nil
	_, _ = svc.Call(ctx, "resumeReleaseDeploy", json.RawMessage(`{"deployTaskId":"tsk_deploy_self"}`))
	_, _ = svc.Call(ctx, "createReleaseRollback", json.RawMessage(`{"deployTaskId":"tsk_deploy_self"}`))
	if len(calls) != 0 {
		t.Fatalf("self-owned deploy task must stay local on resume/rollback, calls=%+v", calls)
	}

	// 3. AI Chat: brand-new unbound chat routes to #1 company host; existing local CLI session stays local; unreachable falls back cleanly!
	calls = nil
	res, routed, err := svc.routeRemoteSendChatMessage(ctx, domain.SendChatMessageRequest{
		Content: "帮我查一下日志",
	})
	if err != nil || !routed || len(calls) != 1 || calls[0].target != companyID || calls[0].action != "peer.sendChatMessage" {
		t.Fatalf("new chat should route via policy to company host, routed=%v err=%v calls=%+v res=%+v", routed, err, calls, res)
	}
	calls = nil
	if _, routed, err := svc.routeRemoteSendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: localCliSess.ID,
		Content:   "继续上一轮",
	}); err != nil || routed || len(calls) != 0 {
		t.Fatalf("existing local CLI chat session must stay local, routed=%v err=%v calls=%+v", routed, err, calls)
	}
	calls = nil
	mockErr = &connect.PeerUnreachableError{HostID: companyID, Reason: "offline"}
	if _, routed, err := svc.routeRemoteSendChatMessage(ctx, domain.SendChatMessageRequest{
		Content: "远端掉线兜底本地",
	}); err != nil || routed || len(calls) != 1 {
		t.Fatalf("policy-routed unreachable chat must fall back cleanly to local, routed=%v err=%v calls=%+v", routed, err, calls)
	}
	mockErr = nil

	// 4. AI Split: startSplitJob, batchStartSplitJobs, prepareTaskSplit, retrySplitJob all route to #1 company host & mirror job locally!
	calls = nil
	splitRes, err := svc.Call(ctx, "startSplitJob", json.RawMessage(`{"taskId":"tsk_unowned","repoPath":"D:\\local\\repo"}`))
	if err != nil {
		t.Fatalf("startSplitJob failed: %v", err)
	}
	if len(calls) != 1 || calls[0].target != companyID || calls[0].action != "mobile.startSplitJob" || calls[0].payload["syncKey"] != "sk_unowned" {
		t.Fatalf("startSplitJob unexpected call: %+v", calls)
	}
	if _, hasRawRepo := calls[0].payload["repoPath"]; hasRawRepo {
		t.Fatalf("startSplitJob must strip local repoPath before remote forward, payload=%+v", calls[0].payload)
	}
	if mp, ok := splitRes.(map[string]any); !ok || mp["remoteHostId"] != companyID {
		t.Fatalf("startSplitJob expected remoteHostId=%s, got %+v", companyID, splitRes)
	}
	if mirrored, found := sched.GetSplitJob("tsk_unowned"); !found || mirrored.OwnerHostID != companyID {
		t.Fatalf("expected remote split job mirrored locally under tsk_unowned, found=%v job=%+v", found, mirrored)
	}

	calls = nil
	batchRes, err := svc.Call(ctx, "batchStartSplitJobs", json.RawMessage(`{"taskIds":["tsk_unowned"]}`))
	if err != nil {
		t.Fatalf("batchStartSplitJobs failed: %v", err)
	}
	if len(calls) != 1 || calls[0].target != companyID || calls[0].action != "mobile.batchStartSplitJobs" {
		t.Fatalf("batchStartSplitJobs unexpected call: %+v", calls)
	}
	if mp, ok := batchRes.(map[string]any); ok {
		if started, ok := mp["started"].([]domain.SplitJobSummary); !ok || len(started) != 1 || started[0].TaskID != "tsk_unowned" {
			t.Fatalf("batchStartSplitJobs must remap remote taskId back to local tsk_unowned, got %+v", mp["started"])
		}
	}

	calls = nil
	if _, err := svc.Call(ctx, "splitTaskProposal", json.RawMessage(`{"taskId":"tsk_unowned"}`)); err != nil {
		t.Fatalf("splitTaskProposal failed: %v", err)
	}
	if len(calls) != 1 || calls[0].target != companyID || calls[0].action != "mobile.splitTaskProposal" {
		t.Fatalf("splitTaskProposal unexpected call: %+v", calls)
	}

	calls = nil
	if _, err := svc.Call(ctx, "retrySplitJob", json.RawMessage(`{"taskId":"tsk_unowned"}`)); err != nil {
		t.Fatalf("retrySplitJob failed: %v", err)
	}
	if len(calls) != 1 || calls[0].target != companyID || calls[0].action != "mobile.startSplitJob" {
		t.Fatalf("retrySplitJob with local job should forward options via mobile.startSplitJob, got %+v", calls)
	}

	// 5. Cross-Review: unowned task routes to #1 company host; task with local WorkspacePath stays local!
	calls = nil
	crRes, err := svc.Call(ctx, "runCrossReview", json.RawMessage(`{"taskId":"tsk_unowned","useAi":true}`))
	if err != nil {
		t.Fatalf("runCrossReview unowned failed: %v", err)
	}
	if len(calls) != 1 || calls[0].target != companyID || calls[0].action != "peer.runCrossReview" {
		t.Fatalf("runCrossReview unowned unexpected call: %+v", calls)
	}
	if mp, ok := crRes.(map[string]any); !ok || mp["remoteHostId"] != companyID {
		t.Fatalf("runCrossReview expected remoteHostId=%s, got %+v", companyID, crRes)
	}

	calls = nil
	_, _ = svc.Call(ctx, "runCrossReview", json.RawMessage(`{"taskId":"tsk_local_ws","useAi":false}`))
	if len(calls) != 0 {
		t.Fatalf("runCrossReview on task with local WorkspacePath must stay local, calls=%+v", calls)
	}

	// 6. Verify new peer release RPCs are strictly desktop_peer-only.
	for _, act := range []string{"peer.resumeReleaseDeploy", "peer.createReleaseRollback"} {
		if connect.IsMobileActionAllowed(act) || !connect.IsPeerActionAllowed(connect.PeerRoleDesktopPeer, act) {
			t.Fatalf("%s must be desktop_peer-only", act)
		}
	}
}
