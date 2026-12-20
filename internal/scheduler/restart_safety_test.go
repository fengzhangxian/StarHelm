package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type stubRestartSyncCoord struct {
	enabled    bool
	selfHostID string
}

func (c *stubRestartSyncCoord) IsEnabled() bool                           { return c.enabled }
func (c *stubRestartSyncCoord) SelfHostID() string                        { return c.selfHostID }
func (c *stubRestartSyncCoord) SelfHostName() string                      { return c.selfHostID }
func (c *stubRestartSyncCoord) SpaceID() string                           { return "space-test" }
func (c *stubRestartSyncCoord) Status(context.Context) *domain.SyncStatus { return &domain.SyncStatus{} }
func (c *stubRestartSyncCoord) AcquireLease(context.Context, string, string, time.Duration) (*domain.SyncLeaseToken, bool, error) {
	return nil, true, nil
}
func (c *stubRestartSyncCoord) RenewLease(context.Context, *domain.SyncLeaseToken, time.Duration) error {
	return nil
}
func (c *stubRestartSyncCoord) ReleaseLease(context.Context, *domain.SyncLeaseToken) error { return nil }
func (c *stubRestartSyncCoord) IsLeaseHeldBySelf(string) bool                              { return true }
func (c *stubRestartSyncCoord) PublishTaskRun(context.Context, domain.TaskRunProjection) error {
	return nil
}
func (c *stubRestartSyncCoord) UploadWorkspaceDelta(context.Context, string) (string, string, string, error) {
	return "", "", "", nil
}
func (c *stubRestartSyncCoord) HandoffTaskToLocal(context.Context, string) (string, string, error) {
	return "", "", nil
}
func (c *stubRestartSyncCoord) IngestHotOps(context.Context, []domain.SyncOp) (int, error) {
	return 0, nil
}
func (c *stubRestartSyncCoord) NotifyLocalWrite()                        {}
func (c *stubRestartSyncCoord) FlushPendingOps(context.Context) error    { return nil }
func (c *stubRestartSyncCoord) OnSystemWake(context.Context)             {}

func TestRecoverOnStartupSkipsRemoteHostOwnedTasks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	sched.SetSyncCoordinator(&stubRestartSyncCoord{enabled: true, selfHostID: "local-host"})

	if err := st.SaveTask(ctx, domain.Task{
		ID:          "peer-running",
		Source:      domain.SourceLocal,
		Title:       "Peer Running Task",
		Status:      domain.StatusRunning,
		Phase:       "执行中",
		StationID:   domain.StationClaude,
		OwnerHostID: "peer-host",
	}); err != nil {
		t.Fatalf("SaveTask peer-running: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:              "peer-wb-pending",
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx-peer-1",
		Title:           "Peer Pending Writeback",
		Status:          domain.StatusDone,
		WritebackStatus: domain.WritebackPending,
		OwnerHostID:     "peer-host",
	}); err != nil {
		t.Fatalf("SaveTask peer-wb-pending: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "local-running",
		Source:      domain.SourceLocal,
		Title:       "Local Running Task",
		Status:      domain.StatusRunning,
		Phase:       "执行中",
		StationID:   domain.StationClaude,
		OwnerHostID: "local-host",
	}); err != nil {
		t.Fatalf("SaveTask local-running: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "local-detachable",
		Source:      domain.SourceLocal,
		Title:       "Local Detachable Task",
		Status:      domain.StatusRunning,
		Phase:       "执行中",
		StationID:   domain.StationClaude,
		Detachable:  true,
		SessionID:   "sess-local-1",
		OwnerHostID: "local-host",
	}); err != nil {
		t.Fatalf("SaveTask local-detachable: %v", err)
	}

	// Calling twice verifies idempotent startup recovery guard as well.
	sched.RecoverOnStartup(ctx)
	sched.RecoverOnStartup(ctx)

	gotPeerRun, err := st.GetTask(ctx, "peer-running")
	if err != nil || gotPeerRun == nil {
		t.Fatalf("GetTask peer-running: %v", err)
	}
	if gotPeerRun.Status != domain.StatusRunning || gotPeerRun.Phase != "执行中" {
		t.Fatalf("expected peer-running untouched (StatusRunning/执行中), got status=%s phase=%q", gotPeerRun.Status, gotPeerRun.Phase)
	}

	gotPeerWB, err := st.GetTask(ctx, "peer-wb-pending")
	if err != nil || gotPeerWB == nil {
		t.Fatalf("GetTask peer-wb-pending: %v", err)
	}
	if gotPeerWB.WritebackStatus != domain.WritebackPending {
		t.Fatalf("expected peer-wb-pending untouched (WritebackPending), got %s", gotPeerWB.WritebackStatus)
	}

	gotLocalRun, err := st.GetTask(ctx, "local-running")
	if err != nil || gotLocalRun == nil {
		t.Fatalf("GetTask local-running: %v", err)
	}
	if gotLocalRun.Status != domain.StatusFailed || gotLocalRun.Phase != "重启不可续接" {
		t.Fatalf("expected local-running recovered to StatusFailed/重启不可续接, got status=%s phase=%q", gotLocalRun.Status, gotLocalRun.Phase)
	}

	gotLocalDet, err := st.GetTask(ctx, "local-detachable")
	if err != nil || gotLocalDet == nil {
		t.Fatalf("GetTask local-detachable: %v", err)
	}
	if gotLocalDet.Status != domain.StatusPaused || gotLocalDet.Phase != "重启待续接" {
		t.Fatalf("expected local-detachable recovered to StatusPaused/重启待续接, got status=%s phase=%q", gotLocalDet.Status, gotLocalDet.Phase)
	}
}

