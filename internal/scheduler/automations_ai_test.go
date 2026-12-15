package scheduler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestGenerateAutomationDraftHeuristicCreateAndRefine(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	cfg, _ := st.LoadSettings(ctx)
	cfg.Repos = []domain.RepoEntry{{Name: "bffoona", Path: filepath.Join(t.TempDir(), "bffoona")}}
	cfg.DingTalkWatchGroups = []string{"OONA 开发沟通群"}
	_ = st.SaveSettings(ctx, cfg)

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationAgy, Name: "Antigravity", Ready: true},
		{ID: domain.StationOrca, Name: "Orca", Ready: true},
	}
	sched.mu.Unlock()

	// Disable AI readiness by clearing stations? Actually ready stations exist, so test heuristic directly
	// to make this unit test 100% deterministic & fast without invoking live local CLIs.
	rule, summary := heuristicAutomationDraft(domain.AutomationDraftRequest{
		Description: "工作日 9:00-21:00 每30分钟同步 OONA 提测跟踪表，用 Antigravity，最多保留 20 条记录",
	}, cfg, sched.intelSnapshotStations())

	if rule.Trigger.Kind != "cron" || rule.Trigger.CronExpr != "*/30 9-21 * * 1-5" {
		t.Fatalf("expected cron '*/30 9-21 * * 1-5', got kind=%q expr=%q", rule.Trigger.Kind, rule.Trigger.CronExpr)
	}
	if rule.StationID != domain.StationAgy {
		t.Fatalf("expected stationId agy, got %q", rule.StationID)
	}
	if rule.MaxRetainRuns != 20 {
		t.Fatalf("expected maxRetainRuns=20, got %d", rule.MaxRetainRuns)
	}
	if summary == "" || rule.Name == "" || rule.Prompt == "" {
		t.Fatalf("expected non-empty name/prompt/summary, got name=%q summary=%q", rule.Name, summary)
	}
	if hint := formatAutoNextRunHint(rule); hint == "" {
		t.Fatalf("expected non-empty next run hint")
	}

	// Simulate existing saved rule + manual edit, then refine with follow-up instruction.
	existing := rule
	existing.ID = "auto_existing1"
	existing.Model = "gemini-4-neon-medium"
	existing.RepoPath = cfg.Repos[0].Path
	refined, _ := heuristicAutomationDraft(domain.AutomationDraftRequest{
		Description:  "改成每天 18:30 执行，保留最近 7 天，失败时钉钉通知 OONA 开发沟通群",
		CurrentDraft: &existing,
	}, cfg, sched.intelSnapshotStations())

	if refined.ID != "auto_existing1" {
		t.Fatalf("refining existing rule must preserve ID, got %q", refined.ID)
	}
	if refined.Model != "gemini-4-neon-medium" {
		t.Fatalf("refining rule must preserve manual model edit, got %q", refined.Model)
	}
	if refined.Trigger.Kind != "daily" || refined.Trigger.TimeOfDay != "18:30" {
		t.Fatalf("expected daily 18:30, got kind=%q time=%q", refined.Trigger.Kind, refined.Trigger.TimeOfDay)
	}
	if refined.MaxRetainDays != 7 {
		t.Fatalf("expected maxRetainDays=7, got %d", refined.MaxRetainDays)
	}
	foundDT := false
	for _, cb := range refined.Callbacks {
		if cb.Kind == "dingtalk" && cb.OnStatus == "failed" && cb.DingTalkTarget == "OONA 开发沟通群" {
			foundDT = true
		}
	}
	if !foundDT {
		t.Fatalf("expected failed dingtalk callback targeting OONA 开发沟通群, got %+v", refined.Callbacks)
	}
}

func TestParseAndSanitizeAutomationDraftJSON(t *testing.T) {
	raw := "```json\n" + `{
		"summary": "已创建每周五代码巡检规则",
		"rule": {
			"name": "每周五仓库巡检",
			"description": "巡检技术债",
			"enabled": true,
			"trigger": {"kind": "cron", "cronExpr": "INVALID CRON"},
			"prompt": "## 目标\n检查 {{repo}} 仓库代码",
			"stationId": "antigravity",
			"repoPath": "bffoona",
			"isCodeTask": true,
			"maxRetainRuns": 9999,
			"maxRetainDays": -5,
			"callbacks": [{"kind": "dingtalk", "enabled": true, "dingTalkTarget": "测试群"}]
		}
	}` + "\n```"

	parsed, summary, ok := parseAutomationDraftJSON(raw)
	if !ok {
		t.Fatalf("expected valid parse")
	}
	if !strings.Contains(summary, "每周五") {
		t.Fatalf("unexpected summary: %q", summary)
	}

	cfg := domain.AppSettings{
		Repos: []domain.RepoEntry{{Name: "bffoona", Path: `D:\work\bffoona`}},
	}
	stations := []domain.StationProbe{{ID: domain.StationAgy, Name: "Antigravity", Ready: true}}
	cur := &domain.AutomationRule{ID: "auto_keepme", Trigger: domain.AutomationTrigger{Kind: "cron", CronExpr: "0 17 * * 5"}}

	san := sanitizeAutomationDraft(parsed, cur, cfg, stations)
	if san.ID != "auto_keepme" {
		t.Fatalf("expected preserved ID auto_keepme, got %q", san.ID)
	}
	if san.Trigger.CronExpr != "0 17 * * 5" {
		t.Fatalf("expected invalid cron repaired to current cron '0 17 * * 5', got %q", san.Trigger.CronExpr)
	}
	if san.StationID != domain.StationAgy {
		t.Fatalf("expected alias antigravity mapped to agy, got %q", san.StationID)
	}
	if san.RepoPath != `D:\work\bffoona` {
		t.Fatalf("expected repo name bffoona mapped to full path, got %q", san.RepoPath)
	}
	if san.MaxRetainRuns != 1000 || san.MaxRetainDays != 0 {
		t.Fatalf("expected clamped retention (1000, 0), got (%d, %d)", san.MaxRetainRuns, san.MaxRetainDays)
	}
	if len(san.Callbacks) != 1 || san.Callbacks[0].ID == "" || san.Callbacks[0].DingTalkMode != "group" || san.Callbacks[0].OnStatus != "all" {
		t.Fatalf("unexpected sanitized callbacks: %+v", san.Callbacks)
	}
	if _, err := ComputeNextAutomationRun(san, time.Now()); err != nil {
		t.Fatalf("sanitized rule must compute next run cleanly, got %v", err)
	}
}

func TestGenerateAutomationDraftEmptyAndCancelled(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	if _, err := sched.GenerateAutomationDraft(context.Background(), domain.AutomationDraftRequest{Description: "   "}); err == nil {
		t.Fatalf("expected error on empty description")
	}

	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := sched.GenerateAutomationDraft(cCtx, domain.AutomationDraftRequest{Description: "每天 9 点汇总"}); err == nil {
		t.Fatalf("expected cancellation error when context is already cancelled")
	}
}
