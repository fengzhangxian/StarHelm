package codereview

import (
	"context"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

type wave33HookedCodeupClient struct {
	*mockCodeupClient
	onGetMRDetail func(ctx context.Context, repoID, localID string) (CodeupMR, error)
}

func (c *wave33HookedCodeupClient) GetMRDetail(ctx context.Context, cfg domain.AppSettings, orgID, repoID, localID string) (CodeupMR, error) {
	if c.onGetMRDetail != nil {
		return c.onGetMRDetail(ctx, repoID, localID)
	}
	return c.mockCodeupClient.GetMRDetail(ctx, cfg, orgID, repoID, localID)
}

func seedWave33ReviewStore(t *testing.T, id string) (*store.Store, domain.CodeReviewItem) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	_, err = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		f := cur.EffectiveFeatures()
		f.CodeReview = true
		cur.Features = &f
		cr := domain.DefaultCodeReviewConfig()
		cr.WritebackMode = domain.CRWritebackLocalOnly
		cur.CodeReview = &cr
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	now := time.Now().UTC()
	item := domain.CodeReviewItem{
		ID:            id,
		OrgID:         "org1",
		RepoID:        "r1",
		RepoName:      "bffoona",
		LocalID:       "401",
		Title:         "feat: wave33 race test",
		DisplayTitle:  "[bffoona #401] feat: wave33 race test",
		SourceBranch:  "feat/w33",
		TargetBranch:  "test",
		MRState:       "opened",
		Status:        domain.CRStatusQueued,
		TriggerSource: "auto",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("UpsertCodeReview seed: %v", err)
	}
	return st, item
}

func TestWave33ExecuteReviewEarlyExitDoesNotResurrectDeletedReview(t *testing.T) {
	cases := []struct {
		name               string
		mrReturn           CodeupMR
		directStoreDelete  bool
	}{
		{
			name: "delete_review_vs_merged_mr",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "merged", Title: "merged mr",
			},
		},
		{
			name: "delete_review_vs_closed_mr",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "closed", Title: "closed mr",
			},
		},
		{
			name: "delete_review_vs_manual_taken_opinion",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "opened", Title: "manual opinion mr",
				Reviewers: []CodeupReviewer{
					{ID: "u_me", Name: "Reviewer", ReviewOpinion: "PASS", HasReviewed: true},
				},
			},
		},
		{
			name: "direct_store_delete_without_cancel_vs_merged_mr",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "merged", Title: "merged mr",
			},
			directStoreDelete: true,
		},
		{
			name: "direct_store_delete_without_cancel_vs_manual_taken_opinion",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "opened", Title: "manual opinion mr",
				Reviewers: []CodeupReviewer{
					{ID: "u_me", Name: "Reviewer", ReviewOpinion: "NOT_PASS", HasReviewed: true},
				},
			},
			directStoreDelete: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st, item := seedWave33ReviewStore(t, "cr_w33_"+tc.name)

			inGetMR := make(chan struct{})
			releaseGetMR := make(chan struct{})

			hc := &wave33HookedCodeupClient{
				mockCodeupClient: &mockCodeupClient{
					identity: CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "Reviewer"},
				},
				onGetMRDetail: func(_ context.Context, _, _ string) (CodeupMR, error) {
					close(inGetMR)
					<-releaseGetMR
					// Intentionally return nil error even if ctx was canceled, simulating an HTTP response
					// arriving just as DeleteReview runs.
					return tc.mrReturn, nil
				},
			}

			mgr := NewManager(Options{Store: st, Codeup: hc})
			defer mgr.Close()

			const gen uint64 = 11
			runCtx, runCancel := context.WithCancel(ctx)
			defer runCancel()
			mgr.mu.Lock()
			mgr.active[item.ID] = runCancel
			mgr.activeGen[item.ID] = gen
			mgr.mu.Unlock()

			done := make(chan struct{})
			go func() {
				defer close(done)
				mgr.executeReview(runCtx, item.ID, gen, "")
			}()

			select {
			case <-inGetMR:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for GetMRDetail entry")
			}

			if tc.directStoreDelete {
				if err := st.DeleteCodeReview(ctx, item.ID); err != nil {
					t.Fatalf("st.DeleteCodeReview: %v", err)
				}
			} else {
				if err := mgr.DeleteReview(ctx, item.ID); err != nil {
					t.Fatalf("mgr.DeleteReview: %v", err)
				}
			}
			close(releaseGetMR)

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for executeReview to exit")
			}

			got, err := st.GetCodeReview(ctx, item.ID)
			if err != nil {
				t.Fatalf("GetCodeReview: %v", err)
			}
			if got != nil {
				t.Fatalf("deleted review was resurrected by early-exit path: %+v", got)
			}
		})
	}
}

