package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"starhelm/internal/domain"
)

func enableWave3SyncRecorder(st *Store, hostID string) {
	var seq uint64
	st.SetSyncRecorder(hostID, func() string {
		seq++
		return FormatHistoricalHLC(time.Now().UTC().Add(time.Duration(seq)*time.Millisecond), uint16(seq%65535), hostID)
	})
}

func TestWave3_MutationSeqBumpsOnEveryWrite(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	assertBumped := func(name string, fn func()) {
		t.Helper()
		before := st.MutationSeq()
		fn()
		after := st.MutationSeq()
		if after <= before {
			t.Fatalf("%s did not bump MutationSeq (before=%d after=%d)", name, before, after)
		}
	}

	// Seed a task
	assertBumped("SaveTask", func() {
		if err := st.SaveTask(ctx, domain.Task{
			ID: "t_mut_1", Source: domain.SourceLocal, ExternalID: "t_mut_1", Title: "Mut", Status: domain.StatusRunning,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}
	})

	assertBumped("AppendStep", func() {
		if _, err := st.AppendStep(ctx, domain.StepEvent{TaskID: "t_mut_1", RunID: "r1", Kind: "log", Title: "step1"}); err != nil {
			t.Fatalf("AppendStep: %v", err)
		}
	})

	assertBumped("ClearTaskSteps", func() {
		if err := st.ClearTaskSteps(ctx, "t_mut_1"); err != nil {
			t.Fatalf("ClearTaskSteps: %v", err)
		}
	})

	assertBumped("SaveAttachment", func() {
		if err := st.SaveAttachment(ctx, domain.Attachment{ID: "att_m1", TaskID: "t_mut_1", Name: "a.txt", StoredPath: "/tmp/a.txt", SizeBytes: 5}); err != nil {
			t.Fatalf("SaveAttachment: %v", err)
		}
	})

	assertBumped("UpdateAttachmentStoredPath", func() {
		if err := st.UpdateAttachmentStoredPath(ctx, "att_m1", "/tmp/b.txt"); err != nil {
			t.Fatalf("UpdateAttachmentStoredPath: %v", err)
		}
	})

	assertBumped("SaveCheckpoint", func() {
		if err := st.SaveCheckpoint(ctx, domain.Checkpoint{ID: "cp_m1", TaskID: "t_mut_1", RunID: "r1", Prompt: "ok?"}); err != nil {
			t.Fatalf("SaveCheckpoint: %v", err)
		}
	})

	assertBumped("ResolveAllCheckpoints", func() {
		if err := st.ResolveAllCheckpoints(ctx, "t_mut_1", "approved"); err != nil {
			t.Fatalf("ResolveAllCheckpoints: %v", err)
		}
	})

	assertBumped("SaveConnectHostIdentity", func() {
		if err := st.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{HostID: "h1", PubKeyB64: "pk1", PrivKeyB64: "sk1"}); err != nil {
			t.Fatalf("SaveConnectHostIdentity: %v", err)
		}
	})

	assertBumped("UpsertPairedMobileDevice", func() {
		if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{ID: "dev1", DevicePubKey: "dpk1", Fingerprint: "fp1", Name: "iPhone"}); err != nil {
			t.Fatalf("UpsertPairedMobileDevice: %v", err)
		}
	})

	assertBumped("DeletePairedMobileDevice", func() {
		ok, err := st.DeletePairedMobileDevice(ctx, "dev1")
		if err != nil || !ok {
			t.Fatalf("DeletePairedMobileDevice: ok=%v err=%v", ok, err)
		}
	})

	assertBumped("RecordLocalExternalDeleteTombstone", func() {
		if err := st.RecordLocalExternalDeleteTombstone(ctx, domain.SourceYunxiao, "YX-DEL-1"); err != nil {
			t.Fatalf("RecordLocalExternalDeleteTombstone: %v", err)
		}
	})

	now := time.Now().UTC()
	assertBumped("ApplyRemoteSyncOp", func() {
		applied, err := st.ApplyRemoteSyncOp(ctx, domain.SyncOp{
			OpID: "op_mut_1", HLC: FormatHistoricalHLC(now.Add(1*time.Second), 1, "peerB"),
			HostID: "peerB", EntityType: "task", EntityKey: "local:remote_mut_1",
			Field: "title", OpKind: "set", ValueJSON: `"Remote Title"`, CreatedAt: now,
		})
		if err != nil || !applied {
			t.Fatalf("ApplyRemoteSyncOp: applied=%v err=%v", applied, err)
		}
	})

	assertBumped("ApplyRemoteSyncOpsBatchDetailed", func() {
		summary, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{
			{
				OpID: "op_mut_2", HLC: FormatHistoricalHLC(now.Add(2*time.Second), 2, "peerB"),
				HostID: "peerB", EntityType: "task", EntityKey: "local:remote_mut_2",
				Field: "title", OpKind: "set", ValueJSON: `"Remote Batch Title"`, CreatedAt: now,
			},
		})
		if err != nil || summary.Applied != 1 {
			t.Fatalf("ApplyRemoteSyncOpsBatchDetailed: summary=%+v err=%v", summary, err)
		}
	})

	// Test resolvePendingForwardFKTaskIDs directly bumps MutationSeq
	assertBumped("resolvePendingForwardFKTaskIDs", func() {
		if err := st.SaveTask(ctx, domain.Task{
			ID: "t_fk_child", Source: domain.SourceLocal, ExternalID: "t_fk_child",
			Title: "Child", Status: domain.StatusInbox, DependsOnTaskID: "local:remote_mut_1",
		}); err != nil {
			t.Fatalf("SaveTask fk child: %v", err)
		}
		before := st.MutationSeq()
		if err := st.resolvePendingForwardFKTaskIDs(ctx, []string{"t_fk_child"}); err != nil {
			t.Fatalf("resolvePendingForwardFKTaskIDs: %v", err)
		}
		if st.MutationSeq() <= before {
			t.Fatalf("resolvePendingForwardFKTaskIDs did not bump MutationSeq")
		}
		got, err := st.GetTaskMeta(ctx, "t_fk_child")
		if err != nil || got == nil || strings.Contains(got.DependsOnTaskID, ":") {
			t.Fatalf("expected resolved local task ID in cache after resolvePendingForwardFKTaskIDs, got %+v err=%v", got, err)
		}
	})

	assertBumped("ResetSyncableTablesForSpaceJoin", func() {
		if err := st.ResetSyncableTablesForSpaceJoin(ctx); err != nil {
			t.Fatalf("ResetSyncableTablesForSpaceJoin: %v", err)
		}
	})
}

