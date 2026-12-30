package codereview

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type mockCodeupClient struct {
	mu             sync.Mutex
	identity       CodeupIdentity
	repos          []CodeupRepo
	openMRs        []CodeupMR
	mrDetails      map[string]CodeupMR
	patchSets      map[string][]CodeupPatchSet
	diffs          map[string][]CodeupDiffFile
	comments       []CodeupCommentCreateReq
	reviews        []CodeupReviewSubmitReq
	failInlineLine int
}

func (m *mockCodeupClient) ResolveIdentity(_ context.Context, _ domain.AppSettings) (CodeupIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.identity, nil
}

func (m *mockCodeupClient) ListRepositories(_ context.Context, _ domain.AppSettings, _, _ string) ([]CodeupRepo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]CodeupRepo(nil), m.repos...), nil
}

func (m *mockCodeupClient) ListAssignedOpenMRs(_ context.Context, _ domain.AppSettings, _, _ string, _ []string) ([]CodeupMR, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]CodeupMR(nil), m.openMRs...), nil
}

func (m *mockCodeupClient) GetMRDetail(_ context.Context, _ domain.AppSettings, _, repoID, localID string) (CodeupMR, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if mr, ok := m.mrDetails[repoID+"#"+localID]; ok {
		return mr, nil
	}
	for _, mr := range m.openMRs {
		if mr.LocalID == localID && (mr.RepoID == repoID || mr.RepoName == repoID || mr.RepoPath == repoID) {
			return mr, nil
		}
	}
	return CodeupMR{}, fmt.Errorf("MR %s#%s not found", repoID, localID)
}

func (m *mockCodeupClient) ListPatchSets(_ context.Context, _ domain.AppSettings, _, repoID, localID string) ([]CodeupPatchSet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]CodeupPatchSet(nil), m.patchSets[repoID+"#"+localID]...), nil
}

func (m *mockCodeupClient) ListComments(_ context.Context, _ domain.AppSettings, _, _, _ string) ([]CodeupComment, error) {
	return nil, nil
}

func (m *mockCodeupClient) CompareDiff(_ context.Context, _ domain.AppSettings, _, repoID, fromRef, toRef string) ([]CodeupDiffFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d, ok := m.diffs[repoID+":"+fromRef+".."+toRef]; ok {
		return d, nil
	}
	if d, ok := m.diffs[repoID]; ok {
		return d, nil
	}
	return nil, nil
}

func (m *mockCodeupClient) CreateComment(_ context.Context, _ domain.AppSettings, req CodeupCommentCreateReq) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if req.CommentType == "INLINE_COMMENT" && m.failInlineLine > 0 && req.LineNumber == m.failInlineLine {
		return "", errors.New("inline line rejected by server")
	}
	m.comments = append(m.comments, req)
	return fmt.Sprintf("cmt_%d", len(m.comments)), nil
}

func (m *mockCodeupClient) SubmitReview(_ context.Context, _ domain.AppSettings, req CodeupReviewSubmitReq) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reviews = append(m.reviews, req)
	return nil
}

func TestFeatureFlagsDefaultOffEvenInRoleDev(t *testing.T) {
	for _, role := range []domain.RoleProfile{domain.RoleDev, domain.RoleQA, domain.RolePM, domain.RoleOps} {
		if f := domain.FeaturesForRole(role); f.CodeReview {
			t.Fatalf("expected CodeReview default OFF for role %s", role)
		}
	}
}

func TestDiffAnnotationAndInlineValidation(t *testing.T) {
	files := []CodeupDiffFile{
		{
			OldPath: "src/PostService.java",
			NewPath: "src/PostService.java",
			Diff: `@@ -10,4 +10,6 @@ public class PostService {
     String getTitle(Post p) {
-        return p.title;
+        if (p == null) {
+            return "";
+        }
+        return p.title.trim();
     }`,
		},
	}
	ann := AnnotateUnifiedDiff(files, 16000, 16000)
	if ann.TotalAdded != 4 || ann.TotalDeleted != 1 {
		t.Fatalf("unexpected diff counts: +%d -%d", ann.TotalAdded, ann.TotalDeleted)
	}
	if !strings.Contains(ann.AnnotatedText, "L14: +        return p.title.trim();") {
		t.Fatalf("expected annotated line L14, got:\n%s", ann.AnnotatedText)
	}
	// Exact line match
	p, ln, ok := ValidateInlineTarget("src/PostService.java", 14, ann.ValidNewLines)
	if !ok || p != "src/PostService.java" || ln != 14 {
		t.Fatalf("expected exact line 14 valid, got (%q, %d, %v)", p, ln, ok)
	}
	// Suffix path + +-2 snap
	p2, ln2, ok2 := ValidateInlineTarget("PostService.java", 16, ann.ValidNewLines)
	if !ok2 || p2 != "src/PostService.java" || ln2 != 15 {
		t.Fatalf("expected suffix snap to 15, got (%q, %d, %v)", p2, ln2, ok2)
	}
	// Far out of hunk -> invalid (falls back to global comment)
	_, _, ok3 := ValidateInlineTarget("src/PostService.java", 99, ann.ValidNewLines)
	if ok3 {
		t.Fatalf("expected out-of-hunk line 99 to be invalid")
	}
}

