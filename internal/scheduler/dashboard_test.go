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

func TestGetDashboardStatsAggregation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)

	// Fixed local anchor: 2026-11-29 14:00 local
	loc := time.Local
	now := time.Date(2026, 11, 29, 14, 0, 0, 0, loc)
	todayDoneAt := time.Date(2026, 11, 29, 10, 30, 0, 0, loc)
	yestDoneAt := time.Date(2026, 11, 28, 16, 15, 0, 0, loc)
	startedActive := now.Add(-120 * time.Second)

	seed := []domain.Task{
		{
			ID: "t_done_today", Source: domain.SourceYunxiao, ExternalID: "yx1", SourceLabel: "云效",
			SourceChannel: "APP & Darwin", SourceRequester: "李婷婷",
			Title: "今天完成的云效单", Status: domain.StatusDone, WritebackStatus: domain.WritebackPending,
			StationID: domain.StationOrca, StationName: "Orca",
			ElapsedSec: 300, Summary: "已完成修复并验证通过",
			CreatedAt: todayDoneAt.Add(-time.Hour), CompletedAt: &todayDoneAt,
		},
		{
			ID: "t_done_yest", Source: domain.SourceDida, ExternalID: "dd1", SourceLabel: "滴答清单",
			SourceChannel: "OONA", SourceRequester: "张工",
			Title: "昨天完成的滴答单", Status: domain.StatusDone, WritebackStatus: domain.WritebackSucceeded,
			StationID: domain.StationT3Code, StationName: "T3 Code",
			ElapsedSec: 180, Summary: "已输出方案",
			CreatedAt: yestDoneAt.Add(-time.Hour), CompletedAt: &yestDoneAt,
		},
		{
			ID: "t_running", Source: domain.SourceLocal, ExternalID: "l1", SourceLabel: "本地任务",
			RepoLabel: "starhelm",
			Title: "正在运行中的任务", Status: domain.StatusRunning,
			StationID: domain.StationOrca, StationName: "Orca",
			ElapsedSec: 60, StartedAt: &startedActive,
			CreatedAt: now.Add(-10 * time.Minute),
		},
		{
			ID: "t_inbox_overdue", Source: domain.SourceDingTalkDida, ExternalID: "dt1", SourceLabel: "钉钉消息",
			SourceChannel: "OONA", SourceRequester: "李婷婷", Priority: 5,
			Title: "逾期未处理待办", Status: domain.StatusInbox,
			DueAt: "2026-11-27", CreatedAt: now.AddDate(0, 0, -2),
		},
		{
			// Archived merged subtask must NOT be double-counted
			ID: "t_sub_arch", Source: domain.SourceLocal, ExternalID: "sub1",
			Title: "已合并子任务", Status: domain.StatusArchived, ParentBatchID: "batch_1",
			CreatedAt: now,
		},
	}
	for _, tk := range seed {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	stats, err := sched.getDashboardStatsAt(ctx, 7, now)
	if err != nil {
		t.Fatalf("getDashboardStatsAt: %v", err)
	}
	if stats.Days != 7 || len(stats.Daily) != 7 {
		t.Fatalf("expected 7 daily buckets, got days=%d len=%d", stats.Days, len(stats.Daily))
	}
	if stats.TotalTasks != 4 {
		t.Fatalf("expected TotalTasks=4 (excluding archived merged child), got %d", stats.TotalTasks)
	}
	if stats.TodayCompleted != 1 || stats.YesterdayCompleted != 1 || stats.RangeCompleted != 2 {
		t.Fatalf("unexpected completion counts: today=%d yest=%d range=%d", stats.TodayCompleted, stats.YesterdayCompleted, stats.RangeCompleted)
	}
	if stats.InboxCount != 1 || stats.OverdueCount != 1 || stats.RunningCount != 1 {
		t.Fatalf("unexpected backlog/active counts: inbox=%d overdue=%d running=%d", stats.InboxCount, stats.OverdueCount, stats.RunningCount)
	}
	if stats.PendingWritebackCount != 1 {
		t.Fatalf("expected PendingWritebackCount=1 (t_done_today), got %d", stats.PendingWritebackCount)
	}
	if stats.AvgInboxWaitSec <= 0 {
		t.Fatalf("expected AvgInboxWaitSec > 0 for 2-day-old inbox task, got %d", stats.AvgInboxWaitSec)
	}
	if stats.NetCleared != stats.RangeCompleted-stats.RangeCreated {
		t.Fatalf("unexpected NetCleared=%d vs %d-%d", stats.NetCleared, stats.RangeCompleted, stats.RangeCreated)
	}
	if len(stats.FocusItems) != 1 || stats.FocusItems[0].ID != "t_inbox_overdue" || !stats.FocusItems[0].CanQuickRun {
		t.Fatalf("unexpected FocusItems: %+v", stats.FocusItems)
	}
	if len(stats.ByProject) < 2 || stats.ByProject[0].Name != "OONA" || stats.ByProject[0].Open != 1 {
		t.Fatalf("unexpected ByProject ranking: %+v", stats.ByProject)
	}
	if len(stats.ByRequester) != 2 || stats.ByRequester[0].Name != "李婷婷" || stats.ByRequester[0].Total != 2 {
		t.Fatalf("unexpected ByRequester ranking: %+v", stats.ByRequester)
	}
	if len(stats.WeeklyDone) != 2 || len(stats.WeeklyActive) != 1 {
		t.Fatalf("unexpected WeeklyDone=%d WeeklyActive=%d", len(stats.WeeklyDone), len(stats.WeeklyActive))
	}
	// Today elapsed = 300 (today done) + 60 + 120 (live running) = 480s
	if stats.TodayElapsedSec != 480 {
		t.Fatalf("expected TodayElapsedSec=480, got %d", stats.TodayElapsedSec)
	}
	if len(stats.TodayDone) != 1 || stats.TodayDone[0].ID != "t_done_today" || stats.TodayDone[0].CompletedAt != "10:30" {
		t.Fatalf("unexpected TodayDone: %+v", stats.TodayDone)
	}
	if len(stats.ByStation) != 2 || stats.ByStation[0].StationID != "orca" || stats.ByStation[0].Dispatched != 2 {
		t.Fatalf("unexpected ByStation: %+v", stats.ByStation)
	}
	if len(stats.BySource) != 4 {
		t.Fatalf("expected 4 source stats, got %+v", stats.BySource)
	}
	// Range elapsed = 300 (today done) + 180 (yest done) + 180 (running) = 660s across 3 timed tasks -> avg = 220s
	if stats.RangeElapsedSec != 660 || stats.AvgElapsedSec != 220 {
		t.Fatalf("expected RangeElapsedSec=660 AvgElapsedSec=220, got range=%d avg=%d", stats.RangeElapsedSec, stats.AvgElapsedSec)
	}
	// Verify last daily bucket corresponds to 2026-11-29
	lastDay := stats.Daily[len(stats.Daily)-1]
	if lastDay.Date != "2026-11-29" || lastDay.Completed != 1 || lastDay.Created != 2 {
		t.Fatalf("unexpected today daily bucket: %+v", lastDay)
	}

	// Verify overdue classification precision at 2026-11-29 14:00 local
	todayStart := time.Date(2026, 11, 29, 0, 0, 0, 0, loc)
	if isTaskDueOverdue("今日 18:00", now, todayStart, loc) {
		t.Fatalf("今日 18:00 must NOT be overdue at 14:00")
	}
	if !isTaskDueOverdue("今日 10:00", now, todayStart, loc) {
		t.Fatalf("今日 10:00 MUST be overdue at 14:00")
	}
	if isTaskDueOverdue("2026-11-29 23:59", now, todayStart, loc) {
		t.Fatalf("2026-11-29 23:59 must NOT be overdue at 14:00")
	}
	if isTaskDueOverdue("今日", now, todayStart, loc) {
		t.Fatalf("bare 今日 must NOT be overdue")
	}
	if !isTaskDueOverdue("昨日 18:00", now, todayStart, loc) {
		t.Fatalf("昨日 18:00 MUST be overdue")
	}
	if isTaskDueOverdue("12-05", time.Date(2026, 12, 3, 15, 0, 0, 0, loc), time.Date(2026, 12, 3, 0, 0, 0, 0, loc), loc) {
		t.Fatalf("12-05 must NOT be overdue on 2026-12-03")
	}
	if isTaskDueOverdue("01-05", time.Date(2026, 12, 28, 15, 0, 0, 0, loc), time.Date(2026, 12, 28, 0, 0, 0, 0, loc), loc) {
		t.Fatalf("01-05 on 2026-12-28 must be treated as next year (NOT overdue)")
	}
	if !isTaskDueOverdue("12-28", time.Date(2027, 1, 3, 15, 0, 0, 0, loc), time.Date(2027, 1, 3, 0, 0, 0, 0, loc), loc) {
		t.Fatalf("12-28 on 2027-01-03 must be treated as last year (overdue)")
	}
}
