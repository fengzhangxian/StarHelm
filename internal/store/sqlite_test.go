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
