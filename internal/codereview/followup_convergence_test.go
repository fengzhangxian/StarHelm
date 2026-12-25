package codereview

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestFollowUpConvergence_IncrementalScopingAndUntouchedSuggestionFilter(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		f := cur.EffectiveFeatures()
		f.CodeReview = true
		cur.Features = &f
		cr := domain.DefaultCodeReviewConfig()
		cr.MaxConcurrency = 2
		cr.WritebackMode = domain.CRWritebackSemiAuto
		cr.OnlyAfterEnabled = false
		cur.CodeReview = &cr
		return nil
	})

	now := time.Now().UTC()
	mr := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "423",
		Title: "perf(community): 轻量资料缓存", AuthorID: "u_dev", AuthorName: "曹胜东",
		SourceBranch: "temp/daily-wtfp-2158", TargetBranch: "release/daily", State: "opened", UpdatedAt: now,
	}

	lightCacheFullDiff := "@@ -250,4 +250,12 @@ class CommunityProfileLightCache {\n" +
		"   void read() {\n" +
		"+    LOGGER.warn(\"read fail {}\", ex.getClass().getSimpleName());\n" +
		"   }\n" +
		"@@ -280,4 +288,8 @@ class CommunityProfileLightCache {\n" +
		"   void put() {\n" +
		"+    if (isCircuitOpen()) return;\n" +
		"   }\n"
	deletionUntouchedDiff := "@@ -130,3 +130,6 @@ class DefaultAccountDeletionService {\n" +
		"   void del() {\n" +
		"+    LOGGER.warn(\"del fail {}\", failure.getClass().getSimpleName());\n" +
		"   }\n"
	offloaderUntouchedDiff := "@@ -325,3 +325,6 @@ class Base64AvatarStorageOffloader {\n" +
		"   void clean() {\n" +
		"+    LOGGER.warn(\"clean fail {}\", error.getClass().getSimpleName());\n" +
		"   }\n"
	controllerFullDiff := "@@ -136,3 +136,6 @@ class AppProfileController {\n" +
		"   void avatar() {\n" +
		"+    LOGGER.warn(\"avatar fail {}\", error.getClass().getSimpleName());\n" +
		"   }\n"

	// Round 2 only fixes LightCache line ~289 and Controller line 137; DeletionService & Offloader are untouched!
	lightCacheIncFix := "@@ -288,3 +288,4 @@ class CommunityProfileLightCache {\n" +
		"   void put() {\n" +
		"-    if (isCircuitOpen()) return;\n" +
		"+    putL2Batch();\n" +
		"   }\n"
	controllerIncFix := "@@ -136,3 +136,4 @@ class AppProfileController {\n" +
		"   void avatar() {\n" +
		"-    LOGGER.warn(\"avatar fail {}\", error.getClass().getSimpleName());\n" +
		"+    LOGGER.warn(\"avatar fail\", error);\n" +
		"   }\n"

	mc := &mockCodeupClient{
		identity:  CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "冯彰显"},
		openMRs:   []CodeupMR{mr},
		mrDetails: map[string]CodeupMR{"r1#423": mr},
		patchSets: map[string][]CodeupPatchSet{
			"r1#423": {
				{BizID: "ps_t", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base_sha"},
				{BizID: "ps_s1", VersionNo: 1, RefType: "MERGE_SOURCE", CommitID: "sha_r1"},
			},
		},
		diffs: map[string][]CodeupDiffFile{
			"r1:base_sha..sha_r1": {
				{NewPath: "core/CommunityProfileLightCache.java", Diff: lightCacheFullDiff},
				{NewPath: "core/DefaultAccountDeletionService.java", Diff: deletionUntouchedDiff},
				{NewPath: "core/Base64AvatarStorageOffloader.java", Diff: offloaderUntouchedDiff},
				{NewPath: "api/AppProfileController.java", Diff: controllerFullDiff},
			},
			"r1:base_sha..sha_r2": {
				{NewPath: "core/CommunityProfileLightCache.java", Diff: lightCacheFullDiff},
				{NewPath: "core/DefaultAccountDeletionService.java", Diff: deletionUntouchedDiff},
				{NewPath: "core/Base64AvatarStorageOffloader.java", Diff: offloaderUntouchedDiff},
				{NewPath: "api/AppProfileController.java", Diff: controllerFullDiff},
			},
			"r1:sha_r1..sha_r2": {
				{NewPath: "core/CommunityProfileLightCache.java", Diff: lightCacheIncFix},
				{NewPath: "api/AppProfileController.java", Diff: controllerIncFix},
			},
		},
	}

	var roundCalls int32
	var round2Prompt atomic.Value
	mgr := NewManager(Options{
		Store:  st,
		Codeup: mc,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, opts sources.HelperAIOptions) (string, string, error) {
			n := atomic.AddInt32(&roundCalls, 1)
			if n == 1 {
				return `{
					"verdict": "issues",
					"summary": "发现 1 处熔断探测名额问题和 1 处日志建议。",
					"changeBrief": "### 改动目的\n优化轻量资料缓存与头像卸载。\n\n### 核心改动点\n- 覆盖 4 个核心类",
					"findings": [
						{"severity":"blocker","filePath":"core/CommunityProfileLightCache.java","line":289,"title":"半开熔断探测名额被二次消费","detail":"put 与 putL2Batch 重复调 isCircuitOpen"},
						{"severity":"suggestion","filePath":"api/AppProfileController.java","line":137,"title":"S3 头像回读异常日志未保留堆栈","detail":"未传入异常对象"}
					]
				}`, "MockAI", nil
			}
			round2Prompt.Store(opts.UserPrompt)
			// Simulate LLM stubbornly inventing a brand-new suggestion on UNTOUCHED line 251 of LightCache!
			return `{
				"verdict": "issues",
				"summary": "上一轮问题已修好，但 LightCache:251 还有一处日志未保留堆栈。",
				"changeBrief": "### 本轮新增改动\n- 修复了半开熔断探测名额重复消费与头像回读异常日志。",
				"findings": [
					{"severity":"suggestion","filePath":"core/CommunityProfileLightCache.java","line":251,"title":"Redis 异常告警日志未保留堆栈","detail":"仅打印了 getSimpleName"}
				]
			}`, "MockAI", nil
		},
	})
	defer mgr.Close()

	// Round 1
	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow R1: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		it, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "423")
		if it != nil && it.ReviewRound == 1 && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	it1, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "423")
	if it1 == nil || it1.ReviewRound != 1 || len(it1.Findings) != 2 {
		t.Fatalf("expected R1 with 2 findings, got %+v", it1)
	}
	if _, err := mgr.SubmitToYunxiao(ctx, domain.SubmitCodeReviewRequest{
		ID: it1.ID, Opinion: "COMMENT_ONLY", Summary: it1.Summary, Findings: it1.Findings,
	}); err != nil {
		t.Fatalf("SubmitToYunxiao R1: %v", err)
	}

	// Round 2: author pushes fix commit sha_r2
	mc.mu.Lock()
	mc.patchSets["r1#423"] = append(mc.patchSets["r1#423"], CodeupPatchSet{
		BizID: "ps_s2", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha_r2",
	})
	mc.mu.Unlock()

	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow R2: %v", err)
	}
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		it, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "423")
		if it != nil && it.ReviewRound == 2 && it.Status == domain.CRStatusPassed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	it2, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "423")
	if it2 == nil || it2.ReviewRound != 2 {
		t.Fatalf("expected R2 completed, got %+v", it2)
	}
	// 1. Untouched files must NOT have been sent in Round 2 diff!
	p2, _ := round2Prompt.Load().(string)
	if strings.Contains(p2, "=== FILE: core/DefaultAccountDeletionService.java") || strings.Contains(p2, "=== FILE: core/Base64AvatarStorageOffloader.java") {
		t.Fatalf("untouched files should be skipped in incremental R2 prompt:\n%s", p2)
	}
	if !strings.Contains(p2, "已跳过 2 个上一轮已审且本轮未改动的文件") || !strings.Contains(p2, "复审收敛原则") {
		t.Fatalf("expected incremental scope notice and convergence rules in R2 prompt")
	}
	// 2. Stray new suggestion on untouched line 251 must be filtered, converging to PASS!
	if it2.Verdict != "pass" || len(it2.Findings) != 0 || it2.Status != domain.CRStatusPassed {
		t.Fatalf("expected R2 to filter untouched suggestion and auto-PASS, got verdict=%q status=%q findings=%+v", it2.Verdict, it2.Status, it2.Findings)
	}
	// 3. Round 1 full ChangeBrief must be preserved with Round 2 delta appended!
	if !strings.Contains(it2.ChangeBrief, "优化轻量资料缓存与头像卸载") || !strings.Contains(it2.ChangeBrief, "### 本轮新增改动") || !strings.Contains(it2.ChangeBrief, "修复了半开熔断") {
		t.Fatalf("expected R1 ChangeBrief preserved with R2 delta, got:\n%s", it2.ChangeBrief)
	}
}

