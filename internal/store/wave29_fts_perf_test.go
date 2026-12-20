package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func assertTaskScreensFTSMapConsistent(t *testing.T, ctx context.Context, st *Store, wantCount int) {
	t.Helper()

	if _, err := st.db.ExecContext(ctx, `INSERT INTO task_screens_fts(task_screens_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("task_screens_fts integrity-check failed: %v", err)
	}

	var ftsCount, mapCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_screens_fts`).Scan(&ftsCount); err != nil {
		t.Fatalf("count task_screens_fts: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_screens_fts_map`).Scan(&mapCount); err != nil {
		t.Fatalf("count task_screens_fts_map: %v", err)
	}
	if ftsCount != wantCount || mapCount != wantCount {
		t.Fatalf("expected ftsCount=%d and mapCount=%d, got ftsCount=%d mapCount=%d", wantCount, wantCount, ftsCount, mapCount)
	}

	// Every row in task_screens_fts_map must point to the exact FTS5 rowid for the same task_id.
	var mismatchCount int
	if err := st.db.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM task_screens_fts_map m
LEFT JOIN task_screens_fts f ON f.rowid = m.fts_rowid
WHERE f.rowid IS NULL OR f.task_id != m.task_id
`).Scan(&mismatchCount); err != nil {
		t.Fatalf("verify map->fts join: %v", err)
	}
	if mismatchCount != 0 {
		t.Fatalf("found %d mismatched rows between task_screens_fts_map and task_screens_fts", mismatchCount)
	}

	// And no orphan rows in task_screens_fts missing from task_screens_fts_map.
	var orphanCount int
	if err := st.db.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM task_screens_fts f
LEFT JOIN task_screens_fts_map m ON m.task_id = f.task_id AND m.fts_rowid = f.rowid
WHERE m.task_id IS NULL
`).Scan(&orphanCount); err != nil {
		t.Fatalf("verify fts->map join: %v", err)
	}
	if orphanCount != 0 {
		t.Fatalf("found %d orphan rows in task_screens_fts missing from task_screens_fts_map", orphanCount)
	}
}

func explainQueryPlanDetails(t *testing.T, ctx context.Context, st *Store, query string, args ...any) []string {
	t.Helper()
	rows, err := st.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN %q: %v", query, err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan EXPLAIN QUERY PLAN: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN rows err: %v", err)
	}
	return details
}

