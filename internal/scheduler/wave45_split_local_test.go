package scheduler

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func newWave45SplitTestScheduler(t *testing.T) (*Scheduler, *store.Store, *atomic.Int32) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var stateChanged atomic.Int32
	sched := New(st, probe.New(), sources.NewSyncer(st, intelNoopAdapter{}), agents.NewRegistry(), nil, func(ev string, _ any) {
		if ev == "state:changed" {
			stateChanged.Add(1)
		}
	})
	return sched, st, &stateChanged
}

func TestWave45SplitApplyLocalOnlyCancelLocksDoneAndEmitsStateChanged(t *testing.T) {
	sched, st, stateChanged := newWave45SplitTestScheduler(t)
	ctx := context.Background()

	taskID := "task_w45_local_cancel"
	if err := st.SaveTask(ctx, domain.Task{
		ID:         taskID,
		ExternalID: taskID,
		Title:      "本地子任务取消建单防重复测试",
		Source:     domain.SourceLocal,
		Status:     domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	sched.splitQueue.proposalFn = func(_ context.Context, tid string, _ domain.SplitProposalOptions, _ func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		return domain.SubtaskSplitProposal{
			TaskID: tid,
			Mode:   "requirement",
			Engine: "test-ai",
			Items: []domain.SubtaskSplitItem{
				{Title: "本地子任务A", Role: "backend_self", OwnerScope: "self", CreateYunxiao: false},
			},
		}, nil
	}

	if _, err := sched.StartSplitJob(ctx, taskID, domain.SplitProposalOptions{UseAI: true}); err != nil {
		t.Fatalf("StartSplitJob: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := sched.GetSplitJob(taskID)
		return ok && j.Status == domain.SplitJobReady && len(j.DraftItems) == 1
	})

	entered := make(chan struct{})
	sched.splitQueue.applyFn = func(applyCtx context.Context, _ string, _ []domain.SubtaskSplitItem) (domain.ApplyTaskSplitResult, error) {
		close(entered)
		<-applyCtx.Done()
		return domain.ApplyTaskSplitResult{
			YunxiaoCreated: 0,
			CreatedLocal: []domain.Task{
				{ID: "local_sub_cancel_1", Title: "本地子任务A", Source: domain.SourceLocal},
			},
		}, applyCtx.Err()
	}

	if _, err := sched.ApplySplitJobAsyncWithMerged(ctx, taskID, []domain.SubtaskSplitItem{
		{Title: "本地子任务A", Role: "backend_self", OwnerScope: "self", CreateYunxiao: false},
	}, nil, false); err != nil {
		t.Fatalf("ApplySplitJobAsyncWithMerged: %v", err)
	}

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for applyFn to start")
	}

	baseline := stateChanged.Load()
	if _, ok := sched.CancelSplitJob(taskID); !ok {
		t.Fatalf("expected CancelSplitJob to succeed")
	}

	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := sched.GetSplitJob(taskID)
		return ok && j.Status == domain.SplitJobDone && stateChanged.Load() > baseline
	})

	finalJob, ok := sched.GetSplitJob(taskID)
	if !ok {
		t.Fatalf("expected split job to exist")
	}
	if len(finalJob.DraftItems) != 0 {
		t.Fatalf("expected DraftItems cleared to prevent duplicate local subtasks on retry, got %+v", finalJob.DraftItems)
	}
	if finalJob.ApplyResult == nil || len(finalJob.ApplyResult.CreatedLocal) != 1 || finalJob.ApplyResult.CreatedLocal[0].ID != "local_sub_cancel_1" {
		t.Fatalf("expected ApplyResult preserving CreatedLocal, got %+v", finalJob.ApplyResult)
	}
	if finalJob.Error != "" {
		t.Fatalf("expected Error cleared on locked Done job, got %q", finalJob.Error)
	}
	if !strings.Contains(finalJob.Notice, "本地子任务") || !strings.Contains(finalJob.Notice, "防止重复建单") {
		t.Fatalf("expected partial-apply notice mentioning local subtasks, got stage=%q notice=%q", finalJob.Stage, finalJob.Notice)
	}
}

func TestWave45SplitApplyLocalOnlyPostCreateErrorLocksDoneAndEmitsStateChanged(t *testing.T) {
	sched, st, stateChanged := newWave45SplitTestScheduler(t)
	ctx := context.Background()

	taskID := "task_w45_local_err"
	if err := st.SaveTask(ctx, domain.Task{
		ID:         taskID,
		ExternalID: taskID,
		Title:      "本地子任务后置写入异常保护测试",
		Source:     domain.SourceLocal,
		Status:     domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	sched.splitQueue.proposalFn = func(_ context.Context, tid string, _ domain.SplitProposalOptions, _ func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		return domain.SubtaskSplitProposal{
			TaskID: tid,
			Mode:   "requirement",
			Engine: "test-ai",
			Items: []domain.SubtaskSplitItem{
				{Title: "本地子任务B", Role: "backend_self", OwnerScope: "self", CreateYunxiao: false},
			},
		}, nil
	}

	if _, err := sched.StartSplitJob(ctx, taskID, domain.SplitProposalOptions{UseAI: true}); err != nil {
		t.Fatalf("StartSplitJob: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := sched.GetSplitJob(taskID)
		return ok && j.Status == domain.SplitJobReady && len(j.DraftItems) == 1
	})

	sched.splitQueue.applyFn = func(_ context.Context, _ string, _ []domain.SubtaskSplitItem) (domain.ApplyTaskSplitResult, error) {
		return domain.ApplyTaskSplitResult{
			YunxiaoCreated: 0,
			CreatedLocal: []domain.Task{
				{ID: "local_sub_err_1", Title: "本地子任务B", Source: domain.SourceLocal},
			},
		}, errors.New("simulated post-create write failure")
	}

	baseline := stateChanged.Load()
	if _, err := sched.ApplySplitJobAsyncWithMerged(ctx, taskID, []domain.SubtaskSplitItem{
		{Title: "本地子任务B", Role: "backend_self", OwnerScope: "self", CreateYunxiao: false},
	}, nil, false); err != nil {
		t.Fatalf("ApplySplitJobAsyncWithMerged: %v", err)
	}

	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := sched.GetSplitJob(taskID)
		return ok && j.Status == domain.SplitJobDone && stateChanged.Load() > baseline
	})

	finalJob, ok := sched.GetSplitJob(taskID)
	if !ok {
		t.Fatalf("expected split job to exist")
	}
	if len(finalJob.DraftItems) != 0 {
		t.Fatalf("expected DraftItems cleared after partial local creation error, got %+v", finalJob.DraftItems)
	}
	if finalJob.ApplyResult == nil || len(finalJob.ApplyResult.CreatedLocal) != 1 || finalJob.ApplyResult.CreatedLocal[0].ID != "local_sub_err_1" {
		t.Fatalf("expected ApplyResult preserving CreatedLocal, got %+v", finalJob.ApplyResult)
	}
	if finalJob.Error != "" {
		t.Fatalf("expected Error cleared on locked Done job, got %q", finalJob.Error)
	}
	if !strings.Contains(finalJob.Notice, "本地子任务") || !strings.Contains(finalJob.Notice, "simulated post-create write failure") {
		t.Fatalf("expected partial-apply notice with error detail, got stage=%q notice=%q", finalJob.Stage, finalJob.Notice)
	}
}
