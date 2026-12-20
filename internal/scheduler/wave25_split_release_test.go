package scheduler

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

type wave25LeaseCoord struct {
	mu sync.Mutex

	enabled    bool
	selfHostID string

	acquireWon  bool
	acquireErr  error
	lastAcquire string

	renewDelay          time.Duration
	renewBlockUntilDone bool
	renewEntered        chan struct{}
	renewEnteredOnce    sync.Once

	renewCalls         atomic.Int32
	renewAfterRelease  atomic.Int32
	released           atomic.Bool
	lastRenewedExpires atomic.Int64
	releasedExpires    atomic.Int64
	releaseCalled      chan struct{}
	releaseCalledOnce  sync.Once
}

func newWave25LeaseCoord(selfHostID string) *wave25LeaseCoord {
	return &wave25LeaseCoord{
		enabled:       true,
		selfHostID:    selfHostID,
		acquireWon:    true,
		renewEntered:  make(chan struct{}),
		releaseCalled: make(chan struct{}),
	}
}

func (c *wave25LeaseCoord) IsEnabled() bool                           { return c.enabled }
func (c *wave25LeaseCoord) SelfHostID() string                        { return c.selfHostID }
func (c *wave25LeaseCoord) SelfHostName() string                      { return "Host-" + c.selfHostID }
func (c *wave25LeaseCoord) SpaceID() string                           { return "space-wave25" }
func (c *wave25LeaseCoord) Status(context.Context) *domain.SyncStatus { return nil }
func (c *wave25LeaseCoord) IsLeaseHeldBySelf(string) bool             { return true }
func (c *wave25LeaseCoord) PublishTaskRun(context.Context, domain.TaskRunProjection) error {
	return nil
}
func (c *wave25LeaseCoord) UploadWorkspaceDelta(context.Context, string) (string, string, string, error) {
	return "", "", "", nil
}
func (c *wave25LeaseCoord) HandoffTaskToLocal(context.Context, string) (string, string, error) {
	return "", "", nil
}
func (c *wave25LeaseCoord) IngestHotOps(context.Context, []domain.SyncOp) (int, error) { return 0, nil }
func (c *wave25LeaseCoord) NotifyLocalWrite()                                          {}
func (c *wave25LeaseCoord) FlushPendingOps(context.Context) error                      { return nil }
func (c *wave25LeaseCoord) OnSystemWake(context.Context)                               {}

func (c *wave25LeaseCoord) AcquireLease(_ context.Context, logicalName, _ string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	c.mu.Lock()
	c.lastAcquire = logicalName
	won := c.acquireWon
	err := c.acquireErr
	c.mu.Unlock()
	if err != nil || !won {
		return nil, won, err
	}
	exp := time.Now().Add(ttl).UnixMilli()
	c.lastRenewedExpires.Store(exp)
	return &domain.SyncLeaseToken{
		LogicalName: logicalName,
		OwnerHostID: c.selfHostID,
		ExpiresAtMs: exp,
	}, true, nil
}

