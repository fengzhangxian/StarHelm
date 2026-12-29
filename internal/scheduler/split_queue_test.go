package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

func waitUntilSplit(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v", timeout)
}

func TestSplitQueueBatchConcurrencyAndProgress(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	var ids []string
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("task_split_%d", i)
		ids = append(ids, id)
		if err := st.SaveTask(ctx, domain.Task{
			ID:         id,
			ExternalID: id,
			Title:      fmt.Sprintf("待拆需求 %d", i),
			Source:     domain.SourceLocal,
			Status:     domain.StatusInbox,
		}); err != nil {
			t.Fatalf("upsert task: %v", err)
		}
	}

	var curConc atomic.Int32
	var maxConc atomic.Int32
	gate := make(chan struct{})
	var startedCnt atomic.Int32

	sched.splitQueue.proposalFn = func(runCtx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		c := curConc.Add(1)
		for {
			prev := maxConc.Load()
			if c <= prev || maxConc.CompareAndSwap(prev, c) {
				break
			}
		}
		defer curConc.Add(-1)
		startedCnt.Add(1)
		onStage(domain.SplitJobAnalyzing, "AI 拆解分析中")
		select {
		case <-gate:
		case <-runCtx.Done():
			return domain.SubtaskSplitProposal{}, runCtx.Err()
		}
		return domain.SubtaskSplitProposal{
			TaskID: taskID,
			Mode:   "requirement",
			Engine: "test-ai",
			Items: []domain.SubtaskSplitItem{
				{Title: "子任务-" + taskID, Role: "backend_self", OwnerScope: "self", WorkitemCategory: "Bug"},
			},
		}, nil
	}

	res, err := sched.BatchStartSplitJobs(ctx, ids, domain.SplitProposalOptions{UseAI: true})
	if err != nil {
		t.Fatalf("batch start: %v", err)
	}
	if len(res.Started) != 5 {
		t.Fatalf("expected 5 started jobs, got %d", len(res.Started))
	}

	// Wait until worker pool saturates at defaultSplitMaxConcurrency (3).
	waitUntilSplit(t, 2*time.Second, func() bool {
		return startedCnt.Load() == defaultSplitMaxConcurrency
	})
	time.Sleep(40 * time.Millisecond)
	if got := maxConc.Load(); got != defaultSplitMaxConcurrency {
		t.Fatalf("expected max concurrency %d, got %d", defaultSplitMaxConcurrency, got)
	}

	// Duplicate batch start while running should skip all 5.
	dupRes, err := sched.BatchStartSplitJobs(ctx, ids, domain.SplitProposalOptions{UseAI: true})
	if err != nil {
		t.Fatalf("dup batch start: %v", err)
	}
	if len(dupRes.Skipped) != 5 || len(dupRes.Started) != 0 {
		t.Fatalf("expected 5 skipped / 0 started, got %d / %d", len(dupRes.Skipped), len(dupRes.Started))
	}

	close(gate)

	waitUntilSplit(t, 2*time.Second, func() bool {
		sums := sched.ListSplitJobSummaries()
		if len(sums) != 5 {
			return false
		}
		for _, s := range sums {
			if s.Status != domain.SplitJobReady {
				return false
			}
		}
		return true
	})

	job, ok := sched.GetSplitJob("task_split_1")
	if !ok || len(job.DraftItems) != 1 || job.DraftItems[0].WorkitemCategory != "Bug" {
		t.Fatalf("unexpected job state: ok=%v items=%+v", ok, job.DraftItems)
	}
}

