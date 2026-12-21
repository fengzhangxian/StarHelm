package codereview

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type preferredHostFakeCRSyncCoord struct {
	*fakeCRSyncCoordinator
	preferredHostID string
	preferredOnline bool
}

func newPreferredHostFakeCRSyncCoord(selfHostID, preferredHostID string, preferredOnline bool) *preferredHostFakeCRSyncCoord {
	return &preferredHostFakeCRSyncCoord{
		fakeCRSyncCoordinator: newFakeCRSyncCoordinator(selfHostID),
		preferredHostID:       preferredHostID,
		preferredOnline:       preferredOnline,
	}
}

func (f *preferredHostFakeCRSyncCoord) SetPreferredOnline(online bool) {
	f.mu.Lock()
	f.preferredOnline = online
	f.mu.Unlock()
}

func (f *preferredHostFakeCRSyncCoord) ShouldDeferToPreferredHost(_ context.Context) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.enabled || f.preferredHostID == "" || !f.preferredOnline {
		return "", false
	}
	if f.preferredHostID == f.selfHostID {
		return "", false
	}
	return f.preferredHostID, true
}

func TestWave48AutoPollDeferralWhenPreferredHostOnline(t *testing.T) {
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

	cu := &countingCodeupClient{
		mockCodeupClient: mockCodeupClient{
			identity: CodeupIdentity{OrgID: "org1", UserID: "u1"},
		},
	}
	coord := newPreferredHostFakeCRSyncCoord("host-B", "host-A", true)

	mgr := NewManager(Options{
		Store:  st,
		Codeup: cu,
	})
	defer mgr.Close()
	mgr.SetSyncCoordinator(coord)

	// 1. Background auto poll (manual=false) defers quietly without acquiring poll lease or calling Codeup.
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("auto SyncNow while preferred host online: %v", err)
	}
	if got := cu.listOpenCalls.Load(); got != 0 {
		t.Fatalf("expected 0 Codeup poll calls while preferred host online, got %d", got)
	}
	coord.mu.Lock()
	acquireCount := len(coord.acquireCalls)
	coord.mu.Unlock()
	if acquireCount != 0 {
		t.Fatalf("expected 0 AcquireLease calls while deferred to preferred host, got %d", acquireCount)
	}
	mgr.mu.Lock()
	hasLastPoll := mgr.lastPollAt != nil
	mgr.mu.Unlock()
	if !hasLastPoll {
		t.Fatalf("expected lastPollAt updated when background poll defers quietly")
	}

	// 2. Manual refresh (manual=true) still polls Codeup immediately.
	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("manual SyncNow: %v", err)
	}
	if got := cu.listOpenCalls.Load(); got != 1 {
		t.Fatalf("expected manual SyncNow to hit Codeup (1 call), got %d", got)
	}

	// 3. Once preferred host goes offline, auto poll resumes and acquires worker:code_review_poll.
	coord.SetPreferredOnline(false)
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("auto SyncNow after preferred host offline: %v", err)
	}
	if got := cu.listOpenCalls.Load(); got != 2 {
		t.Fatalf("expected auto SyncNow to poll after preferred host goes offline (2 calls), got %d", got)
	}
	if !coord.IsLeaseHeldBySelf("worker:code_review_poll") {
		t.Fatalf("expected host-B to acquire worker:code_review_poll on failover")
	}
}

