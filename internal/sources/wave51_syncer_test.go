package sources

import (
	"context"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestWave51_ArchivedBatchSubtaskStaleRemoteDoesNotReopen(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	syncer := NewSyncer(st)
	closedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	syncedAt := closedAt

	// Parent batch task is finished (parentBatchActive == false).
	parent := domain.Task{
		ID:          "tsk_batch_parent",
		Source:      domain.SourceLocal,
		ExternalID:  "tsk_batch_parent",
		Title:       "批处理父任务",
		Status:      domain.StatusDone,
		CompletedAt: &closedAt,
		CreatedAt:   closedAt.Add(-time.Hour),
		UpdatedAt:   closedAt,
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}

	// Archived batch subtask closed via lifecycle_bundle clock (CompletedAt nil to also prove lifecycle_bundle clock is consulted).
	subtask := domain.Task{
		ID:              "tsk_batch_sub_stale",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "dida_sub_stale_1",
		SourceProjectID: "proj_1",
		SourceStatus:    "已完成",
		SourceStatusID:  "completed",
		Title:           "批处理子任务",
		Description:     "本地最新描述",
		Status:          domain.StatusArchived,
		ParentBatchID:   parent.ID,
		WritebackStatus: domain.WritebackSucceeded,
		LastSyncedAt:    &syncedAt,
		CreatedAt:       closedAt.Add(-2 * time.Hour),
		UpdatedAt:       closedAt,
	}
	subtask.SyncKey = store.ComputeTaskSyncKey(subtask)
	if err := st.SaveTask(ctx, subtask); err != nil {
		t.Fatalf("save subtask: %v", err)
	}

	hlcClosed := store.FormatHistoricalHLC(closedAt, 0, "host-a")
	if err := st.AppendSyncOps(ctx, []domain.SyncOp{
		{
			OpID:       "op_sub_lifecycle",
			HLC:        hlcClosed,
			HostID:     "host-a",
			EntityType: "task",
			EntityKey:  subtask.SyncKey,
			Field:      "lifecycle_bundle",
			OpKind:     "set",
			ValueJSON:  `{"status":"archived"}`,
		},
	}); err != nil {
		t.Fatalf("AppendSyncOps: %v", err)
	}

	// Stale remote snapshot modified BEFORE closedAt.
	incomingStale := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      subtask.ExternalID,
		SourceProjectID: subtask.SourceProjectID,
		SourceStatus:    "未完成",
		SourceStatusID:  "undone",
		Title:           "旧标题不应覆盖",
		Description:     "旧描述不应覆盖",
		Status:          domain.StatusInbox,
		UpdatedAt:       closedAt.Add(-5 * time.Minute),
	}

	var clocks taskFieldClockCache
	if syncer.incomingNeedsWriteTx(ctx, &subtask, incomingStale, closedAt.Add(time.Minute), false, &clocks) {
		t.Fatalf("incomingNeedsWriteTx should return false for stale remote snapshot on archived batch subtask")
	}

	_, mutated, _, err := syncer.upsertIncomingDetailed(ctx, incomingStale)
	if err != nil {
		t.Fatalf("upsertIncomingDetailed: %v", err)
	}
	if mutated {
		t.Fatalf("expected mutated=false for stale remote snapshot on archived batch subtask")
	}

	got, err := st.GetTask(ctx, subtask.ID)
	if err != nil || got == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != domain.StatusArchived {
		t.Fatalf("expected archived batch subtask to remain archived, got %s (msg=%q)", got.Status, got.SourceUpdateMsg)
	}
	if got.ParentBatchID != parent.ID {
		t.Fatalf("expected ParentBatchID=%q preserved, got %q", parent.ID, got.ParentBatchID)
	}
	if got.SourceStatus != "已完成" || got.SourceStatusID != "completed" {
		t.Fatalf("expected SourceStatus preserved as 已完成/completed, got %q/%q", got.SourceStatus, got.SourceStatusID)
	}
	if got.Title != "批处理子任务" {
		t.Fatalf("expected Title preserved, got %q", got.Title)
	}
	if got.ReworkCount != 0 {
		t.Fatalf("expected ReworkCount=0, got %d", got.ReworkCount)
	}
}

