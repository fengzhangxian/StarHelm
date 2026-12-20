package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"starhelm/internal/domain"
)

func TestTaskBlobFieldsCRDTRoundTripAndLocalPreservation(t *testing.T) {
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

	var hlcCounter int64
	nextHLCA := func() string {
		hlcCounter++
		return fmt.Sprintf("%013d-%04d-hostA", 1700000000000+hlcCounter, 1)
	}
	stA.SetSyncRecorder("hostA", nextHLCA)

	screenSHA := strings.Repeat("a", 64)
	stepsSHA := strings.Repeat("b", 64)
	mediaSHA1 := strings.Repeat("c", 64)
	mediaSHA2 := strings.Repeat("d", 64)

	now := time.Now().UTC()
	taskA := domain.Task{
		ID:               "task-blob-rt-1",
		SyncKey:          "local:blob-rt-1",
		Source:           domain.SourceLocal,
		Title:            "Blob Sync Roundtrip",
		Status:           domain.StatusReview,
		StationID:        domain.StationCodex,
		ScreenBlobSHA256: screenSHA,
		StepsBlobSHA256:  stepsSHA,
		SourceMedia: []domain.SourceMedia{
			{
				ID:         "sm-1",
				RemoteID:   "rem-1",
				Name:       "shot1.png",
				Kind:       "image",
				LocalPath:  `C:\hostA\local\shot1.png`,
				BlobSHA256: mediaSHA1,
			},
			{
				ID:         "sm-2",
				RemoteID:   "rem-2",
				Name:       "shot2.png",
				Kind:       "image",
				LocalPath:  `C:\hostA\local\shot2.png`,
				BlobSHA256: mediaSHA2,
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := stA.SaveTask(ctx, taskA); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}

	// Verify ListReferencedBlobHashes on A retains all 4 hashes.
	refsA, err := stA.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes A: %v", err)
	}
	for _, want := range []string{screenSHA, stepsSHA, mediaSHA1, mediaSHA2} {
		if !refsA[want] {
			t.Fatalf("expected ListReferencedBlobHashes A to contain %s", want)
		}
	}

	// Fetch emitted ops from A and verify LocalPath was stripped while BlobSHA256 was preserved.
	ops, err := stA.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps: %v", err)
	}
	var sawScreen, sawSteps, sawMedia bool
	for _, op := range ops {
		switch op.Field {
		case "screen_blob_sha256":
			sawScreen = true
		case "steps_blob_sha256":
			sawSteps = true
		case "source_media":
			sawMedia = true
			if strings.Contains(op.ValueJSON, `C:\hostA\local`) {
				t.Fatalf("source_media op leaked LocalPath: %s", op.ValueJSON)
			}
			if !strings.Contains(op.ValueJSON, mediaSHA1) || !strings.Contains(op.ValueJSON, mediaSHA2) {
				t.Fatalf("source_media op missing BlobSHA256: %s", op.ValueJSON)
			}
		}
	}
	if !sawScreen || !sawSteps || !sawMedia {
		t.Fatalf("missing expected ops: screen=%v steps=%v media=%v", sawScreen, sawSteps, sawMedia)
	}

	// Apply ops to Host B.
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, ops); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch B: %v", err)
	}
	gotIDB, err := stB.ResolveTaskIDBySyncKey(ctx, "local:blob-rt-1")
	if err != nil || gotIDB == "" {
		t.Fatalf("ResolveTaskIDBySyncKey B: %q, %v", gotIDB, err)
	}
	gotB, err := stB.GetTask(ctx, gotIDB)
	if err != nil || gotB == nil {
		t.Fatalf("GetTask B: %v", err)
	}
	if gotB.ScreenBlobSHA256 != screenSHA {
		t.Fatalf("B.ScreenBlobSHA256 = %q, want %q", gotB.ScreenBlobSHA256, screenSHA)
	}
	if gotB.StepsBlobSHA256 != stepsSHA {
		t.Fatalf("B.StepsBlobSHA256 = %q, want %q", gotB.StepsBlobSHA256, stepsSHA)
	}
	if len(gotB.SourceMedia) != 2 || gotB.SourceMedia[0].BlobSHA256 != mediaSHA1 || gotB.SourceMedia[1].BlobSHA256 != mediaSHA2 {
		t.Fatalf("B.SourceMedia mismatch: %+v", gotB.SourceMedia)
	}

	// Seed local cached paths on B, then apply a newer remote source_media op that omits LocalPath
	// and omits BlobSHA256 on item 2 (matched via RemoteID) to verify local preservation.
	_, err = stB.UpdateTaskQuiet(ctx, gotIDB, func(cur *domain.Task) (bool, error) {
		cur.SourceMedia[0].LocalPath = `D:\hostB\cache\shot1.png`
		cur.SourceMedia[1].LocalPath = `D:\hostB\cache\shot2.png`
		return true, nil
	})
	if err != nil {
		t.Fatalf("UpdateTaskQuiet B local paths: %v", err)
	}

	incomingMedia := []domain.SourceMedia{
		{ID: "sm-1", RemoteID: "rem-1", Name: "shot1-renamed.png", Kind: "image", BlobSHA256: mediaSHA1},
		{ID: "sm-2-newid", RemoteID: "rem-2", Name: "shot2-renamed.png", Kind: "image", BlobSHA256: ""}, // remote omitted BlobSHA256, matched by RemoteID
	}
	rawMedia, _ := json.Marshal(incomingMedia)
	newerOp := domain.SyncOp{
		OpID:       "op-media-preserve-1",
		HLC:        fmt.Sprintf("%013d-%04d-hostA", 1700000999000, 1),
		HostID:     "hostA",
		EntityType: "task",
		EntityKey:  "local:blob-rt-1",
		Field:      "source_media",
		OpKind:     "set",
		ValueJSON:  string(rawMedia),
		CreatedAt:  now.Add(time.Minute),
	}
	if _, err := stB.ApplyRemoteSyncOpsBatch(ctx, []domain.SyncOp{newerOp}); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatch newer media: %v", err)
	}
	gotB2, err := stB.GetTask(ctx, gotIDB)
	if err != nil || gotB2 == nil {
		t.Fatalf("GetTask B2: %v", err)
	}
	if gotB2.SourceMedia[0].LocalPath != `D:\hostB\cache\shot1.png` {
		t.Fatalf("expected LocalPath preserved by ID, got %q", gotB2.SourceMedia[0].LocalPath)
	}
	if gotB2.SourceMedia[1].LocalPath != `D:\hostB\cache\shot2.png` {
		t.Fatalf("expected LocalPath preserved by RemoteID, got %q", gotB2.SourceMedia[1].LocalPath)
	}
	if gotB2.SourceMedia[1].BlobSHA256 != mediaSHA2 {
		t.Fatalf("expected local BlobSHA256 preserved when remote omits it, got %q", gotB2.SourceMedia[1].BlobSHA256)
	}
}

