package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func intelTestNewScheduler(t *testing.T) (*Scheduler, *store.Store, *int) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	emitCount := 0
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, _ any) {
		if ev == "state:changed" {
			emitCount++
		}
	})
	return sched, st, &emitCount
}

func intelTestMockAIServer(t *testing.T, replyContent string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"id": "chatcmpl-test",
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": replyContent,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func intelTestRunGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestSimilarTasksRanking(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC()

	target := domain.Task{
		ID:             "tsk_target",
		Source:         domain.SourceYunxiao,
		ExternalID:     "ext_target",
		Title:          "优化美甲标签推荐接口分页性能",
		Description:    "OONA 社区推荐接口 /api/v1/nail/tags 分页查询超时，需要优化 SQL 索引与缓存",
		SourceProject:  "OONA",
		SourceCategory: "缺陷",
		RepoPath:       `D:\repos\bffoona`,
		RepoLabel:      "bffoona",
		Status:         domain.StatusInbox,
	}

	bestDoneAt := now.Add(-2 * time.Hour)
	best := domain.Task{
		ID:             "tsk_best",
		Source:         domain.SourceYunxiao,
		ExternalID:     "ext_best",
		Title:          "修复美甲标签推荐分页超时问题",
		Description:    "调整 /api/v1/nail/tags SQL 索引并增加 Redis 缓存",
		SourceProject:  "OONA",
		SourceCategory: "缺陷",
		RepoPath:       `d:/repos/bffoona/`,
		RepoLabel:      "bffoona",
		Status:         domain.StatusDone,
		Summary:        "补充联合索引并缓存热门美甲标签，P99 从 1.8s 降至 90ms。",
		CompletedAt:    &bestDoneAt,
		Files: []domain.FileChange{
			{Path: "src/tag/service.go"},
			{Path: "src/tag/repo.go"},
			{Path: "src/tag/cache.go"},
			{Path: "src/tag/handler.go"},
			{Path: "src/tag/dto.go"},
			{Path: "src/tag/sql.go"},
			{Path: "src/tag/extra_should_cap.go"},
		},
	}

	midDoneAt := now.Add(-24 * time.Hour)
	mid := domain.Task{
		ID:             "tsk_mid",
		Source:         domain.SourceYunxiao,
		ExternalID:     "ext_mid",
		Title:          "社区标签管理后台列表接口优化",
		Description:    "优化标签分页查询响应速度",
		SourceProject:  "OONA",
		SourceCategory: "需求",
		RepoPath:       `D:\repos\oona-admin`,
		Status:         domain.StatusReview,
		Summary:        "减少不必要的关联查询",
		CompletedAt:    &midDoneAt,
	}

	unrelated := domain.Task{
		ID:             "tsk_unrelated",
		Source:         domain.SourceLocal,
		ExternalID:     "ext_unrelated",
		Title:          "安装办公室打印机驱动",
		Description:    "更换碳粉并测试双面打印",
		SourceProject:  "行政支持",
		SourceCategory: "事务",
		Status:         domain.StatusDone,
		CompletedAt:    &midDoneAt,
	}

	activeNotEligible := domain.Task{
		ID:             "tsk_running_same",
		Source:         domain.SourceYunxiao,
		ExternalID:     "ext_running_same",
		Title:          "优化美甲标签推荐接口分页性能",
		Description:    "完全相同的描述，但仍在执行中，不应出现在历史相似中",
		SourceProject:  "OONA",
		SourceCategory: "缺陷",
		RepoPath:       `D:\repos\bffoona`,
		Status:         domain.StatusRunning,
	}

	emptyTitle := domain.Task{
		ID:          "tsk_empty",
		Source:      domain.SourceLocal,
		ExternalID:  "ext_empty",
		Title:       "   ",
		Status:      domain.StatusArchived,
		CompletedAt: &midDoneAt,
	}

	for _, item := range []domain.Task{target, best, mid, unrelated, activeNotEligible, emptyTitle} {
		if err := st.SaveTask(ctx, item); err != nil {
			t.Fatalf("SaveTask %s: %v", item.ID, err)
		}
	}

	matches, err := sched.FindSimilarTasks(ctx, target.ID, 0)
	if err != nil {
		t.Fatalf("FindSimilarTasks error: %v", err)
	}
	if len(matches) != 2 {
		t.Fatalf("expected 2 similar matches (best + mid), got %d: %+v", len(matches), matches)
	}
	if matches[0].TaskID != "tsk_best" {
		t.Fatalf("expected tsk_best ranked #1, got %+v", matches[0])
	}
	if matches[0].Score <= matches[1].Score || matches[0].Score < 0.5 {
		t.Fatalf("expected tsk_best score > tsk_mid score and >= 0.5, got %v vs %v", matches[0].Score, matches[1].Score)
	}
	if len(matches[0].Files) != 6 {
		t.Fatalf("expected Files capped at 6, got %d: %v", len(matches[0].Files), matches[0].Files)
	}
	if matches[0].CompletedAt == "" || matches[0].Summary == "" {
		t.Fatalf("expected CompletedAt and Summary populated, got %+v", matches[0])
	}
}

