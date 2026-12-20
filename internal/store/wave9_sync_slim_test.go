package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave9MarkSyncOpsUploadedSlimmingAndCoalescing(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	enableTestSyncRecorder(st, "host-a")

	// 1. Rapid setting writes coalesce pending (uploaded = 0) ops for same (entity_key, field).
	for i := 0; i < 5; i++ {
		if err := st.SetKV(ctx, "dingtalk_fallback_cursor", fmt.Sprintf("2026-12-20T10:0%d:00Z", i)); err != nil {
			t.Fatalf("SetKV %d: %v", i, err)
		}
	}
	pending, err := st.ListPendingSyncOps(ctx, 50)
	if err != nil {
		t.Fatalf("ListPendingSyncOps: %v", err)
	}
	settingCnt := 0
	var lastVal string
	for _, op := range pending {
		if op.EntityType == "setting" && op.EntityKey == "kv:dingtalk_fallback_cursor" {
			settingCnt++
			lastVal = op.ValueJSON
		}
	}
	if settingCnt != 1 {
		t.Fatalf("expected rapid setting writes coalesced to 1 pending op, got %d", settingCnt)
	}
	if !strings.Contains(lastVal, "10:04:00Z") {
		t.Fatalf("expected coalesced setting op to carry latest value, got %s", lastVal)
	}

	// 2. Append known task op, unknown forward-compat op, and two blob_ref ops for same (entity_key, field).
	now := time.Now().UTC()
	opsToAdd := []domain.SyncOp{
		{
			OpID: "op-known-task", HLC: FormatHistoricalHLC(now, 10, "host-a"), HostID: "host-a",
			EntityType: "task", EntityKey: "local:t1", Field: "title", OpKind: "set",
			ValueJSON: `"hello"`, CreatedAt: now,
		},
		{
			OpID: "op-unknown-fwd", HLC: FormatHistoricalHLC(now, 11, "host-a"), HostID: "host-a",
			EntityType: "future_entity_v9", EntityKey: "fe:1", Field: "payload", OpKind: "set",
			ValueJSON: `{"v":9}`, CreatedAt: now,
		},
		{
			OpID: "op-blob-old", HLC: FormatHistoricalHLC(now, 12, "host-a"), HostID: "host-a",
			EntityType: "blob_ref", EntityKey: "local:t1", Field: "att:a1", OpKind: "set",
			ValueJSON: `{"blobSha256":"` + strings.Repeat("1", 64) + `"}`, Uploaded: true, CreatedAt: now,
		},
		{
			OpID: "op-blob-new", HLC: FormatHistoricalHLC(now, 13, "host-a"), HostID: "host-a",
			EntityType: "blob_ref", EntityKey: "local:t1", Field: "att:a1", OpKind: "set",
			ValueJSON: `{"blobSha256":"` + strings.Repeat("2", 64) + `"}`, CreatedAt: now,
		},
	}
	if err := st.AppendSyncOps(ctx, opsToAdd); err != nil {
		t.Fatalf("AppendSyncOps: %v", err)
	}
	// Inserting op-blob-new must already have deduplicated older uploaded op-blob-old.
	var oldBlobCnt int
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE op_id = 'op-blob-old'`).Scan(&oldBlobCnt)
	if oldBlobCnt != 0 {
		t.Fatalf("expected AppendSyncOpsTx to dedupe older uploaded blob_ref op-blob-old, got count=%d", oldBlobCnt)
	}

	// Mark all pending ops uploaded -> known ops deleted, unknown + blob_ref preserved with uploaded = 1,
	// and MutationSeq MUST NOT bump (while SyncOpsSeq DOES bump).
	allPending, err := st.ListPendingSyncOps(ctx, 100)
	if err != nil {
		t.Fatalf("ListPendingSyncOps: %v", err)
	}
	ids := make([]string, 0, len(allPending))
	for _, op := range allPending {
		ids = append(ids, op.OpID)
	}
	mutBefore := st.MutationSeq()
	opsSeqBefore := st.SyncOpsSeq()
	if err := st.MarkSyncOpsUploaded(ctx, ids); err != nil {
		t.Fatalf("MarkSyncOpsUploaded: %v", err)
	}
	if st.MutationSeq() != mutBefore {
		t.Fatalf("MarkSyncOpsUploaded must not bump MutationSeq: before=%d after=%d", mutBefore, st.MutationSeq())
	}
	if st.SyncOpsSeq() <= opsSeqBefore {
		t.Fatalf("MarkSyncOpsUploaded must bump SyncOpsSeq: before=%d after=%d", opsSeqBefore, st.SyncOpsSeq())
	}

	var knownCnt, unknownCnt, blobCnt int
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE op_id = 'op-known-task' OR entity_type = 'setting'`).Scan(&knownCnt)
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE op_id = 'op-unknown-fwd' AND uploaded = 1`).Scan(&unknownCnt)
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE op_id = 'op-blob-new' AND uploaded = 1`).Scan(&blobCnt)
	if knownCnt != 0 {
		t.Fatalf("expected uploaded known-schema non-blob_ref ops immediately deleted, got %d", knownCnt)
	}
	if unknownCnt != 1 || blobCnt != 1 {
		t.Fatalf("expected unknown (%d) and blob_ref (%d) preserved with uploaded=1", unknownCnt, blobCnt)
	}

	// Uploading a newer blob_ref for same (entity_key, field) deduplicates op-blob-new.
	newerBlob := domain.SyncOp{
		OpID: "op-blob-v3", HLC: FormatHistoricalHLC(now.Add(time.Second), 14, "host-a"), HostID: "host-a",
		EntityType: "blob_ref", EntityKey: "local:t1", Field: "att:a1", OpKind: "set",
		ValueJSON: `{"blobSha256":"` + strings.Repeat("3", 64) + `"}`, CreatedAt: now.Add(time.Second),
	}
	// Insert directly via SQL to test MarkSyncOpsUploaded dedupe path specifically.
	if _, err := st.db.ExecContext(ctx, `
INSERT INTO sync_ops(op_id, hlc, host_id, entity_type, entity_key, field, op_kind, value_json, uploaded, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		newerBlob.OpID, newerBlob.HLC, newerBlob.HostID, newerBlob.EntityType, newerBlob.EntityKey,
		newerBlob.Field, newerBlob.OpKind, newerBlob.ValueJSON, newerBlob.CreatedAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert op-blob-v3: %v", err)
	}
	if err := st.MarkSyncOpsUploaded(ctx, []string{newerBlob.OpID}); err != nil {
		t.Fatalf("MarkSyncOpsUploaded v3: %v", err)
	}
	var totalBlobRows int
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE entity_type = 'blob_ref' AND entity_key = 'local:t1' AND field = 'att:a1'`).Scan(&totalBlobRows)
	if totalBlobRows != 1 {
		t.Fatalf("expected exactly 1 blob_ref row after MarkSyncOpsUploaded dedupe, got %d", totalBlobRows)
	}
}