func TestWave33ExecuteReviewEarlyExitDoesNotOverwriteStoppedOrDismissedReview(t *testing.T) {
	cases := []struct {
		name           string
		action         string // "stop" or "dismiss"
		mrReturn       CodeupMR
		wantStatus     domain.CodeReviewStatus
		wantMsgSubstr  string
	}{
		{
			name:   "stop_vs_merged_mr",
			action: "stop",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "merged", Title: "merged mr",
			},
			wantStatus:    domain.CRStatusFailed,
			wantMsgSubstr: "手动停止",
		},
		{
			name:   "stop_vs_manual_taken_opinion",
			action: "stop",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "opened", Title: "manual opinion mr",
				Reviewers: []CodeupReviewer{
					{ID: "u_me", Name: "Reviewer", ReviewOpinion: "PASS", HasReviewed: true},
				},
			},
			wantStatus:    domain.CRStatusFailed,
			wantMsgSubstr: "手动停止",
		},
		{
			name:   "dismiss_vs_merged_mr",
			action: "dismiss",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "merged", Title: "merged mr",
			},
			wantStatus:    domain.CRStatusSkipped,
			wantMsgSubstr: "手动忽略",
		},
		{
			name:   "dismiss_vs_manual_taken_opinion",
			action: "dismiss",
			mrReturn: CodeupMR{
				OrgID: "org1", RepoID: "r1", RepoName: "bffoona", LocalID: "401",
				State: "opened", Title: "manual opinion mr",
				Reviewers: []CodeupReviewer{
					{ID: "u_me", Name: "Reviewer", ReviewOpinion: "PASS", HasReviewed: true},
				},
			},
			wantStatus:    domain.CRStatusSkipped,
			wantMsgSubstr: "手动忽略",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st, item := seedWave33ReviewStore(t, "cr_w33_"+tc.name)

			inGetMR := make(chan struct{})
			releaseGetMR := make(chan struct{})

			hc := &wave33HookedCodeupClient{
				mockCodeupClient: &mockCodeupClient{
					identity: CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "Reviewer"},
				},
				onGetMRDetail: func(_ context.Context, _, _ string) (CodeupMR, error) {
					close(inGetMR)
					<-releaseGetMR
					return tc.mrReturn, nil
				},
			}

			mgr := NewManager(Options{Store: st, Codeup: hc})
			defer mgr.Close()

			const gen uint64 = 17
			runCtx, runCancel := context.WithCancel(ctx)
			defer runCancel()
			mgr.mu.Lock()
			mgr.active[item.ID] = runCancel
			mgr.activeGen[item.ID] = gen
			mgr.mu.Unlock()

			done := make(chan struct{})
			go func() {
				defer close(done)
				mgr.executeReview(runCtx, item.ID, gen, "")
			}()

			select {
			case <-inGetMR:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for GetMRDetail entry")
			}

			if tc.action == "stop" {
				if _, err := mgr.StopReview(ctx, item.ID); err != nil {
					t.Fatalf("StopReview: %v", err)
				}
			} else {
				if _, err := mgr.DismissReview(ctx, item.ID); err != nil {
					t.Fatalf("DismissReview: %v", err)
				}
			}
			close(releaseGetMR)

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for executeReview to exit")
			}

			got, err := st.GetCodeReview(ctx, item.ID)
			if err != nil || got == nil {
				t.Fatalf("GetCodeReview: err=%v got=%v", err, got)
			}
			if got.Status != tc.wantStatus {
				t.Fatalf("expected status=%q to be preserved, got %q (note=%q err=%q)", tc.wantStatus, got.Status, got.WritebackNote, got.ErrorMsg)
			}
			combined := got.ErrorMsg + " " + got.WritebackNote
			if !strings.Contains(combined, tc.wantMsgSubstr) {
				t.Fatalf("expected preserved message containing %q, got err=%q note=%q", tc.wantMsgSubstr, got.ErrorMsg, got.WritebackNote)
			}
		})
	}
}
