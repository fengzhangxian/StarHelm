package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestApplyRemoteAutomationOpTxClearsRepoPathWhenRepoCanonicalIDChanges(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	initial := domain.AutomationRule{
		ID:              "auto-1",
		SyncKey:         "auto:auto-1",
		Name:            "Nightly Check",
		Enabled:         true,
		IsCodeTask:      true,
		RepoCanonicalID: "git:repo-alpha",
		RepoPath:        `D:\local\repo-alpha`,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := st.SaveAutomation(ctx, initial); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	// 1. Remote update with SAME RepoCanonicalID (different casing) preserves local RepoPath.
	sameRepo := initial
	sameRepo.Name = "Nightly Check v2"
	sameRepo.RepoCanonicalID = "GIT:REPO-ALPHA"
	sameRepo.RepoPath = `C:\remote\different-machine\alpha`
	rawSame, _ := json.Marshal(sameRepo)
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{{
		OpID:       "op-auto-1",
		HLC:        "0000018000000001-0001-hostA",
		HostID:     "hostA",
		EntityType: "automation",
		EntityKey:  "auto:auto-1",
		Field:      "rule",
		OpKind:     "set",
		ValueJSON:  string(rawSame),
		CreatedAt:  now,
	}}); err != nil {
		t.Fatalf("ApplyRemoteSyncOps same repo: %v", err)
	}
	got1, err := st.GetAutomation(ctx, "auto-1")
	if err != nil {
		t.Fatalf("GetAutomation 1: %v", err)
	}
	if got1.RepoPath != `D:\local\repo-alpha` {
		t.Fatalf("expected prev local RepoPath preserved for same RepoCanonicalID, got %q", got1.RepoPath)
	}

	// 2. Remote update changing RepoCanonicalID to repo-beta must clear local RepoPath.
	changedRepo := sameRepo
	changedRepo.RepoCanonicalID = "git:repo-beta"
	changedRepo.RepoPath = `C:\remote\different-machine\beta`
	rawChanged, _ := json.Marshal(changedRepo)
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{{
		OpID:       "op-auto-2",
		HLC:        "0000018000000002-0001-hostA",
		HostID:     "hostA",
		EntityType: "automation",
		EntityKey:  "auto:auto-1",
		Field:      "rule",
		OpKind:     "set",
		ValueJSON:  string(rawChanged),
		CreatedAt:  now,
	}}); err != nil {
		t.Fatalf("ApplyRemoteSyncOps changed repo: %v", err)
	}
	got2, err := st.GetAutomation(ctx, "auto-1")
	if err != nil {
		t.Fatalf("GetAutomation 2: %v", err)
	}
	if got2.RepoPath != "" {
		t.Fatalf("expected RepoPath cleared when RepoCanonicalID changed, got %q", got2.RepoPath)
	}
	if got2.RepoCanonicalID != "git:repo-beta" {
		t.Fatalf("expected RepoCanonicalID=git:repo-beta, got %q", got2.RepoCanonicalID)
	}

	// 3. Re-seed local RepoPath on repo-beta, then remote switches IsCodeTask to false -> RepoPath cleared.
	got2.RepoPath = `D:\local\repo-beta`
	if err := st.SaveAutomation(ctx, *got2); err != nil {
		t.Fatalf("SaveAutomation beta: %v", err)
	}
	nonCode := *got2
	nonCode.IsCodeTask = false
	rawNonCode, _ := json.Marshal(nonCode)
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{{
		OpID:       "op-auto-3",
		HLC:        "0000018000000003-0001-hostA",
		HostID:     "hostA",
		EntityType: "automation",
		EntityKey:  "auto:auto-1",
		Field:      "rule",
		OpKind:     "set",
		ValueJSON:  string(rawNonCode),
		CreatedAt:  now,
	}}); err != nil {
		t.Fatalf("ApplyRemoteSyncOps non-code: %v", err)
	}
	got3, err := st.GetAutomation(ctx, "auto-1")
	if err != nil {
		t.Fatalf("GetAutomation 3: %v", err)
	}
	if got3.RepoPath != "" {
		t.Fatalf("expected RepoPath cleared when IsCodeTask=false, got %q", got3.RepoPath)
	}
}

