package sources

import (
	"context"
	"sync/atomic"
	"testing"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

type idempotentCloseMockAdapter struct {
	id             string
	closeCalls     atomic.Int32
	writebackCalls atomic.Int32
	resolvedID     string
	resolvedName   string
}

func (a *idempotentCloseMockAdapter) ID() string   { return a.id }
func (a *idempotentCloseMockAdapter) Name() string { return a.id }
func (a *idempotentCloseMockAdapter) FetchOpen(_ context.Context, _ domain.AppSettings) (FetchResult, error) {
	return FetchResult{Complete: true}, nil
}
func (a *idempotentCloseMockAdapter) Writeback(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string) (string, error) {
	a.writebackCalls.Add(1)
	return "", nil
}
func (a *idempotentCloseMockAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) (domain.Task, error) {
	return t, nil
}
func (a *idempotentCloseMockAdapter) UpdateRemoteTask(_ context.Context, _ domain.AppSettings, _ domain.Task) error {
	return nil
}
func (a *idempotentCloseMockAdapter) FetchComments(_ context.Context, _ domain.AppSettings, _ domain.Task) ([]domain.TaskComment, error) {
	return nil, nil
}
func (a *idempotentCloseMockAdapter) AddComment(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string) (domain.TaskComment, error) {
	return domain.TaskComment{}, nil
}
func (a *idempotentCloseMockAdapter) FetchTaskMeta(_ context.Context, _ domain.AppSettings, _ domain.Task) (domain.TaskRemoteMeta, error) {
	return domain.TaskRemoteMeta{}, nil
}
func (a *idempotentCloseMockAdapter) CloseRemoteTask(_ context.Context, _ domain.AppSettings, _ domain.Task, _, targetStatusID, targetStatusName string) (string, string, error) {
	a.closeCalls.Add(1)
	rID := a.resolvedID
	if rID == "" {
		rID = targetStatusID
	}
	rName := a.resolvedName
	if rName == "" {
		rName = targetStatusName
	}
	return rID, rName, nil
}

func TestWritebackFallbackKeyUsesCanonicalSyncKeyAcrossHosts(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ad := &idempotentCloseMockAdapter{id: "yunxiao"}
	syncer := NewSyncer(st, ad)
	cfg := domain.DefaultSettings()

	// Host A writes back a Yunxiao task with local ID "local-id-A" and empty WritebackKey.
	taskHostA := domain.Task{
		ID:          "local-id-A",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org-1",
		ExternalID:  "YX-501",
		Title:       "修复多机回写重复",
	}
	if _, err := syncer.Writeback(ctx, cfg, taskHostA, "已修复"); err != nil {
		t.Fatalf("Host A Writeback: %v", err)
	}
	if got := ad.writebackCalls.Load(); got != 1 {
		t.Fatalf("expected 1 writeback call after Host A, got %d", got)
	}

	// Verify ledger key is canonical sync_key (does NOT contain local task.ID "local-id-A").
	expectedKey := store.ComputeTaskSyncKey(taskHostA)
	has, err := st.HasWritebackKey(ctx, expectedKey)
	if err != nil || !has {
		t.Fatalf("expected canonical sync key %q in writeback_ledger, has=%v err=%v", expectedKey, has, err)
	}

	// Host B has a DIFFERENT local task.ID ("local-id-B") for the same Yunxiao work item.
	// Writeback must be idempotently skipped without invoking the remote adapter again.
	taskHostB := domain.Task{
		ID:          "local-id-B",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org-1",
		ExternalID:  "YX-501",
		Title:       "修复多机回写重复",
	}
	hint, err := syncer.Writeback(ctx, cfg, taskHostB, "已修复")
	if err != nil {
		t.Fatalf("Host B Writeback: %v", err)
	}
	if hint == "" {
		t.Fatalf("expected idempotent skip hint for Host B")
	}
	if got := ad.writebackCalls.Load(); got != 1 {
		t.Fatalf("expected Host B writeback to be skipped (still 1 call), got %d", got)
	}
}

func TestCloseRemoteTaskIdempotencyAcrossHostsAndStatuses(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ad := &idempotentCloseMockAdapter{
		id:           "yunxiao",
		resolvedID:   "100014",
		resolvedName: "已完成",
	}
	syncer := NewSyncer(st, ad)
	cfg := domain.DefaultSettings()

	taskA := domain.Task{
		ID:          "hostA-task-1",
		SyncKey:     "yunxiao:org-1:YX-888",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org-1",
		ExternalID:  "YX-888",
		Title:       "跨机关单防重",
	}

	// 1. First close executes remote adapter and records ledger key.
	rID, rName, err := syncer.CloseRemoteTask(ctx, cfg, taskA, "已验收发布", "100014", "已完成")
	if err != nil {
		t.Fatalf("first CloseRemoteTask: %v", err)
	}
	if rID != "100014" || rName != "已完成" {
		t.Fatalf("unexpected resolved status: %q / %q", rID, rName)
	}
	if got := ad.closeCalls.Load(); got != 1 {
		t.Fatalf("expected 1 remote close call, got %d", got)
	}

	key := CloseWritebackKey(taskA, "100014", "已验收发布")
	if has, err := st.HasWritebackKey(ctx, key); err != nil || !has {
		t.Fatalf("expected close idempotency key %q in ledger, has=%v err=%v", key, has, err)
	}

	// 2. Host B with different local ID closes the same task with identical status & note -> idempotent skip!
	taskB := taskA
	taskB.ID = "hostB-task-9"
	if _, _, err := syncer.CloseRemoteTask(ctx, cfg, taskB, "已验收发布", "100014", "已完成"); err != nil {
		t.Fatalf("second CloseRemoteTask (Host B): %v", err)
	}
	if got := ad.closeCalls.Load(); got != 1 {
		t.Fatalf("expected duplicate CloseRemoteTask to be skipped (still 1 call), got %d", got)
	}

	// 3. Explicit transition to a DIFFERENT target status ID is allowed.
	ad.resolvedID = "100099"
	ad.resolvedName = "已归档"
	if _, _, err := syncer.CloseRemoteTask(ctx, cfg, taskB, "已验收发布", "100099", "已归档"); err != nil {
		t.Fatalf("CloseRemoteTask with new status: %v", err)
	}
	if got := ad.closeCalls.Load(); got != 2 {
		t.Fatalf("expected new targetStatusID to execute remote close (2 calls), got %d", got)
	}
}
