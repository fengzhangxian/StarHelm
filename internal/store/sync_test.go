package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func makeTestHLCClock(hostID string, baseMs int64) func() string {
	var seq atomic.Uint64
	return func() string {
		n := seq.Add(1)
		return fmt.Sprintf("%016x-%04x-%s", uint64(baseMs)+n, uint16(n&0xffff), hostID)
	}
}

func TestPreSyncMigrationBackupDedupAndBackfill(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "starhelm.sqlite")

	// 1. Create a pre-sync legacy SQLite database (no sync_key columns, no sync_* tables).
	uriPath := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := &url.URL{Scheme: "file", Path: uriPath}
	rawDB, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatalf("open raw legacy db: %v", err)
	}
	legacyDDL := `
CREATE TABLE kv_settings (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE tasks (
	id TEXT PRIMARY KEY, source TEXT NOT NULL, external_id TEXT NOT NULL, payload_json TEXT NOT NULL,
	status TEXT NOT NULL, queue_order INTEGER NOT NULL DEFAULT 0, writeback_status TEXT NOT NULL DEFAULT 'none',
	created_at TEXT NOT NULL, updated_at TEXT NOT NULL, UNIQUE(source, external_id)
);
CREATE TABLE code_review_items (
	id TEXT PRIMARY KEY, repo_key TEXT NOT NULL, local_id TEXT NOT NULL, status TEXT NOT NULL,
	mr_updated_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, payload_json TEXT NOT NULL
);
CREATE TABLE automations (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1,
	next_run_at TEXT NOT NULL DEFAULT '', payload_json TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE chat_sessions (
	id TEXT PRIMARY KEY, pinned INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL, payload_json TEXT NOT NULL
);
`
	if _, err := rawDB.ExecContext(ctx, legacyDDL); err != nil {
		rawDB.Close()
		t.Fatalf("exec legacy ddl: %v", err)
	}

	older := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 12, 15, 14, 30, 0, 0, time.UTC)
	dupAnchor := "dingtalk:cidLegacy1:msgDup999"

	insertLegacyTask := func(tk domain.Task) {
		b, _ := json.Marshal(tk)
		_, err := rawDB.ExecContext(ctx, `
INSERT INTO tasks(id, source, external_id, payload_json, status, queue_order, writeback_status, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, 0, 'none', ?, ?)`,
			tk.ID, string(tk.Source), tk.ExternalID, string(b), string(tk.Status),
			tk.CreatedAt.Format(time.RFC3339Nano), tk.UpdatedAt.Format(time.RFC3339Nano))
		if err != nil {
			rawDB.Close()
			t.Fatalf("insert legacy task %s: %v", tk.ID, err)
		}
	}

	// Two DingTalk tasks with the EXACT same DingTalkAnchor (duplicate in legacy DB!)
	insertLegacyTask(domain.Task{
		ID: "dt_old", Source: domain.SourceDingTalkDida, ExternalID: "dida_old_1",
		DingTalkAnchor: dupAnchor, Title: "旧重复钉钉任务", Status: domain.StatusInbox,
		CreatedAt: older, UpdatedAt: older,
	})
	insertLegacyTask(domain.Task{
		ID: "dt_new", Source: domain.SourceDingTalkDida, ExternalID: "dida_new_2",
		DingTalkAnchor: dupAnchor, Title: "新规范钉钉任务", Status: domain.StatusReview,
		RepoPath: `D:\code\repoA`, WorkspacePath: `D:\code\repoA-wt`, SessionID: "sess-dt-new",
		CreatedAt: older, UpdatedAt: newer,
	})
	insertLegacyTask(domain.Task{
		ID: "yx_1", Source: domain.SourceYunxiao, SourceOrgID: "org42", ExternalID: "REQ-100",
		Title: "云效需求", Status: domain.StatusInbox, CreatedAt: older, UpdatedAt: older,
	})
	insertLegacyTask(domain.Task{
		ID: "dida_1", Source: domain.SourceDida, ExternalID: "ext-dida-7",
		Title: "滴答任务", Status: domain.StatusInbox, CreatedAt: older, UpdatedAt: older,
	})
	insertLegacyTask(domain.Task{
		ID: "loc_1", Source: domain.SourceLocal, ExternalID: "loc_1",
		Title: "本地快录", Status: domain.StatusInbox, CreatedAt: older, UpdatedAt: older,
	})

	crRaw, _ := json.Marshal(domain.CodeReviewItem{ID: "cr1", RepoID: "RepoX", LocalID: "88", Status: domain.CRStatusPassed})
	_, _ = rawDB.ExecContext(ctx, `INSERT INTO code_review_items(id, repo_key, local_id, status, mr_updated_at, updated_at, payload_json) VALUES('cr1','repox','88','passed','',?,?)`, newer.Format(time.RFC3339Nano), string(crRaw))
	autoRaw, _ := json.Marshal(domain.AutomationRule{ID: "auto1", Name: "日报", Enabled: true})
	_, _ = rawDB.ExecContext(ctx, `INSERT INTO automations(id, name, enabled, next_run_at, payload_json, created_at, updated_at) VALUES('auto1','日报',1,'',?,?,?)`, string(autoRaw), older.Format(time.RFC3339), newer.Format(time.RFC3339))
	chatRaw, _ := json.Marshal(domain.ChatSession{ID: "chat1", Title: "讨论"})
	_, _ = rawDB.ExecContext(ctx, `INSERT INTO chat_sessions(id, pinned, updated_at, payload_json) VALUES('chat1',0,?,?)`, newer.Format(chatSortTimeLayout), string(chatRaw))
	_ = rawDB.Close()

	// 2. Open with new Store -> triggers automatic pre-sync VACUUM backup + migration + dedup + backfill!
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open migrated store: %v", err)
	}
	defer st.Close()

	// Verify automatic pre-sync backup exists and is a valid SQLite file.
	backupsDir := filepath.Join(dir, "backups")
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		t.Fatalf("read backups dir: %v", err)
	}
	var preSyncBackups []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "starhelm-pre-sync-") && strings.HasSuffix(e.Name(), ".sqlite") {
			preSyncBackups = append(preSyncBackups, filepath.Join(backupsDir, e.Name()))
		}
	}
	if len(preSyncBackups) != 1 {
		t.Fatalf("expected 1 automatic pre-sync backup, got %d: %v", len(preSyncBackups), preSyncBackups)
	}
	// Open the backup SQLite file to verify integrity & original row count.
	bu := &url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(preSyncBackups[0]), "/")}
	bakDB, err := sql.Open("sqlite", bu.String())
	if err != nil {
		t.Fatalf("open backup db: %v", err)
	}
	var bakCount int
	if err := bakDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&bakCount); err != nil || bakCount != 5 {
		bakDB.Close()
		t.Fatalf("expected 5 tasks in hot backup, got count=%d err=%v", bakCount, err)
	}
	_ = bakDB.Close()

	// Verify sync_key backfills on tasks
	skNew, _ := st.ResolveSyncKeyByTaskID(ctx, "dt_new")
	if skNew != dupAnchor {
		t.Fatalf("expected newest DingTalk row to keep canonical key %q, got %q", dupAnchor, skNew)
	}
	skOld, _ := st.ResolveSyncKeyByTaskID(ctx, "dt_old")
	if skOld == "" || skOld == dupAnchor {
		t.Fatalf("expected duplicate DingTalk row to get distinct alias key, got %q", skOld)
	}
	canon, err := st.ResolveCanonicalSyncKey(ctx, skOld)
	if err != nil || canon != dupAnchor {
		t.Fatalf("expected alias %q -> canonical %q, got %q err=%v", skOld, dupAnchor, canon, err)
	}
	oldTask, _ := st.GetTaskMeta(ctx, "dt_old")
	if oldTask == nil || oldTask.Status != domain.StatusArchived {
		t.Fatalf("expected duplicate old task archived, got %+v", oldTask)
	}

	if sk, _ := st.ResolveSyncKeyByTaskID(ctx, "yx_1"); sk != "yunxiao:org42:REQ-100" {
		t.Fatalf("yunxiao sync_key = %q, want yunxiao:org42:REQ-100", sk)
	}
	if sk, _ := st.ResolveSyncKeyByTaskID(ctx, "dida_1"); sk != "dida365:ext-dida-7" {
		t.Fatalf("dida sync_key = %q, want dida365:ext-dida-7", sk)
	}
	if sk, _ := st.ResolveSyncKeyByTaskID(ctx, "loc_1"); sk != "local:loc_1" {
		t.Fatalf("local sync_key = %q, want local:loc_1", sk)
	}

	// Verify task_local_runtime backfill
	rt, err := st.GetTaskLocalRuntime(ctx, "dt_new")
	if err != nil || rt == nil || rt.RepoPath != `D:\code\repoA` || rt.WorkspacePath != `D:\code\repoA-wt` || rt.SessionID != "sess-dt-new" {
		t.Fatalf("expected task_local_runtime backfilled for dt_new, got %+v err=%v", rt, err)
	}

	// Verify other tables' sync_key backfills
	var crSK, autoSK, chatSK string
	_ = st.db.QueryRowContext(ctx, `SELECT sync_key FROM code_review_items WHERE id='cr1'`).Scan(&crSK)
	_ = st.db.QueryRowContext(ctx, `SELECT sync_key FROM automations WHERE id='auto1'`).Scan(&autoSK)
	_ = st.db.QueryRowContext(ctx, `SELECT sync_key FROM chat_sessions WHERE id='chat1'`).Scan(&chatSK)
	if crSK != "cr:repox:88" || autoSK != "auto:auto1" || chatSK != "chat:chat1" {
		t.Fatalf("unexpected backfilled sync_keys: cr=%q auto=%q chat=%q", crSK, autoSK, chatSK)
	}

	// Verify CreateBackup retains up to 5 backups per label.
	for i := 0; i < 7; i++ {
		if _, err := st.CreateBackup(ctx, "pre-join"); err != nil {
			t.Fatalf("CreateBackup %d: %v", i, err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	entries2, _ := os.ReadDir(backupsDir)
	preJoinCount := 0
	for _, e := range entries2 {
		if strings.HasPrefix(e.Name(), "starhelm-pre-join-") && strings.HasSuffix(e.Name(), ".sqlite") {
			preJoinCount++
		}
	}
	if preJoinCount != 5 {
		t.Fatalf("expected CreateBackup to retain 5 pre-join backups, got %d", preJoinCount)
	}

	// Verify reopening does NOT create another pre-sync backup and stays idempotent.
	_ = st.Close()
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("re-open migrated store: %v", err)
	}
	defer st2.Close()
	entries3, _ := os.ReadDir(backupsDir)
	preSyncCount := 0
	for _, e := range entries3 {
		if strings.HasPrefix(e.Name(), "starhelm-pre-sync-") {
			preSyncCount++
		}
	}
	if preSyncCount != 1 {
		t.Fatalf("expected reopening already-migrated DB to keep 1 pre-sync backup, got %d", preSyncCount)
	}
}

func TestSingleTxOpLogCaptureAndNoEchoLoop(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	st.SetSyncRecorder("hostA", makeTestHLCClock("hostA", 1766000000000))

	// 1. OriginLocal SaveTask records sync_ops + sync_field_clocks in same tx.
	task := domain.Task{
		ID:            "t1",
		Source:        domain.SourceYunxiao,
		SourceOrgID:   "org1",
		ExternalID:    "YX-1",
		Title:         "修复登录超时",
		Status:        domain.StatusInbox,
		Tags:          []string{"urgent", "backend"},
		RepoPath:      `D:\local\repo`,
		WorkspacePath: `D:\local\wt`,
		SessionID:     "local-sess-1",
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	ops, err := st.ListPendingSyncOps(ctx, 100)
	if err != nil {
		t.Fatalf("ListPendingSyncOps: %v", err)
	}
	if len(ops) == 0 {
		t.Fatalf("expected OriginLocal SaveTask to emit sync_ops")
	}
	// Verify local-only runtime fields never appear in sync_ops.
	for _, op := range ops {
		if op.Field == "repo_path" || op.Field == "workspace_path" || op.Field == "session_id" || op.Field == "elapsed_sec" {
			t.Fatalf("local-only field leaked into sync_ops: %+v", op)
		}
	}
	// Verify field clock was advanced in same tx.
	fc, err := st.GetFieldClock(ctx, "task", "yunxiao:org1:YX-1", "title")
	if err != nil || fc == "" {
		t.Fatalf("expected title field clock set, got %q err=%v", fc, err)
	}

	// Mark all ops uploaded.
	ids := make([]string, len(ops))
	for i, op := range ops {
		ids[i] = op.OpID
	}
	if err := st.MarkSyncOpsUploaded(ctx, ids); err != nil {
		t.Fatalf("MarkSyncOpsUploaded: %v", err)
	}
	cnt, _ := st.CountPendingSyncOps(ctx)
	if cnt != 0 {
		t.Fatalf("expected 0 pending ops after MarkSyncOpsUploaded, got %d", cnt)
	}

	// 2. OriginRemoteSync writes MUST emit ZERO sync_ops and MUST NOT overwrite local runtime fields!
	remoteCtx := WithWriteOrigin(ctx, OriginRemoteSync)
	_, err = st.UpdateTask(remoteCtx, "t1", func(cur *domain.Task) (bool, error) {
		cur.Title = "远端同步更新标题"
		cur.RepoPath = `/other/machine/path`
		cur.SessionID = "other-machine-sess"
		return true, nil
	})
	if err != nil {
		t.Fatalf("UpdateTask OriginRemoteSync: %v", err)
	}
	cnt, _ = st.CountPendingSyncOps(ctx)
	if cnt != 0 {
		t.Fatalf("OriginRemoteSync emitted %d echo ops (expected 0)", cnt)
	}
	got, _ := st.GetTaskMeta(ctx, "t1")
	if got.Title != "远端同步更新标题" {
		t.Fatalf("expected title updated, got %q", got.Title)
	}
	if got.RepoPath != `D:\local\repo` || got.SessionID != "local-sess-1" {
		t.Fatalf("OriginRemoteSync overwrote local runtime fields: repo=%q sess=%q", got.RepoPath, got.SessionID)
	}

	// 3. ApplyRemoteSyncOp also emits ZERO echo ops and preserves local runtime.
	remoteOp := domain.SyncOp{
		OpID:       "rem-op-1",
		HLC:        FormatHistoricalHLC(time.Now().UTC().Add(time.Minute), 1, "hostB"),
		HostID:     "hostB",
		EntityType: "task",
		EntityKey:  "yunxiao:org1:YX-1",
		Field:      "title",
		OpKind:     "set",
		ValueJSON:  `"来自 HostB 的标题"`,
	}
	applied, err := st.ApplyRemoteSyncOp(ctx, remoteOp)
	if err != nil || !applied {
		t.Fatalf("ApplyRemoteSyncOp: applied=%v err=%v", applied, err)
	}
	cnt, _ = st.CountPendingSyncOps(ctx)
	if cnt != 0 {
		t.Fatalf("ApplyRemoteSyncOp generated %d echo ops (expected 0)", cnt)
	}
	got2, _ := st.GetTaskMeta(ctx, "t1")
	if got2.Title != "来自 HostB 的标题" || got2.RepoPath != `D:\local\repo` {
		t.Fatalf("unexpected task after ApplyRemoteSyncOp: %+v", got2)
	}

	// 4. Shared KV whitelist vs non-whitelisted KV & Settings filtering
	if err := st.SetKV(ctx, "local_only_cache_key", "abc"); err != nil {
		t.Fatalf("SetKV local: %v", err)
	}
	if cnt, _ := st.CountPendingSyncOps(ctx); cnt != 0 {
		t.Fatalf("non-whitelisted KV emitted %d ops (expected 0)", cnt)
	}
	if err := st.SetKV(ctx, "quality_lessons_v1", `[{"id":"l1"}]`); err != nil {
		t.Fatalf("SetKV shared: %v", err)
	}
	if cnt, _ := st.CountPendingSyncOps(ctx); cnt != 1 {
		t.Fatalf("whitelisted KV expected 1 op, got %d", cnt)
	}

	// Clear pending ops before checking SaveSettings filtering
	pending, _ := st.ListPendingSyncOps(ctx, 100)
	_ = st.MarkSyncOpsUploaded(ctx, []string{pending[0].OpID})

	cfg := domain.DefaultSettings()
	cfg.DWSPath = `C:\local\dws.exe`
	cfg.Repos = []domain.RepoEntry{{Name: "r", Path: `D:\local\r`}}
	cfg.YunxiaoToken = "SECRET_PAT_SHOULD_NOT_SYNC"
	cfg.SplitGlobalRules = "共享拆单规则"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	sOps, _ := st.ListPendingSyncOps(ctx, 200)
	foundSplitRules := false
	for _, op := range sOps {
		if op.Field == "credentials" || op.Field == "repos" || op.Field == "dwsPath" || op.Field == "stationOverrides" || op.Field == "mcpServers" {
			t.Fatalf("forbidden settings field synced: %s", op.Field)
		}
		if strings.Contains(op.ValueJSON, "SECRET_PAT_SHOULD_NOT_SYNC") {
			t.Fatalf("credential leaked in op %s: %s", op.Field, op.ValueJSON)
		}
		if op.Field == "splitGlobalRules" {
			foundSplitRules = true
		}
	}
	if !foundSplitRules {
		t.Fatalf("expected splitGlobalRules op to be emitted")
	}
}

func TestHighFrequencyTimerFieldsEmitZeroSyncOps(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	st.SetSyncRecorder("hostA", makeTestHLCClock("hostA", 1766000000000))
	if err := st.SaveTask(ctx, domain.Task{
		ID:     "t-timer",
		Source: domain.SourceLocal,
		Title:  "计时任务",
		Status: domain.StatusRunning,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	// Drain initial creation ops
	initOps, _ := st.ListPendingSyncOps(ctx, 200)
	ids := make([]string, len(initOps))
	for i, op := range initOps {
		ids[i] = op.OpID
	}
	_ = st.MarkSyncOpsUploaded(ctx, ids)

	// Mutate ONLY ElapsedSec, LastOutputAt, CheckpointWaitSec via both UpdateTask and UpdateTaskQuiet
	now := time.Now().UTC()
	if _, err := st.UpdateTask(ctx, "t-timer", func(cur *domain.Task) (bool, error) {
		cur.ElapsedSec = 42
		cur.LastOutputAt = &now
		cur.CheckpointWaitSec = 15
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask timer: %v", err)
	}
	later := now.Add(time.Second)
	if _, err := st.UpdateTaskQuiet(ctx, "t-timer", func(cur *domain.Task) (bool, error) {
		cur.ElapsedSec = 43
		cur.LastOutputAt = &later
		cur.CheckpointWaitSec = 16
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTaskQuiet timer: %v", err)
	}

	cnt, err := st.CountPendingSyncOps(ctx)
	if err != nil || cnt != 0 {
		ops, _ := st.ListPendingSyncOps(ctx, 50)
		t.Fatalf("expected ZERO sync_ops for timer field updates, got %d: %+v", cnt, ops)
	}
}

func TestLifecycleBundleAtomicMergePreventsTornStates(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	t1 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	until := t2.Add(4 * time.Hour)

	// Apply T2 first: shelved with ShelvedFrom=inbox & ShelvedUntil=until.
	shelvedBundle := domain.LifecycleBundle{
		Status:       domain.StatusShelved,
		ShelvedFrom:  domain.StatusInbox,
		ShelvedAt:    &t2,
		ShelvedUntil: &until,
	}
	applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "op-t2", HLC: FormatHistoricalHLC(t2, 1, "hostA"), HostID: "hostA",
		EntityType: "task", EntityKey: "local:life-1", Field: "lifecycle_bundle", OpKind: "set",
		ValueJSON: marshalJSONString(shelvedBundle),
	})
	if err != nil || !applied {
		t.Fatalf("apply T2: applied=%v err=%v", applied, err)
	}

	// Late-arriving stale T1 (done with CompletedAt=t1) MUST be rejected as a whole.
	staleDoneBundle := domain.LifecycleBundle{
		Status:      domain.StatusDone,
		CompletedAt: &t1,
	}
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "op-t1", HLC: FormatHistoricalHLC(t1, 1, "hostB"), HostID: "hostB",
		EntityType: "task", EntityKey: "local:life-1", Field: "lifecycle_bundle", OpKind: "set",
		ValueJSON: marshalJSONString(staleDoneBundle),
	})
	if err != nil || applied {
		t.Fatalf("expected stale T1 lifecycle_bundle rejected, got applied=%v err=%v", applied, err)
	}
	id, _ := st.ResolveTaskIDBySyncKey(ctx, "local:life-1")
	got, _ := st.GetTaskMeta(ctx, id)
	if got.Status != domain.StatusShelved || got.ShelvedFrom != domain.StatusInbox || got.ShelvedUntil == nil || got.CompletedAt != nil {
		t.Fatalf("torn state detected after stale T1: %+v", got)
	}

	// Newer T3 (done with CompletedAt=t3) replaces entire bundle atomically, clearing shelved fields!
	newDoneBundle := domain.LifecycleBundle{
		Status:      domain.StatusDone,
		CompletedAt: &t3,
	}
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "op-t3", HLC: FormatHistoricalHLC(t3, 1, "hostB"), HostID: "hostB",
		EntityType: "task", EntityKey: "local:life-1", Field: "lifecycle_bundle", OpKind: "set",
		ValueJSON: marshalJSONString(newDoneBundle),
	})
	if err != nil || !applied {
		t.Fatalf("apply T3: applied=%v err=%v", applied, err)
	}
	got2, _ := st.GetTaskMeta(ctx, id)
	if got2.Status != domain.StatusDone || got2.CompletedAt == nil || got2.ShelvedFrom != "" || got2.ShelvedUntil != nil {
		t.Fatalf("expected clean atomic transition on T3, got %+v", got2)
	}
}

