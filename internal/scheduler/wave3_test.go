package scheduler

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func newWave3TestScheduler(t testing.TB) (*Scheduler, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	return sched, st
}

func TestTickAutomationsIdleZeroSQLAndInvalidate(t *testing.T) {
	sched, _ := newWave3TestScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// First tick scans SQLite (0 rules) and arms -1 sentinel.
	sched.tickAutomations(ctx, now)
	if sched.automationsDirty.Load() {
		t.Fatalf("expected automationsDirty cleared after initial scan")
	}
	if got := sched.nextAutomationUnix.Load(); got != -1 {
		t.Fatalf("expected nextAutomationUnix == -1 when 0 rules exist, got %d", got)
	}

	// Saving an automation invalidates the cache immediately.
	saved, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:   "Daily Check",
		Prompt: "Check tasks",
		Enabled: true,
		Trigger: domain.AutomationTrigger{
			Kind:            "interval",
			IntervalMinutes: 60,
		},
	})
	if err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}
	if !sched.automationsDirty.Load() {
		t.Fatalf("expected SaveAutomation to mark automationsDirty=true")
	}

	// Next tick populates future nextAutomationUnix (> now).
	sched.tickAutomations(ctx, now)
	if sched.automationsDirty.Load() {
		t.Fatalf("expected automationsDirty cleared after rescan")
	}
	if next := sched.nextAutomationUnix.Load(); next <= now.Unix() {
		t.Fatalf("expected future nextAutomationUnix > %d, got %d", now.Unix(), next)
	}

	// Deleting invalidates cache and next tick returns to -1.
	if err := sched.DeleteAutomation(ctx, saved.ID); err != nil {
		t.Fatalf("DeleteAutomation: %v", err)
	}
	if !sched.automationsDirty.Load() {
		t.Fatalf("expected DeleteAutomation to invalidate automations cache")
	}
	sched.tickAutomations(ctx, now)
	if got := sched.nextAutomationUnix.Load(); got != -1 {
		t.Fatalf("expected -1 after deleting last rule, got %d", got)
	}
}

func BenchmarkTickAutomationsIdle(b *testing.B) {
	sched, _ := newWave3TestScheduler(b)
	ctx := context.Background()
	now := time.Now().UTC()
	// Warm once so nextAutomationUnix == -1 and automationsDirty == false.
	sched.tickAutomations(ctx, now)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sched.tickAutomations(ctx, now)
	}
}

