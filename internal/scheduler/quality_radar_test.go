package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func qrTestNewScheduler(t *testing.T) (*Scheduler, *store.Store, *[]string) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var events []string
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, func(ev string, _ any) {
		events = append(events, ev)
	})
	return sched, st, &events
}

func TestQualityLessonsCRUDAndMatching(t *testing.T) {
	ctx := context.Background()
	sched, _, events := qrTestNewScheduler(t)

	// Empty initially
	initial, err := sched.ListQualityLessons(ctx)
	if err != nil {
		t.Fatalf("ListQualityLessons: %v", err)
	}
	if len(initial) != 0 {
		t.Fatalf("expected 0 initial lessons, got %d", len(initial))
	}

	// Create 3 lessons: project-specific, repo-specific, global, plus 1 disabled
	l1, err := sched.SaveQualityLesson(ctx, domain.QualityLesson{
		Project:       "OONA",
		Title:         "空值防御校验",
		Rule:          "访问嵌套字段前先判空",
		EvidenceCount: 3,
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveQualityLesson l1: %v", err)
	}
	if !strings.HasPrefix(l1.ID, "ql_") || l1.CreatedAt.IsZero() || l1.UpdatedAt.IsZero() {
		t.Fatalf("unexpected generated lesson metadata: %+v", l1)
	}

	l2, err := sched.SaveQualityLesson(ctx, domain.QualityLesson{
		Repo:          "starhelm",
		Title:         "交付前补齐回归测试",
		Rule:          "提交前必须跑受影响包单测",
		EvidenceCount: 2,
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveQualityLesson l2: %v", err)
	}

	l3, err := sched.SaveQualityLesson(ctx, domain.QualityLesson{
		Title:         "全局配置核对规则",
		Rule:          "禁止在业务代码硬编码环境值",
		EvidenceCount: 1,
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("SaveQualityLesson l3: %v", err)
	}

	lDisabled, err := sched.SaveQualityLesson(ctx, domain.QualityLesson{
		Project:       "OONA",
		Title:         "已禁用的规则",
		Rule:          "不应被匹配返回",
		EvidenceCount: 10,
		Enabled:       false,
	})
	if err != nil {
		t.Fatalf("SaveQualityLesson lDisabled: %v", err)
	}

	// Upsert l1 with updated rule, keeping CreatedAt
	l1.Rule = "所有接口入参与上游返回均需判空"
	l1Upd, err := sched.SaveQualityLesson(ctx, l1)
	if err != nil {
		t.Fatalf("SaveQualityLesson upsert: %v", err)
	}
	if l1Upd.ID != l1.ID || l1Upd.Rule != "所有接口入参与上游返回均需判空" {
		t.Fatalf("upsert failed: %+v", l1Upd)
	}

	// Verify state:changed emitted
	hasStateChanged := false
	for _, ev := range *events {
		if ev == "state:changed" {
			hasStateChanged = true
			break
		}
	}
	if !hasStateChanged {
		t.Fatalf("expected state:changed event to be emitted")
	}

	// MatchingLessonsForTask should match project (OONA), repo (starhelm), and global, excluding disabled
	matched := sched.MatchingLessonsForTask(ctx, domain.Task{
		ID:            "t1",
		Title:         "修复 OONA 空值崩溃",
		SourceProject: "OONA",
		RepoPath:      `D:\mywork\starhelm`,
		RepoLabel:     "starhelm / worktree",
	})
	if len(matched) != 3 {
		t.Fatalf("expected 3 matched lessons, got %d: %+v", len(matched), matched)
	}
	for _, m := range matched {
		if m.ID == lDisabled.ID {
			t.Fatalf("disabled lesson should never be returned")
		}
	}
	// Specific matches (OONA / starhelm) must outrank global rule l3
	if matched[len(matched)-1].ID != l3.ID {
		t.Fatalf("expected global lesson %s last, got order: %s, %s, %s", l3.ID, matched[0].ID, matched[1].ID, matched[2].ID)
	}

	// Delete l2 and confirm persistence
	if err := sched.DeleteQualityLesson(ctx, l2.ID); err != nil {
		t.Fatalf("DeleteQualityLesson: %v", err)
	}
	afterDel, err := sched.ListQualityLessons(ctx)
	if err != nil {
		t.Fatalf("ListQualityLessons after delete: %v", err)
	}
	if len(afterDel) != 3 {
		t.Fatalf("expected 3 remaining lessons after delete, got %d", len(afterDel))
	}
	for _, l := range afterDel {
		if l.ID == l2.ID {
			t.Fatalf("deleted lesson %s still present", l2.ID)
		}
	}
}

func TestQualityAnalyzeReworkLessonsDeterministicAndDedup(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := qrTestNewScheduler(t)
	now := time.Now().UTC()

	seed := []domain.Task{
		{
			ID:            "rw_1",
			Source:        domain.SourceYunxiao,
			ExternalID:    "YX-101",
			SourceProject: "OONA",
			RepoLabel:     "bffoona",
			Title:         "用户资料页空指针异常",
			Status:        domain.StatusDone,
			ReworkCount:   2,
			ReworkHistory: []domain.ReworkRecord{
				{ID: "r1", Reason: "未判空导致空值报错，且漏测边界场景", HappenedAt: now.Add(-24 * time.Hour)},
			},
			CreatedAt: now.Add(-48 * time.Hour),
		},
		{
			ID:            "rw_2",
			Source:        domain.SourceYunxiao,
			ExternalID:    "YX-102",
			SourceProject: "OONA",
			RepoLabel:     "bffoona",
			Title:         "订单回调重复消费修复",
			Status:        domain.StatusReview,
			SourceEvents: []domain.SourceNoticeEvent{
				{ID: "e1", Kind: "reopened", Message: "测试打回：回调未做幂等去重导致重复入账", CreatedAt: now.Add(-12 * time.Hour)},
			},
			CreatedAt: now.Add(-36 * time.Hour),
		},
		{
			ID:            "rw_clean",
			Source:        domain.SourceLocal,
			ExternalID:    "L-1",
			SourceProject: "CleanProj",
			Title:         "一次通过的正常任务",
			Status:        domain.StatusDone,
			CreatedAt:     now.Add(-10 * time.Hour),
		},
	}
	for _, tk := range seed {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	lessons1, engine1, err := sched.AnalyzeReworkLessons(ctx, false)
	if err != nil {
		t.Fatalf("AnalyzeReworkLessons first run: %v", err)
	}
	if engine1 == "" {
		t.Fatalf("expected non-empty engine label")
	}
	if len(lessons1) < 2 {
		t.Fatalf("expected >= 2 distilled lessons from rework + reopened tasks, got %d: %+v", len(lessons1), lessons1)
	}

	// Verify both rw_1 and rw_2 contributed to distilled lessons
	seenTask := map[string]bool{}
	for _, l := range lessons1 {
		if l.Project != "OONA" {
			t.Fatalf("expected project OONA, got %q", l.Project)
		}
		for _, sid := range l.SourceTaskIDs {
			seenTask[sid] = true
		}
	}
	if !seenTask["rw_1"] || !seenTask["rw_2"] {
		t.Fatalf("expected both rw_1 and rw_2 in SourceTaskIDs, got %+v", seenTask)
	}

	// Second run must deduplicate cleanly without duplicating lessons or source task IDs
	lessons2, _, err := sched.AnalyzeReworkLessons(ctx, false)
	if err != nil {
		t.Fatalf("AnalyzeReworkLessons second run: %v", err)
	}
	if len(lessons2) != len(lessons1) {
		t.Fatalf("expected dedup to keep %d lessons, got %d", len(lessons1), len(lessons2))
	}
}

func TestQualityRadarStatsAccuracy(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := qrTestNewScheduler(t)

	now := time.Now().UTC()
	d2 := now.Add(-2 * 24 * time.Hour)
	d3 := now.Add(-3 * 24 * time.Hour)
	d5 := now.Add(-5 * 24 * time.Hour)
	d45 := now.Add(-45 * 24 * time.Hour)

	seed := []domain.Task{
		{
			// Delivered cleanly in window (first-pass #1)
			ID: "q_pass_1", Source: domain.SourceYunxiao, ExternalID: "QR-1", SourceProject: "Alpha",
			Title: "Alpha 正常交付 1", Status: domain.StatusDone,
			CheckpointWaitSec: 120, CompletedAt: &d2, CreatedAt: d3,
		},
		{
			// Delivered cleanly in review (first-pass #2)
			ID: "q_pass_2", Source: domain.SourceYunxiao, ExternalID: "QR-2", SourceProject: "Beta",
			Title: "Beta 正常交付 2", Status: domain.StatusReview,
			CheckpointWaitSec: 60, CompletedAt: &d3, CreatedAt: d5,
		},
		{
			// Delivered but reworked twice (not first-pass)
			ID: "q_rework_1", Source: domain.SourceYunxiao, ExternalID: "QR-3", SourceProject: "Alpha",
			Title: "Alpha 返工任务", Status: domain.StatusDone,
			ReworkCount: 2,
			ReworkHistory: []domain.ReworkRecord{
				{ID: "rr1", Reason: "样式截断", HappenedAt: d3},
				{ID: "rr2", Reason: "空值异常", HappenedAt: d2},
			},
			CheckpointWaitSec: 0, CompletedAt: &d2, CreatedAt: d5,
		},
		{
			// Active running task reworked once (not delivered yet, still counted in TotalReworkTasks/Events)
			ID: "q_rework_active", Source: domain.SourceDida, ExternalID: "QR-4", SourceProject: "Gamma",
			Title: "Gamma 进行中返工", Status: domain.StatusRunning,
			ReworkCount: 1,
			ReworkHistory: []domain.ReworkRecord{
				{ID: "rr3", Reason: "接口字段兼容问题", HappenedAt: now.Add(-4 * time.Hour)},
			},
			CreatedAt: d3,
		},
		{
			// Outside 30-day window: must NOT be counted
			ID: "q_old", Source: domain.SourceYunxiao, ExternalID: "QR-5", SourceProject: "OldProj",
			Title: "45天前旧交付", Status: domain.StatusArchived,
			ReworkCount: 3,
			ReworkHistory: []domain.ReworkRecord{
				{ID: "rr_old", Reason: "历史问题", HappenedAt: d45},
			},
			CompletedAt: &d45, CreatedAt: d45,
		},
	}

	for _, tk := range seed {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	// Persist one lesson to ensure GetQualityRadar includes it
	if _, err := sched.SaveQualityLesson(ctx, domain.QualityLesson{
		Project: "Alpha", Title: "提交前检查空值", Rule: "判空后访问", Enabled: true,
	}); err != nil {
		t.Fatalf("SaveQualityLesson: %v", err)
	}

	radar, err := sched.GetQualityRadar(ctx, 30)
	if err != nil {
		t.Fatalf("GetQualityRadar: %v", err)
	}
	if radar.Days != 30 {
		t.Fatalf("expected days=30, got %d", radar.Days)
	}
	// Delivered in window: q_pass_1, q_pass_2, q_rework_1 => 3
	if radar.TotalDelivered != 3 {
		t.Fatalf("expected TotalDelivered=3, got %d", radar.TotalDelivered)
	}
	// FirstPassCount: 2 / 3 => 66.7%
	if radar.FirstPassCount != 2 || radar.FirstPassRate != 66.7 {
		t.Fatalf("expected FirstPassCount=2 FirstPassRate=66.7, got %d / %.1f", radar.FirstPassCount, radar.FirstPassRate)
	}
	// Rework tasks: q_rework_1 (2 events) + q_rework_active (1 event) => 2 tasks, 3 events
	if radar.TotalReworkTasks != 2 || radar.TotalReworkEvents != 3 {
		t.Fatalf("expected TotalReworkTasks=2 TotalReworkEvents=3, got %d / %d", radar.TotalReworkTasks, radar.TotalReworkEvents)
	}
	// AvgCheckpointWaitSec across tasks with >0: (120 + 60) / 2 = 90
	if radar.AvgCheckpointWaitSec != 90 {
		t.Fatalf("expected AvgCheckpointWaitSec=90, got %d", radar.AvgCheckpointWaitSec)
	}
	// TopReworkProjects: Alpha (2 rework events) must rank #1
	if len(radar.TopReworkProjects) < 2 || radar.TopReworkProjects[0].Name != "Alpha" || radar.TopReworkProjects[0].ReworkEvents != 2 {
		t.Fatalf("unexpected TopReworkProjects: %+v", radar.TopReworkProjects)
	}
	// RecentReworks: newest first => q_rework_active (4h ago) before q_rework_1 (2d ago)
	if len(radar.RecentReworks) != 2 || radar.RecentReworks[0].TaskID != "q_rework_active" || radar.RecentReworks[1].LatestReason != "空值异常" {
		t.Fatalf("unexpected RecentReworks: %+v", radar.RecentReworks)
	}
	if len(radar.Lessons) != 1 {
		t.Fatalf("expected 1 lesson in radar, got %d", len(radar.Lessons))
	}
}

func TestGlobalSearchAcrossAllFieldsAndArchived(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := qrTestNewScheduler(t)
	now := time.Now().UTC()

	tasks := []domain.Task{
		{
			ID: "gs_title", Source: domain.SourceYunxiao, ExternalID: "YX-9901", SourceLabel: "云效",
			Title: "优化星舵全局检索排序算法", Status: domain.StatusInbox, CreatedAt: now,
		},
		{
			ID: "gs_archived_desc", Source: domain.SourceDida, ExternalID: "DD-22", SourceLabel: "滴答清单",
			Title:       "历史归档任务",
			Description: "这是一段很长的背景说明，里面记录了归档专项代号 PHOENIX_ARCHIVE_TOKEN 用于排查历史故障和回溯链路。",
			Status:      domain.StatusArchived, CreatedAt: now.Add(-24 * time.Hour),
		},
		{
			ID: "gs_comment", Source: domain.SourceYunxiao, ExternalID: "YX-23", SourceLabel: "云效",
			Title: "普通缺陷修复", Status: domain.StatusDone,
			Comments: []domain.TaskComment{
				{ID: "c1", Author: "李工", Content: "请核对 Apollo 灰度开关 GRAY_SWITCH_ALPHA 是否同步上线"},
			},
			CreatedAt: now,
		},
		{
			ID: "gs_notice", Source: domain.SourceDingTalkDida, ExternalID: "DT-24", SourceLabel: "钉钉消息",
			Title: "线上告警处理", Status: domain.StatusReview,
			SourceEvents: []domain.SourceNoticeEvent{
				{ID: "ev1", Kind: "reopened", Message: "测试同学重新打开并提示 NOTICE_REOPEN_SIG 复现稳定", CreatedAt: now},
			},
			CreatedAt: now,
		},
		{
			ID: "gs_file", Source: domain.SourceLocal, ExternalID: "LOC-25", SourceLabel: "本地任务",
			Title: "重构调度器模块", Status: domain.StatusDone,
			Files: []domain.FileChange{
				{Path: "internal/scheduler/quality_radar_special_file.go", Add: "+120", Del: "-5"},
			},
			CreatedAt: now,
		},
		{
			ID: "gs_terminal", Source: domain.SourceLocal, ExternalID: "LOC-26", SourceLabel: "本地任务",
			Title:      "排查测试日志", Status: domain.StatusRunning,
			LiveScreen: "\x1b[32mPASS\x1b[0m running integration suite TERMINAL_SCREEN_MARKER_77 ok",
			CreatedAt:  now,
		},
	}

	for _, tk := range tasks {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}
	if _, err := st.AppendStep(ctx, domain.StepEvent{
		TaskID:    "gs_terminal",
		RunID:     "run_1",
		Timestamp: "12:00:00",
		Kind:      "CMD",
		Title:     "go test ./internal/scheduler STEP_TRACE_NEEDLE_88",
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendStep: %v", err)
	}

	cases := []struct {
		name      string
		query     string
		wantID    string
		wantField string
		wantSub   string
	}{
		{"title Chinese", "全局检索排序", "gs_title", "标题", "全局检索排序"},
		{"external ID", "yx-9901", "gs_title", "标题", "YX-9901"},
		{"archived description", "phoenix_archive_token", "gs_archived_desc", "描述", "PHOENIX_ARCHIVE_TOKEN"},
		{"comment content", "gray_switch_alpha", "gs_comment", "评论", "GRAY_SWITCH_ALPHA"},
		{"source event notice", "notice_reopen_sig", "gs_notice", "来源通知", "NOTICE_REOPEN_SIG"},
		{"modified files", "quality_radar_special_file", "gs_file", "改动文件", "quality_radar_special_file.go"},
		{"step trace log", "step_trace_needle_88", "gs_terminal", "终端日志", "STEP_TRACE_NEEDLE_88"},
		{"live screen ANSI stripped", "terminal_screen_marker_77", "gs_terminal", "终端日志", "TERMINAL_SCREEN_MARKER_77"},
		{"multi-term cross-field", "李工 gray_switch_alpha", "gs_comment", "评论", "GRAY_SWITCH_ALPHA"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := sched.GlobalSearch(ctx, tc.query, 20)
			if err != nil {
				t.Fatalf("GlobalSearch(%q): %v", tc.query, err)
			}
			if len(hits) == 0 {
				t.Fatalf("GlobalSearch(%q) returned 0 hits", tc.query)
			}
			top := hits[0]
			if top.TaskID != tc.wantID || top.MatchField != tc.wantField {
				t.Fatalf("GlobalSearch(%q) top=%+v, want taskId=%s field=%s", tc.query, top, tc.wantID, tc.wantField)
			}
			if !strings.Contains(top.Snippet, tc.wantSub) {
				t.Fatalf("GlobalSearch(%q) snippet=%q missing %q", tc.query, top.Snippet, tc.wantSub)
			}
			if strings.Contains(top.Snippet, "\x1b[") {
				t.Fatalf("snippet still contains raw ANSI escape codes: %q", top.Snippet)
			}
		})
	}
}

func TestAutomationTemplatesValidSchedules(t *testing.T) {
	sched, _, _ := qrTestNewScheduler(t)
	templates := sched.ListAutomationTemplates()

	wantIDs := map[string]bool{
		"tpl_morning_brief":  false,
		"tpl_eod_closure":    false,
		"tpl_stall_watchdog": false,
		"tpl_weekly_digest":  false,
	}
	if len(templates) != len(wantIDs) {
		t.Fatalf("expected %d templates, got %d", len(wantIDs), len(templates))
	}

	anchor := time.Date(2026, 12, 3, 8, 0, 0, 0, time.Local)
	for _, tpl := range templates {
		if _, ok := wantIDs[tpl.ID]; !ok {
			t.Fatalf("unexpected template ID: %s", tpl.ID)
		}
		wantIDs[tpl.ID] = true

		if strings.TrimSpace(tpl.Name) == "" || strings.TrimSpace(tpl.Prompt) == "" || strings.TrimSpace(tpl.Rule.Name) == "" || strings.TrimSpace(tpl.Rule.Prompt) == "" {
			t.Fatalf("template %s has empty required fields: %+v", tpl.ID, tpl)
		}
		if !tpl.Rule.Enabled {
			t.Fatalf("template %s rule should be ready-to-enable (Enabled=true)", tpl.ID)
		}

		nextRun, err := ComputeNextAutomationRun(tpl.Rule, anchor)
		if err != nil {
			t.Fatalf("template %s ComputeNextAutomationRun failed: %v", tpl.ID, err)
		}
		if nextRun == nil || !nextRun.After(anchor.UTC()) {
			t.Fatalf("template %s expected future nextRun after %v, got %v", tpl.ID, anchor.UTC(), nextRun)
		}
	}

	for id, seen := range wantIDs {
		if !seen {
			t.Fatalf("missing required template %s", id)
		}
	}
}
