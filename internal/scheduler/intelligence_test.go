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
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type intelNoopAdapter struct{}

func (intelNoopAdapter) ID() string   { return "noop" }
func (intelNoopAdapter) Name() string { return "Noop" }
func (intelNoopAdapter) FetchOpen(context.Context, domain.AppSettings) (sources.FetchResult, error) {
	return sources.FetchResult{Complete: true}, nil
}
func (intelNoopAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) (domain.Task, error) {
	return t, nil
}
func (intelNoopAdapter) UpdateRemoteTask(context.Context, domain.AppSettings, domain.Task) error {
	return nil
}
func (intelNoopAdapter) Writeback(context.Context, domain.AppSettings, domain.Task, string) (string, error) {
	return "", nil
}

func intelTestNewScheduler(t *testing.T) (*Scheduler, *store.Store, *int) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	emitCount := 0
	sched := New(st, probe.New(), sources.NewSyncer(st, intelNoopAdapter{}), agents.NewRegistry(), nil, func(ev string, _ any) {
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

type mockReqSplitAdapter struct {
	intelNoopAdapter
	mu            sync.Mutex
	failTitleOnce string
	failedOnce    bool
	nextSeq       int
	createdReqs   []sources.CreateLinkedWorkItemRequest
	depLinks      [][2]string
	statusMap     map[string]sources.SplitChildStatusUpdate
	openTasks     []domain.Task
}

func (m *mockReqSplitAdapter) FetchOpen(context.Context, domain.AppSettings) (sources.FetchResult, error) {
	return sources.FetchResult{Tasks: m.openTasks, Complete: true}, nil
}

func (m *mockReqSplitAdapter) ID() string { return "yunxiao" }

func (m *mockReqSplitAdapter) FetchSplitContext(_ context.Context, _ domain.AppSettings, parent domain.Task) sources.YunxiaoSplitContext {
	return sources.YunxiaoSplitContext{
		CanCreate:       true,
		OrgID:           "org_1",
		ProjectID:       parent.SourceProjectID,
		ProjectName:     parent.SourceProject,
		CurrentUserID:   "uid_me",
		CurrentUserName: "我自己",
		Members: []domain.TaskMemberOption{
			{ID: "uid_me", Name: "我自己", Role: "我"},
			{ID: "uid_app", Name: "陈念鹏", Role: "本项目成员"},
			{ID: "uid_algo", Name: "欧阳文", Role: "本项目成员"},
		},
		WorkitemTypes: []domain.YunxiaoWorkitemTypeOption{
			{ID: "wt_task", Name: "研发任务", Category: "Task"},
			{ID: "wt_req", Name: "产品需求", Category: "Req"},
		},
		DefaultTaskTypeID: "wt_task",
		DefaultReqTypeID:  "wt_req",
	}
}

func (m *mockReqSplitAdapter) CreateLinkedSubWorkItem(_ context.Context, _ domain.AppSettings, parent domain.Task, req sources.CreateLinkedWorkItemRequest) (sources.CreateLinkedWorkItemResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failTitleOnce != "" && strings.Contains(req.Title, m.failTitleOnce) && !m.failedOnce {
		m.failedOnce = true
		return sources.CreateLinkedWorkItemResult{}, os.ErrDeadlineExceeded
	}
	m.nextSeq++
	m.createdReqs = append(m.createdReqs, req)
	id := "yx_sub_" + string(rune('0'+m.nextSeq))
	serial := "WTFP-200" + string(rune('0'+m.nextSeq))
	return sources.CreateLinkedWorkItemResult{
		OrgID:            "org_1",
		ProjectID:        parent.SourceProjectID,
		ProjectName:      parent.SourceProject,
		WorkitemID:       id,
		SerialNumber:     serial,
		URL:              "https://devops.aliyun.com/projex/project/" + parent.SourceProjectID + "/workitem/" + id,
		Status:           "待处理",
		WorkitemTypeID:   req.WorkitemTypeID,
		WorkitemTypeName: "研发任务",
		WorkitemCategory: req.WorkitemCategory,
		RelationType:     "PARENT_CHILD",
		AssignedToID:     req.AssigneeID,
	}, nil
}

func (m *mockReqSplitAdapter) LinkWorkItemDependency(_ context.Context, _ domain.AppSettings, _, dependentID, prerequisiteID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.depLinks = append(m.depLinks, [2]string{dependentID, prerequisiteID})
	return nil
}

func (m *mockReqSplitAdapter) RefreshSplitChildrenStatuses(_ context.Context, _ domain.AppSettings, _ string, _ []domain.SplitChildRecord) map[string]sources.SplitChildStatusUpdate {
	return m.statusMap
}

func TestRequirementSplitCollaborationWithMockYunxiao(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	mockYX := &mockReqSplitAdapter{
		failTitleOnce: "APP",
		statusMap: map[string]sources.SplitChildStatusUpdate{
			"yx_sub_1": {YunxiaoID: "yx_sub_1", Status: "开发中", AssigneeID: "uid_algo", AssigneeName: "欧阳文"},
			"yx_sub_2": {YunxiaoID: "yx_sub_2", Status: "已完成", AssigneeID: "uid_me", AssigneeName: "我自己"},
		},
	}
	sched := New(st, probe.New(), sources.NewSyncer(st, mockYX), agents.NewRegistry(), nil, nil)
	ctx := context.Background()

	// Seed remembered algorithm assignee to verify auto-prefill
	cfg := domain.DefaultSettings()
	cfg.SplitRoleAssignees = map[string]domain.SplitRoleAssignee{
		"algorithm": {ID: "uid_algo", Name: "欧阳文"},
	}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	parent := domain.Task{
		ID:              "tsk_prod_req_1",
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx_req_1500",
		SourceOrgID:     "org_1",
		SourceProjectID: "proj_oona",
		SourceProject:   "OONA",
		SourceLabel:     "云效 · WTFP-1500",
		SourceCategory:  "需求",
		SourceURL:       "https://devops.aliyun.com/projex/project/proj_oona/workitem/yx_req_1500",
		Title:           "首页作品卡片支持视觉风格标签筛选",
		Description:     "产品需求：1）需要算法提供视觉识别风格打标接口；2）后端新增作品筛选 API 与索引查询；3）APP 端首页增加标签栏交互与接口联调。",
		Status:          domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("SaveTask parent: %v", err)
	}

	// 1. Offline requirement proposal recognizes Algorithm + Backend(self) + APP with right defaults
	prop, err := sched.SplitTaskProposalWithMode(ctx, parent.ID, false, "requirement")
	if err != nil {
		t.Fatalf("SplitTaskProposalWithMode: %v", err)
	}
	if prop.Mode != "requirement" || !prop.CanCreateYunxiao || len(prop.Items) != 3 {
		t.Fatalf("unexpected proposal: mode=%q canYX=%v items=%d (%+v)", prop.Mode, prop.CanCreateYunxiao, len(prop.Items), prop.Items)
	}
	if prop.Items[0].Role != "algorithm" || prop.Items[0].AssigneeID != "uid_algo" || !prop.Items[0].CreateYunxiao || *prop.Items[0].CreateLocalTask {
		t.Fatalf("algorithm item should prefill saved assignee, create Yunxiao, and stay off local inbox: %+v", prop.Items[0])
	}
	if prop.Items[1].Role != "backend_self" || prop.Items[1].AssigneeID != "uid_me" || !prop.Items[1].CreateYunxiao || !*prop.Items[1].CreateLocalTask {
		t.Fatalf("backend_self item should prefill self, create Yunxiao AND local inbox task: %+v", prop.Items[1])
	}
	if prop.Items[2].Role != "app" || prop.Items[2].OwnerScope != "other" || *prop.Items[2].CreateLocalTask {
		t.Fatalf("app item should be other-owned and off local inbox: %+v", prop.Items[2])
	}
	// User assigns APP item to 陈念鹏 before applying
	prop.Items[2].AssigneeID = "uid_app"
	prop.Items[2].AssigneeName = "陈念鹏"

	// 2. ApplyTaskSplitEx: APP intentionally fails once on Yunxiao; Algorithm & Backend succeed cleanly!
	res, err := sched.ApplyTaskSplitEx(ctx, parent.ID, prop.Items)
	if err != nil {
		t.Fatalf("ApplyTaskSplitEx: %v", err)
	}
	if res.YunxiaoCreated != 2 || res.YunxiaoFailed != 1 {
		t.Fatalf("expected 2 created + 1 failed Yunxiao items, got created=%d failed=%d", res.YunxiaoCreated, res.YunxiaoFailed)
	}
	if len(res.CreatedLocal) != 1 {
		t.Fatalf("only self-owned backend task should enter user's local inbox, got %d", len(res.CreatedLocal))
	}
	if res.CreatedLocal[0].Source != domain.SourceYunxiao || res.CreatedLocal[0].ExternalID == "" {
		t.Fatalf("self local task should bind to its created Yunxiao workitem ID, got %+v", res.CreatedLocal[0])
	}
	algoYXID := res.SplitChildren[0].YunxiaoID
	beYXID := res.SplitChildren[1].YunxiaoID
	if algoYXID == "" || beYXID == "" || res.CreatedLocal[0].ExternalID != beYXID {
		t.Fatalf("expected algo=%q backend=%q localExt=%q", algoYXID, beYXID, res.CreatedLocal[0].ExternalID)
	}
	if len(mockYX.depLinks) != 1 || mockYX.depLinks[0] != [2]string{beYXID, algoYXID} {
		t.Fatalf("expected backend Yunxiao task to DEPEND_ON algorithm task, got %+v", mockYX.depLinks)
	}
	// Verify newly assigned APP role was remembered into AppSettings (and backend_self was NOT overwritten!)
	savedCfg, _ := st.LoadSettings(ctx)
	if savedCfg.SplitRoleAssignees["app"].ID != "uid_app" || savedCfg.SplitRoleAssignees["app"].Name != "陈念鹏" {
		t.Fatalf("expected APP assignee remembered in settings, got %+v", savedCfg.SplitRoleAssignees)
	}

	// Verify parent requirement persists all 3 SplitChildren for traceability
	reloadedParent, _ := st.GetTask(ctx, parent.ID)
	if reloadedParent == nil || len(reloadedParent.SplitChildren) != 3 {
		t.Fatalf("expected 3 persisted SplitChildren on parent, got %+v", reloadedParent)
	}
	failedAppID := reloadedParent.SplitChildren[2].ID
	if reloadedParent.SplitChildren[2].SyncError == "" {
		t.Fatalf("expected SyncError recorded on failed APP child")
	}

	// 3. Retry failed APP child -> succeeds without duplicating Algorithm/Backend, AND wires DEPEND_ON -> Backend!
	retried, err := sched.RetrySplitChildYunxiao(ctx, parent.ID, failedAppID)
	if err != nil {
		t.Fatalf("RetrySplitChildYunxiao: %v", err)
	}
	if retried.YunxiaoID == "" || retried.SyncError != "" || retried.RelationType != "PARENT_CHILD" {
		t.Fatalf("unexpected retried child: %+v", retried)
	}
	if len(mockYX.depLinks) != 2 || mockYX.depLinks[1] != [2]string{retried.YunxiaoID, beYXID} {
		t.Fatalf("expected retried APP task to DEPEND_ON backend task, got %+v", mockYX.depLinks)
	}

	// 4. RefreshSplitChildren updates live Yunxiao statuses on parent traceability records
	mockYX.statusMap = map[string]sources.SplitChildStatusUpdate{
		algoYXID: {YunxiaoID: algoYXID, Status: "开发中", AssigneeID: "uid_algo", AssigneeName: "欧阳文"},
		beYXID:   {YunxiaoID: beYXID, Status: "已完成", AssigneeID: "uid_me", AssigneeName: "我自己"},
	}
	refreshed, updCnt, err := sched.RefreshSplitChildren(ctx, parent.ID)
	if err != nil || updCnt != 2 {
		t.Fatalf("RefreshSplitChildren: err=%v updCnt=%d", err, updCnt)
	}
	if refreshed[0].YunxiaoStatus != "开发中" || refreshed[1].YunxiaoStatus != "已完成" {
		t.Fatalf("expected live Yunxiao statuses refreshed, got %+v", refreshed)
	}

	// 5. Syncer anti-pollution check: if Yunxiao returns the colleague-assigned Algorithm subtask in FetchOpen,
	// it MUST NOT be imported into user's inbox, and instead updates parent.SplitChildren status live!
	mockYX.openTasks = []domain.Task{
		{
			Source: domain.SourceYunxiao, ExternalID: algoYXID, Title: "[算法] 同步回来不应污染待办",
			SourceStatus: "测试中", SourceAssignee: "欧阳文", Status: domain.StatusInbox,
		},
	}
	syncer := sources.NewSyncer(st, mockYX)
	_, newlyAdded := syncer.SyncAllWithNew(ctx, savedCfg)
	if len(newlyAdded) != 0 {
		t.Fatalf("colleague-assigned split child must NOT be imported into inbox, got %+v", newlyAdded)
	}
	afterSyncParent, _ := st.GetTask(ctx, parent.ID)
	if afterSyncParent.SplitChildren[0].YunxiaoStatus != "测试中" {
		t.Fatalf("expected opportunistic status sync on parent SplitChildren, got %q", afterSyncParent.SplitChildren[0].YunxiaoStatus)
	}

	// 6. Forward dependency (item 0 depends on item 1) + cycle breaking + ClearSplitRoleAssignee + RemoveSplitChild
	fwdTrue := true
	fwdRes, err := sched.ApplyTaskSplitEx(ctx, parent.ID, []domain.SubtaskSplitItem{
		{Title: "后执行项", Role: "backend_self", OwnerScope: "self", CreateLocalTask: &fwdTrue, DependsOnIndex: 1},
		{Title: "先执行项", Role: "backend_self", OwnerScope: "self", CreateLocalTask: &fwdTrue, DependsOnIndex: -1},
	})
	if err != nil || len(fwdRes.CreatedLocal) != 2 {
		t.Fatalf("forward dep ApplyTaskSplitEx failed: err=%v res=%+v", err, fwdRes)
	}
	if fwdRes.CreatedLocal[0].DependsOnTaskID != fwdRes.CreatedLocal[1].ID {
		t.Fatalf("expected forward dependency wired (0 -> 1), got dep=%q want=%q", fwdRes.CreatedLocal[0].DependsOnTaskID, fwdRes.CreatedLocal[1].ID)
	}
	cleared, err := sched.ClearSplitRoleAssignee(ctx, "app")
	if err != nil || cleared["app"].ID != "" {
		t.Fatalf("expected app default assignee cleared, got %+v err=%v", cleared, err)
	}
	remaining, err := sched.RemoveSplitChild(ctx, parent.ID, fwdRes.SplitChildren[0].ID)
	if err != nil || len(remaining) != 4 {
		t.Fatalf("expected 4 remaining split children after removal, got %d err=%v", len(remaining), err)
	}
}

func TestPrepareTaskSplitAndLockedRolesWithAttachments(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	repoDir := t.TempDir()
	docPath := filepath.Join(t.TempDir(), "spec.md")
	if err := os.WriteFile(docPath, []byte("# 活动标签推荐刷新\n- 仅后端 bffoona 透传 refresh 参数\n- APP 侧无需改动\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(t.TempDir(), "wireframe.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, 0o644); err != nil {
		t.Fatal(err)
	}

	mockYX := &mockReqSplitAdapter{}
	sched := New(st, probe.New(), sources.NewSyncer(st, mockYX), agents.NewRegistry(), nil, nil)
	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.Repos = []domain.RepoEntry{{Name: "bffoona", Path: repoDir, Default: true}}
		return nil
	})

	parent := domain.Task{
		ID:              "tsk_req_lock_1",
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx_req_lock_1",
		SourceOrgID:     "org_1",
		SourceProjectID: "proj_1",
		SourceProject:   "APP & Darwin",
		SourceCategory:  "需求",
		Title:           "首页社区设置的活动标签下也需接入刷新推荐",
		Description:     "活动标签刷新接入推荐",
		Status:          domain.StatusInbox,
		Comments: []domain.TaskComment{
			{Author: "Protea", CreatedAt: "12-11 11:20", Content: "APP 已有 refresh 参数，确认后端透传即可"},
		},
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatal(err)
	}
	// Another local Yunxiao task assigned to 郭奕晗 -> PrepareTaskSplit must merge 郭奕晗 into Members!
	other := domain.Task{
		ID:               "tsk_yx_gyh",
		Source:           domain.SourceYunxiao,
		ExternalID:       "yx_other_1",
		SourceProjectID:  "proj_1",
		SourceAssignee:   "郭奕晗",
		SourceAssigneeID: "uid_gyh",
		Title:            "历史任务",
		Status:           domain.StatusDone,
	}
	if err := st.SaveTask(ctx, other); err != nil {
		t.Fatal(err)
	}

	// 1. PrepareTaskSplit returns members (including locally observed 郭奕晗) + repoPath without running AI (Items empty).
	prep, err := sched.PrepareTaskSplit(ctx, parent.ID, "")
	if err != nil {
		t.Fatalf("PrepareTaskSplit: %v", err)
	}
	if len(prep.Items) != 0 {
		t.Fatalf("PrepareTaskSplit must not auto-generate items, got %d", len(prep.Items))
	}
	if prep.RepoPath != repoDir {
		t.Fatalf("expected default RepoPath %q, got %q", repoDir, prep.RepoPath)
	}
	foundGYH := false
	for _, m := range prep.Members {
		if m.Name == "郭奕晗" && m.ID == "uid_gyh" {
			foundGYH = true
		}
	}
	if !foundGYH {
		t.Fatalf("expected 郭奕晗 merged into PrepareTaskSplit members, got %+v", prep.Members)
	}

	// 2. SplitTaskProposalWithOptions with LockedRoles strictly constrains roles to backend_self + algorithm (never adds APP!).
	prop, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
		UseAI:       false,
		Mode:        "requirement",
		ExtraPrompt: "仅后端与算法配合，APP 不改",
		LockedRoles: []string{"backend_self", "algorithm"},
		InspectCode: true,
		RepoPath:    repoDir,
		FilePaths:   []string{docPath, imgPath},
	})
	if err != nil {
		t.Fatalf("SplitTaskProposalWithOptions: %v", err)
	}
	roleSet := map[string]bool{}
	for _, it := range prop.Items {
		roleSet[it.Role] = true
		if it.Role != "backend_self" && it.Role != "algorithm" {
			t.Fatalf("unexpected unlocked role %q in locked split result: %+v", it.Role, prop.Items)
		}
	}
	if !roleSet["backend_self"] || !roleSet["algorithm"] {
		t.Fatalf("expected both locked roles (backend_self, algorithm) present, got %+v", roleSet)
	}

	// 3. Prompt builder embeds ExtraPrompt, LockedRoles, Comments, text file excerpt, image path, and code inspection rule.
	files := intelCollectSplitReferenceFiles(parent, []string{docPath, imgPath}, false)
	// Also verify FilePathsExplicit=true strictly honors user file removals (empty list must NOT re-add task attachments/media).
	taskWithAtt := parent
	taskWithAtt.Attachments = []domain.Attachment{{ID: "a1", Name: "spec.md", StoredPath: docPath}}
	if got := intelCollectSplitReferenceFiles(taskWithAtt, []string{}, true); len(got) != 0 {
		t.Fatalf("expected FilePathsExplicit=true with empty list to exclude removed attachments, got %+v", got)
	}
	prompt := intelBuildSplitPromptWithOptions(parent, "requirement", domain.DefaultSettings(), sources.YunxiaoSplitContext{CurrentUserName: "冯彰显"}, domain.SplitProposalOptions{
		ExtraPrompt: "仅后端与算法配合，APP 不改",
		InspectCode: true,
	}, []string{"backend_self", "algorithm"}, files, "纯服务端透传不拆 APP", []string{"- 需求「首页推荐接入」→ 最终拆为：[后端（自己）/冯彰显] 推荐透传"}, "repos", []intelSplitRepoTarget{{Name: "bffoona", Path: repoDir}}, true)
	for _, want := range []string{
		"仅后端与算法配合，APP 不改",
		"已锁定涉及端",
		"APP 已有 refresh 参数",
		"仅后端 bffoona 透传 refresh 参数",
		"wireframe.png",
		"多仓库只读代码查证",
		"冯彰显",
		"纯服务端透传不拆 APP",
		"同项目历史真实拆单参考",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected split prompt to contain %q", want)
		}
	}
}

