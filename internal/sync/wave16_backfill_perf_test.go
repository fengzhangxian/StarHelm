package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave16BackfillTaskBlobsBatchedAndNegProbeMemoization(t *testing.T) {
	ctx := context.Background()
	stA, engA, _, _, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	now := time.Now().UTC().Truncate(time.Millisecond)
	missingMediaPath := filepath.Join(t.TempDir(), "does-not-exist-yet.png")

	// 1. Task with no screen, no steps, no runtime, and missing local media file -> negative probe!
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "t-neg-probe",
		SyncKey:   "local:t-neg-probe",
		Source:    domain.SourceLocal,
		Title:     "Nothing To Backfill",
		Status:    domain.StatusDone,
		StationID: domain.StationCodex,
		SourceMedia: []domain.SourceMedia{
			{ID: "sm-miss", Name: "missing.png", Kind: "image", LocalPath: missingMediaPath},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask neg: %v", err)
	}

	// 2. Task with local runtime artifact only (no screen/steps/media) -> batched runtime query stamps owner!
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "t-rt-owner",
		SyncKey:   "local:t-rt-owner",
		Source:    domain.SourceLocal,
		Title:     "Runtime Owner Only",
		Status:    domain.StatusReview,
		StationID: domain.StationCodex,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask rt: %v", err)
	}
	if err := stA.SaveTaskLocalRuntime(ctx, domain.TaskLocalRuntime{
		TaskID:        "t-rt-owner",
		WorkspacePath: `D:\work\rt-owner`,
	}); err != nil {
		t.Fatalf("SaveTaskLocalRuntime: %v", err)
	}

	// First cycle: stamps owner on t-rt-owner and memoizes t-neg-probe as negative probe.
	updated := engA.BackfillTaskBlobs(ctx)
	if updated != 1 {
		t.Fatalf("first BackfillTaskBlobs updated = %d, want 1", updated)
	}
	gotRT, err := stA.GetTask(ctx, "t-rt-owner")
	if err != nil || gotRT == nil {
		t.Fatalf("GetTask t-rt-owner: %v", err)
	}
	if gotRT.OwnerHostID != engA.SelfHostID() {
		t.Fatalf("expected t-rt-owner OwnerHostID=%q, got %q", engA.SelfHostID(), gotRT.OwnerHostID)
	}

	savedNeg, err := stA.GetTaskMeta(ctx, "t-neg-probe")
	if err != nil || savedNeg == nil {
		t.Fatalf("GetTaskMeta t-neg-probe: %v", err)
	}
	engA.mu.RLock()
	memoUpd, hasNeg := engA.backfillNegProbe["t-neg-probe"]
	engA.mu.RUnlock()
	if !hasNeg || memoUpd != savedNeg.UpdatedAt.UnixNano() {
		t.Fatalf("expected t-neg-probe memoized at %d, got ok=%v val=%d", savedNeg.UpdatedAt.UnixNano(), hasNeg, memoUpd)
	}

	// Create the missing media file on disk WITHOUT changing t-neg-probe.UpdatedAt:
	// memoized negative probe skips it in O(1) without os.Stat.
	if err := os.WriteFile(missingMediaPath, []byte("PNG-BYTES-LATER"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if u2 := engA.BackfillTaskBlobs(ctx); u2 != 0 {
		t.Fatalf("expected unchanged memoized task skipped (updated=0), got %d", u2)
	}

	// Touch t-neg-probe.UpdatedAt via UpdateTask -> invalidates negative probe and backfills the media file!
	if _, err := stA.UpdateTask(ctx, "t-neg-probe", func(cur *domain.Task) (bool, error) {
		cur.Title = "Now Updated With Media"
		cur.UpdatedAt = now.Add(time.Second)
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	if u3 := engA.BackfillTaskBlobs(ctx); u3 != 1 {
		t.Fatalf("expected updated task re-probed and backfilled (updated=1), got %d", u3)
	}
	gotNeg, err := stA.GetTask(ctx, "t-neg-probe")
	if err != nil || gotNeg == nil || len(gotNeg.SourceMedia) != 1 || gotNeg.SourceMedia[0].BlobSHA256 == "" {
		t.Fatalf("expected SourceMedia.BlobSHA256 backfilled after UpdatedAt change: %+v", gotNeg)
	}
}
