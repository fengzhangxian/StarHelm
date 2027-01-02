package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestDueRemindersSkipReviewTasksAndKeepRealDueReminders(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.DNDEnabled = false
		c.SoundEnabled = true
		return nil
	})

	loc := time.FixedZone("CST", 8*3600)
	notif := &captureNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif, func(string, any) {})

	// Real due reminder (even on a weekend/holiday) fires for Inbox, while StatusReview does NOT fire.
	satMorning := time.Date(2027, 1, 2, 9, 0, 0, 0, loc)
	sched.startedAt = satMorning.Add(-1 * time.Hour)
	_ = st.SaveTask(ctx, domain.Task{
		ID:     "tsk_due_inbox",
		Source: domain.SourceLocal,
		Title:  "真实到期任务",
		DueAt:  "2027-01-02 23:59",
		Status: domain.StatusInbox,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:     "tsk_due_review",
		Source: domain.SourceLocal,
		Title:  "已在待验收不应提醒",
		DueAt:  "2027-01-02 23:59",
		Status: domain.StatusReview,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:     "auto_tsk_due_hidden",
		Source: domain.SourceLocal,
		Title:  "[自动] 隐藏自动化不应提醒",
		DueAt:  "2027-01-02 23:59",
		Status: domain.StatusInbox,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:        "dt_legacy_today",
		Source:    domain.SourceDingTalkDida,
		Title:     "三天前遗留的相对今天文案",
		DueAt:     "今天",
		Status:    domain.StatusInbox,
		CreatedAt: satMorning.AddDate(0, 0, -3),
	})
	if got := sched.CheckDueRemindersAt(ctx, satMorning); got != 1 {
		t.Fatalf("expected 1 due reminder (inbox fires, review/auto/legacy-old skipped), got %d", got)
	}
	if notif.sounds != 1 {
		t.Fatalf("expected 1 sound, got %d", notif.sounds)
	}
	rawAudit, rErr := os.ReadFile(filepath.Join(dir, "sound-audit.log"))
	if rErr != nil || !strings.Contains(string(rawAudit), "event=due_reminder") {
		t.Fatalf("expected sound-audit.log to record due_reminder, err=%v content=%q", rErr, string(rawAudit))
	}
}

func TestAutomationTaskCheckpointAndErrorDoNotPlaySound(t *testing.T) {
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

	const taskID1 = "auto_tsk_sound01"
	const runID1 = "run_auto_sound01"
	_ = st.SaveTask(ctx, domain.Task{
		ID:          taskID1,
		Source:      domain.SourceLocal,
		Title:       "[自动] 定时同步",
		Status:      domain.StatusRunning,
		ActiveRunID: runID1,
		StationID:   domain.StationAgy,
		StationName: "Antigravity",
	})
	const taskID2 = "auto_tsk_sound02"
	const runID2 = "run_auto_sound02"
	_ = st.SaveTask(ctx, domain.Task{
		ID:          taskID2,
		Source:      domain.SourceLocal,
		Title:       "[自动] 定时同步超时",
		Status:      domain.StatusRunning,
		ActiveRunID: runID2,
		StationID:   domain.StationAgy,
		StationName: "Antigravity",
	})

	sched.handleAgentEvent(taskID1, runID1, agents.AgentEvent{
		Kind:       agents.EventCheckpoint,
		Checkpoint: &domain.Checkpoint{Prompt: "确认继续？"},
	})
	sched.handleAgentEvent(taskID2, runID2, agents.AgentEvent{
		Kind:  agents.EventFailed,
		Error: "执行超时",
	})

	t1, _ := st.GetTask(ctx, taskID1)
	t2, _ := st.GetTask(ctx, taskID2)
	if t1 == nil || t1.Status != domain.StatusNeedsMe {
		t.Fatalf("expected taskID1 to transition to needs_me, got %+v", t1)
	}
	if t2 == nil || t2.Status != domain.StatusFailed {
		t.Fatalf("expected taskID2 to transition to failed, got %+v", t2)
	}
	if notif.sounds != 0 || len(notif.notices) != 0 {
		t.Fatalf("expected 0 direct sounds/notices for auto_tsk_* checkpoint/error, got sounds=%d notices=%d", notif.sounds, len(notif.notices))
	}
}

func TestHasFreshIncomingTaskSuppressesHistoricalCatchup(t *testing.T) {
	now := time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC)
	oldLocal := domain.Task{ID: "t_old", CreatedAt: now.Add(-6 * time.Hour)}
	// Remote historical catch-up: syncer sets CreatedAt=now, preserves remote UpdatedAt (old)
	oldRemoteCatchup := domain.Task{
		ID:              "t_remote_old",
		CreatedAt:       now,
		UpdatedAt:       now.Add(-48 * time.Hour),
		SourceCreatedAt: "2026-12-30 10:00",
	}
	// Old Yunxiao ticket freshly reassigned 5 minutes ago: UpdatedAt is fresh even though SourceCreatedAt is old
	freshReassigned := domain.Task{
		ID:              "t_reassigned",
		CreatedAt:       now,
		UpdatedAt:       now.Add(-5 * time.Minute),
		SourceCreatedAt: "2026-12-25 10:00",
	}
	// Remote task missing UpdatedAt but SourceCreatedAt is days old
	oldSourceCreatedOnly := domain.Task{
		ID:              "t_src_old",
		CreatedAt:       now,
		UpdatedAt:       now,
		SourceCreatedAt: "2026-12-30 10:00",
	}
	freshLocal := domain.Task{ID: "t_new", CreatedAt: now.Add(-5 * time.Minute)}

	if hasFreshIncomingTask([]domain.Task{oldLocal}, now) {
		t.Fatalf("expected >2h old local task to be suppressed from incoming sound")
	}
	if hasFreshIncomingTask([]domain.Task{oldRemoteCatchup}, now) {
		t.Fatalf("expected remote historical catch-up (old UpdatedAt, CreatedAt=now) to be suppressed")
	}
	if hasFreshIncomingTask([]domain.Task{oldSourceCreatedOnly}, now) {
		t.Fatalf("expected old SourceCreatedAt without fresh UpdatedAt to be suppressed")
	}
	if !hasFreshIncomingTask([]domain.Task{oldRemoteCatchup, freshReassigned}, now) {
		t.Fatalf("expected freshly reassigned old ticket (fresh UpdatedAt) to allow incoming sound")
	}
	if !hasFreshIncomingTask([]domain.Task{oldLocal, freshLocal}, now) {
		t.Fatalf("expected batch containing fresh task to allow incoming sound")
	}
}

func TestRecordSoundAuditConcurrentSafe(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &captureNotifier{}, func(string, any) {})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sched.RecordSoundAudit("test", "chime", "concurrent", strings.Repeat("x", 40))
		}(i)
	}
	wg.Wait()
	raw, err := os.ReadFile(filepath.Join(dir, "sound-audit.log"))
	if err != nil {
		t.Fatalf("read sound-audit.log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 16 {
		t.Fatalf("expected 16 audit lines, got %d", len(lines))
	}
}

func TestCommentSoundHonorsIncomingMute(t *testing.T) {
	cfg := domain.AppSettings{SoundIncoming: "none"}
	if got := soundPresetForEvent(cfg, "comment"); got != "none" {
		t.Fatalf("expected comment sound to honor SoundIncoming=none, got %q", got)
	}
	cfg.SoundIncoming = "pop"
	if got := soundPresetForEvent(cfg, "comment"); got != "chime" {
		t.Fatalf("expected comment sound to default to chime, got %q", got)
	}
}
