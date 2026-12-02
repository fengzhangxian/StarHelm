package store

import (
	"context"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestStoreCRUDAndIdempotency(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Settings default + clamping + persistence
	cfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if cfg.MaxConcurrency != 4 || cfg.IsolationPolicy != domain.IsolationHardDeny || !cfg.AutostartEnabled {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	cfg.GlassOpacity = -5 // must clamp to 0 (0-100% range)
	cfg.ThemeID = "porcelain"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	cfg2, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings after save: %v", err)
	}
	if cfg2.GlassOpacity != 0 || cfg2.ThemeID != "porcelain" {
		t.Fatalf("expected clamped opacity=0 and theme=porcelain, got %+v", cfg2)
	}

	// Task upsert + external ID lookup + child hydration
	task := domain.Task{
		ID:         "task-1",
		Source:     domain.SourceDingTalkDida,
		ExternalID: "dida-abc-123",
		Title:      "排查导出 504 超时",
		Status:     domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	found, err := st.FindByExternalID(ctx, domain.SourceDida, "dida-abc-123")
	if err != nil || found == nil || found.ID != "task-1" {
		t.Fatalf("FindByExternalID cross-dida/dingtalk failed: %+v err=%v", found, err)
	}

	// Steps & checkpoints FIFO
	if _, err := st.AppendStep(ctx, domain.StepEvent{TaskID: "task-1", RunID: "run-1", Kind: "TOOL", Title: "Read file"}); err != nil {
		t.Fatalf("AppendStep: %v", err)
	}
	now := time.Now().UTC()
	if err := st.SaveCheckpoint(ctx, domain.Checkpoint{ID: "cp-1", TaskID: "task-1", RunID: "run-1", Kind: "high_risk", Prompt: "git push?", HighRisk: true, CreatedAt: now}); err != nil {
		t.Fatalf("SaveCheckpoint 1: %v", err)
	}
	if err := st.SaveCheckpoint(ctx, domain.Checkpoint{ID: "cp-2", TaskID: "task-1", RunID: "run-1", Kind: "question", Prompt: "second?", CreatedAt: now.Add(time.Second)}); err != nil {
		t.Fatalf("SaveCheckpoint 2: %v", err)
	}
	loaded, err := st.GetTask(ctx, "task-1")
	if err != nil || loaded == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if len(loaded.Steps) != 1 || loaded.ActiveCheckpoint == nil || loaded.ActiveCheckpoint.ID != "cp-1" {
		t.Fatalf("unexpected hydration: steps=%d cp=%+v", len(loaded.Steps), loaded.ActiveCheckpoint)
	}

	// Writeback idempotency + retention guard
	has, err := st.HasWritebackKey(ctx, "wb-key-1")
	if err != nil || has {
		t.Fatalf("expected false before record, got %v err=%v", has, err)
	}
	if err := st.RecordWritebackSuccess(ctx, "wb-key-1", "task-1", domain.SourceDida, "dida-abc-123", "【完成】ok"); err != nil {
		t.Fatalf("RecordWritebackSuccess: %v", err)
	}
	has, err = st.HasWritebackKey(ctx, "wb-key-1")
	if err != nil || !has {
		t.Fatalf("expected true after record, got %v err=%v", has, err)
	}

	task.Status = domain.StatusDone
	task.WritebackStatus = domain.WritebackFailed
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask failed wb: %v", err)
	}
	blocked, err := st.HasPendingOrFailedWritebacks(ctx)
	if err != nil || !blocked {
		t.Fatalf("expected retention cleanup blocked when failed writeback exists")
	}
}

func TestSaveBatchMergePreservesConcurrentEditsAndResolvesCheckpoints(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	sub1 := domain.Task{ID: "sub-1", Source: domain.SourceLocal, ExternalID: "sub-1", Title: "子任务1", Description: "原始描述", Status: domain.StatusInbox}
	sub2 := domain.Task{ID: "sub-2", Source: domain.SourceLocal, ExternalID: "sub-2", Title: "子任务2", Status: domain.StatusPaused}
	if err := st.SaveTask(ctx, sub1); err != nil {
		t.Fatalf("SaveTask sub1: %v", err)
	}
	if err := st.SaveTask(ctx, sub2); err != nil {
		t.Fatalf("SaveTask sub2: %v", err)
	}
	if err := st.SaveCheckpoint(ctx, domain.Checkpoint{
		ID: "cp-sub-2", TaskID: "sub-2", RunID: "r1", Kind: "question", Prompt: "需要确认", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	// Simulate a concurrent edit to sub-1 in DB right before SaveBatchMerge is called with stale snapshot
	staleSub1 := sub1
	sub1.Description = "并发更新后的最新描述"
	if err := st.SaveTask(ctx, sub1); err != nil {
		t.Fatalf("SaveTask concurrent edit: %v", err)
	}

	batch := domain.Task{
		ID: "batch-1", Source: domain.SourceLocal, ExternalID: "batch-1", Title: "批处理", Status: domain.StatusQueued,
		Subtasks: []domain.BatchSubtask{{TaskID: "sub-1", Title: "子任务1"}, {TaskID: "sub-2", Title: "子任务2"}},
	}
	if err := st.SaveBatchMerge(ctx, batch, []domain.Task{staleSub1, sub2}); err != nil {
		t.Fatalf("SaveBatchMerge: %v", err)
	}

	got1, _ := st.GetTask(ctx, "sub-1")
	if got1 == nil || got1.Description != "并发更新后的最新描述" || got1.Status != domain.StatusArchived || got1.ParentBatchID != "batch-1" {
		t.Fatalf("expected SaveBatchMerge to preserve concurrent edit and archive sub1, got %+v", got1)
	}
	got2, _ := st.GetTask(ctx, "sub-2")
	if got2 == nil || got2.ActiveCheckpoint != nil {
		t.Fatalf("expected SaveBatchMerge to resolve pending checkpoints of merged sub2, got %+v", got2)
	}

	// Attempting to merge an already-archived / running task must fail atomically
	badSub := domain.Task{ID: "sub-running", Source: domain.SourceLocal, ExternalID: "sub-running", Title: "执行中任务", Status: domain.StatusRunning}
	_ = st.SaveTask(ctx, badSub)
	if err := st.SaveBatchMerge(ctx, domain.Task{ID: "batch-2", Source: domain.SourceLocal, ExternalID: "batch-2", Title: "bad", Status: domain.StatusQueued}, []domain.Task{badSub}); err == nil {
		t.Fatalf("expected SaveBatchMerge to reject running subtask")
	}
}

func TestReadPoolAndFastAggregates(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if st.readDB == nil {
		t.Fatalf("expected dedicated readDB pool to be opened")
	}

	// Empty DB bounds
	maxAll, minQ, hasQ, err := st.QueueOrderBounds(ctx)
	if err != nil || maxAll != 0 || minQ != 1 || hasQ {
		t.Fatalf("empty QueueOrderBounds = (%d, %d, %v, %v), want (0, 1, false, nil)", maxAll, minQ, hasQ, err)
	}

	tasks := []domain.Task{
		{ID: "t-run", Source: domain.SourceLocal, ExternalID: "r1", Title: "run", Status: domain.StatusRunning, QueueOrder: 5},
		{ID: "t-nm", Source: domain.SourceLocal, ExternalID: "nm1", Title: "nm", Status: domain.StatusNeedsMe, QueueOrder: 2},
		{ID: "t-rev", Source: domain.SourceLocal, ExternalID: "rv1", Title: "rev", Status: domain.StatusReview, QueueOrder: 9},
		{ID: "t-q1", Source: domain.SourceLocal, ExternalID: "q1", Title: "q1", Status: domain.StatusQueued, QueueOrder: 4},
		{ID: "t-q2", Source: domain.SourceLocal, ExternalID: "q2", Title: "q2", Status: domain.StatusQueued, QueueOrder: 7},
	}
	for _, tk := range tasks {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	run, nm, rev, err := st.CountTaskBadge(ctx)
	if err != nil || run != 1 || nm != 1 || rev != 1 {
		t.Fatalf("CountTaskBadge = (%d, %d, %d, %v), want (1, 1, 1, nil)", run, nm, rev, err)
	}
	maxAll, minQ, hasQ, err = st.QueueOrderBounds(ctx)
	if err != nil || maxAll != 9 || minQ != 4 || !hasQ {
		t.Fatalf("QueueOrderBounds = (%d, %d, %v, %v), want (9, 4, true, nil)", maxAll, minQ, hasQ, err)
	}
}
