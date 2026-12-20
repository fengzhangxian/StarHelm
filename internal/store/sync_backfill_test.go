package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestBackfillTasksSyncKeyAvoidsUniqueCollisionWhenNewerRowReplacesExistingKey(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	olderAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	newerAt := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	sharedDesc := "dingtalk:cidTEST123:msgTEST456\n同步测试任务"

	olderTask := domain.Task{
		ID:             "tsk_older_holder",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "ext_old_1",
		DingTalkAnchor: "dingtalk:cidTEST123:msgTEST456",
		Title:          "旧任务持有 sync_key",
		Description:    sharedDesc,
		Status:         domain.StatusInbox,
		CreatedAt:      olderAt,
		UpdatedAt:      olderAt,
	}
	canonicalKey := ComputeTaskSyncKey(olderTask)
	olderTask.SyncKey = canonicalKey
	olderJSON, _ := json.Marshal(olderTask)

	newerTask := domain.Task{
		ID:             "tsk_6af7bbb9",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "ext_new_2",
		DingTalkAnchor: "dingtalk:cidTEST123:msgTEST456",
		Title:          "新任务缺少 sync_key 但锚点一致",
		Description:    sharedDesc,
		Status:         domain.StatusInbox,
		CreatedAt:      newerAt,
		UpdatedAt:      newerAt,
	}
	newerJSON, _ := json.Marshal(newerTask)

	// Simulate pre-existing UNIQUE index + older row holding canonicalKey + newer row with empty sync_key.
	if _, err := st.db.ExecContext(ctx, `
INSERT INTO tasks(id, source, external_id, sync_key, payload_json, status, queue_order, writeback_status, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, 0, '', ?, ?)`,
		olderTask.ID, string(olderTask.Source), olderTask.ExternalID, canonicalKey, string(olderJSON), string(olderTask.Status),
		olderAt.Format(time.RFC3339Nano), olderAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert older row: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `
INSERT INTO tasks(id, source, external_id, sync_key, payload_json, status, queue_order, writeback_status, created_at, updated_at)
VALUES(?, ?, ?, '', ?, ?, 0, '', ?, ?)`,
		newerTask.ID, string(newerTask.Source), newerTask.ExternalID, string(newerJSON), string(newerTask.Status),
		newerAt.Format(time.RFC3339Nano), newerAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert newer row: %v", err)
	}

	// Previously failed with: store: update task sync_key tsk_6af7bbb9: UNIQUE constraint failed: tasks.sync_key (2067)
	if err := st.backfillTasksSyncKeyAndRuntime(ctx); err != nil {
		t.Fatalf("backfillTasksSyncKeyAndRuntime failed: %v", err)
	}

	gotNewer, err := st.GetTask(ctx, newerTask.ID)
	if err != nil || gotNewer == nil {
		t.Fatalf("GetTask newer: %v", err)
	}
	if gotNewer.SyncKey != canonicalKey {
		t.Fatalf("expected newer task to own canonical key %q, got %q", canonicalKey, gotNewer.SyncKey)
	}
	if gotNewer.Status != domain.StatusInbox {
		t.Fatalf("expected newer task status inbox, got %s", gotNewer.Status)
	}

	gotOlder, err := st.GetTask(ctx, olderTask.ID)
	if err != nil || gotOlder == nil {
		t.Fatalf("GetTask older: %v", err)
	}
	if gotOlder.SyncKey == "" || gotOlder.SyncKey == canonicalKey {
		t.Fatalf("expected older duplicate task to receive unique alias key, got %q", gotOlder.SyncKey)
	}
	if gotOlder.Status != domain.StatusArchived {
		t.Fatalf("expected older duplicate task archived, got %s", gotOlder.Status)
	}

	resolved, err := st.ResolveCanonicalSyncKey(ctx, gotOlder.SyncKey)
	if err != nil || resolved != canonicalKey {
		t.Fatalf("expected alias %q to resolve to %q, got %q (err=%v)", gotOlder.SyncKey, canonicalKey, resolved, err)
	}
}
