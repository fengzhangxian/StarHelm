package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestSplitMemberProfilesPromptAndAutoAssigneeResolution(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.SplitRoles = []domain.SplitRoleConfig{
		{ID: "backend_other", Label: "后端（其他服务）", OwnerScope: "other", Tone: "other"},
		{ID: "ops_deploy", Label: "运维部署", OwnerScope: "other", Tone: "ops"},
	}
	cfg.SplitMemberProfiles = []domain.SplitMemberProfile{
		{ID: "yx_csd", Name: "曹胜东", Roles: []string{"backend_other"}, Responsibility: "负责 OONA 社区内容、模板发布"},
		{ID: "yx_lll", Name: "李立龙", Roles: []string{"backend_other"}, Responsibility: "负责 IoT 设备物模型与 MQTT"},
		{ID: "yx_ops", Name: "周明", Roles: []string{"ops_deploy"}, Responsibility: "负责 K8s 集群与发布流水线"},
	}

	task := domain.Task{
		ID:    "t_split_1",
		Title: "OONA 模板发布接入物模型状态并新增运维监控",
	}
	yxCtx := sources.YunxiaoSplitContext{
		CanCreate: true,
		Members: []domain.TaskMemberOption{
			{ID: "yx_csd", Name: "曹胜东"},
			{ID: "yx_lll", Name: "李立龙"},
			{ID: "yx_ops", Name: "周明"},
		},
	}

	// 1. Prompt must carry both custom roles AND per-member responsibility descriptions
	prompt := intelBuildSplitPromptWithOptions(task, "requirement", cfg, yxCtx, domain.SplitProposalOptions{Mode: "requirement"}, nil, nil, "", nil, "", nil, false)
	for _, want := range []string{"运维部署（role=ops_deploy", "【团队成员分工说明", "曹胜东", "负责 OONA 社区内容、模板发布", "李立龙", "负责 IoT 设备物模型与 MQTT", "assigneeName"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected split prompt to contain %q", want)
		}
	}

	// 2. AI JSON returning assigneeName for multi-person role resolves to exact Yunxiao userId,
	//    while single-person custom role auto-fills when AI left assignee empty.
	rawAI := `{"rationale":"按成员分工拆解","items":[
		{"role":"backend_other","ownerScope":"other","assigneeName":"李立龙","title":"物模型状态上报支持","description":"补充物模型上报字段","dependsOnIndex":-1},
		{"role":"ops_deploy","ownerScope":"other","title":"配置监控告警","description":"补充大盘监控","dependsOnIndex":0}
	]}`
	prop, ok := intelParseSplitJSONWithCfg(task.ID, rawAI, "requirement", cfg)
	if !ok || len(prop.Items) != 2 {
		t.Fatalf("expected 2 parsed items, ok=%v len=%d", ok, len(prop.Items))
	}
	intelEnrichSplitProposal(&prop, task, cfg, yxCtx)
	if prop.Items[0].AssigneeID != "yx_lll" || prop.Items[0].AssigneeName != "李立龙" {
		t.Fatalf("expected AI-selected 李立龙 to resolve to yx_lll, got %+v", prop.Items[0])
	}
	if prop.Items[1].Role != "ops_deploy" || prop.Items[1].AssigneeID != "yx_ops" || prop.Items[1].AssigneeName != "周明" {
		t.Fatalf("expected sole ops_deploy member profile to auto-fill 周明 (yx_ops), got %+v", prop.Items[1])
	}
}

