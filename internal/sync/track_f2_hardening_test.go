package sync

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestIsBackfillEligibleTaskStatusIncludesShelvedAndCancelled(t *testing.T) {
	wantTrue := []domain.TaskStatus{
		domain.StatusRunning,
		domain.StatusNeedsMe,
		domain.StatusReview,
		domain.StatusPaused,
		domain.StatusShelved,
		domain.StatusDone,
		domain.StatusFailed,
		domain.StatusCancelled,
	}
	for _, st := range wantTrue {
		if !isBackfillEligibleTaskStatus(st) {
			t.Errorf("isBackfillEligibleTaskStatus(%q) = false, want true", st)
		}
	}

	wantFalse := []domain.TaskStatus{
		domain.StatusInbox,
		domain.StatusQueued,
		domain.StatusArchived,
	}
	for _, st := range wantFalse {
		if isBackfillEligibleTaskStatus(st) {
			t.Errorf("isBackfillEligibleTaskStatus(%q) = true, want false", st)
		}
	}
}

func TestBackfillTaskBlobsShelvedOwnerAndScreenAndOversizedCooldown(t *testing.T) {
	ctx := context.Background()
	stA, engA, stB, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	now := time.Now().UTC()
	var clockMu sync.Mutex
	curNow := now
	engA.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	// Create a pre-existing shelved task on Host A with OwnerHostID == "" and local screen + steps.
	screenText := "$ git status\nOn branch shelved-feature\n"
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "task-shelved-backfill",
		SyncKey:    "local:shelved-backfill",
		Source:     domain.SourceLocal,
		Title:      "Shelved Task With Local Artifacts",
		Status:     domain.StatusShelved,
		StationID:  domain.StationCodex,
		LiveScreen: screenText,
		CreatedAt:  now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("SaveTask shelved: %v", err)
	}
	if _, err := stA.AppendStep(ctx, domain.StepEvent{
		TaskID: "task-shelved-backfill",
		RunID:  "run-s1",
		Kind:   "cmd",
		Title:  "Shelved checkpoint step",
		Raw:    "captured output",
	}); err != nil {
		t.Fatalf("AppendStep shelved: %v", err)
	}

	updated := engA.BackfillTaskBlobs(ctx)
	if updated != 1 {
		t.Fatalf("BackfillTaskBlobs updated = %d, want 1", updated)
	}

	gotA, err := stA.GetTask(ctx, "task-shelved-backfill")
	if err != nil {
		t.Fatalf("GetTask A: %v", err)
	}
	if gotA.OwnerHostID != engA.SelfHostID() || gotA.OwnerHostName == "" {
		t.Fatalf("expected shelved task OwnerHostID=%q, got id=%q name=%q", engA.SelfHostID(), gotA.OwnerHostID, gotA.OwnerHostName)
	}
	if gotA.ScreenBlobSHA256 == "" {
		t.Fatalf("expected shelved task ScreenBlobSHA256 populated")
	}
	if gotA.StepsBlobSHA256 == "" {
		t.Fatalf("expected shelved task StepsBlobSHA256 populated")
	}

	// Flush & pull to Host B to verify cross-device distribution of shelved task owner & blobs.
	if err := engA.FlushPendingOps(ctx); err != nil {
		t.Fatalf("engA.FlushPendingOps: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce: %v", err)
	}
	tasksB, err := stB.ListTasksLight(ctx)
	if err != nil {
		t.Fatalf("ListTasksLight B: %v", err)
	}
	var gotB *domain.Task
	for i := range tasksB {
		if tasksB[i].SyncKey == "local:shelved-backfill" {
			gotB = &tasksB[i]
			break
		}
	}
	if gotB == nil {
		t.Fatalf("shelved task did not sync to Host B")
	}
	if gotB.OwnerHostID != engA.SelfHostID() || gotB.ScreenBlobSHA256 != gotA.ScreenBlobSHA256 || gotB.StepsBlobSHA256 != gotA.StepsBlobSHA256 {
		t.Fatalf("Host B shelved task mismatch: owner=%q screen=%q steps=%q", gotB.OwnerHostID, gotB.ScreenBlobSHA256, gotB.StepsBlobSHA256)
	}

	// Verify oversized negative backoff cooldown TTL (1h).
	engA.markOversizedBackfillSkip("screen:huge-task")
	if !engA.shouldSkipOversizedBackfill("screen:huge-task") {
		t.Fatalf("expected oversized key skipped within 1h TTL")
	}
	clockMu.Lock()
	curNow = curNow.Add(59 * time.Minute)
	clockMu.Unlock()
	if !engA.shouldSkipOversizedBackfill("screen:huge-task") {
		t.Fatalf("expected oversized key still skipped at 59m")
	}
	clockMu.Lock()
	curNow = curNow.Add(2 * time.Minute)
	clockMu.Unlock()
	if engA.shouldSkipOversizedBackfill("screen:huge-task") {
		t.Fatalf("expected oversized key eligible again after 1h TTL")
	}
}