func TestDeleteTaskTombstonesForExternalAndLocalTasks(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	st.SetSyncRecorder("hostA", makeTestHLCClock("hostA", 1766000000000))

	extTask := domain.Task{
		ID: "t-ext", Source: domain.SourceYunxiao, SourceOrgID: "org9", ExternalID: "BUG-99",
		Title: "外部缺陷", Status: domain.StatusInbox,
	}
	localTask := domain.Task{
		ID: "t-loc", Source: domain.SourceLocal, ExternalID: "t-loc",
		Title: "本地任务", Status: domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, extTask); err != nil {
		t.Fatalf("SaveTask ext: %v", err)
	}
	if err := st.SaveTask(ctx, localTask); err != nil {
		t.Fatalf("SaveTask local: %v", err)
	}

	if _, _, err := st.DeleteTask(ctx, "t-ext", true, nil); err != nil {
		t.Fatalf("DeleteTask ext: %v", err)
	}
	if _, _, err := st.DeleteTask(ctx, "t-loc", true, nil); err != nil {
		t.Fatalf("DeleteTask local: %v", err)
	}

	if ok, err := st.IsSyncTombstoned(ctx, "task", "yunxiao:org9:BUG-99"); err != nil || !ok {
		t.Fatalf("expected external task tombstoned in sync_tombstones, got %v err=%v", ok, err)
	}
	if ok, err := st.IsSyncTombstoned(ctx, "task", "local:t-loc"); err != nil || !ok {
		t.Fatalf("expected local task tombstoned in sync_tombstones, got %v err=%v", ok, err)
	}
	if ok, err := st.IsExternalTaskDeleted(ctx, domain.SourceYunxiao, "BUG-99"); err != nil || !ok {
		t.Fatalf("expected external task in deleted_task_tombstones, got %v err=%v", ok, err)
	}

	// Verify tombstone prevents stale remote op from resurrecting deleted local task.
	staleOp := domain.SyncOp{
		OpID: "stale-resurrect", HLC: FormatHistoricalHLC(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), 1, "hostB"),
		HostID: "hostB", EntityType: "task", EntityKey: "local:t-loc", Field: "title", OpKind: "set", ValueJSON: `"复活"`,
	}
	applied, err := st.ApplyRemoteSyncOp(ctx, staleOp)
	if err != nil || applied {
		t.Fatalf("expected tombstoned task to block stale resurrection, got applied=%v err=%v", applied, err)
	}
}

