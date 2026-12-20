package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func enableTestSyncRecorder(st *Store, hostID string) func() string {
	var seq int64
	baseMs := time.Now().UTC().UnixMilli()
	nextHLC := func() string {
		n := atomic.AddInt64(&seq, 1)
		return fmt.Sprintf("%013d-%04d-%s", baseMs, n, hostID)
	}
	st.SetSyncRecorder(hostID, nextHLC)
	return nextHLC
}

// 1. P0-1: SaveBatchMerge emits batch ops BEFORE subtasks, and remote peer resolves ParentBatchID
// (both in normal order and when subtask arrives before batch in the same chunk).
func TestSaveBatchMergeOrderAndForwardFKResolution(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store A: %v", err)
	}
	defer stA.Close()
	enableTestSyncRecorder(stA, "host-a")

	sub1 := domain.Task{
		ID: "sub-1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-101",
		Title: "Sub 1", Status: domain.StatusInbox,
	}
	sub2 := domain.Task{
		ID: "sub-2", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-102",
		Title: "Sub 2", Status: domain.StatusInbox,
	}
	if err := stA.SaveTask(ctx, sub1); err != nil {
		t.Fatalf("save sub1: %v", err)
	}
	if err := stA.SaveTask(ctx, sub2); err != nil {
		t.Fatalf("save sub2: %v", err)
	}
	// Mark initial creation ops as uploaded so we inspect only SaveBatchMerge ops.
	initOps, err := stA.ListPendingSyncOps(ctx, 500)
	if err != nil {
		t.Fatalf("list init ops: %v", err)
	}
	initIDs := make([]string, len(initOps))
	for i, op := range initOps {
		initIDs[i] = op.OpID
	}
	if err := stA.MarkSyncOpsUploaded(ctx, initIDs); err != nil {
		t.Fatalf("mark uploaded: %v", err)
	}

	batch := domain.Task{
		ID: "batch-local-1", Source: domain.SourceLocal, ExternalID: "batch-local-1",
		Title: "Batch Merge", Status: domain.StatusQueued,
		Subtasks: []domain.BatchSubtask{
			{TaskID: sub1.ID, Title: sub1.Title},
			{TaskID: sub2.ID, Title: sub2.Title},
		},
	}
	if err := stA.SaveBatchMerge(ctx, batch, []domain.Task{sub1, sub2}); err != nil {
		t.Fatalf("SaveBatchMerge: %v", err)
	}

	mergeOps, err := stA.ListPendingSyncOps(ctx, 500)
	if err != nil {
		t.Fatalf("list merge ops: %v", err)
	}
	firstBatchIdx := -1
	firstParentBatchIDIdx := -1
	var batchSyncKey string
	for i, op := range mergeOps {
		if op.EntityType == "task" && len(op.EntityKey) > 6 && op.EntityKey[:6] == "batch:" {
			if firstBatchIdx == -1 {
				firstBatchIdx = i
				batchSyncKey = op.EntityKey
			}
		}
		if op.EntityType == "task" && op.Field == "parent_batch_id" && firstParentBatchIDIdx == -1 {
			firstParentBatchIDIdx = i
		}
	}
	if firstBatchIdx == -1 || firstParentBatchIDIdx == -1 {
		t.Fatalf("expected both batch ops (%d) and parent_batch_id ops (%d)", firstBatchIdx, firstParentBatchIDIdx)
	}
	if firstBatchIdx >= firstParentBatchIDIdx {
		t.Fatalf("expected batch op (idx=%d) strictly before subtask parent_batch_id op (idx=%d)", firstBatchIdx, firstParentBatchIDIdx)
	}

	// Apply to Host B (normal order).
	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store B: %v", err)
	}
	defer stB.Close()
	allOps := append(initOps, mergeOps...)
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, allOps); err != nil {
		t.Fatalf("apply ops on B: %v", err)
	}
	batchBID, err := stB.ResolveTaskIDBySyncKey(ctx, batchSyncKey)
	if err != nil || batchBID == "" {
		t.Fatalf("expected batch task on B, got id=%q err=%v", batchBID, err)
	}
	sub1BID, _ := stB.ResolveTaskIDBySyncKey(ctx, "yunxiao:org1:YX-101")
	gotSub1, err := stB.GetTask(ctx, sub1BID)
	if err != nil || gotSub1 == nil {
		t.Fatalf("get sub1 on B: %v", err)
	}
	if gotSub1.ParentBatchID != batchBID {
		t.Fatalf("expected sub1.ParentBatchID=%q (local batch ID), got %q", batchBID, gotSub1.ParentBatchID)
	}

	// Also verify forward FK resolution when subtask parent_batch_id arrives BEFORE batch in the same chunk!
	stC, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store C: %v", err)
	}
	defer stC.Close()
	var subMergeOps, batchMergeOps []domain.SyncOp
	for _, op := range mergeOps {
		if op.EntityKey == batchSyncKey {
			batchMergeOps = append(batchMergeOps, op)
		} else {
			subMergeOps = append(subMergeOps, op)
		}
	}
	reversed := append(append([]domain.SyncOp(nil), initOps...), subMergeOps...)
	reversed = append(reversed, batchMergeOps...)
	if _, err := stC.ApplyRemoteSyncOpsBatchDetailed(ctx, reversed); err != nil {
		t.Fatalf("apply reversed ops on C: %v", err)
	}
	batchCID, _ := stC.ResolveTaskIDBySyncKey(ctx, batchSyncKey)
	sub1CID, _ := stC.ResolveTaskIDBySyncKey(ctx, "yunxiao:org1:YX-101")
	gotSub1C, _ := stC.GetTask(ctx, sub1CID)
	if gotSub1C == nil || gotSub1C.ParentBatchID != batchCID {
		t.Fatalf("expected forward FK resolved ParentBatchID=%q on C, got %+v", batchCID, gotSub1C)
	}
}