func TestSplitProjectRulesHistoryExamplesLockedMergeAndContradictionAudit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "SPLIT_RULES.md"), []byte("仓库约定：bffoona 兼容改动不拆 APP。"), 0o644); err != nil {
		t.Fatal(err)
	}
	attPath := filepath.Join(t.TempDir(), "prd.md")
	if err := os.WriteFile(attPath, []byte("PRD 摘要"), 0o644); err != nil {
		t.Fatal(err)
	}

	mockYX := &mockReqSplitAdapter{}
	sched := New(st, probe.New(), sources.NewSyncer(st, mockYX), agents.NewRegistry(), nil, nil)
	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.Repos = []domain.RepoEntry{{Name: "bffoona", Path: repoDir, Default: true}}
		return nil
	})

	// 1. Save project split rules & seed historical splits + "不拆" case in same project.
	if saved, err := sched.SaveSplitProjectRules(ctx, "proj_1", "纯后端透传策略一律不拆 APP；算法改动指派欧阳文。"); err != nil || saved == "" {
		t.Fatalf("SaveSplitProjectRules failed: saved=%q err=%v", saved, err)
	}
	now := time.Now().UTC()
	_ = st.SaveTask(ctx, domain.Task{
		ID:              "tsk_hist_1",
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx_hist_1",
		SourceProjectID: "proj_1",
		SourceProject:   "APP & Darwin",
		Title:           "首页社区推荐流接入刷新参数",
		Status:          domain.StatusDone,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "c1", Role: "backend_self", RoleLabel: "后端（自己）", AssigneeName: "冯彰显", Title: "后端透传 refresh 参数"},
			{ID: "c2", Role: "algorithm", RoleLabel: "算法支持", AssigneeName: "欧阳文", Title: "算法支持活动刷新策略"},
		},
		UpdatedAt: now.Add(-2 * time.Hour),
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:              "tsk_hist_2",
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx_hist_2",
		SourceProjectID: "proj_1",
		SourceProject:   "APP & Darwin",
		Title:           "社区标签顺序微调",
		Status:          domain.StatusDone,
		SplitReviewed:   true,
		SplitReviewNote: "纯后端配置，不拆",
		UpdatedAt:       now.Add(-1 * time.Hour),
	})
	parent := domain.Task{
		ID:              "tsk_cur_1",
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx_cur_1",
		SourceProjectID: "proj_1",
		SourceProject:   "APP & Darwin",
		SourceCategory:  "需求",
		Title:           "首页社区设置的活动标签下也需接入刷新推荐",
		Status:          domain.StatusInbox,
		SourceMedia: []domain.SourceMedia{
			{ID: "m1", Name: "prd.md", LocalPath: attPath, Source: "yunxiao"},
		},
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatal(err)
	}

	prep, err := sched.PrepareTaskSplit(ctx, parent.ID, "requirement")
	if err != nil {
		t.Fatalf("PrepareTaskSplit: %v", err)
	}
	if !strings.Contains(prep.ProjectSplitRules, "纯后端透传策略一律不拆 APP") {
		t.Fatalf("expected persisted ProjectSplitRules, got %q", prep.ProjectSplitRules)
	}
	if prep.HistoryMatchCount != 2 {
		t.Fatalf("expected 2 historical split examples, got %d", prep.HistoryMatchCount)
	}
	if len(prep.AutoRefFiles) != 1 || prep.AutoRefFiles[0].Name != "prd.md" {
		t.Fatalf("expected auto-discovered remote media file prd.md, got %+v", prep.AutoRefFiles)
	}
	cfgNow, _ := st.LoadSettings(ctx)
	_, _, combinedRules := intelResolveProjectSplitRules(parent, cfgNow, sources.YunxiaoSplitContext{ProjectID: "proj_1"}, repoDir, "")
	if !strings.Contains(combinedRules, "纯后端透传策略一律不拆 APP") || !strings.Contains(combinedRules, "bffoona 兼容改动不拆 APP") {
		t.Fatalf("expected combined rules to include both project rules and SPLIT_RULES.md, got %q", combinedRules)
	}

	// 2. Locked draft item preservation during incremental re-split.
	prop := domain.SubtaskSplitProposal{
		Engine: "Claude Code",
		Items: []domain.SubtaskSplitItem{
			{Role: "algorithm", Title: "算法-支持活动标签刷新", Description: "新增活动场景入参", Rationale: "算法侧需区分活动流", DependsOnIndex: -1},
		},
	}
	lockedDraft := []domain.SubtaskSplitItem{
		{Role: "backend_self", Title: "后端-我已改好的锁定标题", Description: "我手写的精确描述", AssigneeID: "u_me", AssigneeName: "冯彰显", Locked: true, DependsOnIndex: -1},
		{Role: "app", Title: "旧草稿未锁定项", Description: "应该被替换", Locked: false, DependsOnIndex: 0},
	}
	intelMergeLockedDraftItems(&prop, lockedDraft, cfgNow)
	if len(prop.Items) != 2 || !prop.Items[0].Locked || prop.Items[0].Title != "后端-我已改好的锁定标题" || prop.Items[0].Description != "我手写的精确描述" {
		t.Fatalf("expected locked draft item preserved verbatim + new algorithm item kept, got %+v", prop.Items)
	}
	// Locked item must survive even when LockedRoles only specifies a different role.
	intelEnforceLockedSplitRoles(&prop, []string{"algorithm"}, parent, cfgNow)
	if len(prop.Items) != 2 || !prop.Items[0].Locked || prop.Items[0].Title != "后端-我已改好的锁定标题" {
		t.Fatalf("expected locked item to survive intelEnforceLockedSplitRoles, got %+v", prop.Items)
	}

	// 3. Self-contradiction & low-confidence audit catches exact screenshot contradiction (#1 says 前端无需额外适配 while #2 splits APP).
	badProp := domain.SubtaskSplitProposal{
		Engine: "Claude Code",
		Items: []domain.SubtaskSplitItem{
			{
				Role:        "backend_self",
				Title:       "社区-活动标签接入刷新推荐",
				Description: "活动标签推荐流接上刷新逻辑。",
				Acceptance:  "接口返回结构不变，前端无需额外适配字段。",
				Rationale:   "bffoona 活动接口未透传 refresh",
			},
			{
				Role:        "app",
				Title:       "APP-首页活动标签下拉刷新走推荐刷新",
				Description: "下拉刷新带上 refresh 参数",
				Rationale:   "", // missing evidence in code-inspected mode
			},
		},
	}
	intelValidateSplitProposal(&badProp, true, cfgNow)
	if len(badProp.Warnings) == 0 || !strings.Contains(badProp.Warnings[0], "自检发现矛盾") {
		t.Fatalf("expected self-contradiction warning on proposal, got %+v", badProp.Warnings)
	}
	if !strings.Contains(badProp.Items[1].Warning, "矛盾") {
		t.Fatalf("expected contradiction warning attached to conflicting APP item #2, got %q", badProp.Items[1].Warning)
	}
}

