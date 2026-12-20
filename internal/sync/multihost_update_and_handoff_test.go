package sync

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestSetSelfUpdateProgressPublishesProfileEnc(t *testing.T) {
	ctx := context.Background()
	_, engA, _, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	engA.SetSelfUpdateProgress("downloading", "v0.1.224", "", 65)

	// Wait briefly for async profile.enc publish, then let Host B pull it.
	var peerA *domain.SyncPeerProfile
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := engB.SyncOnce(ctx); err != nil {
			t.Fatalf("engB.SyncOnce: %v", err)
		}
		st := engB.Status(ctx)
		for i := range st.Peers {
			if st.Peers[i].HostID == engA.SelfHostID() && st.Peers[i].UpdateState == "downloading" {
				cp := st.Peers[i]
				peerA = &cp
				break
			}
		}
		if peerA != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if peerA == nil {
		t.Fatalf("expected Host B to observe Host A downloading progress via profile.enc")
	}
	if peerA.UpdateProgress != 65 || peerA.UpdateTargetVersion != "v0.1.224" || peerA.UpdateUpdatedAt.IsZero() {
		t.Fatalf("unexpected peerA update profile: %+v", *peerA)
	}

	// Transition to failed with error message and verify update propagates.
	engA.SetSelfUpdateProgress("failed", "v0.1.224", "checksum mismatch", 100)
	peerA = nil
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = engB.SyncOnce(ctx)
		st := engB.Status(ctx)
		for i := range st.Peers {
			if st.Peers[i].HostID == engA.SelfHostID() && st.Peers[i].UpdateState == "failed" {
				cp := st.Peers[i]
				peerA = &cp
				break
			}
		}
		if peerA != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if peerA == nil || peerA.UpdateError != "checksum mismatch" || peerA.UpdateProgress != 100 {
		t.Fatalf("expected Host B to observe Host A failed update state, got %+v", peerA)
	}
}

func TestSendRemoteUpdateCommandDeliveryFilteringExpiryAndAntiReplay(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var received []domain.RemoteUpdateCommand
	gotCh := make(chan domain.RemoteUpdateCommand, 4)

	_, engA, stB, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, func(o *EngineOptions) {
		o.OnRemoteUpdateCommand = func(_ context.Context, cmd domain.RemoteUpdateCommand) {
			mu.Lock()
			received = append(received, cmd)
			mu.Unlock()
			gotCh <- cmd
		}
	})

	// 1. Valid command from Host A -> Host B.
	cmd, err := engA.SendRemoteUpdateCommand(ctx, engB.SelfHostID(), "v0.1.225", true)
	if err != nil {
		t.Fatalf("SendRemoteUpdateCommand: %v", err)
	}
	if cmd.RequestID == "" || cmd.TargetHostID != engB.SelfHostID() || cmd.TargetVersion != "v0.1.225" || !cmd.Force {
		t.Fatalf("unexpected RemoteUpdateCommand: %+v", cmd)
	}
	if ttl := cmd.ExpiresAt.Sub(cmd.RequestedAt); ttl < 14*time.Minute || ttl > 16*time.Minute {
		t.Fatalf("expected ~15m TTL, got %v", ttl)
	}

	// Ensure flushed (SendRemoteUpdateCommand also triggers async flush) and pull on Host B.
	if err := engA.FlushPendingOps(ctx); err != nil {
		t.Fatalf("engA.FlushPendingOps: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce: %v", err)
	}

	select {
	case got := <-gotCh:
		if got.RequestID != cmd.RequestID || got.TargetVersion != "v0.1.225" || !got.Force {
			t.Fatalf("received unexpected cmd: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for OnRemoteUpdateCommand callback")
	}

	// Verify anti-replay key recorded in writeback_ledger.
	hasKey, err := stB.HasWritebackKey(ctx, "self_update:"+cmd.RequestID)
	if err != nil || !hasKey {
		t.Fatalf("expected writeback key self_update:%s recorded, has=%v err=%v", cmd.RequestID, hasKey, err)
	}

	// 2. Anti-replay: re-delivering the exact same RequestID with a newer HLC must NOT re-trigger callback.
	rawSame, _ := json.Marshal(cmd)
	replayOp := domain.SyncOp{
		OpID:       "replay-op-1",
		HLC:        engA.clock.Next(),
		HostID:     engA.SelfHostID(),
		EntityType: "host_cmd",
		EntityKey:  engB.SelfHostID(),
		Field:      "remote_update",
		OpKind:     "set",
		ValueJSON:  string(rawSame),
		CreatedAt:  time.Now().UTC(),
	}
	if _, err := engB.IngestHotOps(ctx, []domain.SyncOp{replayOp}); err != nil {
		t.Fatalf("IngestHotOps replay: %v", err)
	}

	// 3. Command targeting a different host must NOT trigger Host B.
	if _, err := engA.SendRemoteUpdateCommand(ctx, "other-host-999", "v0.1.226", false); err != nil {
		t.Fatalf("SendRemoteUpdateCommand other host: %v", err)
	}
	_ = engA.FlushPendingOps(ctx)
	_ = engB.SyncOnce(ctx)

	// 4. Expired command targeting Host B must NOT trigger Host B.
	expiredCmd := domain.RemoteUpdateCommand{
		RequestID:     "upd-expired-1",
		TargetHostID:  engB.SelfHostID(),
		TargetVersion: "v0.1.227",
		RequestedAt:   time.Now().UTC().Add(-30 * time.Minute),
		ExpiresAt:     time.Now().UTC().Add(-5 * time.Minute),
	}
	rawExp, _ := json.Marshal(expiredCmd)
	expiredOp := domain.SyncOp{
		OpID:       "expired-op-1",
		HLC:        engA.clock.Next(),
		HostID:     engA.SelfHostID(),
		EntityType: "host_cmd",
		EntityKey:  engB.SelfHostID(),
		Field:      "remote_update",
		OpKind:     "set",
		ValueJSON:  string(rawExp),
		CreatedAt:  time.Now().UTC(),
	}
	if _, err := engB.IngestHotOps(ctx, []domain.SyncOp{expiredOp}); err != nil {
		t.Fatalf("IngestHotOps expired: %v", err)
	}

	// Give any stray goroutines a short window to fire; count MUST stay 1.
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	count := len(received)
	mu.Unlock()
	if count != 1 {
		t.Fatalf("expected exactly 1 OnRemoteUpdateCommand invocation, got %d", count)
	}
}

