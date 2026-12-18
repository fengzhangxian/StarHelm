package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

func TestCronNextTimeAndAutomationCallbacks(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	base := time.Date(2026, 12, 3, 8, 45, 0, 0, loc) // Thursday 08:45
	next, err := NextCronTime("0 9 * * 1-5", base)
	if err != nil {
		t.Fatalf("NextCronTime error: %v", err)
	}
	want := time.Date(2026, 12, 3, 9, 0, 0, 0, loc).UTC()
	if !next.Equal(want) {
		t.Fatalf("expected %v, got %v", want, next)
	}

	// Step syntax
	nextStep, err := NextCronTime("*/15 * * * *", base)
	if err != nil {
		t.Fatalf("NextCronTime step error: %v", err)
	}
	if !nextStep.Equal(want) {
		t.Fatalf("expected step %v, got %v", want, nextStep)
	}

	// Invalid cron rejected
	if _, err := NextCronTime("invalid cron", base); err == nil {
		t.Fatalf("expected error on invalid cron expression")
	}

	// Store + Scheduler automation CRUD + Webhook callback delivery with HMAC signature
	var gotSig string
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-StarHelm-Signature")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"received":true}`))
	}))
	defer ts.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)

	saved, err := sched.SaveAutomation(context.Background(), domain.AutomationRule{
		Name:      "每日巡检",
		Enabled:   true,
		Trigger:   domain.AutomationTrigger{Kind: "cron", CronExpr: "0 9 * * 1-5"},
		Prompt:    "汇总昨日缺陷",
		StationID: domain.StationOrca,
		Callbacks: []domain.AutomationCallback{
			{Kind: "webhook", Enabled: true, OnStatus: "all", URL: ts.URL, Secret: "top-secret"},
		},
	})
	if err != nil {
		t.Fatalf("SaveAutomation error: %v", err)
	}
	if saved.ID == "" || saved.NextRunAt == nil {
		t.Fatalf("expected ID and NextRunAt populated, got %+v", saved)
	}

	cbRes := sched.TestAutomationCallback(context.Background(), saved.Callbacks[0])
	if !cbRes.Success || cbRes.StatusCode != 200 {
		t.Fatalf("expected webhook callback 200 OK, got %+v", cbRes)
	}
	if !strings.HasPrefix(gotSig, "sha256=") {
		t.Fatalf("expected X-StarHelm-Signature sha256 header, got %q", gotSig)
	}
	if gotBody["event"] != "starhelm.automation.completed" {
		t.Fatalf("unexpected webhook payload: %+v", gotBody)
	}
}

func TestHeuristicSmartRecommendationsGuardrails(t *testing.T) {
	inbox := []domain.Task{
		{ID: "t1", Title: "OONA-后台-活动管理-问题1", Source: domain.SourceYunxiao, SourceCategory: "缺陷"},
		{ID: "t2", Title: "OONA-后台-活动管理-问题2", Source: domain.SourceYunxiao, SourceCategory: "缺陷"},
		{ID: "t3", Title: "OONA-后台-活动管理-问题3", Source: domain.SourceYunxiao, SourceCategory: "缺陷"},
		{ID: "t4", Title: "OONA-后台-活动管理-问题4", Source: domain.SourceYunxiao, SourceCategory: "缺陷"},
		{ID: "t5", Title: "OONA-后台-活动管理-问题5", Source: domain.SourceYunxiao, SourceCategory: "缺陷"},
		{ID: "t6", Title: "OONA-后台-活动管理-问题6", Source: domain.SourceYunxiao, SourceCategory: "缺陷"},
		{ID: "t7", Title: "OONA-后台-活动管理-问题7", Source: domain.SourceYunxiao, SourceCategory: "缺陷"},
		{ID: "t_reopen", Title: "OONA-后台-通知-二次打开缺陷", Source: domain.SourceYunxiao, SourceStatus: "再次打开", SourceChanged: true},
	}
	res := buildHeuristicSmartRecommendations(inbox)
	if len(res.Groups) != 2 {
		t.Fatalf("expected 7 defects split into 2 safe batches (5 + 2), got %d groups: %+v", len(res.Groups), res.Groups)
	}
	if len(res.Groups[0].TaskIDs) != 5 || len(res.Groups[1].TaskIDs) != 2 {
		t.Fatalf("expected chunk sizes 5 and 2, got %d and %d", len(res.Groups[0].TaskIDs), len(res.Groups[1].TaskIDs))
	}
	foundReopenSolo := false
	for _, id := range res.SoloTaskIDs {
		if id == "t_reopen" {
			foundReopenSolo = true
		}
	}
	if !foundReopenSolo {
		t.Fatalf("expected reopened defect routed to soloTaskIds, got %+v", res.SoloTaskIDs)
	}
}