func TestEvaluateRiskGuardrailsAndParsers(t *testing.T) {
	cfg := domain.DefaultCodeReviewConfig()
	mr := CodeupMR{TargetBranch: "release/prod", Title: "WIP: test title"}
	files := []domain.CodeReviewDiffFileStat{
		{Path: "db/migration/V12__add_title.sql", Added: 250, DeletedLn: 200},
	}
	flags, high := EvaluateRiskGuardrails(mr, files, 250, 200, cfg)
	if !high || len(flags) < 3 {
		t.Fatalf("expected protected branch + line threshold + sensitive path flags, got high=%v flags=%v", high, flags)
	}
	if !IsDraftOrWIPTitle("WIP: test") || !IsDraftOrWIPTitle("[Draft] foo") || IsDraftOrWIPTitle("fix: title trim") {
		t.Fatalf("unexpected WIP detection")
	}
	org, repo, lid, ok := ParseManualMRInput("https://codeup.aliyun.com/6123/yingta/bffoona/change/245")
	if !ok || org != "6123" || repo != "yingta/bffoona" || lid != "245" {
		t.Fatalf("URL parse failed: %q %q %q %v", org, repo, lid, ok)
	}
	_, repo2, lid2, ok2 := ParseManualMRInput("bffoona #245")
	if !ok2 || repo2 != "bffoona" || lid2 != "245" {
		t.Fatalf("short parse failed: %q %q %v", repo2, lid2, ok2)
	}
	if ser := ExtractLinkedWorkitemSerial("feat: WTFP-1528 title fix", "", ""); ser != "WTFP-1528" {
		t.Fatalf("expected WTFP-1528, got %q", ser)
	}
}

func TestParseReviewAIJSONResilience(t *testing.T) {
	raw := "以下是评审结论：\n```json\n{\"verdict\":\"issues\",\"summary\":\"title 判空漏了 null。\",\"findings\":[{\"severity\":\"blocker\",\"filePath\":\"src/PostService.java\",\"line\":\"L14\",\"title\":\"p.title 可能空指针\",\"detail\":\"p 非空但 title 可能为 null\",\"suggestion\":\"改用 Objects.toString(p.title, \\\"\\\").trim()\",},]}\n```"
	parsed, ok := ParseReviewAIJSON(raw)
	if !ok {
		t.Fatalf("expected resilient JSON parse success")
	}
	if parsed.Verdict != "issues" || len(parsed.Findings) != 1 || parsed.Findings[0].Line != 14 || parsed.Findings[0].Severity != "blocker" {
		t.Fatalf("unexpected parsed output: %+v", parsed)
	}
}

func TestIndependentConcurrencyLimit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.MaxConcurrency = 6 // Main task pool = 6
		f := cur.EffectiveFeatures()
		f.CodeReview = true
		cur.Features = &f
		cr := domain.DefaultCodeReviewConfig()
		cr.MaxConcurrency = 2 // Independent code review pool MUST cap at 2!
		cr.WritebackMode = domain.CRWritebackLocalOnly
		cr.OnlyAfterEnabled = false
		cur.CodeReview = &cr
		return nil
	})

	mc := &mockCodeupClient{
		identity:  CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "冯彰显"},
		mrDetails: map[string]CodeupMR{},
		patchSets: map[string][]CodeupPatchSet{},
		diffs:     map[string][]CodeupDiffFile{},
	}
	now := time.Now().UTC()
	for i := 1; i <= 5; i++ {
		lid := fmt.Sprintf("%d", 100+i)
		mr := CodeupMR{
			OrgID: "org1", RepoID: "repo1", RepoName: "bffoona", LocalID: lid,
			Title: fmt.Sprintf("改动 #%d", i), AuthorID: "u_other", AuthorName: "张三",
			SourceBranch: "feat/x", TargetBranch: "test", State: "opened", UpdatedAt: now,
		}
		mc.openMRs = append(mc.openMRs, mr)
		mc.mrDetails["repo1#"+lid] = mr
		mc.patchSets["repo1#"+lid] = []CodeupPatchSet{
			{BizID: "ps_tgt_" + lid, VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base1"},
			{BizID: "ps_src_" + lid, VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "head" + lid},
		}
		mc.diffs["repo1"] = []CodeupDiffFile{{
			NewPath: "src/A.java",
			Diff:    "@@ -1,1 +1,2 @@\n class A {\n+  int x = 1;\n }",
		}}
	}

	var curRunning int32
	var maxObserved int32
	var completed int32
	mgr := NewManager(Options{
		Store:  st,
		Codeup: mc,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
			n := atomic.AddInt32(&curRunning, 1)
			for {
				prev := atomic.LoadInt32(&maxObserved)
				if n <= prev || atomic.CompareAndSwapInt32(&maxObserved, prev, n) {
					break
				}
			}
			time.Sleep(60 * time.Millisecond)
			atomic.AddInt32(&curRunning, -1)
			atomic.AddInt32(&completed, 1)
			return `{"verdict":"pass","summary":"改动清晰，已通过。","findings":[]}`, "MockAI", nil
		},
	})
	defer mgr.Close()

	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow failed: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&completed) < 5 {
		time.Sleep(25 * time.Millisecond)
	}
	if atomic.LoadInt32(&completed) != 5 {
		t.Fatalf("expected all 5 reviews completed, got %d", atomic.LoadInt32(&completed))
	}
	if got := atomic.LoadInt32(&maxObserved); got > 2 {
		t.Fatalf("independent concurrency violated: expected <=2, observed %d", got)
	}
}