func TestFilterFollowUpFindings_KeepsRegressionsUnfixedAndBlockers(t *testing.T) {
	incFiles := []CodeupDiffFile{
		{
			NewPath: "src/recsysMonitor.css",
			Diff: "@@ -290,3 +290,5 @@\n .card {\n+@media (max-width: 1360px) {\n+  .rm-attr5-grid { grid-template-columns: repeat(3, 1fr); }\n+}\n",
		},
	}
	incLines := ExtractChangedNewLines(incFiles)
	activePrev := []domain.CodeReviewFinding{
		{
			Severity: "suggestion",
			FilePath: "src/DefaultAdminInspoStickerService.java",
			Line:     588,
			Title:    "导出场景下 enrichListItems 存在最多 5000 个 ID 的超大 IN 查询",
			Included: true,
		},
	}
	dismissed := []domain.CodeReviewFinding{
		{
			Severity: "suggestion",
			FilePath: "src/AiGapReportDrawer.tsx",
			Line:     116,
			Title:    "导出 JSON 时可能复用旧 summaryReport",
			Included: true, // accepted via PASS in prior round
		},
	}

	raw := ParsedReviewOutput{
		Verdict: "issues",
		Summary: "发现若干问题",
		Findings: []ParsedReviewFinding{
			// 1. Suggestion on newly edited line 291 -> MUST KEEP (regression introduced by fix)
			{Severity: "suggestion", FilePath: "src/recsysMonitor.css", Line: 291, Title: "@media 写在基础规则前不生效"},
			// 2. Unfixed previous suggestion shifted by +25 lines with slightly rephrased title -> MUST KEEP
			{Severity: "suggestion", FilePath: "src/DefaultAdminInspoStickerService.java", Line: 613, Title: "导出场景下 enrichListItems 仍存在最多 5000 个 ID 的超大 IN 查询"},
			// 3. Blocker on untouched old line -> MUST KEEP (never suppress blockers)
			{Severity: "blocker", FilePath: "src/DefaultAnalyticsV2Service.java", Line: 4221, Title: "游客埋点排除混入封禁账号"},
			// 4. Previously PASS-accepted suggestion on untouched line -> MUST DROP
			{Severity: "suggestion", FilePath: "src/AiGapReportDrawer.tsx", Line: 116, Title: "导出 JSON 时可能复用旧 summaryReport"},
			// 5. Brand-new suggestion on untouched old line -> MUST DROP
			{Severity: "suggestion", FilePath: "src/CommunityProfileLightCache.java", Line: 253, Title: "Redis 异常日志未保留堆栈"},
		},
	}

	got, dropped := FilterFollowUpFindings(raw, incLines, true, activePrev, dismissed)
	if dropped != 2 {
		t.Fatalf("expected 2 dropped findings, got %d (kept=%+v)", dropped, got.Findings)
	}
	if len(got.Findings) != 3 || got.Verdict != "issues" {
		t.Fatalf("expected 3 kept findings with verdict=issues, got %+v", got)
	}
	keptFiles := map[string]bool{}
	for _, f := range got.Findings {
		keptFiles[f.FilePath] = true
	}
	for _, must := range []string{"src/recsysMonitor.css", "src/DefaultAdminInspoStickerService.java", "src/DefaultAnalyticsV2Service.java"} {
		if !keptFiles[must] {
			t.Fatalf("expected %s to be kept, got %+v", must, got.Findings)
		}
	}
}

