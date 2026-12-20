package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"starhelm/internal/domain"
)

func TestWave16TaskScreensFTSNoAUTriggerAndIndexHelperAnd2MiBCap(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// 1. Verify task_screens_fts_au trigger is dropped while task_screens_fts_ad remains.
	var auCount, adCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name='task_screens_fts_au'`).Scan(&auCount); err != nil {
		t.Fatalf("check au trigger: %v", err)
	}
	if auCount != 0 {
		t.Fatalf("expected task_screens_fts_au trigger to be absent, got count=%d", auCount)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name='task_screens_fts_ad'`).Scan(&adCount); err != nil {
		t.Fatalf("check ad trigger: %v", err)
	}
	if adCount != 1 {
		t.Fatalf("expected task_screens_fts_ad trigger to exist, got count=%d", adCount)
	}

	// 2. Verify SaveTaskScreen live updates do NOT crash and do NOT trigger synchronous FTS5 UPDATE indexing,
	// while IndexTaskScreenFTS makes the final completed screen searchable via FTS5.
	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-fts-1", SyncKey: "local:t-fts-1", Source: domain.SourceLocal,
		Title: "Streaming FTS Test", Status: domain.StatusRunning,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := st.SaveTaskScreen(ctx, "t-fts-1", "BOOT_PHASE_TOKEN_ALPHA starting build"); err != nil {
		t.Fatalf("SaveTaskScreen initial: %v", err)
	}
	// Multiple streaming updates (no AU trigger should fire).
	for i := 0; i < 5; i++ {
		if err := st.SaveTaskScreen(ctx, "t-fts-1", fmt.Sprintf("streaming tick %d FINAL_COMPLETED_MARKER_W16", i)); err != nil {
			t.Fatalf("SaveTaskScreen update %d: %v", i, err)
		}
	}
	// Before IndexTaskScreenFTS: FTS5 should not have indexed the updated streaming token yet.
	preHits, err := st.SearchTaskLogs(ctx, "FINAL_COMPLETED_MARKER_W16", 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs pre-index: %v", err)
	}
	if len(preHits["t-fts-1"]) != 0 {
		t.Fatalf("expected streaming SaveTaskScreen update not to synchronously update FTS5, got hits=%v", preHits)
	}
	// FTS5 integrity-check must stay clean even while screen updates lag FTS.
	if _, err := st.db.ExecContext(ctx, `INSERT INTO task_screens_fts(task_screens_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("task_screens_fts integrity-check before IndexTaskScreenFTS: %v", err)
	}

	// Index explicitly (as scheduler does when leaving running).
	if err := st.IndexTaskScreenFTS(ctx, "t-fts-1"); err != nil {
		t.Fatalf("IndexTaskScreenFTS: %v", err)
	}
	// Idempotent second call should be a clean no-op.
	if err := st.IndexTaskScreenFTS(ctx, "t-fts-1"); err != nil {
		t.Fatalf("IndexTaskScreenFTS second call: %v", err)
	}
	postHits, err := st.SearchTaskLogs(ctx, "FINAL_COMPLETED_MARKER_W16", 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs post-index: %v", err)
	}
	if len(postHits["t-fts-1"]) != 1 {
		t.Fatalf("expected FINAL_COMPLETED_MARKER_W16 searchable after IndexTaskScreenFTS, got %v", postHits)
	}
	staleHits, err := st.SearchTaskLogs(ctx, "BOOT_PHASE_TOKEN_ALPHA", 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs stale token: %v", err)
	}
	if len(staleHits["t-fts-1"]) != 0 {
		t.Fatalf("expected stale overwritten token removed from FTS5, got %v", staleHits)
	}

	// DeleteTask must cascade cleanly via task_screens_fts_ad.
	if _, _, err := st.DeleteTask(ctx, "t-fts-1", false, nil); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO task_screens_fts(task_screens_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("task_screens_fts integrity-check after delete: %v", err)
	}
	afterDel, err := st.SearchTaskLogs(ctx, "FINAL_COMPLETED_MARKER_W16", 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs after delete: %v", err)
	}
	if len(afterDel["t-fts-1"]) != 0 {
		t.Fatalf("deleted task still in FTS5: %v", afterDel)
	}

	// 3. Verify 2 MiB UTF-8-safe tail cap in SaveTaskScreen.
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-cap-1", SyncKey: "local:t-cap-1", Source: domain.SourceLocal,
		Title: "Cap Test", Status: domain.StatusRunning,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask cap: %v", err)
	}
	// Construct a >2.5 MiB screen full of 3-byte CJK runes + unique tail marker.
	huge := strings.Repeat("日志构建输出", 150000) + "TAIL_SENTINEL_2MIB"
	if len(huge) <= maxTaskScreenBytes {
		t.Fatalf("test setup error: huge len=%d <= %d", len(huge), maxTaskScreenBytes)
	}
	if err := st.SaveTaskScreen(ctx, "t-cap-1", huge); err != nil {
		t.Fatalf("SaveTaskScreen huge: %v", err)
	}
	gotCap, err := st.GetTaskScreen(ctx, "t-cap-1")
	if err != nil {
		t.Fatalf("GetTaskScreen huge: %v", err)
	}
	if len(gotCap) > maxTaskScreenBytes {
		t.Fatalf("expected capped screen <= %d bytes, got %d", maxTaskScreenBytes, len(gotCap))
	}
	if !utf8.ValidString(gotCap) {
		t.Fatalf("expected capped screen to remain valid UTF-8")
	}
	if !strings.HasSuffix(gotCap, "TAIL_SENTINEL_2MIB") {
		t.Fatalf("expected tail preserved after cap")
	}
}

func TestWave16TaskCacheScreensPreloadActiveOnlyAndBoundedHistoricalLRU(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	// Create 2 active tasks and 40 historical done/cancelled/archived tasks, all with screens.
	activeIDs := []string{"t-active-run", "t-active-rev"}
	for i, id := range activeIDs {
		status := domain.StatusRunning
		if i == 1 {
			status = domain.StatusReview
		}
		if err := st.SaveTask(ctx, domain.Task{
			ID: id, SyncKey: "local:" + id, Source: domain.SourceLocal,
			Title: id, Status: status, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask %s: %v", id, err)
		}
		if err := st.SaveTaskScreen(ctx, id, "active-screen-"+id); err != nil {
			t.Fatalf("SaveTaskScreen %s: %v", id, err)
		}
	}

	const numHist = 40
	for i := 0; i < numHist; i++ {
		id := fmt.Sprintf("t-hist-%02d", i)
		status := domain.StatusDone
		if i%3 == 1 {
			status = domain.StatusCancelled
		} else if i%3 == 2 {
			status = domain.StatusArchived
		}
		if err := st.SaveTask(ctx, domain.Task{
			ID: id, SyncKey: "local:" + id, Source: domain.SourceLocal,
			Title: id, Status: status, CreatedAt: now.Add(-time.Duration(i) * time.Minute), UpdatedAt: now.Add(-time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatalf("SaveTask %s: %v", id, err)
		}
		if err := st.SaveTaskScreen(ctx, id, "hist-screen-"+id); err != nil {
			t.Fatalf("SaveTaskScreen %s: %v", id, err)
		}
	}

	// Force cold reload from SQLite and verify ONLY active tasks are preloaded into screensByTask!
	st.InvalidateTaskCache()
	if _, err := st.ListTasksLight(ctx); err != nil {
		t.Fatalf("ListTasksLight: %v", err)
	}
	st.taskCacheMu.RLock()
	activeCachedCount := len(st.taskCache.screensByTask)
	_, hasRun := st.taskCache.screensByTask["t-active-run"]
	_, hasRev := st.taskCache.screensByTask["t-active-rev"]
	_, hasHist0 := st.taskCache.screensByTask["t-hist-00"]
	st.taskCacheMu.RUnlock()
	if activeCachedCount != 2 || !hasRun || !hasRev || hasHist0 {
		t.Fatalf("expected only 2 active screens preloaded, got count=%d hasRun=%v hasRev=%v hasHist0=%v",
			activeCachedCount, hasRun, hasRev, hasHist0)
	}

	// Read all 40 historical screens via GetTaskScreen: every read must succeed and LRU must stay capped at 32.
	for i := 0; i < numHist; i++ {
		id := fmt.Sprintf("t-hist-%02d", i)
		scr, err := st.GetTaskScreen(ctx, id)
		if err != nil {
			t.Fatalf("GetTaskScreen %s: %v", id, err)
		}
		if scr != "hist-screen-"+id {
			t.Fatalf("GetTaskScreen %s = %q, want %q", id, scr, "hist-screen-"+id)
		}
	}
	st.taskCacheMu.RLock()
	lruLen := len(st.taskCache.histScreens.items)
	activeAfterHistReads := len(st.taskCache.screensByTask)
	st.taskCacheMu.RUnlock()
	if lruLen != maxHistoricalCachedScreens {
		t.Fatalf("expected historical screen LRU capped at %d, got %d", maxHistoricalCachedScreens, lruLen)
	}
	if activeAfterHistReads != 2 {
		t.Fatalf("historical reads must not pollute screensByTask: got %d", activeAfterHistReads)
	}

	// Evicted oldest historical task (t-hist-00) must still load transparently via SQLite PK fallback
	// and ListTasksForSnapshot(ctx, "t-hist-00") must hydrate its LiveScreen.
	snap, err := st.ListTasksForSnapshot(ctx, "t-hist-00")
	if err != nil {
		t.Fatalf("ListTasksForSnapshot: %v", err)
	}
	snapByID := make(map[string]domain.Task, len(snap))
	for _, item := range snap {
		snapByID[item.ID] = item
	}
	if snapByID["t-active-run"].LiveScreen != "active-screen-t-active-run" {
		t.Fatalf("active task LiveScreen mismatch: %q", snapByID["t-active-run"].LiveScreen)
	}
	if snapByID["t-hist-00"].LiveScreen != "hist-screen-t-hist-00" {
		t.Fatalf("focused historical task LiveScreen mismatch: %q", snapByID["t-hist-00"].LiveScreen)
	}
	if snapByID["t-hist-01"].LiveScreen != "" {
		t.Fatalf("unfocused historical task should not hydrate LiveScreen in snapshot, got %q", snapByID["t-hist-01"].LiveScreen)
	}

	// Transitioning active task t-active-run -> StatusDone must evict it from screensByTask while keeping SQLite readable.
	if _, err := st.UpdateTask(ctx, "t-active-run", func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusDone
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask to done: %v", err)
	}
	st.taskCacheMu.RLock()
	_, stillInActive := st.taskCache.screensByTask["t-active-run"]
	st.taskCacheMu.RUnlock()
	if stillInActive {
		t.Fatalf("expected t-active-run evicted from screensByTask after transition to done")
	}
	gotAfterDone, err := st.GetTaskScreen(ctx, "t-active-run")
	if err != nil || gotAfterDone != "active-screen-t-active-run" {
		t.Fatalf("expected SQLite fallback read after eviction, got %q err=%v", gotAfterDone, err)
	}
}

func TestWave16BatchedPresenceHelpersAndTaskAliasesIndexAndTaskCacheBlobRefs(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// 1. Verify idx_task_aliases_canonical exists in schema.
	var idxCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_task_aliases_canonical'`).Scan(&idxCount); err != nil {
		t.Fatalf("check idx_task_aliases_canonical: %v", err)
	}
	if idxCount != 1 {
		t.Fatalf("expected idx_task_aliases_canonical index to exist, got count=%d", idxCount)
	}

	// 2. Verify ListTaskIDsWithScreens / ListTaskIDsWithSteps / ListTaskIDsWithLocalRuntime.
	now := time.Now().UTC()
	sha1 := strings.Repeat("1", 64)
	sha2 := strings.Repeat("2", 64)
	sha3 := strings.Repeat("3", 64)
	for _, tObj := range []domain.Task{
		{
			ID: "t-scr-only", SyncKey: "local:t-scr-only", Source: domain.SourceLocal,
			Title: "Screen Only", Status: domain.StatusDone,
			ScreenBlobSHA256: sha1,
			CreatedAt:        now, UpdatedAt: now,
		},
		{
			ID: "t-steps-only", SyncKey: "local:t-steps-only", Source: domain.SourceLocal,
			Title: "Steps Only", Status: domain.StatusDone,
			StepsBlobSHA256: sha2,
			CreatedAt:       now, UpdatedAt: now,
		},
		{
			ID: "t-rt-only", SyncKey: "local:t-rt-only", Source: domain.SourceLocal,
			Title: "Runtime Only", Status: domain.StatusDone,
			SourceMedia: []domain.SourceMedia{{ID: "m1", Name: "a.png", BlobSHA256: sha3}},
			CreatedAt:   now, UpdatedAt: now,
		},
		{
			ID: "t-empty", SyncKey: "local:t-empty", Source: domain.SourceLocal,
			Title: "Empty", Status: domain.StatusDone,
			CreatedAt: now, UpdatedAt: now,
		},
	} {
		if err := st.SaveTask(ctx, tObj); err != nil {
			t.Fatalf("SaveTask %s: %v", tObj.ID, err)
		}
	}
	if err := st.SaveTaskScreen(ctx, "t-scr-only", "non-empty screen"); err != nil {
		t.Fatalf("SaveTaskScreen: %v", err)
	}
	if err := st.SaveTaskScreen(ctx, "t-empty", "   \n  "); err != nil {
		t.Fatalf("SaveTaskScreen whitespace: %v", err)
	}
	if _, err := st.AppendStep(ctx, domain.StepEvent{
		TaskID: "t-steps-only", RunID: "r1", Kind: "cmd", Title: "go test", Raw: "ok",
	}); err != nil {
		t.Fatalf("AppendStep: %v", err)
	}
	if err := st.SaveTaskLocalRuntime(ctx, domain.TaskLocalRuntime{
		TaskID:        "t-rt-only",
		WorkspacePath: `D:\ws\rt-only`,
	}); err != nil {
		t.Fatalf("SaveTaskLocalRuntime: %v", err)
	}

	ids := []string{"t-scr-only", "t-steps-only", "t-rt-only", "t-empty", "t-scr-only", "", "nonexistent"}
	scrMap, err := st.ListTaskIDsWithScreens(ctx, ids)
	if err != nil {
		t.Fatalf("ListTaskIDsWithScreens: %v", err)
	}
	if !scrMap["t-scr-only"] || scrMap["t-empty"] || scrMap["t-steps-only"] || len(scrMap) != 1 {
		t.Fatalf("unexpected ListTaskIDsWithScreens: %+v", scrMap)
	}

	stepMap, err := st.ListTaskIDsWithSteps(ctx, ids)
	if err != nil {
		t.Fatalf("ListTaskIDsWithSteps: %v", err)
	}
	if !stepMap["t-steps-only"] || stepMap["t-empty"] || len(stepMap) != 1 {
		t.Fatalf("unexpected ListTaskIDsWithSteps: %+v", stepMap)
	}

	rtMap, err := st.ListTaskIDsWithLocalRuntime(ctx, ids)
	if err != nil {
		t.Fatalf("ListTaskIDsWithLocalRuntime: %v", err)
	}
	if !rtMap["t-rt-only"] || rtMap["t-empty"] || len(rtMap) != 1 {
		t.Fatalf("unexpected ListTaskIDsWithLocalRuntime: %+v", rtMap)
	}

	// 3. Verify ListReferencedBlobHashes returns all task blob hashes via taskCache.
	refs, err := st.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes: %v", err)
	}
	for _, want := range []string{sha1, sha2, sha3} {
		if !refs[want] {
			t.Fatalf("missing hash %s in ListReferencedBlobHashes: %+v", want, refs)
		}
	}
}
