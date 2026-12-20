package scheduler

import (
	"context"
	"errors"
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

func TestWave13MergeTaskCommentsPreservingLocal(t *testing.T) {
	remote := []domain.TaskComment{
		{ID: "rem_1", Author: "张三", Content: "远端云效评论 1"},
	}
	existing := []domain.TaskComment{
		{ID: "rem_stale", Author: "李四", Content: "已删除的旧远端评论"},
		{ID: "dt_reply_abc", Source: "dingtalk_reply", Author: "我", Content: "钉钉回复：已处理完成"},
		{ID: "custom_id_no_prefix", Source: "dingtalk_reply", Author: "我", Content: "仅靠 Source 标记的钉钉回复"},
		{ID: "local_note_1", Author: "我", Content: "本地补充记录"},
		{ID: "dt_p_1", Author: "王五", Content: "进度更新"},
		{ID: "dt_c_1", Author: "我", Content: "完成确认"},
	}

	merged := mergeTaskCommentsPreservingLocal(remote, existing)
	gotIDs := map[string]bool{}
	for _, c := range merged {
		gotIDs[c.ID] = true
	}

	for _, want := range []string{"rem_1", "dt_reply_abc", "custom_id_no_prefix", "local_note_1", "dt_p_1", "dt_c_1"} {
		if !gotIDs[want] {
			t.Fatalf("expected merged comments to preserve %q, got %+v", want, merged)
		}
	}
	if gotIDs["rem_stale"] {
		t.Fatalf("expected stale non-local remote comment to be dropped, got %+v", merged)
	}
}

func TestWave13ExtractHeuristicDueDayAfterTomorrow(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	ref := time.Date(2026, 12, 20, 10, 0, 0, 0, loc)

	cases := []struct {
		raw  string
		want string
	}{
		{"后天 15:00 评审", "2026-12-22 15:00"},
		{"后天下午 15:00 评审", "2026-12-22 15:00"},
		{"明天 09:30 对齐接口", "2026-12-21 09:30"},
		{"今天 18:00 提交", "2026-12-20 18:00"},
		{"后天 评审", "2026-12-22"},
	}
	for _, tc := range cases {
		if got := extractHeuristicDue(tc.raw, ref); got != tc.want {
			t.Fatalf("extractHeuristicDue(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestWave13DueRemindersPersistAcrossRestartAndSleepWakeCatchUp(t *testing.T) {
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

	loc := time.FixedZone("CST", 8*3600)
	dueTime := time.Date(2026, 12, 20, 14, 30, 0, 0, loc)
	if err := st.SaveTask(ctx, domain.Task{
		ID:     "tsk_persist_remind",
		Source: domain.SourceLocal,
		Title:  "重启不重响任务",
		DueAt:  "2026-12-20 14:30",
		Status: domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Single-PC (coord == nil) fires once and persists writeback ledger key.
	notif1 := &captureNotifier{}
	sched1 := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif1, func(string, any) {})
	sched1.startedAt = dueTime.Add(-1 * time.Hour)
	if got := sched1.CheckDueRemindersAt(ctx, dueTime); got != 1 {
		t.Fatalf("expected 1 reminder on first instance, got %d", got)
	}

	// 2. Restarting with a brand-new Scheduler instance over the SAME store (coord == nil) must NOT re-fire!
	notif2 := &captureNotifier{}
	sched2 := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif2, func(string, any) {})
	sched2.startedAt = dueTime.Add(-1 * time.Hour)
	if got := sched2.CheckDueRemindersAt(ctx, dueTime.Add(3*time.Minute)); got != 0 {
		t.Fatalf("expected 0 reminders after single-PC restart (persisted writeback key), got %d", got)
	}

	// 3. Sleep/wake catch-up: cold startup must NOT widen window, but >2m jump after a prior tick catches up <=4h same-day reminders.
	if err := st.SaveTask(ctx, domain.Task{
		ID:     "tsk_sleep_catchup",
		Source: domain.SourceLocal,
		Title:  "休眠期间错过提醒",
		DueAt:  "2026-12-20 16:00",
		Status: domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask sleep: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:     "tsk_too_old_sleep",
		Source: domain.SourceLocal,
		Title:  "超过4小时不补发",
		DueAt:  "2026-12-20 12:00",
		Status: domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask too old: %v", err)
	}

	// Cold startup at 17:30 (prevCheck is zero): 16:00 is 1h30m ago -> must NOT fire.
	notifCold := &captureNotifier{}
	schedCold := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notifCold, func(string, any) {})
	schedCold.startedAt = time.Date(2026, 12, 20, 10, 0, 0, 0, loc)
	if got := schedCold.CheckDueRemindersAt(ctx, time.Date(2026, 12, 20, 17, 30, 0, 0, loc)); got != 0 {
		t.Fatalf("expected cold startup not to fire 1h30m-old reminder, got %d", got)
	}

	// Running instance ticked at 15:30, laptop slept, woke at 17:30 (2h jump > 2m):
	// 16:00 (1h30m past due, same day, <=4h) MUST fire; 12:00 (5h30m past due > 4h) must NOT fire!
	notifWake := &captureNotifier{}
	schedWake := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notifWake, func(string, any) {})
	schedWake.startedAt = time.Date(2026, 12, 20, 10, 0, 0, 0, loc)
	if got := schedWake.CheckDueRemindersAt(ctx, time.Date(2026, 12, 20, 15, 30, 0, 0, loc)); got != 0 {
		t.Fatalf("expected 0 reminders at 15:30 before sleep, got %d", got)
	}
	if got := schedWake.CheckDueRemindersAt(ctx, time.Date(2026, 12, 20, 17, 30, 0, 0, loc)); got != 1 {
		t.Fatalf("expected 1 sleep/wake catch-up reminder at 17:30, got %d", got)
	}
	if len(notifWake.notices) != 1 || !strings.Contains(notifWake.notices[0], "休眠期间错过提醒") {
		t.Fatalf("expected wake notice for 休眠期间错过提醒, got %v", notifWake.notices)
	}
}

func TestWave13CrossHostAutomationEventFailureRecordsRunAndCleanup(t *testing.T) {
	ctx := context.Background()
	coordA := newMockSyncCoord("host-A", "PC-A")
	var (
		evMu      sync.Mutex
		emittedEv []string
	)
	schedA, stA, _ := newMultiHostTestScheduler(t, coordA)
	notif := &captureNotifier{}
	schedA.notifier = notif
	schedA.onChange = func(event string, _ any) {
		evMu.Lock()
		emittedEv = append(emittedEv, event)
		evMu.Unlock()
	}

	_, _ = stA.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.DNDEnabled = false
		return nil
	})

	rule := domain.AutomationRule{
		ID:          "auto_remote_fail",
		Name:        "跨主机验收后回归",
		Enabled:     true,
		RunOnHostID: "host-B",
		Trigger: domain.AutomationTrigger{
			Kind:      "event",
			EventKind: "task_completed",
		},
		Prompt: "run regression",
	}
	if err := stA.SaveAutomation(ctx, rule); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}
	if err := stA.SaveTask(ctx, domain.Task{
		ID:          "tsk_trigger_1",
		Source:      domain.SourceLocal,
		Title:       "上游任务",
		Status:      domain.StatusDone,
		OwnerHostID: "host-A",
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	doneCh := make(chan struct{}, 1)
	schedA.SetRemoteAutomationTriggerFn(func(_ context.Context, _, _, _, _ string) error {
		defer func() {
			select {
			case doneCh <- struct{}{}:
			default:
			}
		}()
		return errors.New("peer host-B unreachable")
	})

	schedA.onTaskTerminalForAutomation(ctx, "tsk_trigger_1", "completed", "ok", "")

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for remoteAutomationTriggerFn")
	}

	// Wait briefly for the post-call DB write and emit to settle
	deadline := time.Now().Add(3 * time.Second)
	var runs []domain.AutomationRun
	for time.Now().Before(deadline) {
		runs, _ = stA.ListAutomationRuns(ctx, rule.ID, 5)
		if len(runs) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(runs) != 1 {
		t.Fatalf("expected 1 failed AutomationRun recorded, got %d", len(runs))
	}
	if runs[0].Status != "failed" || !strings.Contains(runs[0].Error, "目标主机离线或触发失败: peer host-B unreachable") {
		t.Fatalf("unexpected failed run: %+v", runs[0])
	}
	evMu.Lock()
	sawAutoChanged := false
	for _, ev := range emittedEv {
		if ev == "automation:changed" {
			sawAutoChanged = true
			break
		}
	}
	evMu.Unlock()
	if !sawAutoChanged {
		t.Fatalf("expected automation:changed event emitted on cross-host failure")
	}

	// DeleteAutomation must clean up autoRuleLaunchMu entry
	_ = getAutoRuleMutex(rule.ID)
	if err := schedA.DeleteAutomation(ctx, rule.ID); err != nil {
		t.Fatalf("DeleteAutomation: %v", err)
	}
	if _, stillExists := autoRuleLaunchMu.Load(rule.ID); stillExists {
		t.Fatalf("expected autoRuleLaunchMu entry deleted for %q", rule.ID)
	}
}

func TestWave13PruneInactiveSyncMaps(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	sched.screenEmitLocks.Store("active_1", &sync.Mutex{})
	sched.screenEmitLocks.Store("done_1", &sync.Mutex{})
	sched.relTaskModeCache.Store("active_1", "deploy")
	sched.relTaskModeCache.Store("done_1", "none")
	sched.relLastMarkerSig.Store("active_1", "sig1")
	sched.relLastMarkerSig.Store("done_1", "sig2")
	sched.relBackfilledTasks.Store("active_1", "running")
	sched.relBackfilledTasks.Store("done_1", "done")

	sched.pruneInactiveSyncMaps(map[string]bool{"active_1": true})

	for name, sm := range map[string]*sync.Map{
		"screenEmitLocks":    &sched.screenEmitLocks,
		"relTaskModeCache":   &sched.relTaskModeCache,
		"relLastMarkerSig":   &sched.relLastMarkerSig,
		"relBackfilledTasks": &sched.relBackfilledTasks,
	} {
		if _, ok := sm.Load("done_1"); ok {
			t.Fatalf("expected inactive task done_1 pruned from %s", name)
		}
		if _, ok := sm.Load("active_1"); !ok {
			t.Fatalf("expected active task active_1 retained in %s", name)
		}
	}
}

func TestWave13DingTalkVoiceLearningDMClassification(t *testing.T) {
	w := &dingTalkWorker{}
	w.rememberCIDType("cid_dm_test", "direct")
	if got := w.lookupCIDType("cid_dm_test"); got != "dm" {
		t.Fatalf("expected lookupCIDType to return \"dm\", got %q", got)
	}
}