func TestExportBaselineOpsStampsOwnerHost(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	cfg := domain.DefaultSettings()
	cfg.Connect = &domain.ConnectConfig{HostName: "PC-B-Workstation"}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	now := time.Now().UTC()
	// 1. Pre-existing review task with screen and empty OwnerHostID -> MUST be stamped.
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-scr", SyncKey: "local:t-scr", Source: domain.SourceLocal,
		Title: "Has Screen", Status: domain.StatusReview, StationID: domain.StationClaude,
		LiveScreen: "terminal output here", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask t-scr: %v", err)
	}
	// 2. Pre-existing done task with SessionID and empty OwnerHostID -> MUST be stamped.
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-sess", SyncKey: "local:t-sess", Source: domain.SourceLocal,
		Title: "Has Session", Status: domain.StatusDone, StationID: domain.StationCodex,
		SessionID: "codex-sess-42", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask t-sess: %v", err)
	}
	// 3. Inbox task -> must NOT be stamped.
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-inbox", SyncKey: "local:t-inbox", Source: domain.SourceLocal,
		Title: "Inbox", Status: domain.StatusInbox, StationID: domain.StationCodex,
		SessionID: "stale-sess", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask t-inbox: %v", err)
	}
	// 4. Task already owned by peer -> must keep peer owner.
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-peer", SyncKey: "local:t-peer", Source: domain.SourceLocal,
		Title: "Owned By Peer", Status: domain.StatusReview, StationID: domain.StationCodex,
		OwnerHostID: "peer-host-9", OwnerHostName: "Peer-9", SessionID: "s9",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask t-peer: %v", err)
	}

	ops, err := st.ExportBaselineOps(ctx, "host-b-id", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	ownerIDByKey := map[string]string{}
	ownerNameByKey := map[string]string{}
	for _, op := range ops {
		if op.EntityType != "task" {
			continue
		}
		if op.Field == "owner_host_id" {
			var v string
			_ = json.Unmarshal([]byte(op.ValueJSON), &v)
			ownerIDByKey[op.EntityKey] = v
		}
		if op.Field == "owner_host_name" {
			var v string
			_ = json.Unmarshal([]byte(op.ValueJSON), &v)
			ownerNameByKey[op.EntityKey] = v
		}
	}
	if ownerIDByKey["local:t-scr"] != "host-b-id" || ownerNameByKey["local:t-scr"] != "PC-B-Workstation" {
		t.Fatalf("expected t-scr stamped with host-b-id/PC-B-Workstation, got %q/%q", ownerIDByKey["local:t-scr"], ownerNameByKey["local:t-scr"])
	}
	if ownerIDByKey["local:t-sess"] != "host-b-id" || ownerNameByKey["local:t-sess"] != "PC-B-Workstation" {
		t.Fatalf("expected t-sess stamped with host-b-id/PC-B-Workstation, got %q/%q", ownerIDByKey["local:t-sess"], ownerNameByKey["local:t-sess"])
	}
	if ownerIDByKey["local:t-inbox"] != "" {
		t.Fatalf("expected inbox task NOT stamped, got %q", ownerIDByKey["local:t-inbox"])
	}
	if ownerIDByKey["local:t-peer"] != "peer-host-9" || ownerNameByKey["local:t-peer"] != "Peer-9" {
		t.Fatalf("expected t-peer owner preserved, got %q/%q", ownerIDByKey["local:t-peer"], ownerNameByKey["local:t-peer"])
	}
}