func TestWave3_AppendAndRemoveSubtasksTxOriginAndRuntime(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)
	enableWave3SyncRecorder(st, "hostA")

	if err := st.SaveTask(ctx, domain.Task{
		ID: "t_parent", Source: domain.SourceLocal, ExternalID: "t_parent",
		Title: "Parent", Status: domain.StatusRunning, WorkspacePath: "/ws/parent",
	}); err != nil {
		t.Fatalf("SaveTask parent: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t_sub1", Source: domain.SourceLocal, ExternalID: "t_sub1",
		Title: "Sub 1", Status: domain.StatusInbox, WorkspacePath: "/ws/sub1",
	}); err != nil {
		t.Fatalf("SaveTask sub1: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t_sub2", Source: domain.SourceLocal, ExternalID: "t_sub2",
		Title: "Sub 2", Status: domain.StatusInbox, WorkspacePath: "/ws/sub2",
	}); err != nil {
		t.Fatalf("SaveTask sub2: %v", err)
	}

	// 1. Under OriginRemoteSync: AppendSubtasksTx should emit ZERO new sync ops and NOT overwrite local runtime!
	opsBefore, _ := st.CountPendingSyncOps(ctx)
	remoteCtx := WithWriteOrigin(ctx, OriginRemoteSync)
	_, _, err := st.AppendSubtasksTx(remoteCtx, "t_parent", []string{"t_sub1"}, func(target *domain.Task, added []domain.Task, _ []domain.Task, _ time.Time) error {
		target.WorkspacePath = "/ws/remote-should-not-overwrite-runtime"
		target.Subtasks = append(target.Subtasks,
			domain.BatchSubtask{TaskID: target.ID, Title: target.Title, IsHost: true},
			domain.BatchSubtask{TaskID: "t_sub1", Title: "Sub 1"},
		)
		return nil
	})
	if err != nil {
		t.Fatalf("AppendSubtasksTx(OriginRemoteSync): %v", err)
	}
	opsAfterRemote, _ := st.CountPendingSyncOps(ctx)
	if opsAfterRemote != opsBefore {
		t.Fatalf("expected OriginRemoteSync AppendSubtasksTx to emit 0 sync ops, got +%d", opsAfterRemote-opsBefore)
	}
	rt, _ := st.GetTaskLocalRuntime(ctx, "t_parent")
	if rt == nil || rt.WorkspacePath != "/ws/parent" {
		t.Fatalf("expected OriginRemoteSync AppendSubtasksTx to preserve task_local_runtime, got %+v", rt)
	}

	// 2. Under OriginLocal: AppendSubtasksTx records local runtime AND emits sync ops!
	_, _, err = st.AppendSubtasksTx(ctx, "t_parent", []string{"t_sub2"}, func(target *domain.Task, added []domain.Task, _ []domain.Task, _ time.Time) error {
		target.WorkspacePath = "/ws/parent-updated"
		target.Subtasks = append(target.Subtasks, domain.BatchSubtask{TaskID: "t_sub2", Title: "Sub 2"})
		return nil
	})
	if err != nil {
		t.Fatalf("AppendSubtasksTx(OriginLocal): %v", err)
	}
	opsAfterLocal, _ := st.CountPendingSyncOps(ctx)
	if opsAfterLocal <= opsAfterRemote {
		t.Fatalf("expected OriginLocal AppendSubtasksTx to emit sync ops, before=%d after=%d", opsAfterRemote, opsAfterLocal)
	}
	rt, _ = st.GetTaskLocalRuntime(ctx, "t_parent")
	if rt == nil || rt.WorkspacePath != "/ws/parent-updated" {
		t.Fatalf("expected OriginLocal AppendSubtasksTx to update task_local_runtime, got %+v", rt)
	}

	// 3. RemoveSubtaskTx under OriginRemoteSync emits ZERO ops
	opsBeforeRem, _ := st.CountPendingSyncOps(ctx)
	if _, _, err := st.RemoveSubtaskTx(remoteCtx, "t_parent", "t_sub1", nil); err != nil {
		t.Fatalf("RemoveSubtaskTx(OriginRemoteSync): %v", err)
	}
	opsAfterRemRemote, _ := st.CountPendingSyncOps(ctx)
	if opsAfterRemRemote != opsBeforeRem {
		t.Fatalf("expected OriginRemoteSync RemoveSubtaskTx to emit 0 sync ops, got +%d", opsAfterRemRemote-opsBeforeRem)
	}

	// 4. RemoveSubtaskTx under OriginLocal emits ops and updates local runtime
	if _, _, err := st.RemoveSubtaskTx(ctx, "t_parent", "t_sub2", func(target *domain.Task, _ domain.BatchSubtask, _ []domain.Task, _ time.Time) error {
		target.WorkspacePath = "/ws/parent-after-remove"
		return nil
	}); err != nil {
		t.Fatalf("RemoveSubtaskTx(OriginLocal): %v", err)
	}
	opsAfterRemLocal, _ := st.CountPendingSyncOps(ctx)
	if opsAfterRemLocal <= opsAfterRemRemote {
		t.Fatalf("expected OriginLocal RemoveSubtaskTx to emit sync ops")
	}
	rt, _ = st.GetTaskLocalRuntime(ctx, "t_parent")
	if rt == nil || rt.WorkspacePath != "/ws/parent-after-remove" {
		t.Fatalf("expected OriginLocal RemoveSubtaskTx to update task_local_runtime, got %+v", rt)
	}
}