func TestWave51_ArchivedBatchSubtaskJustClosedGrace(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	syncer := NewSyncer(st)
	now := time.Now().UTC()
	closedAt := now.Add(-5 * time.Second)

	parent := domain.Task{
		ID:          "tsk_batch_parent_grace",
		Source:      domain.SourceLocal,
		ExternalID:  "tsk_batch_parent_grace",
		Title:       "刚关闭的批处理父任务",
		Status:      domain.StatusDone,
		CompletedAt: &closedAt,
		CreatedAt:   closedAt.Add(-time.Hour),
		UpdatedAt:   closedAt,
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}

	subtask := domain.Task{
		ID:              "tsk_batch_sub_grace",
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx_sub_grace_1",
		SourceProjectID: "proj_yx",
		SourceStatus:    "已修复",
		SourceStatusID:  "29",
		Title:           "刚关闭的批处理子任务",
		Status:          domain.StatusArchived,
		ParentBatchID:   parent.ID,
		WritebackStatus: domain.WritebackSucceeded,
		CompletedAt:     &closedAt,
		LastSyncedAt:    &closedAt,
		CreatedAt:       closedAt.Add(-time.Hour),
		UpdatedAt:       closedAt,
	}
	subtask.SyncKey = store.ComputeTaskSyncKey(subtask)
	if err := st.SaveTask(ctx, subtask); err != nil {
		t.Fatalf("save subtask: %v", err)
	}

	// Incoming snapshot without UpdatedAt (so staleClosedRemote timestamp guard doesn't trigger),
	// arriving 5s after close inside the 30s justClosedGrace window with non-explicit reopen status.
	incomingInFlight := domain.Task{
		Source:          domain.SourceYunxiao,
		ExternalID:      subtask.ExternalID,
		SourceProjectID: subtask.SourceProjectID,
		SourceStatus:    "处理中",
		SourceStatusID:  "28",
		Title:           subtask.Title,
		Status:          domain.StatusInbox,
	}

	var clocks taskFieldClockCache
	if syncer.incomingNeedsWriteTx(ctx, &subtask, incomingInFlight, now, false, &clocks) {
		t.Fatalf("incomingNeedsWriteTx should honor justClosedGrace for archived batch subtask")
	}

	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, incomingInFlight); err != nil {
		t.Fatalf("upsertIncomingDetailed: %v", err)
	}
	got, err := st.GetTask(ctx, subtask.ID)
	if err != nil || got == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != domain.StatusArchived {
		t.Fatalf("expected archived batch subtask to remain archived during grace window, got %s", got.Status)
	}
	if got.SourceStatus != "已修复" {
		t.Fatalf("expected SourceStatus to remain 已修复 during grace window, got %q", got.SourceStatus)
	}

	// Positive control: genuine newer remote reopen after grace window MUST still reopen.
	afterGrace := now.Add(2 * time.Minute)
	incomingReopen := domain.Task{
		Source:          domain.SourceYunxiao,
		ExternalID:      subtask.ExternalID,
		SourceProjectID: subtask.SourceProjectID,
		SourceStatus:    "重新打开",
		SourceStatusID:  "reopened",
		Title:           subtask.Title,
		Status:          domain.StatusInbox,
		UpdatedAt:       afterGrace,
	}
	if !syncer.incomingNeedsWriteTx(ctx, got, incomingReopen, afterGrace, false, &clocks) {
		t.Fatalf("incomingNeedsWriteTx should return true for genuine remote reopen")
	}
	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, incomingReopen); err != nil {
		t.Fatalf("upsertIncomingDetailed reopen: %v", err)
	}
	reopened, err := st.GetTask(ctx, subtask.ID)
	if err != nil || reopened == nil {
		t.Fatalf("GetTask reopened: %v", err)
	}
	if reopened.Status != domain.StatusInbox {
		t.Fatalf("expected genuine remote reopen to move archived batch subtask to inbox, got %s", reopened.Status)
	}
	if reopened.ParentBatchID != "" {
		t.Fatalf("expected ParentBatchID cleared on genuine reopen, got %q", reopened.ParentBatchID)
	}
}