func TestReplaceTaskStepsFromSync(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	var hlcSeq int64
	st.SetSyncRecorder("host1", func() string {
		hlcSeq++
		return fmt.Sprintf("%013d-%04d-host1", 1700000000000+hlcSeq, 1)
	})

	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t-steps", SyncKey: "local:t-steps", Source: domain.SourceLocal,
		Title: "Sync Steps Task", Status: domain.StatusReview, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	pendingBefore, _ := st.CountPendingSyncOps(ctx)
	mutBefore := st.MutationSeq()

	syncedSteps := []domain.StepEvent{
		{RunID: "r1", Kind: "cmd", Title: "go test ./...", Raw: "PASS"},
		{RunID: "r1", Kind: "summary", Title: "All green", Raw: "done"},
	}
	if err := st.ReplaceTaskStepsFromSync(ctx, "t-steps", syncedSteps); err != nil {
		t.Fatalf("ReplaceTaskStepsFromSync: %v", err)
	}
	if st.MutationSeq() <= mutBefore {
		t.Fatalf("expected MutationSeq to advance after ReplaceTaskStepsFromSync")
	}
	pendingAfter, _ := st.CountPendingSyncOps(ctx)
	if pendingAfter != pendingBefore {
		t.Fatalf("ReplaceTaskStepsFromSync must not emit sync_ops: before=%d after=%d", pendingBefore, pendingAfter)
	}
	got, err := st.ListSteps(ctx, "t-steps", 10)
	if err != nil || len(got) != 2 || got[0].Title != "go test ./..." || got[1].Title != "All green" {
		t.Fatalf("unexpected synced steps: %+v, err=%v", got, err)
	}

	// Second call when local task_steps is already non-empty must be a no-op.
	if err := st.ReplaceTaskStepsFromSync(ctx, "t-steps", []domain.StepEvent{{Title: "should-not-overwrite"}}); err != nil {
		t.Fatalf("second ReplaceTaskStepsFromSync: %v", err)
	}
	got2, _ := st.ListSteps(ctx, "t-steps", 10)
	if len(got2) != 2 {
		t.Fatalf("expected existing local steps preserved, got %d", len(got2))
	}
}