func TestWritebackModesInlineFallbackAndIncrementalRereview(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	enabledAt := time.Now().UTC().Add(-10 * time.Minute)
	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		f := cur.EffectiveFeatures()
		f.CodeReview = true
		cur.Features = &f
		cr := domain.DefaultCodeReviewConfig()
		cr.MaxConcurrency = 2
		cr.WritebackMode = domain.CRWritebackSemiAuto
		cr.CommentFormat = domain.CRCommentFormatInlineAndSummary
		cr.OnlyAfterEnabled = true
		cr.EnabledAt = enabledAt.Format(time.RFC3339)
		cur.CodeReview = &cr
		return nil
	})

	now := time.Now().UTC()
	mrLow := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "245",
		Title: "title 字段判空", AuthorID: "u_dev", AuthorName: "李四",
		SourceBranch: "fix/title", TargetBranch: "test", State: "opened", UpdatedAt: now,
	}
	mrHigh := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "246",
		Title: "生产发版配置", AuthorID: "u_dev", AuthorName: "李四",
		SourceBranch: "feat/prod", TargetBranch: "release/prod", State: "opened", UpdatedAt: now,
	}
	mrOld := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "10",
		Title: "半年前陈年 MR", AuthorID: "u_dev", AuthorName: "李四",
		SourceBranch: "old", TargetBranch: "test", State: "opened", UpdatedAt: enabledAt.Add(-48 * time.Hour),
	}
	mrManual := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "247",
		Title: "我已手动通过", AuthorID: "u_dev", AuthorName: "李四",
		SourceBranch: "feat/m", TargetBranch: "test", State: "opened", UpdatedAt: now,
		Reviewers: []CodeupReviewer{{ID: "u_me", Name: "冯彰显", ReviewOpinion: "PASS"}},
	}

	mc := &mockCodeupClient{
		identity: CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "冯彰显"},
		openMRs:  []CodeupMR{mrLow, mrHigh, mrOld, mrManual},
		mrDetails: map[string]CodeupMR{
			"r1#245": mrLow, "r1#246": mrHigh, "r1#10": mrOld, "r1#247": mrManual,
		},
		patchSets: map[string][]CodeupPatchSet{
			"r1#245": {
				{BizID: "ps_t_245", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base245"},
				{BizID: "ps_s_245_v1", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha245v1"},
			},
			"r1#246": {
				{BizID: "ps_t_246", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base246"},
				{BizID: "ps_s_246_v1", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha246v1"},
			},
			"r1#247": {
				{BizID: "ps_t_247", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base247"},
				{BizID: "ps_s_247_v1", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha247v1"},
			},
		},
		diffs: map[string][]CodeupDiffFile{
			"r1": {{
				NewPath: "src/TitleUtil.java",
				Diff:    "@@ -5,2 +5,4 @@\n public class TitleUtil {\n+  public static String clean(String s) {\n+    return s == null ? \"\" : s.trim();\n+  }\n }",
			}},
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
			return `{"verdict":"pass","summary":"改动很干净，判空没问题，已通过。","findings":[]}`, "MockAI", nil
		},
	})
	defer mgr.Close()

	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow: %v", err)
	}
	waitUntil := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitUntil) {
		it245, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "245")
		it246, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "246")
		if it245 != nil && it245.Status == domain.CRStatusPassed && it246 != nil && it246.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 1. Old MR (#10) skipped cleanly!
	if itOld, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "10"); itOld != nil {
		t.Fatalf("ancient MR #10 should have been skipped, got %+v", itOld)
	}
	// 2. Manually passed MR (#247) marked manual_taken without invoking AI!
	if itMan, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "247"); itMan == nil || itMan.Status != domain.CRStatusManualTaken {
		t.Fatalf("expected #247 manual_taken, got %+v", itMan)
	}
	// 3. Low-risk #245 auto-PASSed in semi_auto!
	it245, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "245")
	if it245 == nil || it245.Status != domain.CRStatusPassed {
		t.Fatalf("expected low-risk #245 auto-passed, got %+v", it245)
	}
	// 4. High-risk #246 (release/prod) held at awaiting_confirm!
	it246, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "246")
	if it246 == nil || it246.Status != domain.CRStatusAwaitingConfirm || !it246.HighRisk {
		t.Fatalf("expected high-risk #246 awaiting_confirm, got %+v", it246)
	}

	// 5. Repeat SyncNow with same PatchSet -> ZERO duplicate AI calls!
	callsBefore := atomic.LoadInt32(&aiCalls)
	_, _ = mgr.SyncNow(ctx, true)
	time.Sleep(80 * time.Millisecond)
	if atomic.LoadInt32(&aiCalls) != callsBefore {
		t.Fatalf("expected zero duplicate AI calls on unchanged PatchSet")
	}

	// 6. Push new PatchSet on #245 -> triggers incremental re-review with History!
	mc.mu.Lock()
	mc.patchSets["r1#245"] = append(mc.patchSets["r1#245"], CodeupPatchSet{
		BizID: "ps_s_245_v2", VersionNo: 3, RefType: "MERGE_SOURCE", CommitID: "sha245v2",
	})
	mc.mu.Unlock()
	_, _ = mgr.SyncNow(ctx, true)
	waitUntil2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitUntil2) {
		cur, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "245")
		if cur != nil && cur.ReviewRound >= 2 && cur.ReviewedPatchSetID == "ps_s_245_v2" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	it245v2, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "245")
	if it245v2.ReviewRound != 2 || len(it245v2.History) != 1 {
		t.Fatalf("expected round=2 with 1 history entry, got round=%d hist=%d", it245v2.ReviewRound, len(it245v2.History))
	}
	if pStr, _ := lastPrompt.Load().(string); !strings.Contains(pStr, "上一轮评审记录") {
		t.Fatalf("expected incremental re-review prompt to include previous round context")
	}

	// 7. Manual submit with 1 valid inline finding + 1 out-of-hunk finding -> inline + global fallback!
	mc.mu.Lock()
	mc.comments = nil
	mc.mu.Unlock()
	resItem, err := mgr.SubmitToYunxiao(ctx, domain.SubmitCodeReviewRequest{
		ID:            it246.ID,
		Opinion:       "COMMENT_ONLY",
		Summary:       "有两处小问题看下。",
		CommentFormat: domain.CRCommentFormatInlineAndSummary,
		Findings: []domain.CodeReviewFinding{
			{ID: "f1", Severity: "blocker", FilePath: "src/TitleUtil.java", Line: 7, Title: "空字符串处理", Detail: "需确认", Included: true, InlineValid: true},
			{ID: "f2", Severity: "suggestion", FilePath: "src/TitleUtil.java", Line: 99, Title: "补充单测", Detail: "建议补单测", Included: true, InlineValid: false},
		},
	})
	if err != nil {
		t.Fatalf("SubmitToYunxiao failed: %v", err)
	}
	if resItem.Status != domain.CRStatusCommented {
		t.Fatalf("expected commented status, got %s", resItem.Status)
	}
	mc.mu.Lock()
	defer mc.mu.Unlock()
	if len(mc.comments) != 2 {
		t.Fatalf("expected 1 inline + 1 global comment, got %d (%+v)", len(mc.comments), mc.comments)
	}
	if mc.comments[0].CommentType != "INLINE_COMMENT" || mc.comments[0].LineNumber != 7 {
		t.Fatalf("expected first comment inline at L7, got %+v", mc.comments[0])
	}
	if mc.comments[1].CommentType != "GLOBAL_COMMENT" || !strings.Contains(mc.comments[1].Content, "补充单测") {
		t.Fatalf("expected out-of-hunk finding merged into global comment, got %+v", mc.comments[1])
	}
}

