package scheduler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type slowLeaseReleaseCoord struct {
	*mockSyncCoord
	releaseDelay   time.Duration
	releaseStarted chan struct{}
	releaseCount   atomic.Int32
}

func (c *slowLeaseReleaseCoord) ReleaseLease(ctx context.Context, tok *domain.SyncLeaseToken) error {
	c.releaseCount.Add(1)
	if c.releaseStarted != nil {
		select {
		case c.releaseStarted <- struct{}{}:
		default:
		}
	}
	if c.releaseDelay > 0 {
		t := time.NewTimer(c.releaseDelay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return c.mockSyncCoord.ReleaseLease(ctx, tok)
}

type blockingWritebackAdapter struct {
	started chan struct{}
	release chan struct{}
}

func (a *blockingWritebackAdapter) ID() string   { return "yunxiao" }
func (a *blockingWritebackAdapter) Name() string { return "云效" }
func (a *blockingWritebackAdapter) FetchOpen(context.Context, domain.AppSettings) (sources.FetchResult, error) {
	return sources.FetchResult{}, nil
}
func (a *blockingWritebackAdapter) Writeback(ctx context.Context, cfg domain.AppSettings, task domain.Task, note string) (string, error) {
	_, _, hint, err := a.WritebackWithStatus(ctx, cfg, task, note, "", "")
	return hint, err
}
func (a *blockingWritebackAdapter) WritebackWithStatus(ctx context.Context, _ domain.AppSettings, _ domain.Task, _, sid, sname string) (string, string, string, error) {
	if a.started != nil {
		select {
		case a.started <- struct{}{}:
		default:
		}
	}
	if a.release != nil {
		select {
		case <-ctx.Done():
			return "", "", "", ctx.Err()
		case <-a.release:
		}
	}
	return sid, sname, "", nil
}
func (a *blockingWritebackAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, task domain.Task) (domain.Task, error) {
	return task, nil
}
func (a *blockingWritebackAdapter) UpdateRemoteTask(context.Context, domain.AppSettings, domain.Task) error {
	return nil
}

func TestEditTaskReviewTaskToDoneAndInbox(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, nil, sources.NewSyncer(st), nil, nil, nil)

	dtReview := domain.Task{
		ID:             "dt_review_done",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "dingtalk:cidTest:msg1",
		Title:          "排查保存问题",
		Status:         domain.StatusReview,
		SourceStatus:   "未完成",
		SourceStatusID: "undone",
		StationID:      domain.StationOrca,
		Phase:          "待验收",
		CreatedAt:      time.Now().UTC(),
		UpdatedAt:      time.Now().UTC(),
	}
	dtReviewBack := domain.Task{
		ID:             "dt_review_inbox",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "dingtalk:cidTest:msg2",
		Title:          "退回待派发测试",
		Status:         domain.StatusReview,
		SourceStatus:   "未完成",
		SourceStatusID: "undone",
		CreatedAt:      time.Now().UTC(),
		UpdatedAt:      time.Now().UTC(),
	}
	if err := st.SaveTask(ctx, dtReview); err != nil {
		t.Fatalf("SaveTask dtReview: %v", err)
	}
	if err := st.SaveTask(ctx, dtReviewBack); err != nil {
		t.Fatalf("SaveTask dtReviewBack: %v", err)
	}

	watchCancelled := atomic.Bool{}
	sched.registerAdoptedWatcher(dtReview.ID, "run-adopt-1", func() {
		watchCancelled.Store(true)
	})

	updated, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID:              dtReview.ID,
		Title:               dtReview.Title,
		StatusID:            "done",
		StatusName:          "已完成",
		PreserveOmittedBody: true,
		Lean:                true,
	})
	if err != nil {
		t.Fatalf("EditTask(done): %v", err)
	}
	if updated.Status != domain.StatusDone {
		t.Fatalf("expected StatusDone, got %s", updated.Status)
	}
	if updated.EndedFrom != domain.StatusReview {
		t.Fatalf("expected EndedFrom=review, got %s", updated.EndedFrom)
	}
	if updated.Phase != "已完成" {
		t.Fatalf("expected Phase=已完成, got %q", updated.Phase)
	}
	if updated.CompletedAt == nil {
		t.Fatalf("expected CompletedAt to be set")
	}
	if !watchCancelled.Load() {
		t.Fatalf("expected EditTask(done) to cancel active adopted watcher")
	}

	reverted, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID:              dtReviewBack.ID,
		Title:               dtReviewBack.Title,
		StatusID:            "inbox",
		StatusName:          "待派发",
		PreserveOmittedBody: true,
		Lean:                true,
	})
	if err != nil {
		t.Fatalf("EditTask(inbox): %v", err)
	}
	if reverted.Status != domain.StatusInbox {
		t.Fatalf("expected pure DingTalk review task to revert to StatusInbox, got %s", reverted.Status)
	}
}