func TestDeleteWritebackKeysForTaskEmitsRemovalOp(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer stB.Close()

	stA.SetSyncRecorder("hostA", makeTestHLCClock("hostA", 1766000000000))
	task := domain.Task{
		ID: "t-wb", Source: domain.SourceDida, ExternalID: "dida-wb-1",
		Title: "回写测试", Status: domain.StatusDone,
	}
	if err := stA.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := stA.RecordWritebackSuccess(ctx, "dida365:dida-wb-1:comment:abc", "t-wb", domain.SourceDida, "dida-wb-1", "done!"); err != nil {
		t.Fatalf("RecordWritebackSuccess: %v", err)
	}
	// Replay ops to B so B also has the writeback key.
	ops1, _ := stA.ListPendingSyncOps(ctx, 200)
	ids1 := make([]string, 0, len(ops1))
	for _, op := range ops1 {
		if _, err := stB.ApplyRemoteSyncOp(ctx, op); err != nil {
			t.Fatalf("ApplyRemoteSyncOp B (%s): %v", op.Field, err)
		}
		ids1 = append(ids1, op.OpID)
	}
	_ = stA.MarkSyncOpsUploaded(ctx, ids1)

	if has, _ := stB.HasWritebackKey(ctx, "dida365:dida-wb-1:comment:abc"); !has {
		t.Fatalf("expected B to have synced writeback key before deletion")
	}

	// Now delete writeback keys on A (simulating task reopen) and verify removal tombstone op!
	if err := stA.DeleteWritebackKeysForTask(ctx, "t-wb"); err != nil {
		t.Fatalf("DeleteWritebackKeysForTask: %v", err)
	}
	ops2, _ := stA.ListPendingSyncOps(ctx, 50)
	foundRemove := false
	for _, op := range ops2 {
		if op.EntityType == "writeback" && op.OpKind == "remove" && op.EntityKey == "dida365:dida-wb-1:comment:abc" {
			foundRemove = true
		}
		if _, err := stB.ApplyRemoteSyncOp(ctx, op); err != nil {
			t.Fatalf("ApplyRemoteSyncOp B delete wb: %v", err)
		}
	}
	if !foundRemove {
		t.Fatalf("expected writeback remove tombstone op in %+v", ops2)
	}
	if has, _ := stB.HasWritebackKey(ctx, "dida365:dida-wb-1:comment:abc"); has {
		t.Fatalf("expected B's writeback key cleared after applying removal tombstone op")
	}
}

func TestExportBaselineOpsPreservesHistoricalUpdatedAt(t *testing.T) {
	ctx := context.Background()
	stNew, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open stNew: %v", err)
	}
	defer stNew.Close()
	stOld, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open stOld: %v", err)
	}
	defer stOld.Close()

	newerTS := time.Date(2026, 12, 18, 16, 0, 0, 0, time.UTC)
	olderTS := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

	// Host A has the newer task state.
	_ = stNew.SaveTask(ctx, domain.Task{
		ID: "a1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "SHARED-1",
		Title: "主机A最新标题", Status: domain.StatusReview, CreatedAt: olderTS,
	})
	_, _ = stNew.UpdateTaskQuiet(ctx, "a1", func(cur *domain.Task) (bool, error) {
		cur.UpdatedAt = newerTS
		return true, nil
	})

	// Host B has an older version of the SAME external task, plus attachments, writeback, tombstone, and shared KV.
	_ = stOld.SaveTask(ctx, domain.Task{
		ID: "b1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "SHARED-1",
		Title: "主机B陈旧标题", Status: domain.StatusInbox, CreatedAt: olderTS,
	})
	_, _ = stOld.UpdateTaskQuiet(ctx, "b1", func(cur *domain.Task) (bool, error) {
		cur.UpdatedAt = olderTS
		return true, nil
	})
	// Old attachment (60 days ago -> deferred) and fresh attachment (2 days ago -> eligible)
	_ = stOld.SaveAttachment(ctx, domain.Attachment{
		ID: "att-old", TaskID: "b1", Name: "old.png", StoredPath: "/old.png", SizeBytes: 1024,
		CreatedAt: time.Now().UTC().Add(-60 * 24 * time.Hour),
	})
	_ = stOld.SaveAttachment(ctx, domain.Attachment{
		ID: "att-new", TaskID: "b1", Name: "new.png", StoredPath: "/new.png", SizeBytes: 2048,
		CreatedAt: time.Now().UTC().Add(-2 * 24 * time.Hour),
	})
	_ = stOld.RecordWritebackSuccess(ctx, "wb-hist-1", "b1", domain.SourceYunxiao, "SHARED-1", "ok")
	_ = stOld.UpsertSyncTombstone(ctx, domain.SyncTombstone{
		EntityType: "task", SyncKey: "local:deleted-on-b", DeletedHLC: FormatHistoricalHLC(olderTS, 1, "hostB"), DeletedAt: olderTS,
	})
	_ = stOld.SetKV(ctx, "dingtalk_fallback_cursor", "2026-12-18T10:00:00Z")

	opsA, err := stNew.ExportBaselineOps(ctx, "hostA", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps A: %v", err)
	}
	opsB, err := stOld.ExportBaselineOps(ctx, "hostB", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps B: %v", err)
	}

	// Verify B's baseline contains writeback, tombstone, shared KV, and properly classified attachments.
	var sawWB, sawTB, sawKV, sawDeferredAtt, sawEligibleAtt bool
	for _, op := range opsB {
		switch op.EntityType {
		case "writeback":
			if op.EntityKey == "wb-hist-1" {
				sawWB = true
			}
		case "tombstone":
			if op.EntityKey == "task:local:deleted-on-b" {
				sawTB = true
			}
		case "setting":
			if op.EntityKey == "kv:dingtalk_fallback_cursor" {
				sawKV = true
			}
		case "blob_ref":
			var att attachmentBlobRefPayload
			if json.Unmarshal([]byte(op.ValueJSON), &att) == nil {
				if att.ID == "att-old" && att.Deferred && !att.EligibleForBlobUpload {
					sawDeferredAtt = true
				}
				if att.ID == "att-new" && !att.Deferred && att.EligibleForBlobUpload {
					sawEligibleAtt = true
				}
			}
		}
	}
	if !sawWB || !sawTB || !sawKV || !sawDeferredAtt || !sawEligibleAtt {
		t.Fatalf("baseline missing expected items: wb=%v tb=%v kv=%v defAtt=%v eligAtt=%v",
			sawWB, sawTB, sawKV, sawDeferredAtt, sawEligibleAtt)
	}

	// Apply A then B onto a clean merged Store C: older host B MUST NOT overwrite newer host A!
	stC, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open C: %v", err)
	}
	defer stC.Close()
	for _, op := range opsA {
		if _, err := stC.ApplyRemoteSyncOp(ctx, op); err != nil {
			t.Fatalf("apply A op: %v", err)
		}
	}
	for _, op := range opsB {
		if _, err := stC.ApplyRemoteSyncOp(ctx, op); err != nil {
			t.Fatalf("apply B op: %v", err)
		}
	}
	idC, _ := stC.ResolveTaskIDBySyncKey(ctx, "yunxiao:org1:SHARED-1")
	merged, _ := stC.GetTaskMeta(ctx, idC)
	if merged == nil || merged.Title != "主机A最新标题" || merged.Status != domain.StatusReview {
		t.Fatalf("older host overwrote newer host! got %+v", merged)
	}
}

func TestDryRunMergePreviewReadOnlyAndAccurate(t *testing.T) {
	ctx := context.Background()
	stLocal, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open local: %v", err)
	}
	defer stLocal.Close()
	stRemote, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open remote: %v", err)
	}
	defer stRemote.Close()

	// Local DB setup:
	// 1) Matched external task (same status)
	_ = stLocal.SaveTask(ctx, domain.Task{
		ID: "l-yx1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-1",
		Title: "共同任务1", Status: domain.StatusInbox,
	})
	// 2) Matched external task (CONFLICTING status: inbox vs done)
	_ = stLocal.SaveTask(ctx, domain.Task{
		ID: "l-dida1", Source: domain.SourceDida, ExternalID: "DIDA-1",
		Title: "共同任务2", Status: domain.StatusInbox,
	})
	// 3) Local-only task
	_ = stLocal.SaveTask(ctx, domain.Task{
		ID: "l-only", Source: domain.SourceLocal, ExternalID: "l-only",
		Title: "仅本机任务", Status: domain.StatusInbox,
	})
	// 4) DingTalk task whose sync_key differs on remote (dida365 vs dingtalk) but shares same DingTalkAnchor
	_ = stLocal.SaveTask(ctx, domain.Task{
		ID: "l-dt", Source: domain.SourceDida, ExternalID: "dida-dt-local",
		DingTalkAnchor: "dingtalk:cidRoom:msg42", Title: "钉钉重复", Status: domain.StatusInbox,
	})
	// Deferred local attachment (> 30 days)
	_ = stLocal.SaveAttachment(ctx, domain.Attachment{
		ID: "l-old-att", TaskID: "l-only", Name: "ancient.zip", StoredPath: "/a.zip", SizeBytes: 999,
		CreatedAt: time.Now().UTC().Add(-45 * 24 * time.Hour),
	})

	// Remote DB setup:
	_ = stRemote.SaveTask(ctx, domain.Task{
		ID: "r-yx1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-1",
		Title: "共同任务1", Status: domain.StatusInbox,
	})
	_ = stRemote.SaveTask(ctx, domain.Task{
		ID: "r-dida1", Source: domain.SourceDida, ExternalID: "DIDA-1",
		Title: "共同任务2", Status: domain.StatusDone,
	})
	_ = stRemote.SaveTask(ctx, domain.Task{
		ID: "r-dt", Source: domain.SourceDingTalkDida, ExternalID: "dida-dt-remote",
		DingTalkAnchor: "dingtalk:cidRoom:msg42", Title: "钉钉重复", Status: domain.StatusInbox,
	})
	_ = stRemote.SaveTask(ctx, domain.Task{
		ID: "r-only", Source: domain.SourceLocal, ExternalID: "r-only",
		Title: "远端独有", Status: domain.StatusInbox,
	})
	_ = stRemote.RecordWritebackSuccess(ctx, "wb-remote-1", "r-dida1", domain.SourceDida, "DIDA-1", "done")

	remoteOps, err := stRemote.ExportBaselineOps(ctx, "hostRemote", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps remote: %v", err)
	}

	preview, err := stLocal.DryRunMergePreview(ctx, "space-xyz", remoteOps)
	if err != nil {
		t.Fatalf("DryRunMergePreview: %v", err)
	}
	if preview.SpaceID != "space-xyz" ||
		preview.LocalTaskCount != 4 ||
		preview.RemoteTaskCount != 4 ||
		preview.MatchedExternalTasks != 3 ||
		preview.LocalOnlyTasksKept != 1 ||
		preview.RemoteOnlyTasksAdded != 1 ||
		preview.DingTalkDupsMerged != 1 ||
		preview.StatusConflicts != 1 ||
		preview.WritebackKeysMerged != 1 ||
		preview.AttachmentsDeferred != 1 {
		t.Fatalf("unexpected DryRunMergePreview: %+v", preview)
	}

	// Verify DB was NOT mutated (read-only guarantee).
	afterTasks, _ := stLocal.ListTasksLight(ctx)
	if len(afterTasks) != 4 {
		t.Fatalf("DryRunMergePreview mutated local DB: task count = %d", len(afterTasks))
	}
	if has, _ := stLocal.HasWritebackKey(ctx, "wb-remote-1"); has {
		t.Fatalf("DryRunMergePreview mutated writeback_ledger")
	}
}

