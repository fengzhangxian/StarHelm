package codereview

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	syncengine "starhelm/internal/sync"
	"starhelm/internal/sync/mailbox"
)

type wave47SyncCoordinator struct {
	*fakeCRSyncCoordinator
	mu              sync.Mutex
	renewErr        error
	renewErrOnce    bool
	renewCount      atomic.Int32
	onAcquire       func(logicalName string) (*domain.SyncLeaseToken, bool, error, bool)
	acquireOverride map[string]struct {
		won bool
		err error
	}
}

func newWave47SyncCoordinator(selfHostID string) *wave47SyncCoordinator {
	return &wave47SyncCoordinator{
		fakeCRSyncCoordinator: newFakeCRSyncCoordinator(selfHostID),
		acquireOverride: make(map[string]struct {
			won bool
			err error
		}),
	}
}

func (c *wave47SyncCoordinator) AcquireLease(ctx context.Context, logicalName, runID string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	c.mu.Lock()
	hook := c.onAcquire
	ov, hasOv := c.acquireOverride[logicalName]
	c.mu.Unlock()

	if hook != nil {
		if tok, won, err, handled := hook(logicalName); handled {
			return tok, won, err
		}
	}
	if hasOv {
		c.fakeCRSyncCoordinator.mu.Lock()
		c.fakeCRSyncCoordinator.acquireCalls = append(c.fakeCRSyncCoordinator.acquireCalls, leaseAcquireCall{
			Name:  logicalName,
			RunID: runID,
			TTL:   ttl,
		})
		c.fakeCRSyncCoordinator.mu.Unlock()
		return nil, ov.won, ov.err
	}
	return c.fakeCRSyncCoordinator.AcquireLease(ctx, logicalName, runID, ttl)
}

