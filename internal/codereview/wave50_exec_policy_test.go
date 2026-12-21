package codereview

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type execPolicyFakeCRSyncCoord struct {
	*fakeCRSyncCoordinator
	policyMu     sync.Mutex
	workOwners   map[string]string
	defaultOwner string
	queriedKeys  []string
}

func newExecPolicyFakeCRSyncCoord(selfHostID, defaultOwner string, workOwners map[string]string) *execPolicyFakeCRSyncCoord {
	cp := make(map[string]string, len(workOwners))
	for k, v := range workOwners {
		cp[k] = v
	}
	return &execPolicyFakeCRSyncCoord{
		fakeCRSyncCoordinator: newFakeCRSyncCoordinator(selfHostID),
		workOwners:            cp,
		defaultOwner:          defaultOwner,
	}
}

func (f *execPolicyFakeCRSyncCoord) SetWorkOwner(workKey, ownerHostID string) {
	f.policyMu.Lock()
	f.workOwners[workKey] = ownerHostID
	f.policyMu.Unlock()
}

func (f *execPolicyFakeCRSyncCoord) ShouldDeferAutoExecution(_ context.Context, workKey string) (string, bool) {
	f.mu.Lock()
	enabled := f.enabled
	selfID := f.selfHostID
	f.mu.Unlock()
	if !enabled {
		return "", false
	}
	f.policyMu.Lock()
	defer f.policyMu.Unlock()
	f.queriedKeys = append(f.queriedKeys, workKey)
	owner, ok := f.workOwners[workKey]
	if !ok {
		owner = f.defaultOwner
	}
	if owner == "" || owner == selfID {
		return owner, false
	}
	return owner, true
}

func (f *execPolicyFakeCRSyncCoord) HasQueriedWorkKey(workKey string) bool {
	f.policyMu.Lock()
	defer f.policyMu.Unlock()
	for _, k := range f.queriedKeys {
		if k == workKey {
			return true
		}
	}
	return false
}