func TestNormalizeMRStateToBeMergedAndPatchSetVersion(t *testing.T) {
	cases := map[string]string{
		"TO_BE_MERGED":   "opened",
		"to_be_merged":   "opened",
		"UNDER_REVIEW":   "opened",
		"UNDER_DEV":      "opened",
		"READY_TO_MERGE": "opened",
		"ACCEPTED":       "opened",
		"REOPENED":       "opened",
		"OPENED":         "opened",
		"MERGED":         "merged",
		"merged":         "merged",
		"CLOSED":         "closed",
		"CANCELED":       "closed",
	}
	for in, want := range cases {
		if got := normalizeMRState(in); got != want {
			t.Fatalf("normalizeMRState(%q) = %q, want %q", in, got, want)
		}
	}

	ps := []CodeupPatchSet{
		{BizID: "src1", VersionNo: 1, RefType: "MERGE_SOURCE", CommitID: "aceb3edb"},
		{BizID: "tgt1", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "664eec24"},
	}
	_, toPS := resolveLatestPatchSetPair(ps)
	if got := countSourcePatchSetVersions(ps, toPS); got != 1 {
		t.Fatalf("expected source version count 1, got %d", got)
	}
}

func TestNormalizeCodeupMRURLAndGetReviewFileDiff(t *testing.T) {
	// 1. URL normalization guarantees direct MR detail URL even if Yunxiao only returned repo webUrl
	if got := normalizeCodeupMRURL("https://codeup.aliyun.com/org1/app/bffoona", "org1", "org1/app/bffoona", "246"); got != "https://codeup.aliyun.com/org1/app/bffoona/change/246" {
		t.Fatalf("expected repo webUrl normalized with /change/246, got %q", got)
	}
	if got := normalizeCodeupMRURL("", "org1", "app/bffoona", "246"); got != "https://codeup.aliyun.com/org1/app/bffoona/change/246" {
		t.Fatalf("expected synthesized MR URL, got %q", got)
	}
	if got := normalizeCodeupMRURL("https://codeup.aliyun.com/org1/app/bffoona/change/246", "org1", "app/bffoona", "246"); got != "https://codeup.aliyun.com/org1/app/bffoona/change/246" {
		t.Fatalf("expected existing /change/ URL preserved, got %q", got)
	}

	// 2. GetReviewFileDiff returns untruncated diff for ANY file in a large MR and caches per revision
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var diffCalls int32
	mc := &mockCodeupClient{
		identity: CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "冯彰显"},
		diffs: map[string][]CodeupDiffFile{
			"r1": {
				{NewPath: "a/First.java", Diff: "@@ -1,2 +1,3 @@\n class First {\n+  int a = 1;\n }"},
				{NewPath: "z/EightyEighth.java", NewFile: true, Diff: "@@ -0,0 +1,3 @@\n+class EightyEighth {\n+  void ok() {}\n+}"},
			},
		},
	}
	wrapped := &countingDiffClient{mockCodeupClient: mc, diffCalls: &diffCalls}
	_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID:            "cr_big_1",
		OrgID:         "org1",
		RepoID:        "r1",
		RepoName:      "bffoona",
		LocalID:       "246",
		BaseCommitSHA: "base1",
		HeadCommitSHA: "head1",
	})
	mgr := NewManager(Options{Store: st, Codeup: wrapped})
	defer mgr.Close()

	f1, err := mgr.GetReviewFileDiff(ctx, "cr_big_1", "z/EightyEighth.java")
	if err != nil {
		t.Fatalf("GetReviewFileDiff(1): %v", err)
	}
	if f1.FilePath != "z/EightyEighth.java" || !f1.NewFile || !strings.Contains(f1.Diff, "L2: +  void ok() {}") || len(f1.ValidLines) != 3 {
		t.Fatalf("unexpected file diff result: %+v", f1)
	}
	// Second file request must hit in-memory revision cache (still 1 CompareDiff call)
	f2, err := mgr.GetReviewFileDiff(ctx, "cr_big_1", "a/First.java")
	if err != nil {
		t.Fatalf("GetReviewFileDiff(2): %v", err)
	}
	if !strings.Contains(f2.Diff, "L2: +  int a = 1;") {
		t.Fatalf("unexpected cached file diff: %+v", f2)
	}
	if atomic.LoadInt32(&diffCalls) != 1 {
		t.Fatalf("expected 1 CompareDiff call with cache hit, got %d", diffCalls)
	}
}