func TestCollectFollowUpFindingSets_PassAcceptedAndUnchecked(t *testing.T) {
	hist := []domain.CodeReviewRoundRecord{
		{
			Round:       1,
			SubmittedAs: "COMMENT_ONLY",
			Findings: []domain.CodeReviewFinding{
				{Severity: "suggestion", FilePath: "a.go", Line: 10, Title: "用户勾选忽略项", Included: false},
				{Severity: "blocker", FilePath: "b.go", Line: 20, Title: "空指针缺陷", Included: true},
			},
		},
		{
			Round:       2,
			SubmittedAs: "PASS",
			Findings: []domain.CodeReviewFinding{
				{Severity: "suggestion", FilePath: "c.tsx", Line: 116, Title: "导出可能复用旧状态", Included: true},
			},
		},
	}
	active, dismissed := CollectFollowUpFindingSets(hist)
	if len(active) != 0 {
		t.Fatalf("expected 0 active findings after PASS round with only suggestion, got %+v", active)
	}
	if len(dismissed) != 2 {
		t.Fatalf("expected 2 dismissed findings (unchecked R1 + PASS-accepted R2 suggestion), got %+v", dismissed)
	}
}

func TestFilterIncrementalDiffToMRAndMergeFollowUpChangeBrief(t *testing.T) {
	fullMR := []CodeupDiffFile{
		{NewPath: "core/A.java"},
		{NewPath: "core/B.java"},
	}
	rawInc := []CodeupDiffFile{
		{NewPath: "core/A.java", Diff: "@@ -1,1 +1,2 @@\n x\n+y\n"},
		{NewPath: "unrelated/FromDailyMerge.java", Diff: "@@ -1,1 +1,2 @@\n a\n+b\n"},
	}
	mrInc := FilterIncrementalDiffToMR(fullMR, rawInc, nil)
	if len(mrInc) != 1 || mrInc[0].NewPath != "core/A.java" {
		t.Fatalf("expected unrelated target-branch merge file filtered out, got %+v", mrInc)
	}

	scoped, skipped, ok := SelectIncrementalReviewFiles(fullMR, mrInc, nil)
	if !ok || len(scoped) != 1 || scoped[0].NewPath != "core/A.java" || skipped != 1 {
		t.Fatalf("unexpected incremental selection: scoped=%+v skipped=%d ok=%v", scoped, skipped, ok)
	}

	r1Brief := "### 改动目的\n实现缓存优化。\n\n### 核心改动点\n- `A.java`\n\n### 本轮新增改动\n- 旧增量说明"
	r3Delta := "### 本轮新增改动\n- 修复 A.java 边界校验"
	merged := MergeFollowUpChangeBrief(r1Brief, r3Delta)
	if strings.Contains(merged, "旧增量说明") {
		t.Fatalf("expected stale delta section stripped, got:\n%s", merged)
	}
	if strings.Count(merged, "### 本轮新增改动") != 1 || !strings.Contains(merged, "实现缓存优化") || !strings.Contains(merged, "修复 A.java 边界校验") {
		t.Fatalf("unexpected merged brief:\n%s", merged)
	}
}