func TestSplitQueueCancelPreservesPriorRoundAndAsyncApply(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	taskID := "task_cancel_apply"
	if err := st.SaveTask(ctx, domain.Task{
		ID:          taskID,
		ExternalID:  taskID,
		Title:       "钉钉反馈缺陷：接口超时",
		Description: "本地/钉钉来源任务也支持拆单创建云效缺陷",
		Source:      domain.SourceDida,
		Status:      domain.StatusInbox,
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	var mu sync.Mutex
	round := 0
	blockRound2 := make(chan struct{})
	sched.splitQueue.proposalFn = func(runCtx context.Context, tid string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		mu.Lock()
		round++
		r := round
		mu.Unlock()
		if r == 1 {
			return domain.SubtaskSplitProposal{
				TaskID: tid,
				Mode:   "requirement",
				Engine: "test-ai",
				Items: []domain.SubtaskSplitItem{
					{Title: "修复接口超时", Role: "backend_self", OwnerScope: "self", WorkitemCategory: "Bug"},
				},
			}, nil
		}
		onStage(domain.SplitJobAnalyzing, "追问调整中")
		select {
		case <-blockRound2:
			return domain.SubtaskSplitProposal{}, nil
		case <-runCtx.Done():
			return domain.SubtaskSplitProposal{}, runCtx.Err()
		}
	}

	if _, err := sched.StartSplitJob(ctx, taskID, domain.SplitProposalOptions{UseAI: true}); err != nil {
		t.Fatalf("start round 1: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := sched.GetSplitJob(taskID)
		return ok && j.Status == domain.SplitJobReady && j.Round == 1
	})

	// Launch round 2 follow-up, then cancel it; round 1 items must be preserved cleanly!
	if _, err := sched.StartSplitJob(ctx, taskID, domain.SplitProposalOptions{UseAI: true, ExtraPrompt: "再细化一下"}); err != nil {
		t.Fatalf("start round 2: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := sched.GetSplitJob(taskID)
		return ok && j.Status == domain.SplitJobAnalyzing
	})
	cancelledJob, ok := sched.CancelSplitJob(taskID)
	if !ok {
		t.Fatalf("expected cancel ok")
	}
	// Give the cancelled round-2 goroutine time to exit and ensure it does NOT clobber restored round-1 Ready state!
	time.Sleep(60 * time.Millisecond)
	afterExit, _ := sched.GetSplitJob(taskID)
	if cancelledJob.Status != domain.SplitJobReady || afterExit.Status != domain.SplitJobReady || len(afterExit.DraftItems) != 1 || afterExit.DraftItems[0].Title != "修复接口超时" {
		t.Fatalf("expected round 1 preserved after cancel & worker exit, got immediate=%s afterExit=%s items=%+v", cancelledJob.Status, afterExit.Status, afterExit.DraftItems)
	}
	// Late cancel on already-Ready job must be a safe no-op!
	if _, lateOK := sched.CancelSplitJob(taskID); lateOK {
		t.Fatalf("expected late cancel on Ready job to return false")
	}

	// Async apply transitions applying -> done.
	sched.splitQueue.applyFn = func(runCtx context.Context, parentID string, items []domain.SubtaskSplitItem) (domain.ApplyTaskSplitResult, error) {
		return domain.ApplyTaskSplitResult{
			YunxiaoCreated: 1,
			SplitChildren: []domain.SplitChildRecord{
				{ID: "c1", Title: items[0].Title, WorkitemCategory: "Bug", YunxiaoProjectID: "proj_1"},
			},
		}, nil
	}
	if _, err := sched.ApplySplitJobAsync(ctx, taskID, cancelledJob.DraftItems); err != nil {
		t.Fatalf("apply async: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := sched.GetSplitJob(taskID)
		return ok && j.Status == domain.SplitJobDone && j.ApplyResult != nil && j.ApplyResult.YunxiaoCreated == 1
	})

	if removed := sched.ClearFinishedSplitJobs(); removed != 1 {
		t.Fatalf("expected 1 finished job cleared, got %d", removed)
	}
	if sums := sched.ListSplitJobSummaries(); sums == nil || len(sums) != 0 {
		t.Fatalf("expected non-nil empty slice after clearing all jobs, got %#v", sums)
	}
}

func TestSplitProposalSupportsBugReqTaskCategoriesAndProjectOverride(t *testing.T) {
	raw := `{"rationale":"非云效任务拆分为需求/缺陷/任务","items":[
		{"role":"backend_self","ownerScope":"self","title":"新增统计需求","description":"desc","workitemCategory":"Req","dependsOnIndex":-1},
		{"role":"backend_self","ownerScope":"self","title":"修复崩溃缺陷","description":"desc","workitemCategory":"Bug","dependsOnIndex":-1},
		{"role":"app","ownerScope":"other","title":"端侧联调任务","description":"desc","workitemCategory":"Task","dependsOnIndex":0}
	]}`
	prop, ok := intelParseSplitJSON("t_local_1", raw, "requirement")
	if !ok {
		t.Fatalf("expected parse ok")
	}
	if len(prop.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(prop.Items))
	}
	if prop.Items[0].WorkitemCategory != "Req" || prop.Items[1].WorkitemCategory != "Bug" || prop.Items[2].WorkitemCategory != "Task" {
		t.Fatalf("unexpected categories: %+v", []string{prop.Items[0].WorkitemCategory, prop.Items[1].WorkitemCategory, prop.Items[2].WorkitemCategory})
	}

	yxCtx := sources.YunxiaoSplitContext{
		CanCreate:         true,
		OrgID:             "org_1",
		ProjectID:         "proj_target",
		ProjectName:       "目标项目",
		Projects:          []domain.YunxiaoProjectOption{{ID: "proj_target", Name: "目标项目"}},
		DefaultTaskTypeID: "wt_task",
		DefaultReqTypeID:  "wt_req",
		DefaultBugTypeID:  "wt_bug",
	}
	intelEnrichSplitProposal(&prop, domain.Task{ID: "t_local_1", Source: domain.SourceLocal}, domain.DefaultSettings(), yxCtx)
	if prop.DefaultBugTypeID != "wt_bug" || len(prop.YunxiaoProjects) != 1 {
		t.Fatalf("expected bug type & projects populated: %+v", prop)
	}
	if prop.Items[0].WorkitemTypeID != "wt_req" || prop.Items[1].WorkitemTypeID != "wt_bug" || prop.Items[2].WorkitemTypeID != "wt_task" {
		t.Fatalf("unexpected resolved workitemTypeIds: %s, %s, %s", prop.Items[0].WorkitemTypeID, prop.Items[1].WorkitemTypeID, prop.Items[2].WorkitemTypeID)
	}
	if prop.Items[1].YunxiaoProjectID != "proj_target" {
		t.Fatalf("expected YunxiaoProjectID inherited, got %q", prop.Items[1].YunxiaoProjectID)
	}
}

func TestSplitQueuePersistsAndRecoversAcrossRestart(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	for _, id := range []string{"task_persist_ready", "task_persist_inflight"} {
		if err := st.SaveTask(ctx, domain.Task{
			ID:         id,
			ExternalID: id,
			Title:      "持久化拆单 " + id,
			Source:     domain.SourceLocal,
			Status:     domain.StatusInbox,
		}); err != nil {
			t.Fatalf("save task %s: %v", id, err)
		}
	}

	sched.splitQueue.proposalFn = func(runCtx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		return domain.SubtaskSplitProposal{
			TaskID:    taskID,
			Mode:      "requirement",
			Rationale: "持久化测试方案",
			Items: []domain.SubtaskSplitItem{
				{Title: "子任务 A", Description: "实现接口", Role: "backend_other", OwnerScope: "other", AssigneeName: "梁子实", AssigneeReason: "主责社区模块", DependsOnIndex: -1},
			},
		}, nil
	}

	if _, err := sched.StartSplitJob(ctx, "task_persist_ready", domain.SplitProposalOptions{UseAI: true, Mode: "requirement"}); err != nil {
		t.Fatalf("StartSplitJob ready: %v", err)
	}
	waitUntilSplit(t, 5*time.Second, func() bool {
		j, ok := sched.GetSplitJob("task_persist_ready")
		return ok && j.Status == domain.SplitJobReady
	})

	// Simulate an interrupted mid-flight analyzing job persisted before app shutdown.
	sched.splitQueue.mu.Lock()
	sched.splitQueue.jobs["task_persist_inflight"] = &splitJobEntry{
		job: domain.SplitJob{
			TaskID:    "task_persist_inflight",
			TaskTitle: "重启中断任务",
			Status:    domain.SplitJobAnalyzing,
			Stage:     "AI 正在分析",
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		},
	}
	gen, snap := sched.splitQueue.snapshotForPersistLocked()
	sched.splitQueue.mu.Unlock()
	sched.splitQueue.savePersisted(gen, snap)

	// Simulate fresh app restart with a brand new splitJobManager reading the same SQLite store.
	restarted := newSplitJobManager(sched)
	sched.splitQueue = restarted

	readyJob, ok := sched.GetSplitJob("task_persist_ready")
	if !ok || readyJob.Status != domain.SplitJobReady {
		t.Fatalf("expected persisted ready job after restart, ok=%v status=%s", ok, readyJob.Status)
	}
	if len(readyJob.DraftItems) != 1 || readyJob.DraftItems[0].AssigneeReason != "主责社区模块" {
		t.Fatalf("expected draft items & assigneeReason restored verbatim, got %+v", readyJob.DraftItems)
	}

	interruptedJob, ok := sched.GetSplitJob("task_persist_inflight")
	if !ok || interruptedJob.Status != domain.SplitJobFailed {
		t.Fatalf("expected interrupted analyzing job to recover as retryable failed status, ok=%v status=%s", ok, interruptedJob.Status)
	}
	if !strings.Contains(interruptedJob.Stage, "重启") {
		t.Fatalf("expected restart recovery hint in stage, got %q", interruptedJob.Stage)
	}
}

func TestApplyTaskSplitWithMergedMarksSecondaryReviewed(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	for _, tk := range []domain.Task{
		{ID: "t_merge_primary", ExternalID: "t_merge_primary", Title: "主需求：推荐流优化", Source: domain.SourceLocal, Status: domain.StatusInbox},
		{ID: "t_merge_sec_1", ExternalID: "t_merge_sec_1", Title: "钉钉补充：推荐流去重要求", Source: domain.SourceKind("dingtalk"), Status: domain.StatusInbox},
	} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("save task: %v", err)
		}
	}
	createLocal := true
	res, err := sched.ApplyTaskSplitWithMerged(ctx, "t_merge_primary", []domain.SubtaskSplitItem{
		{Title: "服务端：推荐流去重与优化", Description: "统一处理推荐流优化与去重", Role: "backend_self", OwnerScope: "self", CreateLocalTask: &createLocal, DependsOnIndex: -1},
	}, []string{"t_merge_sec_1"})
	if err != nil {
		t.Fatalf("ApplyTaskSplitWithMerged failed: %v", err)
	}
	if len(res.SplitChildren) != 1 {
		t.Fatalf("expected 1 child, got %d", len(res.SplitChildren))
	}
	sec, err := st.GetTask(ctx, "t_merge_sec_1")
	if err != nil || sec == nil {
		t.Fatalf("get secondary task: %v", err)
	}
	if !sec.SplitReviewed || !strings.Contains(sec.SplitReviewNote, "主需求：推荐流优化") {
		t.Fatalf("expected secondary task marked SplitReviewed with merge note, got reviewed=%v note=%q", sec.SplitReviewed, sec.SplitReviewNote)
	}
}