func TestSplitRoleNormalizationAndHallucinatedAssigneeGuard(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.SplitRoles = []domain.SplitRoleConfig{
		{ID: "short_x", Label: "端", OwnerScope: "other", Tone: "other"},
		{ID: "backend_other", Label: "后端（其他服务）", OwnerScope: "other", Tone: "other"},
		{ID: "my_be", Label: "后端", OwnerScope: "self", Tone: "self"},
	}

	// Exact label match ("后端") must win over earlier substring match ("后端（其他服务）")
	if got := intelNormalizeSplitRoleWithCfg("后端", cfg); got != "my_be" {
		t.Fatalf("expected exact label '后端' -> my_be, got %q", got)
	}
	// Single-rune label ("端") must not capture unrelated multi-char labels; fallback must pick configured self role ("my_be"), not deleted "backend_self"
	if got := intelNormalizeSplitRoleWithCfg("未知端类型", cfg); got != "my_be" {
		t.Fatalf("expected fallback to configured self role 'my_be', got %q", got)
	}

	// Hallucinated AI assigneeId must be rejected when project member list is populated,
	// while valid assigneeName resolves to real Yunxiao userId; self role ignores stale savedRoleAssignees.
	cfg.SplitRoleAssignees = map[string]domain.SplitRoleAssignee{
		"my_be": {ID: "yx_other", Name: "不该覆盖自己"},
	}
	cfg.SplitMemberProfiles = []domain.SplitMemberProfile{
		{ID: "yx_me", Name: "冯彰显", Roles: []string{"short_x"}, Responsibility: "负责单人自管端"},
	}
	yxCtx := sources.YunxiaoSplitContext{
		CanCreate:       true,
		CurrentUserID:   "yx_me",
		CurrentUserName: "冯彰显",
		Members: []domain.TaskMemberOption{
			{ID: "yx_me", Name: "冯彰显"},
			{ID: "yx_lll", Name: "李立龙"},
		},
	}
	prop := domain.SubtaskSplitProposal{
		TaskID: "t_guard_1",
		Items: []domain.SubtaskSplitItem{
			{Role: "backend_other", OwnerScope: "other", AssigneeID: "hallucinated_999", AssigneeName: "李立龙", Title: "AI 编造 ID 但名字对"},
			{Role: "backend_other", OwnerScope: "other", AssigneeID: "hallucinated_888", AssigneeName: "不存在的人", Title: "AI 编造 ID 和名字"},
			{Role: "my_be", OwnerScope: "self", Title: "自己负责的自定义端"},
			{Role: "short_x", OwnerScope: "other", Title: "唯一成员恰好是自己"},
		},
	}
	intelEnrichSplitProposal(&prop, domain.Task{ID: "t_guard_1"}, cfg, yxCtx)

	if prop.Items[0].AssigneeID != "yx_lll" || prop.Items[0].AssigneeName != "李立龙" {
		t.Fatalf("expected item[0] to resolve by name to yx_lll, got %+v", prop.Items[0])
	}
	if prop.Items[1].AssigneeID != "" {
		t.Fatalf("expected hallucinated assigneeId to be cleared on item[1], got %+v", prop.Items[1])
	}
	if prop.Items[2].AssigneeID != "yx_me" || prop.Items[2].OwnerScope != "self" {
		t.Fatalf("expected self role item[2] to bind CurrentUserID yx_me over savedRoleAssignees, got %+v", prop.Items[2])
	}
	if prop.Items[3].AssigneeID != "yx_me" || prop.Items[3].OwnerScope != "self" {
		t.Fatalf("expected sole-profile CurrentUserID item[3] to sync OwnerScope=self, got %+v", prop.Items[3])
	}
}

