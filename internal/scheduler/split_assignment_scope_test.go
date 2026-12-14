package scheduler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func testTeamMemberProfiles() []domain.SplitMemberProfile {
	return []domain.SplitMemberProfile{
		{
			ID:             "u_zxf",
			Name:           "张新锋",
			Roles:          []string{"algorithm"},
			Responsibility: "负责图文与资料审核、首图风格打标及质量评分，兼顾高准确率与降本",
		},
		{
			ID:             "u_oyw",
			Name:           "欧阳文",
			Roles:          []string{"algorithm"},
			Responsibility: "社区推荐算法：负责首页、分类、活动及相似款推荐，持续优化速度与转化并每周复盘",
		},
		{
			ID:             "u_csd",
			Name:           "曹胜东",
			Roles:          []string{"backend_other"},
			Responsibility: "管理后台前后端（oona-web + 后台接口）：唯一主责后台前端与对应管理接口、数据看板，实现前后端一体交付，并分担历史数据迁移等专项",
		},
		{
			ID:             "u_gyh",
			Name:           "郭奕晗",
			Roles:          []string{"backend_other"},
			Responsibility: "AI 工程与核心协防：负责审核多服务商适配与费用保护、1.4 自定义贴纸云端存储方案，协防主业务核心链路。也协助负责：作品、模板、活动核心主链路",
		},
		{
			ID:             "",
			Name:           "梁子实",
			Roles:          []string{"backend_other"},
			Responsibility: "搜索、社区与推荐云侧（community / ES）：负责搜索模块、社区主服务与推荐云侧接入，协同算法持续跟进推荐效果与体验优化",
		},
		{
			ID:             "u_fzx",
			Name:           "冯彰显",
			Roles:          []string{"backend_self"},
			Responsibility: "SE和云侧统筹：负责作品、模板、活动核心主链路，以及云侧整体排期、跨端对齐与发版把关；平台共享底座建设等",
		},
	}
}

