package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave28TaskScreensFTSVacuumImmunityAndSync(t *testing.T) {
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
	saveTaskWithScreen := func(id, screen string) {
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

	// 1. Seed 5 tasks with distinct screen tokens, then delete 3 to create rowid gaps.
	for i := 1; i <= 5; i++ {
		saveTaskWithScreen(fmt.Sprintf("t-vac-%d", i), fmt.Sprintf("terminal output VACUUM_TOKEN_%02d_UNIQUE", i))
	}
	for i := 1; i <= 3; i++ {
		if _, _, err := st.DeleteTask(ctx, fmt.Sprintf("t-vac-%d", i), false, nil); err != nil {
			t.Fatalf("DeleteTask t-vac-%d: %v", i, err)
		}
	}

	// Run VACUUM after delete gaps and explicitly shift task_screens.rowid to prove
	// task_screens_fts has zero implicit-rowid coupling (even if rowids diverge completely).
	if _, err := st.db.ExecContext(ctx, `VACUUM`); err != nil {
		t.Fatalf("VACUUM: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE task_screens SET rowid = rowid + 1000 WHERE task_id IN ('t-vac-4', 't-vac-5')`); err != nil {
		t.Fatalf("shift task_screens rowid: %v", err)
	}
	var scrRowID4, ftsRowID4 int64
	if err := st.db.QueryRowContext(ctx, `SELECT rowid FROM task_screens WHERE task_id = 't-vac-4'`).Scan(&scrRowID4); err != nil {
		t.Fatalf("select shifted task_screens rowid: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT rowid FROM task_screens_fts WHERE task_id = 't-vac-4'`).Scan(&ftsRowID4); err != nil {
		t.Fatalf("select task_screens_fts rowid: %v", err)
	}
	if scrRowID4 == ftsRowID4 {
		t.Fatalf("test setup error: expected diverged rowids, got both %d", scrRowID4)
	}

	// FTS5 integrity-check must stay clean and SearchTaskLogsMulti must return the EXACT task_id!
	if _, err := st.db.ExecContext(ctx, `INSERT INTO task_screens_fts(task_screens_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("task_screens_fts integrity-check after VACUUM: %v", err)
	}
	hits4, err := st.SearchTaskLogsMulti(ctx, []string{"VACUUM_TOKEN_04_UNIQUE"}, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti token 04: %v", err)
	}
	if len(hits4) != 1 || len(hits4["t-vac-4"]) != 1 {
		t.Fatalf("expected exact hit only for t-vac-4 after VACUUM, got %v", hits4)
	}
	hits5, err := st.SearchTaskLogsMulti(ctx, []string{"VACUUM_TOKEN_05_UNIQUE"}, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti token 05: %v", err)
	}
	if len(hits5) != 1 || len(hits5["t-vac-5"]) != 1 {
		t.Fatalf("expected exact hit only for t-vac-5 after VACUUM, got %v", hits5)
	}
	hitsDeleted, err := st.SearchTaskLogsMulti(ctx, []string{"VACUUM_TOKEN_01_UNIQUE"}, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti deleted token: %v", err)
	}
	if len(hitsDeleted) != 0 {
		t.Fatalf("expected 0 hits for deleted task token, got %v", hitsDeleted)
	}

	// 2. SaveTask updating an EXISTING task's LiveScreen must immediately sync task_screens_fts.
	saveTaskWithScreen("t-vac-4", "replaced via SaveTask SAVETASK_UPDATED_MARKER_W28")
	saveHits, err := st.SearchTaskLogsMulti(ctx, []string{"SAVETASK_UPDATED_MARKER_W28"}, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti SaveTask update: %v", err)
	}
	if len(saveHits) != 1 || len(saveHits["t-vac-4"]) != 1 {
		t.Fatalf("expected SaveTask screen update immediately searchable, got %v", saveHits)
	}
	staleAfterSave, err := st.SearchTaskLogsMulti(ctx, []string{"VACUUM_TOKEN_04_UNIQUE"}, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti stale after SaveTask: %v", err)
	}
	if len(staleAfterSave) != 0 {
		t.Fatalf("expected old screen token evicted after SaveTask update, got %v", staleAfterSave)
	}

	// 3. UpdateTask updating an EXISTING task's LiveScreen must immediately sync task_screens_fts.
	if _, err := st.UpdateTask(ctx, "t-vac-4", func(task *domain.Task) (bool, error) {
		task.LiveScreen = "mutated via UpdateTask UPDATETASK_MARKER_W28"
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	updHits, err := st.SearchTaskLogsMulti(ctx, []string{"UPDATETASK_MARKER_W28"}, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti UpdateTask update: %v", err)
	}
	if len(updHits) != 1 || len(updHits["t-vac-4"]) != 1 {
		t.Fatalf("expected UpdateTask screen update immediately searchable, got %v", updHits)
	}
	staleAfterUpd, err := st.SearchTaskLogsMulti(ctx, []string{"SAVETASK_UPDATED_MARKER_W28"}, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti stale after UpdateTask: %v", err)
	}
	if len(staleAfterUpd) != 0 {
		t.Fatalf("expected old SaveTask token evicted after UpdateTask update, got %v", staleAfterUpd)
	}

	// 4. Simulate legacy v2 rowid-coupled task_screens_fts DB and verify v3 migration rebuilds cleanly on reopen.
	const legacyV2DDL = `
DROP TRIGGER IF EXISTS task_screens_fts_ai;
DROP TRIGGER IF EXISTS task_screens_fts_ad;
DROP TRIGGER IF EXISTS task_screens_fts_au;
DROP TABLE IF EXISTS task_screens_fts;
CREATE VIRTUAL TABLE task_screens_fts USING fts5(screen, tokenize='trigram');
DELETE FROM kv_settings WHERE key = 'fts5_task_screens_v3';
`
	if _, err := st.db.ExecContext(ctx, legacyV2DDL); err != nil {
		t.Fatalf("downgrade to legacy v2 schema: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close before reopen: %v", err)
	}
	st = nil

	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen for v3 migration: %v", err)
	}
	defer st2.Close()

	if _, err := st2.db.ExecContext(ctx, `VACUUM`); err != nil {
		t.Fatalf("VACUUM after v3 migration: %v", err)
	}
	reopenHits, err := st2.SearchTaskLogsMulti(ctx, []string{"UPDATETASK_MARKER_W28", "VACUUM_TOKEN_05_UNIQUE"}, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti after v3 reopen+VACUUM: %v", err)
	}
	if len(reopenHits["t-vac-4"]) != 1 || len(reopenHits["t-vac-5"]) != 1 {
		t.Fatalf("expected both migrated tasks searchable after v3 reopen+VACUUM, got %v", reopenHits)
	}
}

func TestWave28SearchTaskLogsSpecialQueriesAndFallback(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "t-spec-1",
		SyncKey:    "local:t-spec-1",
		Source:     domain.SourceLocal,
		Title:      "Special Query Task",
		Status:     domain.StatusInbox,
		LiveScreen: `output with ALPHA_NULL_TOKEN, "quoted" foo*bar NEAR(alpha beta) and emoji 🔥🚀✨`,
		CreatedAt:  now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if _, err := st.AppendStep(ctx, domain.StepEvent{
		TaskID: "t-spec-1",
		RunID:  "r1",
		Kind:   "log",
		Title:  "special step",
		Raw:    `step log with "unbalanced quote, wildcard***, NEAR operator and emoji 🔥🚀✨`,
	}); err != nil {
		t.Fatalf("AppendStep: %v", err)
	}

	// Queries with NUL bytes, quotes, wildcards, NEAR, and emojis must NEVER fail.
	cases := []struct {
		name      string
		terms     []string
		wantMatch bool
	}{
		{name: "embedded_nul", terms: []string{"ALPHA_\x00NULL_TOKEN"}, wantMatch: true},
		{name: "only_nul", terms: []string{"\x00\x00\x00"}, wantMatch: false},
		{name: "short_with_nul", terms: []string{"🔥\x00"}, wantMatch: true},
		{name: "quotes", terms: []string{`"quoted"`}, wantMatch: true},
		{name: "unbalanced_quote", terms: []string{`"unbalanced`}, wantMatch: true},
		{name: "asterisks", terms: []string{"foo*bar", "***"}, wantMatch: true},
		{name: "near_operator", terms: []string{"NEAR(alpha beta)", "NEAR"}, wantMatch: true},
		{name: "emoji_trigram", terms: []string{"🔥🚀✨"}, wantMatch: true},
		{name: "emoji_single_like", terms: []string{"🔥"}, wantMatch: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := st.SearchTaskLogsMulti(ctx, tc.terms, 20)
			if err != nil {
				t.Fatalf("SearchTaskLogsMulti(%q) unexpected error: %v", tc.terms, err)
			}
			if tc.wantMatch && len(hits["t-spec-1"]) == 0 {
				t.Fatalf("SearchTaskLogsMulti(%q) expected hit for t-spec-1, got %v", tc.terms, hits)
			}
		})
	}

	// Verify syntax-error detector classifies FTS5 syntax errors while preserving cancellations/IO errors.
	if !isFTS5QuerySyntaxError(errors.New(`SQL logic error: fts5: syntax error near "*"`)) {
		t.Fatalf("expected fts5 syntax error to be detected")
	}
	if !isFTS5QuerySyntaxError(errors.New(`unterminated string`)) {
		t.Fatalf("expected unterminated string error to be detected")
	}
	if isFTS5QuerySyntaxError(context.Canceled) {
		t.Fatalf("context.Canceled must not be classified as FTS5 syntax error")
	}
	if isFTS5QuerySyntaxError(errors.New("disk I/O error")) {
		t.Fatalf("disk I/O error must not be classified as FTS5 syntax error")
	}
}

func TestWave28UpsertTaskAliasHLCIntegrity(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var seq uint16
	st.SetSyncRecorder("host-a", func() string {
		seq++
		return FormatHistoricalHLC(base.Add(time.Duration(seq)*time.Second), seq, "host-a")
	})

	// Warm taskCache so alias cache assertions exercise the live cache path.
	if _, err := st.ResolveCanonicalSyncKey(ctx, "warmup"); err != nil {
		t.Fatalf("warmup ResolveCanonicalSyncKey: %v", err)
	}

	countAliasOps := func() []domain.SyncOp {
		t.Helper()
		rows, err := st.db.QueryContext(ctx, `SELECT op_id, hlc, entity_key, value_json FROM sync_ops WHERE entity_type = 'alias' ORDER BY rowid ASC`)
		if err != nil {
			t.Fatalf("query sync_ops: %v", err)
		}
		defer rows.Close()
		var ops []domain.SyncOp
		for rows.Next() {
			var op domain.SyncOp
			if err := rows.Scan(&op.OpID, &op.HLC, &op.EntityKey, &op.ValueJSON); err != nil {
				t.Fatalf("scan sync_op: %v", err)
			}
			ops = append(ops, op)
		}
		return ops
	}

	readCacheAlias := func(ak string) (string, string) {
		st.taskCacheMu.RLock()
		defer st.taskCacheMu.RUnlock()
		return st.taskCache.aliases[ak], st.taskCache.aliasHLC[ak]
	}

	// 1. Fresh upsert with empty HLC: SQLite, taskCache, and SyncOp MUST store the exact same minted HLC.
	if err := st.UpsertTaskAlias(ctx, domain.TaskAlias{
		AliasKey:     "alias:1",
		CanonicalKey: "canon:v1",
		Reason:       "initial_merge",
	}); err != nil {
		t.Fatalf("UpsertTaskAlias initial: %v", err)
	}

	var dbCanon1, dbHLC1 string
	if err := st.db.QueryRowContext(ctx, `SELECT canonical_key, hlc FROM task_aliases WHERE alias_key = 'alias:1'`).Scan(&dbCanon1, &dbHLC1); err != nil {
		t.Fatalf("read task_aliases #1: %v", err)
	}
	cacheCanon1, cacheHLC1 := readCacheAlias("alias:1")
	ops1 := countAliasOps()
	if len(ops1) != 1 {
		t.Fatalf("expected 1 alias SyncOp after initial upsert, got %d", len(ops1))
	}
	var opAlias1 domain.TaskAlias
	if err := json.Unmarshal([]byte(ops1[0].ValueJSON), &opAlias1); err != nil {
		t.Fatalf("unmarshal SyncOp #1: %v", err)
	}
	if dbCanon1 != "canon:v1" || cacheCanon1 != "canon:v1" || opAlias1.CanonicalKey != "canon:v1" {
		t.Fatalf("canonical mismatch: db=%q cache=%q op=%q", dbCanon1, cacheCanon1, opAlias1.CanonicalKey)
	}
	if dbHLC1 == "" || dbHLC1 != cacheHLC1 || dbHLC1 != ops1[0].HLC || dbHLC1 != opAlias1.HLC {
		t.Fatalf("HLC mismatch across SQLite/cache/SyncOp: db=%q cache=%q op.HLC=%q payload.HLC=%q",
			dbHLC1, cacheHLC1, ops1[0].HLC, opAlias1.HLC)
	}

	// 2. Stale older HLC MUST NOT poison taskCache and MUST NOT emit a SyncOp.
	staleHLC := FormatHistoricalHLC(base.Add(-10*time.Second), 0, "host-old")
	if err := st.UpsertTaskAlias(ctx, domain.TaskAlias{
		AliasKey:     "alias:1",
		CanonicalKey: "canon:stale_poison",
		Reason:       "stale_replay",
		HLC:          staleHLC,
	}); err != nil {
		t.Fatalf("UpsertTaskAlias stale: %v", err)
	}

	var dbCanonAfterStale, dbHLCAfterStale string
	if err := st.db.QueryRowContext(ctx, `SELECT canonical_key, hlc FROM task_aliases WHERE alias_key = 'alias:1'`).Scan(&dbCanonAfterStale, &dbHLCAfterStale); err != nil {
		t.Fatalf("read task_aliases after stale: %v", err)
	}
	cacheCanonAfterStale, cacheHLCAfterStale := readCacheAlias("alias:1")
	opsAfterStale := countAliasOps()
	if dbCanonAfterStale != "canon:v1" || dbHLCAfterStale != dbHLC1 {
		t.Fatalf("SQLite overwritten by stale HLC: canon=%q hlc=%q", dbCanonAfterStale, dbHLCAfterStale)
	}
	if cacheCanonAfterStale != "canon:v1" || cacheHLCAfterStale != dbHLC1 {
		t.Fatalf("taskCache poisoned by stale HLC: canon=%q hlc=%q", cacheCanonAfterStale, cacheHLCAfterStale)
	}
	if len(opsAfterStale) != 1 {
		t.Fatalf("stale UpsertTaskAlias must NOT emit a SyncOp, got %d ops", len(opsAfterStale))
	}
	if resolved, err := st.ResolveCanonicalSyncKey(ctx, "alias:1"); err != nil || resolved != "canon:v1" {
		t.Fatalf("ResolveCanonicalSyncKey after stale = %q (%v), want canon:v1", resolved, err)
	}

	// 3. Valid newer explicit HLC MUST update SQLite, taskCache, and SyncOp with the EXACT same HLC.
	newerHLC := FormatHistoricalHLC(base.Add(60*time.Second), 7, "host-b")
	if err := st.UpsertTaskAlias(ctx, domain.TaskAlias{
		AliasKey:     "alias:1",
		CanonicalKey: "canon:v2",
		Reason:       "newer_merge",
		HLC:          newerHLC,
	}); err != nil {
		t.Fatalf("UpsertTaskAlias newer: %v", err)
	}

	var dbCanon2, dbHLC2 string
	if err := st.db.QueryRowContext(ctx, `SELECT canonical_key, hlc FROM task_aliases WHERE alias_key = 'alias:1'`).Scan(&dbCanon2, &dbHLC2); err != nil {
		t.Fatalf("read task_aliases #2: %v", err)
	}
	cacheCanon2, cacheHLC2 := readCacheAlias("alias:1")
	ops2 := countAliasOps()
	if len(ops2) != 2 {
		t.Fatalf("expected 2 alias SyncOps after newer upsert, got %d", len(ops2))
	}
	var opAlias2 domain.TaskAlias
	if err := json.Unmarshal([]byte(ops2[1].ValueJSON), &opAlias2); err != nil {
		t.Fatalf("unmarshal SyncOp #2: %v", err)
	}
	if dbCanon2 != "canon:v2" || cacheCanon2 != "canon:v2" || opAlias2.CanonicalKey != "canon:v2" {
		t.Fatalf("newer canonical mismatch: db=%q cache=%q op=%q", dbCanon2, cacheCanon2, opAlias2.CanonicalKey)
	}
	if dbHLC2 != newerHLC || cacheHLC2 != newerHLC || ops2[1].HLC != newerHLC || opAlias2.HLC != newerHLC {
		t.Fatalf("newer HLC mismatch: want=%q db=%q cache=%q op.HLC=%q payload.HLC=%q",
			newerHLC, dbHLC2, cacheHLC2, ops2[1].HLC, opAlias2.HLC)
	}

	// 4. Malformed HLC falls back to minting a fresh valid HLC before SQL, keeping all 3 layers identical.
	if err := st.UpsertTaskAlias(ctx, domain.TaskAlias{
		AliasKey:     "alias:bad-hlc",
		CanonicalKey: "canon:clean",
		Reason:       "invalid_hlc_fallback",
		HLC:          "not-a-valid-hlc",
	}); err != nil {
		t.Fatalf("UpsertTaskAlias invalid HLC: %v", err)
	}
	var dbBadHLC string
	if err := st.db.QueryRowContext(ctx, `SELECT hlc FROM task_aliases WHERE alias_key = 'alias:bad-hlc'`).Scan(&dbBadHLC); err != nil {
		t.Fatalf("read task_aliases bad-hlc: %v", err)
	}
	_, cacheBadHLC := readCacheAlias("alias:bad-hlc")
	ops3 := countAliasOps()
	if len(ops3) != 3 || !isValidHLCFormat(dbBadHLC) || dbBadHLC != cacheBadHLC || dbBadHLC != ops3[2].HLC {
		t.Fatalf("invalid HLC fallback mismatch: db=%q cache=%q ops=%d", dbBadHLC, cacheBadHLC, len(ops3))
	}
}

func TestWave28BackfillCorruptJSONGuards(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	const corruptPayload = `{corrupt-json-do-not-overwrite`

	validCR, _ := json.Marshal(domain.CodeReviewItem{ID: "cr-good", RepoName: "repo", LocalID: "10", Status: domain.CRStatusQueued})
	validAuto, _ := json.Marshal(domain.AutomationRule{ID: "auto-good", Name: "Good Rule", Enabled: true})
	validChat, _ := json.Marshal(domain.ChatSession{ID: "chat-good", Title: "Good Chat"})

	if _, err := st.db.ExecContext(ctx, `
INSERT INTO code_review_items(id, repo_key, local_id, status, mr_updated_at, updated_at, payload_json, sync_key)
VALUES ('cr-bad', 'rk', '1', 'queued', '', ?, ?, ''),
       ('cr-good', 'rk', '10', 'queued', '', ?, ?, '')
`, nowStr, corruptPayload, nowStr, string(validCR)); err != nil {
		t.Fatalf("seed code_review_items: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `
INSERT INTO automations(id, name, enabled, next_run_at, payload_json, created_at, updated_at, sync_key)
VALUES ('auto-bad', 'Bad', 1, '', ?, ?, ?, ''),
       ('auto-good', 'Good Rule', 1, '', ?, ?, ?, '')
`, corruptPayload, nowStr, nowStr, string(validAuto), nowStr, nowStr); err != nil {
		t.Fatalf("seed automations: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `
INSERT INTO chat_sessions(id, pinned, updated_at, payload_json, sync_key)
VALUES ('chat-bad', 0, ?, ?, ''),
       ('chat-good', 0, ?, ?, '')
`, nowStr, corruptPayload, nowStr, string(validChat)); err != nil {
		t.Fatalf("seed chat_sessions: %v", err)
	}

	if err := st.backfillCodeReviewsSyncKey(ctx); err != nil {
		t.Fatalf("backfillCodeReviewsSyncKey: %v", err)
	}
	if err := st.backfillAutomationsSyncKey(ctx); err != nil {
		t.Fatalf("backfillAutomationsSyncKey: %v", err)
	}
	if err := st.backfillChatSessionsSyncKey(ctx); err != nil {
		t.Fatalf("backfillChatSessionsSyncKey: %v", err)
	}

	assertRow := func(table, id, wantSK, wantPayloadSubstr string, exactPayload bool) {
		t.Helper()
		var sk, payload string
		if err := st.db.QueryRowContext(ctx, "SELECT sync_key, payload_json FROM "+table+" WHERE id = ?", id).Scan(&sk, &payload); err != nil {
			t.Fatalf("read %s/%s: %v", table, id, err)
		}
		if sk != wantSK {
			t.Fatalf("%s/%s sync_key = %q, want %q", table, id, sk, wantSK)
		}
		if exactPayload && payload != wantPayloadSubstr {
			t.Fatalf("%s/%s payload_json overwritten: got %q, want %q", table, id, payload, wantPayloadSubstr)
		}
	}

	assertRow("code_review_items", "cr-bad", "", corruptPayload, true)
	assertRow("code_review_items", "cr-good", "cr:rk:10", "", false)
	assertRow("automations", "auto-bad", "", corruptPayload, true)
	assertRow("automations", "auto-good", "auto:auto-good", "", false)
	assertRow("chat_sessions", "chat-bad", "", corruptPayload, true)
	assertRow("chat_sessions", "chat-good", "chat:chat-good", "", false)
}