func TestWave29TaskScreensFTSMapQueryPlanIsO1(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Verify v4 marker and sidecar map table exist.
	var v4Marker string
	if err := st.db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'fts5_task_screens_v4'`).Scan(&v4Marker); err != nil {
		t.Fatalf("expected fts5_task_screens_v4 marker: %v", err)
	}
	if strings.TrimSpace(v4Marker) == "" {
		t.Fatalf("expected non-empty fts5_task_screens_v4 marker")
	}

	queries := []struct {
		name  string
		query string
	}{
		{
			name:  "delete_by_sidecar_map",
			query: `DELETE FROM task_screens_fts WHERE rowid = (SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = ?)`,
		},
		{
			name:  "select_by_sidecar_map",
			query: `SELECT screen FROM task_screens_fts WHERE rowid = (SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = ?)`,
		},
	}

	for _, tc := range queries {
		t.Run(tc.name, func(t *testing.T) {
			details := explainQueryPlanDetails(t, ctx, st, tc.query, "t-plan-1")
			joined := strings.Join(details, " | ")
			t.Logf("%s plan: %s", tc.name, joined)

			if !strings.Contains(joined, "SEARCH task_screens_fts_map USING INDEX sqlite_autoindex_task_screens_fts_map_1") {
				t.Fatalf("expected PK index SEARCH on task_screens_fts_map, got plan: %s", joined)
			}
			// SQLite formats all virtual table accesses with the "SCAN <vtab> VIRTUAL TABLE INDEX <num>:<idxStr>"
			// prefix; for FTS5, idxStr "=" ("VIRTUAL TABLE INDEX 0:=") denotes an O(1) rowid equality lookup
			// against task_screens_fts_content.id, whereas an empty idxStr ("VIRTUAL TABLE INDEX 0:") is a full scan.
			if !strings.Contains(joined, "VIRTUAL TABLE INDEX 0:=") {
				t.Fatalf("expected O(1) FTS5 rowid equality lookup (VIRTUAL TABLE INDEX 0:=), got plan: %s", joined)
			}
		})
	}

	// Sanity contrast: filtering directly by unindexed task_id would fall back to a full FTS5 scan (no "=" idxStr).
	badPlan := strings.Join(explainQueryPlanDetails(t, ctx, st, `DELETE FROM task_screens_fts WHERE task_id = ?`, "t-plan-1"), " | ")
	if strings.Contains(badPlan, "VIRTUAL TABLE INDEX 0:=") {
		t.Fatalf("expected unindexed task_id filter not to use rowid equality index, got plan: %s", badPlan)
	}
}

func TestWave29TaskScreensFTSMapConsistencyAcrossCRUDVacuumAndReopen(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if st != nil {
			_ = st.Close()
		}
	}()

	now := time.Now().UTC()
	saveTask := func(id, screen string) {
		t.Helper()
		if err := st.SaveTask(ctx, domain.Task{
			ID:         id,
			SyncKey:    "local:" + id,
			Source:     domain.SourceLocal,
			Title:      "Task " + id,
			Status:     domain.StatusInbox,
			LiveScreen: screen,
			CreatedAt:  now,
			UpdatedAt:  now,
		}); err != nil {
			t.Fatalf("SaveTask %s: %v", id, err)
		}
	}

	// 1. Fresh SaveTask with LiveScreen -> task_screens_fts_ai populates both FTS5 and map.
	for i := 1; i <= 5; i++ {
		saveTask(fmt.Sprintf("t-w29-%d", i), fmt.Sprintf("initial screen W29_INIT_%02d", i))
	}
	assertTaskScreensFTSMapConsistent(t, ctx, st, 5)

	// 2. Churn FTS rowids via IndexTaskScreenFTS on t-w29-1 so task_screens_fts.rowid diverges
	// well ahead of task_screens.rowid, then insert a BRAND-NEW task via SaveTask to prove
	// task_screens_fts_ai's last_insert_rowid() captures task_screens_fts.rowid (NOT task_screens.rowid).
	for round := 1; round <= 4; round++ {
		if err := st.SaveTaskScreen(ctx, "t-w29-1", fmt.Sprintf("streaming churn %d W29_CHURN_%02d", round, round)); err != nil {
			t.Fatalf("SaveTaskScreen churn %d: %v", round, err)
		}
		if err := st.IndexTaskScreenFTS(ctx, "t-w29-1"); err != nil {
			t.Fatalf("IndexTaskScreenFTS churn %d: %v", round, err)
		}
	}
	assertTaskScreensFTSMapConsistent(t, ctx, st, 5)

	saveTask("t-w29-6", "brand new after rowid divergence W29_DIVERGE_06")
	assertTaskScreensFTSMapConsistent(t, ctx, st, 6)

	var scrRowID6, ftsRowID6, mapRowID6 int64
	if err := st.db.QueryRowContext(ctx, `SELECT rowid FROM task_screens WHERE task_id = 't-w29-6'`).Scan(&scrRowID6); err != nil {
		t.Fatalf("select task_screens.rowid: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT rowid FROM task_screens_fts WHERE task_id = 't-w29-6'`).Scan(&ftsRowID6); err != nil {
		t.Fatalf("select task_screens_fts.rowid: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = 't-w29-6'`).Scan(&mapRowID6); err != nil {
		t.Fatalf("select task_screens_fts_map.fts_rowid: %v", err)
	}
	if ftsRowID6 == scrRowID6 {
		t.Fatalf("expected diverged rowids after churn, got both %d", ftsRowID6)
	}
	if mapRowID6 != ftsRowID6 {
		t.Fatalf("task_screens_fts_ai recorded wrong rowid: map=%d, actual fts=%d (task_screens.rowid=%d)", mapRowID6, ftsRowID6, scrRowID6)
	}

	// 3. SaveTask updating existing LiveScreen & UpdateTask (both fresh screen and existing screen).
	saveTask("t-w29-2", "updated via SaveTask W29_SAVETASK_02")
	assertTaskScreensFTSMapConsistent(t, ctx, st, 6)

	saveTask("t-w29-7", "") // no task_screens row yet
	assertTaskScreensFTSMapConsistent(t, ctx, st, 6)

	if _, err := st.UpdateTask(ctx, "t-w29-7", func(task *domain.Task) (bool, error) {
		task.LiveScreen = "fresh screen via UpdateTask W29_UPDATE_FRESH_07"
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask fresh screen: %v", err)
	}
	assertTaskScreensFTSMapConsistent(t, ctx, st, 7)

	if _, err := st.UpdateTask(ctx, "t-w29-7", func(task *domain.Task) (bool, error) {
		task.LiveScreen = "mutated screen via UpdateTask W29_UPDATE_MUT_07"
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask mutate screen: %v", err)
	}
	assertTaskScreensFTSMapConsistent(t, ctx, st, 7)

	// Verify stale token evicted and new token searchable.
	if hits, err := st.SearchTaskLogsMulti(ctx, []string{"W29_UPDATE_FRESH_07"}, 20); err != nil || len(hits) != 0 {
		t.Fatalf("expected stale token evicted, got hits=%v err=%v", hits, err)
	}
	if hits, err := st.SearchTaskLogsMulti(ctx, []string{"W29_UPDATE_MUT_07"}, 20); err != nil || len(hits["t-w29-7"]) != 1 {
		t.Fatalf("expected updated token searchable for t-w29-7, got hits=%v err=%v", hits, err)
	}

	// 4. Create delete gaps via DeleteTask and SaveTaskScreen("", empty).
	for _, id := range []string{"t-w29-1", "t-w29-3", "t-w29-5"} {
		if _, _, err := st.DeleteTask(ctx, id, false, nil); err != nil {
			t.Fatalf("DeleteTask %s: %v", id, err)
		}
	}
	if err := st.SaveTaskScreen(ctx, "t-w29-4", ""); err != nil {
		t.Fatalf("SaveTaskScreen clear t-w29-4: %v", err)
	}
	// Idempotent IndexTaskScreenFTS on cleared screen should keep map clean.
	if err := st.IndexTaskScreenFTS(ctx, "t-w29-4"); err != nil {
		t.Fatalf("IndexTaskScreenFTS cleared t-w29-4: %v", err)
	}
	// Remaining indexed tasks: t-w29-2, t-w29-6, t-w29-7 (3 rows).
	assertTaskScreensFTSMapConsistent(t, ctx, st, 3)

	// 5. Run VACUUM after delete gaps, close, and reopen; verify fts_rowid is preserved & searchable!
	if _, err := st.db.ExecContext(ctx, `VACUUM`); err != nil {
		t.Fatalf("VACUUM: %v", err)
	}
	assertTaskScreensFTSMapConsistent(t, ctx, st, 3)

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	st = nil

	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen after VACUUM: %v", err)
	}
	defer st2.Close()

	assertTaskScreensFTSMapConsistent(t, ctx, st2, 3)
	for id, token := range map[string]string{
		"t-w29-2": "W29_SAVETASK_02",
		"t-w29-6": "W29_DIVERGE_06",
		"t-w29-7": "W29_UPDATE_MUT_07",
	} {
		hits, err := st2.SearchTaskLogsMulti(ctx, []string{token}, 20)
		if err != nil {
			t.Fatalf("SearchTaskLogsMulti(%s) after VACUUM+reopen: %v", token, err)
		}
		if len(hits) != 1 || len(hits[id]) != 1 {
			t.Fatalf("expected exact hit for %s token %s after VACUUM+reopen, got %v", id, token, hits)
		}
	}

	// Post-VACUUM update & delete must still find and remove the exact FTS5 row via sidecar map!
	if err := st2.SaveTaskScreen(ctx, "t-w29-6", "post vacuum updated W29_POSTVAC_06"); err != nil {
		t.Fatalf("SaveTaskScreen post-VACUUM: %v", err)
	}
	if err := st2.IndexTaskScreenFTS(ctx, "t-w29-6"); err != nil {
		t.Fatalf("IndexTaskScreenFTS post-VACUUM: %v", err)
	}
	assertTaskScreensFTSMapConsistent(t, ctx, st2, 3)
	if hits, err := st2.SearchTaskLogsMulti(ctx, []string{"W29_DIVERGE_06"}, 20); err != nil || len(hits) != 0 {
		t.Fatalf("expected old pre-VACUUM token removed via sidecar map, got hits=%v err=%v", hits, err)
	}
	if hits, err := st2.SearchTaskLogsMulti(ctx, []string{"W29_POSTVAC_06"}, 20); err != nil || len(hits["t-w29-6"]) != 1 {
		t.Fatalf("expected post-VACUUM token searchable, got hits=%v err=%v", hits, err)
	}

	if _, _, err := st2.DeleteTask(ctx, "t-w29-6", false, nil); err != nil {
		t.Fatalf("DeleteTask post-VACUUM: %v", err)
	}
	assertTaskScreensFTSMapConsistent(t, ctx, st2, 2)
}

func TestWave29TaskScreensFTSUpgradeFromV3PopulatesSidecarMap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	now := time.Now().UTC()
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("t-v3-%d", i)
		if err := st.SaveTask(ctx, domain.Task{
			ID:         id,
			SyncKey:    "local:" + id,
			Source:     domain.SourceLocal,
			Title:      "V3 Task " + id,
			Status:     domain.StatusInbox,
			LiveScreen: fmt.Sprintf("legacy v3 screen V3_UPGRADE_TOKEN_%02d", i),
			CreatedAt:  now,
			UpdatedAt:  now,
		}); err != nil {
			t.Fatalf("SaveTask %s: %v", id, err)
		}
	}

	// Simulate a v3 database (no task_screens_fts_map, no fts5_task_screens_v4 marker).
	const downgradeToV3 = `
DROP TRIGGER IF EXISTS task_screens_fts_ai;
DROP TRIGGER IF EXISTS task_screens_fts_ad;
DROP TABLE IF EXISTS task_screens_fts_map;
DELETE FROM kv_settings WHERE key = 'fts5_task_screens_v4';
INSERT OR REPLACE INTO kv_settings(key, value_json, updated_at) VALUES('fts5_task_screens_v3', '"1"', '2026-12-20T00:00:00Z');
`
	if _, err := st.db.ExecContext(ctx, downgradeToV3); err != nil {
		t.Fatalf("downgrade to v3: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen to upgrade v3->v4: %v", err)
	}
	defer st2.Close()

	assertTaskScreensFTSMapConsistent(t, ctx, st2, 3)
	hits, err := st2.SearchTaskLogsMulti(ctx, []string{"V3_UPGRADE_TOKEN_02"}, 20)
	if err != nil || len(hits["t-v3-2"]) != 1 {
		t.Fatalf("expected upgraded v3 task searchable, got hits=%v err=%v", hits, err)
	}
}