func newWave50MRItem(id, localID, psID string, now time.Time) domain.CodeReviewItem {
	return domain.CodeReviewItem{
		ID:              id,
		RepoID:          "repo-1",
		RepoName:        "svc-a",
		LocalID:         localID,
		Title:           "MR #" + localID,
		SourceBranch:    "feat/" + localID,
		TargetBranch:    "main",
		TriggerSource:   "auto",
		Status:          domain.CRStatusQueued,
		PatchSetBizID:   psID,
		ToPatchSetBizID: psID,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
}

func newWave50CodeupClient() *countingCodeupClient {
	return &countingCodeupClient{
		mockCodeupClient: mockCodeupClient{
			identity: CodeupIdentity{OrgID: "org1", UserID: "u1"},
			mrDetails: map[string]CodeupMR{
				"repo-1#305": {RepoID: "repo-1", RepoName: "svc-a", LocalID: "305", Title: "MR #305", State: "opened", SourceBranch: "feat/305", TargetBranch: "main"},
				"repo-1#306": {RepoID: "repo-1", RepoName: "svc-a", LocalID: "306", Title: "MR #306", State: "opened", SourceBranch: "feat/306", TargetBranch: "main"},
				"repo-1#307": {RepoID: "repo-1", RepoName: "svc-a", LocalID: "307", Title: "MR #307", State: "opened", SourceBranch: "feat/307", TargetBranch: "main"},
			},
			patchSets: map[string][]CodeupPatchSet{
				"repo-1#305": {
					{BizID: "ps305_base", RefType: "MERGE_TARGET", CommitID: "base305", VersionNo: 1},
					{BizID: "ps305", RefType: "MERGE_SOURCE", CommitID: "head305", VersionNo: 1},
				},
				"repo-1#306": {
					{BizID: "ps306_base", RefType: "MERGE_TARGET", CommitID: "base306", VersionNo: 1},
					{BizID: "ps306", RefType: "MERGE_SOURCE", CommitID: "head306", VersionNo: 1},
				},
				"repo-1#307": {
					{BizID: "ps307_base", RefType: "MERGE_TARGET", CommitID: "base307", VersionNo: 1},
					{BizID: "ps307", RefType: "MERGE_SOURCE", CommitID: "head307", VersionNo: 1},
				},
			},
			diffs: map[string][]CodeupDiffFile{
				"repo-1": {
					{OldPath: "a.go", NewPath: "a.go", Diff: "@@ -1,1 +1,2 @@\n package a\n+var x = 1\n"},
				},
			},
		},
	}
}

func TestWave50RoundRobinHostBDefersPollButPicksUpAssignedMR(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg, _ := st.LoadSettings(ctx)
	f := cfg.EffectiveFeatures()
	f.CodeReview = true
	cfg.Features = &f
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	now := time.Now().UTC()
	for _, it := range []domain.CodeReviewItem{
		newWave50MRItem("cr_305", "305", "ps305", now),
		newWave50MRItem("cr_306", "306", "ps306", now),
		newWave50MRItem("cr_307", "307", "ps307", now),
	} {
		if err := st.UpsertCodeReview(ctx, it); err != nil {
			t.Fatalf("upsert %s: %v", it.ID, err)
		}
	}

	// Host B defers worker:code_review_poll and #305/#307 to Host A,
	// while #306 is routed to Host B (simulating round_robin / random policy).
	coordB := newExecPolicyFakeCRSyncCoord("host-B", "host-A", map[string]string{
		"worker:code_review_poll": "host-A",
		"cr:svc-a#305":            "host-A",
		"cr:svc-a#306":            "host-B",
		"cr:svc-a#307":            "host-A",
	})
	cu := newWave50CodeupClient()

	var aiCalls atomic.Int32
	aiDoneCh := make(chan struct{}, 8)
	mgr := NewManager(Options{
		Store:  st,
		Codeup: cu,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
			aiCalls.Add(1)
			defer func() {
				select {
				case aiDoneCh <- struct{}{}:
				default:
				}
			}()
			return `{"verdict":"pass","summary":"LGTM","findings":[]}`, "claude", nil
		},
	})
	defer mgr.Close()
	mgr.SetSyncCoordinator(coordB)

	// 1. Background SyncNow(ctx, false) skips Codeup poll AND skips worker:code_review_poll lease,
	//    YET still calls pickupQueuedReviews and picks up MR #306 assigned to Host B!
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("SyncNow(false): %v", err)
	}
	if got := cu.listOpenCalls.Load(); got != 0 {
		t.Fatalf("expected 0 Codeup ListAssignedOpenMRs calls when poll is deferred, got %d", got)
	}
	if !coordB.HasQueriedWorkKey("worker:code_review_poll") {
		t.Fatalf("expected SyncNow to query workKey worker:code_review_poll")
	}
	if !coordB.HasQueriedWorkKey("cr:svc-a#305") || !coordB.HasQueriedWorkKey("cr:svc-a#306") {
		t.Fatalf("expected per-MR workKeys cr:svc-a#305 and cr:svc-a#306 to be queried")
	}

	select {
	case <-aiDoneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Host B to execute assigned MR #306")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		it, _ := mgr.GetItem(ctx, "cr_306")
		if it != nil && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	got306, _ := mgr.GetItem(ctx, "cr_306")
	if got306 == nil || got306.Status != domain.CRStatusAwaitingConfirm {
		t.Fatalf("expected MR #306 to complete on Host B (awaiting_confirm), got %+v", got306)
	}
	got305, _ := mgr.GetItem(ctx, "cr_305")
	if got305 == nil || got305.Status != domain.CRStatusQueued {
		t.Fatalf("expected MR #305 assigned to Host A to remain CRStatusQueued, got %+v", got305)
	}
	got307, _ := mgr.GetItem(ctx, "cr_307")
	if got307 == nil || got307.Status != domain.CRStatusQueued {
		t.Fatalf("expected MR #307 assigned to Host A to remain CRStatusQueued, got %+v", got307)
	}
	if got := aiCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 AI call (only MR #306), got %d", got)
	}
	coordB.mu.Lock()
	for _, acq := range coordB.acquireCalls {
		if acq.Name == "worker:code_review_poll" {
			coordB.mu.Unlock()
			t.Fatalf("expected Host B NOT to acquire worker:code_review_poll while deferred")
		}
		if acq.Name == "cr:repo-1:305:ps305" || acq.Name == "cr:repo-1:307:ps307" {
			coordB.mu.Unlock()
			t.Fatalf("expected Host B NOT to acquire lease for Host A MR, got %q", acq.Name)
		}
	}
	coordB.mu.Unlock()

	// 2. When MR #307 is reassigned to Host B and OnSyncChanged fires, Host B picks up #307 immediately!
	coordB.SetWorkOwner("cr:svc-a#307", "host-B")
	mgr.OnSyncChanged(ctx)

	select {
	case <-aiDoneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for OnSyncChanged to execute MR #307 on Host B")
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		it, _ := mgr.GetItem(ctx, "cr_307")
		if it != nil && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	got307After, _ := mgr.GetItem(ctx, "cr_307")
	if got307After == nil || got307After.Status != domain.CRStatusAwaitingConfirm {
		t.Fatalf("expected MR #307 to reach awaiting_confirm after OnSyncChanged, got %+v", got307After)
	}
	got305Still, _ := mgr.GetItem(ctx, "cr_305")
	if got305Still == nil || got305Still.Status != domain.CRStatusQueued {
		t.Fatalf("expected MR #305 to remain CRStatusQueued, got %+v", got305Still)
	}
	if got := aiCalls.Load(); got != 2 {
		t.Fatalf("expected 2 total AI calls (#306 and #307), got %d", got)
	}
}

func TestWave50RecoverOnStartupAndExecutePerMRDeferral(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg, _ := st.LoadSettings(ctx)
	f := cfg.EffectiveFeatures()
	f.CodeReview = true
	cfg.Features = &f
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	now := time.Now().UTC()
	if err := st.UpsertCodeReview(ctx, newWave50MRItem("cr_305", "305", "ps305", now)); err != nil {
		t.Fatalf("upsert cr_305: %v", err)
	}
	if err := st.UpsertCodeReview(ctx, newWave50MRItem("cr_306", "306", "ps306", now)); err != nil {
		t.Fatalf("upsert cr_306: %v", err)
	}

	coordB := newExecPolicyFakeCRSyncCoord("host-B", "host-A", map[string]string{
		"cr:svc-a#305": "host-A",
		"cr:svc-a#306": "host-B",
	})
	cu := newWave50CodeupClient()

	var aiCalls atomic.Int32
	aiDoneCh := make(chan struct{}, 4)
	mgr := NewManager(Options{
		Store:  st,
		Codeup: cu,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
			aiCalls.Add(1)
			defer func() {
				select {
				case aiDoneCh <- struct{}{}:
				default:
				}
			}()
			return `{"verdict":"pass","summary":"LGTM","findings":[]}`, "claude", nil
		},
	})
	defer mgr.Close()
	mgr.SetSyncCoordinator(coordB)

	// recoverOnStartup checks per-item workKey so Host B only enqueues #306 and leaves #305 queued.
	mgr.recoverOnStartup(ctx)

	select {
	case <-aiDoneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for recoverOnStartup to run MR #306 on Host B")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		it, _ := mgr.GetItem(ctx, "cr_306")
		if it != nil && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	got306, _ := mgr.GetItem(ctx, "cr_306")
	if got306 == nil || got306.Status != domain.CRStatusAwaitingConfirm {
		t.Fatalf("expected recoverOnStartup to execute #306 on Host B, got %+v", got306)
	}
	got305, _ := mgr.GetItem(ctx, "cr_305")
	if got305 == nil || got305.Status != domain.CRStatusQueued {
		t.Fatalf("expected recoverOnStartup to leave #305 queued for Host A, got %+v", got305)
	}

	// Direct auto execution of #305 on Host B must still defer via executeReviewWithMode workKey check.
	mgr.executeReviewWithMode(ctx, "cr_305", 99, "", false)
	got305After, _ := mgr.GetItem(ctx, "cr_305")
	if got305After == nil || got305After.Status != domain.CRStatusQueued {
		t.Fatalf("expected executeReviewWithMode(isManual=false) to defer #305, got %+v", got305After)
	}
	if got := aiCalls.Load(); got != 1 {
		t.Fatalf("expected only 1 AI call total, got %d", got)
	}
}