func TestSearchTaskLogsFTS5AndCascadeSafety(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	// Create a noisy task with 40 matching steps plus 8 quiet tasks with 1 matching step each.
	save := func(id, title string) {
		t.Helper()
		if err := st.SaveTask(ctx, domain.Task{
			ID: id, SyncKey: "local:" + id, Source: domain.SourceLocal,
			Title: title, Status: domain.StatusReview, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask %s: %v", id, err)
		}
	}

	save("t-noisy", "Noisy Task")
	for i := 0; i < 40; i++ {
		if _, err := st.AppendStep(ctx, domain.StepEvent{
			TaskID: "t-noisy", RunID: "r1", Kind: "log",
			Title: fmt.Sprintf("step %d", i),
			Raw:   fmt.Sprintf("数据库连接池超时 retry=%d error \"timeout\"", i),
		}); err != nil {
			t.Fatalf("AppendStep noisy: %v", err)
		}
	}
	for i := 1; i <= 8; i++ {
		tid := fmt.Sprintf("t-quiet-%d", i)
		save(tid, "Quiet Task")
		if _, err := st.AppendStep(ctx, domain.StepEvent{
			TaskID: tid, RunID: "r1", Kind: "log",
			Title: "db check",
			Raw:   fmt.Sprintf("服务启动遇到数据库连接池超时 worker=%d", i),
		}); err != nil {
			t.Fatalf("AppendStep quiet: %v", err)
		}
	}

	// Screen with long CJK text (>1200 bytes) to verify rune-safe truncation and screen FTS5.
	save("t-screen", "Screen Task")
	longCJK := strings.Repeat("排查内存泄漏详情日志", 200) + "UNIQUE_SCREEN_TOKEN_XYZ"
	if err := st.SaveTaskScreen(ctx, "t-screen", longCJK); err != nil {
		t.Fatalf("SaveTaskScreen: %v", err)
	}

	// Short 2-rune term task (LIKE fallback).
	save("t-short", "Short Term Task")
	if _, err := st.AppendStep(ctx, domain.StepEvent{
		TaskID: "t-short", RunID: "r1", Kind: "log",
		Title: "告警通知", Raw: "节点报错需要重启",
	}); err != nil {
		t.Fatalf("AppendStep short: %v", err)
	}

	// 1. CJK substring search with tight limit=20 must NOT be starved by t-noisy (40 hits)!
	hits, err := st.SearchTaskLogs(ctx, "数据库连接", 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs CJK: %v", err)
	}
	if len(hits["t-noisy"]) > 4 {
		t.Fatalf("expected t-noisy capped at <=4 hits, got %d", len(hits["t-noisy"]))
	}
	if len(hits) < 5 {
		t.Fatalf("LIMIT starvation! expected >=5 tasks matched (noisy + quiet tasks), got %d tasks: %v", len(hits), hits)
	}

	// 2. Quoted special-character phrase search.
	qHits, err := st.SearchTaskLogs(ctx, `error "timeout"`, 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs quoted: %v", err)
	}
	if len(qHits["t-noisy"]) == 0 {
		t.Fatalf("expected quoted phrase match on t-noisy")
	}

	// 3. Screen search verifies rune-safe truncation to <=1200 bytes.
	scrHits, err := st.SearchTaskLogs(ctx, "UNIQUE_SCREEN_TOKEN", 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs screen: %v", err)
	}
	if len(scrHits["t-screen"]) != 1 {
		t.Fatalf("expected 1 screen hit for t-screen, got %d", len(scrHits["t-screen"]))
	}
	if len(scrHits["t-screen"][0]) > 1200 || !utf8.ValidString(scrHits["t-screen"][0]) {
		t.Fatalf("expected valid UTF-8 truncated <=1200 bytes, got len=%d valid=%v", len(scrHits["t-screen"][0]), utf8.ValidString(scrHits["t-screen"][0]))
	}

	// 4. 2-rune LIKE fallback ("报错").
	shortHits, err := st.SearchTaskLogs(ctx, "报错", 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs short: %v", err)
	}
	if len(shortHits["t-short"]) == 0 {
		t.Fatalf("expected 2-rune LIKE fallback to match t-short")
	}

	// 5. SearchTaskLogsMulti combining >=3-rune FTS5 terms and <3-rune LIKE term.
	multiHits, err := st.SearchTaskLogsMulti(ctx, []string{"数据库连接", "UNIQUE_SCREEN_TOKEN", "报错", "数据库连接"}, 40)
	if err != nil {
		t.Fatalf("SearchTaskLogsMulti: %v", err)
	}
	if len(multiHits["t-noisy"]) == 0 || len(multiHits["t-screen"]) == 0 || len(multiHits["t-short"]) == 0 {
		t.Fatalf("SearchTaskLogsMulti missing expected tasks: noisy=%d screen=%d short=%d",
			len(multiHits["t-noisy"]), len(multiHits["t-screen"]), len(multiHits["t-short"]))
	}

	// 6. DeleteTask cascade MUST fire BEFORE DELETE trigger and leave FTS5 100% consistent!
	if _, _, err := st.DeleteTask(ctx, "t-noisy", false, nil); err != nil {
		t.Fatalf("DeleteTask t-noisy: %v", err)
	}
	if _, _, err := st.DeleteTask(ctx, "t-screen", false, nil); err != nil {
		t.Fatalf("DeleteTask t-screen: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO task_steps_fts(task_steps_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("task_steps_fts integrity-check failed after DeleteTask: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO task_screens_fts(task_screens_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("task_screens_fts integrity-check failed after DeleteTask: %v", err)
	}
	afterDelHits, err := st.SearchTaskLogs(ctx, "数据库连接", 20)
	if err != nil {
		t.Fatalf("SearchTaskLogs after delete: %v", err)
	}
	if len(afterDelHits["t-noisy"]) != 0 {
		t.Fatalf("deleted task still appeared in FTS5 search results")
	}
	if len(afterDelHits) != 8 {
		t.Fatalf("expected 8 remaining quiet tasks, got %d", len(afterDelHits))
	}
}

func BenchmarkSearchTaskLogs(b *testing.B) {
	ctx := context.Background()
	st, err := Open(b.TempDir())
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		b.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	const numTasks = 200
	const stepsPerTask = 25 // 5,000 steps + 200 screens
	for ti := 0; ti < numTasks; ti++ {
		tid := fmt.Sprintf("bench-task-%03d", ti)
		tObj := domain.Task{
			ID: tid, SyncKey: "local:" + tid, Source: domain.SourceLocal, ExternalID: tid,
			Title: "Bench Task", Status: domain.StatusDone, CreatedAt: now, UpdatedAt: now,
		}
		raw, _ := json.Marshal(tObj)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO tasks(id, source, external_id, sync_key, payload_json, status, queue_order, writeback_status, created_at, updated_at)
VALUES(?, 'local', ?, ?, ?, 'done', 0, 'none', ?, ?)
`, tid, tid, tObj.SyncKey, string(raw), now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
			b.Fatalf("insert task: %v", err)
		}
		scr := fmt.Sprintf("terminal output buffer for task %d normal execution log lines...", ti)
		if ti == 42 || ti == 137 {
			scr += " CRITICAL_NEEDLE_DEADLOCK_DETECTED in payment worker"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_screens(task_id, screen, updated_at) VALUES(?, ?, ?)`, tid, scr, now.Format(time.RFC3339Nano)); err != nil {
			b.Fatalf("insert screen: %v", err)
		}
		for si := 0; si < stepsPerTask; si++ {
			body := fmt.Sprintf("executing routine compilation step %d for module alpha beta gamma", si)
			if ti%40 == 0 && si == 10 {
				body += " CRITICAL_NEEDLE_DEADLOCK_DETECTED 事务锁超时"
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO task_steps(task_id, run_id, ts, kind, title, diff, raw, created_at)
VALUES(?, 'r1', '12:00:00', 'cmd', ?, '', ?, ?)
`, tid, fmt.Sprintf("step-%d", si), body, now.Format(time.RFC3339Nano)); err != nil {
				b.Fatalf("insert step: %v", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("Commit: %v", err)
	}

	b.ResetTimer()
	b.Run("FTS5_SingleTerm", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			res, err := st.SearchTaskLogs(ctx, "CRITICAL_NEEDLE_DEADLOCK", 100)
			if err != nil || len(res) == 0 {
				b.Fatalf("SearchTaskLogs failed: len=%d err=%v", len(res), err)
			}
		}
	})
	b.Run("FTS5_MultiTerm", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			res, err := st.SearchTaskLogsMulti(ctx, []string{"CRITICAL_NEEDLE_DEADLOCK", "事务锁超时"}, 100)
			if err != nil || len(res) == 0 {
				b.Fatalf("SearchTaskLogsMulti failed: len=%d err=%v", len(res), err)
			}
		}
	})
}