func TestSplitQueueDynamicConcurrencyResize(t *testing.T) {
	s, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()
	for _, id := range []string{"t_conc_1", "t_conc_2", "t_conc_3"} {
		if err := st.SaveTask(ctx, domain.Task{
			ID:         id,
			ExternalID: id,
			Source:     domain.SourceLocal,
			Title:      "并发拆单 " + id,
			Status:     domain.StatusInbox,
		}); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
	}

	// Start at concurrency 1 via SaveSplitMaxConcurrency
	saved, err := s.SaveSplitMaxConcurrency(ctx, 1)
	if err != nil || saved != 1 {
		t.Fatalf("SaveSplitMaxConcurrency(1) = (%d, %v)", saved, err)
	}
	cfg, _ := st.LoadSettings(ctx)
	if cfg.SplitMaxConcurrency != 1 {
		t.Fatalf("expected persisted SplitMaxConcurrency=1, got %d", cfg.SplitMaxConcurrency)
	}

	started := make(chan string, 3)
	release := make(chan struct{})
	s.splitQueue.proposalFn = func(ctx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		started <- taskID
		select {
		case <-release:
			return domain.SubtaskSplitProposal{
				Items: []domain.SubtaskSplitItem{{Title: "子任务 " + taskID, Role: "backend_self"}},
			}, nil
		case <-ctx.Done():
			return domain.SubtaskSplitProposal{}, ctx.Err()
		}
	}

	for _, id := range []string{"t_conc_1", "t_conc_2", "t_conc_3"} {
		if _, err := s.StartSplitJob(ctx, id, domain.SplitProposalOptions{}); err != nil {
			t.Fatalf("StartSplitJob %s: %v", id, err)
		}
	}

	// Only 1 job may enter while SplitMaxConcurrency=1
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected first job to start")
	}
	select {
	case extra := <-started:
		t.Fatalf("expected second job to remain queued at concurrency=1, but %s started", extra)
	case <-time.After(120 * time.Millisecond):
	}

	// Dynamically raise concurrency to 3 -> remaining 2 queued jobs must wake up immediately!
	if _, err := s.SaveSplitMaxConcurrency(ctx, 3); err != nil {
		t.Fatalf("SaveSplitMaxConcurrency(3): %v", err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected queued job #%d to wake immediately after raising concurrency to 3", i+2)
		}
	}

	// Clamp test (>12 -> 12)
	clamped, err := s.SaveSplitMaxConcurrency(ctx, 99)
	if err != nil || clamped != 12 {
		t.Fatalf("expected clamped concurrency 12, got (%d, %v)", clamped, err)
	}
	close(release)
}