func TestForwardCompatibleUnknownEntityAndFieldPreserved(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// 1. Unknown entity_type from a newer minor version
	hlc1 := FormatHistoricalHLC(time.Now().UTC(), 1, "hostFuture")
	applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID:       "future-op-1",
		HLC:        hlc1,
		HostID:     "hostFuture",
		EntityType: "future_canvas_v2",
		EntityKey:  "canvas:1",
		Field:      "nodes",
		OpKind:     "set",
		ValueJSON:  `[{"id":"n1"}]`,
	})
	if err != nil || !applied {
		t.Fatalf("expected unknown entity_type preserved without error, got applied=%v err=%v", applied, err)
	}
	if fc, _ := st.GetFieldClock(ctx, "future_canvas_v2", "canvas:1", "nodes"); fc != hlc1 {
		t.Fatalf("expected field clock advanced for unknown entity_type, got %q", fc)
	}
	// Must NOT appear in pending upload queue (preserved with uploaded=1).
	if cnt, _ := st.CountPendingSyncOps(ctx); cnt != 0 {
		t.Fatalf("expected 0 pending ops for preserved remote unknown op, got %d", cnt)
	}

	// 2. Unknown field on a known "task" entity
	_ = st.SaveTask(ctx, domain.Task{ID: "t-fc", Source: domain.SourceLocal, Title: "正常任务", Status: domain.StatusInbox})
	hlc2 := FormatHistoricalHLC(time.Now().UTC().Add(time.Second), 2, "hostFuture")
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID:       "future-op-2",
		HLC:        hlc2,
		HostID:     "hostFuture",
		EntityType: "task",
		EntityKey:  "local:t-fc",
		Field:      "future_ai_confidence_score",
		OpKind:     "set",
		ValueJSON:  `0.97`,
	})
	if err != nil || !applied {
		t.Fatalf("expected unknown task field preserved without error, got applied=%v err=%v", applied, err)
	}
	if fc, _ := st.GetFieldClock(ctx, "task", "local:t-fc", "future_ai_confidence_score"); fc != hlc2 {
		t.Fatalf("expected field clock advanced for unknown task field, got %q", fc)
	}
	got, _ := st.GetTaskMeta(ctx, "t-fc")
	if got == nil || got.Title != "正常任务" {
		t.Fatalf("existing task corrupted after unknown field op: %+v", got)
	}
}

func TestSaveBatchMergeDeterministicSyncKeyRegardlessOfOrder(t *testing.T) {
	ctx := context.Background()

	// Pure function check
	k1 := DeterministicBatchSyncKey([]string{"yunxiao:o:1", "dida365:2", "local:3"})
	k2 := DeterministicBatchSyncKey([]string{"local:3", "yunxiao:o:1", "dida365:2", "dida365:2"})
	if k1 == "" || k1 != k2 {
		t.Fatalf("DeterministicBatchSyncKey not order-independent: %q vs %q", k1, k2)
	}

	runMerge := func(orderReversed bool) (string, []domain.SyncOp) {
		st, err := Open(t.TempDir())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer st.Close()
		st.SetSyncRecorder("hostA", makeTestHLCClock("hostA", 1766000000000))

		subA := domain.Task{ID: "id-a", Source: domain.SourceYunxiao, SourceOrgID: "o1", ExternalID: "E-A", Title: "A", Status: domain.StatusInbox}
		subB := domain.Task{ID: "id-b", Source: domain.SourceDida, ExternalID: "E-B", Title: "B", Status: domain.StatusInbox}
		_ = st.SaveTask(ctx, subA)
		_ = st.SaveTask(ctx, subB)
		// Clear initial ops
		initOps, _ := st.ListPendingSyncOps(ctx, 200)
		ids := make([]string, len(initOps))
		for i, o := range initOps {
			ids[i] = o.OpID
		}
		_ = st.MarkSyncOpsUploaded(ctx, ids)

		subs := []domain.Task{subA, subB}
		subRefs := []domain.BatchSubtask{{TaskID: "id-a", Title: "A"}, {TaskID: "id-b", Title: "B"}}
		if orderReversed {
			subs = []domain.Task{subB, subA}
			subRefs = []domain.BatchSubtask{{TaskID: "id-b", Title: "B"}, {TaskID: "id-a", Title: "A"}}
		}
		batch := domain.Task{
			ID: "batch-local-id", Source: domain.SourceLocal, ExternalID: "batch-local-id",
			Title: "合并任务", Status: domain.StatusQueued, Subtasks: subRefs,
		}
		if err := st.SaveBatchMerge(ctx, batch, subs); err != nil {
			t.Fatalf("SaveBatchMerge: %v", err)
		}
		savedBatch, _ := st.GetTaskMeta(ctx, "batch-local-id")
		ops, _ := st.ListPendingSyncOps(ctx, 200)
		return savedBatch.SyncKey, ops
	}

	skForward, opsForward := runMerge(false)
	skReverse, _ := runMerge(true)
	if skForward == "" || skForward != skReverse {
		t.Fatalf("SaveBatchMerge sync_key differed by subtask order: %q vs %q", skForward, skReverse)
	}
	// Verify cross-entity references in emitted ops were translated to sync_keys!
	foundParentSyncKey := false
	foundSubtaskSyncKey := false
	for _, op := range opsForward {
		if op.Field == "parent_batch_id" && strings.Contains(op.ValueJSON, skForward) {
			foundParentSyncKey = true
		}
		if op.Field == "subtasks" && strings.Contains(op.ValueJSON, "yunxiao:o1:E-A") && strings.Contains(op.ValueJSON, "dida365:E-B") {
			foundSubtaskSyncKey = true
		}
	}
	if !foundParentSyncKey || !foundSubtaskSyncKey {
		t.Fatalf("expected cross-entity refs translated to sync_keys: parent=%v subtasks=%v", foundParentSyncKey, foundSubtaskSyncKey)
	}
}

func TestSyncCRUDHelpersAndConnectPeerRoles(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// SyncSpaceMeta CRUD
	meta := domain.SyncSpaceMeta{
		SpaceID: "sp-123", SpacePubKey: "pk-1", RecoveryXPub: "rx-1",
		GroupEpoch: 2, MailboxKind: domain.SyncMailboxRelay, SyncCredentials: true,
		MachineGUIDHash: "mgh-1", HostID: "host-1", HostName: "WorkPC", EpochKeyB64: "ek-1",
	}
	if err := st.SaveSyncSpaceMeta(ctx, meta); err != nil {
		t.Fatalf("SaveSyncSpaceMeta: %v", err)
	}
	gotMeta, err := st.GetSyncSpaceMeta(ctx)
	if err != nil || gotMeta == nil || gotMeta.SpaceID != "sp-123" || gotMeta.GroupEpoch != 2 || !gotMeta.SyncCredentials || gotMeta.EpochKeyB64 != "ek-1" {
		t.Fatalf("GetSyncSpaceMeta mismatch: %+v err=%v", gotMeta, err)
	}
	if err := st.DeleteSyncSpaceMeta(ctx); err != nil {
		t.Fatalf("DeleteSyncSpaceMeta: %v", err)
	}
	if gone, _ := st.GetSyncSpaceMeta(ctx); gone != nil {
		t.Fatalf("expected nil after DeleteSyncSpaceMeta")
	}

	// TaskRuns CRUD + heartbeat filtering
	now := time.Now().UTC()
	_ = st.UpsertTaskRun(ctx, domain.TaskRunProjection{
		RunID: "run-stale", SyncKey: "local:t1", OwnerHostID: "h1", OwnerHostName: "PC1",
		Status: domain.StatusRunning, HeartbeatAt: now.Add(-5 * time.Minute), UpdatedAt: now.Add(-5 * time.Minute),
	})
	_ = st.UpsertTaskRun(ctx, domain.TaskRunProjection{
		RunID: "run-live", SyncKey: "local:t1", OwnerHostID: "h2", OwnerHostName: "PC2",
		Status: domain.StatusRunning, HeartbeatAt: now, UpdatedAt: now,
	})
	allRuns, _ := st.ListTaskRunsBySyncKey(ctx, "local:t1")
	if len(allRuns) != 2 {
		t.Fatalf("expected 2 runs, got %d", len(allRuns))
	}
	activeRuns, _ := st.ListActiveTaskRuns(ctx, 90*time.Second)
	if len(activeRuns) != 1 || activeRuns[0].RunID != "run-live" {
		t.Fatalf("expected only run-live active, got %+v", activeRuns)
	}
	latest, _ := st.GetLatestActiveRun(ctx, "local:t1", 90*time.Second)
	if latest == nil || latest.RunID != "run-live" {
		t.Fatalf("GetLatestActiveRun = %+v", latest)
	}

	// SyncCursor CRUD
	_ = st.SaveSyncCursor(ctx, domain.SyncCursor{HostID: "h2", HostName: "HomePC", LastChunk: "0001_0010.enc"})
	cur, _ := st.GetSyncCursor(ctx, "h2")
	if cur == nil || cur.LastChunk != "0001_0010.enc" {
		t.Fatalf("GetSyncCursor = %+v", cur)
	}
	if curs, _ := st.ListSyncCursors(ctx); len(curs) != 1 {
		t.Fatalf("ListSyncCursors len = %d", len(curs))
	}

	// LocalRepoMapping CRUD
	_ = st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: "sha256:repo1", RepoName: "StarHelm", LocalPath: `D:\mywork\StarHelm`, WIPBranchMode: domain.WIPModeManualOnHandoff,
	})
	maps, _ := st.ListLocalRepoMappings(ctx)
	if len(maps) != 1 || maps[0].LocalPath != `D:\mywork\StarHelm` {
		t.Fatalf("ListLocalRepoMappings = %+v", maps)
	}
	_ = st.DeleteLocalRepoMapping(ctx, "sha256:repo1")
	if maps2, _ := st.ListLocalRepoMappings(ctx); len(maps2) != 0 {
		t.Fatalf("expected 0 repo mappings after delete")
	}

	// Connect ListPairedPeersByRole & UpsertPairedPeer (preserving legacy empty role == mobile)
	_ = st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID: "mob-legacy", DevicePubKey: "pk-mob-1", Fingerprint: "fp1", Name: "iPhone", Platform: "ios",
	})
	_ = st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID: "desk-1", DevicePubKey: "pk-desk-1", Fingerprint: "fp2", Name: "HomePC", Platform: "desktop", Role: "desktop_peer", SpaceID: "sp-1", HostID: "h2",
	})
	mobiles, err := st.ListPairedPeersByRole(ctx, "mobile")
	if err != nil || len(mobiles) != 1 || mobiles[0].ID != "mob-legacy" {
		t.Fatalf("ListPairedPeersByRole(mobile) = %+v err=%v", mobiles, err)
	}
	desktops, err := st.ListPairedPeersByRole(ctx, "desktop_peer")
	if err != nil || len(desktops) != 1 || desktops[0].ID != "desk-1" {
		t.Fatalf("ListPairedPeersByRole(desktop_peer) = %+v err=%v", desktops, err)
	}

	// Monotonic DingTalk cursor max-merge: older remote cursor must NOT rewind newer local cursor!
	_ = st.SetKV(ctx, "dingtalk_fallback_cursor", "2026-12-19T12:00:00Z")
	_, _ = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "cur-old", HLC: FormatHistoricalHLC(time.Now().UTC().Add(time.Minute), 1, "h2"),
		HostID: "h2", EntityType: "setting", EntityKey: "kv:dingtalk_fallback_cursor",
		Field: "value", OpKind: "set", ValueJSON: `"2026-12-18T00:00:00Z"`,
	})
	if gotCursor, _ := st.GetKV(ctx, "dingtalk_fallback_cursor"); gotCursor != "2026-12-19T12:00:00Z" {
		t.Fatalf("older remote cursor rewound local cursor to %q", gotCursor)
	}
}