type countingDiffClient struct {
	*mockCodeupClient
	diffCalls *int32
}

func (c *countingDiffClient) CompareDiff(ctx context.Context, cfg domain.AppSettings, orgID, repoID, fromRef, toRef string) ([]CodeupDiffFile, error) {
	atomic.AddInt32(c.diffCalls, 1)
	return c.mockCodeupClient.CompareDiff(ctx, cfg, orgID, repoID, fromRef, toRef)
}

func TestMultiRoundFixPushAutoRereviewWithoutUpdateTimeChange(t *testing.T) {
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

	createdAt := time.Now().UTC().Add(-1 * time.Hour)
	mr := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "246",
		Title: "图片去 Base64", AuthorID: "u_dev", AuthorName: "曹胜东",
		SourceBranch: "feat/base64", TargetBranch: "main", State: "opened",
		CreatedAt: createdAt, UpdatedAt: createdAt, // Yunxiao freezes updateTime at createTime on patchset push!
	}
	mc := &mockCodeupClient{
		identity:  CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "冯彰显"},
		openMRs:   []CodeupMR{mr},
		mrDetails: map[string]CodeupMR{"r1#246": mr},
		patchSets: map[string][]CodeupPatchSet{
			"r1#246": {
				{BizID: "ps_t1", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base1"},
				{BizID: "ps_s1", VersionNo: 1, RefType: "MERGE_SOURCE", CommitID: "sha_v1"},
			},
		},
		diffs: map[string][]CodeupDiffFile{
			"r1": {{NewPath: "src/Svc.java", Diff: "@@ -1,2 +1,3 @@\n class Svc {\n+  void f() {}\n }"}},
		},
	}

	var roundCalls int32
	mgr := NewManager(Options{
		Store:  st,
		Codeup: mc,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, opts sources.HelperAIOptions) (string, string, error) {
			n := atomic.AddInt32(&roundCalls, 1)
			if n == 1 {
				return `{"verdict":"issues","summary":"发现 1 处空指针风险。","findings":[{"severity":"blocker","filePath":"src/Svc.java","line":2,"title":"空指针风险","detail":"未判空"}]}`, "MockAI", nil
			}
			return `{"verdict":"pass","summary":"已核对上一轮问题均已修复，可以通过。","findings":[]}`, "MockAI", nil
		},
	})
	defer mgr.Close()

	// Round 1: initial sync & review finds 1 blocker
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("SyncNow round1: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		it, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "246")
		if it != nil && it.ReviewRound == 1 && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	it1, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "246")
	if it1 == nil || it1.ReviewRound != 1 || it1.Status != domain.CRStatusAwaitingConfirm {
		t.Fatalf("expected round 1 awaiting_confirm, got %+v", it1)
	}

	// Reviewer submits NOT_PASS via StarHelm
	if _, err := mgr.SubmitToYunxiao(ctx, domain.SubmitCodeReviewRequest{
		ID: it1.ID, Opinion: "NOT_PASS", Summary: it1.Summary, Findings: it1.Findings,
		CommentFormat: domain.CRCommentFormatInlineAndSummary,
	}); err != nil {
		t.Fatalf("SubmitToYunxiao NOT_PASS: %v", err)
	}

	// Author pushes v2 fix, BUT Yunxiao keeps mr.UpdatedAt == createdAt AND mr.Reviewers still carries NOT_PASS!
	mc.mu.Lock()
	mrWithOldNotPass := mr
	mrWithOldNotPass.Reviewers = []CodeupReviewer{{ID: "u_me", Name: "冯彰显", ReviewOpinion: "NOT_PASS"}}
	mc.openMRs = []CodeupMR{mrWithOldNotPass}
	mc.mrDetails["r1#246"] = mrWithOldNotPass
	mc.patchSets["r1#246"] = append(mc.patchSets["r1#246"], CodeupPatchSet{
		BizID: "ps_s2", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha_v2",
	})
	mc.mu.Unlock()

	// Background auto-poll (manual=false) MUST detect v2, trigger Round 2, and NOT falsely yield to manual_taken!
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("SyncNow round2: %v", err)
	}
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		it, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "246")
		if it != nil && it.ReviewRound == 2 && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	it2, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "246")
	if it2 == nil || it2.ReviewRound != 2 || it2.Status != domain.CRStatusAwaitingConfirm || it2.Verdict != "pass" || len(it2.History) != 1 {
		t.Fatalf("expected round 2 pass awaiting_confirm with 1 history entry, got %+v", it2)
	}

	// Another background poll while Round 2 awaits confirm with lingering Yunxiao NOT_PASS must NOT mark manual_taken!
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("SyncNow after round2: %v", err)
	}
	it2After, _ := st.GetCodeReviewByMR(ctx, "r1", "bffoona", "246")
	if it2After.Status != domain.CRStatusAwaitingConfirm {
		t.Fatalf("lingering own NOT_PASS must not abort round 2 into %s", it2After.Status)
	}

	// Reviewer clicks PASS -> status transitions cleanly to CRStatusPassed!
	passed, err := mgr.SubmitToYunxiao(ctx, domain.SubmitCodeReviewRequest{
		ID: it2After.ID, Opinion: "PASS", Summary: it2After.Summary,
		CommentFormat: domain.CRCommentFormatInlineAndSummary,
	})
	if err != nil || passed.Status != domain.CRStatusPassed {
		t.Fatalf("expected PASS submission to succeed, err=%v item=%+v", err, passed)
	}
}