func TestApplyRemoteTaskOpTxOwnerHostIDStealSetsTerminatedTaskID(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	st.SetSyncRecorder("host-B", func() string {
		return "0000017000000001-0001-host-B"
	})

	now := time.Now().UTC()
	save := func(id string, status domain.TaskStatus) {
		t.Helper()
		if err := st.SaveTask(ctx, domain.Task{
			ID:          id,
			SyncKey:     "local:" + id,
			Source:      domain.SourceLocal,
			Title:       "Task " + id,
			Status:      status,
			OwnerHostID: "host-B",
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			t.Fatalf("SaveTask %s: %v", id, err)
		}
	}

	save("t-run", domain.StatusRunning)
	save("t-needs", domain.StatusNeedsMe)
	save("t-queued", domain.StatusQueued)
	save("t-paused", domain.StatusPaused)
	save("t-same-owner", domain.StatusRunning)

	valHostA, _ := json.Marshal("host-A")
	valHostB, _ := json.Marshal("host-B")
	ops := []domain.SyncOp{
		{OpID: "op-steal-1", HLC: "0000019000000001-0001-host-A", HostID: "host-A", EntityType: "task", EntityKey: "local:t-run", Field: "owner_host_id", OpKind: "set", ValueJSON: string(valHostA), CreatedAt: now},
		{OpID: "op-steal-2", HLC: "0000019000000002-0001-host-A", HostID: "host-A", EntityType: "task", EntityKey: "local:t-needs", Field: "owner_host_id", OpKind: "set", ValueJSON: string(valHostA), CreatedAt: now},
		{OpID: "op-steal-3", HLC: "0000019000000003-0001-host-A", HostID: "host-A", EntityType: "task", EntityKey: "local:t-queued", Field: "owner_host_id", OpKind: "set", ValueJSON: string(valHostA), CreatedAt: now},
		{OpID: "op-steal-4", HLC: "0000019000000004-0001-host-A", HostID: "host-A", EntityType: "task", EntityKey: "local:t-paused", Field: "owner_host_id", OpKind: "set", ValueJSON: string(valHostA), CreatedAt: now},
		{OpID: "op-same-5", HLC: "0000019000000005-0001-host-A", HostID: "host-A", EntityType: "task", EntityKey: "local:t-same-owner", Field: "owner_host_id", OpKind: "set", ValueJSON: string(valHostB), CreatedAt: now},
	}

	summary, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, ops)
	if err != nil {
		t.Fatalf("ApplyRemoteSyncOps: %v", err)
	}
	gotTerm := make(map[string]bool, len(summary.TerminatedTaskIDs))
	for _, id := range summary.TerminatedTaskIDs {
		gotTerm[id] = true
	}
	for _, want := range []string{"t-run", "t-needs", "t-queued"} {
		if !gotTerm[want] {
			t.Errorf("expected %q in TerminatedTaskIDs, got %v", want, summary.TerminatedTaskIDs)
		}
	}
	for _, notWant := range []string{"t-paused", "t-same-owner"} {
		if gotTerm[notWant] {
			t.Errorf("did NOT expect %q in TerminatedTaskIDs, got %v", notWant, summary.TerminatedTaskIDs)
		}
	}
}