func TestSplitFollowUpCodeReinspectHeuristicAndFallbackNotice(t *testing.T) {
	if intelFollowUpNeedsCodeReinspect("这个是否一个人就行了") {
		t.Fatalf("expected pure assignee/grouping follow-up not to trigger full code re-inspect")
	}
	if intelFollowUpNeedsCodeReinspect("把两条合并成一条，改给梁子实负责") {
		t.Fatalf("expected merge/reassign follow-up not to trigger full code re-inspect")
	}
	if !intelFollowUpNeedsCodeReinspect("再看下 community 仓库的 PostController 代码实现") {
		t.Fatalf("expected explicit code-check follow-up to trigger code re-inspect")
	}

	s, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "t_fu_1",
		ExternalID: "t_fu_1",
		Source:     domain.SourceLocal,
		Title:      "他人模板禁止原创",
		Status:     domain.StatusInbox,
	}); err != nil {
		t.Fatalf("save task: %v", err)
	}

	var round atomic.Int32
	s.splitQueue.proposalFn = func(ctx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		r := round.Add(1)
		if r == 1 {
			return domain.SubtaskSplitProposal{
				Engine:         "Claude Code",
				CodeInspected:  true,
				InspectedRepos: []string{"community"},
				Rationale:      "已查 community 代码",
				Items:          []domain.SubtaskSplitItem{{Title: "子单 A", Role: "backend_self"}},
			}, nil
		}
		if r == 2 {
			// Simulate follow-up AI timeout falling back to heuristic
			return domain.SubtaskSplitProposal{
				Warnings: []string{"AI 拆单调用未成功（Claude Code 超时(>150s)），已自动回退为内置规则拆解"},
				Items:    []domain.SubtaskSplitItem{{Title: "兜底子单", Role: "backend_self"}},
			}, nil
		}
		// Round 3: fast follow-up succeeds without re-inspecting code -> must inherit CodeInspected
		return domain.SubtaskSplitProposal{
			Engine:    "Claude Code",
			Rationale: "调整为一人负责",
			Items:     []domain.SubtaskSplitItem{{Title: "合并后子单", Role: "backend_other"}},
		}, nil
	}

	// Round 1
	if _, err := s.StartSplitJob(ctx, "t_fu_1", domain.SplitProposalOptions{UseAI: true}); err != nil {
		t.Fatalf("round 1 start: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := s.GetSplitJob("t_fu_1")
		return ok && j.Status == domain.SplitJobReady && j.Round == 1
	})

	// Round 2 (follow-up fallback -> must preserve Round 1 items and rewrite misleading fallback warning)
	if _, err := s.StartSplitJob(ctx, "t_fu_1", domain.SplitProposalOptions{UseAI: true, ExtraPrompt: "这个是否一个人就行了"}); err != nil {
		t.Fatalf("round 2 start: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := s.GetSplitJob("t_fu_1")
		return ok && j.Status == domain.SplitJobReady && strings.Contains(j.Notice, "已保留上一轮方案")
	})
	j2, _ := s.GetSplitJob("t_fu_1")
	if len(j2.DraftItems) != 1 || j2.DraftItems[0].Title != "子单 A" {
		t.Fatalf("expected Round 1 draft items preserved, got %+v", j2.DraftItems)
	}
	if strings.Contains(j2.Notice, "已自动回退为内置规则") {
		t.Fatalf("expected misleading heuristic fallback text rewritten, got %q", j2.Notice)
	}

	// Round 3 (fast follow-up succeeds -> inherits CodeInspected & InspectedRepos)
	if _, err := s.StartSplitJob(ctx, "t_fu_1", domain.SplitProposalOptions{UseAI: true, ExtraPrompt: "这个是否一个人就行了"}); err != nil {
		t.Fatalf("round 3 start: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := s.GetSplitJob("t_fu_1")
		return ok && j.Status == domain.SplitJobReady && j.Round == 2
	})
	j3, _ := s.GetSplitJob("t_fu_1")
	if j3.Proposal == nil || !j3.Proposal.CodeInspected || len(j3.Proposal.InspectedRepos) != 1 || j3.Proposal.InspectedRepos[0] != "community" {
		t.Fatalf("expected fast follow-up to inherit CodeInspected & InspectedRepos, got %+v", j3.Proposal)
	}
}