func TestHandoffTaskToLocalUsesCanonicalTaskWorktreePath(t *testing.T) {
	ctx := context.Background()
	stA, engA, stB, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	tmp := t.TempDir()
	originDir := filepath.Join(tmp, "origin.git")
	repoA := filepath.Join(tmp, "repoA")
	repoB := filepath.Join(tmp, "repoB")

	if _, err := runGit(ctx, tmp, "init", "--bare", originDir); err != nil {
		t.Skipf("git not available: %v", err)
	}
	if _, err := runGit(ctx, tmp, "clone", originDir, repoA); err != nil {
		t.Fatalf("git clone A: %v", err)
	}
	_, _ = runGit(ctx, repoA, "config", "user.email", "a@starhelm.dev")
	_, _ = runGit(ctx, repoA, "config", "user.name", "Host A")
	_, _ = runGit(ctx, repoA, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoA, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = runGit(ctx, repoA, "add", ".")
	if _, err := runGit(ctx, repoA, "commit", "-m", "initial"); err != nil {
		t.Fatalf("git commit: %v", err)
	}
	if _, err := runGit(ctx, repoA, "push", "-u", "origin", "main"); err != nil {
		t.Fatalf("git push: %v", err)
	}
	if _, err := runGit(ctx, tmp, "clone", originDir, repoB); err != nil {
		t.Fatalf("git clone B: %v", err)
	}

	// Host A makes uncommitted tracked + untracked changes and uploads delta.
	if err := os.WriteFile(filepath.Join(repoA, "main.go"), []byte("package main\n// handoff edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoA, "extra.txt"), []byte("untracked handoff payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	blobHash, baseSHA, canonicalID, err := engA.UploadWorkspaceDelta(ctx, repoA)
	if err != nil {
		t.Fatalf("UploadWorkspaceDelta: %v", err)
	}

	taskID := "task/handoff:canonical-1"
	now := time.Now().UTC()
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        taskID,
		SyncKey:   "local:handoff-canonical-1",
		Source:    domain.SourceLocal,
		Title:     "Canonical Worktree Handoff",
		Status:    domain.StatusPaused,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}
	if err := engA.PublishTaskRun(ctx, domain.TaskRunProjection{
		RunID:           "run-a-canonical",
		SyncKey:         "local:handoff-canonical-1",
		Status:          domain.StatusPaused,
		RepoCanonicalID: canonicalID,
		RepoName:        "repoA",
		BaseCommitSHA:   baseSHA,
		DeltaBlobSHA256: blobHash,
		HandoffContext:  "continue from canonical worktree",
	}); err != nil {
		t.Fatalf("PublishTaskRun: %v", err)
	}
	if err := engA.FlushPendingOps(ctx); err != nil {
		t.Fatalf("FlushPendingOps A: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("SyncOnce B: %v", err)
	}

	// Locate task ID on Host B and configure repoB mapping.
	tasksB, err := stB.ListTasksLight(ctx)
	if err != nil {
		t.Fatalf("ListTasksLight B: %v", err)
	}
	var bTaskID string
	for _, tk := range tasksB {
		if tk.SyncKey == "local:handoff-canonical-1" {
			bTaskID = tk.ID
			break
		}
	}
	if bTaskID == "" {
		t.Fatalf("task did not sync to Host B")
	}
	if err := stB.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: canonicalID,
		RepoName:        "repoB",
		LocalPath:       repoB,
		WIPBranchMode:   domain.WIPModeOff,
		UpdatedAt:       now,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping B: %v", err)
	}

	// Seed a stale directory at the canonical path to verify clean removal/pruning before worktree creation.
	wantWT := filepath.Join(stB.RootDir(), "tasks", sanitizeTaskDirName(bTaskID), "worktree")
	if err := os.MkdirAll(wantWT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wantWT, "stale.tmp"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	wtPath, hCtx, err := engB.HandoffTaskToLocal(ctx, bTaskID)
	if err != nil {
		t.Fatalf("HandoffTaskToLocal: %v", err)
	}
	if filepath.Clean(wtPath) != filepath.Clean(wantWT) {
		t.Fatalf("HandoffTaskToLocal worktreePath = %q, want canonical %q", wtPath, wantWT)
	}
	if hCtx != "continue from canonical worktree" {
		t.Fatalf("unexpected handoffCtx: %q", hCtx)
	}
	if _, err := os.Stat(filepath.Join(wtPath, "stale.tmp")); !os.IsNotExist(err) {
		t.Fatalf("expected stale.tmp removed from canonical worktree")
	}
	if mainBytes, err := os.ReadFile(filepath.Join(wtPath, "main.go")); err != nil || !bytes.Contains(mainBytes, []byte("handoff edit")) {
		t.Fatalf("expected tracked diff restored in canonical worktree: err=%v content=%q", err, string(mainBytes))
	}
	if extraBytes, err := os.ReadFile(filepath.Join(wtPath, "extra.txt")); err != nil || string(extraBytes) != "untracked handoff payload" {
		t.Fatalf("expected untracked file restored in canonical worktree: err=%v content=%q", err, string(extraBytes))
	}

	updatedTask, err := stB.GetTask(ctx, bTaskID)
	if err != nil {
		t.Fatalf("GetTask B: %v", err)
	}
	if filepath.Clean(updatedTask.WorkspacePath) != filepath.Clean(wantWT) {
		t.Fatalf("persisted WorkspacePath = %q, want %q", updatedTask.WorkspacePath, wantWT)
	}
	if filepath.Clean(updatedTask.RepoPath) != filepath.Clean(repoB) {
		t.Fatalf("persisted RepoPath = %q, want %q", updatedTask.RepoPath, repoB)
	}
	if !updatedTask.UseWorktree {
		t.Fatalf("expected persisted UseWorktree = true")
	}
}

func TestEngineStatusMemoizesPendingOpsAndRepoMappingsByMutationSeq(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var hlcSeq int64
	st.SetSyncRecorder("host-memo", func() string {
		hlcSeq++
		return "0000017000000000-0001-host-memo"
	})
	eng := NewEngine(EngineOptions{Store: st})

	// Initial Status populates cache.
	s1 := eng.Status(ctx)
	if s1.PendingOps != 0 || len(s1.RepoMappings) != 0 {
		t.Fatalf("unexpected initial status: pending=%d mappings=%d", s1.PendingOps, len(s1.RepoMappings))
	}
	eng.statusCacheMu.Lock()
	cachedSeq1 := eng.statusCacheMutationSeq
	valid1 := eng.statusCacheValid
	eng.statusCacheMu.Unlock()
	if !valid1 || cachedSeq1 != st.MutationSeq() {
		t.Fatalf("expected status cache valid at MutationSeq=%d, got valid=%v seq=%d", st.MutationSeq(), valid1, cachedSeq1)
	}

	// Upserting a repo mapping must bump MutationSeq and refresh Status().
	if err := st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: "git:repo-memo",
		RepoName:        "repo-memo",
		LocalPath:       "/tmp/repo-memo",
		WIPBranchMode:   domain.WIPModeOff,
		UpdatedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}
	s2 := eng.Status(ctx)
	if len(s2.RepoMappings) != 1 || s2.RepoMappings[0].RepoCanonicalID != "git:repo-memo" {
		t.Fatalf("expected refreshed RepoMappings after upsert, got %+v", s2.RepoMappings)
	}

	// Mutating returned slice must not corrupt engine's memoized slice.
	s2.RepoMappings[0].RepoName = "mutated-by-caller"
	s2Again := eng.Status(ctx)
	if len(s2Again.RepoMappings) != 1 || s2Again.RepoMappings[0].RepoName != "repo-memo" {
		t.Fatalf("caller mutation leaked into memoized cache: %+v", s2Again.RepoMappings)
	}

	// Creating a task emits pending ops -> Status reflects >0; MarkSyncOpsUploaded bumps MutationSeq -> Status reflects 0.
	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-memo", SyncKey: "local:t-memo", Source: domain.SourceLocal,
		Title: "Memo Task", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	s3 := eng.Status(ctx)
	if s3.PendingOps == 0 {
		t.Fatalf("expected PendingOps > 0 after SaveTask")
	}
	ops, err := st.ListPendingSyncOps(ctx, 100)
	if err != nil || len(ops) == 0 {
		t.Fatalf("ListPendingSyncOps: len=%d err=%v", len(ops), err)
	}
	ids := make([]string, 0, len(ops))
	for _, op := range ops {
		ids = append(ids, op.OpID)
	}
	if err := st.MarkSyncOpsUploaded(ctx, ids); err != nil {
		t.Fatalf("MarkSyncOpsUploaded: %v", err)
	}
	s4 := eng.Status(ctx)
	if s4.PendingOps != 0 {
		t.Fatalf("expected PendingOps == 0 after MarkSyncOpsUploaded, got %d", s4.PendingOps)
	}

	// Deleting repo mapping must also bump MutationSeq and refresh Status().
	if err := st.DeleteLocalRepoMapping(ctx, "git:repo-memo"); err != nil {
		t.Fatalf("DeleteLocalRepoMapping: %v", err)
	}
	s5 := eng.Status(ctx)
	if len(s5.RepoMappings) != 0 {
		t.Fatalf("expected 0 RepoMappings after delete, got %+v", s5.RepoMappings)
	}
}
