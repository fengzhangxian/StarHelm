package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestExportBaselineOpsPreservesPerFieldClocks(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open stA: %v", err)
	}
	defer stA.Close()

	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open stB: %v", err)
	}
	defer stB.Close()

	t1 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)

	var clockA time.Time
	var counterA uint16
	stA.SetSyncRecorder("host-a", func() string {
		counterA++
		return FormatHistoricalHLC(clockA, counterA, "host-a")
	})

	var clockB time.Time
	var counterB uint16
	stB.SetSyncRecorder("host-b", func() string {
		counterB++
		return FormatHistoricalHLC(clockB, counterB, "host-b")
	})

	// Step 1 (T1): PC A creates the task with inbox + old due_at + initial description.
	clockA = t1
	taskA := domain.Task{
		ID:          "tsk_a1",
		Source:      domain.SourceDida,
		ExternalID:  "ext-baseline-1",
		Title:       "Sync baseline per-field test",
		Description: "initial desc",
		Status:      domain.StatusInbox,
		DueAt:       "12-18 23:59",
		CreatedAt:   t1,
		UpdatedAt:   t1,
	}
	if err := stA.SaveTask(ctx, taskA); err != nil {
		t.Fatalf("stA.SaveTask T1: %v", err)
	}

	// Step 2 (T1 -> T2): PC B receives initial baseline at T1, then marks done + updates due_at at T2.
	opsA1, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps A1: %v", err)
	}
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, opsA1); err != nil {
		t.Fatalf("stB apply A1: %v", err)
	}

	bTasks, err := stB.ListTasksLight(ctx)
	if err != nil || len(bTasks) != 1 {
		t.Fatalf("expected 1 task on PC B, got %d err=%v", len(bTasks), err)
	}
	bTaskID := bTasks[0].ID

	clockB = t2
	completedAt := t2
	if _, err := stB.UpdateTask(ctx, bTaskID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusDone
		cur.CompletedAt = &completedAt
		cur.DueAt = "2026-12-20 23:59"
		cur.UpdatedAt = t2
		return true, nil
	}); err != nil {
		t.Fatalf("stB.UpdateTask T2: %v", err)
	}

	// Step 3 (T3): PC A (still offline from PC B) edits ONLY description, bumping task.UpdatedAt to T3.
	clockA = t3
	if _, err := stA.UpdateTask(ctx, "tsk_a1", func(cur *domain.Task) (bool, error) {
		cur.Description = "updated desc at T3"
		cur.UpdatedAt = t3
		return true, nil
	}); err != nil {
		t.Fatalf("stA.UpdateTask T3: %v", err)
	}

	// Step 4: PC A compacts/exports a baseline snapshot at T3 and PC B applies it.
	opsA3, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps A3: %v", err)
	}

	// Verify exported HLCs reflect per-field clocks (T1 for untouched lifecycle_bundle/due_at, T3 for description)
	// and all OpIDs are unique.
	seenOpIDs := make(map[string]bool, len(opsA3))
	var lbHLC, dueHLC, descHLC string
	for _, op := range opsA3 {
		if seenOpIDs[op.OpID] {
			t.Fatalf("duplicate OpID in ExportBaselineOps: %s", op.OpID)
		}
		seenOpIDs[op.OpID] = true
		if op.EntityType == "task" && op.EntityKey == "dida365:ext-baseline-1" {
			switch op.Field {
			case "lifecycle_bundle":
				lbHLC = op.HLC
			case "due_at":
				dueHLC = op.HLC
			case "description":
				descHLC = op.HLC
			}
		}
	}
	t2RefHLC := FormatHistoricalHLC(t2, 0, "host-b")
	if lbHLC == "" || lbHLC >= t2RefHLC {
		t.Fatalf("expected exported lifecycle_bundle HLC < T2 (%s), got %q", t2RefHLC, lbHLC)
	}
	if dueHLC == "" || dueHLC >= t2RefHLC {
		t.Fatalf("expected exported due_at HLC < T2 (%s), got %q", t2RefHLC, dueHLC)
	}
	if descHLC == "" || descHLC <= t2RefHLC {
		t.Fatalf("expected exported description HLC > T2 (%s), got %q", t2RefHLC, descHLC)
	}

	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, opsA3); err != nil {
		t.Fatalf("stB apply A3 baseline: %v", err)
	}

	gotB, err := stB.GetTask(ctx, bTaskID)
	if err != nil || gotB == nil {
		t.Fatalf("stB.GetTask: %+v err=%v", gotB, err)
	}
	if gotB.Status != domain.StatusDone {
		t.Fatalf("PC B status was reverted by PC A baseline! want=%s got=%s", domain.StatusDone, gotB.Status)
	}
	if gotB.DueAt != "2026-12-20 23:59" {
		t.Fatalf("PC B due_at was reverted by PC A baseline! want=2026-12-20 23:59 got=%q", gotB.DueAt)
	}
	if gotB.Description != "updated desc at T3" {
		t.Fatalf("PC B description was not updated from PC A T3 edit! got=%q", gotB.Description)
	}
}