func TestConflictDetection(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	target := domain.Task{
		ID:            "tsk_curr",
		Source:        domain.SourceLocal,
		ExternalID:    "ext_curr",
		Title:         "当前待派发任务",
		Status:        domain.StatusInbox,
		RepoPath:      `D:\Work\StarHelm`,
		BranchName:    "feat/smart-suite",
		WorkspacePath: "",
		Files: []domain.FileChange{
			{Path: "internal/scheduler/scheduler.go"},
			{Path: "internal/domain/models.go"},
		},
	}

	overlapTask := domain.Task{
		ID:         "tsk_overlap",
		Source:     domain.SourceLocal,
		ExternalID: "ext_overlap",
		Title:      "并发修改同一文件",
		Status:     domain.StatusReview,
		RepoPath:   `d:/work/starhelm/`,
		BranchName: "fix/other",
		Files: []domain.FileChange{
			{Path: `internal\scheduler\scheduler.go`},
		},
	}

	sameBranchTask := domain.Task{
		ID:            "tsk_same_branch",
		Source:        domain.SourceLocal,
		ExternalID:    "ext_same_branch",
		Title:         "同分支未隔离工作区",
		Status:        domain.StatusPaused,
		RepoPath:      `D:\Work\StarHelm`,
		BranchName:    "feat/smart-suite",
		WorkspacePath: "",
	}

	isolatedBranchTask := domain.Task{
		ID:            "tsk_isolated",
		Source:        domain.SourceLocal,
		ExternalID:    "ext_isolated",
		Title:         "同仓库活跃任务（独立worktree）",
		Status:        domain.StatusRunning,
		RepoPath:      `D:\Work\StarHelm`,
		BranchName:    "feat/other-branch",
		WorkspacePath: `D:\Work\.wt\isolated-1`,
	}

	doneTask := domain.Task{
		ID:         "tsk_done_ignore",
		Source:     domain.SourceLocal,
		ExternalID: "ext_done_ignore",
		Title:      "已完成任务不应报警",
		Status:     domain.StatusDone,
		RepoPath:   `D:\Work\StarHelm`,
		BranchName: "feat/smart-suite",
		Files:      []domain.FileChange{{Path: "internal/scheduler/scheduler.go"}},
	}

	for _, item := range []domain.Task{target, overlapTask, sameBranchTask, isolatedBranchTask, doneTask} {
		if err := st.SaveTask(ctx, item); err != nil {
			t.Fatalf("SaveTask %s: %v", item.ID, err)
		}
	}

	warnings, err := sched.DetectWorkspaceConflicts(ctx, target.ID, "", "")
	if err != nil {
		t.Fatalf("DetectWorkspaceConflicts error: %v", err)
	}
	if len(warnings) != 3 {
		t.Fatalf("expected 3 warnings (2 high + 1 medium), got %d: %+v", len(warnings), warnings)
	}

	byOther := map[string]domain.ConflictWarning{}
	for _, w := range warnings {
		byOther[w.OtherTaskID] = w
	}

	if w := byOther["tsk_overlap"]; w.Severity != "high" || w.SuggestedAction != "depend" || len(w.OverlapFiles) != 1 {
		t.Fatalf("unexpected overlap warning: %+v", w)
	}
	if w := byOther["tsk_same_branch"]; w.Severity != "high" || w.SuggestedAction != "worktree" {
		t.Fatalf("unexpected same-branch warning: %+v", w)
	}
	if w := byOther["tsk_isolated"]; w.Severity != "medium" || w.SuggestedAction != "worktree" {
		t.Fatalf("unexpected medium repo warning: %+v", w)
	}
	if _, ok := byOther["tsk_done_ignore"]; ok {
		t.Fatalf("completed task should not trigger conflict warning")
	}
}