func TestSplitPromptDynamicRulesGhostRolePruningAndCloning(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sc := &Scheduler{store: st}

	// 1. SaveSplitRoles prunes deleted role IDs from SplitMemberProfiles
	if _, err := sc.SaveSplitRoles(ctx, []domain.SplitRoleConfig{
		{ID: "my_be", Label: "核心后端", OwnerScope: "self", Tone: "self"},
		{ID: "ops_deploy", Label: "运维部署", OwnerScope: "other", Tone: "ops"},
	}); err != nil {
		t.Fatalf("SaveSplitRoles(1): %v", err)
	}
	if _, err := sc.SaveSplitMemberProfiles(ctx, []domain.SplitMemberProfile{
		{ID: "u1", Name: "周明", Roles: []string{"ops_deploy", "my_be"}, Responsibility: "负责发布"},
		{ID: "u2", Name: "仅运维", Roles: []string{"ops_deploy"}, Responsibility: ""},
	}); err != nil {
		t.Fatalf("SaveSplitMemberProfiles: %v", err)
	}
	if _, err := st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.SplitRoleAssignees = map[string]domain.SplitRoleAssignee{
			"ops_deploy": {ID: "u1", Name: "周明"},
			"my_be":      {ID: "u0", Name: "冯彰显"},
		}
		return nil
	}); err != nil {
		t.Fatalf("seed SplitRoleAssignees: %v", err)
	}
	if _, err := sc.SaveSplitRoles(ctx, []domain.SplitRoleConfig{
		{ID: "my_be", Label: "核心后端", OwnerScope: "self", Tone: "self"},
	}); err != nil {
		t.Fatalf("SaveSplitRoles(2): %v", err)
	}
	cfgAfter, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if len(cfgAfter.SplitMemberProfiles) != 1 || len(cfgAfter.SplitMemberProfiles[0].Roles) != 1 || cfgAfter.SplitMemberProfiles[0].Roles[0] != "my_be" {
		t.Fatalf("expected ops_deploy pruned from member profiles, got %+v", cfgAfter.SplitMemberProfiles)
	}
	if _, exists := cfgAfter.SplitRoleAssignees["ops_deploy"]; exists {
		t.Fatalf("expected deleted ops_deploy pruned from SplitRoleAssignees, got %+v", cfgAfter.SplitRoleAssignees)
	}

	// 2. Prompt Rules 4 & 5 dynamically use custom role IDs instead of hardcoded backend_self / 6 built-ins
	prompt := intelBuildSplitPromptWithOptions(
		domain.Task{ID: "t_dyn", Title: "自定义端测试"},
		"requirement",
		cfgAfter,
		sources.YunxiaoSplitContext{},
		domain.SplitProposalOptions{Mode: "requirement"},
		nil, nil, "", nil, "", nil, false,
	)
	if !strings.Contains(prompt, "输出 1 条 `my_be`") {
		t.Fatalf("expected Rule 4 to reference custom self role `my_be`, got prompt excerpt:\n%s", prompt[:min(len(prompt), 900)])
	}
	if strings.Contains(prompt, "role 仅限 `app`、`algorithm`、`backend_self`") {
		t.Fatalf("Rule 5 must not hardcode the 6 built-in roles when custom roles are configured")
	}

	// 3. Heuristic single-item fallback honors custom self role
	heur := intelHeuristicSplitTaskWithMode(domain.Task{ID: "t_h", Title: "简单优化"}, "requirement", cfgAfter)
	if len(heur.Items) != 1 || heur.Items[0].Role != "my_be" || heur.Items[0].RoleLabel != "核心后端" {
		t.Fatalf("expected heuristic fallback to use custom self role my_be, got %+v", heur.Items)
	}

	// 4. Locked item & offline AI AssigneeName must not be overwritten by intelEnrichSplitProposal
	cfgOffline := domain.DefaultSettings()
	cfgOffline.SplitRoleAssignees = map[string]domain.SplitRoleAssignee{
		"backend_other": {ID: "yx_default", Name: "默认人"},
	}
	propOff := domain.SubtaskSplitProposal{
		TaskID: "t_off",
		Items: []domain.SubtaskSplitItem{
			{Role: "backend_other", OwnerScope: "other", AssigneeName: "李立龙", Title: "离线 AI 指派"},
			{Role: "backend_other", OwnerScope: "other", AssigneeID: "u_keep", AssigneeName: "锁定人", Locked: true, Title: "用户锁定"},
		},
	}
	intelEnrichSplitProposal(&propOff, domain.Task{ID: "t_off"}, cfgOffline, sources.YunxiaoSplitContext{})
	if propOff.Items[0].AssigneeName != "李立龙" || propOff.Items[0].AssigneeID != "" {
		t.Fatalf("expected offline AI AssigneeName preserved without default clobber, got %+v", propOff.Items[0])
	}
	if propOff.Items[1].AssigneeID != "u_keep" || propOff.Items[1].AssigneeName != "锁定人" {
		t.Fatalf("expected locked item assignee preserved verbatim, got %+v", propOff.Items[1])
	}

	// 5. cloneSplitProposal deep-copies SplitRoles and SplitMemberProfiles[*].Roles
	orig := &domain.SubtaskSplitProposal{
		TaskID: "t_clone",
		SplitRoles: []domain.SplitRoleConfig{
			{ID: "my_be", Label: "核心后端", OwnerScope: "self", Tone: "self"},
		},
		SplitMemberProfiles: []domain.SplitMemberProfile{
			{ID: "u1", Name: "周明", Roles: []string{"my_be"}, Responsibility: "发布"},
		},
	}
	cloned := cloneSplitProposal(orig)
	cloned.SplitRoles[0].Label = "被篡改"
	cloned.SplitMemberProfiles[0].Roles[0] = "other"
	if orig.SplitRoles[0].Label != "核心后端" || orig.SplitMemberProfiles[0].Roles[0] != "my_be" {
		t.Fatalf("expected cloneSplitProposal to deep copy SplitRoles and SplitMemberProfiles, orig=%+v", orig)
	}
}