func TestExternalIDCollisionPreservesNewerLifecycleAndDueAt(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	t1 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	t15 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	var localClock time.Time
	var localSeq uint16
	st.SetSyncRecorder("host-a", func() string {
		localSeq++
		return FormatHistoricalHLC(localClock, localSeq, "host-a")
	})

	// PC A has dida365:ext1 at T1 with inbox + old due_at + original title.
	localClock = t1
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "tsk_dida_ext1",
		Source:     domain.SourceDida,
		ExternalID: "ext1",
		SyncKey:    "dida365:ext1",
		Title:      "Original Dida Title",
		Status:     domain.StatusInbox,
		DueAt:      "12-18 23:59",
		CreatedAt:  t1,
		UpdatedAt:  t1,
	}); err != nil {
		t.Fatalf("SaveTask dida365:ext1: %v", err)
	}

	// PC A updates ONLY title at T3 (newer than remote T2) to verify HLC merge keeps newer canonical fields too.
	localClock = t3
	if _, err := st.UpdateTask(ctx, "tsk_dida_ext1", func(cur *domain.Task) (bool, error) {
		cur.Title = "Newer Canonical Title T3"
		cur.UpdatedAt = t3
		return true, nil
	}); err != nil {
		t.Fatalf("UpdateTask title T3: %v", err)
	}

	// Remote ops arrive for dingtalk:cid:msg at T2:
	// 1) lifecycle_bundle = done (with CompletedAt)
	// 2) due_at = 2026-12-20 23:59
	// 3) title = Older Remote Title T2 (must NOT overwrite canonical T3 title)
	// 4) external_id = ext1 -> triggers second collision guard against dida365:ext1
	completedAt := t2
	lbJSON := marshalJSONString(domain.LifecycleBundle{
		Status:      domain.StatusDone,
		CompletedAt: &completedAt,
	})
	remoteOps := []domain.SyncOp{
		{
			OpID:       "op-dt-lb",
			HLC:        FormatHistoricalHLC(t2, 1, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:msg",
			Field:      "lifecycle_bundle",
			OpKind:     "set",
			ValueJSON:  lbJSON,
			CreatedAt:  t2,
		},
		{
			OpID:       "op-dt-due",
			HLC:        FormatHistoricalHLC(t2, 2, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:msg",
			Field:      "due_at",
			OpKind:     "set",
			ValueJSON:  `"2026-12-20 23:59"`,
			CreatedAt:  t2,
		},
		{
			OpID:       "op-dt-title",
			HLC:        FormatHistoricalHLC(t2, 3, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:msg",
			Field:      "title",
			OpKind:     "set",
			ValueJSON:  `"Older Remote Title T2"`,
			CreatedAt:  t2,
		},
		{
			OpID:       "op-dt-ext",
			HLC:        FormatHistoricalHLC(t2, 4, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:msg",
			Field:      "external_id",
			OpKind:     "set",
			ValueJSON:  `"ext1"`,
			CreatedAt:  t2,
		},
	}

	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, remoteOps); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}

	tasks, err := st.ListTasksLight(ctx)
	if err != nil {
		t.Fatalf("ListTasksLight: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected 1 canonical merged task row, got %d: %+v", len(tasks), tasks)
	}

	got, err := st.GetTask(ctx, "tsk_dida_ext1")
	if err != nil || got == nil {
		t.Fatalf("GetTask canonical: %+v err=%v", got, err)
	}
	if got.Status != domain.StatusDone {
		t.Fatalf("merged canonical task lost newer status! want=%s got=%s", domain.StatusDone, got.Status)
	}
	if got.CompletedAt == nil || !got.CompletedAt.Equal(t2) {
		t.Fatalf("merged canonical task lost CompletedAt! want=%v got=%v", t2, got.CompletedAt)
	}
	if got.DueAt != "2026-12-20 23:59" {
		t.Fatalf("merged canonical task lost newer due_at! want=2026-12-20 23:59 got=%q", got.DueAt)
	}
	if got.Title != "Newer Canonical Title T3" {
		t.Fatalf("merged canonical task overwrote newer T3 title with T2 title! got=%q", got.Title)
	}
	if got.DingTalkAnchor != "dingtalk:cid:msg" {
		t.Fatalf("merged canonical task lost DingTalkAnchor! got=%q", got.DingTalkAnchor)
	}

	canon, err := st.ResolveCanonicalSyncKey(ctx, "dingtalk:cid:msg")
	if err != nil || canon != "dida365:ext1" {
		t.Fatalf("expected alias dingtalk:cid:msg -> dida365:ext1, got %q err=%v", canon, err)
	}

	// Verify migrated clocks protect canonical row from a stale T1.5 op arriving later.
	staleApplied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID:       "op-stale-lb",
		HLC:        FormatHistoricalHLC(t15, 1, "host-c"),
		HostID:     "host-c",
		EntityType: "task",
		EntityKey:  "dida365:ext1",
		Field:      "lifecycle_bundle",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(domain.LifecycleBundle{Status: domain.StatusInbox}),
		CreatedAt:  t15,
	})
	if err != nil {
		t.Fatalf("ApplyRemoteSyncOp stale: %v", err)
	}
	if staleApplied {
		t.Fatalf("stale T1.5 lifecycle_bundle op should NOT have been applied after T2 clock migration")
	}
	gotAfterStale, err := st.GetTask(ctx, "tsk_dida_ext1")
	if err != nil || gotAfterStale == nil || gotAfterStale.Status != domain.StatusDone {
		t.Fatalf("canonical task status regressed after stale op: %+v err=%v", gotAfterStale, err)
	}
}