func TestSettleUnreachableStartupDesktopTasksSkipsRemoteHostOwnedTasks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	sched.SetSyncCoordinator(&stubRestartSyncCoord{enabled: true, selfHostID: "local-host"})

	if err := st.SaveTask(ctx, domain.Task{
		ID:          "peer-orca-reconnecting",
		Source:      domain.SourceLocal,
		Title:       "Peer Orca Task",
		Status:      domain.StatusRunning,
		Phase:       "正在自动重连…",
		StationID:   domain.StationOrca,
		Detachable:  true,
		SessionID:   "orca-peer-1",
		OwnerHostID: "peer-host",
	}); err != nil {
		t.Fatalf("SaveTask peer-orca-reconnecting: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "local-orca-reconnecting",
		Source:      domain.SourceLocal,
		Title:       "Local Orca Task",
		Status:      domain.StatusRunning,
		Phase:       "正在自动重连…",
		StationID:   domain.StationOrca,
		Detachable:  true,
		SessionID:   "orca-local-1",
		OwnerHostID: "local-host",
	}); err != nil {
		t.Fatalf("SaveTask local-orca-reconnecting: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "auto_tsk_local_orca",
		Source:      domain.SourceLocal,
		Title:       "Local Automation Orca Task",
		Status:      domain.StatusRunning,
		Phase:       "正在自动重连…",
		StationID:   domain.StationOrca,
		Detachable:  true,
		SessionID:   "orca-auto-1",
		OwnerHostID: "local-host",
	}); err != nil {
		t.Fatalf("SaveTask auto_tsk_local_orca: %v", err)
	}

	sched.settleUnreachableStartupDesktopTasks(ctx)

	gotPeer, err := st.GetTask(ctx, "peer-orca-reconnecting")
	if err != nil || gotPeer == nil {
		t.Fatalf("GetTask peer-orca-reconnecting: %v", err)
	}
	if gotPeer.Status != domain.StatusRunning || gotPeer.Phase != "正在自动重连…" {
		t.Fatalf("expected peer-orca-reconnecting untouched, got status=%s phase=%q", gotPeer.Status, gotPeer.Phase)
	}

	gotLocal, err := st.GetTask(ctx, "local-orca-reconnecting")
	if err != nil || gotLocal == nil {
		t.Fatalf("GetTask local-orca-reconnecting: %v", err)
	}
	if gotLocal.Status != domain.StatusPaused || gotLocal.Phase != "重启待续接" {
		t.Fatalf("expected local-orca-reconnecting settled to StatusPaused/重启待续接, got status=%s phase=%q", gotLocal.Status, gotLocal.Phase)
	}

	gotAuto, err := st.GetTask(ctx, "auto_tsk_local_orca")
	if err != nil || gotAuto == nil {
		t.Fatalf("GetTask auto_tsk_local_orca: %v", err)
	}
	if gotAuto.Status != domain.StatusFailed || gotAuto.Phase != "重启已中断" {
		t.Fatalf("expected auto_tsk_local_orca settled to StatusFailed/重启已中断, got status=%s phase=%q", gotAuto.Status, gotAuto.Phase)
	}
}

func TestUpdateTaskDetailsEmitsStateChangedOnRemoteSyncError(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var (
		mu     sync.Mutex
		events []string
	)
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(event string, _ any) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	})

	if err := st.SaveTask(ctx, domain.Task{
		ID:         "yx-missing-org",
		Source:     domain.SourceYunxiao,
		ExternalID: "wi-missing-org",
		Title:      "原标题",
		Status:     domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	updated, wbErr := sched.UpdateTaskDetails(ctx, "yx-missing-org", "新标题", "新说明", "", 2)
	if wbErr == nil {
		t.Fatalf("expected remote sync error for yunxiao task missing SourceOrgID")
	}
	if updated == nil || updated.Title != "新标题" {
		t.Fatalf("expected local SQLite update preserved, got %+v", updated)
	}

	mu.Lock()
	emitted := false
	for _, ev := range events {
		if ev == "state:changed" {
			emitted = true
			break
		}
	}
	mu.Unlock()
	if !emitted {
		t.Fatalf("expected state:changed emitted even when UpdateRemoteTask fails, got events=%v", events)
	}
}
