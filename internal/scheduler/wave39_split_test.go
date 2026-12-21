package scheduler

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type wave39SplitMockAdapter struct {
	intelNoopAdapter
	mu             sync.Mutex
	calls          atomic.Int32
	createdTitles  []string
	onFirstCreated func()
	firstDone      chan struct{}
	firstOnce      sync.Once
}

func (m *wave39SplitMockAdapter) ID() string { return "yunxiao" }

func (m *wave39SplitMockAdapter) FetchSplitContext(_ context.Context, _ domain.AppSettings, parent domain.Task) sources.YunxiaoSplitContext {
	return sources.YunxiaoSplitContext{
		CanCreate:       true,
		OrgID:           "org_w39",
		ProjectID:       parent.SourceProjectID,
		ProjectName:     parent.SourceProject,
		CurrentUserID:   "uid_me",
		CurrentUserName: "我自己",
	}
}

func (m *wave39SplitMockAdapter) CreateLinkedSubWorkItem(ctx context.Context, _ domain.AppSettings, parent domain.Task, req sources.CreateLinkedWorkItemRequest) (sources.CreateLinkedWorkItemResult, error) {
	if m.firstDone != nil && strings.Contains(req.Title, "第二条") {
		select {
		case <-m.firstDone:
		case <-ctx.Done():
			return sources.CreateLinkedWorkItemResult{}, ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return sources.CreateLinkedWorkItemResult{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return sources.CreateLinkedWorkItemResult{}, err
	}

	n := m.calls.Add(1)
	m.mu.Lock()
	m.createdTitles = append(m.createdTitles, req.Title)
	m.mu.Unlock()

	if n == 1 && m.onFirstCreated != nil {
		m.onFirstCreated()
		if m.firstDone != nil {
			m.firstOnce.Do(func() { close(m.firstDone) })
		}
	}
	id := fmt.Sprintf("yx_w39_%d", n)
	return sources.CreateLinkedWorkItemResult{
		OrgID:            "org_w39",
		ProjectID:        parent.SourceProjectID,
		ProjectName:      parent.SourceProject,
		WorkitemID:       id,
		SerialNumber:     fmt.Sprintf("W39-%03d", n),
		URL:              "https://devops.aliyun.com/projex/project/p1/workitem/" + id,
		Status:           "待处理",
		WorkitemTypeID:   "wt_task",
		WorkitemTypeName: "研发任务",
		WorkitemCategory: "Task",
		RelationType:     "PARENT_CHILD",
		AssignedToID:     req.AssigneeID,
	}, nil
}

func (m *wave39SplitMockAdapter) LinkWorkItemDependency(_ context.Context, _ domain.AppSettings, _, _, _ string) error {
	return nil
}

func (m *wave39SplitMockAdapter) RefreshSplitChildrenStatuses(_ context.Context, _ domain.AppSettings, _ string, _ []domain.SplitChildRecord) map[string]sources.SplitChildStatusUpdate {
	return nil
}

func TestWave39SplitApplyCancelledStillPersistsYunxiaoChildren(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	applyCtx, applyCancel := context.WithCancel(context.Background())
	defer applyCancel()

	mockYX := &wave39SplitMockAdapter{
		firstDone:      make(chan struct{}),
		onFirstCreated: applyCancel,
	}
	sched := New(st, nil, sources.NewSyncer(st, mockYX), agents.NewRegistry(), nil, nil)

	bg := context.Background()
	parent := domain.Task{
		ID:              "parent-w39-cancel",
		Source:          domain.SourceYunxiao,
		ExternalID:      "YX-PARENT-1",
		SourceOrgID:     "org_w39",
		SourceProjectID: "proj_1",
		SourceProject:   "测试项目",
		Title:           "取消建单持久化保护父任务",
		Status:          domain.StatusInbox,
	}
	merged := domain.Task{
		ID:         "merged-w39-cancel",
		Source:     domain.SourceLocal,
		ExternalID: "merged-w39-cancel",
		Title:      "合并副任务",
		Status:     domain.StatusInbox,
	}
	if err := st.SaveTask(bg, parent); err != nil {
		t.Fatalf("SaveTask parent: %v", err)
	}
	if err := st.SaveTask(bg, merged); err != nil {
		t.Fatalf("SaveTask merged: %v", err)
	}

	createLocal := true
	items := []domain.SubtaskSplitItem{
		{
			Title:           "第一条云效子单",
			Role:            "backend_self",
			OwnerScope:      "self",
			CreateYunxiao:   true,
			CreateLocalTask: &createLocal,
		},
		{
			Title:           "第二条云效子单",
			Role:            "backend_self",
			OwnerScope:      "self",
			CreateYunxiao:   true,
			CreateLocalTask: &createLocal,
		},
	}

	res, applyErr := sched.applyTaskSplitCore(applyCtx, parent.ID, items, []string{merged.ID})
	if applyCtx.Err() == nil {
		t.Fatalf("expected applyCtx to be cancelled during Pass 1A")
	}
	if res.YunxiaoCreated != 1 {
		t.Fatalf("expected 1 Yunxiao child created before cancel, got %d (err=%v)", res.YunxiaoCreated, applyErr)
	}

	// Detached persistCtx MUST have persisted parent.SplitChildren despite cancelled applyCtx.
	updatedParent, err := st.GetTask(bg, parent.ID)
	if err != nil || updatedParent == nil {
		t.Fatalf("GetTask parent: %v", err)
	}
	foundYX := false
	for _, ch := range updatedParent.SplitChildren {
		if ch.YunxiaoID == "yx_w39_1" {
			foundYX = true
			break
		}
	}
	if !foundYX {
		t.Fatalf("expected yx_w39_1 persisted in parent.SplitChildren after cancel, got %+v", updatedParent.SplitChildren)
	}

	// Merged task must also be marked SplitReviewed under detached persistCtx.
	updatedMerged, err := st.GetTask(bg, merged.ID)
	if err != nil || updatedMerged == nil {
		t.Fatalf("GetTask merged: %v", err)
	}
	if !updatedMerged.SplitReviewed {
		t.Fatalf("expected merged task SplitReviewed=true after detached persist")
	}
}

func TestWave39CancelSplitJobDuringApplyLocksDoneWhenYunxiaoCreated(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	taskID := "task_w39_cancel_lock"
	if err := st.SaveTask(ctx, domain.Task{
		ID:         taskID,
		ExternalID: taskID,
		Title:      "建单中取消防重复测试",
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
				{Title: "云效子单A", Role: "backend_self", OwnerScope: "self", CreateYunxiao: true},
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
			YunxiaoCreated: 1,
			SplitChildren: []domain.SplitChildRecord{
				{ID: "spc_w39", Title: "云效子单A", YunxiaoID: "yx_w39_created"},
			},
		}, applyCtx.Err()
	}

	job, err := sched.ApplySplitJobAsyncWithMerged(ctx, taskID, []domain.SubtaskSplitItem{
		{Title: "云效子单A", Role: "backend_self", OwnerScope: "self", CreateYunxiao: true},
	}, nil, false)
	if err != nil {
		t.Fatalf("ApplySplitJobAsyncWithMerged: %v", err)
	}
	if job.Status != domain.SplitJobApplying {
		t.Fatalf("expected applying status, got %s", job.Status)
	}

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for applyFn to start")
	}

	// Cancel while applyFn is in flight; CancelSplitJob bumps runID and cancels applyCtx.
	cancelledJob, ok := sched.CancelSplitJob(taskID)
	if !ok {
		t.Fatalf("expected CancelSplitJob to succeed")
	}
	if cancelledJob.Status != domain.SplitJobReady {
		t.Fatalf("expected immediate cancel status SplitJobReady, got %s", cancelledJob.Status)
	}

	// Once applyFn returns YunxiaoCreated > 0, the job MUST transition to SplitJobDone with DraftItems cleared.
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := sched.GetSplitJob(taskID)
		return ok && j.Status == domain.SplitJobDone
	})

	finalJob, ok := sched.GetSplitJob(taskID)
	if !ok {
		t.Fatalf("expected split job to exist")
	}
	if len(finalJob.DraftItems) != 0 {
		t.Fatalf("expected DraftItems cleared to prevent retry duplication, got %+v", finalJob.DraftItems)
	}
	if finalJob.ApplyResult == nil || finalJob.ApplyResult.YunxiaoCreated != 1 {
		t.Fatalf("expected ApplyResult with YunxiaoCreated=1, got %+v", finalJob.ApplyResult)
	}
	if !strings.Contains(finalJob.Notice, "取消前已创建") && !strings.Contains(finalJob.Stage, "已建 1 条云效单") {
		t.Fatalf("expected partial-apply note in Stage/Notice, got stage=%q notice=%q", finalJob.Stage, finalJob.Notice)
	}
}

