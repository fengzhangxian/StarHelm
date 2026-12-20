package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func wave36CountingMockAIServer(t *testing.T, replyContent string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"id": "chatcmpl-w36",
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": replyContent,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func wave36NewThreadSafeScheduler(t *testing.T) (*Scheduler, *store.Store, *atomic.Int32) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var emitCount atomic.Int32
	sched := New(st, probe.New(), sources.NewSyncer(st, intelNoopAdapter{}), agents.NewRegistry(), nil, func(ev string, _ any) {
		if ev == "state:changed" {
			emitCount.Add(1)
		}
	})
	return sched, st, &emitCount
}

func TestWave36RefineReleaseManifestAsyncClearsRefiningOnEarlyReturn(t *testing.T) {
	cases := []struct {
		name        string
		userEdited  bool
		manualEntry bool
	}{
		{name: "UserEditedFlippedTrue", userEdited: true, manualEntry: false},
		{name: "ManualEntryFlippedTrue", userEdited: false, manualEntry: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sched, st, emitCount := wave36NewThreadSafeScheduler(t)
			ctx := context.Background()

			aiSrv, aiCalls := wave36CountingMockAIServer(t, `{"verifyPoints":["should not run"]}`)
			if _, err := st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
				cur.PolishBaseURL = aiSrv.URL
				cur.PolishAPIKey = "test-key"
				cur.PolishModel = "mock-gpt"
				return nil
			}); err != nil {
				t.Fatalf("UpdateSettings: %v", err)
			}

			now := time.Now().UTC()
			taskID := "task_w36_refine_early_" + tc.name
			if err := st.SaveTask(ctx, domain.Task{
				ID:         taskID,
				ExternalID: taskID,
				Title:      "Wave36 refine early return cleanup " + tc.name,
				Source:     domain.SourceLocal,
				Status:     domain.StatusDone,
				Summary:    "已完成开发并提交变更，待发生产。",
				Release: &domain.ReleaseRecord{
					Stage:       domain.ReleaseStagePendingProd,
					UserEdited:  tc.userEdited,
					ManualEntry: tc.manualEntry,
					Refining:    true,
					UpdatedAt:   now,
				},
				CreatedAt: now,
				UpdatedAt: now,
			}); err != nil {
				t.Fatalf("SaveTask: %v", err)
			}

			sched.refineReleaseManifestAsync(taskID)

			got, err := st.GetTask(ctx, taskID)
			if err != nil || got == nil || got.Release == nil {
				t.Fatalf("GetTask: err=%v task=%+v", err, got)
			}
			if got.Release.Refining {
				t.Fatalf("expected refineReleaseManifestAsync defer to clear Release.Refining=false")
			}
			if got.Release.UserEdited != tc.userEdited {
				t.Fatalf("expected UserEdited=%v preserved, got %v", tc.userEdited, got.Release.UserEdited)
			}
			if got.Release.ManualEntry != tc.manualEntry {
				t.Fatalf("expected ManualEntry=%v preserved, got %v", tc.manualEntry, got.Release.ManualEntry)
			}
			if aiCalls.Load() != 0 {
				t.Fatalf("expected 0 AI calls on early return, got %d", aiCalls.Load())
			}
			if emitCount.Load() == 0 {
				t.Fatalf("expected state:changed emitted when clearing Refining")
			}
		})
	}
}

