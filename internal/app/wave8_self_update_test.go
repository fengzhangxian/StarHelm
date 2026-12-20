package app

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	synceng "starhelm/internal/sync"
	"starhelm/internal/sync/mailbox"
	"starhelm/internal/updater"
)

func TestStartControlledSelfUpdateNoUpdateForTargetVersionReportsFailed(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	svc.updDownloadInstallFn = func(_ context.Context, _ func(updater.ProgressEvent)) (updater.ApplyResult, error) {
		return updater.ApplyResult{
			Started:  false,
			NeedExit: false,
			Message:  "当前已是最新版本",
		}, nil
	}

	res := svc.StartControlledSelfUpdate(ctx, "v9.9.9", true, "connect_rpc")
	if accepted, _ := res["accepted"].(bool); !accepted {
		t.Fatalf("expected accepted=true, got %+v", res)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stMap := svc.GetSelfUpdateStatus(ctx)
		if stMap["inFlight"] == false && stMap["updateState"] == "failed" {
			errStr, _ := stMap["updateError"].(string)
			if !strings.Contains(errStr, "v9.9.9") {
				t.Fatalf("expected explicit target version error, got %q", errStr)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected state=failed when updater returns Started=false for higher targetVersion, got %+v", svc.GetSelfUpdateStatus(ctx))
}

func TestStartControlledSelfUpdateMacOSStartedNoExitReturnsIdle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	svc.updDownloadInstallFn = func(_ context.Context, _ func(updater.ProgressEvent)) (updater.ApplyResult, error) {
		return updater.ApplyResult{
			Started:  true,
			NeedExit: false,
			Message:  "已打开 DMG 安装包",
		}, nil
	}

	_ = svc.StartControlledSelfUpdate(ctx, "v9.9.9", true, "connect_rpc")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stMap := svc.GetSelfUpdateStatus(ctx)
		if stMap["inFlight"] == false && stMap["updateState"] == "idle" {
			if stMap["updateProgress"] != 100 || stMap["updateError"] != "" {
				t.Fatalf("unexpected macOS idle status: %+v", stMap)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected clean idle status for Started=true && !NeedExit, got %+v", svc.GetSelfUpdateStatus(ctx))
}

type spyingProfileMailbox struct {
	*mailbox.MemoryMailbox
	profilePutCount atomic.Int32
}

func (m *spyingProfileMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	etag, err := m.MemoryMailbox.Put(ctx, key, data)
	if err == nil && strings.HasSuffix(key, "/profile.enc") {
		m.profilePutCount.Add(1)
	}
	return etag, err
}

func TestRestartingProgressFlushesProfileSynchronouslyBeforeQuit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mb := &spyingProfileMailbox{MemoryMailbox: mailbox.NewMemoryMailbox(true)}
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

	var putsBeforeRestart int32
	svc.updDownloadInstallFn = func(_ context.Context, _ func(updater.ProgressEvent)) (updater.ApplyResult, error) {
		putsBeforeRestart = mb.profilePutCount.Load()
		return updater.ApplyResult{Started: true, NeedExit: true, Message: "ready"}, nil
	}

	quitObservedPutCount := make(chan int32, 1)
	svc.updQuitFn = func() {
		// Must observe the synchronously flushed profile.enc BEFORE ForceQuit/updQuitFn runs.
		quitObservedPutCount <- mb.profilePutCount.Load()
	}

	_ = svc.StartControlledSelfUpdate(ctx, "v9.9.9", true, "connect_rpc")

	select {
	case putsAtQuit := <-quitObservedPutCount:
		if putsAtQuit <= putsBeforeRestart {
			t.Fatalf("expected restarting profile.enc to be flushed synchronously before quit: before=%d atQuit=%d", putsBeforeRestart, putsAtQuit)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for updQuitFn")
	}
}

func TestGetSelfUpdateStatusAutoResetsStuckBusyWhenIdle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	// Simulate a previous remote update command leaving state="busy", while no tasks are running now.
	svc.reportSelfUpdateProgress("busy", "v9.9.9", "本机有 1 个运行中任务", 0)

	got := svc.GetSelfUpdateStatus(ctx)
	if got["updateState"] != "idle" || got["updateError"] != "" || got["updateProgress"] != 0 {
		t.Fatalf("expected stuck busy to auto-reset to idle when activeRuns==0, got %+v", got)
	}
}

func TestCheckMultiHostUpdatesDecayStaleStatesAndBusy(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	svc.updCheckFn = func(_ context.Context) (updater.CheckResult, error) {
		return updater.CheckResult{
			CurrentVersion: "0.1.224",
			LatestVersion:  "0.1.225",
			HasUpdate:      true,
		}, nil
	}

	now := time.Now().UTC()
	connOff := false
	coord := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   "host_self",
		selfHostName: "Self-PC",
		spaceID:      "space_decay_test",
		status: &domain.SyncStatus{
			Enabled:  true,
			SpaceID:  "space_decay_test",
			HostID:   "host_self",
			HostName: "Self-PC",
			Members: []domain.SyncGroupMember{
				{HostID: "host_self", HostName: "Self-PC", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "p_online_stale", HostName: "Online-Stale", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "p_online_fresh", HostName: "Online-Fresh", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "p_offline_stale", HostName: "Offline-Stale", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "p_offline_fresh", HostName: "Offline-Fresh", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "p_busy_old", HostName: "Busy-Old", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "p_busy_recent", HostName: "Busy-Recent", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "p_busy_active", HostName: "Busy-Active", Role: domain.SyncRoleDesktopAdmin},
			},
			Peers: []domain.SyncPeerProfile{
				{
					HostID: "p_online_stale", HostName: "Online-Stale", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
					UpdateState: "downloading", UpdateProgress: 60, UpdateUpdatedAt: now.Add(-15 * time.Minute),
				},
				{
					HostID: "p_online_fresh", HostName: "Online-Fresh", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
					UpdateState: "downloading", UpdateProgress: 45, UpdateUpdatedAt: now.Add(-5 * time.Minute),
				},
				{
					HostID: "p_offline_stale", HostName: "Offline-Stale", Role: domain.SyncRoleDesktopAdmin,
					Online: false, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now.Add(-5 * time.Minute),
					UpdateState: "restarting", UpdateProgress: 100, UpdateUpdatedAt: now.Add(-4 * time.Minute),
				},
				{
					HostID: "p_offline_fresh", HostName: "Offline-Fresh", Role: domain.SyncRoleDesktopAdmin,
					Online: false, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now.Add(-1 * time.Minute),
					UpdateState: "installing", UpdateProgress: 90, UpdateUpdatedAt: now.Add(-1 * time.Minute),
				},
				{
					HostID: "p_busy_old", HostName: "Busy-Old", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
					ActiveRuns: 0, UpdateState: "busy", UpdateError: "busy msg", UpdateUpdatedAt: now.Add(-30 * time.Second),
				},
				{
					HostID: "p_busy_recent", HostName: "Busy-Recent", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
					ActiveRuns: 0, UpdateState: "busy", UpdateError: "busy msg", UpdateUpdatedAt: now.Add(-5 * time.Second),
				},
				{
					HostID: "p_busy_active", HostName: "Busy-Active", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
					ActiveRuns: 1, UpdateState: "busy", UpdateError: "busy msg", UpdateUpdatedAt: now.Add(-30 * time.Second),
				},
			},
		},
	}
	svc.syncStatusFn = coord.Status
	// Also test self auto-clear of busy when ActiveRuns == 0.
	svc.reportSelfUpdateProgress("busy", "0.1.225", "self busy", 0)

	raw, err := svc.Call(ctx, "checkMultiHostUpdates", json.RawMessage(`{"pollOnly":false}`))
	if err != nil {
		t.Fatalf("checkMultiHostUpdates: %v", err)
	}
	res := raw.(MultiHostUpdateCheckResult)
	byID := make(map[string]MultiHostPeerUpdateInfo, len(res.Peers))
	for _, p := range res.Peers {
		byID[p.HostID] = p
	}

	if p := byID["p_online_stale"]; p.UpdateState != "idle" || p.UpdateProgress != 0 {
		t.Fatalf("online downloading >12m should decay to idle/0, got %+v", p)
	}
	if p := byID["p_online_fresh"]; p.UpdateState != "downloading" || p.UpdateProgress != 45 {
		t.Fatalf("online downloading 5m should remain downloading/45, got %+v", p)
	}
	if p := byID["p_offline_stale"]; p.UpdateState != "idle" || p.UpdateProgress != 0 {
		t.Fatalf("offline restarting >3m should decay to idle/0, got %+v", p)
	}
	if p := byID["p_offline_fresh"]; p.UpdateState != "installing" || p.UpdateProgress != 90 {
		t.Fatalf("offline installing 1m should remain installing/90, got %+v", p)
	}
	if p := byID["p_busy_old"]; p.UpdateState != "idle" || p.UpdateError != "" {
		t.Fatalf("busy with ActiveRuns==0 older than 15s should clear to idle, got %+v", p)
	}
	if p := byID["p_busy_recent"]; p.UpdateState != "busy" {
		t.Fatalf("busy with ActiveRuns==0 within 15s (unknown) should remain busy, got %+v", p)
	}
	if p := byID["p_busy_active"]; p.UpdateState != "busy" {
		t.Fatalf("busy with ActiveRuns==1 should remain busy, got %+v", p)
	}
	if p := byID["host_self"]; p.UpdateState != "idle" || p.UpdateError != "" {
		t.Fatalf("self busy with ActiveRuns==0 should auto-clear to idle, got %+v", p)
	}
}
