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

func TestWave25SelfRequeuePersistsRoundHistoryBeforeEnqueue(t *testing.T) {
	for _, mode := range []string{domain.CRWritebackSemiAuto, domain.CRWritebackFullAuto} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatalf("store.Open: %v", err)
			}
			defer st.Close()

			_, err = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
				f := cur.EffectiveFeatures()
				f.CodeReview = true
				cur.Features = &f
				cr := domain.DefaultCodeReviewConfig()
				cr.WritebackMode = mode
				cr.ProtectedBranches = []string{}
				cur.CodeReview = &cr
				return nil
			})
			if err != nil {
				t.Fatalf("UpdateSettings: %v", err)
			}

			now := time.Now().UTC()
			mr := CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "301",
				Title: "feat(order): add retry guard", AuthorID: "u_dev", AuthorName: "Dev",
				SourceBranch: "feat/retry", TargetBranch: "test", State: "opened",
				UpdatedAt: now,
			}
			mc := &mockCodeupClient{
				identity:  CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "Reviewer"},
				openMRs:   []CodeupMR{mr},
				mrDetails: map[string]CodeupMR{"r1#301": mr},
				patchSets: map[string][]CodeupPatchSet{
					"r1#301": {
						{BizID: "ps_base", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base301"},
						{BizID: "ps_v1", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha_v1"},
					},
				},
				diffs: map[string][]CodeupDiffFile{
					"r1": {{
						NewPath: "src/RetryGuard.java",
						Diff:    "@@ -1,2 +1,3 @@\n class RetryGuard {\n+  int maxRetries = 3;\n }",
					}},
				},
			}

			item := domain.CodeReviewItem{
				ID:            "cr_wave25_" + mode,
				OrgID:         "org1",
				RepoID:        "r1",
				RepoName:      "bffoona",
				LocalID:       "301",
				Title:         mr.Title,
				DisplayTitle:  "[bffoona #301] " + mr.Title,
				SourceBranch:  mr.SourceBranch,
				TargetBranch:  mr.TargetBranch,
				MRState:       "opened",
				Status:        domain.CRStatusQueued,
				TriggerSource: "auto",
				CreatedAt:     now,
				UpdatedAt:     now,
			}
			if err := st.UpsertCodeReview(ctx, item); err != nil {
				t.Fatalf("UpsertCodeReview seed: %v", err)
			}

			var emitCalls atomic.Int32
			mgr := NewManager(Options{
				Store:  st,
				Codeup: mc,
				EmitFn: func(event string, _ any) {
					if event == "codereview:changed" {
						emitCalls.Add(1)
					}
				},
				RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
					// Simulate author pushing a new commit mid-review so verifyAutoPublishFresh triggers self-requeue.
					mc.mu.Lock()
					mc.patchSets["r1#301"] = []CodeupPatchSet{
						{BizID: "ps_base", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base301"},
						{BizID: "ps_v2", VersionNo: 3, RefType: "MERGE_SOURCE", CommitID: "sha_v2"},
					}
					mc.mu.Unlock()
					return `{"verdict":"pass","summary":"LGTM","findings":[]}`, "MockAI", nil
				},
			})
			defer mgr.Close()

			// Register active worker generation just like runWorker does, so m.enqueue sets pendingRequeue.
			const gen uint64 = 7
			runCtx, runCancel := context.WithCancel(ctx)
			defer runCancel()
			mgr.mu.Lock()
			mgr.active[item.ID] = runCancel
			mgr.activeGen[item.ID] = gen
			mgr.mu.Unlock()

			mgr.executeReview(runCtx, item.ID, gen, "")

			// 1. Persisted record MUST have round history, CRStatusQueued, and incremental trigger source.
			got, err := st.GetCodeReview(ctx, item.ID)
			if err != nil || got == nil {
				t.Fatalf("GetCodeReview: err=%v got=%v", err, got)
			}
			if got.Status != domain.CRStatusQueued {
				t.Fatalf("expected persisted status=%q after self-requeue, got %q", domain.CRStatusQueued, got.Status)
			}
			if got.TriggerSource != "incremental" {
				t.Fatalf("expected TriggerSource=incremental, got %q", got.TriggerSource)
			}
			if got.ReviewRound != 1 || got.ReviewedCommitSHA != "sha_v1" {
				t.Fatalf("expected ReviewRound=1 ReviewedCommitSHA=sha_v1, got round=%d sha=%q", got.ReviewRound, got.ReviewedCommitSHA)
			}
			if len(got.History) != 1 {
				t.Fatalf("expected 1 persisted history round before enqueue, got %d (%+v)", len(got.History), got.History)
			}
			if got.History[0].CommitSHA != "sha_v1" || got.History[0].Verdict != "pass" {
				t.Fatalf("unexpected history[0]: %+v", got.History[0])
			}
			if !strings.Contains(got.WritebackNote, "新提交") {
				t.Fatalf("expected stale writeback note persisted, got %q", got.WritebackNote)
			}

			// 2. enqueue MUST have been called AFTER persisting, setting pendingRequeue[id] = true.
			mgr.mu.Lock()
			pending := mgr.pendingRequeue[item.ID]
			mgr.mu.Unlock()
			if !pending {
				t.Fatalf("expected pendingRequeue[%s]=true after executeReview self-requeue", item.ID)
			}
			if mgr.isCurrentRun(item.ID, gen) {
				t.Fatalf("expected isCurrentRun to become false once self-requeue marks pendingRequeue")
			}

			// 3. Stale commit must NOT be auto-submitted.
			mc.mu.Lock()
			subCnt := len(mc.reviews)
			mc.mu.Unlock()
			if subCnt != 0 {
				t.Fatalf("expected 0 auto-submitted reviews for stale commit, got %d", subCnt)
			}
			if emitCalls.Load() == 0 {
				t.Fatalf("expected codereview:changed event emitted")
			}
		})
	}
}