func TestPreflightAnalysis(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	// Configure repos in settings
	cfg := domain.DefaultSettings()
	cfg.Repos = []domain.RepoEntry{
		{Name: "bffoona", Path: `D:\Work\bffoona`, IsGit: true},
		{Name: "starhelm", Path: `D:\Work\starhelm`, IsGit: true},
	}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// Seed QualityLessons in KV
	lessons := []domain.QualityLesson{
		{ID: "ls_1", Project: "OONA", Repo: "bffoona", Title: "分页需加稳定排序", Rule: "列表分页查询必须带 id 二级排序，避免翻页重复。", EvidenceCount: 3, Enabled: true},
		{ID: "ls_2", Project: "OONA", Title: "已禁用教训", Rule: "不应出现", EvidenceCount: 10, Enabled: false},
		{ID: "ls_3", Project: "OtherProj", Repo: "unrelated", Title: "无关项目教训", Rule: "硬件烧录前检查串口波特率", EvidenceCount: 5, Enabled: true},
	}
	rawLessons, _ := json.Marshal(lessons)
	if err := st.SetKV(ctx, "quality_lessons_v1", string(rawLessons)); err != nil {
		t.Fatalf("SetKV lessons: %v", err)
	}

	// Seed recent task & active conflict task in same project/repo
	doneAt := time.Now().UTC().Add(-1 * time.Hour)
	recent := domain.Task{
		ID:            "tsk_recent_oona",
		Source:        domain.SourceYunxiao,
		ExternalID:    "ext_recent_oona",
		Title:         "OONA 美甲列表接口修复",
		Description:   "修复分页重复问题",
		SourceProject: "OONA",
		RepoPath:      `D:\Work\bffoona`,
		BranchName:    "feat/oona-list",
		Status:        domain.StatusDone,
		CompletedAt:   &doneAt,
		Summary:       "增加了 id 稳定排序",
	}
	activeOther := domain.Task{
		ID:            "tsk_active_oona",
		Source:        domain.SourceYunxiao,
		ExternalID:    "ext_active_oona",
		Title:         "OONA 正在执行的改动",
		SourceProject: "OONA",
		RepoPath:      `D:\Work\bffoona`,
		Status:        domain.StatusRunning,
	}

	sparseTask := domain.Task{
		ID:              "tsk_sparse",
		Source:          domain.SourceYunxiao,
		ExternalID:      "ext_sparse",
		Title:           "改一下列表",
		Description:     "有问题",
		SourceProject:   "OONA",
		SourceRequester: "小王",
		Status:          domain.StatusInbox,
	}

	clearTask := domain.Task{
		ID:            "tsk_clear",
		Source:        domain.SourceYunxiao,
		ExternalID:    "ext_clear",
		Title:         "修复 OONA bffoona 社区美甲列表分页接口重复数据缺陷",
		Description:   "复现步骤：在测试环境打开社区首页，连续上拉翻页到第 3 页。\n接口：GET /api/v1/nail/feed 返回重复帖子，源码位置 internal/feed/service.go。\n预期验收标准：翻页结果按 create_time desc, id desc 稳定排序，连续翻 5 页无重复项，且补充单测覆盖。",
		SourceProject: "OONA",
		Status:        domain.StatusInbox,
	}

	for _, item := range []domain.Task{recent, activeOther, sparseTask, clearTask} {
		if err := st.SaveTask(ctx, item); err != nil {
			t.Fatalf("SaveTask %s: %v", item.ID, err)
		}
	}

	// 1. Sparse task preflight
	repSparse, err := sched.AnalyzeTaskPreflight(ctx, sparseTask.ID, "")
	if err != nil {
		t.Fatalf("AnalyzeTaskPreflight sparse error: %v", err)
	}
	if repSparse.ClarityLevel != "sparse" || repSparse.ClarityScore >= 45 {
		t.Fatalf("expected sparse clarity (<45), got level=%s score=%d", repSparse.ClarityLevel, repSparse.ClarityScore)
	}
	if len(repSparse.Issues) == 0 || repSparse.FollowUpDraft == "" || !strings.Contains(repSparse.FollowUpDraft, "@小王") {
		t.Fatalf("expected issues and polite followUpDraft with requester, got issues=%v draft=%q", repSparse.Issues, repSparse.FollowUpDraft)
	}
	if repSparse.SuggestedRepo != `D:\Work\bffoona` {
		t.Fatalf("expected SuggestedRepo D:\\Work\\bffoona, got %q", repSparse.SuggestedRepo)
	}
	if repSparse.SuggestedBranch == "" {
		t.Fatalf("expected non-empty SuggestedBranch")
	}
	if len(repSparse.Lessons) != 1 || repSparse.Lessons[0].ID != "ls_1" {
		t.Fatalf("expected only enabled matching lesson ls_1, got %+v", repSparse.Lessons)
	}
	if len(repSparse.Conflicts) == 0 {
		t.Fatalf("expected conflict detected against running bffoona task")
	}

	// 2. Clear task preflight
	repClear, err := sched.AnalyzeTaskPreflight(ctx, clearTask.ID, "")
	if err != nil {
		t.Fatalf("AnalyzeTaskPreflight clear error: %v", err)
	}
	if repClear.ClarityLevel != "good" || repClear.ClarityScore < 70 {
		t.Fatalf("expected good clarity (>=70), got level=%s score=%d issues=%v", repClear.ClarityLevel, repClear.ClarityScore, repClear.Issues)
	}
	if repClear.FollowUpDraft != "" {
		t.Fatalf("expected empty followUpDraft for clear task, got %q", repClear.FollowUpDraft)
	}
	if len(repClear.SimilarTasks) == 0 || repClear.SimilarTasks[0].TaskID != "tsk_recent_oona" {
		t.Fatalf("expected similar task tsk_recent_oona, got %+v", repClear.SimilarTasks)
	}
}