func TestSplitServerScopedSubtaskSuppressesSpuriousAppRole(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.SplitMemberProfiles = testTeamMemberProfiles()

	parent := domain.Task{
		ID:              "tsk_app_split_1",
		Source:          domain.SourceYunxiao,
		Title:           "【服务端】Inspo 私有素材库：保存、标签、删除与迁移契约",
		SourceRequester: "陈念鹏",
		SourceAssignee:  "冯彰显",
		Description:     "**原需求**：[WTFP-1773](https://devops.aliyun.com/projex/project/p1/workitem/w1)\n**范围**：同一套资料供 WTFP-1772 的三个入口、Inspo（WTFP-1773）、Studio My inspo 和迁移（WTFP-1775）复用。提供保存/列表分页/详情、重抠替换、标签与删除接口。",
	}

	if ok, _ := intelDetectServerScopedSubtask(parent); !ok {
		t.Fatalf("expected Chen Nianpeng server subtask to be detected as server-scoped")
	}

	// 1. Prompt must explicitly forbid splitting APP and exclude `app` from available roles
	prompt := intelBuildSplitPromptWithOptions(parent, "requirement", cfg, sources.YunxiaoSplitContext{
		CurrentUserID:   "u_fzx",
		CurrentUserName: "冯彰显",
	}, domain.SplitProposalOptions{UseAI: true}, nil, nil, "", nil, "", nil, false)
	if !strings.Contains(prompt, "严禁再次拆出 `app`") {
		t.Fatalf("expected server-scoped prompt to forbid re-splitting app role")
	}
	if strings.Contains(prompt, "APP 开发（role=app") {
		t.Fatalf("expected app role omitted from default role list for server-scoped subtask")
	}
	if strings.Contains(prompt, "当前用户自己负责的本地代码库") {
		t.Fatalf("expected prompt not to claim all local repos belong to self when colleague profiles exist")
	}

	// 2. Post-AI filter drops stray APP item and cleanly remaps DependsOnIndex
	prop := domain.SubtaskSplitProposal{
		TaskID: parent.ID,
		Mode:   "requirement",
		Items: []domain.SubtaskSplitItem{
			{Title: "[APP] Inspo 素材库客户端接入", Role: "app", OwnerScope: "other", DependsOnIndex: -1},
			{Title: "[后端] 自定义贴纸云端存储与标签接口", Role: "backend_other", OwnerScope: "other", DependsOnIndex: 0},
			{Title: "[算法] 贴纸审核打标支持", Role: "algorithm", OwnerScope: "other", DependsOnIndex: 1},
		},
	}
	intelFilterOutOfScopeSplitRoles(&prop, parent, domain.SplitProposalOptions{}, nil, cfg)
	if len(prop.Items) != 2 {
		t.Fatalf("expected stray APP item filtered out, got %d items: %+v", len(prop.Items), prop.Items)
	}
	if prop.Items[0].Role != "backend_other" || prop.Items[0].DependsOnIndex != -1 {
		t.Fatalf("expected backend_other dep remapped to -1, got %+v", prop.Items[0])
	}
	if prop.Items[1].Role != "algorithm" || prop.Items[1].DependsOnIndex != 0 {
		t.Fatalf("expected algorithm dep remapped to 0, got %+v", prop.Items[1])
	}

	// 3. Explicit user lock or affirmative ExtraPrompt MUST still allow APP
	propLocked := domain.SubtaskSplitProposal{
		TaskID: parent.ID,
		Mode:   "requirement",
		Items: []domain.SubtaskSplitItem{
			{Title: "[APP] 客户端适配", Role: "app", OwnerScope: "other", DependsOnIndex: -1},
			{Title: "[后端] 服务端接口", Role: "backend_other", OwnerScope: "other", DependsOnIndex: -1},
		},
	}
	intelFilterOutOfScopeSplitRoles(&propLocked, parent, domain.SplitProposalOptions{ExtraPrompt: "本次需要拆出APP子单"}, nil, cfg)
	if len(propLocked.Items) != 2 {
		t.Fatalf("expected affirmative ExtraPrompt to keep APP item, got %d", len(propLocked.Items))
	}

	// 4. Negative ExtraPrompt ("不要拆APP") must STILL filter APP
	intelFilterOutOfScopeSplitRoles(&propLocked, parent, domain.SplitProposalOptions{ExtraPrompt: "不要拆APP，只拆云侧"}, nil, cfg)
	if len(propLocked.Items) != 1 || propLocked.Items[0].Role != "backend_other" {
		t.Fatalf("expected negated ExtraPrompt to still drop APP item, got %+v", propLocked.Items)
	}

	// 5. Heuristic fallback must also suppress APP on server-scoped task
	heur := intelHeuristicSplitTaskWithMode(parent, "requirement", cfg)
	for _, it := range heur.Items {
		if it.Role == "app" {
			t.Fatalf("heuristic fallback must not emit app item for server-scoped subtask: %+v", heur.Items)
		}
	}
}