func TestCronEdgeCasesDSTLeapDayAndWeekdaySeven(t *testing.T) {
	// 1. Weekday ranges ending in 7 (5-7 = Fri/Sat/Sun, 0-7 = every day)
	satSet, err := ParseCronField("5-7", 0, 6, true)
	if err != nil {
		t.Fatalf("ParseCronField 5-7 failed: %v", err)
	}
	if !satSet[5] || !satSet[6] || !satSet[0] || len(satSet) != 3 {
		t.Fatalf("expected {5,6,0} for 5-7, got %+v", satSet)
	}
	allSet, err := ParseCronField("0-7", 0, 6, true)
	if err != nil {
		t.Fatalf("ParseCronField 0-7 failed: %v", err)
	}
	if len(allSet) != 7 {
		t.Fatalf("expected all 7 weekdays for 0-7, got %+v", allSet)
	}

	// 2. Leap day cron (2026 -> 2028-02-29) must not fail 2-year cap
	loc := time.FixedZone("CST", 8*3600)
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, loc)
	leapNext, err := NextCronTime("0 9 29 2 *", base)
	if err != nil {
		t.Fatalf("expected leap-day cron to succeed, got %v", err)
	}
	if leapNext.In(loc).Year() != 2028 || leapNext.In(loc).Month() != 2 || leapNext.In(loc).Day() != 29 {
		t.Fatalf("unexpected leap-day next time: %v", leapNext.In(loc))
	}

	// 3. DST fall-back must not infinite-loop
	if nyLoc, lErr := time.LoadLocation("America/New_York"); lErr == nil {
		dstBase := time.Date(2026, 11, 1, 0, 55, 0, 0, nyLoc)
		dstNext, dErr := NextCronTime("0 3 * * *", dstBase)
		if dErr != nil {
			t.Fatalf("DST NextCronTime failed: %v", dErr)
		}
		if dstNext.In(nyLoc).Hour() != 3 {
			t.Fatalf("expected 03:00 after DST fall-back, got %v", dstNext.In(nyLoc))
		}
	}
}

func TestHeuristicSmartRecommendTwoPassRollup(t *testing.T) {
	inbox := []domain.Task{
		{ID: "a1", Title: "OONA-后台-登录报错", Source: domain.SourceYunxiao, SourceCategory: "缺陷", SourceChanged: true},
		{ID: "a2", Title: "OONA-后台-导出失败", Source: domain.SourceYunxiao, SourceCategory: "缺陷"},
		{ID: "b1", Title: "【支付】退款回调超时", Source: domain.SourceYunxiao},
		{ID: "b2", Title: "【支付】对账单字段缺失", Source: domain.SourceYunxiao},
		{ID: "r1", Title: "OONA-后台-通知重复发送", Source: domain.SourceYunxiao, SourceStatus: "再次打开"},
	}
	res := buildHeuristicSmartRecommendations(inbox)
	if len(res.Groups) != 2 {
		t.Fatalf("expected 2 rolled-up groups (oona/后台 + 支付), got %d: %+v", len(res.Groups), res.Groups)
	}
	if len(res.SoloTaskIDs) != 1 || res.SoloTaskIDs[0] != "r1" {
		t.Fatalf("expected only reopened r1 in soloTaskIds, got %+v", res.SoloTaskIDs)
	}
}