func TestForceReplaceTaskStepsFromSyncReplacesExistingAndUpdatesFTS5(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	var hlcSeq int64
	st.SetSyncRecorder("host-steps", func() string {
		hlcSeq++
		return fmt.Sprintf("%016d-%04d-host-steps", 1700000000000+hlcSeq, 1)
	})

	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-force-steps", SyncKey: "local:t-force-steps", Source: domain.SourceLocal,
		Title: "Force Replace Steps Task", Status: domain.StatusReview, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// Seed initial steps.
	if err := st.ReplaceTaskStepsFromSync(ctx, "t-force-steps", []domain.StepEvent{
		{RunID: "r1", Kind: "cmd", Title: "Initial step", Raw: "unique_old_marker_xyz123"},
	}); err != nil {
		t.Fatalf("ReplaceTaskStepsFromSync: %v", err)
	}

	pendingBefore, _ := st.CountPendingSyncOps(ctx)
	mutBefore := st.MutationSeq()

	// Force-replace with new steps even though existing > 0.
	newSteps := []domain.StepEvent{
		{RunID: "r2", Kind: "cmd", Title: "Updated build step", Raw: "unique_new_marker_abc789"},
		{RunID: "r2", Kind: "summary", Title: "Updated summary", Raw: "completed cleanly"},
	}
	if err := st.ForceReplaceTaskStepsFromSync(ctx, "t-force-steps", newSteps); err != nil {
		t.Fatalf("ForceReplaceTaskStepsFromSync: %v", err)
	}

	if st.MutationSeq() <= mutBefore {
		t.Fatalf("expected MutationSeq to advance after ForceReplaceTaskStepsFromSync")
	}
	pendingAfter, _ := st.CountPendingSyncOps(ctx)
	if pendingAfter != pendingBefore {
		t.Fatalf("ForceReplaceTaskStepsFromSync must not emit sync_ops: before=%d after=%d", pendingBefore, pendingAfter)
	}

	got, err := st.ListSteps(ctx, "t-force-steps", 20)
	if err != nil {
		t.Fatalf("ListSteps: %v", err)
	}
	if len(got) != 2 || got[0].Title != "Updated build step" || got[1].Title != "Updated summary" {
		t.Fatalf("unexpected steps after ForceReplaceTaskStepsFromSync: %+v", got)
	}

	// Verify FTS5 index reflects replacement cleanly.
	hitsOld, err := st.SearchTaskLogs(ctx, "unique_old_marker_xyz123", 10)
	if err != nil {
		t.Fatalf("SearchTaskLogs old: %v", err)
	}
	if len(hitsOld) != 0 {
		t.Fatalf("expected old FTS5 token removed, got %+v", hitsOld)
	}
	hitsNew, err := st.SearchTaskLogs(ctx, "unique_new_marker_abc789", 10)
	if err != nil {
		t.Fatalf("SearchTaskLogs new: %v", err)
	}
	if len(hitsNew) != 1 || len(hitsNew["t-force-steps"]) == 0 {
		t.Fatalf("expected new FTS5 token indexed for t-force-steps, got %+v", hitsNew)
	}
}

func TestCommitTxWithSeqlockOrderingForSettingsCache(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Seed settings cache.
	cfg := domain.DefaultSettings()
	cfg.MaxConcurrency = 2
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings initial: %v", err)
	}

	// Direct check: commitTxWith executes postCommit strictly BEFORE MutationSeq advances.
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	seqBefore := st.MutationSeq()
	var seqInsidePostCommit uint64
	if err := st.commitTxWith(tx, func() {
		seqInsidePostCommit = st.MutationSeq()
	}); err != nil {
		t.Fatalf("commitTxWith: %v", err)
	}
	if seqInsidePostCommit != seqBefore {
		t.Fatalf("seqlock violation: MutationSeq changed BEFORE postCommit ran (before=%d inside=%d)", seqBefore, seqInsidePostCommit)
	}
	if st.MutationSeq() <= seqBefore {
		t.Fatalf("expected MutationSeq to advance after commitTxWith")
	}

	// Concurrent reader/writer check: whenever reader sees MutationSeq advance from SaveSettings or SetKV,
	// LoadSettings MUST NEVER observe the older MaxConcurrency value.
	var wg sync.WaitGroup
	stopCh := make(chan struct{})
	errCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		var lastVal int
		for {
			select {
			case <-stopCh:
				return
			default:
			}
			s1 := st.MutationSeq()
			loaded, lErr := st.LoadSettings(ctx)
			s2 := st.MutationSeq()
			if lErr != nil {
				continue
			}
			if s1 == s2 {
				if loaded.MaxConcurrency < lastVal {
					select {
					case errCh <- fmt.Errorf("observed stale settings cache regression: %d < %d at seq=%d", loaded.MaxConcurrency, lastVal, s1):
					default:
					}
					return
				}
				lastVal = loaded.MaxConcurrency
			}
		}
	}()

	for i := 3; i <= 40; i++ {
		if i%2 == 0 {
			cfg.MaxConcurrency = i
			if err := st.SaveSettings(ctx, cfg); err != nil {
				t.Fatalf("SaveSettings %d: %v", i, err)
			}
		} else {
			cfg.MaxConcurrency = i
			raw, _ := json.Marshal(cfg)
			if err := st.SetKV(ctx, "app_settings", string(raw)); err != nil {
				t.Fatalf("SetKV %d: %v", i, err)
			}
		}
	}
	close(stopCh)
	wg.Wait()
	select {
	case rErr := <-errCh:
		t.Fatal(rErr)
	default:
	}
}
