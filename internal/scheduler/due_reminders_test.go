package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type captureNotifier struct {
	mu      sync.Mutex
	notices []string
	sounds  int
}

func (n *captureNotifier) Notify(title, body string, _ bool) {
	n.mu.Lock()
	n.notices = append(n.notices, title+"|"+body)
	n.mu.Unlock()
}

func (n *captureNotifier) UpdateTray(_, _, _ int) {}
func (n *captureNotifier) PlaySound(_ string, _ int) {
	n.mu.Lock()
	n.sounds++
	n.mu.Unlock()
}

func TestDueRemindersFireOnceAndRespectToggle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Disable DND so notification + sound fire predictably
	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.DNDEnabled = false
		c.SoundEnabled = true
		return nil
	})

	notif := &captureNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif, func(string, any) {})

	now := time.Date(2026, 12, 16, 14, 30, 0, 0, time.Local)
	sched.startedAt = now.Add(-1 * time.Hour)
	if err := st.SaveTask(ctx, domain.Task{
		ID:     "tsk_due_1",
		Source: domain.SourceLocal,
		Title:  "接口联调验收",
		DueAt:  "2026-12-16 14:30",
		Status: domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:     "tsk_due_done",
		Source: domain.SourceLocal,
		Title:  "已完成的不应提醒",
		DueAt:  "2026-12-16 14:30",
		Status: domain.StatusDone,
	}); err != nil {
		t.Fatalf("SaveTask done: %v", err)
	}

	if got := sched.CheckDueRemindersAt(ctx, now); got != 1 {
		t.Fatalf("expected 1 due reminder, got %d", got)
	}
	if len(notif.notices) != 1 || notif.sounds != 1 {
		t.Fatalf("expected 1 notice & 1 sound, got notices=%d sounds=%d", len(notif.notices), notif.sounds)
	}

	// Second check for same task & dueAt must be deduplicated
	if got := sched.CheckDueRemindersAt(ctx, now.Add(1*time.Minute)); got != 0 {
		t.Fatalf("expected deduplicated 0 reminders, got %d", got)
	}
}