func (c *wave47SyncCoordinator) RenewLease(_ context.Context, _ *domain.SyncLeaseToken, _ time.Duration) error {
	c.renewCount.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.renewErr
	if c.renewErrOnce {
		c.renewErr = nil
	}
	return err
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestWave47CodeReviewLeaseRenewalLossCancelsAIAndSkipsPublish(t *testing.T) {
	cases := []struct {
		name            string
		renewErr        error
		aiIgnoresCancel bool
	}{
		{
			name:     "precondition_failed",
			renewErr: fmt.Errorf("cas conflict: %w", mailbox.ErrPreconditionFailed),
		},
		{
			name:     "not_found",
			renewErr: fmt.Errorf("deleted remotely: %w", mailbox.ErrNotFound),
		},
		{
			name: "lease_held_error",
			renewErr: &syncengine.LeaseHeldError{
				LogicalName: "cr:repo-1:301:ps1",
				Holder:      syncengine.LeasePayload{OwnerHostID: "host-B"},
			},
		},
		{
			name:            "ai_returns_pass_after_lease_lost_still_aborts_publish",
			renewErr:        mailbox.ErrPreconditionFailed,
			aiIgnoresCancel: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
			crCfg := cfg.EffectiveCodeReviewConfig()
			crCfg.WritebackMode = domain.CRWritebackFullAuto
			cfg.CodeReview = &crCfg
			if err := st.SaveSettings(ctx, cfg); err != nil {
				t.Fatalf("save settings: %v", err)
			}

			now := time.Now().UTC()
			item := domain.CodeReviewItem{
				ID:              "cr_w47_renew_" + tc.name,
				RepoID:          "repo-1",
				RepoName:        "svc-a",
				LocalID:         "301",
				Title:           "Lease renewal loss test",
				SourceBranch:    "feat/301",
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
					"repo-1#301": {
						RepoID:       "repo-1",
						RepoName:     "svc-a",
						LocalID:      "301",
						Title:        "Lease renewal loss test",
						State:        "opened",
						SourceBranch: "feat/301",
						TargetBranch: "main",
					},
				},
				patchSets: map[string][]CodeupPatchSet{
					"repo-1#301": {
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

			coord := newWave47SyncCoordinator("host-A")
			aiCanceled := make(chan struct{}, 1)
			aiDone := make(chan struct{}, 1)

			mgr := NewManager(Options{
				Store:  st,
				Codeup: cu,
				RunAIFn: func(rCtx context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
					defer func() {
						select {
						case aiDone <- struct{}{}:
						default:
						}
					}()
					// Simulate remote host taking over lease and syncing remote state while AI is running.
					remoteItem, _ := st.GetCodeReview(context.Background(), item.ID)
					if remoteItem != nil {
						remoteItem.Status = domain.CRStatusReviewing
						remoteItem.ReviewerHostID = "host-B"
						remoteItem.Stage = "Host B reviewing"
						_ = st.UpsertCodeReview(context.Background(), *remoteItem)
					}
					coord.mu.Lock()
					coord.renewErr = tc.renewErr
					coord.mu.Unlock()

					select {
					case <-rCtx.Done():
						select {
						case aiCanceled <- struct{}{}:
						default:
						}
						if tc.aiIgnoresCancel {
							return `{"verdict":"pass","summary":"LGTM","findings":[]}`, "claude", nil
						}
						return "", "", rCtx.Err()
					case <-time.After(5 * time.Second):
						return `{"verdict":"pass","summary":"SHOULD_HAVE_CANCELED","findings":[]}`, "claude", nil
					}
				},
			})
			defer mgr.Close()
			mgr.leaseRenewInterval = 15 * time.Millisecond
			mgr.SetSyncCoordinator(coord)

			mgr.enqueue(item.ID)
			mgr.pumpQueue()

			select {
			case <-aiCanceled:
			case <-time.After(5 * time.Second):
				t.Fatalf("expected AI context to be cancelled promptly after lease renewal loss (%s)", tc.name)
			}
			select {
			case <-aiDone:
			case <-time.After(5 * time.Second):
				t.Fatalf("expected RunAIFn to return")
			}

			waitForCondition(t, 5*time.Second, "worker completion", func() bool {
				mgr.mu.Lock()
				defer mgr.mu.Unlock()
				_, active := mgr.active[item.ID]
				return !active
			})

			cu.mu.Lock()
			numReviews := len(cu.reviews)
			numComments := len(cu.comments)
			cu.mu.Unlock()
			if numReviews != 0 || numComments != 0 {
				t.Fatalf("expected zero Yunxiao writebacks after lease loss, got reviews=%d comments=%d", numReviews, numComments)
			}

			got, err := mgr.GetItem(ctx, item.ID)
			if err != nil || got == nil {
				t.Fatalf("GetItem: %v", err)
			}
			if got.ReviewerHostID != "host-B" || got.Stage != "Host B reviewing" || got.Status != domain.CRStatusReviewing {
				t.Fatalf("expected remote host state preserved untouched after lease loss, got status=%s host=%q stage=%q",
					got.Status, got.ReviewerHostID, got.Stage)
			}
		})
	}
}

func TestWave47CodeReviewUpgradedPatchSetLeaseTakeoverRevertsCleanly(t *testing.T) {
	cases := []struct {
		name             string
		nextLeaseWon     bool
		nextLeaseErr     error
		remoteSyncUpdate bool
		wantStatus       domain.CodeReviewStatus
		wantHostID       string
		wantStage        string
		wantErrorNonZero bool
	}{
		{
			name:         "remote_owns_nil_err_reverts_to_queued",
			nextLeaseWon: false,
			nextLeaseErr: nil,
			wantStatus:   domain.CRStatusQueued,
			wantHostID:   "",
			wantStage:    "",
		},
		{
			name:         "remote_owns_lease_held_err_reverts_to_queued",
			nextLeaseWon: false,
			nextLeaseErr: &syncengine.LeaseHeldError{
				LogicalName: "cr:repo-1:302:ps2",
				Holder:      syncengine.LeasePayload{OwnerHostID: "host-B"},
			},
			wantStatus: domain.CRStatusQueued,
			wantHostID: "",
			wantStage:  "",
		},
		{
			name:             "remote_sync_update_not_clobbered",
			nextLeaseWon:     false,
			nextLeaseErr:     nil,
			remoteSyncUpdate: true,
			wantStatus:       domain.CRStatusReviewing,
			wantHostID:       "host-B",
			wantStage:        "Host B reviewing ps2",
		},
		{
			name:             "lease_acquire_error_marks_failed",
			nextLeaseWon:     false,
			nextLeaseErr:     errors.New("mailbox io failure"),
			wantStatus:       domain.CRStatusFailed,
			wantHostID:       "",
			wantStage:        "",
			wantErrorNonZero: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
				ID:              "cr_w47_ps_" + tc.name,
				RepoID:          "repo-1",
				RepoName:        "svc-a",
				LocalID:         "302",
				Title:           "Upgraded patchset lease test",
				SourceBranch:    "feat/302",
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
					"repo-1#302": {
						RepoID:       "repo-1",
						RepoName:     "svc-a",
						LocalID:      "302",
						Title:        "Upgraded patchset lease test",
						State:        "opened",
						SourceBranch: "feat/302",
						TargetBranch: "main",
					},
				},
				patchSets: map[string][]CodeupPatchSet{
					"repo-1#302": {
						{BizID: "ps0", RefType: "MERGE_TARGET", CommitID: "base1", VersionNo: 1},
						{BizID: "ps2", RefType: "MERGE_SOURCE", CommitID: "head2", VersionNo: 2},
					},
				},
			}

			coord := newWave47SyncCoordinator("host-A")
			coord.onAcquire = func(logicalName string) (*domain.SyncLeaseToken, bool, error, bool) {
				if logicalName != "cr:repo-1:302:ps2" {
					return nil, false, nil, false
				}
				if tc.remoteSyncUpdate {
					cur, _ := st.GetCodeReview(context.Background(), item.ID)
					if cur != nil {
						cur.Status = domain.CRStatusReviewing
						cur.ReviewerHostID = "host-B"
						cur.Stage = "Host B reviewing ps2"
						_ = st.UpsertCodeReview(context.Background(), *cur)
					}
				}
				return nil, tc.nextLeaseWon, tc.nextLeaseErr, true
			}

			var aiCalls atomic.Int32
			var emitCalls atomic.Int32
			mgr := NewManager(Options{
				Store:  st,
				Codeup: cu,
				EmitFn: func(event string, _ any) {
					if event == "codereview:changed" {
						emitCalls.Add(1)
					}
				},
				RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
					aiCalls.Add(1)
					return `{"verdict":"pass","summary":"LGTM","findings":[]}`, "claude", nil
				},
			})
			defer mgr.Close()
			mgr.SetSyncCoordinator(coord)

			mgr.enqueue(item.ID)
			mgr.pumpQueue()

			waitForCondition(t, 5*time.Second, "worker completion", func() bool {
				mgr.mu.Lock()
				defer mgr.mu.Unlock()
				_, active := mgr.active[item.ID]
				return !active
			})

			if aiCalls.Load() != 0 {
				t.Fatalf("expected AI not to run when upgraded patchset lease acquisition failed, got %d calls", aiCalls.Load())
			}

			got, err := mgr.GetItem(ctx, item.ID)
			if err != nil || got == nil {
				t.Fatalf("GetItem: %v", err)
			}
			if got.Status != tc.wantStatus {
				t.Fatalf("status=%s, want %s", got.Status, tc.wantStatus)
			}
			if got.ReviewerHostID != tc.wantHostID {
				t.Fatalf("ReviewerHostID=%q, want %q", got.ReviewerHostID, tc.wantHostID)
			}
			if got.Stage != tc.wantStage {
				t.Fatalf("Stage=%q, want %q", got.Stage, tc.wantStage)
			}
			if !tc.remoteSyncUpdate && got.StartedAt != nil {
				t.Fatalf("expected StartedAt cleared, got %v", got.StartedAt)
			}
			if tc.wantErrorNonZero && got.ErrorMsg == "" {
				t.Fatalf("expected non-empty ErrorMsg on lease acquire failure")
			}
			if !tc.remoteSyncUpdate && emitCalls.Load() < 2 {
				t.Fatalf("expected state change emitted on revert/fail, got %d emits", emitCalls.Load())
			}
			if coord.IsLeaseHeldBySelf("cr:repo-1:302:ps1") {
				t.Fatalf("expected initial ps1 lease to be released cleanly")
			}
		})
	}
}