func TestSplitEnrichMatchesMemberProfilesAndAvoidsHabitualSelfAssignment(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.SplitMemberProfiles = testTeamMemberProfiles()

	yxCtx := sources.YunxiaoSplitContext{
		CanCreate:       true,
		CurrentUserID:   "u_fzx",
		CurrentUserName: "冯彰显",
		Members: []domain.TaskMemberOption{
			{ID: "u_fzx", Name: "冯彰显"},
			{ID: "u_csd", Name: "曹胜东"},
			{ID: "u_gyh", Name: "郭奕晗"},
			{ID: "u_oyw", Name: "欧阳文"},
			{ID: "u_zxf", Name: "张新锋"},
			// Intentionally omit 梁子实 from Yunxiao members to verify configured profile name is preserved!
		},
	}

	// Case A: Admin portal task where AI habitually defaulted to backend_self / 冯彰显 -> must reassign to 曹胜东 (backend_other, other)
	adminParent := domain.Task{
		ID:    "tsk_admin_1",
		Title: "【后台】画像问卷：新增年龄题统计",
	}
	adminProp := domain.SubtaskSplitProposal{
		TaskID: adminParent.ID,
		Mode:   "requirement",
		Items: []domain.SubtaskSplitItem{
			{
				Title:        "【后台】画像问卷 v3：年龄题统计与数据看板接口",
				ServiceName:  "oona-web",
				Description:  "在管理后台前后端新增年龄题统计数据看板与对应管理接口",
				Role:         "backend_self",
				OwnerScope:   "self",
				AssigneeID:   "u_fzx",
				AssigneeName: "冯彰显",
			},
		},
	}
	intelEnrichSplitProposal(&adminProp, adminParent, cfg, yxCtx)
	if adminProp.Items[0].AssigneeName != "曹胜东" || adminProp.Items[0].Role != "backend_other" || adminProp.Items[0].OwnerScope != "other" {
		t.Fatalf("expected admin portal task reassigned to 曹胜东 (backend_other/other), got %+v", adminProp.Items[0])
	}

	// Case B: Search / community task where AI picked 梁子实 (no bound Yunxiao ID) or left assignee blank
	commParent := domain.Task{
		ID:    "tsk_comm_1",
		Title: "【服务端】相似款连刷：基于来源帖的推荐与分页接口",
	}
	commProp := domain.SubtaskSplitProposal{
		TaskID: commParent.ID,
		Mode:   "requirement",
		Items: []domain.SubtaskSplitItem{
			{
				Title:       "[后端] community 社区主服务与 ES 搜索推荐云侧分页接入",
				ServiceName: "community",
				Description: "在社区主服务接入搜索模块与推荐云侧游标分页",
				Role:        "backend_self",
				OwnerScope:  "self",
			},
			{
				Title:       "[算法] 相似款推荐候选召回与排序接口",
				Description: "优化首页与相似款推荐的候选召回质量",
				Role:        "algorithm",
				OwnerScope:  "other",
			},
		},
	}
	intelEnrichSplitProposal(&commProp, commParent, cfg, yxCtx)
	if commProp.Items[0].AssigneeName != "梁子实" || commProp.Items[0].Role != "backend_other" || commProp.Items[0].OwnerScope != "other" {
		t.Fatalf("expected community/ES task matched to 梁子实 (backend_other/other), got %+v", commProp.Items[0])
	}
	if commProp.Items[1].AssigneeName != "欧阳文" || commProp.Items[1].Role != "algorithm" {
		t.Fatalf("expected recommendation algo task matched to 欧阳文, got %+v", commProp.Items[1])
	}

	// Case C: Shared platform task genuinely owned by 冯彰显 -> must stay self!
	selfParent := domain.Task{
		ID:    "tsk_self_1",
		Title: "平台共享底座建设与统一配置治理",
	}
	selfProp := domain.SubtaskSplitProposal{
		TaskID: selfParent.ID,
		Mode:   "requirement",
		Items: []domain.SubtaskSplitItem{
			{
				Title:        "[后端] 平台共享底座建设与云侧发版把关规范",
				Description:  "推进平台共享底座建设及云侧整体排期与跨端对齐",
				Role:         "backend_self",
				OwnerScope:   "self",
				AssigneeID:   "u_fzx",
				AssigneeName: "冯彰显",
			},
		},
	}
	intelEnrichSplitProposal(&selfProp, selfParent, cfg, yxCtx)
	if selfProp.Items[0].AssigneeName != "冯彰显" || selfProp.Items[0].Role != "backend_self" || selfProp.Items[0].OwnerScope != "self" {
		t.Fatalf("expected shared platform task to stay assigned to 冯彰显 (backend_self/self), got %+v", selfProp.Items[0])
	}
}

type fakeHandoffYunxiaoAdapter struct {
	updateErr       error
	updatedAssignee string
	updatedID       string
}

func (f *fakeHandoffYunxiaoAdapter) ID() string   { return "yunxiao" }
func (f *fakeHandoffYunxiaoAdapter) Name() string { return "云效" }
func (f *fakeHandoffYunxiaoAdapter) FetchOpen(_ context.Context, _ domain.AppSettings) (sources.FetchResult, error) {
	return sources.FetchResult{Complete: true}, nil
}
func (f *fakeHandoffYunxiaoAdapter) Writeback(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string) (string, error) {
	return "", nil
}
func (f *fakeHandoffYunxiaoAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) (domain.Task, error) {
	return t, nil
}
func (f *fakeHandoffYunxiaoAdapter) UpdateRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	f.updatedAssignee = t.SourceAssignee
	f.updatedID = t.SourceAssigneeID
	return nil
}

