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

type fakeCRSyncCoordinator struct {
	mu           sync.Mutex
	enabled      bool
	selfHostID   string
	selfHostName string
	heldLeases   map[string]string // logicalName -> holderHostID
	acquireCalls []leaseAcquireCall
	releaseCalls []string
}

type leaseAcquireCall struct {
	Name  string
	RunID string
	TTL   time.Duration
}

func newFakeCRSyncCoordinator(selfHostID string) *fakeCRSyncCoordinator {
	return &fakeCRSyncCoordinator{
		enabled:      true,
		selfHostID:   selfHostID,
		selfHostName: "Host-" + selfHostID,
		heldLeases:   make(map[string]string),
	}
}

func (f *fakeCRSyncCoordinator) IsEnabled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enabled
}

func (f *fakeCRSyncCoordinator) SelfHostID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.selfHostID
}

func (f *fakeCRSyncCoordinator) SelfHostName() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.selfHostName
}

func (f *fakeCRSyncCoordinator) SpaceID() string                           { return "space-test" }
func (f *fakeCRSyncCoordinator) Status(context.Context) *domain.SyncStatus { return nil }

func (f *fakeCRSyncCoordinator) HoldRemoteLease(logicalName, hostID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heldLeases[logicalName] = hostID
}

func (f *fakeCRSyncCoordinator) ClearLease(logicalName string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.heldLeases, logicalName)
}

func (f *fakeCRSyncCoordinator) AcquireLease(_ context.Context, logicalName, runID string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acquireCalls = append(f.acquireCalls, leaseAcquireCall{Name: logicalName, RunID: runID, TTL: ttl})
	if !f.enabled {
		return nil, true, nil
	}
	if holder, ok := f.heldLeases[logicalName]; ok && holder != "" && holder != f.selfHostID {
		return nil, false, nil
	}
	f.heldLeases[logicalName] = f.selfHostID
	return &domain.SyncLeaseToken{
		LogicalName: logicalName,
		OwnerHostID: f.selfHostID,
		ExpiresAtMs: time.Now().Add(ttl).UnixMilli(),
	}, true, nil
}

func (f *fakeCRSyncCoordinator) RenewLease(context.Context, *domain.SyncLeaseToken, time.Duration) error {
	return nil
}

func (f *fakeCRSyncCoordinator) ReleaseLease(_ context.Context, tok *domain.SyncLeaseToken) error {
	if tok == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releaseCalls = append(f.releaseCalls, tok.LogicalName)
	if f.heldLeases[tok.LogicalName] == f.selfHostID {
		delete(f.heldLeases, tok.LogicalName)
	}
	return nil
}

func (f *fakeCRSyncCoordinator) IsLeaseHeldBySelf(logicalName string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heldLeases[logicalName] == f.selfHostID
}

func (f *fakeCRSyncCoordinator) PublishTaskRun(context.Context, domain.TaskRunProjection) error {
	return nil
}

func (f *fakeCRSyncCoordinator) UploadWorkspaceDelta(context.Context, string) (string, string, string, error) {
	return "", "", "", nil
}

func (f *fakeCRSyncCoordinator) HandoffTaskToLocal(context.Context, string) (string, string, error) {
	return "", "", nil
}

func (f *fakeCRSyncCoordinator) IngestHotOps(context.Context, []domain.SyncOp) (int, error) {
	return 0, nil
}

func (f *fakeCRSyncCoordinator) NotifyLocalWrite()                     {}
func (f *fakeCRSyncCoordinator) FlushPendingOps(context.Context) error { return nil }
func (f *fakeCRSyncCoordinator) OnSystemWake(context.Context)          {}

type countingCodeupClient struct {
	mockCodeupClient
	listOpenCalls atomic.Int32
}

func (c *countingCodeupClient) ListAssignedOpenMRs(ctx context.Context, cfg domain.AppSettings, orgID, userID string, repoIDs []string) ([]CodeupMR, error) {
	c.listOpenCalls.Add(1)
	return c.mockCodeupClient.ListAssignedOpenMRs(ctx, cfg, orgID, userID, repoIDs)
}

