package scheduler

import (
	"context"
	"fmt"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave52DueRemindersSkipLeaseWhenWritebackExists(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.DNDEnabled = false
		c.SoundEnabled = true
		return nil
	})

	now := time.Date(2026, 12, 21, 14, 30, 0, 0, time.Local)
	task := domain.Task{
		ID:     "tsk_w52_due_existing",
		Source: domain.SourceLocal,
		Title:  "已提醒过的待办",
		DueAt:  "2026-12-21 14:30",
		Status: domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	dueWindow := now.UTC().Format("200601021504")
	wbKey := fmt.Sprintf("due_remind:%s:%s", store.ComputeTaskSyncKey(task), dueWindow)
	if err := st.RecordWritebackSuccess(ctx, wbKey, task.ID, task.Source, task.ExternalID, dueWindow); err != nil {
		t.Fatalf("RecordWritebackSuccess: %v", err)
	}

	coord := newWave37DispatchLeaseCoord("host-a")
	notif := &captureNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif, func(string, any) {})
	sched.startedAt = now.Add(-1 * time.Hour)
	sched.SetSyncCoordinator(coord)

	if got := sched.CheckDueRemindersAt(ctx, now); got != 0 {
		t.Fatalf("expected 0 reminders when writeback already exists, got %d", got)
	}

	coord.mu.Lock()
	totalAcquires := 0
	for _, cnt := range coord.acquireCount {
		totalAcquires += cnt
	}
	coord.mu.Unlock()
	if totalAcquires != 0 {
		t.Fatalf("expected 0 lease acquisitions when all hits already in writeback ledger, got %d", totalAcquires)
	}

	expectedKey := task.ID + "|" + task.DueAt
	sched.mu.Lock()
	ts, cached := sched.notifiedDueReminders[expectedKey]
	sched.mu.Unlock()
	if !cached || !ts.Equal(now.Round(0)) {
		t.Fatalf("expected s.notifiedDueReminders[%q] populated with %v, got cached=%v ts=%v", expectedKey, now.Round(0), cached, ts)
	}
	if len(notif.notices) != 0 {
		t.Fatalf("expected 0 notifications, got %d", len(notif.notices))
	}
}

func TestWave52DueRemindersAcquireLeaseAndRecheckMultiHostRace(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.DNDEnabled = false
		c.SoundEnabled = true
		return nil
	})

	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.Local)
	task := domain.Task{
		ID:     "tsk_w52_due_race",
		Source: domain.SourceLocal,
		Title:  "多机竞争提醒任务",
		DueAt:  "2026-12-21 15:00",
		Status: domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	dueWindow := now.UTC().Format("200601021504")
	wbKey := fmt.Sprintf("due_remind:%s:%s", store.ComputeTaskSyncKey(task), dueWindow)

	coord := newWave37DispatchLeaseCoord("host-b")
	coord.onAcquire = func(_, _ string) {
		// Simulate peer host CRDT writeback arriving while acquiring the distributed lease.
		_ = st.RecordWritebackSuccess(ctx, wbKey, task.ID, task.Source, task.ExternalID, dueWindow)
	}

	notif := &captureNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif, func(string, any) {})
	sched.startedAt = now.Add(-1 * time.Hour)
	sched.SetSyncCoordinator(coord)

	if got := sched.CheckDueRemindersAt(ctx, now); got != 0 {
		t.Fatalf("expected post-lease recheck to suppress multi-host duplicate, got %d", got)
	}

	leaseName := fmt.Sprintf("worker:reminders:%d", now.Round(0).Unix()/60)
	coord.mu.Lock()
	acqCount := coord.acquireCount[leaseName]
	coord.mu.Unlock()
	if acqCount != 1 {
		t.Fatalf("expected lease %q acquired once, got %d", leaseName, acqCount)
	}
	if len(notif.notices) != 0 {
		t.Fatalf("expected 0 notifications after post-lease writeback dedup, got %d", len(notif.notices))
	}

	expectedKey := task.ID + "|" + task.DueAt
	sched.mu.Lock()
	_, cached := sched.notifiedDueReminders[expectedKey]
	sched.mu.Unlock()
	if !cached {
		t.Fatalf("expected post-lease writeback hit to populate s.notifiedDueReminders[%q]", expectedKey)
	}
}

func TestWave52DueRemindersMixedAlreadyWrittenAndFresh(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.DNDEnabled = false
		c.SoundEnabled = true
		return nil
	})

	now := time.Date(2026, 12, 21, 16, 10, 0, 0, time.Local)
	tOld := domain.Task{
		ID:     "tsk_w52_old",
		Source: domain.SourceLocal,
		Title:  "旧提醒",
		DueAt:  "2026-12-21 16:10",
		Status: domain.StatusInbox,
	}
	tNew := domain.Task{
		ID:     "tsk_w52_new",
		Source: domain.SourceLocal,
		Title:  "新提醒",
		DueAt:  "2026-12-21 16:10",
		Status: domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, tOld); err != nil {
		t.Fatalf("SaveTask old: %v", err)
	}
	if err := st.SaveTask(ctx, tNew); err != nil {
		t.Fatalf("SaveTask new: %v", err)
	}
	dueWindow := now.UTC().Format("200601021504")
	oldWBKey := fmt.Sprintf("due_remind:%s:%s", store.ComputeTaskSyncKey(tOld), dueWindow)
	if err := st.RecordWritebackSuccess(ctx, oldWBKey, tOld.ID, tOld.Source, tOld.ExternalID, dueWindow); err != nil {
		t.Fatalf("RecordWritebackSuccess old: %v", err)
	}

	coord := newWave37DispatchLeaseCoord("host-c")
	notif := &captureNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif, func(string, any) {})
	sched.startedAt = now.Add(-1 * time.Hour)
	sched.SetSyncCoordinator(coord)

	if got := sched.CheckDueRemindersAt(ctx, now); got != 1 {
		t.Fatalf("expected exactly 1 fresh reminder to fire, got %d", got)
	}
	if len(notif.notices) != 1 {
		t.Fatalf("expected 1 notice, got %d", len(notif.notices))
	}

	// Subsequent check in the next minute must NOT acquire any lease because both keys are now cached.
	if got := sched.CheckDueRemindersAt(ctx, now.Add(1*time.Minute)); got != 0 {
		t.Fatalf("expected 0 reminders on subsequent check, got %d", got)
	}
	coord.mu.Lock()
	totalAcquires := 0
	for _, cnt := range coord.acquireCount {
		totalAcquires += cnt
	}
	coord.mu.Unlock()
	if totalAcquires != 1 {
		t.Fatalf("expected exactly 1 total lease acquisition across both ticks, got %d", totalAcquires)
	}
}