func TestSplitResolveCodeReposExcludesLegacyAndMatchesDescription(t *testing.T) {
	root := t.TempDir()
	mk := func(name string) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		return p
	}
	pOonaOld := mk("oona")
	pDecorOld := mk("decorbeauty")
	pBffOona := mk("bffoona")
	pCommunity := mk("community")

	cfg := domain.DefaultSettings()
	cfg.Repos = []domain.RepoEntry{
		{Name: "赢他科技", Path: root, IsGit: false},
		{Name: "oona", Path: pOonaOld, IsGit: true, Description: "老版 Python OONA", ExcludeFromSplit: true},
		{Name: "decorbeauty", Path: pDecorOld, IsGit: true, Description: "旧 PHP 仓", ExcludeFromSplit: true},
		{Name: "bffoona", Path: pBffOona, IsGit: true, Description: "OONA 新版后端主服务，含用户贴纸与模板管理"},
		{Name: "community", Path: pCommunity, IsGit: true, Description: "OONA 社区帖子与互动服务"},
	}
	task := domain.Task{
		Title:         "【后台】用户贴纸（Inspo 明细）",
		Description:   "OONA-1.4.0 用户贴纸只读查询与原图授权",
		SourceProject: "APP & Darwin",
		SourceChannel: "APP & Darwin · OONA-1.4.0",
	}

	// 1. Auto mode must exclude ExcludeFromSplit repos AND non-Git parent dir, and rank bffoona #1
	mode, targets, err := intelResolveSplitCodeRepos(task, cfg, domain.SplitProposalOptions{
		UseAI:           true,
		InspectCode:     true,
		CodeInspectMode: "auto",
	})
	if err != nil || mode != "auto" {
		t.Fatalf("auto resolve failed: mode=%q err=%v", mode, err)
	}
	if len(targets) != 2 {
		t.Fatalf("expected only 2 active git repos (excluding legacy + parent dir), got %+v", targets)
	}
	if targets[0].Name != "bffoona" {
		t.Fatalf("expected bffoona ranked #1 via reverse token + description match, got %+v", targets)
	}

	// 2. Explicit parent directory selection must list active children AND forbid excluded legacy repos in prompt
	var b strings.Builder
	intelAppendSplitCodeReposSection(&b, "repos", []intelSplitRepoTarget{{Name: "赢他科技", Path: root, IsGit: false}}, cfg.Repos)
	sec := b.String()
	if !strings.Contains(sec, "所选工作区下的活跃子仓库清单") || !strings.Contains(sec, "bffoona") {
		t.Fatalf("expected active child repos listed for parent workspace, got:\n%s", sec)
	}
	if !strings.Contains(sec, "严禁查证/忽略的归档或老旧仓库") || !strings.Contains(sec, "oona") || !strings.Contains(sec, "decorbeauty") {
		t.Fatalf("expected excluded legacy repos explicitly forbidden in prompt, got:\n%s", sec)
	}

	// 3. Bug #7: even when task.WorkspacePath is set to the non-Git parent root (e.g. DefaultWorkspace),
	// auto mode MUST still skip it instead of sneaking it in with +50 score!
	taskWithParentWS := task
	taskWithParentWS.WorkspacePath = root
	mode2, targets2, err2 := intelResolveSplitCodeRepos(taskWithParentWS, cfg, domain.SplitProposalOptions{
		UseAI:           true,
		InspectCode:     true,
		CodeInspectMode: "auto",
	})
	if err2 != nil || mode2 != "auto" || len(targets2) != 2 || targets2[0].Name != "bffoona" {
		t.Fatalf("expected parent workspacePath skipped in auto mode, got mode=%q err=%v targets=%+v", mode2, err2, targets2)
	}
}