func TestCloseTaskWithSubtaskStatusesHostOverrideAndCancelledDefault(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	host := domain.Task{
		ID:         "host_1",
		Source:     domain.SourceLocal,
		ExternalID: "host_1",
		Title:      "批处理主任务",
		Status:     domain.StatusReview,
		CreatedAt:  now,
		UpdatedAt:  now,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "host_1", Title: "批处理主任务", IsHost: true},
			{TaskID: "sub_2", Title: "子任务2"},
		},
	}
	sub := domain.Task{
		ID:            "sub_2",
		Source:        domain.SourceLocal,
		ExternalID:    "sub_2",
		Title:         "子任务2",
		Status:        domain.StatusArchived,
		ParentBatchID: "host_1",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.SaveTask(ctx, host); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTask(ctx, sub); err != nil {
		t.Fatal(err)
	}

	// Host overridden to 已取消, sub_2 overridden to 已修复 (must stay StatusDone even though host is StatusCancelled!)
	err = sched.CloseTaskWithSubtaskStatuses(ctx, "host_1", "逐项流转测试", false, "141230", "已取消", []string{"host_1", "sub_2"}, true, []domain.SubtaskTargetStatus{
		{TaskID: "host_1", StatusID: "141230", StatusName: "已取消"},
		{TaskID: "sub_2", StatusID: "29", StatusName: "已修复"},
	})
	if err != nil {
		t.Fatalf("CloseTaskWithSubtaskStatuses failed: %v", err)
	}
	gotHost, _ := st.GetTask(ctx, "host_1")
	gotSub, _ := st.GetTask(ctx, "sub_2")
	if gotHost.Status != domain.StatusCancelled || gotHost.SourceStatus != "已取消" {
		t.Fatalf("expected host StatusCancelled/已取消, got %s/%s", gotHost.Status, gotHost.SourceStatus)
	}
	if gotSub.Status != domain.StatusDone || gotSub.SourceStatus != "已修复" {
		t.Fatalf("expected sub_2 StatusDone/已修复, got %s/%s", gotSub.Status, gotSub.SourceStatus)
	}
}

func TestExpandAutomationPromptVars(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	rule := domain.AutomationRule{
		Name:     "周五周报汇总",
		RepoPath: `D:\mywork\starhelm`,
	}
	// Wednesday 2026-12-09 -> week range Monday 2026-12-07 ~ Sunday 2026-12-13
	wed := time.Date(2026, 12, 9, 17, 5, 0, 0, loc)
	got := expandAutomationPromptVars("规则={{rule_name}} 日期={{date}} 时间={{time}} {{weekday}} 本周={{week_range}} 仓库={{repo}}", rule, wed)
	want := "规则=周五周报汇总 日期=2026-12-09 时间=17:05 周三 本周=2026-12-07 ~ 2026-12-13 仓库=starhelm"
	if got != want {
		t.Fatalf("unexpected expanded prompt:\n got: %s\nwant: %s", got, want)
	}

	// Sunday 2026-12-13 must still belong to 2026-12-07 ~ 2026-12-13
	sun := time.Date(2026, 12, 13, 9, 0, 0, 0, loc)
	gotSun := expandAutomationPromptVars("{{weekday}}|{{week_range}}|{{repo}}", domain.AutomationRule{Name: "测试"}, sun)
	wantSun := "周日|2026-12-07 ~ 2026-12-13|未指定仓库"
	if gotSun != wantSun {
		t.Fatalf("unexpected sunday expansion:\n got: %s\nwant: %s", gotSun, wantSun)
	}
}