func TestRecoverOnStartupSkipsRemoteHostReviewing(t *testing.T) {
	ctx := context.Background()

	for _, featureEnabled := range []bool{false, true} {
		name := "CodeReviewDisabled"
		if featureEnabled {
			name = "CodeReviewEnabled"
		}
		t.Run(name, func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer st.Close()

			cfg, _ := st.LoadSettings(ctx)
			f := cfg.EffectiveFeatures()
			f.CodeReview = featureEnabled
			cfg.Features = &f
			cr := cfg.EffectiveCodeReviewConfig()
			cr.MaxConcurrency = 1
			cfg.CodeReview = &cr
			if err := st.SaveSettings(ctx, cfg); err != nil {
				t.Fatalf("save settings: %v", err)
			}

			now := time.Now().UTC()
			remoteItem := domain.CodeReviewItem{
				ID:              "cr_remote",
				RepoID:          "repo-1",
				RepoName:        "svc-a",
				LocalID:         "101",
				Title:           "Remote host active review",
				Status:          domain.CRStatusReviewing,
				ReviewerHostID:  "host-A",
				PatchSetBizID:   "ps1",
				ToPatchSetBizID: "ps1",
				CreatedAt:       now,
				UpdatedAt:       now,
			}
			localItem := domain.CodeReviewItem{
				ID:              "cr_local",
				RepoID:          "repo-1",
				RepoName:        "svc-a",
				LocalID:         "102",
				Title:           "Local crashed review",
				Status:          domain.CRStatusReviewing,
				ReviewerHostID:  "host-B",
				PatchSetBizID:   "ps2",
				ToPatchSetBizID: "ps2",
				CreatedAt:       now,
				UpdatedAt:       now,
			}
			legacyLeasedItem := domain.CodeReviewItem{
				ID:              "cr_legacy_leased",
				RepoID:          "repo-1",
				RepoName:        "svc-a",
				LocalID:         "103",
				Title:           "Legacy remote leased review",
				Status:          domain.CRStatusReviewing,
				ReviewerHostID:  "",
				PatchSetBizID:   "ps3",
				ToPatchSetBizID: "ps3",
				CreatedAt:       now,
				UpdatedAt:       now,
			}
			legacyFreeItem := domain.CodeReviewItem{
				ID:              "cr_legacy_free",
				RepoID:          "repo-1",
				RepoName:        "svc-a",
				LocalID:         "104",
				Title:           "Legacy local unleased review",
				Status:          domain.CRStatusReviewing,
				ReviewerHostID:  "",
				PatchSetBizID:   "ps4",
				ToPatchSetBizID: "ps4",
				CreatedAt:       now,
				UpdatedAt:       now,
			}

			for _, it := range []domain.CodeReviewItem{remoteItem, localItem, legacyLeasedItem, legacyFreeItem} {
				if err := st.UpsertCodeReview(ctx, it); err != nil {
					t.Fatalf("upsert %s: %v", it.ID, err)
				}
			}

			coord := newFakeCRSyncCoordinator("host-B")
			coord.HoldRemoteLease("cr:repo-1:103:ps3", "host-A")

			// Block workers when enabled=true so we can inspect post-recovery state deterministically.
			blockCh := make(chan struct{})
			defer close(blockCh)

			cu := &mockCodeupClient{
				identity: CodeupIdentity{OrgID: "org1", UserID: "u1"},
				mrDetails: map[string]CodeupMR{
					"repo-1#102": {RepoID: "repo-1", LocalID: "102", State: "opened", SourceBranch: "feat/102", TargetBranch: "main"},
					"repo-1#104": {RepoID: "repo-1", LocalID: "104", State: "opened", SourceBranch: "feat/104", TargetBranch: "main"},
				},
			}
			mgr := NewManager(Options{
				Store:  st,
				Codeup: cu,
				RunAIFn: func(rCtx context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
					select {
					case <-blockCh:
					case <-rCtx.Done():
					}
					return "", "", rCtx.Err()
				},
			})
			defer mgr.Close()
			mgr.SetSyncCoordinator(coord)

			// Close before pumpQueue starts workers if enabled=true? No, we want to verify recoverOnStartup DB transitions
			// AND queue membership cleanly. To avoid worker race rewriting cr_local back to reviewing before assertion,
			// mark mgr closed ONLY if we don't want goroutines started; instead let's check both:
			// For enabled=false, no workers start at all.
			// For enabled=true, hold leases for cr_local/cr_legacy_free? No, cr_legacy_free needs free lease during probe.
			// So let's record which IDs were passed into RunAIFn vs kept untouched in store!
			if featureEnabled {
				// Prevent pumpQueue from immediately starting execution by setting closed? No, enqueue skips if closed!
				// Instead, pre-fill a dummy active slot so MaxConcurrency=1 keeps recovered items in m.queue without racing UpsertCodeReview.
				mgr.mu.Lock()
				mgr.active["__hold_slot__"] = func() {}
				mgr.mu.Unlock()
			}

			mgr.recoverOnStartup(ctx)

			// 1. Remote host's reviewing MR MUST remain untouched!
			gotRemote, err := mgr.GetItem(ctx, "cr_remote")
			if err != nil || gotRemote == nil {
				t.Fatalf("get cr_remote: %v", err)
			}
			if gotRemote.Status != domain.CRStatusReviewing || gotRemote.ReviewerHostID != "host-A" {
				t.Fatalf("expected cr_remote untouched (reviewing by host-A), got status=%s reviewerHost=%q", gotRemote.Status, gotRemote.ReviewerHostID)
			}

			// 2. Legacy reviewing MR with active remote lease MUST remain untouched!
			gotLegacyLeased, err := mgr.GetItem(ctx, "cr_legacy_leased")
			if err != nil || gotLegacyLeased == nil {
				t.Fatalf("get cr_legacy_leased: %v", err)
			}
			if gotLegacyLeased.Status != domain.CRStatusReviewing {
				t.Fatalf("expected cr_legacy_leased untouched (reviewing), got status=%s", gotLegacyLeased.Status)
			}

			// 3. Local host's crashed reviewing MR MUST be recovered!
			gotLocal, err := mgr.GetItem(ctx, "cr_local")
			if err != nil || gotLocal == nil {
				t.Fatalf("get cr_local: %v", err)
			}
			wantRecoveredStatus := domain.CRStatusFailed
			if featureEnabled {
				wantRecoveredStatus = domain.CRStatusQueued
			}
			if gotLocal.Status != wantRecoveredStatus {
				t.Fatalf("expected cr_local status=%s, got %s", wantRecoveredStatus, gotLocal.Status)
			}
			if gotLocal.ReviewerHostID != "" {
				t.Fatalf("expected cr_local ReviewerHostID cleared after recovery, got %q", gotLocal.ReviewerHostID)
			}

			// 4. Legacy unleased reviewing MR MUST be recovered and its probe lease released!
			gotLegacyFree, err := mgr.GetItem(ctx, "cr_legacy_free")
			if err != nil || gotLegacyFree == nil {
				t.Fatalf("get cr_legacy_free: %v", err)
			}
			if gotLegacyFree.Status != wantRecoveredStatus {
				t.Fatalf("expected cr_legacy_free status=%s, got %s", wantRecoveredStatus, gotLegacyFree.Status)
			}
			if coord.IsLeaseHeldBySelf("cr:repo-1:104:ps4") {
				t.Fatalf("expected probe lease cr:repo-1:104:ps4 to be released after recovery")
			}

			if featureEnabled {
				mgr.mu.Lock()
				inQRemote := mgr.inQueue["cr_remote"]
				inQLegacyLeased := mgr.inQueue["cr_legacy_leased"]
				inQLocal := mgr.inQueue["cr_local"]
				inQLegacyFree := mgr.inQueue["cr_legacy_free"]
				mgr.mu.Unlock()
				if inQRemote || inQLegacyLeased {
					t.Fatalf("remote/leased items must not be enqueued: remote=%v legacyLeased=%v", inQRemote, inQLegacyLeased)
				}
				if !inQLocal || !inQLegacyFree {
					t.Fatalf("local/unleased items must be enqueued: local=%v legacyFree=%v", inQLocal, inQLegacyFree)
				}
			}
		})
	}
}