func TestWave3_NoSpuriousTombstonesOnMissingAutomationOrChat(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)
	enableWave3SyncRecorder(st, "hostA")

	if _, err := st.DeleteAutomation(ctx, "nonexistent-auto-id"); err != nil {
		t.Fatalf("DeleteAutomation missing: %v", err)
	}
	if err := st.DeleteChatSession(ctx, "nonexistent-chat-id"); err != nil {
		t.Fatalf("DeleteChatSession missing: %v", err)
	}
	tbs, err := st.ListSyncTombstones(ctx)
	if err != nil {
		t.Fatalf("ListSyncTombstones: %v", err)
	}
	if len(tbs) != 0 {
		t.Fatalf("expected 0 tombstones for nonexistent deletes, got %+v", tbs)
	}
	pending, err := st.CountPendingSyncOps(ctx)
	if err != nil {
		t.Fatalf("CountPendingSyncOps: %v", err)
	}
	if pending != 0 {
		t.Fatalf("expected 0 sync ops for nonexistent deletes, got %d", pending)
	}

	// Now create & delete real automation and chat session -> MUST emit tombstones.
	if err := st.SaveAutomation(ctx, domain.AutomationRule{ID: "auto_real", Name: "Real Auto", Enabled: true}); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}
	if err := st.SaveChatSession(ctx, domain.ChatSession{ID: "chat_real", Title: "Real Chat"}); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}
	if _, err := st.DeleteAutomation(ctx, "auto_real"); err != nil {
		t.Fatalf("DeleteAutomation real: %v", err)
	}
	if err := st.DeleteChatSession(ctx, "chat_real"); err != nil {
		t.Fatalf("DeleteChatSession real: %v", err)
	}
	tbs, _ = st.ListSyncTombstones(ctx)
	if len(tbs) != 2 {
		t.Fatalf("expected 2 tombstones after deleting existing automation & chat, got %+v", tbs)
	}
}