func TestAutomationSkipIfRunning(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	ctx := context.Background()

	saved, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:          "停滞巡检",
		Enabled:       true,
		SkipIfRunning: true,
		Trigger:       domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 15},
		Prompt:        "检查任务状态",
		StationID:     domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SaveAutomation error: %v", err)
	}
	if !saved.SkipIfRunning {
		t.Fatalf("expected SkipIfRunning persisted as true")
	}

	// Simulate an active running task + running AutomationRun
	now := time.Now().UTC()
	activeTask := domain.Task{
		ID:        "auto_tsk_active",
		Source:    domain.SourceLocal,
		Title:     "[自动] 停滞巡检",
		Status:    domain.StatusRunning,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveTask(ctx, activeTask); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
		ID:             "arun_active",
		AutomationID:   saved.ID,
		AutomationName: saved.Name,
		TriggerReason:  "interval",
		TaskID:         activeTask.ID,
		Status:         "running",
		StartedAt:      now,
	}); err != nil {
		t.Fatal(err)
	}
	past := now.Add(-1 * time.Minute)
	saved.LastStatus = "running"
	saved.NextRunAt = &past
	if err := st.SaveAutomation(ctx, saved); err != nil {
		t.Fatal(err)
	}

	sched.tickAutomations(ctx, now)
	// Give any erroneously launched goroutine a moment, though none should launch
	time.Sleep(40 * time.Millisecond)

	runs, err := st.ListAutomationRuns(ctx, saved.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("expected SkipIfRunning to suppress duplicate run, got %d runs", len(runs))
	}
	refreshed, _ := st.GetAutomation(ctx, saved.ID)
	if refreshed.NextRunAt == nil || !refreshed.NextRunAt.After(now) {
		t.Fatalf("expected NextRunAt advanced past now even when skipped, got %v", refreshed.NextRunAt)
	}

	// Once task is completed (stale running status), isAutomationCurrentlyRunning must NOT deadlock
	activeTask.Status = domain.StatusDone
	_ = st.SaveTask(ctx, activeTask)
	if sched.isAutomationCurrentlyRunning(ctx, *refreshed) {
		t.Fatalf("expected stale running status with completed task to not block future runs")
	}
}

func TestAutomationMultipleConsecutiveRunsNeverCollideOnExternalID(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	saved, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "定时同步回归测试",
		Enabled:   true,
		Prompt:    "检查并同步 {{date}}",
		StationID: domain.StationCloudAI,
		Trigger:   domain.AutomationTrigger{Kind: "cron", CronExpr: "*/30 9-21 * * 1-5"},
	})
	if err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	// Verify SaveTask defensively populates ExternalID = ID when omitted, preventing UNIQUE(source, external_id) collisions.
	for _, id := range []string{"loc_legacy_1", "loc_legacy_2"} {
		if err := st.SaveTask(ctx, domain.Task{
			ID:     id,
			Source: domain.SourceLocal,
			Title:  "空ExternalID防御测试 " + id,
			Status: domain.StatusInbox,
		}); err != nil {
			t.Fatalf("SaveTask(%s) with empty ExternalID failed: %v", id, err)
		}
		got, err := st.GetTask(ctx, id)
		if err != nil || got == nil || got.ExternalID != id {
			t.Fatalf("expected SaveTask(%s) to default ExternalID=%q, got %+v (err=%v)", id, id, got, err)
		}
	}

	seenTaskIDs := map[string]bool{}
	for i := 0; i < 3; i++ {
		run, _ := sched.RunAutomationNow(ctx, saved.ID, "cron", "")
		if run.ID == "" {
			t.Fatalf("run #%d returned empty run ID", i+1)
		}
		if run.TaskID == "" {
			t.Fatalf("run #%d failed to create task (error=%q)", i+1, run.Error)
		}
		if seenTaskIDs[run.TaskID] {
			t.Fatalf("run #%d reused duplicate taskID %q", i+1, run.TaskID)
		}
		seenTaskIDs[run.TaskID] = true
		tk, err := st.GetTask(ctx, run.TaskID)
		if err != nil || tk == nil {
			t.Fatalf("run #%d GetTask(%s): %v", i+1, run.TaskID, err)
		}
		if tk.ExternalID != tk.ID {
			t.Fatalf("run #%d expected ExternalID == ID (%q), got %q", i+1, tk.ID, tk.ExternalID)
		}
	}

	runs, err := st.ListAutomationRuns(ctx, saved.ID, 10)
	if err != nil {
		t.Fatalf("ListAutomationRuns: %v", err)
	}
	if len(runs) != 3 {
		t.Fatalf("expected 3 consecutive automation runs recorded, got %d", len(runs))
	}
}