func TestSplitAuditRoleTitleRelatedAndMergedFixes(t *testing.T) {
	// 1. Bug #3: self-remap + blank-assignee ownerScope + frontend title prefix cleanup
	cfg := domain.DefaultSettings()
	yxCtx := sources.YunxiaoSplitContext{
		CanCreate:       true,
		CurrentUserID:   "u_self",
		CurrentUserName: "冯彰显",
		Sprints: []domain.YunxiaoSprintOption{
			{ID: "sp_140", Name: "OONA-1.4.0", Status: "DOING"},
		},
		DefaultSprintID: "sp_stale_closed",
		Members: []domain.TaskMemberOption{
			{ID: "u_self", Name: "冯彰显"},
			{ID: "u_fe", Name: "曹胜东"},
		},
	}
	prop := domain.SubtaskSplitProposal{
		TaskID: "t_audit",
		Mode:   "requirement",
		Items: []domain.SubtaskSplitItem{
			{
				Role:         "backend_other",
				OwnerScope:   "other",
				AssigneeID:   "u_self",
				AssigneeName: "冯彰显",
				Title:        "[后端] 作品服务接口",
				Description:  "desc",
			},
			{
				Role:         "frontend",
				OwnerScope:   "other",
				AssigneeID:   "u_fe",
				AssigneeName: "曹胜东",
				Title:        "[后端] oona-web 使用条款页面更新",
				Description:  "desc",
			},
		},
	}
	intelEnrichSplitProposal(&prop, domain.Task{ID: "t_audit", Source: domain.SourceYunxiao}, cfg, yxCtx)
	if prop.Items[0].Role != "backend_self" || prop.Items[0].OwnerScope != "self" {
		t.Fatalf("expected self assignee remapped to backend_self/self, got role=%q scope=%q", prop.Items[0].Role, prop.Items[0].OwnerScope)
	}
	if !strings.HasPrefix(prop.Items[1].Title, "[管理后台]") {
		t.Fatalf("expected contradictory [后端] prefix on oona-web frontend item rewritten, got %q", prop.Items[1].Title)
	}
	// Bug #2: stale DefaultSprintID not in yxCtx.Sprints must fall back to active Sprints[0]
	if prop.Items[0].SprintID != "sp_140" {
		t.Fatalf("expected stale DefaultSprintID replaced by active sprint sp_140, got %q", prop.Items[0].SprintID)
	}

	// 2. Bug #4: Bidirectional related split task detection (WTFP-1783 <-> WTFP-1798)
	parentTask := domain.Task{
		ID:          "tsk_parent",
		Title:       "【后台】话题数据跳帖子数据",
		SourceLabel: "云效 · WTFP-1783",
		Status:      domain.StatusInbox,
	}
	childTask := domain.Task{
		ID:          "tsk_child",
		Title:       "【服务端】后台话题下钻",
		SourceLabel: "云效 · WTFP-1798",
		Description: "原需求：WTFP-1783\n\n统计口径统一",
		Status:      domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "c1", Title: "子单 1"},
		},
	}
	all := []domain.Task{parentTask, childTask}
	relFromParent := intelFindRelatedSplitTasks(parentTask, all, nil)
	if len(relFromParent) != 1 || relFromParent[0].TaskID != "tsk_child" || relFromParent[0].Relation != "child" || relFromParent[0].SplitChildrenCount != 1 {
		t.Fatalf("expected parent to detect already-split child WTFP-1798, got %+v", relFromParent)
	}
	relFromChild := intelFindRelatedSplitTasks(childTask, all, nil)
	if len(relFromChild) != 1 || relFromChild[0].TaskID != "tsk_parent" || relFromChild[0].Relation != "parent" {
		t.Fatalf("expected child to detect parent WTFP-1783, got %+v", relFromChild)
	}

	// 3. Bugs #1 & #5: PrevCodeInspected + MergedTaskIDs preservation & explicit unmerge on Apply
	s, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()
	for _, tk := range []domain.Task{
		{ID: "t_m_main", ExternalID: "t_m_main", Title: "主任务", Source: domain.SourceLocal, Status: domain.StatusInbox},
		{ID: "t_m_sec", ExternalID: "t_m_sec", Title: "合并任务", Source: domain.SourceLocal, Status: domain.StatusInbox},
	} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("save %s: %v", tk.ID, err)
		}
	}
	var seenOpts []domain.SplitProposalOptions
	s.splitQueue.proposalFn = func(_ context.Context, tid string, opts domain.SplitProposalOptions, _ func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		seenOpts = append(seenOpts, opts)
		return domain.SubtaskSplitProposal{
			TaskID:        tid,
			Mode:          "requirement",
			CodeInspected: len(seenOpts) > 1, // Round 1 did NOT inspect code; Round 2 did
			Items: []domain.SubtaskSplitItem{
				{Title: "子任务 1", Description: "实现", Role: "backend_self", OwnerScope: "self", DependsOnIndex: -1},
			},
		}, nil
	}
	if _, err := s.StartSplitJob(ctx, "t_m_main", domain.SplitProposalOptions{UseAI: true, MergedTaskIDs: []string{"t_m_sec"}}); err != nil {
		t.Fatalf("round 1: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := s.GetSplitJob("t_m_main")
		return ok && j.Status == domain.SplitJobReady && j.Round == 1
	})
	// Round 2 omits MergedTaskIDs -> backend MUST preserve t_m_sec AND pass PrevCodeInspected=false
	if _, err := s.StartSplitJob(ctx, "t_m_main", domain.SplitProposalOptions{UseAI: true, ExtraPrompt: "微调"}); err != nil {
		t.Fatalf("round 2: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := s.GetSplitJob("t_m_main")
		return ok && j.Status == domain.SplitJobReady && j.Round == 2
	})
	if len(seenOpts) != 2 || seenOpts[1].PrevCodeInspected || len(seenOpts[1].MergedTaskIDs) != 1 || seenOpts[1].MergedTaskIDs[0] != "t_m_sec" {
		t.Fatalf("expected round 2 PrevCodeInspected=false and preserved MergedTaskIDs=[t_m_sec], got %+v", seenOpts[1])
	}
	// Explicit unmerge via ApplySplitJobAsyncWithMerged(explicit=true, []) must clear e.job.Options.MergedTaskIDs
	if _, err := s.ApplySplitJobAsyncWithMerged(ctx, "t_m_main", []domain.SubtaskSplitItem{
		{Title: "子任务 1", Description: "实现", Role: "backend_self", OwnerScope: "self", DependsOnIndex: -1},
	}, []string{}, true); err != nil {
		t.Fatalf("apply explicit unmerge: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := s.GetSplitJob("t_m_main")
		return ok && j.Status == domain.SplitJobDone
	})
	secAfter, _ := st.GetTask(ctx, "t_m_sec")
	if secAfter != nil && secAfter.SplitReviewed {
		t.Fatalf("expected unmerged secondary task NOT to be marked SplitReviewed after explicit unmerge")
	}
}