func TestWave48AutoReviewDeferralManualRerunAndFailoverPickup(t *testing.T) {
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
	autoItem := domain.CodeReviewItem{
		ID:              "cr_auto_defer",
		RepoID:          "repo-1",
		RepoName:        "svc-a",
		LocalID:         "301",
		Title:           "Auto queued MR",
		SourceBranch:    "feat/301",
		TargetBranch:    "main",
		TriggerSource:   "auto",
		Status:          domain.CRStatusQueued,
		PatchSetBizID:   "ps1",
		ToPatchSetBizID: "ps1",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	manualItem := domain.CodeReviewItem{
		ID:              "cr_manual_rerun",
		RepoID:          "repo-1",
		RepoName:        "svc-a",
		LocalID:         "302",
		Title:           "Manual rerun MR",
		SourceBranch:    "feat/302",
		TargetBranch:    "main",
		TriggerSource:   "auto",
		Status:          domain.CRStatusQueued,
		PatchSetBizID:   "ps2",
		ToPatchSetBizID: "ps2",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := st.UpsertCodeReview(ctx, autoItem); err != nil {
		t.Fatalf("upsert autoItem: %v", err)
	}
	if err := st.UpsertCodeReview(ctx, manualItem); err != nil {
		t.Fatalf("upsert manualItem: %v", err)
	}

	cu := &mockCodeupClient{
		identity: CodeupIdentity{OrgID: "org1", UserID: "u1"},
		mrDetails: map[string]CodeupMR{
			"repo-1#301": {
				RepoID:       "repo-1",
				RepoName:     "svc-a",
				LocalID:      "301",
				Title:        "Auto queued MR",
				State:        "opened",
				SourceBranch: "feat/301",
				TargetBranch: "main",
			},
			"repo-1#302": {
				RepoID:       "repo-1",
				RepoName:     "svc-a",
				LocalID:      "302",
				Title:        "Manual rerun MR",
				State:        "opened",
				SourceBranch: "feat/302",
				TargetBranch: "main",
			},
		},
		patchSets: map[string][]CodeupPatchSet{
			"repo-1#301": {
				{BizID: "ps0", RefType: "MERGE_TARGET", CommitID: "base1", VersionNo: 1},
				{BizID: "ps1", RefType: "MERGE_SOURCE", CommitID: "head1", VersionNo: 1},
			},
			"repo-1#302": {
				{BizID: "ps0", RefType: "MERGE_TARGET", CommitID: "base2", VersionNo: 1},
				{BizID: "ps2", RefType: "MERGE_SOURCE", CommitID: "head2", VersionNo: 1},
			},
		},
		diffs: map[string][]CodeupDiffFile{
			"repo-1": {
				{OldPath: "a.go", NewPath: "a.go", Diff: "@@ -1,1 +1,2 @@\n package a\n+var x = 1\n"},
			},
		},
	}

	var aiCalls atomic.Int32
	aiDoneCh := make(chan struct{}, 4)
	coord := newPreferredHostFakeCRSyncCoord("host-B", "host-A", true)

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
	mgr.SetSyncCoordinator(coord)

	// 1. Auto-enqueued item MUST defer while preferred host-A is online (no cr:* lease, no AI call, remains queued).
	mgr.enqueue(autoItem.ID)
	mgr.pumpQueue()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mgr.mu.Lock()
		idle := len(mgr.active) == 0 && len(mgr.queue) == 0
		mgr.mu.Unlock()
		if idle {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := aiCalls.Load(); got != 0 {
		t.Fatalf("expected 0 AI calls for auto-queued review while preferred host online, got %d", got)
	}
	coord.mu.Lock()
	for _, call := range coord.acquireCalls {
		if call.Name == "cr:repo-1:301:ps1" {
			coord.mu.Unlock()
			t.Fatalf("expected auto-queued review NOT to acquire cr:* lease while deferred")
		}
	}
	coord.mu.Unlock()
	storedAuto, err := mgr.GetItem(ctx, autoItem.ID)
	if err != nil || storedAuto == nil || storedAuto.Status != domain.CRStatusQueued {
		t.Fatalf("expected deferred auto item to stay CRStatusQueued, got %+v (err=%v)", storedAuto, err)
	}

	// 2. Explicit manual RerunReview MUST bypass deferral and execute on host-B even while preferred host-A is online.
	if _, err := mgr.RerunReview(ctx, manualItem.ID, "focus on nil checks"); err != nil {
		t.Fatalf("RerunReview: %v", err)
	}
	select {
	case <-aiDoneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for manual RerunReview to execute")
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		it, _ := mgr.GetItem(ctx, manualItem.ID)
		if it != nil && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	storedManual, _ := mgr.GetItem(ctx, manualItem.ID)
	if storedManual == nil || storedManual.Status != domain.CRStatusAwaitingConfirm {
		t.Fatalf("expected manual rerun item to finish in awaiting_confirm, got %+v", storedManual)
	}
	if got := aiCalls.Load(); got != 1 {
		t.Fatalf("expected 1 AI call after manual rerun, got %d", got)
	}

	// 3. Failover pickup: preferred host-A goes offline -> SyncNow(ctx, false) picks up stored CRStatusQueued autoItem!
	coord.SetPreferredOnline(false)
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("SyncNow on failover: %v", err)
	}
	select {
	case <-aiDoneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for failover pickup of queued autoItem")
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		it, _ := mgr.GetItem(ctx, autoItem.ID)
		if it != nil && it.Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	storedAutoAfter, _ := mgr.GetItem(ctx, autoItem.ID)
	if storedAutoAfter == nil || storedAutoAfter.Status != domain.CRStatusAwaitingConfirm {
		t.Fatalf("expected queued autoItem to fail over and reach awaiting_confirm, got %+v", storedAutoAfter)
	}
	if got := aiCalls.Load(); got != 2 {
		t.Fatalf("expected 2 total AI calls after failover pickup, got %d", got)
	}
}
