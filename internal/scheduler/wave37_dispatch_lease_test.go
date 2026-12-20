package scheduler

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type wave37DispatchLeaseCoord struct {
	mu                sync.Mutex
	enabled           bool
	selfHostID        string
	activeLeases      map[string]*domain.SyncLeaseToken
	acquireCount      map[string]int
	releaseCount      map[string]int
	lastReleaseCtxErr error
	onAcquire         func(logicalName, owner string)
}

func newWave37DispatchLeaseCoord(selfHostID string) *wave37DispatchLeaseCoord {
	return &wave37DispatchLeaseCoord{
		enabled:      true,
		selfHostID:   selfHostID,
		activeLeases: make(map[string]*domain.SyncLeaseToken),
		acquireCount: make(map[string]int),
		releaseCount: make(map[string]int),
	}
}

func (c *wave37DispatchLeaseCoord) IsEnabled() bool                           { return c.enabled }
func (c *wave37DispatchLeaseCoord) SelfHostID() string                        { return c.selfHostID }
func (c *wave37DispatchLeaseCoord) SelfHostName() string                      { return "Host-" + c.selfHostID }
func (c *wave37DispatchLeaseCoord) SpaceID() string                           { return "space-wave37" }
func (c *wave37DispatchLeaseCoord) Status(context.Context) *domain.SyncStatus { return nil }
func (c *wave37DispatchLeaseCoord) IsLeaseHeldBySelf(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	tok := c.activeLeases[name]
	return tok != nil && tok.OwnerHostID == c.selfHostID
}
func (c *wave37DispatchLeaseCoord) PublishTaskRun(context.Context, domain.TaskRunProjection) error {
	return nil
}
func (c *wave37DispatchLeaseCoord) UploadWorkspaceDelta(context.Context, string) (string, string, string, error) {
	return "", "", "", nil
}
func (c *wave37DispatchLeaseCoord) HandoffTaskToLocal(context.Context, string) (string, string, error) {
	return "", "", nil
}
func (c *wave37DispatchLeaseCoord) IngestHotOps(context.Context, []domain.SyncOp) (int, error) {
	return 0, nil
}
func (c *wave37DispatchLeaseCoord) NotifyLocalWrite()                     {}
func (c *wave37DispatchLeaseCoord) FlushPendingOps(context.Context) error { return nil }
func (c *wave37DispatchLeaseCoord) OnSystemWake(context.Context)          {}

func (c *wave37DispatchLeaseCoord) AcquireLease(_ context.Context, logicalName, owner string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	c.mu.Lock()
	tok := &domain.SyncLeaseToken{
		LogicalName: logicalName,
		OwnerHostID: c.selfHostID,
		ExpiresAtMs: time.Now().Add(ttl).UnixMilli(),
	}
	c.activeLeases[logicalName] = tok
	c.acquireCount[logicalName]++
	hook := c.onAcquire
	c.mu.Unlock()
	if hook != nil {
		hook(logicalName, owner)
	}
	return tok, true, nil
}

func (c *wave37DispatchLeaseCoord) RenewLease(_ context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	if tok != nil {
		tok.ExpiresAtMs = time.Now().Add(ttl).UnixMilli()
	}
	return nil
}

func (c *wave37DispatchLeaseCoord) ReleaseLease(ctx context.Context, tok *domain.SyncLeaseToken) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		c.lastReleaseCtxErr = ctx.Err()
	}
	if tok == nil {
		return nil
	}
	c.releaseCount[tok.LogicalName]++
	if cur := c.activeLeases[tok.LogicalName]; cur == tok {
		delete(c.activeLeases, tok.LogicalName)
	}
	return nil
}

func (c *wave37DispatchLeaseCoord) activeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.activeLeases)
}

func (c *wave37DispatchLeaseCoord) isActive(logicalName string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeLeases[logicalName] != nil
}

func (c *wave37DispatchLeaseCoord) releasesOf(logicalName string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.releaseCount[logicalName]
}

func newWave37DispatchScheduler(t *testing.T, coord *wave37DispatchLeaseCoord) (*Scheduler, *store.Store, *atomic.Int32) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := agents.NewRegistry()
	runner := &mockRunner{id: domain.StationClaude}
	reg.Register(runner)

	var stateChanged atomic.Int32
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, &mockNotifier{}, func(ev string, _ any) {
		if ev == "state:changed" {
			stateChanged.Add(1)
		}
	})
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: true, EffectivePath: "claude"},
	}
	sched.mu.Unlock()
	if coord != nil {
		sched.SetSyncCoordinator(coord)
	}
	return sched, st, &stateChanged
}