func TestSplitCodeInspectMultiRepoAutoAndMultiTurnRefinement(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	repoA := t.TempDir()
	repoB := t.TempDir()
	repoC := t.TempDir()
	cfg := domain.DefaultSettings()
	cfg.Repos = []domain.RepoEntry{
		{Name: "admin-web", Path: repoA},
		{Name: "bffoona-service", Path: repoB},
		{Name: "darwin-algo", Path: repoC},
	}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	parent := domain.Task{
		ID:            "tsk_split_v103",
		Source:        domain.SourceYunxiao,
		ExternalID:    "WTFP-1999",
		SourceProject: "APP & Darwin",
		Title:         "bffoona 活动标签接入 darwin 推荐刷新",
		Description:   "活动标签刷新走推荐接口",
		Status:        domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatal(err)
	}
	sched := New(st, nil, nil, nil, nil, nil)

	// 1. Mandatory choice guard: UseAI + InspectCode without CodeInspectMode="auto" or RepoPaths MUST fail cleanly.
	_, err = sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
		UseAI:       true,
		Mode:        "requirement",
		InspectCode: true,
	})
	if err == nil || !strings.Contains(err.Error(), "AI 自动识别") {
		t.Fatalf("expected mandatory repo selection error, got err=%v", err)
	}

	// 2. Explicit multi-repo selection resolves both repos in user order and embeds both in prompt.
	codeMode, targets, err := intelResolveSplitCodeRepos(parent, cfg, domain.SplitProposalOptions{
		UseAI:           true,
		InspectCode:     true,
		CodeInspectMode: "repos",
		RepoPaths:       []string{repoB, repoC},
	})
	if err != nil || codeMode != "repos" || len(targets) != 2 || targets[0].Path != repoB || targets[1].Path != repoC {
		t.Fatalf("unexpected multi-repo resolve: mode=%q targets=%+v err=%v", codeMode, targets, err)
	}

	// 3. Auto-detect mode ranks matching repos (bffoona / darwin) ahead of unrelated repos (admin-web).
	autoMode, autoTargets, err := intelResolveSplitCodeRepos(parent, cfg, domain.SplitProposalOptions{
		UseAI:           true,
		InspectCode:     true,
		CodeInspectMode: "auto",
	})
	if err != nil || autoMode != "auto" || len(autoTargets) != 3 {
		t.Fatalf("unexpected auto resolve: mode=%q targets=%+v err=%v", autoMode, autoTargets, err)
	}
	if autoTargets[2].Name != "admin-web" {
		t.Fatalf("expected matching repos ranked before admin-web, got %+v", autoTargets)
	}

	// 4. Multi-turn follow-up refinement prompt includes RevisionHistory, DraftRationale, DraftItems, and follow-up heading.
	opts := domain.SplitProposalOptions{
		ExtraPrompt:    "把 APP 那条去掉，只保留后端和算法",
		InspectCode:    true,
		DraftRationale: "上一轮拆了后端、算法、APP 三条",
		DraftItems: []domain.SubtaskSplitItem{
			{Role: "backend_self", RoleLabel: "后端（自己）", Title: "后端-透传 refresh", Description: "补齐活动标签入参", Acceptance: "接口兼容旧版", Locked: true, DependsOnIndex: -1},
			{Role: "app", RoleLabel: "APP 开发", Title: "APP-下拉刷新", Description: "传 refresh", DependsOnIndex: 0},
		},
		RevisionHistory: []domain.SplitRevisionTurn{
			{Round: 1, Prompt: "先按常规拆一版", Rationale: "拆了 3 条", ItemSummaries: []string{"[后端（自己）] 后端-透传 refresh"}},
		},
	}
	followUpPrompt := intelBuildSplitPromptWithOptions(parent, "requirement", cfg, sources.YunxiaoSplitContext{CurrentUserName: "冯彰显"}, opts, nil, nil, "", nil, autoMode, autoTargets, false)
	for _, want := range []string{
		"AI 自动识别仓库",
		"bffoona-service",
		"darwin-algo",
		"历史拆单与追问记录",
		"上一轮拆单结果",
		"已锁定-必须原样保留",
		"接口兼容旧版",
		"本轮追问调整指令",
		"把 APP 那条去掉",
	} {
		if !strings.Contains(followUpPrompt, want) {
			t.Fatalf("expected follow-up prompt to contain %q", want)
		}
	}

	// 5. FreshReset discards previous locked DraftItems cleanly.
	freshProp, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
		UseAI:      false,
		Mode:       "requirement",
		FreshReset: true,
		DraftItems: []domain.SubtaskSplitItem{
			{Role: "qa", Title: "旧锁定测试项-应被放弃", Locked: true},
		},
	})
	if err != nil {
		t.Fatalf("FreshReset split failed: %v", err)
	}
	for _, it := range freshProp.Items {
		if it.Title == "旧锁定测试项-应被放弃" {
			t.Fatalf("expected FreshReset to discard previous locked draft items, got %+v", freshProp.Items)
		}
	}

	// 6. intelParseSplitJSON parses optional inspectedRepos array cleanly AND tolerates LLM formatting quirks
	// (braces in prose before/after JSON, array-valued acceptance/description, string/array dependsOnIndex, trailing commas).
	parsed, ok := intelParseSplitJSON(parent.ID, `{"rationale":"核查了 bffoona 和 darwin","inspectedRepos":["bffoona-service","darwin-algo"],"items":[{"role":"backend_self","ownerScope":"self","title":"后端-补齐活动标签刷新","description":"透传 refresh","acceptance":"接口兼容","rationale":"bffoona 未传 refresh","dependsOnIndex":-1}]}`, "requirement")
	if !ok || len(parsed.InspectedRepos) != 2 || parsed.InspectedRepos[0] != "bffoona-service" {
		t.Fatalf("expected parsed inspectedRepos, got ok=%v repos=%+v", ok, parsed.InspectedRepos)
	}
	messyRaw := "已查证 /api/v1/posts/{id} 接口与 {refresh} 字段，最终方案如下：\n```json\n{\n  \"rationale\": [\"活动标签未接刷新\", \"APP 侧无需修改\"],\n  \"inspectedRepos\": \"bffoona\",\n  \"items\": [\n    {\n      \"role\": \"backend_self\",\n      \"title\": \"后端-活动标签接入刷新推荐\",\n      \"description\": [\"透传 refresh\", \"兜底默认排序\"],\n      \"acceptance\": [\"1. 活动标签下拉刷新生效\", \"2. 普通标签不受影响\"],\n      \"rationale\": \"bffoona 活动接口写死了静态查询\",\n      \"dependsOnIndex\": \"-1\",\n    },\n  ],\n}\n```\n说明：字段 {refresh} 已兼容。"
	messyParsed, ok := intelParseSplitJSON(parent.ID, messyRaw, "requirement")
	if !ok || len(messyParsed.Items) != 1 || messyParsed.Items[0].Title != "后端-活动标签接入刷新推荐" || !strings.Contains(messyParsed.Items[0].Acceptance, "活动标签下拉刷新生效") || len(messyParsed.InspectedRepos) != 1 || messyParsed.InspectedRepos[0] != "bffoona" {
		t.Fatalf("expected messy LLM JSON parsed cleanly, got ok=%v prop=%+v", ok, messyParsed)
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

func TestRetrySplitChildYunxiaoRejectsConcurrentDuplicate(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()
	parent := domain.Task{
		ID:         "tsk_retry_lock",
		Source:     domain.SourceYunxiao,
		ExternalID: "yx_p_lock",
		Title:      "并发重试保护测试",
		Status:     domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "sc_lock_1", Title: "失败子单", Role: "app", OwnerScope: "other", SyncError: "timeout"},
		},
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatal(err)
	}
	// Simulate an in-flight retry already holding the per-child lock
	lockKey := parent.ID + ":" + "sc_lock_1"
	sched.splitRetryInFlight.Store(lockKey, struct{}{})
	defer sched.splitRetryInFlight.Delete(lockKey)

	_, err := sched.RetrySplitChildYunxiao(ctx, parent.ID, "sc_lock_1")
	if err == nil || !strings.Contains(err.Error(), "正在重试") {
		t.Fatalf("expected concurrent retry to be rejected cleanly, got err=%v", err)
	}
}