func TestWave3_SearchTaskLogsUTF8SafeTruncation(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	if err := st.SaveTask(ctx, domain.Task{
		ID: "t_utf8", Source: domain.SourceLocal, ExternalID: "t_utf8", Title: "UTF8 Test", Status: domain.StatusRunning,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	// Prefix with "a" (1 byte) + 500 CJK runes (3 bytes each = 1500 bytes):
	// byte 1200 lands INSIDE a 3-byte CJK rune (1 + 3*399 = 1198, rune spans 1198..1200)!
	// Similarly byte 800 lands INSIDE a 3-byte CJK rune (1 + 3*266 = 799, rune spans 799..801)!
	cjkRaw := "a" + strings.Repeat("汉", 500) + "needle"
	cjkDiff := "a" + strings.Repeat("字", 350) + "needle"
	if _, err := st.AppendStep(ctx, domain.StepEvent{
		TaskID: "t_utf8", RunID: "r1", Kind: "log", Title: "", Raw: cjkRaw, Diff: cjkDiff,
	}); err != nil {
		t.Fatalf("AppendStep: %v", err)
	}
	hits, err := st.SearchTaskLogs(ctx, "needle", 10)
	if err != nil {
		t.Fatalf("SearchTaskLogs: %v", err)
	}
	snippets := hits["t_utf8"]
	if len(snippets) != 1 {
		t.Fatalf("expected 1 log hit, got %d", len(snippets))
	}
	if !utf8.ValidString(snippets[0]) {
		t.Fatalf("SearchTaskLogs produced invalid UTF-8 string!")
	}
	if strings.ContainsRune(snippets[0], utf8.RuneError) {
		t.Fatalf("SearchTaskLogs produced replacement rune U+FFFD!")
	}
}

func TestWave3_TaskCacheCoherenceAndCloneIsolation(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	// Empty DB -> HasAnyTask=false
	hasAny, err := st.HasAnyTask(ctx)
	if err != nil || hasAny {
		t.Fatalf("expected HasAnyTask=false on empty DB, got %v err=%v", hasAny, err)
	}
	// Warm task cache on empty DB
	if list, err := st.ListTasksLight(ctx); err != nil || len(list) != 0 {
		t.Fatalf("ListTasksLight empty: len=%d err=%v", len(list), err)
	}

	now := time.Now().UTC()
	// 1. SaveTask with rich nested fields + LiveScreen
	richTask := domain.Task{
		ID:         "t_rich",
		Source:     domain.SourceYunxiao,
		ExternalID: "YX-RICH-1",
		SourceOrgID: "org1",
		Title:      "Rich Task",
		Status:     domain.StatusRunning,
		QueueOrder: 1,
		Tags:       []string{"tagA", "tagB"},
		Subtasks:   []domain.BatchSubtask{{TaskID: "s1", Title: "Sub"}},
		Baseline:   &domain.WorkspaceBaseline{RepoPath: "/repo", PreExistingDirty: map[string]string{"a.go": "sha1"}},
		ScheduledDispatch: &domain.DispatchRequest{
			TaskIDs: []string{"t_rich"}, AttachmentIDs: []string{"att1"}, ReferenceTaskIDs: []string{"ref1"},
		},
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Repos: []domain.ReleaseRepoEntry{{Name: "svc", Commits: []string{"c1"}, Files: []string{"f1"}}},
			Files: []string{"f1"},
		},
		LiveScreen: "initial-screen",
		StartedAt:  &now,
	}
	if err := st.SaveTask(ctx, richTask); err != nil {
		t.Fatalf("SaveTask rich: %v", err)
	}
	if hasAny, err := st.HasAnyTask(ctx); err != nil || !hasAny {
		t.Fatalf("expected HasAnyTask=true after SaveTask, got %v err=%v", hasAny, err)
	}

	// Verify O(1) lookups
	meta, err := st.GetTaskMeta(ctx, "t_rich")
	if err != nil || meta == nil || meta.Title != "Rich Task" {
		t.Fatalf("GetTaskMeta mismatch: %+v err=%v", meta, err)
	}
	ext, err := st.FindByExternalID(ctx, domain.SourceYunxiao, "YX-RICH-1")
	if err != nil || ext == nil || ext.ID != "t_rich" {
		t.Fatalf("FindByExternalID mismatch: %+v err=%v", ext, err)
	}
	resolvedID, err := st.ResolveTaskIDBySyncKey(ctx, meta.SyncKey)
	if err != nil || resolvedID != "t_rich" {
		t.Fatalf("ResolveTaskIDBySyncKey mismatch: id=%q err=%v", resolvedID, err)
	}

	// Clone isolation test: mutate EVERYTHING on returned struct and verify cache is unaffected!
	meta.Tags[0] = "MUTATED"
	meta.Tags = append(meta.Tags, "EXTRA")
	meta.Subtasks[0].Title = "MUTATED"
	meta.Baseline.PreExistingDirty["a.go"] = "MUTATED"
	meta.ScheduledDispatch.TaskIDs[0] = "MUTATED"
	meta.Release.Repos[0].Commits[0] = "MUTATED"
	*meta.StartedAt = now.Add(99 * time.Hour)

	meta2, _ := st.GetTaskMeta(ctx, "t_rich")
	if meta2.Tags[0] != "tagA" || len(meta2.Tags) != 2 || meta2.Subtasks[0].Title != "Sub" ||
		meta2.Baseline.PreExistingDirty["a.go"] != "sha1" || meta2.ScheduledDispatch.TaskIDs[0] != "t_rich" ||
		meta2.Release.Repos[0].Commits[0] != "c1" || !meta2.StartedAt.Equal(now) {
		t.Fatalf("clone isolation violated! got %+v", meta2)
	}

	// Also verify ListTasksLight arena tag slice isolation (append must not alias next task's tags!)
	if err := st.SaveTask(ctx, domain.Task{
		ID: "t_rich_2", Source: domain.SourceLocal, ExternalID: "t_rich_2",
		Title: "Rich 2", Status: domain.StatusInbox, QueueOrder: 2, Tags: []string{"t2_tag1", "t2_tag2"},
	}); err != nil {
		t.Fatalf("SaveTask rich2: %v", err)
	}
	allLight, _ := st.ListTasksLight(ctx)
	allLight[0].Tags[0] = "HACKED"
	allLight[0].Tags = append(allLight[0].Tags, "OVERFLOW")
	if allLight[1].Tags[0] != "t2_tag1" {
		t.Fatalf("tagArena append aliased neighbor task's Tags! got %v", allLight[1].Tags)
	}
	allLight2, _ := st.ListTasksLight(ctx)
	if allLight2[0].Tags[0] != "tagA" || len(allLight2[0].Tags) != 2 || allLight2[1].Tags[0] != "t2_tag1" {
		t.Fatalf("ListTasksLight cache polluted: [0]=%v [1]=%v", allLight2[0].Tags, allLight2[1].Tags)
	}

	// 2. Checkpoints FIFO coherence (2 unresolved checkpoints -> resolve 1 -> 2nd becomes active!)
	cp1 := domain.Checkpoint{ID: "cp_1", TaskID: "t_rich", RunID: "r1", Prompt: "First?", Options: []string{"yes", "no"}, CreatedAt: now.Add(-2 * time.Minute)}
	cp2 := domain.Checkpoint{ID: "cp_2", TaskID: "t_rich", RunID: "r1", Prompt: "Second?", CreatedAt: now.Add(-1 * time.Minute)}
	if err := st.SaveCheckpoint(ctx, cp1); err != nil {
		t.Fatalf("SaveCheckpoint cp1: %v", err)
	}
	if err := st.SaveCheckpoint(ctx, cp2); err != nil {
		t.Fatalf("SaveCheckpoint cp2: %v", err)
	}
	actCP, _ := st.ActiveCheckpoint(ctx, "t_rich")
	if actCP == nil || actCP.ID != "cp_1" {
		t.Fatalf("expected cp_1 active, got %+v", actCP)
	}
	actCP.Options[0] = "MUTATED"
	actCP2, _ := st.ActiveCheckpoint(ctx, "t_rich")
	if actCP2.Options[0] != "yes" {
		t.Fatalf("checkpoint clone isolation violated")
	}
	resolvedAt := now
	cp1.ResolvedAt = &resolvedAt
	cp1.Resolution = "yes"
	if err := st.SaveCheckpoint(ctx, cp1); err != nil {
		t.Fatalf("resolve cp1: %v", err)
	}
	actCP3, _ := st.ActiveCheckpoint(ctx, "t_rich")
	if actCP3 == nil || actCP3.ID != "cp_2" {
		t.Fatalf("expected cp_2 active after resolving cp_1, got %+v", actCP3)
	}
	if err := st.ResolveAllCheckpoints(ctx, "t_rich", "abort"); err != nil {
		t.Fatalf("ResolveAllCheckpoints: %v", err)
	}
	if actCP4, _ := st.ActiveCheckpoint(ctx, "t_rich"); actCP4 != nil {
		t.Fatalf("expected nil active checkpoint after ResolveAllCheckpoints, got %+v", actCP4)
	}

	// 3. Attachments coherence (Save -> UpdateStoredPath -> Delete)
	if err := st.SaveAttachment(ctx, domain.Attachment{ID: "att_1", TaskID: "t_rich", Name: "doc.pdf", StoredPath: "/old", SizeBytes: 100}); err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	if err := st.UpdateAttachmentStoredPath(ctx, "att_1", "/new"); err != nil {
		t.Fatalf("UpdateAttachmentStoredPath: %v", err)
	}
	atts, _ := st.ListAttachments(ctx, "t_rich")
	if len(atts) != 1 || atts[0].StoredPath != "/new" {
		t.Fatalf("ListAttachments after UpdateAttachmentStoredPath: %+v", atts)
	}
	if _, deleted, err := st.DeleteAttachment(ctx, "t_rich", "att_1"); err != nil || !deleted {
		t.Fatalf("DeleteAttachment: deleted=%v err=%v", deleted, err)
	}
	if atts, _ := st.ListAttachments(ctx, "t_rich"); len(atts) != 0 {
		t.Fatalf("expected 0 attachments after delete, got %+v", atts)
	}

	// 4. Steps + Screen coherence in ListTasksForSnapshot
	if err := st.SaveTaskScreen(ctx, "t_rich", "updated-screen"); err != nil {
		t.Fatalf("SaveTaskScreen: %v", err)
	}
	if _, err := st.AppendStep(ctx, domain.StepEvent{TaskID: "t_rich", RunID: "r1", Kind: "log", Title: "step-A"}); err != nil {
		t.Fatalf("AppendStep A: %v", err)
	}
	snaps, err := st.ListTasksForSnapshot(ctx, "")
	if err != nil || len(snaps) != 2 || snaps[0].LiveScreen != "updated-screen" || len(snaps[0].Steps) != 1 {
		t.Fatalf("ListTasksForSnapshot #1 unexpected: %+v err=%v", snaps, err)
	}
	// Append another step while stepsByTask is warm -> must appear immediately!
	if _, err := st.AppendStep(ctx, domain.StepEvent{TaskID: "t_rich", RunID: "r1", Kind: "log", Title: "step-B"}); err != nil {
		t.Fatalf("AppendStep B: %v", err)
	}
	snaps2, _ := st.ListTasksForSnapshot(ctx, "")
	if len(snaps2[0].Steps) != 2 || snaps2[0].Steps[1].Title != "step-B" {
		t.Fatalf("ListTasksForSnapshot #2 missed appended step: %+v", snaps2[0].Steps)
	}
	// Clear steps -> must vanish immediately!
	if err := st.ClearTaskSteps(ctx, "t_rich"); err != nil {
		t.Fatalf("ClearTaskSteps: %v", err)
	}
	snaps3, _ := st.ListTasksForSnapshot(ctx, "")
	if len(snaps3[0].Steps) != 0 {
		t.Fatalf("ListTasksForSnapshot #3 expected 0 steps after ClearTaskSteps, got %d", len(snaps3[0].Steps))
	}

	// 5. Remote sync ops coherence (update + tombstone)
	remoteHLC := FormatHistoricalHLC(now.Add(10*time.Second), 1, "peerB")
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{
		{
			OpID: "op_cache_1", HLC: remoteHLC, HostID: "peerB",
			EntityType: "task", EntityKey: meta2.SyncKey, Field: "title", OpKind: "set", ValueJSON: `"Remote Updated Rich"`, CreatedAt: now,
		},
	}); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}
	if m, _ := st.GetTaskMeta(ctx, "t_rich"); m == nil || m.Title != "Remote Updated Rich" {
		t.Fatalf("task cache stale after remote sync op: %+v", m)
	}

	// 6. DeleteTask coherence
	if _, _, err := st.DeleteTask(ctx, "t_rich", false, nil); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if m, _ := st.GetTaskMeta(ctx, "t_rich"); m != nil {
		t.Fatalf("expected nil GetTaskMeta after DeleteTask, got %+v", m)
	}
	if scr, _ := st.GetTaskScreen(ctx, "t_rich"); scr != "" {
		t.Fatalf("expected empty screen after DeleteTask, got %q", scr)
	}

	// 7. ResetSyncableTablesForSpaceJoin coherence
	if err := st.ResetSyncableTablesForSpaceJoin(ctx); err != nil {
		t.Fatalf("ResetSyncableTablesForSpaceJoin: %v", err)
	}
	if hasAny, _ := st.HasAnyTask(ctx); hasAny {
		t.Fatalf("expected HasAnyTask=false after ResetSyncableTablesForSpaceJoin")
	}
}

