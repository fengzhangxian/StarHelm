package codereview

import (
	"context"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type stubCodeupWithLookup struct {
	mockCodeupClient
	workitems map[string]LinkedWorkitemContext
}

func (s *stubCodeupWithLookup) LookupWorkitem(_ context.Context, _ domain.AppSettings, _, serialOrID string) (LinkedWorkitemContext, bool) {
	if lc, ok := s.workitems[strings.ToUpper(strings.TrimSpace(serialOrID))]; ok {
		return lc, true
	}
	return LinkedWorkitemContext{}, false
}

func TestChangeBriefParsingAndBatchMerge(t *testing.T) {
	raw := "```json\n" + `{
		"verdict": "pass",
		"summary": "改动清晰，边界已覆盖，已通过。",
		"changeBrief": "### 改动目的\n支持问卷 v3 新增未满 14 岁档位并默认关闭受限采集。\n\n### 核心改动点\n- 策略层 ` + "`OnboardingPolicy.java`" + ` 拆分默认允许集与协议全集\n\n### 业务逻辑与流转\n` + "```mermaid\\nflowchart LR\\nA[提交年龄] --> B{策略开放}\\nB -->|是| C[落库]\\nB -->|否| D[返回 400]\\n```" + `",
		"findings": []
	}` + "\n```"
	parsed, ok := ParseReviewAIJSON(raw)
	if !ok {
		t.Fatalf("ParseReviewAIJSON failed")
	}
	if parsed.Summary != "改动清晰，边界已覆盖，已通过。" {
		t.Fatalf("unexpected summary: %q", parsed.Summary)
	}
	if !strings.Contains(parsed.ChangeBrief, "### 改动目的") || !strings.Contains(parsed.ChangeBrief, "flowchart LR") {
		t.Fatalf("unexpected changeBrief: %q", parsed.ChangeBrief)
	}

	merged := MergeBatchReviewOutputs([]ParsedReviewOutput{
		{
			Verdict:     "pass",
			Summary:     "批1通过",
			ChangeBrief: "### 改动目的\n支持问卷 v3 年龄策略。\n\n### 核心改动点\n- 新增 `OnboardingPolicy.java`\n\n### 业务逻辑与流转\n```mermaid\nflowchart LR\nA[入口] --> B[校验]\n```\n\n### 设计方案评审\n- **优点**：ThreadLocal 侵入极小。\n- **缺点与权衡**：appId 硬编码耦合。\n\n### 上线风险与方案依赖\n- **上线风险**：低~中，需关注隐藏接口重试率。\n- **方案依赖**：依赖网关注入 X-App-Id 与 Kafka 透传 X-Request-Id。",
		},
		{
			Verdict:     "pass",
			Summary:     "批2通过",
			ChangeBrief: "### 改动目的\n支持问卷 v3 年龄策略。\n\n### 核心改动点\n- 更新 `AdminController.java`\n\n### 业务逻辑与流转\n```mermaid\nflowchart LR\nX[重复图] --> Y[应跳过]\n```\n\n### 设计方案评审\n- **优点**：职责收敛且单测覆盖边界。\n- **缺点与权衡**：跨线程异步编排需显式透传。\n\n### 上线风险与方案依赖\n- **上线风险**：低，本批次仅涉及测试代码，不影响生产运行时行为。\n- **方案依赖**：无外部依赖。",
		},
	})
	if !strings.Contains(merged.ChangeBrief, "OnboardingPolicy.java") || !strings.Contains(merged.ChangeBrief, "AdminController.java") {
		t.Fatalf("merged ChangeBrief missing files from both batches:\n%s", merged.ChangeBrief)
	}
	if strings.Count(merged.ChangeBrief, "### 核心改动点") != 1 {
		t.Fatalf("expected deduplicated section heading, got:\n%s", merged.ChangeBrief)
	}
	if strings.Count(merged.ChangeBrief, "```mermaid") != 1 {
		t.Fatalf("expected at most 1 mermaid block after merge, got:\n%s", merged.ChangeBrief)
	}
	if strings.Count(merged.ChangeBrief, "- **优点**：") != 1 || strings.Count(merged.ChangeBrief, "- **缺点与权衡**：") != 1 {
		t.Fatalf("expected single consolidated pros/cons bullets, got:\n%s", merged.ChangeBrief)
	}
	if strings.Count(merged.ChangeBrief, "- **上线风险**：") != 1 || strings.Count(merged.ChangeBrief, "- **方案依赖**：") != 1 {
		t.Fatalf("expected single consolidated risk/dependency bullets, got:\n%s", merged.ChangeBrief)
	}
	if strings.Contains(merged.ChangeBrief, "无外部依赖") {
		t.Fatalf("expected placeholder 无外部依赖 to be dropped when real dependency exists, got:\n%s", merged.ChangeBrief)
	}
	if strings.Contains(merged.ChangeBrief, "本批次仅涉及测试代码") {
		t.Fatalf("expected test-only batch risk noise to be dropped when real runtime risk exists, got:\n%s", merged.ChangeBrief)
	}
	_, synUser := BuildSynthesizeChangeBriefPrompt(ReviewPromptInput{MR: CodeupMR{RepoName: "push_center", LocalID: "88", Title: "test"}}, []string{"草稿1", "草稿2"})
	if !strings.Contains(synUser, "严禁出现「本批次」") || !strings.Contains(synUser, "草稿1") || !strings.Contains(synUser, "草稿2") {
		t.Fatalf("unexpected synthesize prompt:\n%s", synUser)
	}
}

func TestExtractLinkedWorkitemSerialAndURL(t *testing.T) {
	if got := ExtractLinkedWorkitemSerial("fix policy", "", "feat/wtfp-1987-onboarding-age-v3"); got != "WTFP-1987" {
		t.Fatalf("expected WTFP-1987 from lowercase branch, got %q", got)
	}
	if got := ExtractLinkedWorkitemSerial("[生产][IDWTFP-2041] Push Center · OONA 10007 日志采集", "", "feat/oona-log-correlation"); got != "WTFP-2041" {
		t.Fatalf("expected glued prefix IDWTFP-2041 normalized to WTFP-2041, got %q", got)
	}
	if got := ExtractLinkedWorkitemSerial("fix UTF-8 encoding for [BUGWTFP-1936]", "", ""); got != "WTFP-1936" {
		t.Fatalf("expected UTF-8 skipped and BUGWTFP-1936 normalized to WTFP-1936, got %q", got)
	}
	if got := NormalizeWorkitemSerialCandidate("ID-123"); got != "ID-123" {
		t.Fatalf("expected genuine short prefix ID-123 preserved, got %q", got)
	}
	if got := ExtractLinkedWorkitemIDFromURL("关联需求 https://devops.aliyun.com/projex/project/abc123/req/72b2702be3a74561decf588550 详见说明"); got != "72b2702be3a74561decf588550" {
		t.Fatalf("unexpected extracted URL workitem ID: %q", got)
	}
}

func TestHistoricalMRGenerateChangeBriefAndLinkTask(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	localTask := domain.Task{
		ID:          "tsk_local_1987",
		Source:      domain.SourceYunxiao,
		ExternalID:  "WTFP-1987",
		Title:       "Onboarding 问卷 v3 年龄策略",
		Description: "默认关闭未满 14 岁采集，后台受限态脱敏。",
		SourceURL:   "https://devops.aliyun.com/projex/project/p1/req/wi1987",
		Status:      domain.StatusReview,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, localTask); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	histItem := domain.CodeReviewItem{
		ID:               "cr_hist_1",
		OrgID:            "org1",
		RepoID:           "repo1",
		RepoName:         "bffoona",
		LocalID:          "312",
		Title:            "feat: onboarding age policy",
		DisplayTitle:     "评审 bffoona #312：feat: onboarding age policy",
		SourceBranch:     "feat/onboarding-policy",
		TargetBranch:     "release/daily",
		DiffPreview:      "diff --git a/Policy.java b/Policy.java\n@@ -1 +1 @@\n-old\n+new\n",
		Status:           domain.CRStatusPassed,
		Verdict:          "pass",
		Summary:          "已人工通过。",
		SubmittedOpinion: "PASS",
		ReviewRound:      1,
		History: []domain.CodeReviewRoundRecord{{
			Round:       1,
			Verdict:     "pass",
			Summary:     "已人工通过。",
			SubmittedAs: "PASS",
			ReviewedAt:  now,
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.UpsertCodeReview(ctx, histItem); err != nil {
		t.Fatalf("UpsertCodeReview: %v", err)
	}

	client := &stubCodeupWithLookup{
		workitems: map[string]LinkedWorkitemContext{
			"WTFP-2001": {
				Serial:      "WTFP-2001",
				Title:       "云效远端需求标题",
				Description: "云效远端需求描述详情",
				URL:         "https://devops.aliyun.com/projex/project/p1/req/wi2001",
			},
		},
	}
	var capturedPrompt string
	mgr := NewManager(Options{
		Store:  st,
		Codeup: client,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, opts sources.HelperAIOptions) (string, string, error) {
			capturedPrompt = opts.UserPrompt
			return "### 改动目的\n实现 Onboarding 问卷 v3 年龄策略。\n\n### 核心改动点\n- 更新 `Policy.java`", "test-ai", nil
		},
	})

	// 1. Manual link to remote Yunxiao workitem serial (colleague's task not in local store).
	linkedRemote, err := mgr.LinkTask(ctx, histItem.ID, "", "WTFP-2001")
	if err != nil {
		t.Fatalf("LinkTask remote serial: %v", err)
	}
	if linkedRemote.LinkedWorkitemSerial != "WTFP-2001" || linkedRemote.LinkedWorkitemTitle != "云效远端需求标题" {
		t.Fatalf("unexpected remote linked metadata: %+v", linkedRemote)
	}

	// 2. Manual link to local StarHelm task.
	linkedLocal, err := mgr.LinkTask(ctx, histItem.ID, localTask.ID, "")
	if err != nil {
		t.Fatalf("LinkTask local task: %v", err)
	}
	if linkedLocal.LinkedTaskID != localTask.ID || linkedLocal.LinkedWorkitemSerial != "WTFP-1987" || linkedLocal.LinkedWorkitemTitle != localTask.Title {
		t.Fatalf("unexpected local linked metadata: %+v", linkedLocal)
	}

	// 3. GenerateChangeBrief on historical passed MR must preserve Status/Verdict/Summary/ReviewRound!
	updated, err := mgr.GenerateChangeBrief(ctx, histItem.ID)
	if err != nil {
		t.Fatalf("GenerateChangeBrief: %v", err)
	}
	if updated.Status != domain.CRStatusPassed || updated.Verdict != "pass" || updated.Summary != "已人工通过。" || updated.ReviewRound != 1 {
		t.Fatalf("historical MR review fields were mutated: status=%s verdict=%s summary=%q round=%d", updated.Status, updated.Verdict, updated.Summary, updated.ReviewRound)
	}
	if !strings.Contains(updated.ChangeBrief, "Policy.java") {
		t.Fatalf("expected generated ChangeBrief, got %q", updated.ChangeBrief)
	}
	if !strings.Contains(capturedPrompt, "WTFP-1987") || !strings.Contains(capturedPrompt, "默认关闭未满 14 岁采集") {
		t.Fatalf("expected linked task context in AI prompt, got:\n%s", capturedPrompt)
	}
	if !strings.Contains(capturedPrompt, "### 设计方案评审") || !strings.Contains(capturedPrompt, "### 上线风险与方案依赖") {
		t.Fatalf("expected design evaluation and release risk/dependency sections in ChangeBrief prompt, got:\n%s", capturedPrompt)
	}
	_, revPrompt, _ := BuildReviewPrompt(ReviewPromptInput{
		MR:                CodeupMR{RepoName: "bffoona", LocalID: "312", Title: "test"},
		FileStats:         []domain.CodeReviewDiffFileStat{{Path: "bffoona-core/src/main/java/Policy.java"}},
		AlibabaP3CEnabled: true,
	})
	if !strings.Contains(revPrompt, "### 设计方案评审") || !strings.Contains(revPrompt, "### 上线风险与方案依赖") || !strings.Contains(revPrompt, "评审意见与改动解读一致性校验") {
		t.Fatalf("expected design evaluation, release risk/dependency, and findings consistency sections in Review prompt")
	}
	if !strings.Contains(revPrompt, "阿里巴巴 Java 开发手册（P3C）") || !strings.Contains(revPrompt, "ThreadPoolExecutor") {
		t.Fatalf("expected Alibaba P3C Java core guidelines injected for Java MR")
	}
	_, tsPrompt, _ := BuildReviewPrompt(ReviewPromptInput{
		MR:                CodeupMR{RepoName: "oona-web", LocalID: "212", Title: "banner"},
		FileStats:         []domain.CodeReviewDiffFileStat{{Path: "src/features/BannersPage.tsx"}},
		AlibabaP3CEnabled: true,
	})
	if strings.Contains(tsPrompt, "阿里巴巴 Java 开发手册（P3C）") {
		t.Fatalf("expected Alibaba Java P3C guidelines NOT injected for non-Java MR")
	}
	_, disabledPrompt, _ := BuildReviewPrompt(ReviewPromptInput{
		MR:                CodeupMR{RepoName: "bffoona", LocalID: "312", Title: "test"},
		FileStats:         []domain.CodeReviewDiffFileStat{{Path: "Policy.java"}},
		AlibabaP3CEnabled: false,
	})
	if strings.Contains(disabledPrompt, "阿里巴巴 Java 开发手册（P3C）") {
		t.Fatalf("expected Alibaba P3C guidelines skipped when disabled")
	}
	var legacyCfg domain.CodeReviewConfig
	if !legacyCfg.IsAlibabaP3CEnabled() {
		t.Fatalf("expected legacy zero-value CodeReviewConfig to default AlibabaP3CEnabled to true")
	}
	cleaned := summarizeLinkedDescription("**前置条件：**\n![图片](https://devops.aliyun.com/file?id=1)\n[需求文档](https://example.com) **首页加载慢**", 120)
	if strings.Contains(cleaned, "**") || strings.Contains(cleaned, "https://") || !strings.Contains(cleaned, "首页加载慢") {
		t.Fatalf("expected clean plain summary without markdown noise, got %q", cleaned)
	}
	if len(updated.History) != 1 || updated.History[0].ChangeBrief != updated.ChangeBrief {
		t.Fatalf("expected latest history round ChangeBrief to be backfilled")
	}
}