func TestNonYunxiaoSplitOmitsSourceHeaderAndCarriesOriginalAttachments(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "issue.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 0x50, 0x4E, 0x47}, 0o644); err != nil {
		t.Fatalf("write img: %v", err)
	}

	// 1. Non-Yunxiao sources (DingTalk / Dida365 / Local) must NOT emit "原需求：" header.
	for _, src := range []domain.SourceKind{domain.SourceDingTalkDida, domain.SourceDida, domain.SourceLocal} {
		parent := domain.Task{
			ID:          "t_" + string(src),
			Source:      src,
			SourceLabel: "钉钉 · 单聊",
			SourceURL:   "https://example.com/orig",
			Title:       "原需求标题",
		}
		md := intelBuildYunxiaoSubtaskMarkdown(parent, domain.SubtaskSplitItem{}, "排查接口 500 问题")
		if strings.Contains(md, "原需求：") {
			t.Fatalf("source %s should omit 原需求 header, got %q", src, md)
		}
		if md != "排查接口 500 问题" {
			t.Fatalf("unexpected markdown for source %s: %q", src, md)
		}
	}

	// 2. Yunxiao parent MUST keep "原需求：" link header.
	yxParent := domain.Task{
		ID:          "t_yx",
		Source:      domain.SourceYunxiao,
		SourceLabel: "云效 · WTFP-1755",
		SourceURL:   "https://devops.aliyun.com/projex/project/p1/workitem/w1",
		Title:       "图片去 Base64",
	}
	yxMd := intelBuildYunxiaoSubtaskMarkdown(yxParent, domain.SubtaskSplitItem{}, "重构上传接口")
	if !strings.Contains(yxMd, "- **关联原需求**：[WTFP-1755 · 图片去 Base64](https://devops.aliyun.com/projex/project/p1/workitem/w1)") {
		t.Fatalf("expected Yunxiao source header preserved, got %q", yxMd)
	}

	// 3. intelEnrichSplitProposal auto-populates original attachments onto non-locked items for non-Yunxiao tasks,
	//    respects locked items, and does NOT auto-attach onto Yunxiao parent tasks.
	cfg := domain.DefaultSettings()
	dtTask := domain.Task{
		ID:     "t_dt_img",
		Source: domain.SourceDingTalkDida,
		Title:  "带图钉钉需求",
		Attachments: []domain.Attachment{
			{ID: "att_1", Name: "issue.png", StoredPath: imgPath, MimeType: "image/png"},
		},
	}
	propDT := domain.SubtaskSplitProposal{
		TaskID: dtTask.ID,
		Mode:   "requirement",
		Items: []domain.SubtaskSplitItem{
			{Title: "后端排查", Role: "backend_self"},
			{Title: "用户锁定项", Role: "backend_other", Locked: true, Attachments: []domain.SplitRefFile{}},
		},
	}
	intelEnrichSplitProposal(&propDT, dtTask, cfg, sources.YunxiaoSplitContext{CanCreate: true})
	if len(propDT.Items[0].Attachments) != 1 || propDT.Items[0].Attachments[0].StoredPath != imgPath {
		t.Fatalf("expected non-Yunxiao item[0] to auto-carry original attachment, got %+v", propDT.Items[0].Attachments)
	}
	if len(propDT.Items[1].Attachments) != 0 {
		t.Fatalf("expected locked item[1] attachments preserved empty, got %+v", propDT.Items[1].Attachments)
	}

	yxTaskWithAtt := dtTask
	yxTaskWithAtt.Source = domain.SourceYunxiao
	propYX := domain.SubtaskSplitProposal{
		TaskID: yxTaskWithAtt.ID,
		Mode:   "requirement",
		Items:  []domain.SubtaskSplitItem{{Title: "云效子单", Role: "backend_self"}},
	}
	intelEnrichSplitProposal(&propYX, yxTaskWithAtt, cfg, sources.YunxiaoSplitContext{CanCreate: true})
	if len(propYX.Items[0].Attachments) != 0 {
		t.Fatalf("expected Yunxiao parent subtask not to force-attach original files by default, got %+v", propYX.Items[0].Attachments)
	}
}