func TestSplitJobDiscardAutoDismissesAndUndoRestores(t *testing.T) {
	s, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()
	tk := domain.Task{
		ID:         "t_discard_1",
		ExternalID: "t_discard_1",
		Title:      "配置中心去单点与基础资源隔离配合（TD-05）",
		Source:     domain.SourceLocal,
		Status:     domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, tk); err != nil {
		t.Fatalf("save task: %v", err)
	}
	s.splitQueue.proposalFn = func(_ context.Context, tid string, _ domain.SplitProposalOptions, _ func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		return domain.SubtaskSplitProposal{
			TaskID: tid,
			Mode:   "requirement",
			Items: []domain.SubtaskSplitItem{
				{Title: "TD-05 子单", Description: "实现", Role: "backend_other", OwnerScope: "other", DependsOnIndex: -1},
			},
		}, nil
	}
	if _, err := s.StartSplitJob(ctx, tk.ID, domain.SplitProposalOptions{UseAI: true}); err != nil {
		t.Fatalf("start split: %v", err)
	}
	waitUntilSplit(t, 2*time.Second, func() bool {
		j, ok := s.GetSplitJob(tk.ID)
		return ok && j.Status == domain.SplitJobReady && len(j.DraftItems) == 1
	})
	if sums := s.ListSplitJobSummaries(); len(sums) != 1 || sums[0].ItemCount != 1 {
		t.Fatalf("expected 1 ready summary with ItemCount=1, got %+v", sums)
	}

	// 1. Clearing DraftItems via UpdateSplitJobDraft (even without HasHistory) must clear Proposal.Items & auto-dismiss ready job.
	if _, err := s.UpdateSplitJobDraft(ctx, tk.ID, domain.SplitJobDraftPatch{
		DraftItems:       []domain.SubtaskSplitItem{},
		HasDraftItems:    true,
		Clarification:    nil,
		HasClarification: true,
	}); err != nil {
		t.Fatalf("clear draft: %v", err)
	}
	if sums := s.ListSplitJobSummaries(); len(sums) != 0 {
		t.Fatalf("expected 0 active split job summaries after discard (no ghost 待审), got %+v", sums)
	}

	// 2. Calling UpdateSplitJobDraft with restored items (Undo) must cleanly resurrect SplitJobReady.
	restoredItem := domain.SubtaskSplitItem{Title: "TD-05 子单", Description: "实现", Role: "backend_other", OwnerScope: "other", DependsOnIndex: -1}
	if _, err := s.UpdateSplitJobDraft(ctx, tk.ID, domain.SplitJobDraftPatch{
		Mode:             "requirement",
		DraftItems:       []domain.SubtaskSplitItem{restoredItem},
		HasDraftItems:    true,
		HasClarification: true,
		Clarification:    nil,
	}); err != nil {
		t.Fatalf("undo draft: %v", err)
	}
	if sums := s.ListSplitJobSummaries(); len(sums) != 1 || sums[0].Status != domain.SplitJobReady || sums[0].ItemCount != 1 {
		t.Fatalf("expected restored ready job with ItemCount=1 after undo, got %+v", sums)
	}

	// 3. Legacy zombie ready job in KV (empty DraftItems + stale Proposal.Items) must auto-heal on loadPersisted.
	zombie := []domain.SplitJob{
		{
			TaskID:     tk.ID,
			TaskTitle:  tk.Title,
			Status:     domain.SplitJobReady,
			DraftItems: nil,
			Proposal: &domain.SubtaskSplitProposal{
				TaskID: tk.ID,
				Mode:   "requirement",
				Items:  []domain.SubtaskSplitItem{restoredItem},
			},
			UpdatedAt: time.Now().UTC(),
		},
	}
	raw, _ := json.Marshal(zombie)
	if err := st.SetKV(ctx, splitJobsPersistKey, string(raw)); err != nil {
		t.Fatalf("set kv: %v", err)
	}
	s.splitQueue.mu.Lock()
	s.splitQueue.jobs = map[string]*splitJobEntry{}
	s.splitQueue.mu.Unlock()
	s.splitQueue.loadPersisted()
	if sums := s.ListSplitJobSummaries(); len(sums) != 0 {
		t.Fatalf("expected legacy zombie ready job to auto-heal on loadPersisted, got %+v", sums)
	}
}
