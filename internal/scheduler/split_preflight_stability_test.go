package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

func TestSplitQueueUpdateStageDoesNotBumpUpdatedAtOnStreamingText(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := intelTestNewScheduler(t)

	now := time.Now().UTC()
	task := domain.Task{
		ID:        "tsk_stream_stable",
		Title:     "并发拆单列表稳定性测试",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	stage1Done := make(chan struct{})
	stage2Done := make(chan struct{})
	releaseRun := make(chan struct{})

	sched.splitQueue.proposalFn = func(rCtx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		onStage(domain.SplitJobAnalyzing, "Claude Code · 正在输出方案（已生成 500 字）…")
		close(stage1Done)
		time.Sleep(35 * time.Millisecond)
		onStage(domain.SplitJobAnalyzing, "Claude Code · 正在输出方案（已生成 1600 字）…")
		close(stage2Done)
		<-releaseRun
		return domain.SubtaskSplitProposal{
			TaskID: taskID,
			Mode:   "requirement",
			Items:  []domain.SubtaskSplitItem{{Title: "后端接口开发", Role: "backend_self"}},
		}, nil
	}

	if _, err := sched.StartSplitJob(ctx, task.ID, domain.SplitProposalOptions{UseAI: true, Mode: "requirement"}); err != nil {
		t.Fatalf("StartSplitJob: %v", err)
	}

	<-stage1Done
	j1, ok := sched.GetSplitJob(task.ID)
	if !ok {
		t.Fatalf("expected job after stage1")
	}
	t1 := j1.UpdatedAt

	<-stage2Done
	j2, ok := sched.GetSplitJob(task.ID)
	if !ok {
		t.Fatalf("expected job after stage2")
	}
	if !strings.Contains(j2.Stage, "1600 字") {
		t.Fatalf("expected stage text updated to 1600 字, got %q", j2.Stage)
	}
	if !j2.UpdatedAt.Equal(t1) {
		t.Fatalf("streaming stage text update must NOT bump UpdatedAt: before=%v after=%v", t1, j2.UpdatedAt)
	}

	close(releaseRun)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := sched.GetSplitJob(task.ID)
		if cur.Status == domain.SplitJobReady {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	jDone, _ := sched.GetSplitJob(task.ID)
	if jDone.Status != domain.SplitJobReady {
		t.Fatalf("expected job ready, got %s", jDone.Status)
	}
}

func TestSplitPreflightMultiRoundFollowUpEliminationAndReset(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := intelTestNewScheduler(t)

	now := time.Now().UTC()
	task := domain.Task{
		ID:          "tsk_preflight_multi",
		Title:       "【后端】美甲师认证管理后台",
		Description: "支持认证、撤销与操作记录查询",
		Status:      domain.StatusInbox,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	roundCall := 0
	var capturedOpts []domain.SplitProposalOptions
	sched.splitQueue.proposalFn = func(rCtx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		roundCall++
		capturedOpts = append(capturedOpts, opts)
		var prop domain.SubtaskSplitProposal
		switch roundCall {
		case 1:
			// Round 1: initial preflight finds 2 pending clarifications
			prop = domain.SubtaskSplitProposal{
				TaskID: taskID,
				Mode:   "requirement",
				Clarification: &domain.SplitClarificationReport{
					Clarity: "needs_clarification",
					Summary: "有 2 项待澄清点",
					Items: []domain.SplitClarificationItem{
						{ID: "clr_1", Severity: "blocking", Question: "操作记录是否需要持久化独立审计表？", DefaultAssumption: "新建独立审计表"},
						{ID: "clr_2", Severity: "blocking", Question: "管理后台权限校验是否复用现有角色？", DefaultAssumption: "复用现有后台权限体系"},
					},
				},
			}
		case 2:
			// Round 2: user challenges #2; AI verifies and eliminates #2 with explicit dismissedItems
			prop = domain.SubtaskSplitProposal{
				TaskID: taskID,
				Mode:   "requirement",
				Clarification: &domain.SplitClarificationReport{
					Clarity: "needs_clarification",
					Summary: "权限校验已核实无需澄清，剩余 1 项待确认。",
					Items: []domain.SplitClarificationItem{
						{ID: "clr_1", Severity: "blocking", Question: "操作记录是否需要持久化独立审计表？", DefaultAssumption: "新建独立审计表"},
					},
					DismissedItems: []domain.SplitClarificationDismissed{
						{ID: "clr_2", Question: "管理后台权限校验是否复用现有角色？", Reason: "AdminPermissionService 已统一拦截，无需单独澄清"},
					},
				},
			}
		case 3:
			// Round 3: user challenges #1; AI eliminates #1 even without explicitly echoing dismissedItems
			prop = domain.SubtaskSplitProposal{
				TaskID: taskID,
				Mode:   "requirement",
				Clarification: &domain.SplitClarificationReport{
					Clarity: "clear",
					Summary: "所有待澄清项均已核实清楚，可直接拆单。",
					Items:   nil,
				},
			}
		case 4:
			// Round 4: freshReset preflight starts clean at ReviewRound 1 with no stale dismissedItems
			prop = domain.SubtaskSplitProposal{
				TaskID: taskID,
				Mode:   "requirement",
				Clarification: &domain.SplitClarificationReport{
					Clarity: "clear",
					Summary: "重新预审完成，需求清晰。",
					Items:   nil,
				},
			}
		}
		intelApplyClarificationPolicy(&prop, domain.AppSettings{}, opts)
		return prop, nil
	}

	waitReady := func(wantRound int) domain.SplitJob {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			j, ok := sched.GetSplitJob(task.ID)
			if ok && j.Status == domain.SplitJobReady && j.Round == wantRound {
				return j
			}
			time.Sleep(15 * time.Millisecond)
		}
		j, _ := sched.GetSplitJob(task.ID)
		t.Fatalf("timed out waiting for ready round=%d, got status=%s round=%d", wantRound, j.Status, j.Round)
		return j
	}

	// Round 1: initial preflight
	if _, err := sched.StartSplitJob(ctx, task.ID, domain.SplitProposalOptions{
		UseAI:       true,
		Mode:        "requirement",
		AnalyzeOnly: true,
	}); err != nil {
		t.Fatalf("R1 StartSplitJob: %v", err)
	}
	j1 := waitReady(1)
	if j1.Proposal == nil || j1.Proposal.Clarification == nil || len(j1.Proposal.Clarification.Items) != 2 || j1.Proposal.Clarification.ReviewRound != 1 {
		t.Fatalf("unexpected R1 clarification: %+v", j1.Proposal)
	}

	// Round 2: follow-up eliminates #2
	if _, err := sched.StartSplitJob(ctx, task.ID, domain.SplitProposalOptions{
		UseAI:           true,
		Mode:            "requirement",
		AnalyzeOnly:     true,
		ClarifyFollowUp: true,
		ExtraPrompt:     "第2条去查下 AdminPermissionService，已有统一拦截不需要澄清",
	}); err != nil {
		t.Fatalf("R2 StartSplitJob: %v", err)
	}
	j2 := waitReady(2)
	c2 := j2.Proposal.Clarification
	if len(c2.Items) != 1 || len(c2.DismissedItems) != 1 || c2.ReviewRound != 2 || c2.DismissedItems[0].Round != 2 {
		t.Fatalf("expected R2 to have 1 remaining item and 1 dismissed item (round 2), got %+v", c2)
	}
	if len(capturedOpts[1].RevisionHistory) != 1 || len(capturedOpts[1].RevisionHistory[0].ItemSummaries) == 0 {
		t.Fatalf("expected R2 RevisionHistory to carry R1 preflight items, got %+v", capturedOpts[1].RevisionHistory)
	}

	// Round 3: second follow-up eliminates #1 and converges to clear, keeping both dismissed items
	if _, err := sched.StartSplitJob(ctx, task.ID, domain.SplitProposalOptions{
		UseAI:           true,
		Mode:            "requirement",
		AnalyzeOnly:     true,
		ClarifyFollowUp: true,
		ExtraPrompt:     "第1条已有统一操作审计表，不需要新建表",
	}); err != nil {
		t.Fatalf("R3 StartSplitJob: %v", err)
	}
	j3 := waitReady(3)
	c3 := j3.Proposal.Clarification
	if c3.Clarity != "clear" || len(c3.Items) != 0 || len(c3.DismissedItems) != 2 || c3.ReviewRound != 3 {
		t.Fatalf("expected R3 clear with 0 items and 2 cumulative dismissed items, got %+v", c3)
	}
	if !strings.Contains(j3.Stage, "需求清晰") {
		t.Fatalf("expected R3 stage to reflect clear preflight, got %q", j3.Stage)
	}

	// Round 4: FreshReset ("放弃重审") wipes history & dismissed items and resets to round 1
	if _, err := sched.StartSplitJob(ctx, task.ID, domain.SplitProposalOptions{
		UseAI:       true,
		Mode:        "requirement",
		AnalyzeOnly: true,
		FreshReset:  true,
	}); err != nil {
		t.Fatalf("R4 FreshReset StartSplitJob: %v", err)
	}
	j4 := waitReady(1)
	if len(j4.History) != 1 || len(j4.Proposal.Clarification.DismissedItems) != 0 || j4.Proposal.Clarification.ReviewRound != 1 {
		t.Fatalf("expected FreshReset to clear prior history/dismissedItems, got hist=%d clar=%+v", len(j4.History), j4.Proposal.Clarification)
	}

	// Clear-all draft patch ("放弃结果") clears Clarification, DraftItems, History, and Stage cleanly
	cleared, err := sched.UpdateSplitJobDraft(ctx, task.ID, domain.SplitJobDraftPatch{
		HasDraftItems:    true,
		DraftItems:       nil,
		HasClarification: true,
		Clarification:    nil,
		HasHistory:       true,
		History:          nil,
	})
	if err != nil {
		t.Fatalf("UpdateSplitJobDraft clear-all: %v", err)
	}
	if cleared.Proposal.Clarification != nil || len(cleared.History) != 0 || cleared.Stage != "" {
		t.Fatalf("expected clear-all patch to wipe clarification, history, and stage, got clar=%+v hist=%d stage=%q", cleared.Proposal.Clarification, len(cleared.History), cleared.Stage)
	}
}

func TestSplitPreflightPromptAndJSONParseDismissedOverlap(t *testing.T) {
	opts := domain.SplitProposalOptions{
		UseAI:           true,
		Mode:            "requirement",
		AnalyzeOnly:     true,
		ClarifyFollowUp: true,
		ExtraPrompt:     "请核实权限拦截是否已存在",
		Clarifications: []domain.SplitClarificationItem{
			{ID: "clr_1", Severity: "blocking", Question: "权限拦截是否已存在？"},
		},
	}
	prompt := intelBuildSplitPromptWithOptions(
		domain.Task{ID: "t1", Title: "美甲师后台"},
		"requirement",
		domain.AppSettings{},
		sources.YunxiaoSplitContext{},
		opts,
		nil, nil, "", nil, "", nil, false,
	)
	if !strings.Contains(prompt, "需求预审多轮追问复核") || !strings.Contains(prompt, "dismissedItems") || !strings.Contains(prompt, "本轮需求预审追问与核查要求") {
		t.Fatalf("expected follow-up preflight prompt rules and schema, got:\n%s", prompt)
	}

	// Even if LLM accidentally outputs an item in BOTH dismissedItems and items, parser deduplicates and eliminates it.
	raw := `{"rationale":"已查证代码","clarification":{"clarity":"needs_clarification","summary":"已核实无需澄清","items":[{"severity":"blocking","question":"权限拦截是否已存在？"}],"dismissedItems":[{"question":"权限拦截是否已存在？","reason":"Filter 已统一处理"}]},"items":[]}`
	parsed, ok := intelParseSplitJSONFull("t1", raw, "requirement", domain.AppSettings{}, 0, true)
	if !ok || parsed.Clarification == nil {
		t.Fatalf("expected valid parse")
	}
	if len(parsed.Clarification.Items) != 0 || parsed.Clarification.Clarity != "clear" || len(parsed.Clarification.DismissedItems) != 1 {
		t.Fatalf("expected overlapping dismissed item removed from items and clarity flipped to clear, got %+v", parsed.Clarification)
	}
}

func TestSplitPreflightFollowUpPreservesExistingDraftItems(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := intelTestNewScheduler(t)

	now := time.Now().UTC()
	task := domain.Task{ID: "tsk_preserve_draft", Title: "带草稿复核待澄清", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	call := 0
	sched.splitQueue.proposalFn = func(rCtx context.Context, taskID string, opts domain.SplitProposalOptions, onStage func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		call++
		var prop domain.SubtaskSplitProposal
		if call == 1 {
			prop = domain.SubtaskSplitProposal{
				TaskID:    taskID,
				Mode:      "requirement",
				Rationale: "按默认假设出两张子单",
				Items: []domain.SubtaskSplitItem{
					{Title: "后端接口实现", Role: "backend_self"},
					{Title: "前端页面联调", Role: "frontend"},
				},
				Clarification: &domain.SplitClarificationReport{
					Clarity: "minor_gaps",
					Summary: "有 1 处细节待确认",
					Items:   []domain.SplitClarificationItem{{ID: "clr_1", Severity: "advisory", Question: "分页默认值是否为 20？"}},
				},
			}
		} else {
			prop = domain.SubtaskSplitProposal{
				TaskID: taskID,
				Mode:   "requirement",
				Clarification: &domain.SplitClarificationReport{
					Clarity:        "clear",
					Summary:        "已核实接口统一默认 20，无需澄清。",
					Items:          nil,
					DismissedItems: []domain.SplitClarificationDismissed{{ID: "clr_1", Question: "分页默认值是否为 20？", Reason: "BasePageRequest 已固定默认 20"}},
				},
			}
		}
		intelApplyClarificationPolicy(&prop, domain.AppSettings{}, opts)
		return prop, nil
	}

	waitReady := func(wantRound int) domain.SplitJob {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			j, ok := sched.GetSplitJob(task.ID)
			if ok && j.Status == domain.SplitJobReady && j.Round == wantRound {
				return j
			}
			time.Sleep(15 * time.Millisecond)
		}
		j, _ := sched.GetSplitJob(task.ID)
		t.Fatalf("timed out waiting for ready round=%d, got status=%s round=%d", wantRound, j.Status, j.Round)
		return j
	}

	if _, err := sched.StartSplitJob(ctx, task.ID, domain.SplitProposalOptions{UseAI: true, Mode: "requirement"}); err != nil {
		t.Fatalf("R1 StartSplitJob: %v", err)
	}
	waitReady(1)

	if _, err := sched.StartSplitJob(ctx, task.ID, domain.SplitProposalOptions{
		UseAI:              true,
		Mode:               "requirement",
		AnalyzeOnly:        true,
		ClarifyFollowUp:    true,
		PreserveDraftItems: true,
		ExtraPrompt:        "BasePageRequest 默认 20，无需澄清",
	}); err != nil {
		t.Fatalf("R2 StartSplitJob: %v", err)
	}
	j2 := waitReady(2)
	if len(j2.DraftItems) != 2 || j2.Proposal.Clarification.DraftHeld || len(j2.Proposal.Clarification.Items) != 0 || len(j2.Proposal.Clarification.DismissedItems) != 1 {
		t.Fatalf("expected existing 2 draft items preserved while clarification eliminated, got items=%d clar=%+v", len(j2.DraftItems), j2.Proposal.Clarification)
	}
}

func TestPreflightDedicatedPromptCoverageBlindSpotsAndConfidenceCalibration(t *testing.T) {
	// 1. Dedicated standalone preflight prompt: no subtask-splitting noise, 6500-rune desc budget, external link warning, ignored item excluded.
	longBody := strings.Repeat("需求细节说明", 600) // 3600 runes (>2400 old cap, <6500 new preflight cap)
	markerTail := "TAIL_MARKER_AT_3600_RUNES"
	task := domain.Task{
		ID:          "t_trust_1",
		Title:       "【后端】美甲师认证管理后台",
		Description: longBody + "\n原型见 https://www.figma.com/file/abc123/nail-auth\n图片 https://foo.oss-cn-hangzhou.aliyuncs.com/a.png\n" + markerTail,
		Comments:    []domain.TaskComment{{Author: "产品", Content: "补充文档见 https://yingta.feishu.cn/docx/xyz999"}},
	}
	opts := domain.SplitProposalOptions{
		UseAI:       true,
		Mode:        "requirement",
		AnalyzeOnly: true,
		Clarifications: []domain.SplitClarificationItem{
			{ID: "c1", Severity: "advisory", Question: "用户已忽略的问题", Ignored: true},
		},
	}
	prompt := intelBuildSplitPromptWithOptions(
		task, "requirement", domain.AppSettings{}, sources.YunxiaoSplitContext{}, opts,
		nil, nil, "", nil, "auto", []intelSplitRepoTarget{{Name: "bffoona", Path: "/tmp/bffoona"}}, false,
	)
	if !strings.Contains(prompt, "先反证再提问") || !strings.Contains(prompt, "4 轮 / 8 次") {
		t.Fatalf("expected dedicated preflight prompt with 4-round/8-call budget")
	}
	if strings.Contains(prompt, "云效工单写法与三类排版风格") {
		t.Fatalf("standalone preflight prompt should not include subtask-splitting Yunxiao formatting noise")
	}
	if !strings.Contains(prompt, markerTail) {
		t.Fatalf("expected 3600-rune description NOT to be truncated under 6500-rune preflight budget")
	}
	if !strings.Contains(prompt, "figma.com/file/abc123/nail-auth") || !strings.Contains(prompt, "feishu.cn/docx/xyz999") {
		t.Fatalf("expected external prototype/doc links surfaced in blind-spot warning")
	}
	extLinks := intelExtractExternalDocLinks(task)
	if len(extLinks) != 2 || strings.Contains(strings.Join(extLinks, ","), "aliyuncs.com/a.png") {
		t.Fatalf("OSS image asset URL should not be treated as external doc link, got %+v", extLinks)
	}
	if !strings.Contains(prompt, "评审人已主动忽略的条目") {
		t.Fatalf("expected user-ignored item surfaced in do-not-re-raise block")
	}

	// 2. Parse evidence, confidence, checkedFiles, and calibrate against actual inspection coverage.
	raw := `{
		"rationale": "核对了需求正文",
		"clarification": {
			"clarity": "needs_clarification",
			"summary": "有 3 处待核实",
			"checkedFiles": ["AuthController.java", "AuthService.java"],
			"items": [
				{"severity":"blocking","confidence":"high","question":"现有接口是否支持撤销认证状态流转？","evidence":"正文未说明撤销状态流转"},
				{"severity":"blocking","confidence":"low","question":"弹窗按钮文案是否需要红字高亮？","evidence":"疑似在 Figma 原型里定义"},
				{"severity":"blocking","confidence":"high","question":"认证撤销后历史帖子徽标是否同步隐藏？","evidence":"正文仅写支持撤销认证，未说明历史帖子处理"}
			]
		},
		"items": []
	}`
	parsed, ok := intelParseSplitJSONFull(task.ID, raw, "requirement", domain.AppSettings{}, 0, true)
	if !ok || parsed.Clarification == nil {
		t.Fatalf("expected valid parse")
	}
	// Item #2 had confidence=low + severity=blocking -> parser must downgrade severity to advisory!
	if parsed.Clarification.Items[1].Severity != "advisory" || parsed.Clarification.Items[1].Confidence != "low" {
		t.Fatalf("expected low-confidence item downgraded to advisory, got %+v", parsed.Clarification.Items[1])
	}
	// Simulate CodeInspected=false and attach grounded coverage
	parsed.CodeInspected = false
	intelAttachClarificationCoverage(&parsed, task, opts, nil)

	cov := parsed.Clarification.Coverage
	if cov == nil || cov.DescTruncated || cov.CodeInspected || len(cov.ExternalLinks) != 2 || len(cov.CheckedFiles) != 2 {
		t.Fatalf("unexpected coverage metadata: %+v", cov)
	}
	if len(cov.BlindSpots) < 2 {
		t.Fatalf("expected blind spots for uninspected code + external links, got %+v", cov.BlindSpots)
	}
	// Item #1 mentions "现有接口" while CodeInspected=false -> high confidence must be downgraded to medium!
	if parsed.Clarification.Items[0].Confidence != "medium" {
		t.Fatalf("expected code-related item downgraded from high to medium when code was not inspected, got %+v", parsed.Clarification.Items[0])
	}
	// Item #3 is pure product rule with concrete evidence -> stays high!
	if parsed.Clarification.Items[2].Confidence != "high" {
		t.Fatalf("expected grounded product-rule item to stay high confidence, got %+v", parsed.Clarification.Items[2])
	}

	// 3. Ignored item does not count as unresolved or blocking.
	parsed.Clarification.Items[0].Ignored = true
	parsed.Clarification.Items[2].Ignored = true
	tot, blk := intelCountUnresolvedClarifications(parsed.Clarification)
	if tot != 1 || blk != 0 {
		t.Fatalf("expected 1 remaining advisory item and 0 blocking after ignoring blocking items, got tot=%d blk=%d", tot, blk)
	}
}