func TestWave29UpsertTaskAliasIgnoresSelfAlias(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	var mintedCount int
	base := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	st.SetSyncRecorder("host-w29", func() string {
		mintedCount++
		return FormatHistoricalHLC(base.Add(time.Duration(mintedCount)*time.Second), uint16(mintedCount), "host-w29")
	})

	// Warm cache.
	if _, err := st.ResolveCanonicalSyncKey(ctx, "warmup"); err != nil {
		t.Fatalf("warmup: %v", err)
	}

	// Self-alias (exact and whitespace-padded) must return nil and write NOTHING.
	for _, tc := range []domain.TaskAlias{
		{AliasKey: "local:same-key", CanonicalKey: "local:same-key", Reason: "self"},
		{AliasKey: "  local:same-key  ", CanonicalKey: "local:same-key\t", Reason: "self_ws"},
	} {
		if err := st.UpsertTaskAlias(ctx, tc); err != nil {
			t.Fatalf("UpsertTaskAlias(%+v) returned error: %v", tc, err)
		}
	}

	var aliasRows int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_aliases`).Scan(&aliasRows); err != nil {
		t.Fatalf("count task_aliases: %v", err)
	}
	if aliasRows != 0 {
		t.Fatalf("expected 0 rows in task_aliases after self-alias calls, got %d", aliasRows)
	}

	var syncOpRows int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE entity_type = 'alias'`).Scan(&syncOpRows); err != nil {
		t.Fatalf("count sync_ops: %v", err)
	}
	if syncOpRows != 0 {
		t.Fatalf("expected 0 alias sync_ops after self-alias calls, got %d", syncOpRows)
	}
	if mintedCount != 0 {
		t.Fatalf("expected 0 HLCs minted for self-alias no-op, got %d", mintedCount)
	}

	st.taskCacheMu.RLock()
	_, inCache := st.taskCache.aliases["local:same-key"]
	st.taskCacheMu.RUnlock()
	if inCache {
		t.Fatalf("self-alias must not be stored in taskCache.aliases")
	}
}