func TestWave9SQLitePragmasScreenShortCircuitAndMetadataPruning(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	enableTestSyncRecorder(st, "host-a")

	// 1. Verify SQLite WAL & readDB PRAGMAs.
	var walAuto, jSizeLimit, readCacheSize int64
	if err := st.db.QueryRowContext(ctx, `PRAGMA wal_autocheckpoint`).Scan(&walAuto); err != nil || walAuto != 1000 {
		t.Fatalf("expected wal_autocheckpoint=1000, got %d (err=%v)", walAuto, err)
	}
	if err := st.db.QueryRowContext(ctx, `PRAGMA journal_size_limit`).Scan(&jSizeLimit); err != nil || jSizeLimit != 8388608 {
		t.Fatalf("expected journal_size_limit=8388608, got %d (err=%v)", jSizeLimit, err)
	}
	if err := st.rdb().QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&readCacheSize); err != nil || readCacheSize != -4000 {
		t.Fatalf("expected readDB cache_size=-4000, got %d (err=%v)", readCacheSize, err)
	}

	// 2. SaveTaskScreen short-circuit when cache already holds identical screen.
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-scr", SyncKey: "local:t-scr", Source: domain.SourceLocal, Title: "Screen Task", Status: domain.StatusRunning,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := st.SaveTaskScreen(ctx, "t-scr", "line 1\nline 2"); err != nil {
		t.Fatalf("SaveTaskScreen first: %v", err)
	}
	// Warm task cache via GetTaskScreen.
	if got, err := st.GetTaskScreen(ctx, "t-scr"); err != nil || got != "line 1\nline 2" {
		t.Fatalf("GetTaskScreen: got=%q err=%v", got, err)
	}
	seqBefore := st.MutationSeq()
	if err := st.SaveTaskScreen(ctx, "t-scr", "line 1\nline 2"); err != nil {
		t.Fatalf("SaveTaskScreen identical: %v", err)
	}
	if st.MutationSeq() != seqBefore {
		t.Fatalf("expected identical SaveTaskScreen to short-circuit without bumping MutationSeq: before=%d after=%d", seqBefore, st.MutationSeq())
	}
	if err := st.SaveTaskScreen(ctx, "t-scr", "line 1\nline 2\nline 3"); err != nil {
		t.Fatalf("SaveTaskScreen changed: %v", err)
	}
	if st.MutationSeq() <= seqBefore {
		t.Fatalf("expected changed SaveTaskScreen to persist and bump MutationSeq")
	}

	// 3. CodeReview ExportBaselineOps strips DiffPreview while keeping metadata/summary/findings/files.
	old10d := time.Now().UTC().Add(-10 * 24 * time.Hour)
	recent2d := time.Now().UTC().Add(-2 * 24 * time.Hour)
	passedOld := domain.CodeReviewItem{
		ID: "cr-passed-old", RepoID: "r1", RepoName: "repo1", LocalID: "101",
		Title: "Old Passed MR", Status: domain.CRStatusPassed, Verdict: "pass",
		Summary: "Looks good", DiffPreview: strings.Repeat("DIFF-LINE\n", 200),
		Files: []domain.CodeReviewDiffFileStat{{Path: "main.go", Added: 5}},
		Findings: []domain.CodeReviewFinding{{Title: "Minor nit", FilePath: "main.go"}},
		CreatedAt: old10d, UpdatedAt: old10d,
	}
	closedOld := domain.CodeReviewItem{
		ID: "cr-closed-old", RepoID: "r1", RepoName: "repo1", LocalID: "102",
		Title: "Old Closed MR", Status: domain.CRStatusClosed,
		DiffPreview: "old-closed-diff-preview",
		CreatedAt: old10d, UpdatedAt: old10d,
	}
	passedRecent := domain.CodeReviewItem{
		ID: "cr-passed-recent", RepoID: "r1", RepoName: "repo1", LocalID: "103",
		Title: "Recent Passed MR", Status: domain.CRStatusPassed,
		DiffPreview: "recent-passed-diff-preview",
		CreatedAt: recent2d, UpdatedAt: recent2d,
	}
	activeOld := domain.CodeReviewItem{
		ID: "cr-active-old", RepoID: "r1", RepoName: "repo1", LocalID: "104",
		Title: "Old Awaiting MR", Status: domain.CRStatusAwaitingConfirm,
		DiffPreview: "active-diff-preview",
		CreatedAt: old10d, UpdatedAt: old10d,
	}
	for _, cr := range []domain.CodeReviewItem{passedOld, closedOld, passedRecent, activeOld} {
		if err := st.UpsertCodeReview(ctx, cr); err != nil {
			t.Fatalf("UpsertCodeReview %s: %v", cr.ID, err)
		}
	}

	baselineOps, err := st.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	foundCR := false
	for _, op := range baselineOps {
		if op.EntityType == "code_review" && op.EntityKey == ComputeCodeReviewSyncKey(passedOld) {
			foundCR = true
			var dec domain.CodeReviewItem
			if err := json.Unmarshal([]byte(op.ValueJSON), &dec); err != nil {
				t.Fatalf("unmarshal code_review baseline op: %v", err)
			}
			if dec.DiffPreview != "" {
				t.Fatalf("expected DiffPreview stripped in ExportBaselineOps, got len=%d", len(dec.DiffPreview))
			}
			if dec.Verdict != "pass" || dec.Summary != "Looks good" || len(dec.Files) != 1 || len(dec.Findings) != 1 {
				t.Fatalf("expected code_review metadata/summary/files/findings intact, got %+v", dec)
			}
		}
	}
	if !foundCR {
		t.Fatalf("expected passedOld code_review op in ExportBaselineOps")
	}

	// 4. PruneStaleSyncMetadata prunes DiffPreview on terminal (>7d) code_review_items
	//    and prunes orphan task sync_field_clocks (while preserving active & tombstoned task clocks).
	if err := st.UpsertSyncTombstone(ctx, domain.SyncTombstone{
		EntityType: "task", SyncKey: "local:tomb-alive", DeletedHLC: "0001700000000-0001-host-a", DeletedAt: recent2d,
	}); err != nil {
		t.Fatalf("UpsertSyncTombstone: %v", err)
	}
	_, _ = st.db.ExecContext(ctx, `INSERT INTO sync_field_clocks(entity_type, entity_key, field, hlc) VALUES('task','local:tomb-alive','title','0001700000000-0001-host-a')`)
	_, _ = st.db.ExecContext(ctx, `INSERT INTO sync_field_clocks(entity_type, entity_key, field, hlc) VALUES('task','local:orphan-ghost','title','0001700000000-0001-host-a')`)

	if err := st.PruneStaleSyncMetadata(ctx, 30*24*time.Hour); err != nil {
		t.Fatalf("PruneStaleSyncMetadata: %v", err)
	}

	gotPassedOld, _ := st.GetCodeReview(ctx, "cr-passed-old")
	gotClosedOld, _ := st.GetCodeReview(ctx, "cr-closed-old")
	gotPassedRecent, _ := st.GetCodeReview(ctx, "cr-passed-recent")
	gotActiveOld, _ := st.GetCodeReview(ctx, "cr-active-old")
	if gotPassedOld == nil || gotPassedOld.DiffPreview != "" || gotPassedOld.Summary != "Looks good" {
		t.Fatalf("expected cr-passed-old DiffPreview pruned and Summary intact, got %+v", gotPassedOld)
	}
	if gotClosedOld == nil || gotClosedOld.DiffPreview != "" {
		t.Fatalf("expected cr-closed-old DiffPreview pruned, got %+v", gotClosedOld)
	}
	if gotPassedRecent == nil || gotPassedRecent.DiffPreview != "recent-passed-diff-preview" {
		t.Fatalf("expected recent passed DiffPreview preserved, got %+v", gotPassedRecent)
	}
	if gotActiveOld == nil || gotActiveOld.DiffPreview != "active-diff-preview" {
		t.Fatalf("expected non-terminal DiffPreview preserved, got %+v", gotActiveOld)
	}

	if clk, _ := st.GetFieldClock(ctx, "task", "local:orphan-ghost", "title"); clk != "" {
		t.Fatalf("expected orphan task sync_field_clock pruned, got %q", clk)
	}
	if clk, _ := st.GetFieldClock(ctx, "task", "local:t-scr", "title"); clk == "" {
		t.Fatalf("expected active task sync_field_clock preserved")
	}
	if clk, _ := st.GetFieldClock(ctx, "task", "local:tomb-alive", "title"); clk == "" {
		t.Fatalf("expected tombstoned task sync_field_clock preserved")
	}

	// 5. CheckpointAndReclaim succeeds cleanly.
	if err := st.CheckpointAndReclaim(ctx); err != nil {
		t.Fatalf("CheckpointAndReclaim: %v", err)
	}
}

func TestWave9CompactProcessedMsgIDsUnion(t *testing.T) {
	// Compact + Compact stays compact and merges max priority + order, capped at 1000.
	merged, changed := mergeProcessedMsgIDsKV(`{"ids":["m1","m2"],"p":[1,0]}`, `{"ids":["m1","m3"],"p":[3,2]}`, false)
	if !changed {
		t.Fatalf("expected changed=true")
	}
	if !strings.Contains(merged, `"ids"`) || strings.Contains(merged, `"order"`) {
		t.Fatalf("expected compact wire format for compact+compact merge, got %s", merged)
	}
	st, ok, isCompact := parseDTProcessedStateObj(merged)
	if !ok || !isCompact {
		t.Fatalf("expected parsed compact state, ok=%v isCompact=%v raw=%s", ok, isCompact, merged)
	}
	if st.Prios["m1"] != 3 || st.Prios["m2"] != 0 || st.Prios["m3"] != 2 || len(st.Order) != 3 {
		t.Fatalf("unexpected merged compact state: %+v", st)
	}
}