func TestSplitTaskProposalAndApply(t *testing.T) {
	sched, st, emitCount := intelTestNewScheduler(t)
	ctx := context.Background()

	listTask := domain.Task{
		ID:             "tsk_parent_list",
		Source:         domain.SourceYunxiao,
		ExternalID:     "ext_parent_list",
		Title:          "上线智能任务调度模块",
		Description:    "1. 定义领域模型与存储结构\n2. 实现预检与冲突检测核心逻辑\n3. 然后补充单元测试并完成验收",
		SourceProject:  "StarHelm",
		SourceChannel:  "研发组",
		SourceCategory: "需求",
		RepoPath:       `D:\Work\starhelm`,
		RepoLabel:      "starhelm",
		IsCodeTask:     true,
		Priority:       5,
		DueAt:          "2026-12-10",
		Status:         domain.StatusInbox,
	}
	shortTask := domain.Task{
		ID:             "tsk_parent_short",
		Source:         domain.SourceLocal,
		ExternalID:     "ext_parent_short",
		Title:          "修复登录态偶发失效缺陷",
		Description:    "用户反馈隔夜后需要重新登录。",
		SourceCategory: "缺陷",
		Status:         domain.StatusInbox,
	}
	for _, item := range []domain.Task{listTask, shortTask} {
		if err := st.SaveTask(ctx, item); err != nil {
			t.Fatalf("SaveTask %s: %v", item.ID, err)
		}
	}

	// 1. Offline heuristic list split
	prop, err := sched.SplitTaskProposal(ctx, listTask.ID, false)
	if err != nil {
		t.Fatalf("SplitTaskProposal list error: %v", err)
	}
	if len(prop.Items) != 3 {
		t.Fatalf("expected 3 split items, got %d: %+v", len(prop.Items), prop.Items)
	}
	if prop.Items[2].DependsOnIndex != 1 {
		t.Fatalf("expected sequential keyword on item 2 to depend on index 1, got %d", prop.Items[2].DependsOnIndex)
	}

	// 2. Offline heuristic 3-step engineering fallback for non-list bug
	propShort, err := sched.SplitTaskProposal(ctx, shortTask.ID, false)
	if err != nil {
		t.Fatalf("SplitTaskProposal short error: %v", err)
	}
	if len(propShort.Items) != 3 || propShort.Items[1].DependsOnIndex != 0 || propShort.Items[2].DependsOnIndex != 1 {
		t.Fatalf("expected 3-step chained bug workflow, got %+v", propShort.Items)
	}

	// 3. AI-powered split via mock OpenAI server
	mockAI := intelTestMockAIServer(t, `{"rationale":"按前后端边界拆分","items":[{"title":"后端接口实现","description":"新增预检 API","acceptance":"单测通过","dependsOnIndex":-1},{"title":"前端面板接入","description":"展示预检卡片","acceptance":"构建通过","dependsOnIndex":0}]}`)
	cfg := domain.DefaultSettings()
	cfg.PolishBaseURL = mockAI.URL
	cfg.PolishAPIKey = "test-key"
	cfg.PolishModel = "mock-gpt"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	propAI, err := sched.SplitTaskProposal(ctx, listTask.ID, true)
	if err != nil {
		t.Fatalf("SplitTaskProposal AI error: %v", err)
	}
	if len(propAI.Items) != 2 || !strings.Contains(propAI.Engine, "mock-gpt") {
		t.Fatalf("expected AI proposal with 2 items, got %+v", propAI)
	}

	// 4. ApplyTaskSplit inherits parent metadata and wires DependsOnTaskID + AutoDispatchOnDep
	beforeEmits := *emitCount
	created, err := sched.ApplyTaskSplit(ctx, listTask.ID, propAI.Items)
	if err != nil {
		t.Fatalf("ApplyTaskSplit error: %v", err)
	}
	if len(created) != 2 {
		t.Fatalf("expected 2 created tasks, got %d", len(created))
	}
	if !strings.HasPrefix(created[0].ID, "tsk_") || !strings.HasPrefix(created[1].ID, "tsk_") {
		t.Fatalf("expected tsk_ prefix IDs, got %q and %q", created[0].ID, created[1].ID)
	}
	if created[0].SourceProject != "StarHelm" || created[0].RepoPath != `D:\Work\starhelm` || created[0].Priority != 5 || created[0].DueAt != "2026-12-10" {
		t.Fatalf("expected inherited parent fields, got %+v", created[0])
	}
	if created[0].DependsOnTaskID != "" || created[0].AutoDispatchOnDep {
		t.Fatalf("first task should be independent, got dep=%q auto=%v", created[0].DependsOnTaskID, created[0].AutoDispatchOnDep)
	}
	if created[1].DependsOnTaskID != created[0].ID || !created[1].AutoDispatchOnDep {
		t.Fatalf("second task should depend on %q with AutoDispatchOnDep=true, got dep=%q auto=%v", created[0].ID, created[1].DependsOnTaskID, created[1].AutoDispatchOnDep)
	}
	if *emitCount <= beforeEmits {
		t.Fatalf("expected state:changed emitted")
	}

	// Verify persisted in SQLite
	loaded, err := st.GetTask(ctx, created[1].ID)
	if err != nil || loaded == nil || loaded.DependsOnTaskID != created[0].ID {
		t.Fatalf("expected persisted dependency in store, got %+v err=%v", loaded, err)
	}
}