func TestExecuteReviewRecordsReviewerHostIDAndStopClearsIt(t *testing.T) {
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
	item := domain.CodeReviewItem{
		ID:              "cr_exec_host",
		RepoID:          "repo-1",
		RepoName:        "svc-a",
		LocalID:         "201",
		Title:           "Record reviewer host ID",
		SourceBranch:    "feat/201",
		TargetBranch:    "main",
		Status:          domain.CRStatusQueued,
		PatchSetBizID:   "ps1",
		ToPatchSetBizID: "ps1",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	cu := &mockCodeupClient{
		identity: CodeupIdentity{OrgID: "org1", UserID: "u1"},
		mrDetails: map[string]CodeupMR{
			"repo-1#201": {
				RepoID:       "repo-1",
				RepoName:     "svc-a",
				LocalID:      "201",
				Title:        "Record reviewer host ID",
				State:        "opened",
				SourceBranch: "feat/201",
				TargetBranch: "main",
			},
		},
		patchSets: map[string][]CodeupPatchSet{
			"repo-1#201": {
				{BizID: "ps0", RefType: "MERGE_TARGET", CommitID: "base1", VersionNo: 1},
				{BizID: "ps1", RefType: "MERGE_SOURCE", CommitID: "head1", VersionNo: 1},
			},
		},
		diffs: map[string][]CodeupDiffFile{
			"repo-1": {
				{OldPath: "a.go", NewPath: "a.go", Diff: "@@ -1,1 +1,2 @@\n package a\n+var x = 1\n"},
			},
		},
	}

	startedCh := make(chan struct{}, 1)
	releaseAI := make(chan struct{})
	coord := newFakeCRSyncCoordinator("host-A")

	mgr := NewManager(Options{
		Store:  st,
		Codeup: cu,
		RunAIFn: func(rCtx context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
			select {
			case startedCh <- struct{}{}:
			default:
			}
			select {
			case <-releaseAI:
				return `{"verdict":"pass","summary":"LGTM","findings":[]}`, "claude", nil
			case <-rCtx.Done():
				return "", "", rCtx.Err()
			}
		},
	})
	defer mgr.Close()
	mgr.SetSyncCoordinator(coord)

	mgr.enqueue(item.ID)
	mgr.pumpQueue()

	select {
	case <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for executeReview to enter RunAIFn")
	}

	got, err := mgr.GetItem(ctx, item.ID)
	if err != nil || got == nil {
		t.Fatalf("GetItem: %v", err)
	}
	if got.Status != domain.CRStatusReviewing {
		t.Fatalf("expected status=reviewing while running, got %s", got.Status)
	}
	if got.ReviewerHostID != "host-A" {
		t.Fatalf("expected ReviewerHostID=host-A while reviewing, got %q", got.ReviewerHostID)
	}

	stopped, err := mgr.StopReview(ctx, item.ID)
	if err != nil {
		t.Fatalf("StopReview: %v", err)
	}
	if stopped.Status != domain.CRStatusFailed || stopped.ReviewerHostID != "" {
		t.Fatalf("expected stopped item failed with cleared ReviewerHostID, got status=%s reviewerHost=%q", stopped.Status, stopped.ReviewerHostID)
	}
	close(releaseAI)
}

func TestBackgroundSyncNowRespectsPollLeaseAndManualBypasses(t *testing.T) {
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
	coord := newFakeCRSyncCoordinator("host-B")
	coord.HoldRemoteLease("worker:code_review_poll", "host-A")

	mgr := NewManager(Options{
		Store:  st,
		Codeup: cu,
	})
	defer mgr.Close()
	mgr.SetSyncCoordinator(coord)

	// 1. Background auto poll (manual=false) MUST skip when host-A holds worker:code_review_poll.
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("auto SyncNow while lease held remotely: %v", err)
	}
	if got := cu.listOpenCalls.Load(); got != 0 {
		t.Fatalf("expected 0 Codeup poll calls when worker:code_review_poll is held by peer, got %d", got)
	}

	// Verify lease name and TTL=3m were requested.
	coord.mu.Lock()
	if len(coord.acquireCalls) != 1 || coord.acquireCalls[0].Name != "worker:code_review_poll" || coord.acquireCalls[0].TTL != 3*time.Minute {
		t.Fatalf("unexpected poll lease acquire calls: %+v", coord.acquireCalls)
	}
	coord.mu.Unlock()

	// 2. Manual refresh (manual=true) MUST bypass worker:code_review_poll and hit Codeup immediately!
	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("manual SyncNow: %v", err)
	}
	if got := cu.listOpenCalls.Load(); got != 1 {
		t.Fatalf("expected manual SyncNow to bypass poll lease (1 call), got %d", got)
	}

	// 3. Once host-A's lease expires/clears, background auto poll wins worker:code_review_poll and polls!
	coord.ClearLease("worker:code_review_poll")
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("auto SyncNow after lease cleared: %v", err)
	}
	if got := cu.listOpenCalls.Load(); got != 2 {
		t.Fatalf("expected auto SyncNow to run after winning poll lease (2 calls total), got %d", got)
	}
	if !coord.IsLeaseHeldBySelf("worker:code_review_poll") {
		t.Fatalf("expected worker:code_review_poll to remain held until TTL expiry so peer hosts skip redundant polls")
	}
}