func TestGlobalSearchMultiTermLogHitsAndCorpusCache(t *testing.T) {
	sched, st := newWave3TestScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC()

	if err := st.SaveTask(ctx, domain.Task{
		ID:          "task_log_multi",
		Title:       "Alpha Gateway Timeout",
		Description: "Investigate gateway timeout",
		Status:      domain.StatusReview,
		Source:      domain.SourceLocal,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if _, err := st.AppendStep(ctx, domain.StepEvent{
		TaskID:    "task_log_multi",
		RunID:     "run1",
		Kind:      "CMD",
		Title:     "panic: zephyr_trace_99 connection refused",
		Raw:       "panic: zephyr_trace_99 connection refused",
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendStep: %v", err)
	}

	// Term 1 ("alpha") is ONLY in Title; Term 2 ("zephyr_trace_99") is ONLY in task_steps!
	// Previously only terms[0] was queried against SearchTaskLogs, missing the 2nd term in logs!
	hits, err := sched.GlobalSearch(ctx, "alpha zephyr_trace_99", 10)
	if err != nil {
		t.Fatalf("GlobalSearch: %v", err)
	}
	if len(hits) != 1 || hits[0].TaskID != "task_log_multi" {
		t.Fatalf("expected multi-term title+log match, got %+v", hits)
	}

	// Verify corpus cache is populated for current MutationSeq and invalidates automatically on new SaveTask.
	sched.qrSearchMu.RLock()
	cachedSeq1 := sched.qrSearchCache.storeSeq
	cachedLen1 := len(sched.qrSearchCache.tasks)
	sched.qrSearchMu.RUnlock()
	if cachedLen1 != 1 {
		t.Fatalf("expected 1 cached task in corpus, got %d", cachedLen1)
	}

	_ = st.SaveTask(ctx, domain.Task{
		ID:        "task_second",
		Title:     "Beta Webhook Retry",
		Status:    domain.StatusInbox,
		Source:    domain.SourceLocal,
		CreatedAt: now,
		UpdatedAt: now,
	})
	hits2, err := sched.GlobalSearch(ctx, "beta", 10)
	if err != nil || len(hits2) != 1 || hits2[0].TaskID != "task_second" {
		t.Fatalf("expected newly saved task immediately searchable after MutationSeq bump, got %+v err=%v", hits2, err)
	}
	sched.qrSearchMu.RLock()
	cachedSeq2 := sched.qrSearchCache.storeSeq
	sched.qrSearchMu.RUnlock()
	if cachedSeq2 <= cachedSeq1 {
		t.Fatalf("expected corpus cache storeSeq updated: %d -> %d", cachedSeq1, cachedSeq2)
	}
}

func BenchmarkGlobalSearchCachedCorpus(b *testing.B) {
	sched, st := newWave3TestScheduler(b)
	ctx := context.Background()
	now := time.Now().UTC()
	for i := 0; i < 60; i++ {
		_ = st.SaveTask(ctx, domain.Task{
			ID:          "t_" + string(rune('a'+i%26)) + "_" + time.Duration(i).String(),
			Title:       "Implement payment settlement webhook handler",
			Description: "Ensure idempotent retry and metrics emission for settlement events",
			Status:      domain.StatusInbox,
			Source:      domain.SourceLocal,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
	}
	// Warm corpus cache
	_, _ = sched.GlobalSearch(ctx, "settlement", 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = sched.GlobalSearch(ctx, "settlement", 20)
	}
}

func TestChatSessionLockDeleteRaceFree(t *testing.T) {
	sched, st := newWave3TestScheduler(t)
	ctx := context.Background()
	sess, err := sched.CreateChatSession(ctx, "Race Test", "", "", nil)
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu := sched.chatSessionLock(sess.ID)
			mu.Lock()
			time.Sleep(2 * time.Millisecond)
			mu.Unlock()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = sched.DeleteChatSession(ctx, sess.ID)
	}()
	wg.Wait()

	// All ref-counted lock entries must be cleaned up cleanly (0 leak!).
	sched.chatLockMu.Lock()
	remaining := len(sched.chatLockEntries)
	sched.chatLockMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 leaked chatLockEntries after all unlocks, got %d", remaining)
	}
	if got, _ := st.GetChatSession(ctx, sess.ID); got != nil {
		t.Fatalf("expected session deleted, still found %+v", got)
	}
}

func TestWorkspacePreviewLRUCacheAndStripedLocks(t *testing.T) {
	wm := NewWorkspaceManager(t.TempDir(), nil)
	imgDir := t.TempDir()
	imgPath := filepath.Join(imgDir, "sample.png")
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 120, G: 180, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}

	// First call reads disk and populates LRU cache.
	d1, err := wm.ReadImagePreviewFromPath(imgPath, "image/png")
	if err != nil || d1 == "" {
		t.Fatalf("ReadImagePreviewFromPath #1 failed: %v", err)
	}
	wm.previewMu.Lock()
	cachedCount := len(wm.previewMap)
	cachedBytes := wm.previewBytes
	wm.previewMu.Unlock()
	if cachedCount != 1 || cachedBytes != len(d1) {
		t.Fatalf("expected 1 LRU entry (%d bytes), got count=%d bytes=%d", len(d1), cachedCount, cachedBytes)
	}

	// Second call hits LRU cache.
	d2, err := wm.ReadImagePreviewFromPath(imgPath, "image/png")
	if err != nil || d2 != d1 {
		t.Fatalf("ReadImagePreviewFromPath #2 mismatch: err=%v", err)
	}

	// Striped lock helper must map deterministically into fixed [64]sync.Mutex array.
	l1 := wm.thumbLockFor("a/b/c.jpg")
	l2 := wm.thumbLockFor("a/b/c.jpg")
	if l1 != l2 {
		t.Fatalf("expected deterministic striped mutex pointer")
	}
}

func TestTryUnblockParentBatchReleasesO1FastPath(t *testing.T) {
	sched, st := newWave3TestScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC()

	child := domain.Task{
		ID:            "child_1",
		ParentBatchID: "parent_1",
		Title:         "Subtask 1",
		Status:        domain.StatusDone,
		Source:        domain.SourceLocal,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	parent := domain.Task{
		ID:     "parent_1",
		Title:  "Parent Release Batch",
		Status: domain.StatusDone,
		Source: domain.SourceLocal,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "child_1", Title: "Subtask 1", Done: true},
		},
		Release: &domain.ReleaseRecord{
			Stage:         domain.ReleaseStagePendingProd,
			Blocked:       true,
			BlockedReason: "等待子项完成",
			UpdatedAt:     now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	_ = st.SaveTask(ctx, parent)
	_ = st.SaveTask(ctx, child)

	sched.tryUnblockParentBatchReleases(ctx, "child_1")

	updated, err := st.GetTask(ctx, "parent_1")
	if err != nil || updated == nil || updated.Release == nil {
		t.Fatalf("GetTask parent_1: %v", err)
	}
	if updated.Release.Blocked {
		t.Fatalf("expected parent release unblocked via O(1) ParentBatchID fast path, still blocked: %q", updated.Release.BlockedReason)
	}
}