func TestRemoteTaskInsertPopulatesTaskLocalRuntime(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{
		{
			OpID:       "op-rt-title",
			HLC:        FormatHistoricalHLC(t1, 1, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dida365:remote-rt-1",
			Field:      "title",
			OpKind:     "set",
			ValueJSON:  `"Remote Task Runtime Test"`,
			CreatedAt:  t1,
		},
	}); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}

	var missingRuntime int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks t LEFT JOIN task_local_runtime r ON r.task_id = t.id WHERE r.task_id IS NULL`).Scan(&missingRuntime); err != nil {
		t.Fatalf("query missing task_local_runtime: %v", err)
	}
	if missingRuntime != 0 {
		t.Fatalf("expected 0 tasks missing task_local_runtime after remote insert, got %d", missingRuntime)
	}
	if err := st.backfillTasksSyncKeyAndRuntime(ctx); err != nil {
		t.Fatalf("backfillTasksSyncKeyAndRuntime: %v", err)
	}
}

func TestExternalIDCollisionPreservesTagsCommentsSubtasksAndOwnerHost(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	t1 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	t15 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	var localClock time.Time
	var localSeq uint16
	st.SetSyncRecorder("host-a", func() string {
		localSeq++
		return FormatHistoricalHLC(localClock, localSeq, "host-a")
	})

	localClock = t1
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "tsk_canon_p11",
		Source:      domain.SourceDida,
		ExternalID:  "ext-p11",
		SyncKey:     "dida365:ext-p11",
		Title:       "Canonical Task P11",
		Status:      domain.StatusInbox,
		OwnerHostID: "host-old",
		StationID:   "station-old",
		Tags:        []string{"canon-tag"},
		Comments: []domain.TaskComment{
			{ID: "c-canon", Author: "alice", Content: "canon comment"},
		},
		SourceEvents: []domain.SourceNoticeEvent{
			{ID: "ev-canon", Kind: "updated", Message: "canon event", CreatedAt: t1},
		},
		Subtasks: []domain.BatchSubtask{
			{TaskID: "sub-old", Title: "old subtask"},
		},
		CreatedAt: t1,
		UpdatedAt: t1,
	}); err != nil {
		t.Fatalf("SaveTask canonical: %v", err)
	}

	remoteComment := domain.TaskComment{ID: "c-remote", Author: "bob", Content: "remote comment"}
	remoteEvent := domain.SourceNoticeEvent{ID: "ev-remote", Kind: "progress", Message: "remote event", CreatedAt: t2}
	remoteSubtasks := []domain.BatchSubtask{
		{TaskID: "sub-new", Title: "new subtask", Done: true},
	}

	remoteOps := []domain.SyncOp{
		{
			OpID:       "op-p11-tag",
			HLC:        FormatHistoricalHLC(t2, 1, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:p11",
			Field:      "tags:item:remote-tag",
			OpKind:     "add",
			ValueJSON:  `"remote-tag"`,
			CreatedAt:  t2,
		},
		{
			OpID:       "op-p11-comment",
			HLC:        FormatHistoricalHLC(t2, 2, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:p11",
			Field:      "comments:item:c-remote",
			OpKind:     "add",
			ValueJSON:  marshalJSONString(remoteComment),
			CreatedAt:  t2,
		},
		{
			OpID:       "op-p11-event",
			HLC:        FormatHistoricalHLC(t2, 3, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:p11",
			Field:      "source_events:item:ev-remote",
			OpKind:     "add",
			ValueJSON:  marshalJSONString(remoteEvent),
			CreatedAt:  t2,
		},
		{
			OpID:       "op-p11-owner",
			HLC:        FormatHistoricalHLC(t2, 4, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:p11",
			Field:      "owner_host_id",
			OpKind:     "set",
			ValueJSON:  `"host-new"`,
			CreatedAt:  t2,
		},
		{
			OpID:       "op-p11-station",
			HLC:        FormatHistoricalHLC(t2, 5, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:p11",
			Field:      "station_id",
			OpKind:     "set",
			ValueJSON:  `"station-new"`,
			CreatedAt:  t2,
		},
		{
			OpID:       "op-p11-subtasks",
			HLC:        FormatHistoricalHLC(t2, 6, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:p11",
			Field:      "subtasks",
			OpKind:     "set",
			ValueJSON:  marshalJSONString(remoteSubtasks),
			CreatedAt:  t2,
		},
		{
			OpID:       "op-p11-rework",
			HLC:        FormatHistoricalHLC(t2, 7, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:p11",
			Field:      "rework_count",
			OpKind:     "set",
			ValueJSON:  `2`,
			CreatedAt:  t2,
		},
		{
			OpID:       "op-p11-ext",
			HLC:        FormatHistoricalHLC(t2, 8, "host-b"),
			HostID:     "host-b",
			EntityType: "task",
			EntityKey:  "dingtalk:cid:p11",
			Field:      "external_id",
			OpKind:     "set",
			ValueJSON:  `"ext-p11"`,
			CreatedAt:  t2,
		},
	}

	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, remoteOps); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}

	got, err := st.GetTask(ctx, "tsk_canon_p11")
	if err != nil || got == nil {
		t.Fatalf("GetTask canonical: %+v err=%v", got, err)
	}

	hasTag := func(want string) bool {
		for _, tg := range got.Tags {
			if tg == want {
				return true
			}
		}
		return false
	}
	if !hasTag("canon-tag") || !hasTag("remote-tag") {
		t.Fatalf("expected merged Tags to contain both canon-tag and remote-tag, got %v", got.Tags)
	}

	hasComment := func(id string) bool {
		for _, c := range got.Comments {
			if c.ID == id {
				return true
			}
		}
		return false
	}
	if !hasComment("c-canon") || !hasComment("c-remote") {
		t.Fatalf("expected merged Comments to contain both c-canon and c-remote, got %+v", got.Comments)
	}

	hasEvent := func(id string) bool {
		for _, ev := range got.SourceEvents {
			if ev.ID == id {
				return true
			}
		}
		return false
	}
	if !hasEvent("ev-canon") || !hasEvent("ev-remote") {
		t.Fatalf("expected merged SourceEvents to contain both ev-canon and ev-remote, got %+v", got.SourceEvents)
	}

	if got.OwnerHostID != "host-new" || got.StationID != "station-new" || got.ReworkCount != 2 {
		t.Fatalf("expected newer owner/station/rework_count to merge, got owner=%q station=%q rework=%d",
			got.OwnerHostID, got.StationID, got.ReworkCount)
	}
	if len(got.Subtasks) != 1 || got.Subtasks[0].Title != "new subtask" || !got.Subtasks[0].Done {
		t.Fatalf("expected newer Subtasks to merge, got %+v", got.Subtasks)
	}

	// Verify migrated item clocks protect merged tag/comment against stale T1.5 removals.
	staleTagApplied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID:       "op-p11-stale-tag-rm",
		HLC:        FormatHistoricalHLC(t15, 1, "host-c"),
		HostID:     "host-c",
		EntityType: "task",
		EntityKey:  "dida365:ext-p11",
		Field:      "tags:item:remote-tag",
		OpKind:     "remove",
		ValueJSON:  `"remote-tag"`,
		CreatedAt:  t15,
	})
	if err != nil || staleTagApplied {
		t.Fatalf("expected stale tag removal to be rejected after clock migration, applied=%v err=%v", staleTagApplied, err)
	}
	staleCommentApplied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
		OpID:       "op-p11-stale-comment-rm",
		HLC:        FormatHistoricalHLC(t15, 2, "host-c"),
		HostID:     "host-c",
		EntityType: "task",
		EntityKey:  "dida365:ext-p11",
		Field:      "comments:item:c-remote",
		OpKind:     "remove",
		ValueJSON:  `"c-remote"`,
		CreatedAt:  t15,
	})
	if err != nil || staleCommentApplied {
		t.Fatalf("expected stale comment removal to be rejected after clock migration, applied=%v err=%v", staleCommentApplied, err)
	}
}

func TestDefaultMigrationsPreserveAppSettingsUpdatedAt(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	const origUpdatedAt = "2026-01-01T00:00:00Z"
	oldSettings := map[string]any{
		"dingTalkAtMeDebounceSec": 10,
		"dingTalkMsgDebounceSec":  30,
		"dingTalkFallbackMin":     15,
		"connect": map[string]any{
			"privacyPushMode": true,
		},
	}
	raw, _ := json.Marshal(oldSettings)
	_, err = st.db.ExecContext(ctx, `DELETE FROM kv_settings WHERE key IN ('push_rich_content_v1', 'dingtalk_fast_defaults_v1', 'app_settings')`)
	if err != nil {
		t.Fatalf("clear kv_settings: %v", err)
	}
	_, err = st.db.ExecContext(ctx, `INSERT INTO kv_settings(key, value_json, updated_at) VALUES('app_settings', ?, ?)`, string(raw), origUpdatedAt)
	if err != nil {
		t.Fatalf("seed app_settings: %v", err)
	}

	st.migrateDingTalkFastDefaults(ctx)
	st.migrateRichPushDefault(ctx)

	var gotRaw, gotUpdatedAt string
	if err := st.db.QueryRowContext(ctx, `SELECT value_json, updated_at FROM kv_settings WHERE key = 'app_settings'`).Scan(&gotRaw, &gotUpdatedAt); err != nil {
		t.Fatalf("query app_settings: %v", err)
	}
	if gotUpdatedAt != origUpdatedAt {
		t.Fatalf("expected app_settings.updated_at to remain %q, got %q", origUpdatedAt, gotUpdatedAt)
	}
	var gotMap map[string]any
	if err := json.Unmarshal([]byte(gotRaw), &gotMap); err != nil {
		t.Fatalf("unmarshal app_settings: %v", err)
	}
	if gotMap["dingTalkAtMeDebounceSec"] != float64(3) {
		t.Fatalf("expected dingTalkAtMeDebounceSec migrated to 3, got %v", gotMap["dingTalkAtMeDebounceSec"])
	}
	conn, _ := gotMap["connect"].(map[string]any)
	if conn["privacyPushMode"] != false {
		t.Fatalf("expected connect.privacyPushMode migrated to false, got %v", conn["privacyPushMode"])
	}
}

func TestExportBaselineOpsPreservesBlobRefAndWritebackClocks(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	t1 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)

	var clock time.Time
	var seq uint16
	st.SetSyncRecorder("host-a", func() string {
		seq++
		return FormatHistoricalHLC(clock, seq, "host-a")
	})

	clock = t1
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "tsk_p215",
		Source:     domain.SourceDida,
		ExternalID: "ext-p215",
		Title:      "Baseline Clock Task",
		Status:     domain.StatusInbox,
		CreatedAt:  t1,
		UpdatedAt:  t1,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	clock = t2
	if err := st.SaveAttachment(ctx, domain.Attachment{
		ID:         "att-p215",
		TaskID:     "tsk_p215",
		Name:       "spec.txt",
		SizeBytes:  12,
		MimeType:   "text/plain",
		BlobSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		CreatedAt:  t1,
	}); err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	if err := st.RecordWritebackSuccess(ctx, "wb-p215", "tsk_p215", domain.SourceDida, "ext-p215", "done"); err != nil {
		t.Fatalf("RecordWritebackSuccess: %v", err)
	}

	var wantAttHLC, wantWBHLC string
	if err := st.db.QueryRowContext(ctx, `SELECT hlc FROM sync_field_clocks WHERE entity_type='blob_ref' AND entity_key='dida365:ext-p215' AND field='att:att-p215'`).Scan(&wantAttHLC); err != nil {
		t.Fatalf("query blob_ref clock: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT hlc FROM sync_field_clocks WHERE entity_type='writeback' AND entity_key='wb-p215' AND field='entry'`).Scan(&wantWBHLC); err != nil {
		t.Fatalf("query writeback clock: %v", err)
	}

	ops, err := st.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	var gotAttHLC, gotWBHLC string
	for _, op := range ops {
		if op.EntityType == "blob_ref" && op.EntityKey == "dida365:ext-p215" && op.Field == "att:att-p215" {
			gotAttHLC = op.HLC
		}
		if op.EntityType == "writeback" && op.EntityKey == "wb-p215" && op.Field == "entry" {
			gotWBHLC = op.HLC
		}
	}
	if gotAttHLC != wantAttHLC {
		t.Fatalf("expected exported blob_ref HLC=%q, got %q", wantAttHLC, gotAttHLC)
	}
	if gotWBHLC != wantWBHLC {
		t.Fatalf("expected exported writeback HLC=%q, got %q", wantWBHLC, gotWBHLC)
	}
}

