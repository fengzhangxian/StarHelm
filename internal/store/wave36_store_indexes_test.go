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

func explainQueryPlanLines(t *testing.T, st *Store, query string, args ...any) []string {
	t.Helper()
	rows, err := st.rdb().QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed for %q: %v", query, err)
	}
	defer rows.Close()

	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan EXPLAIN QUERY PLAN: %v", err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate EXPLAIN QUERY PLAN: %v", err)
	}
	return lines
}

func hasBareTableScan(planLines []string, table string) bool {
	prefix := "SCAN " + table
	for _, line := range planLines {
		if line == prefix || strings.HasPrefix(line, prefix+" ") {
			if !strings.Contains(line, "USING INDEX") && !strings.Contains(line, "USING COVERING INDEX") {
				return true
			}
		}
	}
	return false
}

func planUsesIndex(planLines []string, indexName string) bool {
	for _, line := range planLines {
		if strings.Contains(line, indexName) {
			return true
		}
	}
	return false
}

func TestWave36ExplainQueryPlansUseTargetedIndexes(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Verify all 4 Wave-36 targeted indexes exist in sqlite_master.
	for _, idx := range []string{
		"idx_chat_messages_blobs",
		"idx_sync_tombstones_deleted_at",
		"idx_writeback_created_at",
		"idx_att_blobs_created",
	} {
		var name string
		if err := st.rdb().QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&name); err != nil || name != idx {
			t.Fatalf("expected index %q to exist in sqlite_master, err=%v", idx, err)
		}
	}

	// Seed realistic rows so SQLite's query planner chooses the production index paths.
	now := time.Now().UTC()
	sess := domain.ChatSession{ID: "cs_plan_1", Title: "Plan Test", CreatedAt: now, UpdatedAt: now}
	if err := st.SaveChatSession(ctx, sess); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}
	for i := 0; i < 30; i++ {
		msg := domain.ChatMessage{
			ID:        fmt.Sprintf("cm_plain_%d", i),
			SessionID: sess.ID,
			Role:      "user",
			Content:   "no blobs here",
			CreatedAt: now.Add(time.Duration(i) * time.Second),
		}
		if i == 0 {
			msg.Attachments = []domain.ChatAttachment{{
				ID:         "att_blob_0",
				Name:       "shot.png",
				BlobSHA256: strings.Repeat("a", 64),
			}}
		}
		if err := st.SaveChatMessage(ctx, msg); err != nil {
			t.Fatalf("SaveChatMessage %d: %v", i, err)
		}
	}

	task := domain.Task{
		ID:        "task_plan_1",
		Source:    domain.SourceLocal,
		Title:     "Attachment Plan Task",
		Status:    domain.StatusRunning,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	for i := 0; i < 20; i++ {
		blob := ""
		if i < 3 {
			blob = fmt.Sprintf("%064x", i+1)
		}
		if _, err := st.db.ExecContext(ctx, `
INSERT INTO task_attachments(id, task_id, name, stored_path, size_bytes, mime_type, delivered, blob_sha256, created_at)
VALUES(?, ?, ?, ?, ?, 'image/png', 0, ?, ?)
`, fmt.Sprintf("att_%d", i), task.ID, fmt.Sprintf("f_%d.png", i), fmt.Sprintf("/tmp/f_%d.png", i), 1024, blob, now.Add(time.Duration(i)*time.Second).Format(time.RFC3339Nano)); err != nil {
			t.Fatalf("insert task_attachment %d: %v", i, err)
		}
	}
	for i := 0; i < 20; i++ {
		ts := now.Add(-time.Duration(i) * 24 * time.Hour).Format(time.RFC3339Nano)
		if _, err := st.db.ExecContext(ctx, `
INSERT INTO sync_tombstones(entity_type, sync_key, deleted_hlc, deleted_at)
VALUES('task', ?, ?, ?)
`, fmt.Sprintf("local:tb_%d", i), fmt.Sprintf("%013d-0001-h", i+1), ts); err != nil {
			t.Fatalf("insert sync_tombstones %d: %v", i, err)
		}
		if _, err := st.db.ExecContext(ctx, `
INSERT INTO writeback_ledger(idempotency_key, task_id, source, external_id, content, created_at)
VALUES(?, ?, 'local', ?, 'done', ?)
`, fmt.Sprintf("wb_%d", i), task.ID, fmt.Sprintf("ext_%d", i), ts); err != nil {
			t.Fatalf("insert writeback_ledger %d: %v", i, err)
		}
	}
	if _, err := st.db.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatalf("ANALYZE: %v", err)
	}

	// 1. chat_messages blob_sha256s partial index.
	chatPlan := explainQueryPlanLines(t, st, `SELECT blob_sha256s FROM chat_messages WHERE blob_sha256s != ''`)
	if hasBareTableScan(chatPlan, "chat_messages") || !planUsesIndex(chatPlan, "idx_chat_messages_blobs") {
		t.Fatalf("expected chat_messages query to use idx_chat_messages_blobs without bare SCAN chat_messages, got plan: %v", chatPlan)
	}

	// 2. sync_tombstones prune query & delete.
	cutoff := now.Add(-7 * 24 * time.Hour).Format(time.RFC3339Nano)
	tbSelectPlan := explainQueryPlanLines(t, st, `SELECT entity_type, sync_key FROM sync_tombstones WHERE deleted_at < ?`, cutoff)
	if hasBareTableScan(tbSelectPlan, "sync_tombstones") || !planUsesIndex(tbSelectPlan, "idx_sync_tombstones_deleted_at") {
		t.Fatalf("expected sync_tombstones SELECT to use idx_sync_tombstones_deleted_at without SCAN sync_tombstones, got plan: %v", tbSelectPlan)
	}
	tbDeletePlan := explainQueryPlanLines(t, st, `DELETE FROM sync_tombstones WHERE deleted_at < ?`, cutoff)
	if hasBareTableScan(tbDeletePlan, "sync_tombstones") || !planUsesIndex(tbDeletePlan, "idx_sync_tombstones_deleted_at") {
		t.Fatalf("expected sync_tombstones DELETE to use idx_sync_tombstones_deleted_at without SCAN sync_tombstones, got plan: %v", tbDeletePlan)
	}

	// 3. writeback_ledger prune delete.
	wbDeletePlan := explainQueryPlanLines(t, st, `
DELETE FROM writeback_ledger
WHERE created_at < ?
  AND (
      NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = writeback_ledger.task_id)
      OR EXISTS (SELECT 1 FROM tasks t WHERE t.id = writeback_ledger.task_id AND t.status IN ('done', 'archived', 'cancelled'))
  )`, cutoff)
	if hasBareTableScan(wbDeletePlan, "writeback_ledger") || !planUsesIndex(wbDeletePlan, "idx_writeback_created_at") {
		t.Fatalf("expected writeback_ledger DELETE to use idx_writeback_created_at without SCAN writeback_ledger, got plan: %v", wbDeletePlan)
	}

	// 4. ListUploadableAttachments indexed scan (and pre-sorted by created_at DESC).
	attPlan := explainQueryPlanLines(t, st, `
SELECT a.id, a.task_id, a.name, a.stored_path, a.size_bytes, a.mime_type, a.delivered, a.blob_sha256, a.created_at
FROM task_attachments a
INNER JOIN tasks t ON t.id = a.task_id
WHERE t.status != 'archived'
  AND a.blob_sha256 != ''
  AND a.stored_path != ''
ORDER BY a.created_at DESC`)
	if hasBareTableScan(attPlan, "task_attachments") || hasBareTableScan(attPlan, "a") || !planUsesIndex(attPlan, "idx_att_blobs_created") {
		t.Fatalf("expected ListUploadableAttachments to use idx_att_blobs_created without bare table scan, got plan: %v", attPlan)
	}
	for _, line := range attPlan {
		if strings.Contains(line, "USE TEMP B-TREE FOR ORDER BY") {
			t.Fatalf("expected ListUploadableAttachments to avoid temp B-tree sort via idx_att_blobs_created, got plan: %v", attPlan)
		}
	}
}