func TestIntelSanitizeYunxiaoTextAndCoordinatorSelfOverride(t *testing.T) {
	raw := "### 任务要求\n- 完成接口限流配置。\n- **指派依据**：按成员分工由外包研发处理\n- 仅本地参考：内部排查记录\n- 后续由你负责上线观察，并通知外包同事回归。"
	got := intelSanitizeYunxiaoText(raw)
	for _, forbidden := range []string{"指派依据", "仅本地参考", "外包", "由你负责"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("expected intelSanitizeYunxiaoText to strip/replace %q, got:\n%s", forbidden, got)
		}
	}
	if !strings.Contains(got, "完成接口限流配置") || !strings.Contains(got, "协作研发") {
		t.Fatalf("expected core task requirement and 协作研发 preserved, got:\n%s", got)
	}

	// Coordinator self-profile mentioning the same repo must yield to teammate with explicit module ownership.
	cfg := domain.DefaultSettings()
	profiles := []domain.SplitMemberProfile{
		{ID: "yx_me", Name: "冯彰显", Roles: []string{"backend_self"}, Responsibility: "负责 bffoona 架构统筹、SE 评审与整体把关"},
		{ID: "yx_csd", Name: "曹胜东", Roles: []string{"backend_other"}, Responsibility: "主责 bffoona 社区作品推荐、贴纸列表接口开发与维护"},
	}
	item := domain.SubtaskSplitItem{
		Title:       "[服务端] 贴纸列表接口新增分页筛选",
		ServiceName: "bffoona",
		Description: "社区作品推荐与贴纸列表接口开发",
		Role:        "backend_self",
		OwnerScope:  "self",
	}
	parent := domain.Task{ID: "t_coord", Title: "社区作品推荐贴纸列表优化"}
	matched := intelMatchBestMemberProfile(item, parent, profiles, cfg, "yx_me", "冯彰显", true)
	if matched == nil || matched.ID != "yx_csd" {
		t.Fatalf("expected coordinator self-profile to yield to explicit module owner 曹胜东 (yx_csd), got %+v", matched)
	}
}