func TestSetTaskSplitReviewedToggleAndClearOnSplit(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()
	tk := domain.Task{
		ID:         "tsk_split_rev",
		Source:     domain.SourceYunxiao,
		ExternalID: "yx_rev_1",
		Title:      "仅后端自研小需求",
		Status:     domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, tk); err != nil {
		t.Fatal(err)
	}
	marked, err := sched.SetTaskSplitReviewed(ctx, tk.ID, true, "仅本人开发，直接用原需求单")
	if err != nil || !marked.SplitReviewed || marked.SplitReviewNote == "" {
		t.Fatalf("expected SplitReviewed=true with note, got %+v err=%v", marked, err)
	}
	reverted, err := sched.SetTaskSplitReviewed(ctx, tk.ID, false, "")
	if err != nil || reverted.SplitReviewed || reverted.SplitReviewNote != "" {
		t.Fatalf("expected SplitReviewed reverted to false, got %+v err=%v", reverted, err)
	}
}

func TestParseSplitJSONPreservesForwardDepsAndBreaksCycles(t *testing.T) {
	raw := `{"rationale":"APP依赖后端接口","items":[
		{"role":"app","ownerScope":"other","title":"APP 端页面","dependsOnIndex":1},
		{"role":"backend_self","ownerScope":"self","title":"后端接口","dependsOnIndex":-1}
	]}`
	prop, ok := intelParseSplitJSON("tsk_fwd_parse", raw, "requirement")
	if !ok || len(prop.Items) != 2 {
		t.Fatalf("expected 2 parsed items, got ok=%v prop=%+v", ok, prop)
	}
	if prop.Items[0].DependsOnIndex != 1 || prop.Items[1].DependsOnIndex != -1 {
		t.Fatalf("expected forward dependency (0 -> 1) preserved, got [%d, %d]", prop.Items[0].DependsOnIndex, prop.Items[1].DependsOnIndex)
	}
	// Omitted dependsOnIndex MUST default to -1 (not Go zero-value 0!), and rho-graph 0 -> 1 <-> 2 must keep 0 -> 1!
	rawOmit := `{"items":[
		{"role":"backend_self","ownerScope":"self","title":"第一项"},
		{"role":"app","ownerScope":"other","title":"第二项无依赖字段"}
	]}`
	propOmit, okOmit := intelParseSplitJSON("tsk_omit", rawOmit, "requirement")
	if !okOmit || propOmit.Items[1].DependsOnIndex != -1 {
		t.Fatalf("expected omitted dependsOnIndex to default to -1, got ok=%v dep=%d", okOmit, propOmit.Items[1].DependsOnIndex)
	}
	rhoDeps := intelSanitizeSplitDeps([]domain.SubtaskSplitItem{
		{Title: "A", DependsOnIndex: 1},
		{Title: "B", DependsOnIndex: 2},
		{Title: "C", DependsOnIndex: 1},
	})
	if rhoDeps[0] != 1 {
		t.Fatalf("expected non-cycle edge 0 -> 1 preserved on rho-graph, got %v", rhoDeps)
	}
}