func TestWave36StageTaskReleaseFastCrossHostLease(t *testing.T) {
	t.Run("PopulateWithContendingLeaseSkipsAIAndClearsRefining", func(t *testing.T) {
		cases := []struct {
			name       string
			acquireWon bool
			acquireErr error
		}{
			{name: "PeerHoldsLease", acquireWon: false, acquireErr: nil},
			{name: "LeaseRPCError", acquireWon: false, acquireErr: errors.New("sync lease rpc timeout")},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sched, st, emitCount := wave36NewThreadSafeScheduler(t)
				ctx := context.Background()

				aiSrv, aiCalls := wave36CountingMockAIServer(t, `{"verifyPoints":["duplicate ai should not run"]}`)
				if _, err := st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
					cur.PolishBaseURL = aiSrv.URL
					cur.PolishAPIKey = "test-key"
					cur.PolishModel = "mock-gpt"
					return nil
				}); err != nil {
					t.Fatalf("UpdateSettings: %v", err)
				}

				coord := newWave25LeaseCoord("host-fast-1")
				coord.acquireWon = tc.acquireWon
				coord.acquireErr = tc.acquireErr
				sched.SetSyncCoordinator(coord)

				now := time.Now().UTC()
				taskID := "task_w36_pop_lease_" + tc.name
				task := domain.Task{
					ID:         taskID,
					ExternalID: taskID,
					Title:      "Wave36 fast stage lease contention " + tc.name,
					Source:     domain.SourceLocal,
					Status:     domain.StatusDone,
					Summary:    "已完成接口联调并通过测试，准备发生产。",
					Release: &domain.ReleaseRecord{
						Stage:     domain.ReleaseStagePendingProd,
						Refining:  true,
						UpdatedAt: now,
					},
					CreatedAt: now,
					UpdatedAt: now,
				}
				if err := st.SaveTask(ctx, task); err != nil {
					t.Fatalf("SaveTask: %v", err)
				}

				sched.populateAndRefineReleaseManifestWithCtx(ctx, taskID)

				wantLease := "release_run:stage:" + store.ComputeTaskSyncKey(task)
				coord.mu.Lock()
				gotLease := coord.lastAcquire
				coord.mu.Unlock()
				if gotLease != wantLease {
					t.Fatalf("expected AcquireLease on %q, got %q", wantLease, gotLease)
				}
				if aiCalls.Load() != 0 {
					t.Fatalf("expected 0 AI extraction calls when lease is held by peer, got %d", aiCalls.Load())
				}

				got, err := st.GetTask(ctx, taskID)
				if err != nil || got == nil || got.Release == nil {
					t.Fatalf("GetTask: err=%v task=%+v", err, got)
				}
				if got.Release.Refining {
					t.Fatalf("expected Release.Refining=false when lease is not acquired")
				}
				if emitCount.Load() == 0 {
					t.Fatalf("expected state:changed emitted")
				}
			})
		}
	})

	t.Run("StageTaskReleaseFastEndToEndContendingLease", func(t *testing.T) {
		sched, st, _ := wave36NewThreadSafeScheduler(t)
		ctx := context.Background()

		aiSrv, aiCalls := wave36CountingMockAIServer(t, `{"verifyPoints":["should not run"]}`)
		if _, err := st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			cur.PolishBaseURL = aiSrv.URL
			cur.PolishAPIKey = "test-key"
			cur.PolishModel = "mock-gpt"
			return nil
		}); err != nil {
			t.Fatalf("UpdateSettings: %v", err)
		}

		coord := newWave25LeaseCoord("host-fast-e2e")
		coord.acquireWon = false
		sched.SetSyncCoordinator(coord)

		now := time.Now().UTC()
		taskID := "task_w36_fast_e2e_contend"
		task := domain.Task{
			ID:         taskID,
			ExternalID: taskID,
			Title:      "Wave36 StageTaskReleaseFast contending lease",
			Source:     domain.SourceLocal,
			Status:     domain.StatusDone,
			Summary:    "已完成需求开发并回归验证通过。",
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if err := st.SaveTask(ctx, task); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}

		if _, err := sched.StageTaskReleaseFast(ctx, taskID, domain.ReleaseStagePendingProd, "v3.6.0", "", false); err != nil {
			t.Fatalf("StageTaskReleaseFast: %v", err)
		}

		deadline := time.Now().Add(3 * time.Second)
		var got *domain.Task
		for time.Now().Before(deadline) {
			var gErr error
			got, gErr = st.GetTask(ctx, taskID)
			if gErr == nil && got != nil && got.Release != nil && !got.Release.Refining {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if got == nil || got.Release == nil || got.Release.Refining {
			t.Fatalf("expected background StageTaskReleaseFast to clear Refining=false on contending lease, got %+v", got)
		}
		wantLease := "release_run:stage:" + store.ComputeTaskSyncKey(task)
		coord.mu.Lock()
		gotLease := coord.lastAcquire
		coord.mu.Unlock()
		if gotLease != wantLease {
			t.Fatalf("expected AcquireLease on %q, got %q", wantLease, gotLease)
		}
		if aiCalls.Load() != 0 {
			t.Fatalf("expected 0 AI extraction calls under contending lease, got %d", aiCalls.Load())
		}
	})

	t.Run("PopulateWithWonLeaseRunsAIAndReleasesLease", func(t *testing.T) {
		sched, st, _ := wave36NewThreadSafeScheduler(t)
		ctx := context.Background()

		aiSrv, aiCalls := wave36CountingMockAIServer(t, `{"verifyPoints":["核对新接口返回"]}`)
		if _, err := st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			cur.PolishBaseURL = aiSrv.URL
			cur.PolishAPIKey = "test-key"
			cur.PolishModel = "mock-gpt"
			return nil
		}); err != nil {
			t.Fatalf("UpdateSettings: %v", err)
		}

		coord := newWave25LeaseCoord("host-fast-winner")
		coord.acquireWon = true
		sched.SetSyncCoordinator(coord)

		now := time.Now().UTC()
		taskID := "task_w36_pop_lease_won"
		task := domain.Task{
			ID:         taskID,
			ExternalID: taskID,
			Title:      "Wave36 fast stage lease winner",
			Source:     domain.SourceLocal,
			Status:     domain.StatusDone,
			Summary:    "已完成新接口开发，待发生产。",
			Release: &domain.ReleaseRecord{
				Stage:     domain.ReleaseStagePendingProd,
				Refining:  true,
				UpdatedAt: now,
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := st.SaveTask(ctx, task); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}

		sched.populateAndRefineReleaseManifestWithCtx(ctx, taskID)

		wantLease := "release_run:stage:" + store.ComputeTaskSyncKey(task)
		coord.mu.Lock()
		gotLease := coord.lastAcquire
		coord.mu.Unlock()
		if gotLease != wantLease {
			t.Fatalf("expected AcquireLease on %q, got %q", wantLease, gotLease)
		}
		if !coord.released.Load() {
			t.Fatalf("expected lease to be released via defer after refinement")
		}
		if aiCalls.Load() != 1 {
			t.Fatalf("expected 1 AI extraction call when lease won, got %d", aiCalls.Load())
		}
		got, err := st.GetTask(ctx, taskID)
		if err != nil || got == nil || got.Release == nil {
			t.Fatalf("GetTask: err=%v task=%+v", err, got)
		}
		if got.Release.Refining {
			t.Fatalf("expected Release.Refining=false after refinement completed")
		}
	})
}