func TestClearChatMessagesEmitsSyncDeleteOps(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	var seq uint16
	st.SetSyncRecorder("host-a", func() string {
		seq++
		return FormatHistoricalHLC(t1, seq, "host-a")
	})

	sess := domain.ChatSession{
		ID:        "sess-clear-1",
		Title:     "Clear Sync Test",
		CreatedAt: t1,
		UpdatedAt: t1,
	}
	if err := st.SaveChatSession(ctx, sess); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}
	for _, mid := range []string{"m1", "m2"} {
		if err := st.SaveChatMessage(ctx, domain.ChatMessage{
			ID:        mid,
			SessionID: sess.ID,
			Role:      "user",
			Content:   "hello " + mid,
			CreatedAt: t1,
		}); err != nil {
			t.Fatalf("SaveChatMessage %s: %v", mid, err)
		}
	}

	pendingBefore, err := st.ListPendingSyncOps(ctx, 100)
	if err != nil {
		t.Fatalf("ListPendingSyncOps before: %v", err)
	}
	idsBefore := make([]string, len(pendingBefore))
	for i, op := range pendingBefore {
		idsBefore[i] = op.OpID
	}
	if err := st.MarkSyncOpsUploaded(ctx, idsBefore); err != nil {
		t.Fatalf("MarkSyncOpsUploaded: %v", err)
	}

	if err := st.ClearChatMessages(ctx, sess.ID); err != nil {
		t.Fatalf("ClearChatMessages: %v", err)
	}

	pendingAfter, err := st.ListPendingSyncOps(ctx, 100)
	if err != nil {
		t.Fatalf("ListPendingSyncOps after: %v", err)
	}
	removed := map[string]bool{}
	for _, op := range pendingAfter {
		if op.EntityType == "chat" && op.OpKind == "remove" {
			removed[op.Field] = true
		}
	}
	if !removed["msg:m1"] || !removed["msg:m2"] {
		t.Fatalf("expected ClearChatMessages to emit remove ops for msg:m1 and msg:m2, got %+v", pendingAfter)
	}
}
