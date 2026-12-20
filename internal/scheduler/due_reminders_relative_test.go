package scheduler

import (
	"context"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestParseTaskDueTimeAtSupportsLegacyToday(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	ref := time.Date(2026, 12, 20, 10, 0, 0, 0, loc)

	cases := []struct {
		raw      string
		want     time.Time
		hasClock bool
	}{
		{"今日", time.Date(2026, 12, 20, 23, 59, 0, 0, loc), false},
		{"今天", time.Date(2026, 12, 20, 23, 59, 0, 0, loc), false},
		{"今日 23:59", time.Date(2026, 12, 20, 23, 59, 0, 0, loc), false},
		{"今日 14:30", time.Date(2026, 12, 20, 14, 30, 0, 0, loc), true},
		{"今天 09:15", time.Date(2026, 12, 20, 9, 15, 0, 0, loc), true},
		{"明日", time.Date(2026, 12, 21, 23, 59, 0, 0, loc), false},
		{"明天 18:00", time.Date(2026, 12, 21, 18, 0, 0, 0, loc), true},
		{"昨日", time.Date(2026, 12, 19, 23, 59, 0, 0, loc), false},
		{"昨天 12:00", time.Date(2026, 12, 19, 12, 0, 0, 0, loc), true},
		{"today 16:00", time.Date(2026, 12, 20, 16, 0, 0, 0, loc), true},
	}

	for _, tc := range cases {
		got, hasClock, ok := ParseTaskDueTimeAt(tc.raw, ref)
		if !ok {
			t.Fatalf("ParseTaskDueTimeAt(%q) returned ok=false", tc.raw)
		}
		if !got.Equal(tc.want) || hasClock != tc.hasClock {
			t.Fatalf("ParseTaskDueTimeAt(%q) = (%v, hasClock=%v), want (%v, hasClock=%v)", tc.raw, got, hasClock, tc.want, tc.hasClock)
		}
	}

	// Legacy "今日 23:59" synced yesterday must be recognized as overdue today (so PostponeOverdueTasks shifts it),
	// whereas "今日 23:59" synced today is NOT overdue.
	yesterday := time.Date(2026, 12, 19, 18, 0, 0, 0, loc)
	todayMorning := time.Date(2026, 12, 20, 8, 0, 0, 0, loc)
	if !isTaskOverdueAt(domain.Task{Status: domain.StatusInbox, DueAt: "今日 23:59", LastSyncedAt: &yesterday}, ref) {
		t.Fatalf("expected yesterday-synced legacy '今日 23:59' task to be overdue on next day")
	}
	if isTaskOverdueAt(domain.Task{Status: domain.StatusInbox, DueAt: "今日 23:59", LastSyncedAt: &todayMorning}, ref) {
		t.Fatalf("expected today-synced legacy '今日 23:59' task to NOT be overdue today")
	}

	// End-to-end due reminder firing for legacy persisted "今日 14:30"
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
	notif := &captureNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif, func(string, any) {})
	now := time.Date(2026, 12, 20, 14, 30, 0, 0, loc)
	sched.startedAt = now.Add(-1 * time.Hour)
	if err := st.SaveTask(ctx, domain.Task{
		ID:     "tsk_legacy_today",
		Source: domain.SourceDida,
		Title:  "遗留今日截止任务",
		DueAt:  "今日 14:30",
		Status: domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if got := sched.CheckDueRemindersAt(ctx, now); got != 1 {
		t.Fatalf("expected legacy '今日 14:30' to trigger 1 due reminder, got %d", got)
	}
}