func TestFollowUpConvergence_ManualRerunReviewsFullScopeAndPureMergeFastPaths(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		f := cur.EffectiveFeatures()
		f.CodeReview = true
		cur.Features = &f
		cr := domain.DefaultCodeReviewConfig()
		cr.MaxConcurrency = 2
		cr.WritebackMode = domain.CRWritebackLocalOnly
		cr.OnlyAfterEnabled = false
		cur.CodeReview = &cr
		return nil
	})

	now := time.Now().UTC()
	mr := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "501",
		Title: "feat: cache", AuthorID: "u_dev", AuthorName: "张三",
		SourceBranch: "feat/cache", TargetBranch: "release/daily", State: "opened", UpdatedAt: now,
	}
	fileA := CodeupDiffFile{NewPath: "core/A.java", Diff: "@@ -1,2 +1,3 @@\n class A {\n+  int a = 1;\n }"}
	fileB := CodeupDiffFile{NewPath: "core/B.java", Diff: "@@ -1,2 +1,3 @@\n class B {\n+  int b = 2;\n }"}
	unrelatedTargetMerge := CodeupDiffFile{NewPath: "other/DailyOnly.java", Diff: "@@ -1,2 +1,3 @@\n class D {\n+  int d = 3;\n }"}

	mc := &mockCodeupClient{
		identity:  CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "冯彰显"},
		openMRs:   []CodeupMR{mr},
		mrDetails: map[string]CodeupMR{"r1#501": mr},
		patchSets: map[string][]CodeupPatchSet{
			"r1#501": {
				{BizID: "ps_t", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base"},
				{BizID: "ps_s1", VersionNo: 1, RefType: "MERGE_SOURCE", CommitID: "sha1"},
			},
		},
		diffs: map[string][]CodeupDiffFile{
			"r1:base..sha1": {fileA, fileB},
			"r1:base..sha2": {fileA, fileB},
			"r1:sha1..sha2": {unrelatedTargetMerge},
		},
	}

	var aiCalls int32
	var lastPrompt atomic.Value
	mgr := NewManager(Options{
		Store:  st,
		Codeup: mc,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, opts sources.HelperAIOptions) (string, string, error) {
			atomic.AddInt32(&aiCalls, 1)
			lastPrompt.Store(opts.UserPrompt)
			return `{"verdict":"pass","summary":"逻辑清晰，已通过。","changeBrief":"### 改动目的\n完整两文件缓存改动。","findings":[]}`, "MockAI", nil
		},
	})
	defer mgr.Close()

	// Round 1 (full review, 0 findings)
	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow R1: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		it, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "501")
		if it != nil && it.ReviewRound == 1 && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if atomic.LoadInt32(&aiCalls) != 1 {
		t.Fatalf("expected 1 AI call for R1, got %d", atomic.LoadInt32(&aiCalls))
	}

	// Round 2: author merges release/daily with zero MR file edits -> fast-path pass without extra AI call!
	mc.mu.Lock()
	mc.patchSets["r1#501"] = append(mc.patchSets["r1#501"], CodeupPatchSet{
		BizID: "ps_s2", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha2",
	})
	mc.mu.Unlock()
	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow R2: %v", err)
	}
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		it, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "501")
		if it != nil && it.ReviewRound == 2 && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	it2, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "501")
	if it2 == nil || it2.ReviewRound != 2 || it2.Verdict != "pass" {
		t.Fatalf("expected R2 fast-path pass, got %+v", it2)
	}
	if atomic.LoadInt32(&aiCalls) != 1 {
		t.Fatalf("expected pure target-branch merge with 0 MR changes to fast-path without invoking AI, got calls=%d", atomic.LoadInt32(&aiCalls))
	}
	if !strings.Contains(it2.ChangeBrief, "完整两文件缓存改动") {
		t.Fatalf("expected R2 fast-path to preserve R1 ChangeBrief, got %q", it2.ChangeBrief)
	}

	// Round 3: explicit manual RerunReview MUST review full MR scope (both A.java and B.java)!
	if _, err := mgr.RerunReview(ctx, it2.ID, "重点检查并发安全"); err != nil {
		t.Fatalf("RerunReview: %v", err)
	}
	deadline3 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline3) {
		it, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "501")
		if it != nil && it.ReviewRound == 3 && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if atomic.LoadInt32(&aiCalls) != 2 {
		t.Fatalf("expected manual RerunReview to invoke AI, got calls=%d", atomic.LoadInt32(&aiCalls))
	}
	p3, _ := lastPrompt.Load().(string)
	if !strings.Contains(p3, "=== FILE: core/A.java") || !strings.Contains(p3, "=== FILE: core/B.java") {
		t.Fatalf("expected manual RerunReview to include full MR files A.java & B.java:\n%s", p3)
	}
}