func TestWave3_MetadataCachesCoherenceAndCloneIsolation(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	// 1. CodeReviewItem cache
	if err := st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID: "cr_1", RepoID: "repo1", RepoName: "Repo One", LocalID: "42",
		Title: "MR 42", Status: domain.CRStatusReviewing, RiskFlags: []string{"auth"},
	}); err != nil {
		t.Fatalf("UpsertCodeReview 1: %v", err)
	}
	if err := st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID: "cr_2", RepoID: "repo1", RepoName: "Repo One", LocalID: "43",
		Title: "MR 43", Status: domain.CRStatusPassed,
	}); err != nil {
		t.Fatalf("UpsertCodeReview 2: %v", err)
	}
	crs, err := st.ListCodeReviews(ctx, 10)
	if err != nil || len(crs) != 2 {
		t.Fatalf("ListCodeReviews: len=%d err=%v", len(crs), err)
	}
	activeCRs, err := st.ListActiveCodeReviews(ctx)
	if err != nil || len(activeCRs) != 1 || activeCRs[0].ID != "cr_1" {
		t.Fatalf("ListActiveCodeReviews: %+v err=%v", activeCRs, err)
	}
	// Clone isolation
	activeCRs[0].RiskFlags[0] = "MUTATED"
	gotCR, _ := st.GetCodeReview(ctx, "cr_1")
	if gotCR == nil || gotCR.RiskFlags[0] != "auth" {
		t.Fatalf("CodeReview clone isolation violated: %+v", gotCR)
	}
	byMR, _ := st.GetCodeReviewByMR(ctx, "repo1", "Repo One", "42")
	if byMR == nil || byMR.ID != "cr_1" {
		t.Fatalf("GetCodeReviewByMR mismatch: %+v", byMR)
	}
	total, pending, passed, issues, running, queued, err := st.CountCodeReviewStats(ctx)
	if err != nil || total != 2 || running != 1 || passed != 1 || pending != 0 || issues != 0 || queued != 0 {
		t.Fatalf("CountCodeReviewStats mismatch: total=%d pending=%d passed=%d issues=%d running=%d queued=%d err=%v",
			total, pending, passed, issues, running, queued, err)
	}
	if err := st.DeleteCodeReview(ctx, "cr_1"); err != nil {
		t.Fatalf("DeleteCodeReview: %v", err)
	}
	if total, _, _, _, running, _, _ := st.CountCodeReviewStats(ctx); total != 1 || running != 0 {
		t.Fatalf("CountCodeReviewStats stale after delete: total=%d running=%d", total, running)
	}

	// Deterministic ordering when multiple reviewing items share UpdatedAt and update progress fields in place.
	sameTime := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for _, id := range []string{"cr_ord_b", "cr_ord_a"} {
		if err := st.UpsertCodeReview(ctx, domain.CodeReviewItem{
			ID: id, RepoID: "repo_ord", RepoName: "Repo Ord", LocalID: id,
			Title: id, Status: domain.CRStatusReviewing, CreatedAt: sameTime, UpdatedAt: sameTime,
		}); err != nil {
			t.Fatalf("UpsertCodeReview %s: %v", id, err)
		}
	}
	// Progress update on cr_ord_b preserving UpdatedAt must not reorder cr_ord_b ahead of cr_ord_a.
	if err := st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID: "cr_ord_b", RepoID: "repo_ord", RepoName: "Repo Ord", LocalID: "cr_ord_b",
		Title: "cr_ord_b", Status: domain.CRStatusReviewing, ProgressText: "第 2 批已输出约 1200 字",
		CreatedAt: sameTime, UpdatedAt: sameTime,
	}); err != nil {
		t.Fatalf("UpsertCodeReview progress cr_ord_b: %v", err)
	}
	ordCRs, err := st.ListCodeReviews(ctx, 10)
	if err != nil {
		t.Fatalf("ListCodeReviews ord: %v", err)
	}
	var ordIDs []string
	for _, c := range ordCRs {
		if c.RepoID == "repo_ord" {
			ordIDs = append(ordIDs, c.ID)
		}
	}
	if len(ordIDs) != 2 || ordIDs[0] != "cr_ord_a" || ordIDs[1] != "cr_ord_b" {
		t.Fatalf("expected stable deterministic order [cr_ord_a cr_ord_b], got %v", ordIDs)
	}
	_ = st.DeleteCodeReview(ctx, "cr_ord_a")
	_ = st.DeleteCodeReview(ctx, "cr_ord_b")

	// 2. Automations cache
	if err := st.SaveAutomation(ctx, domain.AutomationRule{
		ID: "auto_1", Name: "Auto 1", Enabled: true,
		Trigger: domain.AutomationTrigger{Kind: "weekly", Weekdays: []int{1, 3}},
	}); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}
	autos, err := st.ListAutomations(ctx)
	if err != nil || len(autos) != 1 || autos[0].ID != "auto_1" {
		t.Fatalf("ListAutomations: %+v err=%v", autos, err)
	}
	autos[0].Trigger.Weekdays[0] = 99
	autoGot, _ := st.GetAutomation(ctx, "auto_1")
	if autoGot == nil || autoGot.Trigger.Weekdays[0] != 1 {
		t.Fatalf("Automation clone isolation violated: %+v", autoGot)
	}
	if _, err := st.DeleteAutomation(ctx, "auto_1"); err != nil {
		t.Fatalf("DeleteAutomation: %v", err)
	}
	if autos2, _ := st.ListAutomations(ctx); len(autos2) != 0 {
		t.Fatalf("ListAutomations stale after delete: %+v", autos2)
	}

	// 3. ChatSessions cache
	if err := st.SaveChatSession(ctx, domain.ChatSession{
		ID: "chat_1", Title: "Chat 1",
		QueuedMessages: []domain.ChatQueuedMessage{{ID: "q1", Content: "hi"}},
	}); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}
	chats, err := st.ListChatSessions(ctx)
	if err != nil || len(chats) != 1 || chats[0].ID != "chat_1" {
		t.Fatalf("ListChatSessions: %+v err=%v", chats, err)
	}
	chats[0].QueuedMessages[0].Content = "MUTATED"
	chatGot, _ := st.GetChatSession(ctx, "chat_1")
	if chatGot == nil || chatGot.QueuedMessages[0].Content != "hi" {
		t.Fatalf("ChatSession clone isolation violated: %+v", chatGot)
	}
	okUpd, err := st.UpdateChatSessionIfExists(ctx, domain.ChatSession{ID: "chat_1", Title: "Chat 1 Updated"})
	if err != nil || !okUpd {
		t.Fatalf("UpdateChatSessionIfExists: ok=%v err=%v", okUpd, err)
	}
	if c2, _ := st.GetChatSession(ctx, "chat_1"); c2 == nil || c2.Title != "Chat 1 Updated" {
		t.Fatalf("ChatSession cache stale after UpdateChatSessionIfExists: %+v", c2)
	}
	if err := st.DeleteChatSession(ctx, "chat_1"); err != nil {
		t.Fatalf("DeleteChatSession: %v", err)
	}
	if chats2, _ := st.ListChatSessions(ctx); len(chats2) != 0 {
		t.Fatalf("ListChatSessions stale after delete: %+v", chats2)
	}

	// 4. PairedMobileDevices cache
	now := time.Now().UTC()
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID: "mob_1", DevicePubKey: "pk_mob_1", Fingerprint: "fp1", Name: "Phone", Role: "mobile", LastSeenAt: &now,
	}); err != nil {
		t.Fatalf("UpsertPairedMobileDevice: %v", err)
	}
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID: "desk_1", DevicePubKey: "pk_desk_1", Fingerprint: "fp2", Name: "Desktop", Role: "desktop_peer",
	}); err != nil {
		t.Fatalf("UpsertPairedPeer: %v", err)
	}
	devs, err := st.ListPairedMobileDevices(ctx)
	if err != nil || len(devs) != 2 {
		t.Fatalf("ListPairedMobileDevices: len=%d err=%v", len(devs), err)
	}
	peers, err := st.ListPairedPeersByRole(ctx, "desktop_peer")
	if err != nil || len(peers) != 1 || peers[0].ID != "desk_1" {
		t.Fatalf("ListPairedPeersByRole: %+v err=%v", peers, err)
	}
	byPK, _ := st.GetPairedMobileDeviceByPubKey(ctx, "pk_mob_1")
	if byPK == nil || byPK.ID != "mob_1" {
		t.Fatalf("GetPairedMobileDeviceByPubKey: %+v", byPK)
	}
	*byPK.LastSeenAt = now.Add(5 * time.Hour)
	byPK2, _ := st.GetPairedMobileDeviceByPubKey(ctx, "pk_mob_1")
	if !byPK2.LastSeenAt.Equal(now) {
		t.Fatalf("PairedMobileDevice clone isolation violated")
	}
	if deleted, err := st.DeletePairedMobileDevice(ctx, "mob_1"); err != nil || !deleted {
		t.Fatalf("DeletePairedMobileDevice: deleted=%v err=%v", deleted, err)
	}
	if devs2, _ := st.ListPairedMobileDevices(ctx); len(devs2) != 1 {
		t.Fatalf("ListPairedMobileDevices stale after delete: %+v", devs2)
	}
}