func TestWave36ChatMessageBlobSHA256sBackfillWritersAndFailClosed(t *testing.T) {
	ctx := context.Background()

	// 1. Unit-test helper normalization, dedup, sorting, and filtering.
	h1 := strings.Repeat("b", 64)
	h2 := strings.Repeat("a", 64)
	gotCSV := extractChatMessageBlobSHA256s([]domain.ChatAttachment{
		{ID: "1", BlobSHA256: "sha256:" + strings.ToUpper(h1)},
		{ID: "2", BlobSHA256: "blobs/" + h2 + ".enc"},
		{ID: "3", BlobSHA256: "blob:" + h1}, // duplicate of h1
		{ID: "4", BlobSHA256: "not-a-valid-hash"},
		{ID: "5", BlobSHA256: ""},
	})
	wantCSV := h2 + "," + h1
	if gotCSV != wantCSV {
		t.Fatalf("extractChatMessageBlobSHA256s = %q, want %q", gotCSV, wantCSV)
	}

	// 2. Legacy DB backfill on Open(): recreate chat_messages without blob_sha256s and remove flag.
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open initial: %v", err)
	}
	now := time.Now().UTC()
	legacyHash1 := strings.Repeat("1", 64)
	legacyHash2 := strings.Repeat("2", 64)
	legacyMsgWithBlobs := domain.ChatMessage{
		ID:        "cm_legacy_blob",
		SessionID: "cs_legacy",
		Role:      "user",
		Content:   "legacy attachment message",
		CreatedAt: now,
		Attachments: []domain.ChatAttachment{
			{ID: "la1", Name: "b.png", BlobSHA256: "sha256:" + strings.ToUpper(legacyHash2)},
			{ID: "la2", Name: "a.png", BlobSHA256: legacyHash1},
			{ID: "la3", Name: "dup.png", BlobSHA256: legacyHash2},
		},
	}
	legacyMsgPlain := domain.ChatMessage{
		ID:        "cm_legacy_plain",
		SessionID: "cs_legacy",
		Role:      "assistant",
		Content:   "plain reply mentioning hash " + strings.Repeat("9", 64),
		CreatedAt: now.Add(time.Second),
	}
	rawWithBlobs, _ := json.Marshal(legacyMsgWithBlobs)
	rawPlain, _ := json.Marshal(legacyMsgPlain)

	for _, stmt := range []string{
		`DROP INDEX IF EXISTS idx_chat_messages_blobs`,
		`DROP TABLE chat_messages`,
		`CREATE TABLE chat_messages (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			created_at TEXT NOT NULL,
			payload_json TEXT NOT NULL
		)`,
		`DELETE FROM kv_settings WHERE key = 'chat_messages_blob_sha256s_v1'`,
	} {
		if _, err := st.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("setup legacy schema (%s): %v", stmt, err)
		}
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO chat_messages(id, session_id, created_at, payload_json) VALUES(?, ?, ?, ?)`,
		legacyMsgWithBlobs.ID, legacyMsgWithBlobs.SessionID, now.Format(chatSortTimeLayout), string(rawWithBlobs)); err != nil {
		t.Fatalf("insert legacy blob row: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO chat_messages(id, session_id, created_at, payload_json) VALUES(?, ?, ?, ?)`,
		legacyMsgPlain.ID, legacyMsgPlain.SessionID, now.Add(time.Second).Format(chatSortTimeLayout), string(rawPlain)); err != nil {
		t.Fatalf("insert legacy plain row: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close before legacy reopen: %v", err)
	}

	// Re-open triggers idempotent ALTER TABLE + one-time backfill + partial index.
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("Open legacy upgrade: %v", err)
	}
	defer st2.Close()

	if !st2.hasColumn(ctx, "chat_messages", "blob_sha256s") {
		t.Fatalf("expected chat_messages.blob_sha256s column after migration")
	}
	var gotLegacyCol, gotPlainCol, flagVal string
	if err := st2.rdb().QueryRowContext(ctx, `SELECT blob_sha256s FROM chat_messages WHERE id = ?`, legacyMsgWithBlobs.ID).Scan(&gotLegacyCol); err != nil {
		t.Fatalf("read backfilled blob_sha256s: %v", err)
	}
	if gotLegacyCol != legacyHash1+","+legacyHash2 {
		t.Fatalf("backfilled blob_sha256s = %q, want %q", gotLegacyCol, legacyHash1+","+legacyHash2)
	}
	if err := st2.rdb().QueryRowContext(ctx, `SELECT blob_sha256s FROM chat_messages WHERE id = ?`, legacyMsgPlain.ID).Scan(&gotPlainCol); err != nil {
		t.Fatalf("read plain blob_sha256s: %v", err)
	}
	if gotPlainCol != "" {
		t.Fatalf("expected plain legacy message to have empty blob_sha256s, got %q", gotPlainCol)
	}
	if err := st2.rdb().QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'chat_messages_blob_sha256s_v1'`).Scan(&flagVal); err != nil || strings.TrimSpace(flagVal) == "" {
		t.Fatalf("expected chat_messages_blob_sha256s_v1 flag set in kv_settings, got %q err=%v", flagVal, err)
	}

	refsAfterBackfill, err := st2.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes after backfill: %v", err)
	}
	if !refsAfterBackfill[legacyHash1] || !refsAfterBackfill[legacyHash2] {
		t.Fatalf("expected legacy hashes in ListReferencedBlobHashes, got %+v", refsAfterBackfill)
	}

	// Verify one-time flag prevents redundant full-table backfill on subsequent startups.
	sentinelHash := strings.Repeat("e", 64)
	sentinelMsg := domain.ChatMessage{
		ID:        "cm_raw_unbackfilled",
		SessionID: "cs_legacy",
		Role:      "user",
		Content:   "inserted out of band",
		CreatedAt: now.Add(2 * time.Second),
		Attachments: []domain.ChatAttachment{
			{ID: "sa1", BlobSHA256: sentinelHash},
		},
	}
	rawSentinel, _ := json.Marshal(sentinelMsg)
	if _, err := st2.db.ExecContext(ctx, `INSERT INTO chat_messages(id, session_id, created_at, payload_json, blob_sha256s) VALUES(?, ?, ?, ?, '')`,
		sentinelMsg.ID, sentinelMsg.SessionID, now.Add(2*time.Second).Format(chatSortTimeLayout), string(rawSentinel)); err != nil {
		t.Fatalf("insert sentinel row: %v", err)
	}
	if err := st2.Close(); err != nil {
		t.Fatalf("Close st2: %v", err)
	}
	st3, err := Open(dir)
	if err != nil {
		t.Fatalf("Open st3 (subsequent startup): %v", err)
	}
	defer st3.Close()
	var sentinelCol string
	if err := st3.rdb().QueryRowContext(ctx, `SELECT blob_sha256s FROM chat_messages WHERE id = ?`, sentinelMsg.ID).Scan(&sentinelCol); err != nil {
		t.Fatalf("read sentinel blob_sha256s: %v", err)
	}
	if sentinelCol != "" {
		t.Fatalf("expected one-time migration guard to skip backfill on subsequent launch, but got %q", sentinelCol)
	}

	// 3. SaveChatMessage writer (insert + conflict update).
	saveHash1 := strings.Repeat("3", 64)
	saveHash2 := strings.Repeat("4", 64)
	savedMsg := domain.ChatMessage{
		ID:        "cm_saved_1",
		SessionID: "cs_w36",
		Role:      "user",
		Content:   "saved via SaveChatMessage",
		CreatedAt: now.Add(3 * time.Second),
		Attachments: []domain.ChatAttachment{
			{ID: "a1", Name: "img.png", BlobSHA256: strings.ToUpper(saveHash1)},
		},
	}
	if err := st3.SaveChatMessage(ctx, savedMsg); err != nil {
		t.Fatalf("SaveChatMessage: %v", err)
	}
	var savedCol string
	if err := st3.rdb().QueryRowContext(ctx, `SELECT blob_sha256s FROM chat_messages WHERE id = ?`, savedMsg.ID).Scan(&savedCol); err != nil {
		t.Fatalf("query saved blob_sha256s: %v", err)
	}
	if savedCol != saveHash1 {
		t.Fatalf("SaveChatMessage blob_sha256s = %q, want %q", savedCol, saveHash1)
	}
	// Update same message ID with a new hash to verify ON CONFLICT updates blob_sha256s.
	savedMsg.Attachments = []domain.ChatAttachment{{ID: "a2", Name: "img2.png", BlobSHA256: "sha256:" + saveHash2}}
	if err := st3.SaveChatMessage(ctx, savedMsg); err != nil {
		t.Fatalf("SaveChatMessage update: %v", err)
	}
	if err := st3.rdb().QueryRowContext(ctx, `SELECT blob_sha256s FROM chat_messages WHERE id = ?`, savedMsg.ID).Scan(&savedCol); err != nil {
		t.Fatalf("query updated blob_sha256s: %v", err)
	}
	if savedCol != saveHash2 {
		t.Fatalf("SaveChatMessage ON CONFLICT blob_sha256s = %q, want %q", savedCol, saveHash2)
	}

	// 4. Remote chat message op apply writer.
	if err := st3.SaveChatSession(ctx, domain.ChatSession{
		ID:        "cs_remote_1",
		SyncKey:   "chat:cs_remote_1",
		Title:     "Remote Chat",
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveChatSession remote: %v", err)
	}
	remoteHash := strings.Repeat("5", 64)
	remoteMsg := domain.ChatMessage{
		ID:        "cm_remote_1",
		SessionID: "cs_remote_1",
		Role:      "user",
		Content:   "from remote host",
		CreatedAt: now.Add(4 * time.Second),
		Attachments: []domain.ChatAttachment{
			{ID: "ra1", Name: "remote.png", BlobSHA256: "blobs/" + strings.ToUpper(remoteHash) + ".enc"},
		},
	}
	remoteRaw, _ := json.Marshal(remoteMsg)
	futureHLC := fmt.Sprintf("%013d-0001-host-remote", now.Add(time.Hour).UnixMilli())
	if _, err := st3.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{{
		OpID:       "op-w36-chat-msg-1",
		HLC:        futureHLC,
		HostID:     "host-remote",
		EntityType: "chat",
		EntityKey:  "chat:cs_remote_1",
		Field:      "msg:" + remoteMsg.ID,
		OpKind:     "set",
		ValueJSON:  string(remoteRaw),
	}}); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}
	var remoteCol string
	if err := st3.rdb().QueryRowContext(ctx, `SELECT blob_sha256s FROM chat_messages WHERE id = ?`, remoteMsg.ID).Scan(&remoteCol); err != nil {
		t.Fatalf("query remote blob_sha256s: %v", err)
	}
	if remoteCol != remoteHash {
		t.Fatalf("remote apply blob_sha256s = %q, want %q", remoteCol, remoteHash)
	}

	refsAll, err := st3.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes all: %v", err)
	}
	for _, want := range []string{legacyHash1, legacyHash2, saveHash2, remoteHash} {
		if !refsAll[want] {
			t.Fatalf("expected hash %s in ListReferencedBlobHashes, got %+v", want, refsAll)
		}
	}
	if refsAll[saveHash1] {
		t.Fatalf("did not expect replaced hash %s to remain in ListReferencedBlobHashes", saveHash1)
	}

	// 5. Dropping chat_messages still fails closed.
	if _, err := st3.db.ExecContext(ctx, `DROP TABLE chat_messages`); err != nil {
		t.Fatalf("DROP TABLE chat_messages: %v", err)
	}
	refsFail, err := st3.ListReferencedBlobHashes(ctx)
	if err == nil {
		t.Fatalf("expected error when chat_messages is dropped, got nil (refs=%+v)", refsFail)
	}
	if refsFail != nil {
		t.Fatalf("expected nil refs map (fail-closed) when chat_messages is dropped, got %+v", refsFail)
	}
}