func TestPartitionedFullDiffReviewCoversAllFilesWithoutTruncation(t *testing.T) {
	// 1. Build a large multi-file diff (>maxBatchChars) including OnboardingStatistics, Mapper XML, protocol, and lockfile.
	bigBody := strings.Repeat("+  int lineVal = computeValue();\n", 45)
	files := []CodeupDiffFile{
		{NewPath: "bffoona-core/OnboardingMergeService.java", Diff: "@@ -1,2 +1,47 @@\n class A {\n" + bigBody + " }"},
		{NewPath: "bffoona-core/OnboardingStatistics.java", Diff: "@@ -1,2 +1,47 @@\n class B {\n" + bigBody + " }"},
		{NewPath: "bffoona-infra/OnboardingMapper.xml", Diff: "@@ -1,2 +1,47 @@\n <mapper>\n" + bigBody + " </mapper>"},
		{NewPath: "bffoona-protocol/OnboardingProtocol.java", Diff: "@@ -1,2 +1,47 @@\n class P {\n" + bigBody + " }"},
		{NewPath: "package-lock.json", Diff: "@@ -1,2 +1,47 @@\n {\n" + bigBody + " }"},
	}

	batches := BuildReviewDiffBatches(files, 2400)
	if len(batches) < 3 {
		t.Fatalf("expected >=3 batches for small maxBatchChars, got %d", len(batches))
	}
	covered := map[string]bool{}
	for _, b := range batches {
		for _, fp := range b.Files {
			covered[fp] = true
		}
		if strings.Contains(b.AnnotatedText, "Diff 过长已截断") {
			t.Fatalf("production batch %d should not be mid-file truncated", b.Index)
		}
	}
	for _, must := range []string{
		"bffoona-core/OnboardingMergeService.java",
		"bffoona-core/OnboardingStatistics.java",
		"bffoona-infra/OnboardingMapper.xml",
		"bffoona-protocol/OnboardingProtocol.java",
	} {
		if !covered[must] {
			t.Fatalf("expected %s covered in full-diff batches, got %+v", must, covered)
		}
	}

	// 2. Verify MergeBatchReviewOutputs deduplicates findings, sorts blockers first, and merges summaries cleanly.
	merged := MergeBatchReviewOutputs([]ParsedReviewOutput{
		{
			Verdict: "issues",
			Summary: "合并逻辑有一处边界问题。",
			Findings: []ParsedReviewFinding{
				{Severity: "suggestion", FilePath: "bffoona-core/OnboardingMergeService.java", Line: 5, Title: "重复项"},
				{Severity: "suggestion", FilePath: "bffoona-core/OnboardingMergeService.java", Line: 10, Title: "建议补校验"},
			},
		},
		{
			Verdict: "issues",
			Summary: "Mapper XML 有空集合 SQL 隐患。",
			Findings: []ParsedReviewFinding{
				{Severity: "suggestion", FilePath: "bffoona-core/OnboardingMergeService.java", Line: 5, Title: "重复项"},
				{Severity: "blocker", FilePath: "bffoona-infra/OnboardingMapper.xml", Line: 8, Title: "foreach 空集合报错"},
			},
		},
		{
			Verdict: "pass",
			Summary: "protocol 协议兼容无问题。",
		},
	})
	if merged.Verdict != "issues" || len(merged.Findings) != 3 {
		t.Fatalf("expected verdict=issues and 3 deduped findings, got %+v", merged)
	}
	if merged.Findings[0].Severity != "blocker" || merged.Findings[0].FilePath != "bffoona-infra/OnboardingMapper.xml" {
		t.Fatalf("expected blocker sorted first, got %+v", merged.Findings[0])
	}
	if !strings.Contains(merged.Summary, "合并逻辑") || !strings.Contains(merged.Summary, "Mapper XML") {
		t.Fatalf("expected merged summary to combine issue summaries, got %q", merged.Summary)
	}
}