func TestWave39SingleHostRetryDeduplicatesExistingYunxiaoChildren(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mockYX := &wave39SplitMockAdapter{}
	// Single-host mode: syncCoord is nil (no SetSyncCoordinator called).
	sched := New(st, nil, sources.NewSyncer(st, mockYX), agents.NewRegistry(), nil, nil)
	if sched.activeSyncCoord() != nil {
		t.Fatalf("expected nil syncCoord in single-host mode")
	}

	ctx := context.Background()
	parent := domain.Task{
		ID:              "parent-w39-singlehost",
		Source:          domain.SourceYunxiao,
		ExternalID:      "YX-SINGLE-1",
		SourceOrgID:     "org_w39",
		SourceProjectID: "proj_1",
		SourceProject:   "测试项目",
		Title:           "单机重试去重父任务",
		Status:          domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	noLocal := false
	itemA := domain.SubtaskSplitItem{
		Title:           "后端接口实现",
		Role:            "backend_self",
		OwnerScope:      "other",
		CreateYunxiao:   true,
		CreateLocalTask: &noLocal,
	}
	itemB := domain.SubtaskSplitItem{
		Title:           "前端页面联调",
		Role:            "frontend",
		OwnerScope:      "other",
		CreateYunxiao:   true,
		CreateLocalTask: &noLocal,
	}

	// Pass 1: creates itemA in Yunxiao.
	res1, err := sched.applyTaskSplitCore(ctx, parent.ID, []domain.SubtaskSplitItem{itemA}, nil)
	if err != nil {
		t.Fatalf("first applyTaskSplitCore: %v", err)
	}
	if res1.YunxiaoCreated != 1 || mockYX.calls.Load() != 1 {
		t.Fatalf("expected 1 Yunxiao creation on first run, got created=%d calls=%d", res1.YunxiaoCreated, mockYX.calls.Load())
	}

	// Pass 2 (single-host retry with itemA + itemB): itemA MUST deduplicate via parent.SplitChildren,
	// only itemB calls CreateLinkedSubWorkItem.
	res2, err := sched.applyTaskSplitCore(ctx, parent.ID, []domain.SubtaskSplitItem{itemA, itemB}, nil)
	if err != nil {
		t.Fatalf("second applyTaskSplitCore: %v", err)
	}
	if mockYX.calls.Load() != 2 {
		t.Fatalf("expected exactly 2 total CreateLinkedSubWorkItem calls (itemA deduped), got %d (titles=%v)", mockYX.calls.Load(), mockYX.createdTitles)
	}
	if len(res2.SplitChildren) != 2 {
		t.Fatalf("expected 2 split children in result, got %d", len(res2.SplitChildren))
	}
	loadedParent, err := st.GetTask(ctx, parent.ID)
	if err != nil || loadedParent == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if len(loadedParent.SplitChildren) != 2 {
		t.Fatalf("expected 2 deduplicated SplitChildren on parent (no duplicate yx_w39_1), got %d: %+v", len(loadedParent.SplitChildren), loadedParent.SplitChildren)
	}

	// Pass 3: even if parent.SplitChildren is empty, single-host writeback key MUST still deduplicate itemA.
	_, err = st.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
		cur.SplitChildren = nil
		return true, nil
	})
	if err != nil {
		t.Fatalf("clear SplitChildren: %v", err)
	}
	res3, err := sched.applyTaskSplitCore(ctx, parent.ID, []domain.SubtaskSplitItem{itemA}, nil)
	if err != nil {
		t.Fatalf("third applyTaskSplitCore: %v", err)
	}
	if mockYX.calls.Load() != 2 {
		t.Fatalf("expected writeback key to deduplicate itemA without calling Yunxiao, got %d calls", mockYX.calls.Load())
	}
	foundDedupWarn := false
	for _, w := range res3.Warnings {
		if strings.Contains(w, "已自动去重跳过") {
			foundDedupWarn = true
			break
		}
	}
	if !foundDedupWarn {
		t.Fatalf("expected dedup warning when writeback key hits, got warnings=%v", res3.Warnings)
	}
}