func TestHandoffTaskWithoutSplitMarksReviewedAndHandsOff(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	fakeYX := &fakeHandoffYunxiaoAdapter{}
	sched := New(st, probe.New(), sources.NewSyncer(st, fakeYX), agents.NewRegistry(), nil, nil)
	yx := domain.Task{
		ID:               "yx_handoff_1",
		Source:           domain.SourceYunxiao,
		ExternalID:       "wi_handoff_1",
		SourceOrgID:      "org1",
		SourceProjectID:  "proj1",
		Title:            "【服务端】后台话题下钻：统一帖子数与列表的筛选口径",
		SourceRequester:  "陈念鹏",
		SourceAssignee:   "冯彰显",
		SourceAssigneeID: "u_fzx",
		SourceStatus:     "待处理",
		SourceStatusID:   "100005",
		Status:           domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, yx); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Remote error must roll back local state cleanly (stays in inbox assigned to original owner).
	fakeYX.updateErr = context.DeadlineExceeded
	if _, _, err := sched.HandoffTaskWithoutSplit(ctx, yx.ID, "u_csd", "曹胜东", ""); err == nil {
		t.Fatalf("expected error when remote Yunxiao update fails")
	}
	rolledBack, _ := st.GetTask(ctx, yx.ID)
	if rolledBack.Status != domain.StatusInbox || rolledBack.SourceAssignee != "冯彰显" || rolledBack.HandedOffTo != "" || rolledBack.SplitReviewed {
		t.Fatalf("expected clean rollback after remote failure, got st=%s asg=%q handoff=%q rev=%v", rolledBack.Status, rolledBack.SourceAssignee, rolledBack.HandedOffTo, rolledBack.SplitReviewed)
	}

	// 2. Successful remote update marks SplitReviewed=true and transitions to「已转交」.
	fakeYX.updateErr = nil
	got, _, err := sched.HandoffTaskWithoutSplit(ctx, yx.ID, "u_csd", "曹胜东", "后台查询统一由你直接跟进")
	if err != nil {
		t.Fatalf("HandoffTaskWithoutSplit: %v", err)
	}
	if fakeYX.updatedAssignee != "曹胜东" || fakeYX.updatedID != "u_csd" {
		t.Fatalf("expected remote UpdateRemoteTask called with 曹胜东/u_csd, got %q/%q", fakeYX.updatedAssignee, fakeYX.updatedID)
	}
	if !got.SplitReviewed || !strings.Contains(got.SplitReviewNote, "不拆并转派给 曹胜东") {
		t.Fatalf("expected SplitReviewed=true with handoff note, got reviewed=%v note=%q", got.SplitReviewed, got.SplitReviewNote)
	}
	if got.SourceAssignee != "曹胜东" || got.SourceAssigneeID != "u_csd" {
		t.Fatalf("expected assignee updated to 曹胜东/u_csd, got %q/%q", got.SourceAssignee, got.SourceAssigneeID)
	}
	if got.Status != domain.StatusArchived || got.HandedOffTo != "曹胜东" || got.Phase != "已转交给 曹胜东" {
		t.Fatalf("expected moved to 已转交 (archived), got st=%s handoff=%q phase=%q", got.Status, got.HandedOffTo, got.Phase)
	}
}

func TestIsLikelyYunxiaoAccountIDAndLocalMemberMerge(t *testing.T) {
	if !sources.IsLikelyYunxiaoAccountID("6b1f6663a0a917437aba78e3") {
		t.Fatalf("expected 24-hex Yunxiao userId to be valid")
	}
	if sources.IsLikelyYunxiaoAccountID("梁子实") || sources.IsLikelyYunxiaoAccountID("") || sources.IsLikelyYunxiaoAccountID("a") || sources.IsLikelyYunxiaoAccountID("name with space") {
		t.Fatalf("expected Chinese name / empty / whitespace token to be rejected as Yunxiao accountId")
	}
	cfg := domain.DefaultSettings()
	cfg.SplitMemberProfiles = []domain.SplitMemberProfile{
		{ID: "", Name: "梁子实", Roles: []string{"backend_other"}},
		{ID: "6b176bfb6637c0265674db88", Name: "曹胜东", Roles: []string{"backend_other"}},
	}
	merged := intelMergeLocalSplitMembers(nil, cfg, domain.Task{}, nil)
	if len(merged) != 1 || merged[0].ID != "6b176bfb6637c0265674db88" {
		t.Fatalf("expected unbound Chinese name excluded from merged members, got %+v", merged)
	}
}