func TestWave1ReviewHardening_NoPhantomLineJSONCommasSanitizerAndStop(t *testing.T) {
	// 1. No phantom line N+1 from trailing newline split in AnnotateUnifiedDiff / AnnotateSingleFileDiff.
	diff := "@@ -10,2 +10,3 @@\n keepLine()\n+addedLine()\n lastContext()\n"
	ann := AnnotateUnifiedDiff([]CodeupDiffFile{{NewPath: "svc/order.go", Diff: diff}}, 4096, 4096)
	valid := ann.ValidNewLines["svc/order.go"]
	if !valid[10] || !valid[11] || !valid[12] {
		t.Fatalf("expected lines 10,11,12 valid, got %+v", valid)
	}
	if valid[13] {
		t.Fatalf("phantom line 13 must not be marked valid, got %+v", valid)
	}
	_, singleValid, _, _ := AnnotateSingleFileDiff(CodeupDiffFile{NewPath: "svc/order.go", Diff: diff})
	for _, ln := range singleValid {
		if ln == 13 {
			t.Fatalf("AnnotateSingleFileDiff invented phantom line 13: %+v", singleValid)
		}
	}

	// 2. String-aware trailing comma strip preserves commas inside suggestion code snippets & parses range lines "L142-L150".
	rawJSON := `{"verdict":"pass","summary":"总体看有 1 处小问题，请外包同事顺手改下。","findings":[{"severity":"suggestion","filePath":"svc/order.go","line":"L142-L150","title":"切片参数校验","detail":"可能越界","suggestion":"改为 fn(a, b, ] ) 校验",},],}`
	parsed, ok := ParseReviewAIJSON(rawJSON)
	if !ok {
		t.Fatalf("expected ParseReviewAIJSON to succeed on trailing commas + code snippet")
	}
	if parsed.Verdict != "issues" {
		t.Fatalf("expected findings present to force verdict=issues, got %q", parsed.Verdict)
	}
	if len(parsed.Findings) != 1 || parsed.Findings[0].Line != 142 {
		t.Fatalf("expected line range L142-L150 -> 142, got %+v", parsed.Findings)
	}
	if !strings.Contains(parsed.Findings[0].Suggestion, "fn(a, b, ] )") {
		t.Fatalf("string-aware comma strip corrupted code snippet: %q", parsed.Findings[0].Suggestion)
	}

	// 2b. Boolean inspectedLocalRepo, literal newlines, invalid regex escapes (\s/\d), and truncated trailing changeBrief all parse cleanly!
	boolAndEscJSON := "{\"verdict\":\"pass\",\"summary\":\"测试覆盖充分，无实质问题，已通过。\",\"changeBrief\":\"### 改动目的\n兼容旧版正则 \\s+ 与 \\d+ 场景\",\"inspectedLocalRepo\":false,\"findings\":[]}"
	p2, reason2 := ParseReviewAIJSONWithReason(boolAndEscJSON)
	if reason2 != "" || p2.Verdict != "pass" || p2.InspectedLocalRepo != "" || !strings.Contains(p2.ChangeBrief, `\s+`) {
		t.Fatalf("expected bool inspectedLocalRepo + literal newline + regex escape to parse, got %+v reason=%q", p2, reason2)
	}
	truncPassJSON := `{"verdict":"pass","summary":"测试覆盖充分，边界校验到位，已通过。","findings":[],"changeBrief":"### 改动目的\n补齐三态布尔与告警隔离单测，覆盖`
	p3, reason3 := ParseReviewAIJSONWithReason(truncPassJSON)
	if reason3 != "" || p3.Verdict != "pass" || !strings.Contains(p3.Summary, "测试覆盖充分") {
		t.Fatalf("expected truncated pass JSON after complete verdict+summary+findings to recover, got %+v reason=%q", p3, reason3)
	}
	// Truncated JSON with a partially-written finding must NOT falsely recover as pass!
	truncFindingJSON := `{"verdict":"pass","summary":"ok","findings":[{"severity":"blocker","title":"空指针`
	if p4, r4 := ParseReviewAIJSONWithReason(truncFindingJSON); r4 == "" && p4.Verdict == "pass" {
		t.Fatalf("truncated finding must never recover as pass: %+v", p4)
	}

	// 3. Comment sanitizer strips forbidden "外包" label.
	san := SanitizeReviewComment("请外包研发补充空指针判断")
	if strings.Contains(san, "外包") || !strings.Contains(san, "协作研发") {
		t.Fatalf("expected SanitizeReviewComment to replace 外包, got %q", san)
	}

	// 4. StopReview cancels an in-flight review cleanly without permanently dismissing it.
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	blockCh := make(chan struct{})
	startedCh := make(chan struct{}, 1)
	fakeCU := &mockCodeupClient{
		identity: CodeupIdentity{OrgID: "org1", UserID: "u1"},
		repos:    []CodeupRepo{{ID: "r1", Name: "bffoona", PathWithNS: "org1/bffoona"}},
		mrDetails: map[string]CodeupMR{
			"r1#99": {RepoID: "r1", RepoName: "bffoona", LocalID: "99", Title: "长耗时评审", State: "opened", SourceBranch: "feat/x", TargetBranch: "main"},
		},
		patchSets: map[string][]CodeupPatchSet{
			"r1#99": {{BizID: "ps_t", RefType: "MERGE_TARGET", CommitID: "sha0"}, {BizID: "ps_s", RefType: "MERGE_SOURCE", CommitID: "sha1", VersionNo: 1}},
		},
		diffs: map[string][]CodeupDiffFile{
			"sha0..sha1": {{NewPath: "svc/order.go", Diff: diff}},
		},
	}
	mgr := NewManager(Options{
		Store:  st,
		Codeup: fakeCU,
		RunAIFn: func(runCtx context.Context, cfg domain.AppSettings, stations []domain.StationProbe, opts sources.HelperAIOptions) (string, string, error) {
			if !opts.NoTimeout {
				t.Errorf("expected NoTimeout=true on CodeReview AI invocation")
			}
			select {
			case startedCh <- struct{}{}:
			default:
			}
			select {
			case <-runCtx.Done():
				return "", "", runCtx.Err()
			case <-blockCh:
				return `{"verdict":"pass","summary":"ok","findings":[]}`, "mock", nil
			}
		},
	})
	defer func() { close(blockCh); mgr.Close() }()

	item, err := mgr.TriggerManualReview(ctx, "bffoona #99", "r1", "99")
	if err != nil {
		t.Fatalf("TriggerManualReview: %v", err)
	}
	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for review worker to start")
	}
	stopped, err := mgr.StopReview(ctx, item.ID)
	if err != nil {
		t.Fatalf("StopReview: %v", err)
	}
	if stopped.Status != domain.CRStatusFailed || !strings.Contains(stopped.ErrorMsg, "手动停止") {
		t.Fatalf("expected StopReview to mark retryable failed/stopped state, got %+v", stopped)
	}
}