// 2. P0-1: Out-of-order blob_ref arriving before parent task is preserved without advancing clock,
// and materializes onto the new task when the parent task arrives.
func TestOutOfOrderBlobRefMaterializesOnTaskArrival(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	taskKey := "yunxiao:org1:YX-BLOB-1"
	blobHLC := "0001740000001-0001-host-a"
	payload := attachmentBlobRefPayload{
		ID:          "att-ooo-1",
		TaskSyncKey: taskKey,
		Name:        "spec.pdf",
		SizeBytes:   2048,
		MimeType:    "application/pdf",
		BlobSHA256:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339Nano),
	}
	blobOp := domain.SyncOp{
		OpID:       "op-blob-ooo-1",
		HLC:        blobHLC,
		HostID:     "host-a",
		EntityType: "blob_ref",
		EntityKey:  taskKey,
		Field:      "att:att-ooo-1",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(payload),
		CreatedAt:  time.Now().UTC(),
	}

	applied, err := st.ApplyRemoteSyncOp(ctx, blobOp)
	if err != nil || !applied {
		t.Fatalf("apply out-of-order blob_ref: applied=%v err=%v", applied, err)
	}

	// Field clock MUST NOT have advanced yet because parent task has not arrived.
	if clk, err := st.GetFieldClock(ctx, "blob_ref", taskKey, "att:att-ooo-1"); err != nil || clk != "" {
		t.Fatalf("expected empty field clock before task arrival, got %q (err=%v)", clk, err)
	}
	// Raw blob_ref op MUST be preserved in sync_ops with uploaded = 1.
	var preservedCnt int
	if err := st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE entity_type = 'blob_ref' AND entity_key = ? AND uploaded = 1`, taskKey).Scan(&preservedCnt); err != nil || preservedCnt != 1 {
		t.Fatalf("expected 1 preserved blob_ref sync_op, got %d (err=%v)", preservedCnt, err)
	}

	// Now parent task arrives.
	taskOps := []domain.SyncOp{
		{
			OpID: "op-task-1", HLC: "0001740000002-0001-host-a", HostID: "host-a",
			EntityType: "task", EntityKey: taskKey, Field: "title", OpKind: "set",
			ValueJSON: marshalJSONString("Task With Delayed Attachment"),
		},
		{
			OpID: "op-task-2", HLC: "0001740000002-0002-host-a", HostID: "host-a",
			EntityType: "task", EntityKey: taskKey, Field: "lifecycle_bundle", OpKind: "set",
			ValueJSON: marshalJSONString(domain.LifecycleBundle{Status: domain.StatusInbox}),
		},
	}
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, taskOps); err != nil {
		t.Fatalf("apply parent task ops: %v", err)
	}

	localID, err := st.ResolveTaskIDBySyncKey(ctx, taskKey)
	if err != nil || localID == "" {
		t.Fatalf("resolve local task id: id=%q err=%v", localID, err)
	}
	atts, err := st.ListAttachments(ctx, localID)
	if err != nil {
		t.Fatalf("list attachments: %v", err)
	}
	if len(atts) != 1 || atts[0].ID != "att-ooo-1" || atts[0].Name != "spec.pdf" {
		t.Fatalf("expected pending blob_ref materialized onto new task, got %+v", atts)
	}
	if clk, err := st.GetFieldClock(ctx, "blob_ref", taskKey, "att:att-ooo-1"); err != nil || clk != blobHLC {
		t.Fatalf("expected field clock advanced to %q after materialization, got %q (err=%v)", blobHLC, clk, err)
	}
}

// 3. P0-2: Task resurrection clears deleted_task_tombstones using raw external_id (and both dida365/dingtalk_dida).
func TestTaskResurrectionClearsDeletedTaskTombstones(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Seed a yunxiao task, delete it with tombstone, verify IsExternalTaskDeleted == true.
	yxTask := domain.Task{
		ID: "yx-1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-999",
		Title: "Deleted YX", Status: domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, yxTask); err != nil {
		t.Fatalf("save yx task: %v", err)
	}
	enableTestSyncRecorder(st, "host-a")
	if _, _, err := st.DeleteTask(ctx, yxTask.ID, true, nil); err != nil {
		t.Fatalf("delete yx task: %v", err)
	}
	if del, _ := st.IsExternalTaskDeleted(ctx, domain.SourceYunxiao, "YX-999"); !del {
		t.Fatalf("expected YX-999 to be tombstoned in deleted_task_tombstones")
	}

	// Strictly newer remote op resurrects yunxiao:org1:YX-999.
	futureHLC := fmt.Sprintf("%013d-0001-host-b", time.Now().UTC().Add(time.Hour).UnixMilli())
	applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID:       "op-resurrect-yx",
		HLC:        futureHLC,
		HostID:     "host-b",
		EntityType: "task",
		EntityKey:  "yunxiao:org1:YX-999",
		Field:      "title",
		OpKind:     "set",
		ValueJSON:  marshalJSONString("Resurrected YX"),
	})
	if err != nil || !applied {
		t.Fatalf("resurrect yx op: applied=%v err=%v", applied, err)
	}
	if del, _ := st.IsExternalTaskDeleted(ctx, domain.SourceYunxiao, "YX-999"); del {
		t.Fatalf("expected deleted_task_tombstones to be cleared for (yunxiao, YX-999) after resurrection")
	}

	// Also verify dida365 resurrection clears dingtalk_dida tombstone with raw external_id.
	if err := st.RecordLocalExternalDeleteTombstone(ctx, domain.SourceDingTalkDida, "dida-ext-77"); err != nil {
		t.Fatalf("record dingtalk_dida tombstone: %v", err)
	}
	if err := st.UpsertSyncTombstone(ctx, domain.SyncTombstone{
		EntityType: "task", SyncKey: "dida365:dida-ext-77", DeletedHLC: "0001700000000-0001-host-a",
	}); err != nil {
		t.Fatalf("upsert sync tombstone: %v", err)
	}
	if applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "op-resurrect-dida", HLC: futureHLC, HostID: "host-b",
		EntityType: "task", EntityKey: "dida365:dida-ext-77", Field: "title", OpKind: "set",
		ValueJSON: marshalJSONString("Resurrected Dida"),
	}); err != nil || !applied {
		t.Fatalf("resurrect dida op: applied=%v err=%v", applied, err)
	}
	if del, _ := st.IsExternalTaskDeleted(ctx, domain.SourceDida, "dida-ext-77"); del {
		t.Fatalf("expected dida365/dingtalk_dida tombstone cleared after resurrection")
	}
}

// 4. P0-3: syncCredentials explicit false opt-out never leaks credentials, and false -> true emits bundle.
func TestSyncCredentialsOptOutAndOptInEmission(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	enableTestSyncRecorder(st, "host-a")

	// Simulate sync_space_meta having sync_credentials = 1 and s.syncCreds = true from earlier session.
	if err := st.SaveSyncSpaceMeta(ctx, domain.SyncSpaceMeta{
		SpaceID: "sp-1", GroupEpoch: 1, MailboxKind: "webdav", SyncCredentials: true,
	}); err != nil {
		t.Fatalf("save space meta: %v", err)
	}
	st.SetSyncCredentialsEnabled(true)

	// Explicitly save AppSettings with SyncCredentials = false and a real token: MUST NOT leak credentials!
	cfg := domain.DefaultSettings()
	cfg.YunxiaoToken = "secret-yx-token"
	cfg.Sync = &domain.SyncConfig{Enabled: true, SyncCredentials: false}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("save settings opt-out: %v", err)
	}

	ops, err := st.ListPendingSyncOps(ctx, 500)
	if err != nil {
		t.Fatalf("list ops after opt-out: %v", err)
	}
	for _, op := range ops {
		if op.EntityType == "setting" && op.Field == "credentials" {
			t.Fatalf("credentials leaked into sync_ops despite explicit SyncCredentials=false: %+v", op)
		}
	}
	// Verify sync_space_meta was updated to sync_credentials = 0 and incoming remote credentials are rejected.
	meta, err := st.GetSyncSpaceMeta(ctx)
	if err != nil || meta == nil || meta.SyncCredentials {
		t.Fatalf("expected sync_space_meta.sync_credentials=false after opt-out, got %+v (err=%v)", meta, err)
	}
	applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "op-remote-cred-blocked", HLC: "0009999999991-0001-host-b", HostID: "host-b",
		EntityType: "setting", EntityKey: "app_settings", Field: "credentials", OpKind: "set",
		ValueJSON: marshalJSONString(syncedCredentialsBundle{YunxiaoToken: "remote-token"}),
	})
	if err != nil || applied {
		t.Fatalf("expected remote credentials blocked when opted out, applied=%v err=%v", applied, err)
	}

	// Mark existing ops uploaded, then toggle SyncCredentials false -> true WITHOUT modifying tokens.
	ids := make([]string, len(ops))
	for i, op := range ops {
		ids[i] = op.OpID
	}
	_ = st.MarkSyncOpsUploaded(ctx, ids)

	cfg.Sync.SyncCredentials = true
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("save settings opt-in: %v", err)
	}
	optInOps, err := st.ListPendingSyncOps(ctx, 500)
	if err != nil {
		t.Fatalf("list ops after opt-in: %v", err)
	}
	foundCreds := false
	for _, op := range optInOps {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" && op.Field == "credentials" {
			foundCreds = true
		}
	}
	if !foundCreds {
		t.Fatalf("expected credentials bundle op emitted on SyncCredentials false->true transition even when tokens unchanged")
	}
}

// 5. P1-6: Second collision guard re-parents task_attachments & task_checkpoints (no ON DELETE CASCADE loss)
// and merges source/external_id cleanly.
func TestSecondCollisionGuardReparentsAttachmentsAndCheckpoints(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Task A: existing canonical row under dida365:ext-col-1.
	taskA := domain.Task{
		ID: "task-a", Source: domain.SourceDida, ExternalID: "ext-col-1",
		Title: "Canonical Dida", Status: domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, taskA); err != nil {
		t.Fatalf("save task A: %v", err)
	}

	// Task B: local row under dingtalk:anchor-col-1 that currently has dingtalk:anchor-col-1 as ExternalID,
	// with an attachment and checkpoint attached to task-b!
	taskB := domain.Task{
		ID: "task-b", Source: domain.SourceDingTalkDida, ExternalID: "dingtalk:anchor-col-1",
		DingTalkAnchor: "dingtalk:anchor-col-1", Title: "DingTalk Copy", Status: domain.StatusNeedsMe,
	}
	if err := st.SaveTask(ctx, taskB); err != nil {
		t.Fatalf("save task B: %v", err)
	}
	if err := st.SaveAttachment(ctx, domain.Attachment{
		ID: "att-b-1", TaskID: taskB.ID, Name: "crash.log", StoredPath: "/tmp/crash.log", SizeBytes: 128,
	}); err != nil {
		t.Fatalf("save attachment on B: %v", err)
	}
	if err := st.SaveCheckpoint(ctx, domain.Checkpoint{
		ID: "cp-b-1", TaskID: taskB.ID, RunID: "run-b-1", Prompt: "Proceed?",
	}); err != nil {
		t.Fatalf("save checkpoint on B: %v", err)
	}

	// Remote op mutates task B's external_id to "ext-col-1", triggering second collision guard against Task A!
	applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID:       "op-collide-ext",
		HLC:        "0009999999992-0001-host-b",
		HostID:     "host-b",
		EntityType: "task",
		EntityKey:  "dingtalk:anchor-col-1",
		Field:      "external_id",
		OpKind:     "set",
		ValueJSON:  marshalJSONString("ext-col-1"),
	})
	if err != nil || !applied {
		t.Fatalf("apply colliding external_id op: applied=%v err=%v", applied, err)
	}

	// Task B row should be deleted, and its attachment & checkpoint MUST survive re-parented onto Task A!
	if gotB, _ := st.GetTask(ctx, taskB.ID); gotB != nil {
		t.Fatalf("expected colliding duplicate task-b deleted, still exists: %+v", gotB)
	}
	attsA, err := st.ListAttachments(ctx, taskA.ID)
	if err != nil || len(attsA) != 1 || attsA[0].ID != "att-b-1" {
		t.Fatalf("expected task-b attachment re-parented onto task-a, got %+v (err=%v)", attsA, err)
	}
	cpA, err := st.ActiveCheckpoint(ctx, taskA.ID)
	if err != nil || cpA == nil || cpA.ID != "cp-b-1" {
		t.Fatalf("expected task-b checkpoint re-parented onto task-a, got %+v (err=%v)", cpA, err)
	}
}

// 6. P1-7: Trailing automation_runs / chat_messages ops cannot clear parent tombstone or insert orphans.
func TestChildOpsCannotClearParentTombstone(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	tbHLC := "0001740000010-0001-host-a"
	if err := st.UpsertSyncTombstone(ctx, domain.SyncTombstone{
		EntityType: "automation", SyncKey: "auto:rule-1", DeletedHLC: tbHLC,
	}); err != nil {
		t.Fatalf("upsert auto tombstone: %v", err)
	}
	if err := st.UpsertSyncTombstone(ctx, domain.SyncTombstone{
		EntityType: "chat", SyncKey: "chat:sess-1", DeletedHLC: tbHLC,
	}); err != nil {
		t.Fatalf("upsert chat tombstone: %v", err)
	}

	newerHLC := "0001740000020-0001-host-b"
	appliedAuto, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "op-orphan-run", HLC: newerHLC, HostID: "host-b",
		EntityType: "automation", EntityKey: "auto:rule-1", Field: "run:r-1", OpKind: "set",
		ValueJSON: marshalJSONString(domain.AutomationRun{ID: "r-1", AutomationID: "auto:rule-1", Status: "done"}),
	})
	if err != nil || appliedAuto {
		t.Fatalf("expected trailing automation run op ignored under tombstone, applied=%v err=%v", appliedAuto, err)
	}
	if tb, _ := st.IsSyncTombstoned(ctx, "automation", "auto:rule-1"); !tb {
		t.Fatalf("expected automation parent tombstone to remain intact")
	}
	if runs, _ := st.ListAutomationRuns(ctx, "", 50); len(runs) != 0 {
		t.Fatalf("expected 0 orphan automation_runs, got %d", len(runs))
	}

	appliedChat, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "op-orphan-msg", HLC: newerHLC, HostID: "host-b",
		EntityType: "chat", EntityKey: "chat:sess-1", Field: "msg:m-1", OpKind: "add",
		ValueJSON: marshalJSONString(domain.ChatMessage{ID: "m-1", SessionID: "sess-1", Role: "user", Content: "hi"}),
	})
	if err != nil || appliedChat {
		t.Fatalf("expected trailing chat msg op ignored under tombstone, applied=%v err=%v", appliedChat, err)
	}
	if tb, _ := st.IsSyncTombstoned(ctx, "chat", "chat:sess-1"); !tb {
		t.Fatalf("expected chat parent tombstone to remain intact")
	}
	if msgs, _ := st.ListChatMessages(ctx, "sess-1", 50); len(msgs) != 0 {
		t.Fatalf("expected 0 orphan chat_messages, got %d", len(msgs))
	}
}

// 7. P0-5, P1-10, Exported GetTaskFieldClocks, P1-9 PruneUploadedSyncOpsBefore, P2-13 Post-Commit Notify.
func TestSetKVNoOpSkipGetTaskFieldClocksAndPruneMetadata(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	enableTestSyncRecorder(st, "host-a")

	// Verify post-commit syncWriteNotify sees committed ops via s.rdb().
	var notifySeenPending atomic.Int32
	st.SetSyncWriteNotifier(func() {
		if cnt, err := st.CountPendingSyncOps(context.Background()); err == nil && cnt > 0 {
			notifySeenPending.Add(1)
		}
	})

	// SetKV on shared KV key emits 1 op on first write, 0 ops on identical second write!
	if err := st.SetKV(ctx, "dingtalk_processed_msgids", `{"order":["m1"],"prios":{"m1":2}}`); err != nil {
		t.Fatalf("first SetKV: %v", err)
	}
	if notifySeenPending.Load() == 0 {
		t.Fatalf("expected post-commit syncWriteNotify to observe committed sync_op via read pool")
	}
	cnt1, _ := st.CountPendingSyncOps(ctx)
	if cnt1 != 1 {
		t.Fatalf("expected 1 pending op after first SetKV, got %d", cnt1)
	}
	if err := st.SetKV(ctx, "dingtalk_processed_msgids", `{"order":["m1"],"prios":{"m1":2}}`); err != nil {
		t.Fatalf("second identical SetKV: %v", err)
	}
	cnt2, _ := st.CountPendingSyncOps(ctx)
	if cnt2 != 1 {
		t.Fatalf("expected SetKV no-op skip to emit 0 additional ops, got %d", cnt2)
	}

	// GetTaskFieldClocks single-query read.
	tsk := domain.Task{ID: "t-clocks", Source: domain.SourceLocal, ExternalID: "t-clocks", Title: "Clocks", Status: domain.StatusInbox}
	if err := st.SaveTask(ctx, tsk); err != nil {
		t.Fatalf("save task: %v", err)
	}
	clocks, err := st.GetTaskFieldClocks(ctx, "local:t-clocks")
	if err != nil {
		t.Fatalf("GetTaskFieldClocks: %v", err)
	}
	if clocks["title"] == "" || clocks["lifecycle_bundle"] == "" {
		t.Fatalf("expected title and lifecycle_bundle clocks, got %+v", clocks)
	}

	// PruneUploadedSyncOpsBefore preserves blob_ref and unknown-schema ops while pruning known uploaded ops.
	oldTime := time.Now().UTC().Add(-48 * time.Hour)
	if err := st.AppendSyncOps(ctx, []domain.SyncOp{
		{OpID: "op-old-known", HLC: "0001700000001-0001-host-a", HostID: "host-a", EntityType: "task", EntityKey: "local:x", Field: "title", OpKind: "set", ValueJSON: `"hi"`, Uploaded: true, CreatedAt: oldTime},
		{OpID: "op-old-blob", HLC: "0001700000001-0002-host-a", HostID: "host-a", EntityType: "blob_ref", EntityKey: "local:x", Field: "att:a1", OpKind: "set", ValueJSON: `{}`, Uploaded: true, CreatedAt: oldTime},
		{OpID: "op-old-unknown-et", HLC: "0001700000001-0003-host-a", HostID: "host-a", EntityType: "future_widget_v2", EntityKey: "w:1", Field: "data", OpKind: "set", ValueJSON: `{}`, Uploaded: true, CreatedAt: oldTime},
		{OpID: "op-old-unknown-field", HLC: "0001700000001-0004-host-a", HostID: "host-a", EntityType: "task", EntityKey: "local:x", Field: "future_v9_field", OpKind: "set", ValueJSON: `1`, Uploaded: true, CreatedAt: oldTime},
	}); err != nil {
		t.Fatalf("append prune test ops: %v", err)
	}
	pruned, err := st.PruneUploadedSyncOpsBefore(ctx, time.Now().UTC().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("PruneUploadedSyncOpsBefore: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("expected exactly 1 known uploaded op pruned, got %d", pruned)
	}
	var remain int
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE op_id IN ('op-old-blob','op-old-unknown-et','op-old-unknown-field')`).Scan(&remain)
	if remain != 3 {
		t.Fatalf("expected all 3 preserved blob_ref/unknown-schema ops retained, got %d", remain)
	}

	// PruneStaleSyncMetadata: aged tombstones + orphaned clocks, old finished runs (keep latest), aged done/deleted writebacks.
	old100d := time.Now().UTC().Add(-100 * 24 * time.Hour)
	old40d := time.Now().UTC().Add(-40 * 24 * time.Hour)
	old70d := time.Now().UTC().Add(-70 * 24 * time.Hour)
	recent := time.Now().UTC().Add(-2 * 24 * time.Hour)

	_ = st.UpsertSyncTombstone(ctx, domain.SyncTombstone{EntityType: "task", SyncKey: "local:old-dead", DeletedHLC: "0001600000000-0001-host-a", DeletedAt: old100d})
	_, _ = st.db.ExecContext(ctx, `INSERT INTO sync_field_clocks(entity_type, entity_key, field, hlc) VALUES('task','local:old-dead','title','0001600000000-0001-host-a')`)
	_, _ = st.db.ExecContext(ctx, `INSERT INTO deleted_task_tombstones(source, external_id, deleted_at) VALUES('yunxiao','OLD-YX',?)`, old100d.Format(time.RFC3339Nano))

	// Two old finished runs for same sync_key -> keep newest, delete older; one active old run -> keep.
	_ = st.UpsertTaskRun(ctx, domain.TaskRunProjection{RunID: "run-old-1", SyncKey: "local:r1", OwnerHostID: "h", OwnerHostName: "h", Status: domain.StatusDone, UpdatedAt: old40d.Add(-time.Hour)})
	_ = st.UpsertTaskRun(ctx, domain.TaskRunProjection{RunID: "run-old-2", SyncKey: "local:r1", OwnerHostID: "h", OwnerHostName: "h", Status: domain.StatusDone, UpdatedAt: old40d})
	_ = st.UpsertTaskRun(ctx, domain.TaskRunProjection{RunID: "run-active-old", SyncKey: "local:r2", OwnerHostID: "h", OwnerHostName: "h", Status: domain.StatusRunning, UpdatedAt: old40d})

	// Writebacks: 1 deleted task (70d old -> prune), 1 active inbox task (70d old -> keep), 1 deleted task (2d old -> keep).
	_, _ = st.db.ExecContext(ctx, `INSERT INTO writeback_ledger(idempotency_key, task_id, source, external_id, content, created_at) VALUES('wb-old-del','no-such-task','yunxiao','X1','c',?)`, old70d.Format(time.RFC3339Nano))
	_, _ = st.db.ExecContext(ctx, `INSERT INTO writeback_ledger(idempotency_key, task_id, source, external_id, content, created_at) VALUES('wb-old-active','t-clocks','yunxiao','X2','c',?)`, old70d.Format(time.RFC3339Nano))
	_, _ = st.db.ExecContext(ctx, `INSERT INTO writeback_ledger(idempotency_key, task_id, source, external_id, content, created_at) VALUES('wb-recent-del','no-such-task','yunxiao','X3','c',?)`, recent.Format(time.RFC3339Nano))

	if err := st.PruneStaleSyncMetadata(ctx, 90*24*time.Hour); err != nil {
		t.Fatalf("PruneStaleSyncMetadata: %v", err)
	}
	if tb, _ := st.IsSyncTombstoned(ctx, "task", "local:old-dead"); tb {
		t.Fatalf("expected aged sync_tombstone pruned")
	}
	if clk, _ := st.GetFieldClock(ctx, "task", "local:old-dead", "title"); clk != "" {
		t.Fatalf("expected orphaned sync_field_clocks for pruned tombstone deleted, got %q", clk)
	}
	if del, _ := st.IsExternalTaskDeleted(ctx, domain.SourceYunxiao, "OLD-YX"); del {
		t.Fatalf("expected aged deleted_task_tombstone pruned")
	}
	runsR1, _ := st.ListTaskRunsBySyncKey(ctx, "local:r1")
	if len(runsR1) != 1 || runsR1[0].RunID != "run-old-2" {
		t.Fatalf("expected latest finished run run-old-2 kept and run-old-1 pruned, got %+v", runsR1)
	}
	runsR2, _ := st.ListTaskRunsBySyncKey(ctx, "local:r2")
	if len(runsR2) != 1 || runsR2[0].RunID != "run-active-old" {
		t.Fatalf("expected active old run preserved, got %+v", runsR2)
	}
	var wbOldDel, wbOldActive, wbRecentDel int
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM writeback_ledger WHERE idempotency_key='wb-old-del'`).Scan(&wbOldDel)
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM writeback_ledger WHERE idempotency_key='wb-old-active'`).Scan(&wbOldActive)
	_ = st.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM writeback_ledger WHERE idempotency_key='wb-recent-del'`).Scan(&wbRecentDel)
	if wbOldDel != 0 || wbOldActive != 1 || wbRecentDel != 1 {
		t.Fatalf("unexpected writeback prune state: oldDel=%d oldActive=%d recentDel=%d", wbOldDel, wbOldActive, wbRecentDel)
	}
}

// 8. P2-17 + P2-12: codeReviewSemanticallyEqual ignores streaming progress, recordCodeReviewOpTx strips DiffPreview,
// host-local execution overrides preserved on remote app_settings sync, NeedsMeSince synced in lifecycle_bundle.
func TestCodeReviewStreamingStripHostLocalOverridesAndNeedsMeSince(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	enableTestSyncRecorder(st, "host-a")

	item := domain.CodeReviewItem{
		ID:          "cr-1",
		RepoID:      "repo-1",
		RepoName:    "starhelm",
		LocalID:     "42",
		Title:       "PR #42",
		Status:      domain.CRStatusReviewing,
		DiffPreview: "huge 32kb diff preview...",
		Stage:       "batch 1",
	}
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("upsert initial code review: %v", err)
	}
	ops, err := st.ListPendingSyncOps(ctx, 50)
	if err != nil || len(ops) != 1 {
		t.Fatalf("expected 1 code_review op, got %d (err=%v)", len(ops), err)
	}
	var emitted domain.CodeReviewItem
	if err := json.Unmarshal([]byte(ops[0].ValueJSON), &emitted); err != nil {
		t.Fatalf("unmarshal emitted code_review: %v", err)
	}
	if emitted.DiffPreview != "" {
		t.Fatalf("expected DiffPreview stripped in recordCodeReviewOpTx, got %q", emitted.DiffPreview)
	}

	// Updating only ephemeral streaming fields MUST NOT emit any new sync_op!
	item.Stage = "batch 2"
	item.ProgressText = "reviewing file 5/10"
	item.CompletedBatches = 2
	item.TotalBatches = 10
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("upsert streaming progress: %v", err)
	}
	cnt, _ := st.CountPendingSyncOps(ctx)
	if cnt != 1 {
		t.Fatalf("expected 0 new sync_ops for streaming progress update, total pending=%d", cnt)
	}

	// Host-local execution overrides preserved on remote app_settings sync.
	localCfg := domain.DefaultSettings()
	localCfg.DingTalkAgentStation = "codex"
	localCfg.PolishAgentStation = "claude"
	localCfg.CodeReview = &domain.CodeReviewConfig{
		AutoPollEnabled: false,
		Station:         "claude",
		SubAgent:        "reviewer-pro",
		MaxConcurrency:  4,
	}
	if err := st.SaveSettings(ctx, localCfg); err != nil {
		t.Fatalf("save local settings: %v", err)
	}
	remoteCR := domain.CodeReviewConfig{
		AutoPollEnabled: true,
		Station:         "agy",
		SubAgent:        "other-sub",
		MaxConcurrency:  1,
	}
	futureSettingsHLC1 := fmt.Sprintf("%013d-0001-host-b", time.Now().UTC().Add(time.Hour).UnixMilli())
	futureSettingsHLC2 := fmt.Sprintf("%013d-0002-host-b", time.Now().UTC().Add(time.Hour).UnixMilli())
	futureSettingsHLC3 := fmt.Sprintf("%013d-0003-host-b", time.Now().UTC().Add(time.Hour).UnixMilli())
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{
		{OpID: "op-set-dt", HLC: futureSettingsHLC1, HostID: "host-b", EntityType: "setting", EntityKey: "app_settings", Field: "dingTalkAgentStation", OpKind: "set", ValueJSON: `"agy"`},
		{OpID: "op-set-pol", HLC: futureSettingsHLC2, HostID: "host-b", EntityType: "setting", EntityKey: "app_settings", Field: "polishAgentStation", OpKind: "set", ValueJSON: `"agy"`},
		{OpID: "op-set-cr", HLC: futureSettingsHLC3, HostID: "host-b", EntityType: "setting", EntityKey: "app_settings", Field: "codeReview", OpKind: "set", ValueJSON: marshalJSONString(remoteCR)},
	}); err != nil {
		t.Fatalf("apply remote settings: %v", err)
	}
	gotCfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	if gotCfg.DingTalkAgentStation != "codex" || gotCfg.PolishAgentStation != "claude" {
		t.Fatalf("expected local station overrides preserved, got dt=%q polish=%q", gotCfg.DingTalkAgentStation, gotCfg.PolishAgentStation)
	}
	if gotCfg.CodeReview == nil || !gotCfg.CodeReview.AutoPollEnabled ||
		gotCfg.CodeReview.Station != "claude" || gotCfg.CodeReview.SubAgent != "reviewer-pro" || gotCfg.CodeReview.MaxConcurrency != 4 {
		t.Fatalf("expected codeReview.AutoPollEnabled synced while local station/subAgent/maxConcurrency preserved, got %+v", gotCfg.CodeReview)
	}

	// NeedsMeSince synced via lifecycle_bundle and Stalled preserved locally.
	nms := time.Now().UTC().Truncate(time.Second)
	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store B: %v", err)
	}
	defer stB.Close()
	tNM := domain.Task{
		ID: "t-nms", Source: domain.SourceLocal, ExternalID: "t-nms",
		Title: "Needs Me", Status: domain.StatusNeedsMe, NeedsMeSince: &nms, Stalled: true,
	}
	if err := st.SaveTask(ctx, tNM); err != nil {
		t.Fatalf("save t-nms: %v", err)
	}
	pendingOps, _ := st.ListPendingSyncOps(ctx, 500)
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, pendingOps); err != nil {
		t.Fatalf("apply to B: %v", err)
	}
	gotB, err := stB.GetTask(ctx, "t-nms")
	if err != nil || gotB == nil || gotB.NeedsMeSince == nil || !gotB.NeedsMeSince.Equal(nms) {
		t.Fatalf("expected NeedsMeSince=%v synced via lifecycle_bundle, got %+v (err=%v)", nms, gotB, err)
	}
}

// 9. P1-8, P1-9, P2-14, P2-15, P2-17 extra coverage: alias merge, run canonicalization,
// resolved active_checkpoint baseline export, corrupt payload preservation, new indexes, CR collision.
func TestAliasRunBaselineCorruptPayloadIndexesAndCRCollision(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	enableTestSyncRecorder(st, "host-a")

	// Verify all P2-15 indexes exist in sqlite_master.
	for _, idx := range []string{
		"idx_task_runs_delta",
		"idx_code_reviews_upd",
		"idx_automation_runs_started",
		"idx_tasks_pending_wb",
		"idx_chat_messages_created",
	} {
		var name string
		if err := st.rdb().QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&name); err != nil || name != idx {
			t.Fatalf("expected index %q to exist in sqlite_master, err=%v", idx, err)
		}
	}

	// P1-8: remote alias op merges duplicate tasks & remote run op canonicalizes sync_key.
	tAlias := domain.Task{ID: "t-al-1", Source: domain.SourceDida, ExternalID: "al-1", Title: "Alias Copy", Status: domain.StatusInbox}
	tCanon := domain.Task{ID: "t-ca-1", Source: domain.SourceDingTalkDida, ExternalID: "dingtalk:anc-1", DingTalkAnchor: "dingtalk:anc-1", Title: "Canon Copy", Status: domain.StatusInbox}
	if err := st.SaveTask(ctx, tAlias); err != nil {
		t.Fatalf("save alias task: %v", err)
	}
	if err := st.SaveTask(ctx, tCanon); err != nil {
		t.Fatalf("save canon task: %v", err)
	}
	futureHLC := fmt.Sprintf("%013d-0001-host-b", time.Now().UTC().Add(time.Hour).UnixMilli())
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{
		{
			OpID: "op-alias-merge", HLC: futureHLC, HostID: "host-b",
			EntityType: "alias", EntityKey: "dida365:al-1", Field: "canonical", OpKind: "set",
			ValueJSON: marshalJSONString(domain.TaskAlias{AliasKey: "dida365:al-1", CanonicalKey: "dingtalk:anc-1", Reason: "dedup", HLC: futureHLC}),
		},
		{
			OpID: "op-run-canon", HLC: futureHLC, HostID: "host-b",
			EntityType: "run", EntityKey: "run-al-1", Field: "projection", OpKind: "set",
			ValueJSON: marshalJSONString(domain.TaskRunProjection{RunID: "run-al-1", SyncKey: "dida365:al-1", OwnerHostID: "host-b", OwnerHostName: "B", Status: domain.StatusRunning}),
		},
	}); err != nil {
		t.Fatalf("apply alias + run ops: %v", err)
	}
	if gotAlias, _ := st.GetTask(ctx, tAlias.ID); gotAlias != nil {
		t.Fatalf("expected duplicate alias task %s cleaned up after alias op", tAlias.ID)
	}
	runs, _ := st.ListTaskRunsBySyncKey(ctx, "dingtalk:anc-1")
	if len(runs) != 1 || runs[0].RunID != "run-al-1" {
		t.Fatalf("expected run sync_key canonicalized to dingtalk:anc-1, got %+v", runs)
	}

	// P1-9: ExportBaselineOps emits resolved active_checkpoint op when checkpoint was resolved.
	if err := st.SaveCheckpoint(ctx, domain.Checkpoint{ID: "cp-res-1", TaskID: tCanon.ID, RunID: "run-1", Prompt: "Confirm?"}); err != nil {
		t.Fatalf("save cp: %v", err)
	}
	if err := st.ResolveAllCheckpoints(ctx, tCanon.ID, "approved"); err != nil {
		t.Fatalf("resolve cp: %v", err)
	}
	baseOps, err := st.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	foundResolvedCP := false
	for _, op := range baseOps {
		if op.EntityType == "task" && op.EntityKey == "dingtalk:anc-1" && op.Field == "active_checkpoint" {
			var p checkpointSyncPayload
			if json.Unmarshal([]byte(op.ValueJSON), &p) == nil && p.Resolved {
				foundResolvedCP = true
			}
		}
	}
	if !foundResolvedCP {
		t.Fatalf("expected ExportBaselineOps to emit resolved active_checkpoint op for task with recorded clock")
	}

	// P2-14: backfillTasksSyncKeyAndRuntime preserves corrupt payload_json instead of overwriting.
	corruptRaw := "{corrupt-json-do-not-clobber"
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.db.ExecContext(ctx, `
INSERT INTO tasks(id, source, external_id, sync_key, payload_json, status, queue_order, writeback_status, created_at, updated_at)
VALUES('t-corrupt', 'local', 't-corrupt', '', ?, 'inbox', 0, 'none', ?, ?)`, corruptRaw, nowStr, nowStr); err != nil {
		t.Fatalf("insert corrupt task: %v", err)
	}
	if err := st.backfillTasksSyncKeyAndRuntime(ctx); err != nil {
		t.Fatalf("backfillTasksSyncKeyAndRuntime: %v", err)
	}
	var gotPayload, gotSK string
	if err := st.rdb().QueryRowContext(ctx, `SELECT sync_key, payload_json FROM tasks WHERE id = 't-corrupt'`).Scan(&gotSK, &gotPayload); err != nil {
		t.Fatalf("read corrupt task: %v", err)
	}
	if gotSK == "" || gotPayload != corruptRaw {
		t.Fatalf("expected corrupt payload preserved and sync_key backfilled, got sync_key=%q payload=%q", gotSK, gotPayload)
	}

	// P2-17: applyRemoteCodeReviewOpTx allocates non-colliding ID and reconciles (repo_key, local_id) conflict.
	if err := st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID: "cr-shared-id", RepoID: "repo-alpha", RepoName: "alpha", LocalID: "1", Title: "Alpha #1", Status: domain.CRStatusPassed,
	}); err != nil {
		t.Fatalf("save alpha cr: %v", err)
	}
	if _, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "op-cr-collide-id", HLC: futureHLC, HostID: "host-b",
		EntityType: "code_review", EntityKey: "cr:repo-beta:2", Field: "item", OpKind: "set",
		ValueJSON: marshalJSONString(domain.CodeReviewItem{
			ID: "cr-shared-id", RepoID: "repo-beta", RepoName: "beta", LocalID: "2", Title: "Beta #2", Status: domain.CRStatusReviewing,
		}),
	}); err != nil {
		t.Fatalf("apply remote cr with colliding ID: %v", err)
	}
	alphaCR, _ := st.GetCodeReviewByMR(ctx, "repo-alpha", "alpha", "1")
	betaCR, _ := st.GetCodeReviewByMR(ctx, "repo-beta", "beta", "2")
	if alphaCR == nil || betaCR == nil || alphaCR.ID == betaCR.ID {
		t.Fatalf("expected both alpha and beta CRs preserved with distinct IDs, alpha=%+v beta=%+v", alphaCR, betaCR)
	}
}