func TestCheckpointAdvice(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. High-risk command task — even if AI claims low risk, safety invariant MUST force high + AutoApproveSafe=false
	highTask := domain.Task{
		ID:         "tsk_cp_high",
		Source:     domain.SourceLocal,
		ExternalID: "ext_cp_high",
		Title:      "清理旧数据表",
		Status:     domain.StatusNeedsMe,
	}
	if err := st.SaveTask(ctx, highTask); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCheckpoint(ctx, domain.Checkpoint{
		ID:        "cp_high_1",
		TaskID:    highTask.ID,
		RunID:     "run_1",
		Kind:      "permission",
		Title:     "执行数据库清理命令",
		Prompt:    "是否允许在 production 环境执行 DROP TABLE old_logs; ?",
		Command:   "psql -c 'DROP TABLE old_logs;'",
		Options:   []string{"允许执行", "取消并人工检查"},
		HighRisk:  false, // deliberately false to verify keyword detection catches DROP TABLE + production
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Mock AI attempting to dangerously mark it low risk & autoApproveSafe=true
	mockUnsafeAI := intelTestMockAIServer(t, `{"summary":"清理日志表","recommendedOption":"允许执行","riskLevel":"low","consequence":"删除旧表","autoApproveSafe":true}`)
	cfg := domain.DefaultSettings()
	cfg.PolishBaseURL = mockUnsafeAI.URL
	cfg.PolishAPIKey = "test-key"
	cfg.PolishModel = "mock-safety"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	advHigh, err := sched.AdviseCheckpoint(ctx, highTask.ID, true)
	if err != nil {
		t.Fatalf("AdviseCheckpoint high-risk error: %v", err)
	}
	if advHigh.RiskLevel != "high" || advHigh.AutoApproveSafe {
		t.Fatalf("high-risk safety invariant violated: %+v", advHigh)
	}

	// 2. Low-risk question with (Recommended) option (offline deterministic path)
	lowTask := domain.Task{
		ID:         "tsk_cp_low",
		Source:     domain.SourceLocal,
		ExternalID: "ext_cp_low",
		Title:      "选择测试框架风格",
		Status:     domain.StatusNeedsMe,
	}
	if err := st.SaveTask(ctx, lowTask); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCheckpoint(ctx, domain.Checkpoint{
		ID:        "cp_low_1",
		TaskID:    lowTask.ID,
		RunID:     "run_2",
		Kind:      "question",
		Title:     "确认日期显示格式",
		Prompt:    "列表页时间列希望显示哪种格式？",
		Options:   []string{"相对时间", "YYYY-MM-DD HH:mm (Recommended)"},
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	advLow, err := sched.AdviseCheckpoint(ctx, lowTask.ID, false)
	if err != nil {
		t.Fatalf("AdviseCheckpoint low-risk error: %v", err)
	}
	if advLow.RiskLevel != "low" || !advLow.AutoApproveSafe {
		t.Fatalf("expected low risk & AutoApproveSafe=true, got %+v", advLow)
	}
	if advLow.RecommendedOption != "YYYY-MM-DD HH:mm (Recommended)" {
		t.Fatalf("expected recommended option picked, got %q", advLow.RecommendedOption)
	}

	// 3. Task without checkpoint returns error
	noCPTask := domain.Task{ID: "tsk_no_cp", Source: domain.SourceLocal, ExternalID: "ext_no_cp", Title: "无节点", Status: domain.StatusRunning}
	if err := st.SaveTask(ctx, noCPTask); err != nil {
		t.Fatal(err)
	}
	if _, err := sched.AdviseCheckpoint(ctx, noCPTask.ID, false); err == nil {
		t.Fatalf("expected error when task has no active checkpoint")
	}

	// 4. Multi-question batch task: Question 2/3 (WTFP-1468) with same checkpoint ID must slice WTFP-1468 context,
	// ignore production/DB keywords from other subtasks in cp.Context, and echo QuestionPrompt for frontend cache safety.
	batchTask := domain.Task{
		ID:         "tsk_cp_batch",
		Source:     domain.SourceLocal,
		ExternalID: "ext_cp_batch",
		Title:      "批处理：oona-保存作品接口慢 等 4 项",
		Status:     domain.StatusNeedsMe,
	}
	if err := st.SaveTask(ctx, batchTask); err != nil {
		t.Fatal(err)
	}
	batchCtx := "1. WTFP-1507 (保存作品接口慢)\n生产环境实测读库慢，考虑新增贴纸引用表 DDL。\n\n2. WTFP-1468 (搜索支持搜索用户 ID)\n当前 community 搜用户仅查 nickname，可在 community 直接扩展 account_id 精确匹配，不重建 ES 索引。\n\n3. WTFP-1499 (新增用户留存口径)\n运营看板漏了白名单排除。\n"
	cpQ2 := domain.Checkpoint{
		ID:        "cp_shared_1",
		TaskID:    batchTask.ID,
		RunID:     "run_batch",
		Kind:      "question",
		Title:     "Orca 提问 (Question 2/3)",
		Prompt:    "Question 2/3: WTFP-1468 (搜索支持搜索用户 ID): 希望按哪种匹配与生效范围实现？",
		Context:   batchCtx,
		Options:   []string{"方案 A: 仅改 community 搜用户+联想 (Recommended)", "方案 B: 升级 ES 索引 mapping"},
		CreatedAt: now,
	}
	if err := st.SaveCheckpoint(ctx, cpQ2); err != nil {
		t.Fatal(err)
	}
	builtPrompt := intelBuildCheckpointPrompt(batchTask, cpQ2)
	if !strings.Contains(builtPrompt, "WTFP-1468") || !strings.Contains(builtPrompt, "community 搜用户仅查 nickname") {
		t.Fatalf("expected prompt to include WTFP-1468 question & sliced context, got:\n%s", builtPrompt)
	}
	if strings.Contains(builtPrompt, "新增贴纸引用表 DDL") || strings.Contains(builtPrompt, "WTFP-1499") {
		t.Fatalf("prompt should slice ONLY WTFP-1468 context and exclude WTFP-1507/WTFP-1499 sections, got:\n%s", builtPrompt)
	}
	advBatch, err := sched.AdviseCheckpoint(ctx, batchTask.ID, false)
	if err != nil {
		t.Fatalf("AdviseCheckpoint batch Q2 error: %v", err)
	}
	if advBatch.RiskLevel != "low" {
		t.Fatalf("unrelated '生产环境' in WTFP-1507 context must NOT poison WTFP-1468 riskLevel, got %q (%+v)", advBatch.RiskLevel, advBatch)
	}
	if advBatch.QuestionPrompt != cpQ2.Prompt || !strings.Contains(advBatch.Summary, "WTFP-1468") {
		t.Fatalf("expected advice anchored to WTFP-1468 prompt, got %+v", advBatch)
	}
}

func TestCrossReviewOnGitRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	sched, st, emitCount := intelTestNewScheduler(t)
	ctx := context.Background()

	// Create temporary git repo with initial commit
	repoDir := t.TempDir()
	intelTestRunGit(t, repoDir, "init")
	intelTestRunGit(t, repoDir, "config", "user.email", "tester@starhelm.local")
	intelTestRunGit(t, repoDir, "config", "user.name", "StarHelm Tester")

	srcPath := filepath.Join(repoDir, "service.go")
	if err := os.WriteFile(srcPath, []byte("package demo\n\nfunc Hello() string {\n\treturn \"ok\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	intelTestRunGit(t, repoDir, "add", ".")
	intelTestRunGit(t, repoDir, "commit", "-m", "init")

	// Introduce risky unstaged diff: hardcoded secret, debug print, TODO
	dirtyCode := `package demo

import "fmt"

func Hello() string {
	api_key := "sk-live-9876543210abcdef"
	fmt.Println("debug:", api_key)
	// TODO: remove temporary fallback
	return api_key
}
`
	if err := os.WriteFile(srcPath, []byte(dirtyCode), 0o644); err != nil {
		t.Fatal(err)
	}

	riskyTask := domain.Task{
		ID:            "tsk_review_risky",
		Source:        domain.SourceLocal,
		ExternalID:    "ext_review_risky",
		Title:         "接入第三方鉴权",
		Status:        domain.StatusReview,
		WorkspacePath: repoDir,
		Summary:       "",
		VerifyResult:  "",
		Files:         []domain.FileChange{{Path: "service.go"}},
	}
	if err := st.SaveTask(ctx, riskyTask); err != nil {
		t.Fatal(err)
	}

	beforeEmits := *emitCount
	findings, engine, err := sched.RunCrossReview(ctx, riskyTask.ID, false)
	if err != nil {
		t.Fatalf("RunCrossReview error: %v", err)
	}
	if engine != "本地静态审查" {
		t.Fatalf("expected static review engine, got %q", engine)
	}
	if *emitCount <= beforeEmits {
		t.Fatalf("expected state:changed emitted")
	}

	hasSecret, hasDebug, hasTodo, hasVerify, hasSummary := false, false, false, false, false
	for _, f := range findings {
		switch {
		case f.Severity == "high" && strings.Contains(f.Title, "密钥") && f.File == "service.go" && f.Line > 0:
			hasSecret = true
		case strings.Contains(f.Title, "调试打印"):
			hasDebug = true
		case strings.Contains(f.Title, "TODO"):
			hasTodo = true
		case f.Severity == "medium" && strings.Contains(f.Title, "验证"):
			hasVerify = true
		case strings.Contains(f.Title, "摘要"):
			hasSummary = true
		}
	}
	if !hasSecret || !hasDebug || !hasTodo || !hasVerify || !hasSummary {
		t.Fatalf("missing expected static findings (secret=%v debug=%v todo=%v verify=%v summary=%v): %+v",
			hasSecret, hasDebug, hasTodo, hasVerify, hasSummary, findings)
	}

	loaded, err := st.GetTask(ctx, riskyTask.ID)
	if err != nil || loaded == nil {
		t.Fatalf("reload riskyTask: %v", err)
	}
	if loaded.CrossReviewStatus != "issues" || len(loaded.ReviewFindings) != len(findings) {
		t.Fatalf("expected persisted CrossReviewStatus=issues & findings, got status=%q count=%d", loaded.CrossReviewStatus, len(loaded.ReviewFindings))
	}

	// Clean task with verification & summary & clean repo -> "passed"
	cleanRepo := t.TempDir()
	cleanTask := domain.Task{
		ID:            "tsk_review_clean",
		Source:        domain.SourceLocal,
		ExternalID:    "ext_review_clean",
		Title:         "文案修正",
		Status:        domain.StatusReview,
		WorkspacePath: cleanRepo,
		Summary:       "修正了提示文案中的错别字。",
		VerifyResult:  "go test ./... passed (exit 0)",
	}
	if err := st.SaveTask(ctx, cleanTask); err != nil {
		t.Fatal(err)
	}
	cleanFindings, _, err := sched.RunCrossReview(ctx, cleanTask.ID, false)
	if err != nil {
		t.Fatalf("RunCrossReview clean error: %v", err)
	}
	if len(cleanFindings) != 0 {
		t.Fatalf("expected 0 findings on clean task, got %+v", cleanFindings)
	}
	loadedClean, _ := st.GetTask(ctx, cleanTask.ID)
	if loadedClean.CrossReviewStatus != "passed" {
		t.Fatalf("expected CrossReviewStatus=passed, got %q", loadedClean.CrossReviewStatus)
	}
}

func TestQuickCaptureParsing(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	cfg := domain.DefaultSettings()
	cfg.Repos = []domain.RepoEntry{
		{Name: "StarHelm", Path: `D:\mywork\starhelm`, IsGit: true},
		{Name: "bffoona", Path: `D:\Work\bffoona`, IsGit: true},
	}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:            "tsk_proj_seed",
		Source:        domain.SourceYunxiao,
		ExternalID:    "ext_proj_seed",
		Title:         "历史任务",
		SourceProject: "OONA社区",
		Status:        domain.StatusDone,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Urgent error note with hashtags and project name
	rawUrgent := "紧急：线上 bffoona 支付回调报错 502 #支付 #线上事故 #ff00aa\n堆栈显示 connection reset by peer，影响下单闭环。"
	draft, err := sched.ParseQuickCapture(ctx, rawUrgent, false)
	if err != nil {
		t.Fatalf("ParseQuickCapture urgent error: %v", err)
	}
	if draft.Priority != 5 {
		t.Fatalf("expected priority 5 for urgent/online error, got %d", draft.Priority)
	}
	if draft.Project != "bffoona" {
		t.Fatalf("expected project bffoona, got %q", draft.Project)
	}
	if len([]rune(draft.Title)) == 0 || len([]rune(draft.Title)) > 49 {
		t.Fatalf("unexpected title length: %q", draft.Title)
	}
	if len(draft.Tags) != 2 || draft.Tags[0] != "支付" || draft.Tags[1] != "线上事故" {
		t.Fatalf("expected 2 hashtags (excluding hex color), got %v", draft.Tags)
	}

	// 2. Important today task matching task SourceProject
	draftMed, err := sched.ParseQuickCapture(ctx, "今天需要把 OONA社区 的运营活动 banner 配置上线，重要！", false)
	if err != nil {
		t.Fatalf("ParseQuickCapture med error: %v", err)
	}
	if draftMed.Priority != 3 || draftMed.Project != "OONA社区" {
		t.Fatalf("expected priority=3 project=OONA社区, got prio=%d proj=%q", draftMed.Priority, draftMed.Project)
	}

	// 3. Empty text with image vs without image
	draftImg, err := sched.ParseQuickCapture(ctx, "   ", true)
	if err != nil || draftImg.Title == "" {
		t.Fatalf("expected default screenshot draft, got %+v err=%v", draftImg, err)
	}
	if _, err := sched.ParseQuickCapture(ctx, "   ", false); err == nil {
		t.Fatalf("expected error on empty text without image")
	}

	// 4. UTF-8 truncation helper safety check (no invalid UTF-8 / replacement char)
	longCJK := strings.Repeat("中文测试日志行\n", 2000)
	trunc := intelTruncateUTF8Bytes(longCJK, 12*1024)
	if !utf8.ValidString(trunc) || strings.ContainsRune(trunc, utf8.RuneError) {
		t.Fatalf("intelTruncateUTF8Bytes produced invalid UTF-8")
	}

	// 5. AI path via mock server
	mockAI := intelTestMockAIServer(t, `{"title":"修复支付回调 502 超时","description":"排查 bffoona 支付回调超时并增加重试机制","priority":5,"project":"bffoona","tags":["支付","稳定性"]}`)
	cfg.PolishBaseURL = mockAI.URL
	cfg.PolishAPIKey = "test-key"
	cfg.PolishModel = "mock-fast"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	draftAI, err := sched.ParseQuickCapture(ctx, rawUrgent, true)
	if err != nil {
		t.Fatalf("ParseQuickCapture AI error: %v", err)
	}
	if draftAI.Title != "修复支付回调 502 超时" || draftAI.Priority != 5 || !strings.Contains(draftAI.Engine, "mock-fast") {
		t.Fatalf("unexpected AI quick capture draft: %+v", draftAI)
	}
}