func TestCRDTKVKeysMergeEvenWhenRemoteHLCLessThanLocal(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	localHighHLC := FormatHistoricalHLC(base.Add(10*time.Minute), 1, "host-a")
	remoteLowHLC := FormatHistoricalHLC(base.Add(1*time.Minute), 1, "host-b")
	remoteHigherHLC := FormatHistoricalHLC(base.Add(20*time.Minute), 1, "host-b")

	// 1. max_ts cursor (dingtalk_fallback_cursor & dingtalk_fallback_cursor_atme) merges when remote.HLC < local.HLC.
	st.SetSyncRecorder("host-a", func() string { return localHighHLC })
	if err := st.SetKV(ctx, "dingtalk_fallback_cursor", "2026-12-19T10:00:00Z"); err != nil {
		t.Fatalf("SetKV cursor: %v", err)
	}
	applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "cur-max-low-hlc", HLC: remoteLowHLC, HostID: "host-b",
		EntityType: "setting", EntityKey: "kv:dingtalk_fallback_cursor", Field: "value",
		OpKind: "set", ValueJSON: `"2026-12-19T11:30:00Z"`,
	})
	if err != nil || !applied {
		t.Fatalf("expected max_ts cursor merge to apply even with lower HLC, applied=%v err=%v", applied, err)
	}
	if got, _ := st.GetKV(ctx, "dingtalk_fallback_cursor"); got != "2026-12-19T11:30:00Z" {
		t.Fatalf("cursor = %q, want 2026-12-19T11:30:00Z", got)
	}
	if clk, _ := st.GetFieldClock(ctx, "setting", "kv:dingtalk_fallback_cursor", "value"); clk != localHighHLC {
		t.Fatalf("field clock regressed to %q, want %q", clk, localHighHLC)
	}
	// Higher HLC with older timestamp advances field clock but does NOT rewind cursor.
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "cur-stale-high-hlc", HLC: remoteHigherHLC, HostID: "host-b",
		EntityType: "setting", EntityKey: "kv:dingtalk_fallback_cursor", Field: "value",
		OpKind: "set", ValueJSON: `"2026-12-19T09:00:00Z"`,
	})
	if err != nil || !applied {
		t.Fatalf("expected higher HLC op to advance clock without rewinding, applied=%v err=%v", applied, err)
	}
	if got, _ := st.GetKV(ctx, "dingtalk_fallback_cursor"); got != "2026-12-19T11:30:00Z" {
		t.Fatalf("cursor rewound to %q", got)
	}
	if clk, _ := st.GetFieldClock(ctx, "setting", "kv:dingtalk_fallback_cursor", "value"); clk != remoteHigherHLC {
		t.Fatalf("field clock = %q, want %q", clk, remoteHigherHLC)
	}

	// 2. dingtalk_processed_msgids union (dtPersistedProcessedState format) when remote.HLC < local.HLC.
	if err := st.SetKV(ctx, "dingtalk_processed_msgids", `{"order":["m1","m2"],"prios":{"m1":1,"m2":2}}`); err != nil {
		t.Fatalf("SetKV msgids: %v", err)
	}
	remStateJSON, _ := json.Marshal(`{"order":["m1","m3"],"prios":{"m1":3,"m3":2}}`)
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "msgids-low-hlc", HLC: remoteLowHLC, HostID: "host-b",
		EntityType: "setting", EntityKey: "kv:dingtalk_processed_msgids", Field: "value",
		OpKind: "set", ValueJSON: string(remStateJSON),
	})
	if err != nil || !applied {
		t.Fatalf("expected msgids union to apply even with lower HLC, applied=%v err=%v", applied, err)
	}
	gotMsgIDsRaw, _ := st.GetKV(ctx, "dingtalk_processed_msgids")
	var mergedState struct {
		Order []string       `json:"order"`
		Prios map[string]int `json:"prios"`
	}
	if err := json.Unmarshal([]byte(gotMsgIDsRaw), &mergedState); err != nil {
		t.Fatalf("unmarshal merged msgids %q: %v", gotMsgIDsRaw, err)
	}
	if mergedState.Prios["m1"] != 3 || mergedState.Prios["m2"] != 2 || mergedState.Prios["m3"] != 2 {
		t.Fatalf("unexpected merged msgids prios: %+v", mergedState.Prios)
	}

	// 3. Union KV keys (quality_lessons_v1, dingtalk_voice_excluded_v1, split_jobs_persist) when remote.HLC < local.HLC.
	if err := st.SetKV(ctx, "quality_lessons_v1", `[{"id":"l1","title":"Local lesson","updatedAt":"2026-12-19T10:00:00Z"}]`); err != nil {
		t.Fatalf("SetKV lessons: %v", err)
	}
	remLessonsJSON, _ := json.Marshal(`[{"id":"l2","title":"Remote lesson","updatedAt":"2026-12-19T09:50:00Z"}]`)
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "lessons-low-hlc", HLC: remoteLowHLC, HostID: "host-b",
		EntityType: "setting", EntityKey: "kv:quality_lessons_v1", Field: "value",
		OpKind: "set", ValueJSON: string(remLessonsJSON),
	})
	if err != nil || !applied {
		t.Fatalf("expected quality_lessons_v1 union with lower HLC, applied=%v err=%v", applied, err)
	}
	gotLessonsRaw, _ := st.GetKV(ctx, "quality_lessons_v1")
	if !strings.Contains(gotLessonsRaw, `"l1"`) || !strings.Contains(gotLessonsRaw, `"l2"`) {
		t.Fatalf("expected both l1 and l2 after union, got %s", gotLessonsRaw)
	}

	if err := st.SetKV(ctx, "dingtalk_voice_excluded_v1", `["msg-a"]`); err != nil {
		t.Fatalf("SetKV voice excluded: %v", err)
	}
	remExclJSON, _ := json.Marshal(`["msg-b"]`)
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "excl-low-hlc", HLC: remoteLowHLC, HostID: "host-b",
		EntityType: "setting", EntityKey: "kv:dingtalk_voice_excluded_v1", Field: "value",
		OpKind: "set", ValueJSON: string(remExclJSON),
	})
	if err != nil || !applied {
		t.Fatalf("expected dingtalk_voice_excluded_v1 union with lower HLC, applied=%v err=%v", applied, err)
	}
	gotExcl, _ := st.GetKV(ctx, "dingtalk_voice_excluded_v1")
	if !strings.Contains(gotExcl, `"msg-a"`) || !strings.Contains(gotExcl, `"msg-b"`) {
		t.Fatalf("expected both msg-a and msg-b, got %s", gotExcl)
	}

	if err := st.SetKV(ctx, "split_jobs_persist", `[{"taskId":"t1","status":"done","updatedAt":"2026-12-19T10:00:00Z"}]`); err != nil {
		t.Fatalf("SetKV split_jobs_persist: %v", err)
	}
	remJobsJSON, _ := json.Marshal(`[{"taskId":"t2","status":"done","updatedAt":"2026-12-19T09:00:00Z"}]`)
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "split-low-hlc", HLC: remoteLowHLC, HostID: "host-b",
		EntityType: "setting", EntityKey: "kv:split_jobs_persist", Field: "value",
		OpKind: "set", ValueJSON: string(remJobsJSON),
	})
	if err != nil || !applied {
		t.Fatalf("expected split_jobs_persist union with lower HLC, applied=%v err=%v", applied, err)
	}
	gotJobs, _ := st.GetKV(ctx, "split_jobs_persist")
	if !strings.Contains(gotJobs, `"t1"`) || !strings.Contains(gotJobs, `"t2"`) {
		t.Fatalf("expected both t1 and t2, got %s", gotJobs)
	}
}

func TestRemoteTombstoneUnseenExternalTaskPreventsResurrection(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	hlc := FormatHistoricalHLC(now, 1, "host-a")

	// Remote tombstone for an unseen Yunxiao task (never present locally in tasks table).
	yxTB := domain.SyncTombstone{
		EntityType: "task",
		SyncKey:    "yunxiao:org1:YX-999",
		DeletedHLC: hlc,
		DeletedAt:  now,
	}
	yxRaw, _ := json.Marshal(yxTB)
	applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "tb-yx-999", HLC: hlc, HostID: "host-a",
		EntityType: "tombstone", EntityKey: "task:yunxiao:org1:YX-999", Field: "deleted",
		OpKind: "tombstone", ValueJSON: string(yxRaw),
	})
	if err != nil || !applied {
		t.Fatalf("ApplyRemoteSyncOp yunxiao tombstone: applied=%v err=%v", applied, err)
	}
	if deleted, err := st.IsExternalTaskDeleted(ctx, domain.SourceYunxiao, "YX-999"); err != nil || !deleted {
		t.Fatalf("expected yunxiao YX-999 in deleted_task_tombstones, deleted=%v err=%v", deleted, err)
	}
	if tb, err := st.IsSyncTombstoned(ctx, "task", "yunxiao:org1:YX-999"); err != nil || !tb {
		t.Fatalf("expected yunxiao:org1:YX-999 in sync_tombstones, tb=%v err=%v", tb, err)
	}

	// Remote tombstone for an unseen Dida365 task.
	hlc2 := FormatHistoricalHLC(now, 2, "host-a")
	didaTB := domain.SyncTombstone{
		EntityType: "task",
		SyncKey:    "dida365:DIDA-888",
		DeletedHLC: hlc2,
		DeletedAt:  now,
	}
	didaRaw, _ := json.Marshal(didaTB)
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "tb-dida-888", HLC: hlc2, HostID: "host-a",
		EntityType: "tombstone", EntityKey: "task:dida365:DIDA-888", Field: "deleted",
		OpKind: "tombstone", ValueJSON: string(didaRaw),
	})
	if err != nil || !applied {
		t.Fatalf("ApplyRemoteSyncOp dida tombstone: applied=%v err=%v", applied, err)
	}
	if deleted, err := st.IsExternalTaskDeleted(ctx, domain.SourceDida, "DIDA-888"); err != nil || !deleted {
		t.Fatalf("expected dida365 DIDA-888 in deleted_task_tombstones, deleted=%v err=%v", deleted, err)
	}
	if deleted, err := st.IsExternalTaskDeleted(ctx, domain.SourceDingTalkDida, "DIDA-888"); err != nil || !deleted {
		t.Fatalf("expected dingtalk_dida DIDA-888 also blocked by deleted_task_tombstones, deleted=%v err=%v", deleted, err)
	}
}