func TestWIPMRReviewedButBlockedFromAutoPass(t *testing.T) {
	def := domain.DefaultCodeReviewConfig()
	if def.SkipDraftOrWIP {
		t.Fatalf("expected DefaultCodeReviewConfig().SkipDraftOrWIP to default to false")
	}
	if def.PollIntervalSec != 60 {
		t.Fatalf("expected DefaultCodeReviewConfig().PollIntervalSec to default to 60, got %d", def.PollIntervalSec)
	}

	for _, mode := range []string{domain.CRWritebackSemiAuto, domain.CRWritebackFullAuto} {
		t.Run(mode, func(t *testing.T) {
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
				cr.WritebackMode = mode
				cr.ProtectedBranches = []string{} // isolate WIP guardrail
				cur.CodeReview = &cr
				return nil
			})

			mrWIP := CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "275",
				Title: "[WIP]perf(workbench): OONA 1.4.0 美甲工作台接口优化（WTFP-1806）",
				AuthorID: "u_dev", AuthorName: "郭奕晗",
				SourceBranch: "perf/wtfp-1806", TargetBranch: "test", State: "opened",
				UpdatedAt: time.Now().UTC(),
			}
			mc := &mockCodeupClient{
				identity: CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "冯彰显"},
				openMRs:  []CodeupMR{mrWIP},
				mrDetails: map[string]CodeupMR{
					"r1#275": mrWIP,
				},
				patchSets: map[string][]CodeupPatchSet{
					"r1#275": {
						{BizID: "ps_t", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base275"},
						{BizID: "ps_s", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha275"},
					},
				},
				diffs: map[string][]CodeupDiffFile{
					"r1": {{
						NewPath: "src/Workbench.java",
						Diff:    "@@ -1,2 +1,3 @@\n class Workbench {\n+  int ok = 1;\n }",
					}},
				},
			}
			var notified int32
			mgr := NewManager(Options{
				Store:  st,
				Codeup: mc,
				NotifyFn: func(title, body string) {
					atomic.AddInt32(&notified, 1)
				},
				RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
					return `{"verdict":"pass","summary":"逻辑清晰，未发现问题。","findings":[]}`, "MockAI", nil
				},
			})
			defer mgr.Close()

			if _, err := mgr.SyncNow(ctx, true); err != nil {
				t.Fatalf("SyncNow: %v", err)
			}
			deadline := time.Now().Add(3 * time.Second)
			var got *domain.CodeReviewItem
			for time.Now().Before(deadline) {
				got, _ = st.GetCodeReviewByMR(ctx, "r1", "bffoona", "275")
				if got != nil && got.Status != domain.CRStatusQueued && got.Status != domain.CRStatusReviewing {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			if got == nil {
				t.Fatalf("expected WIP MR #275 to be picked up under default SkipDraftOrWIP=false")
			}
			if got.Status != domain.CRStatusAwaitingConfirm {
				t.Fatalf("expected WIP MR #275 in %s mode to hold at awaiting_confirm (never auto-PASS), got status=%s note=%q", mode, got.Status, got.WritebackNote)
			}
			if !got.HighRisk || !strings.Contains(strings.Join(got.RiskFlags, ","), "WIP") {
				t.Fatalf("expected WIP guardrail risk flag, got highRisk=%v flags=%v", got.HighRisk, got.RiskFlags)
			}
			mc.mu.Lock()
			subCount := len(mc.reviews)
			mc.mu.Unlock()
			if subCount != 0 {
				t.Fatalf("expected zero auto-submitted reviews for WIP MR in %s mode, got %d", mode, subCount)
			}
			if atomic.LoadInt32(&notified) == 0 {
				t.Fatalf("expected user notification when WIP MR is held for manual confirmation in %s mode", mode)
			}
		})
	}
}