func TestWave3_ConcurrentCacheReadWriteSafety(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	for i := 0; i < 20; i++ {
		if err := st.SaveTask(ctx, domain.Task{
			ID: fmt.Sprintf("t_conc_%02d", i), Source: domain.SourceLocal, ExternalID: fmt.Sprintf("t_conc_%02d", i),
			Title: fmt.Sprintf("Task %d", i), Status: domain.StatusRunning, QueueOrder: i, Tags: []string{"c1", "c2"},
		}); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	var wg sync.WaitGroup
	// 4 writers
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				tid := fmt.Sprintf("t_conc_%02d", (worker*7+i)%20)
				_, _ = st.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
					cur.Title = fmt.Sprintf("W%d-I%d", worker, i)
					return true, nil
				})
				_ = st.SaveTaskScreen(ctx, tid, fmt.Sprintf("scr-%d-%d", worker, i))
				_, _ = st.AppendStep(ctx, domain.StepEvent{TaskID: tid, RunID: "r1", Kind: "log", Title: "step"})
			}
		}(w)
	}
	// 4 readers
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				if _, err := st.ListTasksLight(ctx); err != nil {
					t.Errorf("ListTasksLight: %v", err)
				}
				if _, err := st.ListTasksForSnapshot(ctx, "t_conc_00"); err != nil {
					t.Errorf("ListTasksForSnapshot: %v", err)
				}
				if _, err := st.GetTaskMeta(ctx, "t_conc_01"); err != nil {
					t.Errorf("GetTaskMeta: %v", err)
				}
				if _, err := st.ResolveTaskIDBySyncKey(ctx, "local:t_conc_01"); err != nil {
					t.Errorf("ResolveTaskIDBySyncKey: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}