func TestHandoffTaskToLocalQuickPullsAndResetsZombieStates(t *testing.T) {
	ctx := context.Background()
	stA, engA, stB, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	now := time.Now().UTC().Truncate(time.Second)
	cases := []struct {
		extID       string
		initStatus  domain.TaskStatus
		wantStatus  domain.TaskStatus
		expectReset bool
	}{
		{extID: "YX-ZOMBIE-RUN", initStatus: domain.StatusRunning, wantStatus: domain.StatusPaused, expectReset: true},
		{extID: "YX-ZOMBIE-NEEDS", initStatus: domain.StatusNeedsMe, wantStatus: domain.StatusPaused, expectReset: true},
		{extID: "YX-ZOMBIE-QUEUE", initStatus: domain.StatusQueued, wantStatus: domain.StatusPaused, expectReset: true},
		{extID: "YX-REVIEW-KEEP", initStatus: domain.StatusReview, wantStatus: domain.StatusReview, expectReset: false},
	}

	for _, tc := range cases {
		needsSince := now.Add(-2 * time.Minute)
		task := domain.Task{
			ID:           "a-" + strings.ToLower(tc.extID),
			Source:       domain.SourceYunxiao,
			SourceOrgID:  "org1",
			ExternalID:   tc.extID,
			Title:        "Handoff " + tc.extID,
			Status:       tc.initStatus,
			OwnerHostID:  engA.SelfHostID(),
			TargetHostID: engA.SelfHostID(),
			ActiveRunID:  "run-" + tc.extID,
			NeedsMeSince: &needsSince,
			Stalled:      true,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := stA.SaveTask(ctx, task); err != nil {
			t.Fatalf("SaveTask %s: %v", tc.extID, err)
		}
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce #1: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce #1: %v", err)
	}

	// Host A publishes a fresh HandoffContext WITHOUT Host B running SyncOnce manually first;
	// HandoffTaskToLocal must quick-pull it (2s best-effort) before reading task/runs.
	if _, err := stA.UpdateTask(ctx, "a-yx-zombie-run", func(cur *domain.Task) (bool, error) {
		cur.HandoffContext = "fresh-handoff-notes-from-host-a"
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask A handoff context: %v", err)
	}
	if err := engA.FlushPendingOps(ctx); err != nil {
		t.Fatalf("engA.FlushPendingOps: %v", err)
	}

	for _, tc := range cases {
		syncKey := "yunxiao:org1:" + tc.extID
		bTaskID, err := stB.ResolveTaskIDBySyncKey(ctx, syncKey)
		if err != nil || bTaskID == "" {
			t.Fatalf("ResolveTaskIDBySyncKey %s: id=%q err=%v", syncKey, bTaskID, err)
		}
		// Seed local zombie runtime markers on Host B as well to verify HandoffTaskToLocal clears them.
		if tc.expectReset {
			needsSince := now.Add(-time.Minute)
			_, _ = stB.UpdateTask(store.WithWriteOrigin(ctx, store.OriginRemoteSync), bTaskID, func(cur *domain.Task) (bool, error) {
				cur.ActiveRunID = "stale-run-" + tc.extID
				cur.NeedsMeSince = &needsSince
				cur.Stalled = true
				return true, nil
			})
		}

		_, handoffCtx, err := engB.HandoffTaskToLocal(ctx, bTaskID)
		if err != nil {
			t.Fatalf("HandoffTaskToLocal %s: %v", tc.extID, err)
		}
		if tc.extID == "YX-ZOMBIE-RUN" && handoffCtx != "fresh-handoff-notes-from-host-a" {
			t.Fatalf("expected HandoffTaskToLocal quick-pull to fetch fresh HandoffContext, got %q", handoffCtx)
		}

		gotB, err := stB.GetTask(ctx, bTaskID)
		if err != nil || gotB == nil {
			t.Fatalf("GetTask %s: %v", bTaskID, err)
		}
		if gotB.OwnerHostID != engB.SelfHostID() || gotB.TargetHostID != engB.SelfHostID() {
			t.Fatalf("expected ownership transferred to Host B, got owner=%q target=%q", gotB.OwnerHostID, gotB.TargetHostID)
		}
		if gotB.Status != tc.wantStatus {
			t.Fatalf("case %s: expected status=%s, got %s", tc.extID, tc.wantStatus, gotB.Status)
		}
		if tc.expectReset {
			if gotB.ActiveRunID != "" || gotB.NeedsMeSince != nil || gotB.Stalled {
				t.Fatalf("case %s: expected zombie fields cleared, got activeRun=%q needsMe=%v stalled=%v",
					tc.extID, gotB.ActiveRunID, gotB.NeedsMeSince, gotB.Stalled)
			}
		}
	}
}

func TestPublishProfileNowFlushesRestartingSynchronouslyAndRespectsContext(t *testing.T) {
	ctx := context.Background()
	_, engA, _, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	// 1. Synchronous flush immediately persists "restarting" to profile.enc without waiting on async goroutines.
	engA.SetSelfUpdateProgressState("restarting", "v0.1.225", "", 100)
	if err := engA.PublishProfileNow(ctx); err != nil {
		t.Fatalf("PublishProfileNow: %v", err)
	}

	// Single immediate SyncOnce on Host B must already see "restarting".
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce: %v", err)
	}
	st := engB.Status(ctx)
	var peerA *domain.SyncPeerProfile
	for i := range st.Peers {
		if st.Peers[i].HostID == engA.SelfHostID() {
			cp := st.Peers[i]
			peerA = &cp
			break
		}
	}
	if peerA == nil || peerA.UpdateState != "restarting" || peerA.UpdateProgress != 100 || peerA.UpdateTargetVersion != "v0.1.225" {
		t.Fatalf("expected Host B to immediately observe restarting profile, got %+v", peerA)
	}

	// 2. When another publish holds profilePublishSem, PublishProfileNow respects ctx timeout instead of blocking indefinitely.
	engA.profilePublishSem <- struct{}{}
	defer func() { <-engA.profilePublishSem }()

	shortCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := engA.PublishProfileNow(shortCtx)
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("expected deadline exceeded while profilePublishSem is held, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("PublishProfileNow did not respect ctx timeout promptly: elapsed=%v", elapsed)
	}
}