func TestApplyRemoteTaskOpTxMergesExternalIDCollision(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	// Local task exists with sync_key = "dingtalk:msg-900" and (source=dingtalk_dida, external_id=dida-900).
	localDT := domain.Task{
		ID:             "dt_local900",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "dida-900",
		DingTalkAnchor: "dingtalk:msg-900",
		SyncKey:        "dingtalk:msg-900",
		Title:          "Original DingTalk Task",
		Status:         domain.StatusInbox,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := st.SaveTask(ctx, localDT); err != nil {
		t.Fatalf("SaveTask localDT: %v", err)
	}

	// Remote host sends ops under sync_key = "dida365:dida-900" carrying the same external_id.
	hlc1 := FormatHistoricalHLC(now.Add(time.Minute), 1, "host-b")
	applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "col-1", HLC: hlc1, HostID: "host-b",
		EntityType: "task", EntityKey: "dida365:dida-900", Field: "title",
		OpKind: "set", ValueJSON: `"Merged From Dida"`,
	})
	if err != nil || !applied {
		t.Fatalf("ApplyRemoteSyncOp colliding dida365 op failed: applied=%v err=%v", applied, err)
	}

	tasks, err := st.ListTasks(ctx)
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected 1 merged task row, got %d", len(tasks))
	}
	if tasks[0].ID != "dt_local900" || tasks[0].Title != "Merged From Dida" || tasks[0].SyncKey != "dingtalk:msg-900" {
		t.Fatalf("unexpected merged task: %+v", tasks[0])
	}
	canon, err := st.ResolveCanonicalSyncKey(ctx, "dida365:dida-900")
	if err != nil || canon != "dingtalk:msg-900" {
		t.Fatalf("expected alias dida365:dida-900 -> dingtalk:msg-900, got %q err=%v", canon, err)
	}

	// Second collision scenario: remote Yunxiao task arrives under different org prefix for same external_id.
	localYX := domain.Task{
		ID:          "tsk_yx500",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "orgA",
		ExternalID:  "YX-500",
		SyncKey:     "yunxiao:orgA:YX-500",
		Title:       "YX Local",
		Status:      domain.StatusInbox,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, localYX); err != nil {
		t.Fatalf("SaveTask localYX: %v", err)
	}
	hlc2 := FormatHistoricalHLC(now.Add(2*time.Minute), 1, "host-b")
	applied, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "col-yx", HLC: hlc2, HostID: "host-b",
		EntityType: "task", EntityKey: "yunxiao:orgB:YX-500", Field: "title",
		OpKind: "set", ValueJSON: `"YX Merged"`,
	})
	if err != nil || !applied {
		t.Fatalf("ApplyRemoteSyncOp colliding yunxiao op failed: applied=%v err=%v", applied, err)
	}
	gotYX, err := st.GetTask(ctx, "tsk_yx500")
	if err != nil || gotYX == nil || gotYX.Title != "YX Merged" {
		t.Fatalf("expected YX task merged onto tsk_yx500, got %+v err=%v", gotYX, err)
	}

	// Third collision scenario: subsequent external_id mutation on an already-seeded dingtalk row collides with dida365 row.
	localDida := domain.Task{
		ID:         "tsk_dida901",
		Source:     domain.SourceDida,
		ExternalID: "dida-901",
		SyncKey:    "dida365:dida-901",
		Title:      "Existing Dida",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.SaveTask(ctx, localDida); err != nil {
		t.Fatalf("SaveTask localDida: %v", err)
	}
	hlc3 := FormatHistoricalHLC(now.Add(3*time.Minute), 1, "host-b")
	if _, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "col-dt-title", HLC: hlc3, HostID: "host-b",
		EntityType: "task", EntityKey: "dingtalk:msg-901", Field: "title",
		OpKind: "set", ValueJSON: `"Seeded DT"`,
	}); err != nil {
		t.Fatalf("seed dingtalk:msg-901: %v", err)
	}
	hlc4 := FormatHistoricalHLC(now.Add(4*time.Minute), 1, "host-b")
	if _, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "col-dt-ext", HLC: hlc4, HostID: "host-b",
		EntityType: "task", EntityKey: "dingtalk:msg-901", Field: "external_id",
		OpKind: "set", ValueJSON: `"dida-901"`,
	}); err != nil {
		t.Fatalf("ApplyRemoteSyncOp external_id collision failed: %v", err)
	}
	canon2, err := st.ResolveCanonicalSyncKey(ctx, "dingtalk:msg-901")
	if err != nil || canon2 != "dida365:dida-901" {
		t.Fatalf("expected alias dingtalk:msg-901 -> dida365:dida-901, got %q err=%v", canon2, err)
	}
}

func TestResetSyncableTablesForSpaceJoin(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	st.SetSyncRecorder("host-a", makeTestHLCClock("host-a", time.Now().UTC().UnixMilli()))
	now := time.Now().UTC()

	// Populate syncable tables.
	_ = st.SaveTask(ctx, domain.Task{ID: "t1", Source: domain.SourceLocal, ExternalID: "t1", Title: "T1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now})
	_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{ID: "cr1", RepoName: "StarHelm", LocalID: "1", Status: domain.CRStatusQueued, UpdatedAt: now})
	_ = st.SaveAutomation(ctx, domain.AutomationRule{ID: "a1", Name: "Auto", Enabled: true, CreatedAt: now, UpdatedAt: now})
	_ = st.SaveAutomationRun(ctx, domain.AutomationRun{ID: "ar1", AutomationID: "a1", Status: "done", StartedAt: now})
	_ = st.SaveChatSession(ctx, domain.ChatSession{ID: "cs1", Title: "Chat", CreatedAt: now, UpdatedAt: now})
	_ = st.SaveChatMessage(ctx, domain.ChatMessage{ID: "cm1", SessionID: "cs1", Role: "user", Content: "hi", CreatedAt: now})
	_ = st.RecordWritebackSuccess(ctx, "wb1", "t1", domain.SourceDida, "d1", "ok")
	_ = st.UpsertSyncTombstone(ctx, domain.SyncTombstone{EntityType: "task", SyncKey: "local:gone", DeletedHLC: FormatHistoricalHLC(now, 1, "host-a"), DeletedAt: now})
	_ = st.UpsertTaskAlias(ctx, domain.TaskAlias{AliasKey: "a:1", CanonicalKey: "c:1", Reason: "test"})
	_ = st.SaveSyncCursor(ctx, domain.SyncCursor{HostID: "h2", LastChunk: "0001.enc"})
	_ = st.UpsertTaskRun(ctx, domain.TaskRunProjection{RunID: "r1", SyncKey: "local:t1", OwnerHostID: "host-a", OwnerHostName: "A", Status: domain.StatusRunning, HeartbeatAt: now, UpdatedAt: now})

	// Populate preserved local tables.
	_ = st.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{HostID: "host-local", PubKeyB64: "pk-local", PrivKeyB64: "sk-local", CreatedAt: now})
	_ = st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{ID: "dev1", DevicePubKey: "pk1", Fingerprint: "fp1", Name: "Phone", Platform: "ios"})
	_ = st.SetKV(ctx, "custom_local_kv", "keep-me")
	_ = st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{RepoCanonicalID: "sha256:repo1", RepoName: "StarHelm", LocalPath: `D:\mywork\StarHelm`})

	if err := st.ResetSyncableTablesForSpaceJoin(ctx); err != nil {
		t.Fatalf("ResetSyncableTablesForSpaceJoin: %v", err)
	}

	syncableTables := []string{
		"tasks", "code_review_items", "automations", "automation_runs",
		"chat_sessions", "chat_messages", "writeback_ledger", "sync_tombstones",
		"sync_field_clocks", "task_aliases", "sync_cursors", "task_runs", "sync_ops",
	}
	for _, tbl := range syncableTables {
		var cnt int
		if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tbl).Scan(&cnt); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if cnt != 0 {
			t.Fatalf("expected table %s cleared to 0 rows, got %d", tbl, cnt)
		}
	}

	// Verify preserved tables remain intact.
	if ident, err := st.GetConnectHostIdentity(ctx); err != nil || ident == nil || ident.HostID != "host-local" {
		t.Fatalf("connect_host_identity not preserved: %+v err=%v", ident, err)
	}
	if devs, err := st.ListPairedMobileDevices(ctx); err != nil || len(devs) != 1 || devs[0].ID != "dev1" {
		t.Fatalf("connect_paired_devices not preserved: %+v err=%v", devs, err)
	}
	if val, err := st.GetKV(ctx, "custom_local_kv"); err != nil || val != "keep-me" {
		t.Fatalf("kv_settings not preserved: %q err=%v", val, err)
	}
	if maps, err := st.ListLocalRepoMappings(ctx); err != nil || len(maps) != 1 || maps[0].RepoCanonicalID != "sha256:repo1" {
		t.Fatalf("local_repo_mappings not preserved: %+v err=%v", maps, err)
	}
}

func TestSettingsLockSafetyIndexAndReferencedBlobHashes(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(tmpDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// 1. Verify idx_task_runs_status_upd exists.
	var idxName string
	if err := st.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_task_runs_status_upd'`).Scan(&idxName); err != nil || idxName != "idx_task_runs_status_upd" {
		t.Fatalf("expected index idx_task_runs_status_upd to exist, got %q err=%v", idxName, err)
	}

	// 2. Concurrent UpdateSettings + ApplyRemoteSyncOp on app_settings must not race or lose updates.
	if _, err := st.LoadSettings(ctx); err != nil {
		t.Fatalf("LoadSettings warm: %v", err)
	}
	baseMs := time.Now().UTC().UnixMilli()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			_, _ = st.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
				cfg.MaxConcurrency = 3 + (i % 4)
				return nil
			})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			_, _ = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
				OpID: fmt.Sprintf("set-op-%d", i), HLC: FormatHistoricalHLC(time.UnixMilli(baseMs+int64(i+1)*1000), uint16(i+1), "host-b"),
				HostID: "host-b", EntityType: "setting", EntityKey: "app_settings", Field: "autoArchiveDays",
				OpKind: "set", ValueJSON: fmt.Sprintf("%d", 20+i),
			})
		}
	}()
	wg.Wait()
	finalCfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings after concurrent updates: %v", err)
	}
	if finalCfg.AutoArchiveDays != 34 {
		t.Fatalf("expected remote AutoArchiveDays=34 preserved (no stale overwrite/cache), got %d", finalCfg.AutoArchiveDays)
	}
	if finalCfg.MaxConcurrency < 3 || finalCfg.MaxConcurrency > 6 {
		t.Fatalf("expected local MaxConcurrency mutation preserved, got %d", finalCfg.MaxConcurrency)
	}

	// 3. ListReferencedBlobHashes aggregates task_runs.delta_blob_sha256, task_attachments, and sync_ops (blob_ref).
	now := time.Now().UTC()
	deltaHash := strings.Repeat("a", 64)
	attTokenHash := strings.Repeat("b", 64)
	opBlobHash := strings.Repeat("c", 64)

	_ = st.UpsertTaskRun(ctx, domain.TaskRunProjection{
		RunID: "run-blob", SyncKey: "local:t-blob", OwnerHostID: "h1", OwnerHostName: "H1",
		Status: domain.StatusRunning, DeltaBlobSHA256: deltaHash, HeartbeatAt: now, UpdatedAt: now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t-blob", Source: domain.SourceLocal, ExternalID: "t-blob", Title: "Blob Task",
		Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	})
	attFile := filepath.Join(tmpDir, "sample.txt")
	attData := []byte("hello attachment blob content")
	if err := os.WriteFile(attFile, attData, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	attSum := sha256.Sum256(attData)
	attFileHash := hex.EncodeToString(attSum[:])

	_ = st.SaveAttachment(ctx, domain.Attachment{
		ID: "att-1", TaskID: "t-blob", Name: "sample.txt", StoredPath: attFile, SizeBytes: int64(len(attData)), CreatedAt: now,
	})
	_ = st.SaveAttachment(ctx, domain.Attachment{
		ID: "att-2", TaskID: "t-blob", Name: "remote.bin", StoredPath: "blobs/" + attTokenHash + ".enc", SizeBytes: 12, CreatedAt: now,
	})
	_, err = st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID: "blob-ref-1", HLC: FormatHistoricalHLC(now, 1, "h2"), HostID: "h2",
		EntityType: "blob_ref", EntityKey: "local:t-blob", Field: "att:remote",
		OpKind: "set", ValueJSON: fmt.Sprintf(`{"id":"att-r","blobSha256":"%s"}`, opBlobHash),
	})
	if err != nil {
		t.Fatalf("ApplyRemoteSyncOp blob_ref: %v", err)
	}

	refs, err := st.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes: %v", err)
	}
	for label, want := range map[string]string{
		"delta":      deltaHash,
		"attFile":    attFileHash,
		"attToken":   attTokenHash,
		"syncOpBlob": opBlobHash,
	} {
		if !refs[want] {
			t.Fatalf("missing %s hash %s in ListReferencedBlobHashes: %+v", label, want, refs)
		}
	}
}