func TestWave25SelfRequeueEndToEndIncrementalSecondRound(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, err = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		f := cur.EffectiveFeatures()
		f.CodeReview = true
		cur.Features = &f
		cr := domain.DefaultCodeReviewConfig()
		cr.WritebackMode = domain.CRWritebackFullAuto
		cr.ProtectedBranches = []string{}
		cur.CodeReview = &cr
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	mr := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "302",
		Title: "feat(pay): idempotency check", AuthorID: "u_dev", AuthorName: "Dev",
		SourceBranch: "feat/pay-idemp", TargetBranch: "test", State: "opened",
		UpdatedAt: time.Now().UTC(),
	}
	mc := &mockCodeupClient{
		identity:  CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "Reviewer"},
		openMRs:   []CodeupMR{mr},
		mrDetails: map[string]CodeupMR{"r1#302": mr},
		patchSets: map[string][]CodeupPatchSet{
			"r1#302": {
				{BizID: "ps_base", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base302"},
				{BizID: "ps_v1", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha_r1"},
			},
		},
		diffs: map[string][]CodeupDiffFile{
			"r1": {{
				NewPath: "src/PayService.java",
				Diff:    "@@ -1,2 +1,3 @@\n class PayService {\n+  boolean idempotent = true;\n }",
			}},
		},
	}

	var aiRuns atomic.Int32
	mgr := NewManager(Options{
		Store:  st,
		Codeup: mc,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
			if aiRuns.Add(1) == 1 {
				mc.mu.Lock()
				mc.patchSets["r1#302"] = []CodeupPatchSet{
					{BizID: "ps_base", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base302"},
					{BizID: "ps_v2", VersionNo: 3, RefType: "MERGE_SOURCE", CommitID: "sha_r2"},
				}
				mc.mu.Unlock()
			}
			return `{"verdict":"pass","summary":"LGTM","findings":[]}`, "MockAI", nil
		},
	})
	defer mgr.Close()

	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow: %v", err)
	}

	deadline := time.Now().Add(4 * time.Second)
	var got *domain.CodeReviewItem
	for time.Now().Before(deadline) {
		got, _ = st.GetCodeReviewByMR(ctx, "r1", "bffoona", "302")
		if got != nil && got.Status == domain.CRStatusPassed && got.ReviewRound >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got == nil || got.Status != domain.CRStatusPassed {
		t.Fatalf("expected round 2 to finish as passed, got %+v", got)
	}
	if got.ReviewRound != 2 || got.ReviewedCommitSHA != "sha_r2" {
		t.Fatalf("expected round=2 sha=sha_r2, got round=%d sha=%q", got.ReviewRound, got.ReviewedCommitSHA)
	}
	if len(got.History) == 0 || got.History[0].CommitSHA != "sha_r1" {
		t.Fatalf("expected round 1 history (sha_r1) preserved across self-requeue, got %+v", got.History)
	}
	mc.mu.Lock()
	subCnt := len(mc.reviews)
	mc.mu.Unlock()
	if subCnt != 1 {
		t.Fatalf("expected exactly 1 PASS submission (for sha_r2), got %d", subCnt)
	}
}

func TestWave25ExternalPendingRequeueStillSkipsStaleWrite(t *testing.T) {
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
		cr.WritebackMode = domain.CRWritebackLocalOnly
		cur.CodeReview = &cr
		return nil
	})

	now := time.Now().UTC()
	mr := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "303",
		Title: "fix: external preemption", AuthorID: "u_dev", AuthorName: "Dev",
		SourceBranch: "fix/preempt", TargetBranch: "test", State: "opened",
		UpdatedAt: now,
	}
	mc := &mockCodeupClient{
		identity:  CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "Reviewer"},
		mrDetails: map[string]CodeupMR{"r1#303": mr},
		patchSets: map[string][]CodeupPatchSet{
			"r1#303": {
				{BizID: "ps_base", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base303"},
				{BizID: "ps_v1", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "sha_303"},
			},
		},
		diffs: map[string][]CodeupDiffFile{
			"r1": {{NewPath: "src/A.java", Diff: "@@ -1,1 +1,2 @@\n class A {\n+  int x;\n }"}},
		},
	}

	item := domain.CodeReviewItem{
		ID:           "cr_wave25_preempt",
		OrgID:        "org1",
		RepoID:       "r1",
		RepoName:     "bffoona",
		LocalID:      "303",
		Title:        mr.Title,
		DisplayTitle: "[bffoona #303] " + mr.Title,
		MRState:      "opened",
		Status:       domain.CRStatusQueued,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("seed: %v", err)
	}

	var mgr *Manager
	mgr = NewManager(Options{
		Store:  st,
		Codeup: mc,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
			// External caller requests requeue while worker is mid-flight.
			mgr.enqueue(item.ID)
			return `{"verdict":"pass","summary":"stale","findings":[]}`, "MockAI", nil
		},
	})
	defer mgr.Close()

	const gen uint64 = 9
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	mgr.mu.Lock()
	mgr.active[item.ID] = runCancel
	mgr.activeGen[item.ID] = gen
	mgr.mu.Unlock()

	mgr.executeReview(runCtx, item.ID, gen, "")

	got, _ := st.GetCodeReview(ctx, item.ID)
	if got == nil {
		t.Fatalf("expected item in store")
	}
	if got.Status == domain.CRStatusAwaitingConfirm || got.ReviewRound != 0 {
		t.Fatalf("expected externally preempted run to skip final UpsertCodeReview, got status=%q round=%d", got.Status, got.ReviewRound)
	}
}