func TestReviewAcceptPerTaskLockAndAsyncLeaseRelease(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg, _ := st.LoadSettings(ctx)
	cfg.YunxiaoEndpoint = "http://127.0.0.1:9999/mcp"
	cfg.YunxiaoToken = "tok"
	cfg.YunxiaoTwoWaySync = true
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	wbStarted := make(chan struct{}, 1)
	wbRelease := make(chan struct{})
	adapter := &blockingWritebackAdapter{started: wbStarted, release: wbRelease}
	syncer := sources.NewSyncer(st, adapter)
	sched := New(st, nil, syncer, nil, nil, nil)

	leaseStarted := make(chan struct{}, 2)
	coord := &slowLeaseReleaseCoord{
		mockSyncCoord:  newMockSyncCoord("host-self", "Self"),
		releaseDelay:   1500 * time.Millisecond,
		releaseStarted: leaseStarted,
	}
	sched.SetSyncCoordinator(coord)

	taskA := domain.Task{
		ID:          "yx_slow_accept",
		Source:      domain.SourceYunxiao,
		ExternalID:  "wi-1001",
		SourceOrgID: "org-1",
		Title:       "云效慢回写任务",
		Status:      domain.StatusReview,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	taskB := domain.Task{
		ID:         "dt_fast_accept",
		Source:     domain.SourceDingTalkDida,
		ExternalID: "dingtalk:cidFast:msgFast",
		Title:      "本地钉钉快速验收任务",
		Status:     domain.StatusReview,
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
	}
	if err := st.SaveTask(ctx, taskA); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}
	if err := st.SaveTask(ctx, taskB); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}

	// Simulate task B holding a distributed lease whose Relay release takes 1.5s.
	sched.mu.Lock()
	sched.taskLeases[taskB.ID] = &domain.SyncLeaseToken{LogicalName: "task:" + taskB.ID, ClaimID: "claim-b"}
	sched.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = sched.ReviewAcceptWithSubtaskStatuses(ctx, taskA.ID, true, "done", "100014", "已完成", nil, false, nil)
	}()

	select {
	case <-wbStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Task A writeback to start")
	}

	// While Task A is blocked in slow Yunxiao writeback, accepting Task B (even with a 1.5s slow lease release)
	// must complete almost immediately (<500ms) instead of blocking behind Task A or waiting on Relay lease release.
	startB := time.Now()
	if _, err := sched.ReviewAcceptWithSubtaskStatuses(ctx, taskB.ID, true, "", "", "", nil, false, nil); err != nil {
		t.Fatalf("ReviewAccept Task B: %v", err)
	}
	elapsedB := time.Since(startB)
	if elapsedB > 500*time.Millisecond {
		t.Fatalf("expected Task B ReviewAccept to finish quickly without blocking on Task A or slow lease release, took %v", elapsedB)
	}

	// Verify async lease release actually fired in the background.
	select {
	case <-leaseStarted:
	case <-time.After(1 * time.Second):
		t.Fatalf("expected async ReleaseLease to be invoked in background")
	}

	close(wbRelease)
	wg.Wait()
}