func TestWave37DispatchMissingTaskReleasesPreAcquiredLeases(t *testing.T) {
	t.Run("single_task_missing_on_update_releases_lease", func(t *testing.T) {
		ctx := context.Background()
		coord := newWave37DispatchLeaseCoord("host-A")
		sched, st, stateChanged := newWave37DispatchScheduler(t, coord)

		now := time.Now().UTC()
		t1 := domain.Task{
			ID:        "w37-missing-1",
			Source:    domain.SourceLocal,
			Title:     "即将被并发删除的任务",
			Status:    domain.StatusInbox,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := st.SaveTask(ctx, t1); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}
		lease1 := "task:" + store.ComputeTaskSyncKey(t1)

		// Delete t1 right after AcquireLease succeeds (simulating concurrent deletion before UpdateTask).
		coord.onAcquire = func(logicalName, _ string) {
			if logicalName == lease1 {
				_, _, _ = st.DeleteTask(ctx, t1.ID, false, nil)
			}
		}

		got, err := sched.Dispatch(ctx, domain.DispatchRequest{
			TaskIDs:    []string{t1.ID},
			StationID:  domain.StationClaude,
			IsCodeTask: false,
		})
		if err == nil || !strings.Contains(err.Error(), "任务不存在") {
			t.Fatalf("expected missing-task error, got task=%v err=%v", got, err)
		}
		if coord.activeCount() != 0 {
			t.Fatalf("expected zero active leases after missing-task failure, got %d", coord.activeCount())
		}
		if coord.releasesOf(lease1) != 1 {
			t.Fatalf("expected lease %s released once, got %d", lease1, coord.releasesOf(lease1))
		}
		sched.mu.Lock()
		_, stillTracked := sched.taskLeases[t1.ID]
		sched.mu.Unlock()
		if stillTracked {
			t.Fatalf("expected sched.taskLeases[%s] deleted", t1.ID)
		}
		if stateChanged.Load() != 0 {
			t.Fatalf("expected no state:changed when zero tasks committed, got %d", stateChanged.Load())
		}
		if !sched.dispatchMu.TryLock() {
			t.Fatalf("expected dispatchMu unlocked after Dispatch error return")
		}
		sched.dispatchMu.Unlock()
	})

	t.Run("split_first_task_missing_releases_all_preacquired_leases", func(t *testing.T) {
		ctx := context.Background()
		coord := newWave37DispatchLeaseCoord("host-A")
		sched, st, stateChanged := newWave37DispatchScheduler(t, coord)

		now := time.Now().UTC()
		t1 := domain.Task{ID: "w37-m-1", Source: domain.SourceLocal, Title: "任务1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		t2 := domain.Task{ID: "w37-m-2", Source: domain.SourceLocal, Title: "任务2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		for _, task := range []domain.Task{t1, t2} {
			if err := st.SaveTask(ctx, task); err != nil {
				t.Fatalf("SaveTask(%s): %v", task.ID, err)
			}
		}
		lease1 := "task:" + store.ComputeTaskSyncKey(t1)
		lease2 := "task:" + store.ComputeTaskSyncKey(t2)

		// Delete t1 after both leases are acquired so UpdateTask fails on i=0 with zero committed tasks.
		coord.onAcquire = func(logicalName, _ string) {
			if logicalName == lease2 {
				_, _, _ = st.DeleteTask(ctx, t1.ID, false, nil)
			}
		}

		_, err := sched.Dispatch(ctx, domain.DispatchRequest{
			TaskIDs:    []string{t1.ID, t2.ID},
			StationID:  domain.StationClaude,
			Strategy:   "split",
			IsCodeTask: false,
		})
		if err == nil || !strings.Contains(err.Error(), "任务不存在") {
			t.Fatalf("expected missing-task error, got %v", err)
		}
		if coord.activeCount() != 0 {
			t.Fatalf("expected zero leaked leases, got %d", coord.activeCount())
		}
		if coord.releasesOf(lease1) != 1 || coord.releasesOf(lease2) != 1 {
			t.Fatalf("expected both leases released once, got l1=%d l2=%d", coord.releasesOf(lease1), coord.releasesOf(lease2))
		}
		if stateChanged.Load() != 0 {
			t.Fatalf("expected no state:changed when zero tasks committed, got %d", stateChanged.Load())
		}
	})
}

func TestWave37DispatchSplitPartialFailureLeaseSafety(t *testing.T) {
	t.Run("task1_commits_and_runs_task2_update_error_releases_only_task2", func(t *testing.T) {
		ctx := context.Background()
		coord := newWave37DispatchLeaseCoord("host-A")
		sched, st, stateChanged := newWave37DispatchScheduler(t, coord)

		cfg := domain.DefaultSettings()
		cfg.MaxConcurrency = 2
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		now := time.Now().UTC()
		t1 := domain.Task{ID: "w37-split-1", Source: domain.SourceLocal, Title: "拆分任务1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		t2 := domain.Task{ID: "w37-split-2", Source: domain.SourceLocal, Title: "拆分任务2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		for _, task := range []domain.Task{t1, t2} {
			if err := st.SaveTask(ctx, task); err != nil {
				t.Fatalf("SaveTask(%s): %v", task.ID, err)
			}
		}
		lease1 := "task:" + store.ComputeTaskSyncKey(t1)
		lease2 := "task:" + store.ComputeTaskSyncKey(t2)

		// Concurrently archive t2 right after its lease is acquired so t1 commits and t2 fails UpdateTask.
		coord.onAcquire = func(logicalName, _ string) {
			if logicalName == lease2 {
				_, _ = st.UpdateTask(ctx, t2.ID, func(cur *domain.Task) (bool, error) {
					cur.Status = domain.StatusArchived
					return true, nil
				})
			}
		}

		_, err := sched.Dispatch(ctx, domain.DispatchRequest{
			TaskIDs:    []string{t1.ID, t2.ID},
			StationID:  domain.StationClaude,
			Strategy:   "split",
			IsCodeTask: false,
		})
		if err == nil {
			t.Fatalf("expected error from split Dispatch when task2 fails UpdateTask")
		}

		// Task 2's uncommitted lease MUST be released immediately.
		if coord.isActive(lease2) || coord.releasesOf(lease2) != 1 {
			t.Fatalf("expected task2 lease released immediately (active=%v releases=%d)", coord.isActive(lease2), coord.releasesOf(lease2))
		}
		sched.mu.Lock()
		_, t2Tracked := sched.taskLeases[t2.ID]
		t1Tok := sched.taskLeases[t1.ID]
		sched.mu.Unlock()
		if t2Tracked {
			t.Fatalf("expected task2 removed from sched.taskLeases")
		}

		// Task 1 committed and was promoted to StatusRunning; its active lease MUST remain intact!
		got1, gErr := st.GetTask(ctx, t1.ID)
		if gErr != nil || got1 == nil {
			t.Fatalf("GetTask(t1): %v", gErr)
		}
		if got1.Status != domain.StatusRunning {
			t.Fatalf("expected committed task1 promoted to StatusRunning, got %s", got1.Status)
		}
		if !coord.isActive(lease1) || coord.releasesOf(lease1) != 0 || t1Tok == nil {
			t.Fatalf("expected running task1 lease preserved (active=%v releases=%d tracked=%v)", coord.isActive(lease1), coord.releasesOf(lease1), t1Tok != nil)
		}
		if stateChanged.Load() < 1 {
			t.Fatalf("expected state:changed emitted after partial commit promotion, got %d", stateChanged.Load())
		}
		if !sched.dispatchMu.TryLock() {
			t.Fatalf("expected dispatchMu unlocked after partial failure")
		}
		sched.dispatchMu.Unlock()
		// Clean up heartbeat goroutine for running task1.
		sched.releaseTaskLease(ctx, t1.ID)
	})

	t.Run("task1_commits_and_runs_task2_missing_nil_releases_only_task2", func(t *testing.T) {
		ctx := context.Background()
		coord := newWave37DispatchLeaseCoord("host-A")
		sched, st, stateChanged := newWave37DispatchScheduler(t, coord)

		cfg := domain.DefaultSettings()
		cfg.MaxConcurrency = 2
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		now := time.Now().UTC()
		t1 := domain.Task{ID: "w37-nil-1", Source: domain.SourceLocal, Title: "保留任务1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		t2 := domain.Task{ID: "w37-nil-2", Source: domain.SourceLocal, Title: "被删任务2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		for _, task := range []domain.Task{t1, t2} {
			if err := st.SaveTask(ctx, task); err != nil {
				t.Fatalf("SaveTask(%s): %v", task.ID, err)
			}
		}
		lease1 := "task:" + store.ComputeTaskSyncKey(t1)
		lease2 := "task:" + store.ComputeTaskSyncKey(t2)

		coord.onAcquire = func(logicalName, _ string) {
			if logicalName == lease2 {
				_, _, _ = st.DeleteTask(ctx, t2.ID, false, nil)
			}
		}

		_, err := sched.Dispatch(ctx, domain.DispatchRequest{
			TaskIDs:    []string{t1.ID, t2.ID},
			StationID:  domain.StationClaude,
			Strategy:   "split",
			IsCodeTask: false,
		})
		if err == nil || !strings.Contains(err.Error(), "任务不存在") {
			t.Fatalf("expected missing-task error for task2, got %v", err)
		}
		if coord.isActive(lease2) || coord.releasesOf(lease2) != 1 {
			t.Fatalf("expected task2 lease released immediately (active=%v releases=%d)", coord.isActive(lease2), coord.releasesOf(lease2))
		}
		got1, gErr := st.GetTask(ctx, t1.ID)
		if gErr != nil || got1 == nil || got1.Status != domain.StatusRunning {
			t.Fatalf("expected task1 promoted to StatusRunning, got %+v err=%v", got1, gErr)
		}
		if !coord.isActive(lease1) || coord.releasesOf(lease1) != 0 {
			t.Fatalf("expected running task1 lease preserved (active=%v releases=%d)", coord.isActive(lease1), coord.releasesOf(lease1))
		}
		if stateChanged.Load() < 1 {
			t.Fatalf("expected state:changed emitted after partial commit, got %d", stateChanged.Load())
		}
		sched.releaseTaskLease(ctx, t1.ID)
	})

	t.Run("task1_stays_queued_when_slots_full_releases_both_preflight_leases", func(t *testing.T) {
		ctx := context.Background()
		coord := newWave37DispatchLeaseCoord("host-A")
		sched, st, stateChanged := newWave37DispatchScheduler(t, coord)

		cfg := domain.DefaultSettings()
		cfg.MaxConcurrency = 1
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		now := time.Now().UTC()
		busy := domain.Task{
			ID:          "w37-busy-slot",
			Source:      domain.SourceLocal,
			Title:       "占满槽位的运行任务",
			Status:      domain.StatusRunning,
			OwnerHostID: "host-A",
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		t1 := domain.Task{ID: "w37-q-1", Source: domain.SourceLocal, Title: "排队任务1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		t2 := domain.Task{ID: "w37-q-2", Source: domain.SourceLocal, Title: "失败任务2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		for _, task := range []domain.Task{busy, t1, t2} {
			if err := st.SaveTask(ctx, task); err != nil {
				t.Fatalf("SaveTask(%s): %v", task.ID, err)
			}
		}
		lease1 := "task:" + store.ComputeTaskSyncKey(t1)
		lease2 := "task:" + store.ComputeTaskSyncKey(t2)

		coord.onAcquire = func(logicalName, _ string) {
			if logicalName == lease2 {
				_, _ = st.UpdateTask(ctx, t2.ID, func(cur *domain.Task) (bool, error) {
					cur.Status = domain.StatusDone
					return true, nil
				})
			}
		}

		_, err := sched.Dispatch(ctx, domain.DispatchRequest{
			TaskIDs:    []string{t1.ID, t2.ID},
			StationID:  domain.StationClaude,
			Strategy:   "split",
			IsCodeTask: false,
		})
		if err == nil {
			t.Fatalf("expected error from split Dispatch when task2 is already done")
		}

		got1, gErr := st.GetTask(ctx, t1.ID)
		if gErr != nil || got1 == nil || got1.Status != domain.StatusQueued {
			t.Fatalf("expected committed task1 to remain StatusQueued when slots full, got %+v err=%v", got1, gErr)
		}
		if coord.activeCount() != 0 {
			t.Fatalf("expected zero orphaned leases when task1 stayed queued and task2 failed, got %d", coord.activeCount())
		}
		if coord.releasesOf(lease1) != 1 || coord.releasesOf(lease2) != 1 {
			t.Fatalf("expected both leases released once, got l1=%d l2=%d", coord.releasesOf(lease1), coord.releasesOf(lease2))
		}
		if stateChanged.Load() < 1 {
			t.Fatalf("expected state:changed emitted after partial commit, got %d", stateChanged.Load())
		}
	})

	t.Run("canceled_context_still_releases_leases_with_detached_ctx", func(t *testing.T) {
		baseCtx := context.Background()
		coord := newWave37DispatchLeaseCoord("host-A")
		sched, st, _ := newWave37DispatchScheduler(t, coord)

		now := time.Now().UTC()
		t1 := domain.Task{ID: "w37-ctx-1", Source: domain.SourceLocal, Title: "取消上下文任务", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
		if err := st.SaveTask(baseCtx, t1); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}
		lease1 := "task:" + store.ComputeTaskSyncKey(t1)

		dCtx, dCancel := context.WithCancel(baseCtx)
		defer dCancel()
		coord.onAcquire = func(logicalName, _ string) {
			if logicalName == lease1 {
				dCancel()
			}
		}

		_, err := sched.Dispatch(dCtx, domain.DispatchRequest{
			TaskIDs:    []string{t1.ID},
			StationID:  domain.StationClaude,
			IsCodeTask: false,
		})
		if err == nil {
			t.Fatalf("expected Dispatch to fail after context cancellation")
		}
		if coord.activeCount() != 0 || coord.releasesOf(lease1) != 1 {
			t.Fatalf("expected lease released despite canceled ctx (active=%d releases=%d)", coord.activeCount(), coord.releasesOf(lease1))
		}
		coord.mu.Lock()
		relCtxErr := coord.lastReleaseCtxErr
		coord.mu.Unlock()
		if relCtxErr != nil {
			t.Fatalf("expected ReleaseLease to receive detached live ctx, got err=%v", relCtxErr)
		}
	})
}