func (c *wave25LeaseCoord) RenewLease(ctx context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	c.renewEnteredOnce.Do(func() { close(c.renewEntered) })
	if c.released.Load() {
		c.renewAfterRelease.Add(1)
	}
	if c.renewBlockUntilDone {
		<-ctx.Done()
		if c.released.Load() {
			c.renewAfterRelease.Add(1)
		}
		return ctx.Err()
	}
	if c.renewDelay > 0 {
		select {
		case <-time.After(c.renewDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if c.released.Load() {
		c.renewAfterRelease.Add(1)
	}
	n := c.renewCalls.Add(1)
	nextExp := time.Now().Add(ttl).UnixMilli() + int64(n)*1000
	if tok != nil {
		tok.ExpiresAtMs = nextExp
	}
	c.lastRenewedExpires.Store(nextExp)
	return nil
}

func (c *wave25LeaseCoord) ReleaseLease(_ context.Context, tok *domain.SyncLeaseToken) error {
	c.released.Store(true)
	if tok != nil {
		c.releasedExpires.Store(tok.ExpiresAtMs)
	}
	c.releaseCalledOnce.Do(func() { close(c.releaseCalled) })
	return nil
}

func TestWave25SplitWorkerLeaseRenewStopBeforeReleaseNoRace(t *testing.T) {
	t.Run("NormalCompletionCopiesRenewedTokenAndStopsBeforeRelease", func(t *testing.T) {
		sched, st, _ := intelTestNewScheduler(t)
		ctx := context.Background()

		coord := newWave25LeaseCoord("host-split-1")
		sched.SetSyncCoordinator(coord)
		sched.splitQueue.leaseRenewInterval = 2 * time.Millisecond

		taskID := "task_wave25_split_lease"
		if err := st.SaveTask(ctx, domain.Task{
			ID:         taskID,
			ExternalID: taskID,
			Title:      "Wave25 split lease renewal",
			Source:     domain.SourceLocal,
			Status:     domain.StatusInbox,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}

		sched.splitQueue.proposalFn = func(runCtx context.Context, tid string, _ domain.SplitProposalOptions, _ func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
			deadline := time.Now().Add(2 * time.Second)
			for coord.renewCalls.Load() < 3 && time.Now().Before(deadline) {
				select {
				case <-runCtx.Done():
					return domain.SubtaskSplitProposal{}, runCtx.Err()
				case <-time.After(2 * time.Millisecond):
				}
			}
			return domain.SubtaskSplitProposal{
				TaskID: tid,
				Mode:   "requirement",
				Engine: "test-ai",
				Items:  []domain.SubtaskSplitItem{{Title: "subtask-1", Role: "backend_self", OwnerScope: "self"}},
			}, nil
		}

		if _, err := sched.BatchStartSplitJobs(ctx, []string{taskID}, domain.SplitProposalOptions{UseAI: true}); err != nil {
			t.Fatalf("BatchStartSplitJobs: %v", err)
		}

		select {
		case <-coord.releaseCalled:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for split job lease release")
		}
		// Give any stray goroutine time to fire if stopRenew/renewDone were broken.
		time.Sleep(25 * time.Millisecond)

		if got := coord.renewCalls.Load(); got < 3 {
			t.Fatalf("expected at least 3 lease renewals, got %d", got)
		}
		if got := coord.renewAfterRelease.Load(); got != 0 {
			t.Fatalf("expected 0 post-release renewals, got %d", got)
		}
		if coord.releasedExpires.Load() != coord.lastRenewedExpires.Load() {
			t.Fatalf("expected ReleaseLease to receive latest renewed token ExpiresAtMs=%d, got %d",
				coord.lastRenewedExpires.Load(), coord.releasedExpires.Load())
		}
	})

	t.Run("CancelWaitsForInFlightRenewBeforeRelease", func(t *testing.T) {
		sched, st, _ := intelTestNewScheduler(t)
		ctx := context.Background()

		coord := newWave25LeaseCoord("host-split-2")
		coord.renewBlockUntilDone = true
		sched.SetSyncCoordinator(coord)
		sched.splitQueue.leaseRenewInterval = 2 * time.Millisecond

		taskID := "task_wave25_split_cancel"
		if err := st.SaveTask(ctx, domain.Task{
			ID:         taskID,
			ExternalID: taskID,
			Title:      "Wave25 split cancel waits for renew",
			Source:     domain.SourceLocal,
			Status:     domain.StatusInbox,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}

		sched.splitQueue.proposalFn = func(runCtx context.Context, _ string, _ domain.SplitProposalOptions, _ func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
			<-runCtx.Done()
			return domain.SubtaskSplitProposal{}, runCtx.Err()
		}

		if _, err := sched.BatchStartSplitJobs(ctx, []string{taskID}, domain.SplitProposalOptions{UseAI: true}); err != nil {
			t.Fatalf("BatchStartSplitJobs: %v", err)
		}

		select {
		case <-coord.renewEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for in-flight RenewLease")
		}

		sched.CancelSplitJob(taskID)

		select {
		case <-coord.releaseCalled:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for ReleaseLease after cancel")
		}
		if got := coord.renewAfterRelease.Load(); got != 0 {
			t.Fatalf("expected ReleaseLease strictly after in-flight RenewLease exited, got renewAfterRelease=%d", got)
		}
	})
}

func TestWave25StageTaskReleaseClearsRefiningOnLeaseFailureOrContention(t *testing.T) {
	cases := []struct {
		name       string
		acquireWon bool
		acquireErr error
	}{
		{name: "PeerContention", acquireWon: false, acquireErr: nil},
		{name: "LeaseError", acquireWon: false, acquireErr: errors.New("sync lease rpc timeout")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sched, st, emitCount := intelTestNewScheduler(t)
			ctx := context.Background()

			// Enable Helper AI so StageTaskRelease sets Refining = true before acquiring lease.
			if _, err := st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
				cur.PolishBaseURL = "http://127.0.0.1:11434/v1"
				cur.PolishAPIKey = "test-key"
				return nil
			}); err != nil {
				t.Fatalf("UpdateSettings: %v", err)
			}

			coord := newWave25LeaseCoord("host-rel-1")
			coord.acquireWon = tc.acquireWon
			coord.acquireErr = tc.acquireErr
			sched.SetSyncCoordinator(coord)

			now := time.Now().UTC()
			taskID := "task_wave25_stage_" + tc.name
			task := domain.Task{
				ID:         taskID,
				ExternalID: taskID,
				Title:      "待发生产任务-" + tc.name,
				Source:     domain.SourceLocal,
				Status:     domain.StatusDone,
				Summary:    "已完成联调并验证通过，准备发生产。",
				CreatedAt:  now,
				UpdatedAt:  now,
			}
			if err := st.SaveTask(ctx, task); err != nil {
				t.Fatalf("SaveTask: %v", err)
			}

			rec, err := sched.StageTaskRelease(ctx, taskID, domain.ReleaseStagePendingProd, "v2.5.0", "", false)
			if err != nil {
				t.Fatalf("StageTaskRelease: %v", err)
			}
			if rec == nil {
				t.Fatalf("expected non-nil ReleaseRecord")
			}
			if rec.Refining {
				t.Fatalf("expected returned ReleaseRecord.Refining=false when AcquireLease fails/contends")
			}
			wantLease := "release_run:stage:" + store.ComputeTaskSyncKey(task)
			coord.mu.Lock()
			gotLease := coord.lastAcquire
			coord.mu.Unlock()
			if gotLease != wantLease {
				t.Fatalf("expected AcquireLease on %q, got %q", wantLease, gotLease)
			}

			got, err := st.GetTask(ctx, taskID)
			if err != nil || got == nil || got.Release == nil {
				t.Fatalf("GetTask: err=%v task=%+v", err, got)
			}
			if got.Release.Refining {
				t.Fatalf("expected persisted Release.Refining=false when AcquireLease fails/contends")
			}
			if *emitCount < 2 {
				t.Fatalf("expected state:changed emitted for both stage and Refining clear, got %d", *emitCount)
			}
		})
	}
}

func TestWave25PopulateAndRefineClearsRefiningOnErrorOrCancel(t *testing.T) {
	t.Run("CanceledContextClearsRefiningViaFreshContext", func(t *testing.T) {
		sched, st, emitCount := intelTestNewScheduler(t)
		ctx := context.Background()
		now := time.Now().UTC()
		taskID := "task_wave25_pop_cancel"

		if err := st.SaveTask(ctx, domain.Task{
			ID:         taskID,
			ExternalID: taskID,
			Title:      "快速提测取消上下文清理 Refining",
			Source:     domain.SourceLocal,
			Status:     domain.StatusDone,
			Summary:    "已提交 MR",
			Release: &domain.ReleaseRecord{
				Stage:     domain.ReleaseStagePendingProd,
				Refining:  true,
				UpdatedAt: now,
			},
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}

		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()

		sched.populateAndRefineReleaseManifestWithCtx(canceledCtx, taskID)

		got, err := st.GetTask(ctx, taskID)
		if err != nil || got == nil || got.Release == nil {
			t.Fatalf("GetTask: err=%v task=%+v", err, got)
		}
		if got.Release.Refining {
			t.Fatalf("expected populateAndRefineReleaseManifestWithCtx defer to clear Refining on canceled ctx")
		}
		if *emitCount == 0 {
			t.Fatalf("expected state:changed emitted when clearing Refining")
		}
	})

	t.Run("UserEditedEarlyReturnClearsStuckRefining", func(t *testing.T) {
		sched, st, emitCount := intelTestNewScheduler(t)
		ctx := context.Background()
		now := time.Now().UTC()
		taskID := "task_wave25_pop_user_edited"

		if err := st.SaveTask(ctx, domain.Task{
			ID:         taskID,
			ExternalID: taskID,
			Title:      "用户并发编辑后清理 Refining",
			Source:     domain.SourceLocal,
			Status:     domain.StatusDone,
			Summary:    "已手工维护发布清单",
			Release: &domain.ReleaseRecord{
				Stage:      domain.ReleaseStagePendingProd,
				UserEdited: true,
				Refining:   true,
				UpdatedAt:  now,
			},
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}

		sched.populateAndRefineReleaseManifestAsync(taskID)

		got, err := st.GetTask(ctx, taskID)
		if err != nil || got == nil || got.Release == nil {
			t.Fatalf("GetTask: err=%v task=%+v", err, got)
		}
		if got.Release.Refining {
			t.Fatalf("expected populateAndRefineReleaseManifestAsync defer to clear Refining on UserEdited early return")
		}
		if !got.Release.UserEdited {
			t.Fatalf("expected UserEdited flag preserved")
		}
		if *emitCount == 0 {
			t.Fatalf("expected state:changed emitted when clearing Refining")
		}
	})
}