func TestAutomationCompletedSuppressesGenericNotification(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	claudeMock := &mockRunner{id: domain.StationClaude}
	reg.Register(claudeMock)
	notif := &mockNotifier{}
	var emittedDone []string
	var emitMu sync.Mutex
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, notif, func(ev string, payload any) {
		if ev == "task:done" {
			emitMu.Lock()
			if m, ok := payload.(map[string]any); ok {
				emittedDone = append(emittedDone, fmt.Sprint(m["taskId"]))
			}
			emitMu.Unlock()
		}
	})
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: true}}
	sched.mu.Unlock()

	saved, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:       "静默完成测试",
		Enabled:    true,
		AutoAccept: true,
		Prompt:     "执行同步",
		StationID:  domain.StationClaude,
		Trigger:    domain.AutomationTrigger{Kind: "manual"},
		Callbacks: []domain.AutomationCallback{
			{ID: "cb_fail", Enabled: true, Kind: "notify", OnStatus: "failed"},
		},
	})
	if err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	run, err := sched.RunAutomationNow(ctx, saved.ID, "manual", "")
	if err != nil || run.TaskID == "" {
		t.Fatalf("RunAutomationNow failed: run=%+v err=%v", run, err)
	}

	// Wait briefly for mock session start, then emit completion
	var sess *mockSession
	for i := 0; i < 40; i++ {
		claudeMock.mu.Lock()
		sess = claudeMock.sessions[run.TaskID]
		claudeMock.mu.Unlock()
		if sess != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sess == nil {
		t.Fatalf("expected mock session started for %s", run.TaskID)
	}
	sess.emit(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "同步完成，无变更"})

	// Wait for async onTaskTerminalForAutomation completion
	var completed bool
	for i := 0; i < 40; i++ {
		if r, _ := st.GetAutomationRunByTask(ctx, run.TaskID); r != nil && r.Status == "completed" {
			completed = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !completed {
		t.Fatalf("expected automation run to reach completed status")
	}

	notif.mu.Lock()
	gotNotifs := append([]string(nil), notif.notifs...)
	gotSounds := append([]string(nil), notif.sounds...)
	notif.mu.Unlock()
	if len(gotNotifs) != 0 || len(gotSounds) != 0 {
		t.Fatalf("expected zero desktop notifications/sounds for completed automation task, got notifs=%v sounds=%v", gotNotifs, gotSounds)
	}
	emitMu.Lock()
	gotDone := append([]string(nil), emittedDone...)
	emitMu.Unlock()
	if len(gotDone) != 0 {
		t.Fatalf("expected zero task:done push events for completed automation task, got %v", gotDone)
	}
}

func TestAutomationRunDeleteClearAndRetentionPrune(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	rule, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:          "保留策略测试",
		Enabled:       true,
		Prompt:        "定时检查",
		StationID:     domain.StationCloudAI,
		Trigger:       domain.AutomationTrigger{Kind: "manual"},
		MaxRetainRuns: 3,
		MaxRetainDays: 7,
	})
	if err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	now := time.Now().UTC()
	seedRun := func(id, taskID, status string, ageHours int) {
		stAt := now.Add(-time.Duration(ageHours) * time.Hour)
		if taskID != "" {
			tkStatus := domain.StatusDone
			if status == "running" {
				tkStatus = domain.StatusRunning
			}
			_ = st.SaveTask(ctx, domain.Task{
				ID: taskID, ExternalID: taskID, Source: domain.SourceLocal,
				Title: "[自动] " + id, Status: tkStatus, CreatedAt: stAt, UpdatedAt: stAt,
			})
		}
		if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
			ID: id, AutomationID: rule.ID, AutomationName: rule.Name,
			TriggerReason: "cron", TaskID: taskID, Status: status, StartedAt: stAt,
		}); err != nil {
			t.Fatalf("SaveAutomationRun(%s): %v", id, err)
		}
	}

	// Seed 1 active running + 5 finished runs (including 1 older than 7 days)
	seedRun("arun_running", "auto_tsk_run", "running", 0)
	seedRun("arun_1", "auto_tsk_1", "completed", 1)
	seedRun("arun_2", "auto_tsk_2", "completed", 2)
	seedRun("arun_3", "auto_tsk_3", "failed", 3)
	seedRun("arun_4", "auto_tsk_4", "completed", 4)
	seedRun("arun_old", "auto_tsk_old", "completed", 24*10)

	// Re-saving rule with MaxRetainRuns=3, MaxRetainDays=7 must immediately prune arun_4 & arun_old, keeping running + newest 3 finished
	if _, err := sched.SaveAutomation(ctx, rule); err != nil {
		t.Fatalf("SaveAutomation prune: %v", err)
	}
	runs, _ := sched.ListAutomationRuns(ctx, rule.ID, 20)
	if len(runs) != 4 {
		t.Fatalf("expected 4 runs (1 running + 3 retained finished), got %d: %+v", len(runs), runs)
	}
	if tk, _ := st.GetTask(ctx, "auto_tsk_old"); tk != nil {
		t.Fatalf("expected pruned old automation task auto_tsk_old to be cleaned up")
	}
	if tk, _ := st.GetTask(ctx, "auto_tsk_run"); tk == nil {
		t.Fatalf("expected active running automation task auto_tsk_run to be preserved")
	}

	// Delete a single run
	if err := sched.DeleteAutomationRun(ctx, "arun_3"); err != nil {
		t.Fatalf("DeleteAutomationRun: %v", err)
	}
	runs, _ = sched.ListAutomationRuns(ctx, rule.ID, 20)
	if len(runs) != 3 {
		t.Fatalf("expected 3 runs after single delete, got %d", len(runs))
	}
	if tk, _ := st.GetTask(ctx, "auto_tsk_3"); tk != nil {
		t.Fatalf("expected deleted run task auto_tsk_3 to be cleaned up")
	}

	// Clear remaining non-running runs for this rule; running run must remain untouched
	cleared, err := sched.ClearAutomationRuns(ctx, rule.ID)
	if err != nil {
		t.Fatalf("ClearAutomationRuns: %v", err)
	}
	if cleared != 2 {
		t.Fatalf("expected 2 finished runs cleared, got %d", cleared)
	}
	runs, _ = sched.ListAutomationRuns(ctx, rule.ID, 20)
	if len(runs) != 1 || runs[0].ID != "arun_running" {
		t.Fatalf("expected only active running run left after clear, got %+v", runs)
	}
}