func TestApplyRemoteSyncOpsBatchAndChunking(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Attach local recorder to prove ApplyRemoteSyncOpsBatch emits ZERO echo ops.
	baseMs := time.Now().UTC().UnixMilli()
	st.SetSyncRecorder("host-a", makeTestHLCClock("host-a", baseMs))

	ops := make([]domain.SyncOp, 0, 330)
	seq := uint16(0)
	nextHLC := func() string {
		seq++
		return FormatHistoricalHLC(time.UnixMilli(baseMs+int64(seq)*10), seq, "host-b")
	}

	// Build 300 task title ops spanning >250 chunk boundary, interleaved with app_settings ops!
	for i := 0; i < 300; i++ {
		h := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       fmt.Sprintf("batch-task-%d", i),
			HLC:        h,
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  fmt.Sprintf("local:batch-%03d", i),
			Field:      "title",
			OpKind:     "set",
			ValueJSON:  fmt.Sprintf(`"Batch Task %03d"`, i),
		})
		if i == 120 {
			hSet := nextHLC()
			ops = append(ops, domain.SyncOp{
				OpID:       "batch-set-archive",
				HLC:        hSet,
				HostID:     "host-b",
				EntityType: "setting",
				EntityKey:  "app_settings",
				Field:      "autoArchiveDays",
				OpKind:     "set",
				ValueJSON:  `42`,
			})
		}
	}

	applied, err := st.ApplyRemoteSyncOpsBatch(ctx, ops)
	if err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch: %v", err)
	}
	if applied != len(ops) {
		t.Fatalf("expected %d applied ops, got %d", len(ops), applied)
	}

	tasks, err := st.ListTasksLight(ctx)
	if err != nil {
		t.Fatalf("ListTasksLight: %v", err)
	}
	if len(tasks) != 300 {
		t.Fatalf("expected 300 materialized tasks, got %d", len(tasks))
	}
	cfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if cfg.AutoArchiveDays != 42 {
		t.Fatalf("expected AutoArchiveDays=42 from interleaved app_settings op, got %d", cfg.AutoArchiveDays)
	}
	if pending, err := st.CountPendingSyncOps(ctx); err != nil || pending != 0 {
		t.Fatalf("expected 0 echo sync_ops after batch apply, got %d (err=%v)", pending, err)
	}

	// Re-applying exact same batch is idempotent and applies 0 ops.
	applied2, err := st.ApplyRemoteSyncOpsBatch(ctx, ops)
	if err != nil {
		t.Fatalf("second ApplyRemoteSyncOpsBatch: %v", err)
	}
	if applied2 != 0 {
		t.Fatalf("expected 0 applied on idempotent replay, got %d", applied2)
	}
}

func TestCredentialsOptOutDoesNotPoisonClockAndEmitCredentialsSyncOp(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	baseMs := time.Now().UTC().UnixMilli()
	st.SetSyncRecorder("host-a", makeTestHLCClock("host-a", baseMs))
	st.SetSyncCredentialsEnabled(false)

	remoteHLC := FormatHistoricalHLC(time.UnixMilli(baseMs+5000), 1, "host-b")
	credPayload := marshalJSONString(syncedCredentialsBundle{
		YunxiaoToken: "yx-secret-token-123",
		DidaToken:    "dida-secret-token-456",
	})
	credOp := domain.SyncOp{
		OpID:       "cred-op-1",
		HLC:        remoteHLC,
		HostID:     "host-b",
		EntityType: "setting",
		EntityKey:  "app_settings",
		Field:      "credentials",
		OpKind:     "set",
		ValueJSON:  credPayload,
	}

	// 1. Single-op apply while syncCredentials is OFF must skip AND must NOT poison sync_field_clocks.
	applied, err := st.ApplyRemoteSyncOp(ctx, credOp)
	if err != nil {
		t.Fatalf("ApplyRemoteSyncOp gated credentials: %v", err)
	}
	if applied {
		t.Fatalf("expected credentials op skipped when syncCredentials=false")
	}
	var clockHLC string
	err = st.db.QueryRowContext(ctx, `SELECT hlc FROM sync_field_clocks WHERE entity_type = 'setting' AND entity_key = 'app_settings' AND field = 'credentials'`).Scan(&clockHLC)
	if err != sql.ErrNoRows {
		t.Fatalf("expected NO sync_field_clocks row for skipped credentials op, got hlc=%q err=%v", clockHLC, err)
	}

	// 2. Batch apply while syncCredentials is OFF also skips without poisoning clock.
	nBatch, err := st.ApplyRemoteSyncOpsBatch(ctx, []domain.SyncOp{credOp})
	if err != nil || nBatch != 0 {
		t.Fatalf("expected batch gated credentials skipped (0, nil), got (%d, %v)", nBatch, err)
	}
	err = st.db.QueryRowContext(ctx, `SELECT hlc FROM sync_field_clocks WHERE entity_type = 'setting' AND entity_key = 'app_settings' AND field = 'credentials'`).Scan(&clockHLC)
	if err != sql.ErrNoRows {
		t.Fatalf("expected NO sync_field_clocks row after batch skip, got hlc=%q err=%v", clockHLC, err)
	}

	// 3. Now user opts IN -> replaying the EXACT SAME op with the EXACT SAME HLC must succeed!
	st.SetSyncCredentialsEnabled(true)
	applied, err = st.ApplyRemoteSyncOp(ctx, credOp)
	if err != nil || !applied {
		t.Fatalf("expected credentials op applied after opt-in with same HLC, got applied=%v err=%v", applied, err)
	}
	cfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if cfg.YunxiaoToken != "yx-secret-token-123" || cfg.DidaToken != "dida-secret-token-456" {
		t.Fatalf("expected synced credentials applied, got yx=%q dida=%q", cfg.YunxiaoToken, cfg.DidaToken)
	}

	// 4. EmitCredentialsSyncOp explicitly emits a credentials SyncOp for current AppSettings.
	if err := st.EmitCredentialsSyncOp(ctx); err != nil {
		t.Fatalf("EmitCredentialsSyncOp: %v", err)
	}
	pending, err := st.ListPendingSyncOps(ctx, 20)
	if err != nil {
		t.Fatalf("ListPendingSyncOps: %v", err)
	}
	foundCredOp := false
	for _, op := range pending {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" && op.Field == "credentials" {
			var bundle syncedCredentialsBundle
			if err := json.Unmarshal([]byte(op.ValueJSON), &bundle); err != nil {
				t.Fatalf("unmarshal credentials op: %v", err)
			}
			if bundle.YunxiaoToken != "yx-secret-token-123" || bundle.DidaToken != "dida-secret-token-456" {
				t.Fatalf("unexpected credentials op payload: %+v", bundle)
			}
			foundCredOp = true
		}
	}
	if !foundCredOp {
		t.Fatalf("expected pending credentials SyncOp from EmitCredentialsSyncOp, got %+v", pending)
	}
}

func TestExportBaselineOpsZeroNPlusOneAndBlobColumn(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(tmpDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Verify idx_sync_ops_prune exists and task_attachments.blob_sha256 exists.
	var pruneIdx string
	if err := st.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_sync_ops_prune'`).Scan(&pruneIdx); err != nil || pruneIdx != "idx_sync_ops_prune" {
		t.Fatalf("expected idx_sync_ops_prune to exist, got %q err=%v", pruneIdx, err)
	}
	if !st.hasColumn(ctx, "task_attachments", "blob_sha256") {
		t.Fatalf("expected task_attachments.blob_sha256 column to exist")
	}

	// Verify ListReferencedBlobHashes reads blob_sha256 from SQLite without reading disk files.
	now := time.Now().UTC()
	parent := domain.Task{
		ID: "parent-1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "REQ-100",
		Title: "Parent Task", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	}
	child := domain.Task{
		ID: "child-1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "REQ-101",
		Title: "Child Task", Status: domain.StatusInbox, ParentBatchID: "parent-1", DependsOnTaskID: "parent-1",
		CreatedAt: now, UpdatedAt: now,
	}
	parent.Subtasks = []domain.BatchSubtask{{TaskID: "child-1", Title: "Sub 1"}}
	parent.SplitChildren = []domain.SplitChildRecord{{LocalTaskID: "child-1", Title: "Split 1"}}
	_ = st.SaveTask(ctx, parent)
	_ = st.SaveTask(ctx, child)
	_ = st.RecordWritebackSuccess(ctx, "wb-key-1", "child-1", domain.SourceYunxiao, "REQ-101", "done")
	_ = st.SaveAutomation(ctx, domain.AutomationRule{ID: "auto-1", Name: "Rule", Enabled: true, CreatedAt: now, UpdatedAt: now})
	_ = st.SaveAutomationRun(ctx, domain.AutomationRun{ID: "ar-1", AutomationID: "auto-1", TaskID: "child-1", Status: "done", StartedAt: now})

	attFile := filepath.Join(tmpDir, "ephemeral.bin")
	attData := []byte("persisted hash without disk scan")
	if err := os.WriteFile(attFile, attData, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	wantAttSum := sha256.Sum256(attData)
	wantAttHash := hex.EncodeToString(wantAttSum[:])
	if err := st.SaveAttachment(ctx, domain.Attachment{
		ID: "att-persisted", TaskID: "parent-1", Name: "ephemeral.bin", StoredPath: attFile, SizeBytes: int64(len(attData)), CreatedAt: now,
	}); err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	// Remove file from disk before calling ListReferencedBlobHashes to prove zero disk I/O is required!
	_ = os.Remove(attFile)
	refs, err := st.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes: %v", err)
	}
	if !refs[wantAttHash] {
		t.Fatalf("expected persisted blob_sha256 %s even after disk file removal, got %+v", wantAttHash, refs)
	}

	// Verify ExportBaselineOps resolves all cross-entity foreign keys to syncKeys via in-memory map on s.rdb().
	ops, err := st.ExportBaselineOps(ctx, "host-export", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	wantParentSK := "yunxiao:org1:REQ-100"
	wantChildSK := "yunxiao:org1:REQ-101"
	var sawParentRef, sawDepRef, sawSubtaskRef, sawSplitRef, sawWBRef, sawAutoRunRef bool
	for _, op := range ops {
		switch {
		case op.EntityType == "task" && op.EntityKey == wantChildSK && op.Field == "parent_batch_id":
			if strings.Contains(op.ValueJSON, wantParentSK) {
				sawParentRef = true
			}
		case op.EntityType == "task" && op.EntityKey == wantChildSK && op.Field == "depends_on_task_id":
			if strings.Contains(op.ValueJSON, wantParentSK) {
				sawDepRef = true
			}
		case op.EntityType == "task" && op.EntityKey == wantParentSK && op.Field == "subtasks":
			if strings.Contains(op.ValueJSON, wantChildSK) {
				sawSubtaskRef = true
			}
		case op.EntityType == "task" && op.EntityKey == wantParentSK && op.Field == "split_children":
			if strings.Contains(op.ValueJSON, wantChildSK) {
				sawSplitRef = true
			}
		case op.EntityType == "writeback" && op.EntityKey == "wb-key-1":
			if strings.Contains(op.ValueJSON, wantChildSK) {
				sawWBRef = true
			}
		case op.EntityType == "automation" && op.Field == "run:ar-1":
			if strings.Contains(op.ValueJSON, wantChildSK) {
				sawAutoRunRef = true
			}
		}
	}
	if !sawParentRef || !sawDepRef || !sawSubtaskRef || !sawSplitRef || !sawWBRef || !sawAutoRunRef {
		t.Fatalf("expected all cross-entity syncKey translations in ExportBaselineOps: parent=%v dep=%v sub=%v split=%v wb=%v autoRun=%v",
			sawParentRef, sawDepRef, sawSubtaskRef, sawSplitRef, sawWBRef, sawAutoRunRef)
	}
}

func TestUpsertCodeReviewSkipsNoOpSyncOp(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	seq := 0
	st.SetSyncRecorder("host-cr", func() string {
		seq++
		return fmt.Sprintf("0000000000000100-%04d-host-cr", seq)
	})
	item := domain.CodeReviewItem{
		ID:       "cr-1",
		RepoID:   "7669208",
		LocalID:  "305",
		Title:    "feat: sync test",
		Status:   domain.CRStatusQueued,
		RepoPath: `D:\local\path-a`,
	}
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("first UpsertCodeReview: %v", err)
	}
	ops1, err := st.ListPendingSyncOps(ctx, 100)
	if err != nil {
		t.Fatalf("ListPendingSyncOps 1: %v", err)
	}
	if len(ops1) != 1 {
		t.Fatalf("expected 1 op after initial insert, got %d", len(ops1))
	}
	// Repeat upsert with only volatile UpdatedAt / LastSyncedAt / local RepoPath changed -> must NOT emit another sync_op!
	syncedAt1 := time.Now().UTC()
	item.LastSyncedAt = &syncedAt1
	item.UpdatedAt = syncedAt1.Add(time.Minute)
	item.RepoPath = `D:\local\path-b`
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("second UpsertCodeReview: %v", err)
	}
	syncedAt2 := syncedAt1.Add(2 * time.Minute)
	item.LastSyncedAt = &syncedAt2
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("third UpsertCodeReview (LastSyncedAt bump): %v", err)
	}
	ops2, err := st.ListPendingSyncOps(ctx, 100)
	if err != nil {
		t.Fatalf("ListPendingSyncOps 2: %v", err)
	}
	if len(ops2) != 1 {
		t.Fatalf("expected still 1 op after no-op refresh, got %d", len(ops2))
	}
	// Real semantic status change -> MUST emit second sync_op!
	item.Status = domain.CRStatusPassed
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("fourth UpsertCodeReview: %v", err)
	}
	ops3, err := st.ListPendingSyncOps(ctx, 100)
	if err != nil {
		t.Fatalf("ListPendingSyncOps 3: %v", err)
	}
	if len(ops3) != 2 {
		t.Fatalf("expected 2 ops after real status change, got %d", len(ops3))
	}
}