func TestRecommendTaskBatchesExcludesSplitParents(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	tasks := []domain.Task{
		{
			ID: "tsk_split_local_parent", Title: "已拆本地父需求", Source: domain.SourceYunxiao, ExternalID: "yx_3001",
			SourceLabel: "云效 · WTFP-3001", SourceProject: "OONA", Status: domain.StatusInbox,
			SplitChildren: []domain.SplitChildRecord{{ID: "sc_1", Title: "子单1", LocalTaskID: "tsk_split_child"}},
		},
		{
			ID: "tsk_split_xdev_parent", Title: "跨端已拆父需求", Source: domain.SourceYunxiao, ExternalID: "yx_3002",
			SourceLabel: "云效 · WTFP-3002", SourceProject: "OONA", Status: domain.StatusInbox,
		},
		{
			ID: "tsk_split_child", Title: "子单1", Source: domain.SourceYunxiao, ExternalID: "yx_3011",
			SourceLabel: "云效 · WTFP-3011", SourceProject: "OONA", Status: domain.StatusInbox,
			Description: "关联原需求：WTFP-3001",
		},
		{
			ID: "tsk_xdev_child", Title: "跨端子单", Source: domain.SourceYunxiao, ExternalID: "yx_3012",
			SourceLabel: "云效 · WTFP-3012", SourceProject: "OONA", Status: domain.StatusInbox,
			Description: "> **关联原需求**：[云效 · WTFP-3002 iOS-18 UTF-8 适配](https://devops.aliyun.com/org-1/workitem/a1b2c3-999)",
		},
		{
			ID: "tsk_split_field_parent", Title: "通过字段识别的已拆父需求", Source: domain.SourceYunxiao, ExternalID: "yx_3003",
			SourceLabel: "云效 · WTFP-3003", SourceProject: "OONA", Status: domain.StatusInbox,
		},
		{
			ID: "tsk_field_child", Title: "仅靠父需求字段关联的子单", Source: domain.SourceYunxiao, ExternalID: "yx_3013",
			SourceLabel: "云效 · WTFP-3013", SourceProject: "OONA", Status: domain.StatusInbox,
			Fields: []domain.TaskField{{Key: "父需求", Value: "云效 · WTFP-3003"}},
		},
		{
			ID: "tsk_no_split", Title: "标记不拆的需求", Source: domain.SourceYunxiao, ExternalID: "yx_3020",
			SourceLabel: "云效 · WTFP-3020", SourceProject: "OONA", Status: domain.StatusInbox,
			SplitReviewed: true,
		},
		{
			ID: "tsk_unsplit", Title: "尚未拆分的普通需求", Source: domain.SourceYunxiao, ExternalID: "yx_3021",
			SourceLabel: "云效 · WTFP-3021", SourceProject: "OONA", Status: domain.StatusInbox,
		},
	}
	for _, tk := range tasks {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	res, err := sched.RecommendTaskBatches(ctx, true, "")
	if err != nil {
		t.Fatalf("RecommendTaskBatches: %v", err)
	}
	if res.InboxCount != 5 {
		t.Fatalf("expected 5 eligible tasks (unsplit, no-split, 3 children), got %d: %+v", res.InboxCount, res)
	}
	seen := map[string]bool{}
	for _, g := range res.Groups {
		for _, id := range g.TaskIDs {
			seen[id] = true
		}
	}
	for _, id := range res.SoloTaskIDs {
		seen[id] = true
	}
	if seen["tsk_split_local_parent"] || seen["tsk_split_xdev_parent"] || seen["tsk_split_field_parent"] {
		t.Fatalf("already-split parent tasks must be excluded from smart batch recommendations, got seen=%v", seen)
	}
	for _, want := range []string{"tsk_split_child", "tsk_xdev_child", "tsk_field_child", "tsk_no_split", "tsk_unsplit"} {
		if !seen[want] {
			t.Fatalf("expected eligible task %s to be included in smart batch recommendations, got seen=%v", want, seen)
		}
	}

	// Explicit taskIDs selection MUST filter to only selected eligible tasks AND still exclude split parents!
	resSel, err := sched.RecommendTaskBatchesWithFilter(ctx, true, "", []string{"tsk_split_local_parent", "tsk_no_split", "tsk_unsplit"})
	if err != nil {
		t.Fatalf("RecommendTaskBatchesWithFilter: %v", err)
	}
	if resSel.InboxCount != 2 {
		t.Fatalf("expected 2 selected eligible tasks (excluding local split parent), got %d: %+v", resSel.InboxCount, resSel)
	}
	seenSel := map[string]bool{}
	for _, g := range resSel.Groups {
		for _, id := range g.TaskIDs {
			seenSel[id] = true
		}
	}
	for _, id := range resSel.SoloTaskIDs {
		seenSel[id] = true
	}
	if seenSel["tsk_split_local_parent"] || seenSel["tsk_split_child"] || !seenSel["tsk_no_split"] || !seenSel["tsk_unsplit"] {
		t.Fatalf("unexpected selected batch tasks: %v", seenSel)
	}
}

func TestSplitSubtaskMarkdownCleanNaturalCopy(t *testing.T) {
	parent := domain.Task{
		Source:      domain.SourceYunxiao,
		Title:       "作品质量分层筛选",
		SourceLabel: "云效 · WTFP-1528",
		SourceURL:   "https://devops.aliyun.com/org/workitem/1528",
	}
	item := domain.SubtaskSplitItem{
		Role:        "app",
		RoleLabel:   "APP 客户端",
		ServiceName: "OONA iOS",
		Rationale:   "因为需要客户端支持",
	}
	md := intelBuildYunxiaoSubtaskMarkdown(parent, item, "列表页加一下质量分层筛选，对接后端新字段。\n\n验收要点：\n- 切换筛选条件列表数据正常刷新")
	if strings.Contains(md, "拆分依据") || strings.Contains(md, "协作角色") {
		t.Fatalf("split subtask markdown should not include stiff 拆分依据/协作角色 headers, got:\n%s", md)
	}
	if !strings.Contains(md, "### 背景与范围\n\n- **关联原需求**：[WTFP-1528 · 作品质量分层筛选](https://devops.aliyun.com/org/workitem/1528)") {
		t.Fatalf("expected structured 背景与范围 header with 关联原需求 link, got:\n%s", md)
	}
	// Verify cross-device parent serial extraction still matches BOTH new and legacy formats.
	if m := smartParentRefDescRe.FindStringSubmatch(md); len(m) < 2 || m[1] != "WTFP-1528" {
		t.Fatalf("smartParentRefDescRe failed to match new markdown format: %v", m)
	}
	if m := smartParentRefDescRe.FindStringSubmatch("> **关联原需求**：[云效 · WTFP-3002 标题](https://example.com)"); len(m) < 2 || m[1] != "WTFP-3002" {
		t.Fatalf("smartParentRefDescRe failed to match legacy markdown format: %v", m)
	}

	// Default resolution applies Task / Req / Bug category templates with bullet body & numbered acceptance.
	taskItem := domain.SubtaskSplitItem{
		WorkitemCategory: "Task",
		ServiceName:      "bffoona",
		Description:      "1) TD-01：开启设计原图转存对象存储（S3）开关。2) TD-07：编写迁移脚本迁出 11.07 GB 历史设计原图。",
		Acceptance:       "1. 新增设计原图仅写入对象存储；2. 存量原图全部迁出且老作品读写正常。",
	}
	autoResolved := intelResolveYunxiaoSubtaskDescription(parent, taskItem)
	if !strings.Contains(autoResolved, "### 背景与范围\n\n- **关联原需求**：[WTFP-1528 · 作品质量分层筛选]") ||
		!strings.Contains(autoResolved, "- **涉及服务**：bffoona") ||
		!strings.Contains(autoResolved, "### 任务要求\n\n- **TD-01**：开启设计原图转存对象存储（S3）开关。\n- **TD-07**：编写迁移脚本迁出 11.07 GB 历史设计原图。") ||
		!strings.Contains(autoResolved, "### 验收标准\n\n1. 新增设计原图仅写入对象存储；\n2. 存量原图全部迁出且老作品读写正常。") {
		t.Fatalf("unexpected auto resolved Task Yunxiao description:\n%s", autoResolved)
	}
	reqResolved := intelResolveYunxiaoSubtaskDescription(parent, domain.SubtaskSplitItem{
		WorkitemCategory: "Req",
		ServiceName:      "管理后台",
		Description:      "- 话题筛选：支持按名称与 ID 过滤。",
		Acceptance:       "刷新页面后筛选条件保持生效",
	})
	if !strings.Contains(reqResolved, "### 需求背景与目标") || !strings.Contains(reqResolved, "### 功能要求") || !strings.Contains(reqResolved, "### 验收标准\n\n1. 刷新页面后筛选条件保持生效") {
		t.Fatalf("unexpected Req Yunxiao description:\n%s", reqResolved)
	}
	bugResolved := intelResolveYunxiaoSubtaskDescription(parent, domain.SubtaskSplitItem{
		WorkitemCategory: "Bug",
		ServiceName:      "bffoona",
		Description:      "- 问题定位：核对预览接口 500 日志。",
		Acceptance:       "接口成功率恢复 100%",
	})
	if !strings.Contains(bugResolved, "### 问题现象与范围") || !strings.Contains(bugResolved, "### 排查与修复要求") || !strings.Contains(bugResolved, "### 验收标准\n\n1. 接口成功率恢复 100%") {
		t.Fatalf("unexpected Bug Yunxiao description:\n%s", bugResolved)
	}
	taskItem.YunxiaoDescription = "原需求：[WTFP-1528 · 作品质量分层筛选](https://devops.aliyun.com/org/workitem/1528)\n\n自定义云效正文内容。"
	customResolved := intelResolveYunxiaoSubtaskDescription(parent, taskItem)
	if customResolved != taskItem.YunxiaoDescription {
		t.Fatalf("expected custom YunxiaoDescription verbatim, got:\n%s", customResolved)
	}

	// Requirement split prompt must enforce objective work-item tone and not leak colleague names.
	cfg := domain.AppSettings{
		SplitRoleAssignees: map[string]domain.SplitRoleAssignee{
			"algorithm": {ID: "uid_algo", Name: "欧阳文"},
		},
	}
	pTxt := intelBuildSplitPromptWithOptions(parent, "requirement", cfg, sources.YunxiaoSplitContext{CurrentUserName: "冯彰显"}, domain.SplitProposalOptions{Mode: "requirement"}, nil, nil, "", nil, "", nil, false)
	if strings.Contains(pTxt, "欧阳文") {
		t.Fatalf("expected split prompt not to leak SplitRoleAssignees colleague names into description generation")
	}
	if !strings.Contains(pTxt, "严禁写成聊天或喊话语气") {
		t.Fatalf("expected split prompt to enforce objective Yunxiao work-item wording")
	}
	if !strings.Contains(pTxt, "assigneeReason") {
		t.Fatalf("expected split prompt to request local-only assigneeReason field")
	}
}

func TestSplitAssigneeReasonParsedAndExcludedFromYunxiaoDescription(t *testing.T) {
	cfg := domain.AppSettings{
		SplitMemberProfiles: []domain.SplitMemberProfile{
			{ID: "u_self", Name: "冯彰显", Roles: []string{"backend_self"}, Responsibility: "后端统筹与架构把关"},
			{ID: "u_liang", Name: "梁子实", Roles: []string{"backend_other"}, Responsibility: "主责 community 社区、相似款推荐与 bffoona 分页接口"},
		},
	}
	rawJSON := `{"rationale":"按模块拆给社区后端","items":[{"role":"backend_other","ownerScope":"other","assigneeId":"u_liang","assigneeName":"梁子实","assigneeReason":"分工说明中明确由梁子实主责 community 与 bffoona 相似款接口","title":"服务端-相似款分页接口","description":"新增相似款分页接口并返回游标字段。","acceptance":"分页拉取不重复、边界返回空列表。","rationale":"当前接口缺少相似款分页能力","dependsOnIndex":-1,"workitemCategory":"Task"}]}`
	prop, ok := intelParseSplitJSONWithCfg("t_1", rawJSON, "requirement", cfg)
	if !ok || len(prop.Items) != 1 {
		t.Fatalf("expected 1 parsed item, ok=%v len=%d", ok, len(prop.Items))
	}
	if !strings.Contains(prop.Items[0].AssigneeReason, "梁子实主责") {
		t.Fatalf("expected parsed AssigneeReason, got %q", prop.Items[0].AssigneeReason)
	}
	parent := domain.Task{
		Source:      domain.SourceYunxiao,
		Title:       "相似款连刷",
		SourceLabel: "云效 · WTFP-2001",
		SourceURL:   "https://devops.aliyun.com/org/workitem/2001",
	}
	yxDesc := intelResolveYunxiaoSubtaskDescription(parent, prop.Items[0])
	if strings.Contains(yxDesc, prop.Items[0].AssigneeReason) || strings.Contains(yxDesc, "梁子实") || strings.Contains(yxDesc, "指派依据") {
		t.Fatalf("Yunxiao description must NEVER contain local-only assigneeReason or member name, got:\n%s", yxDesc)
	}

	// Deterministic member-profile override must also populate a concise local-only AssigneeReason.
	prop2 := domain.SubtaskSplitProposal{
		Mode: "requirement",
		Items: []domain.SubtaskSplitItem{
			{
				Role:         "backend_self",
				OwnerScope:   "self",
				AssigneeID:   "u_self",
				AssigneeName: "冯彰显",
				Title:        "community 相似款推荐与 bffoona 分页接口",
				Description:  "在 community 与 bffoona 补齐相似款分页接口",
			},
		},
	}
	intelEnrichSplitProposal(&prop2, parent, cfg, sources.YunxiaoSplitContext{
		CanCreate:       true,
		CurrentUserID:   "u_self",
		CurrentUserName: "冯彰显",
		Members: []domain.TaskMemberOption{
			{ID: "u_self", Name: "冯彰显"},
			{ID: "u_liang", Name: "梁子实"},
		},
	})
	if prop2.Items[0].AssigneeID != "u_liang" {
		t.Fatalf("expected colleague override to u_liang, got %q", prop2.Items[0].AssigneeID)
	}
	if !strings.Contains(prop2.Items[0].AssigneeReason, "梁子实") {
		t.Fatalf("expected deterministic override to populate AssigneeReason, got %q", prop2.Items[0].AssigneeReason)
	}
	yxDesc2 := intelResolveYunxiaoSubtaskDescription(parent, prop2.Items[0])
	if strings.Contains(yxDesc2, prop2.Items[0].AssigneeReason) || strings.Contains(yxDesc2, "梁子实") {
		t.Fatalf("Yunxiao description must NEVER include override AssigneeReason, got:\n%s", yxDesc2)
	}
}

func TestSplitClarificationPoliciesAndPromptInjection(t *testing.T) {
	sched, st, _ := intelTestNewScheduler(t)
	ctx := context.Background()

	// 1. Verify SaveSplitAmbiguityPolicy normalization & persistence.
	got, err := sched.SaveSplitAmbiguityPolicy(ctx, "clarify_first")
	if err != nil || got != "clarify_first" {
		t.Fatalf("SaveSplitAmbiguityPolicy clarify_first failed: got=%q err=%v", got, err)
	}
	cfg, err := st.LoadSettings(ctx)
	if err != nil || cfg.SplitAmbiguityPolicy != "clarify_first" {
		t.Fatalf("expected persisted splitAmbiguityPolicy=clarify_first, got %q err=%v", cfg.SplitAmbiguityPolicy, err)
	}
	gotDefault, err := sched.SaveSplitAmbiguityPolicy(ctx, "unknown_value")
	if err != nil || gotDefault != "draft_with_warning" {
		t.Fatalf("expected fallback to draft_with_warning, got=%q err=%v", gotDefault, err)
	}

	rawWithBlocking := `{
		"rationale": "需要先确认扣款范围和幂等键策略",
		"clarification": {
			"clarity": "needs_clarification",
			"summary": "缺少退款触发边界与幂等重试规则，直接开发易返工。",
			"items": [
				{
					"id": "c1",
					"severity": "blocking",
					"question": "部分退款时是否同步扣减已发放积分？",
					"impact": "影响订单服务和积分服务接口契约",
					"defaultAssumption": "默认按实退金额比例扣减对应积分",
					"suggestedOwner": "产品/需求提出人"
				},
				{
					"id": "c2",
					"severity": "advisory",
					"question": "历史订单是否需要脚本回刷？",
					"impact": "决定是否需要补一条数据修复子任务",
					"defaultAssumption": "默认仅对上线后新订单生效",
					"suggestedOwner": "后端"
				}
			]
		},
		"items": [
			{
				"role": "backend_self",
				"ownerScope": "self",
				"title": "订单退款与积分回滚接口",
				"description": "按实退金额比例回滚积分并落幂等记录。",
				"acceptance": "重复回调不重复扣减积分。",
				"dependsOnIndex": -1,
				"workitemCategory": "Task"
			}
		]
	}`

	// 2. Option A (draft_with_warning): keeps draft items AND clarification report, DraftHeld=false.
	propA, ok := intelParseSplitJSONFull("t_clar_1", rawWithBlocking, "requirement", domain.AppSettings{}, 0, false)
	if !ok || len(propA.Items) != 1 || propA.Clarification == nil || len(propA.Clarification.Items) != 2 {
		t.Fatalf("unexpected parse result for Option A: ok=%v items=%d clar=%+v", ok, len(propA.Items), propA.Clarification)
	}
	intelApplyClarificationPolicy(&propA, domain.AppSettings{SplitAmbiguityPolicy: "draft_with_warning"}, domain.SplitProposalOptions{})
	if len(propA.Items) != 1 || propA.Clarification.DraftHeld || propA.Clarification.PolicyApplied != "draft_with_warning" {
		t.Fatalf("Option A should keep items and not hold draft: items=%d clar=%+v", len(propA.Items), propA.Clarification)
	}

	// 3. Option B (clarify_first): withholds draft items (DraftHeld=true) when blocking item is unresolved.
	propB, _ := intelParseSplitJSONFull("t_clar_2", rawWithBlocking, "requirement", domain.AppSettings{}, 0, true)
	intelApplyClarificationPolicy(&propB, domain.AppSettings{SplitAmbiguityPolicy: "clarify_first"}, domain.SplitProposalOptions{})
	if len(propB.Items) != 0 || !propB.Clarification.DraftHeld || propB.Clarification.PolicyApplied != "clarify_first" {
		t.Fatalf("Option B should withhold items when blocking item unresolved: items=%d clar=%+v", len(propB.Items), propB.Clarification)
	}

	// 4. Option B with IgnoreAmbiguityBlock=true: overrides hold and keeps draft items.
	propOverride, _ := intelParseSplitJSONFull("t_clar_3", rawWithBlocking, "requirement", domain.AppSettings{}, 0, false)
	intelApplyClarificationPolicy(&propOverride, domain.AppSettings{SplitAmbiguityPolicy: "clarify_first"}, domain.SplitProposalOptions{IgnoreAmbiguityBlock: true})
	if len(propOverride.Items) != 1 || propOverride.Clarification.DraftHeld {
		t.Fatalf("IgnoreAmbiguityBlock should release draft items: items=%d clar=%+v", len(propOverride.Items), propOverride.Clarification)
	}

	// 5. AnalyzeOnly (需求预审): allows empty items in JSON without heuristic fallback, DraftHeld=true.
	rawAnalyzeOnly := `{
		"rationale": "预审识别到 1 项需优先确认",
		"clarification": {
			"clarity": "needs_clarification",
			"summary": "接口鉴权方式未说明。",
			"items": [
				{
					"id": "c1",
					"severity": "blocking",
					"question": "第三方回调验签使用 HMAC-SHA256 还是 RSA？",
					"impact": "影响网关验签逻辑",
					"defaultAssumption": "默认采用 HMAC-SHA256"
				}
			]
		},
		"items": []
	}`
	propPre, okPre := intelParseSplitJSONFull("t_clar_4", rawAnalyzeOnly, "requirement", domain.AppSettings{}, 0, true)
	if !okPre || len(propPre.Items) != 0 || propPre.Clarification == nil || len(propPre.Clarification.Items) != 1 {
		t.Fatalf("AnalyzeOnly parse failed: ok=%v items=%d clar=%+v", okPre, len(propPre.Items), propPre.Clarification)
	}
	intelApplyClarificationPolicy(&propPre, domain.AppSettings{}, domain.SplitProposalOptions{AnalyzeOnly: true})
	if !propPre.Clarification.DraftHeld || propPre.Clarification.PolicyApplied != "analyze_only" {
		t.Fatalf("AnalyzeOnly should set DraftHeld=true and PolicyApplied=analyze_only, got %+v", propPre.Clarification)
	}

	// 6. Prompt injection: confirmed clarifications must appear as highest-priority constraints.
	parent := domain.Task{
		ID:          "t_clar_5",
		Source:      domain.SourceYunxiao,
		Title:       "订单部分退款回滚积分",
		Description: "支持部分退款时处理积分。",
	}
	prompt := intelBuildSplitPromptWithOptions(parent, "requirement", domain.AppSettings{SplitAmbiguityPolicy: "clarify_first"}, sources.YunxiaoSplitContext{}, domain.SplitProposalOptions{
		Mode: "requirement",
		Clarifications: []domain.SplitClarificationItem{
			{
				ID:       "c1",
				Severity: "blocking",
				Question: "部分退款时是否同步扣减已发放积分？",
				Answer:   "产品已确认：按实退金额比例扣减，不足时扣至 0 不为负。",
				Resolved: true,
			},
		},
	}, nil, nil, "", nil, "", nil, false)
	if !strings.Contains(prompt, "已确认的需求澄清结论") || !strings.Contains(prompt, "按实退金额比例扣减") {
		t.Fatalf("expected prompt to inject resolved clarifications, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "先澄清再出草稿") {
		t.Fatalf("expected prompt to include clarify_first mode instructions")
	}
}

type mockSyncExistingSplitAdapter struct {
	mockReqSplitAdapter
	mu              sync.Mutex
	curUID          string
	curUName        string
	subItems        []sources.YunxiaoSubWorkItem
	explicitByQuery map[string]sources.YunxiaoSubWorkItem
	createCount     int
}

func (m *mockSyncExistingSplitAdapter) CreateLinkedSubWorkItem(ctx context.Context, cfg domain.AppSettings, parent domain.Task, req sources.CreateLinkedWorkItemRequest) (sources.CreateLinkedWorkItemResult, error) {
	m.mu.Lock()
	m.createCount++
	m.mu.Unlock()
	return m.mockReqSplitAdapter.CreateLinkedSubWorkItem(ctx, cfg, parent, req)
}

func (m *mockSyncExistingSplitAdapter) FetchExistingSubWorkItems(_ context.Context, _ domain.AppSettings, _ domain.Task, explicit []string) (sources.ExistingSplitChildrenResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := sources.ExistingSplitChildrenResult{
		OrgID:           "org_1",
		CurrentUserID:   m.curUID,
		CurrentUserName: m.curUName,
	}
	if len(explicit) > 0 {
		for _, q := range explicit {
			if it, ok := m.explicitByQuery[q]; ok {
				out.Items = append(out.Items, it)
			}
		}
		return out, nil
	}
	out.Items = append(out.Items, m.subItems...)
	return out, nil
}

func TestSyncYunxiaoSplitChildrenIdempotentRolePreservationAndParentPromotion(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mock := &mockSyncExistingSplitAdapter{
		curUID:   "uid_me",
		curUName: "冯彰显",
		subItems: []sources.YunxiaoSubWorkItem{
			{
				OrgID: "org_1", ProjectID: "proj_1", ID: "wi_2153", SerialNumber: "WTFP-2153",
				Title: "【App】曝光点击上报", Status: "已完成", Category: "Task",
				AssigneeID: "uid_app", AssigneeName: "陈念鹏", SprintID: "sp_140", SprintName: "OONA-1.4.0",
				RelationType: "PARENT_CHILD",
			},
			{
				OrgID: "org_1", ProjectID: "proj_1", ID: "wi_2154", SerialNumber: "WTFP-2154",
				Title: "【算法】分来源事件归因", Status: "处理中", Category: "Task",
				AssigneeID: "uid_algo", AssigneeName: "张新锋", SprintID: "sp_150", SprintName: "OONA-1.5.0",
				RelationType: "PARENT_CHILD",
			},
			{
				OrgID: "org_1", ProjectID: "proj_1", ID: "wi_2155", SerialNumber: "WTFP-2155",
				Title: "【服务端/后台】推荐池监控扩展", Status: "已完成", Category: "Task",
				AssigneeID: "uid_me", AssigneeName: "冯彰显", SprintID: "sp_140", SprintName: "OONA-1.4.0",
				RelationType: "PARENT_CHILD", DependsOnYXIDs: []string{"wi_2154"},
			},
		},
		explicitByQuery: map[string]sources.YunxiaoSubWorkItem{
			"WTFP-2199": {
				OrgID: "org_1", ProjectID: "proj_1", ID: "wi_2199", SerialNumber: "WTFP-2199",
				Title: "【测试】回归验证", Status: "待处理", Category: "Task",
				AssigneeID: "uid_qa", AssigneeName: "伍娟娟", SprintID: "sp_150", SprintName: "OONA-1.5.0",
				RelationType: "ASSOCIATED",
			},
		},
	}
	sched := New(st, probe.New(), sources.NewSyncer(st, mock), agents.NewRegistry(), nil, nil)
	ctx := context.Background()

	parent := domain.Task{
		ID: "tsk_2148", Source: domain.SourceYunxiao, ExternalID: "wi_2148",
		SourceOrgID: "org_1", SourceProjectID: "proj_1", SourceLabel: "云效 · WTFP-2148",
		Title: "More Like This 分来源统计", Status: domain.StatusInbox, SplitReviewed: true,
	}
	localSelfChild := domain.Task{
		ID: "tsk_local_2155", Source: domain.SourceYunxiao, ExternalID: "wi_2155",
		SourceOrgID: "org_1", SourceProjectID: "proj_1", SourceLabel: "云效 · WTFP-2155",
		Title: "【服务端/后台】推荐池监控扩展", Status: domain.StatusDone,
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	if err := st.SaveTask(ctx, localSelfChild); err != nil {
		t.Fatalf("save localSelfChild: %v", err)
	}

	// 1. First sync: pulls 3 SUB children, zero Yunxiao creations, infers Role/OwnerScope/LocalTaskID & DEPEND_ON
	res1, err := sched.SyncYunxiaoSplitChildren(ctx, parent.ID, nil)
	if err != nil {
		t.Fatalf("SyncYunxiaoSplitChildren #1: %v", err)
	}
	if mock.createCount != 0 {
		t.Fatalf("SyncYunxiaoSplitChildren must never create Yunxiao items, got %d", mock.createCount)
	}
	if res1.AddedCount != 3 || len(res1.SplitChildren) != 3 {
		t.Fatalf("expected 3 added children, got added=%d total=%d", res1.AddedCount, len(res1.SplitChildren))
	}
	bySerial := map[string]domain.SplitChildRecord{}
	for _, ch := range res1.SplitChildren {
		bySerial[ch.YunxiaoSerial] = ch
	}
	if bySerial["WTFP-2153"].Role != "app" || bySerial["WTFP-2153"].OwnerScope != "other" || bySerial["WTFP-2153"].YunxiaoStatus != "已完成" {
		t.Fatalf("WTFP-2153 mismatch: %+v", bySerial["WTFP-2153"])
	}
	if bySerial["WTFP-2154"].Role != "algorithm" || bySerial["WTFP-2154"].OwnerScope != "other" || bySerial["WTFP-2154"].SprintName != "OONA-1.5.0" {
		t.Fatalf("WTFP-2154 mismatch: %+v", bySerial["WTFP-2154"])
	}
	if bySerial["WTFP-2155"].Role != "backend_self" || bySerial["WTFP-2155"].OwnerScope != "self" || bySerial["WTFP-2155"].LocalTaskID != "tsk_local_2155" {
		t.Fatalf("WTFP-2155 mismatch: %+v", bySerial["WTFP-2155"])
	}
	if len(bySerial["WTFP-2155"].DependsOnChildIDs) != 1 || bySerial["WTFP-2155"].DependsOnChildIDs[0] != bySerial["WTFP-2154"].ID {
		t.Fatalf("expected WTFP-2155 to depend on WTFP-2154, got %+v", bySerial["WTFP-2155"].DependsOnChildIDs)
	}

	// Manually tune local role on WTFP-2154; re-sync must preserve local Role/RoleLabel while updating status & sprint!
	_, _ = st.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
		for i := range cur.SplitChildren {
			if cur.SplitChildren[i].YunxiaoSerial == "WTFP-2154" {
				cur.SplitChildren[i].Role = "custom_algo"
				cur.SplitChildren[i].RoleLabel = "推荐算法定制角色"
			}
		}
		return true, nil
	})
	mock.mu.Lock()
	mock.subItems[1].Status = "已完成"
	mock.subItems[1].SprintName = "OONA-1.5.1"
	mock.mu.Unlock()

	// 2. Repeated sync is idempotent (AddedCount==0), preserves tuned role, refreshes status/sprint, and promotes parent to StatusReview!
	res2, err := sched.SyncYunxiaoSplitChildren(ctx, parent.ID, nil)
	if err != nil {
		t.Fatalf("SyncYunxiaoSplitChildren #2: %v", err)
	}
	if res2.AddedCount != 0 || len(res2.SplitChildren) != 3 {
		t.Fatalf("repeat sync must be idempotent: added=%d len=%d", res2.AddedCount, len(res2.SplitChildren))
	}
	var ch2154 domain.SplitChildRecord
	for _, ch := range res2.SplitChildren {
		if ch.YunxiaoSerial == "WTFP-2154" {
			ch2154 = ch
		}
	}
	if ch2154.Role != "custom_algo" || ch2154.RoleLabel != "推荐算法定制角色" {
		t.Fatalf("repeat sync clobbered locally tuned role: %+v", ch2154)
	}
	if ch2154.YunxiaoStatus != "已完成" || ch2154.SprintName != "OONA-1.5.1" {
		t.Fatalf("repeat sync did not refresh status/sprint: %+v", ch2154)
	}
	parentAfter2, _ := st.GetTask(ctx, parent.ID)
	if parentAfter2.Status != domain.StatusReview {
		t.Fatalf("expected parent promoted to StatusReview after all 3 children completed, got %s", parentAfter2.Status)
	}

	// 3. Explicit binding by serial number adds WTFP-2199 without duplicating existing ones
	res3, err := sched.SyncYunxiaoSplitChildren(ctx, parent.ID, []string{"WTFP-2199"})
	if err != nil {
		t.Fatalf("SyncYunxiaoSplitChildren explicit: %v", err)
	}
	if res3.AddedCount != 1 || len(res3.SplitChildren) != 4 {
		t.Fatalf("expected 4 total after explicit bind, got added=%d len=%d", res3.AddedCount, len(res3.SplitChildren))
	}
	// Adding an unfinished child demotes pure split parent back to StatusInbox!
	parentAfter3, _ := st.GetTask(ctx, parent.ID)
	if parentAfter3.Status != domain.StatusInbox {
		t.Fatalf("expected parent demoted back to StatusInbox after binding unfinished WTFP-2199, got %s", parentAfter3.Status)
	}

	// 4. RefreshSplitChildrenEx discovers a newly added SUB child on Yunxiao
	mock.mu.Lock()
	mock.subItems = append(mock.subItems, sources.YunxiaoSubWorkItem{
		OrgID: "org_1", ProjectID: "proj_1", ID: "wi_2200", SerialNumber: "WTFP-2200",
		Title: "【前端】监控面板页面", Status: "开发中", Category: "Task",
		AssigneeID: "uid_fe", AssigneeName: "前端同学", RelationType: "PARENT_CHILD",
	})
	mock.mu.Unlock()
	refRes, err := sched.RefreshSplitChildrenEx(ctx, parent.ID)
	if err != nil {
		t.Fatalf("RefreshSplitChildrenEx: %v", err)
	}
	if refRes.AddedCount != 1 || len(refRes.SplitChildren) != 5 {
		t.Fatalf("RefreshSplitChildrenEx should discover new SUB child WTFP-2200: added=%d len=%d", refRes.AddedCount, len(refRes.SplitChildren))
	}
}