func TestAutomationPausedSelfHealAndRestartLifecycle(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	ctx := context.Background()

	rule, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:          "定时对账",
		Enabled:       true,
		SkipIfRunning: true,
		Trigger:       domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
		Prompt:        "对账",
		StationID:     domain.StationAgy,
	})
	if err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	now := time.Now().UTC()
	// 1) Simulate an existing DB with an old stuck StatusPaused automation task + stale running AutomationRun
	//    AND a newer completed run, with rule.LastStatus stuck on "running".
	pausedAuto := domain.Task{
		ID:         "auto_tsk_stuck",
		ExternalID: "auto_tsk_stuck",
		Source:     domain.SourceLocal,
		Title:      "[自动] 定时对账",
		Status:     domain.StatusPaused,
		Phase:      "重启待续接",
		StationID:  domain.StationAgy,
		Detachable: true,
		SessionID:  "sess-old-auto",
		CreatedAt:  now.Add(-2 * time.Hour),
		UpdatedAt:  now.Add(-2 * time.Hour),
	}
	if err := st.SaveTask(ctx, pausedAuto); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
		ID: "arun_stuck", AutomationID: rule.ID, AutomationName: rule.Name,
		TriggerReason: "cron", TaskID: pausedAuto.ID, Status: "running",
		StartedAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	doneAt := now.Add(-30 * time.Minute)
	if err := st.SaveTask(ctx, domain.Task{
		ID: "auto_tsk_ok", ExternalID: "auto_tsk_ok", Source: domain.SourceLocal,
		Title: "[自动] 定时对账", Status: domain.StatusDone, CreatedAt: now.Add(-35 * time.Minute), UpdatedAt: doneAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
		ID: "arun_ok", AutomationID: rule.ID, AutomationName: rule.Name,
		TriggerReason: "cron", TaskID: "auto_tsk_ok", Status: "completed",
		StartedAt: now.Add(-35 * time.Minute), FinishedAt: &doneAt,
	}); err != nil {
		t.Fatal(err)
	}
	rule.LastStatus = "running"
	if err := st.SaveAutomation(ctx, rule); err != nil {
		t.Fatal(err)
	}

	// Even before reconciliation, a paused task must NOT block SkipIfRunning.
	if sched.isAutomationCurrentlyRunning(ctx, rule) {
		t.Fatalf("expected paused/completed runs not to report isAutomationCurrentlyRunning=true")
	}

	// 2) Also seed a running detachable CLI automation task + a normal interactive detachable CLI task to verify RecoverOnStartup.
	if err := st.SaveTask(ctx, domain.Task{
		ID: "auto_tsk_boot", ExternalID: "auto_tsk_boot", Source: domain.SourceLocal,
		Title: "[自动] 重启时运行中", Status: domain.StatusRunning, StationID: domain.StationAgy,
		Detachable: true, SessionID: "sess-boot-auto", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID: "tsk_human_boot", ExternalID: "tsk_human_boot", Source: domain.SourceLocal,
		Title: "人工任务", Status: domain.StatusRunning, StationID: domain.StationClaude,
		Detachable: true, SessionID: "sess-boot-human", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	sched.RecoverOnStartup(ctx)
	sched.reconcileOrphanedAutomationRuns(ctx)

	gotStuck, err := st.GetTask(ctx, "auto_tsk_stuck")
	if err != nil || gotStuck == nil {
		t.Fatalf("GetTask(auto_tsk_stuck): %v", err)
	}
	if gotStuck.Status != domain.StatusFailed || gotStuck.Phase != "重启已中断" {
		t.Fatalf("expected stuck paused automation task healed to failed/重启已中断, got %s/%s", gotStuck.Status, gotStuck.Phase)
	}
	gotBootAuto, _ := st.GetTask(ctx, "auto_tsk_boot")
	if gotBootAuto == nil || gotBootAuto.Status != domain.StatusFailed || gotBootAuto.Phase != "重启已中断" {
		t.Fatalf("expected RecoverOnStartup to fail auto_tsk_boot cleanly instead of pausing, got %+v", gotBootAuto)
	}
	gotHuman, _ := st.GetTask(ctx, "tsk_human_boot")
	if gotHuman == nil || gotHuman.Status != domain.StatusPaused || gotHuman.Phase != "重启待续接" {
		t.Fatalf("expected RecoverOnStartup to keep normal human task paused/重启待续接, got %+v", gotHuman)
	}
	gotRule, _ := st.GetAutomation(ctx, rule.ID)
	if gotRule == nil || gotRule.LastStatus != "completed" {
		t.Fatalf("expected rule LastStatus synced to completed after reconciling stale run, got %+v", gotRule)
	}
	runsAfter, _ := st.ListAutomationRuns(ctx, rule.ID, 10)
	for _, r := range runsAfter {
		if r.ID == "arun_stuck" && r.Status != "failed" {
			t.Fatalf("expected stale run arun_stuck reconciled to failed, got %s", r.Status)
		}
	}

	// 3) Edge case: rule whose ONLY run is stale "running" with a missing/deleted task must NEVER stay LastStatus="running".
	rule2, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "单次僵尸校验",
		Enabled:   true,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
		Prompt:    "check",
		StationID: domain.StationAgy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
		ID: "arun_only_stale", AutomationID: rule2.ID, AutomationName: rule2.Name,
		TriggerReason: "cron", TaskID: "auto_tsk_deleted", Status: "running", StartedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	rule2.LastStatus = "running"
	_ = st.SaveAutomation(ctx, rule2)
	sched.syncAutomationLastStatus(ctx, rule2.ID)
	gotRule2, _ := st.GetAutomation(ctx, rule2.ID)
	if gotRule2 == nil || gotRule2.LastStatus == "running" {
		t.Fatalf("expected syncAutomationLastStatus never to keep stale running status, got %+v", gotRule2)
	}
}

func TestRedispatchExtraNotesReplaceAndDedup(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Configure a ready cloud_ai station via settings + fake probe cache so Dispatch succeeds in queuing.
	cfg, _ := st.LoadSettings(context.Background())
	cfg.CloudAIBaseURL = "https://example.com/v1"
	cfg.CloudAIAPIKey = "sk-test"
	cfg.CloudAIModel = "gpt-test"
	cfg.MaxConcurrency = 1
	_ = st.SaveSettings(context.Background(), cfg)

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	sched.stations = []domain.StationProbe{{ID: domain.StationCloudAI, Name: "Cloud AI", Ready: true}}
	ctx := context.Background()
	now := time.Now().UTC()
	// Occupy concurrency slot so Dispatch stays in StatusQueued without starting external network calls.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "tsk_blocker", ExternalID: "tsk_blocker", Source: domain.SourceLocal,
		Title: "占用槽位", Status: domain.StatusRunning, StationID: domain.StationCloudAI,
		CreatedAt: now, UpdatedAt: now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "tsk_retry", ExternalID: "tsk_retry", Source: domain.SourceLocal,
		Title: "失败重试任务", Status: domain.StatusFailed, StationID: domain.StationCloudAI,
		ExtraNotes: "先检查所有漏洞是否都能无副作用修复", CreatedAt: now, UpdatedAt: now,
	})

	// 1. Re-dispatch with identical prefilled note + ReplaceExtraNotes=true: must NOT duplicate note or step.
	got, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:           []string{"tsk_retry"},
		StationID:         domain.StationCloudAI,
		Strategy:          "single",
		ExtraNotes:        "先检查所有漏洞是否都能无副作用修复",
		ReplaceExtraNotes: true,
	})
	if err != nil {
		t.Fatalf("Dispatch(same note): %v", err)
	}
	if got.ExtraNotes != "先检查所有漏洞是否都能无副作用修复" {
		t.Fatalf("expected ExtraNotes unchanged without duplication, got %q", got.ExtraNotes)
	}
	if len(got.Steps) != 0 {
		t.Fatalf("expected no duplicate preflight step when ExtraNotes unchanged, got %d steps", len(got.Steps))
	}

	// Mark failed again, then edit ExtraNotes with ReplaceExtraNotes=true: must replace cleanly (not append old+new).
	_, _ = st.UpdateTask(ctx, "tsk_retry", func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusFailed
		return true, nil
	})
	got2, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:           []string{"tsk_retry"},
		StationID:         domain.StationCloudAI,
		Strategy:          "single",
		ExtraNotes:        "只修复高危漏洞并输出清单",
		ReplaceExtraNotes: true,
	})
	if err != nil {
		t.Fatalf("Dispatch(edited note): %v", err)
	}
	if got2.ExtraNotes != "只修复高危漏洞并输出清单" {
		t.Fatalf("expected ExtraNotes replaced cleanly, got %q", got2.ExtraNotes)
	}
	if len(got2.Steps) != 1 {
		t.Fatalf("expected 1 preflight step for edited ExtraNotes, got %d", len(got2.Steps))
	}

	// Mark failed again, then clear ExtraNotes with ReplaceExtraNotes=true: must clear to empty.
	_, _ = st.UpdateTask(ctx, "tsk_retry", func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusFailed
		return true, nil
	})
	got3, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:           []string{"tsk_retry"},
		StationID:         domain.StationCloudAI,
		Strategy:          "single",
		ExtraNotes:        "",
		ReplaceExtraNotes: true,
	})
	if err != nil {
		t.Fatalf("Dispatch(clear note): %v", err)
	}
	if got3.ExtraNotes != "" {
		t.Fatalf("expected ExtraNotes cleared cleanly, got %q", got3.ExtraNotes)
	}
}