func TestSourceMediaSignedURLRotationSkipsSyncOp(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	seq := 0
	st.SetSyncRecorder("host-media", func() string {
		seq++
		return fmt.Sprintf("0000000000000200-%04d-host-media", seq)
	})
	task := domain.Task{
		ID:         "tsk-media-1",
		Source:     "yunxiao",
		ExternalID: "ext-media-1",
		Title:      "OSS signed media test",
		Status:     domain.StatusInbox,
		SourceMedia: []domain.SourceMedia{
			{
				ID:        "att-1",
				Name:      "spec.md",
				Kind:      "file",
				RemoteURL: "https://aone.oss-cn-hangzhou.aliyuncs.com/org/spec.md?Expires=1700000100&OSSAccessKeyId=LTAI5t&Signature=aaa111",
			},
		},
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("initial SaveTask: %v", err)
	}
	ops1, _ := st.ListPendingSyncOps(ctx, 200)
	countMediaOps := func(ops []domain.SyncOp) int {
		n := 0
		for _, op := range ops {
			if op.Field == "source_media" {
				n++
			}
		}
		return n
	}
	if got := countMediaOps(ops1); got != 1 {
		t.Fatalf("expected 1 initial source_media op, got %d", got)
	}
	// Rotating only OSS Expires/Signature query params must NOT emit a phantom source_media op.
	task.SourceMedia[0].RemoteURL = "https://aone.oss-cn-hangzhou.aliyuncs.com/org/spec.md?Expires=1700000900&OSSAccessKeyId=LTAI5t&Signature=bbb222"
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("second SaveTask: %v", err)
	}
	ops2, _ := st.ListPendingSyncOps(ctx, 200)
	if got := countMediaOps(ops2); got != 1 {
		t.Fatalf("expected still 1 source_media op after OSS signature rotation, got %d", got)
	}
	// Adding a real second attachment MUST emit a new source_media op.
	task.SourceMedia = append(task.SourceMedia, domain.SourceMedia{
		ID:        "att-2",
		Name:      "diagram.png",
		Kind:      "image",
		RemoteURL: "https://aone.oss-cn-hangzhou.aliyuncs.com/org/diagram.png?Expires=1700000900&Signature=ccc333",
	})
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("third SaveTask: %v", err)
	}
	ops3, _ := st.ListPendingSyncOps(ctx, 200)
	if got := countMediaOps(ops3); got != 2 {
		t.Fatalf("expected 2 source_media ops after adding attachment, got %d", got)
	}
}

func TestSharedAppSettingsClearAndRemotePeerFilterOwnership(t *testing.T) {
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer stB.Close()
	ctx := context.Background()
	seqA := 0
	stA.SetSyncRecorder("host-a", func() string {
		seqA++
		return fmt.Sprintf("0000000000000300-%04d-host-a", seqA)
	})
	stB.SetSyncRecorder("host-b", func() string {
		return "0000000000000300-0001-host-b"
	})

	cfgA, _ := stA.LoadSettings(ctx)
	cfgA.YunxiaoStatusScope = "custom"
	cfgA.YunxiaoSelectedStatuses = []string{"待处理", "处理中"}
	if err := stA.SaveSettings(ctx, cfgA); err != nil {
		t.Fatalf("SaveSettings set custom: %v", err)
	}
	ops1, _ := stA.ListPendingSyncOps(ctx, 200)
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, ops1); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch 1: %v", err)
	}
	gotB1, _ := stB.LoadSettings(ctx)
	if gotB1.YunxiaoStatusScope != "custom" || len(gotB1.YunxiaoSelectedStatuses) != 2 {
		t.Fatalf("expected B to receive custom statuses, got scope=%q sel=%v", gotB1.YunxiaoStatusScope, gotB1.YunxiaoSelectedStatuses)
	}
	var uploadedIDs []string
	for _, op := range ops1 {
		uploadedIDs = append(uploadedIDs, op.OpID)
	}
	_ = stA.MarkSyncOpsUploaded(ctx, uploadedIDs)

	// Clearing omitempty slice YunxiaoSelectedStatuses must emit a null clear op and clear B cleanly.
	cfgA.YunxiaoSelectedStatuses = nil
	cfgA.YunxiaoStatusScope = "open"
	if err := stA.SaveSettings(ctx, cfgA); err != nil {
		t.Fatalf("SaveSettings clear custom: %v", err)
	}
	ops2, _ := stA.ListPendingSyncOps(ctx, 200)
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, ops2); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch 2: %v", err)
	}
	gotB2, _ := stB.LoadSettings(ctx)
	if gotB2.YunxiaoStatusScope != "open" || len(gotB2.YunxiaoSelectedStatuses) != 0 {
		t.Fatalf("expected B to clear YunxiaoSelectedStatuses, got scope=%q sel=%v", gotB2.YunxiaoStatusScope, gotB2.YunxiaoSelectedStatuses)
	}

	// Verify IsFieldOwnedByRemotePeer accurately detects remote vs local HLC host ownership.
	remoteOp := domain.SyncOp{
		OpID:       "0000000000000400-0001-host-b_host-b_1",
		HLC:        "0000000000000400-0001-host-b",
		HostID:     "host-b",
		EntityType: "task",
		EntityKey:  "yunxiao:org1:wi1",
		Field:      "lifecycle_bundle",
		OpKind:     "set",
		ValueJSON:  `{"st":"archived"}`,
		CreatedAt:  time.Now().UTC(),
	}
	if _, err := stA.ApplyRemoteSyncOp(ctx, remoteOp); err != nil {
		t.Fatalf("ApplyRemoteSyncOp lifecycle_bundle: %v", err)
	}
	if !stA.IsFieldOwnedByRemotePeer(ctx, "task", "yunxiao:org1:wi1", "lifecycle_bundle") {
		t.Fatalf("expected IsFieldOwnedByRemotePeer=true for host-b op on host-a")
	}
	if stB.IsFieldOwnedByRemotePeer(ctx, "task", "yunxiao:org1:wi1", "lifecycle_bundle") {
		t.Fatalf("expected IsFieldOwnedByRemotePeer=false when no clock exists on B")
	}
}

func TestDeleteDuplicateSharedSyncKeySkipsGlobalTombstone(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	seq := 0
	st.SetSyncRecorder("host-dedup", func() string {
		seq++
		return fmt.Sprintf("0000000000000500-%04d-host-dedup", seq)
	})
	anchor := "dingtalk:cid-abc:msg-xyz"
	winner := domain.Task{
		ID:             "dt_winner",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "dida-winner",
		DingTalkAnchor: anchor,
		Title:          "Canonical DingTalk task",
		Status:         domain.StatusInbox,
	}
	loser := domain.Task{
		ID:             "dt_loser",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "dida-loser",
		DingTalkAnchor: anchor,
		Title:          "Duplicate DingTalk task",
		Status:         domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, winner); err != nil {
		t.Fatalf("SaveTask winner: %v", err)
	}
	if err := st.SaveTask(ctx, loser); err != nil {
		t.Fatalf("SaveTask loser: %v", err)
	}
	opsBefore, _ := st.ListPendingSyncOps(ctx, 200)
	var ids []string
	for _, op := range opsBefore {
		ids = append(ids, op.OpID)
	}
	_ = st.MarkSyncOpsUploaded(ctx, ids)

	// Deleting loser while winner still shares the same DingTalkAnchor must NOT emit a global sync tombstone!
	if _, _, err := st.DeleteTask(ctx, loser.ID, true, nil); err != nil {
		t.Fatalf("DeleteTask loser: %v", err)
	}
	opsAfter, _ := st.ListPendingSyncOps(ctx, 200)
	for _, op := range opsAfter {
		if op.EntityType == "tombstone" {
			t.Fatalf("unexpected global tombstone op emitted while winner still shares DingTalkAnchor: %+v", op)
		}
	}
	if tb, _ := st.IsSyncTombstoned(ctx, "task", ComputeTaskSyncKey(winner)); tb {
		t.Fatalf("winner sync_key must NOT be in sync_tombstones after deleting duplicate loser")
	}
	// RecordLocalExternalDeleteTombstone blocks local re-import of loser ExternalID without emitting sync_tombstones.
	if err := st.RecordLocalExternalDeleteTombstone(ctx, loser.Source, loser.ExternalID); err != nil {
		t.Fatalf("RecordLocalExternalDeleteTombstone: %v", err)
	}
	if del, _ := st.IsExternalTaskDeleted(ctx, loser.Source, loser.ExternalID); !del {
		t.Fatalf("expected loser external_id to be locally tombstoned")
	}
	// Deleting the last remaining row (winner) MUST emit the global tombstone normally.
	if _, _, err := st.DeleteTask(ctx, winner.ID, true, nil); err != nil {
		t.Fatalf("DeleteTask winner: %v", err)
	}
	if tb, _ := st.IsSyncTombstoned(ctx, "task", ComputeTaskSyncKey(winner)); !tb {
		t.Fatalf("expected winner sync_key to be tombstoned once no surviving row shares it")
	}
}
