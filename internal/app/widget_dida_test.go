package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/connect"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestDida365OptionalPluginAndDesktopWidgetRPCs(t *testing.T) {
	// 1. Virgin settings have Dida365 OFF by default
	cfg := domain.DefaultSettings()
	if cfg.EffectiveFeatures().Dida365 {
		t.Fatal("expected Dida365 feature to default OFF on clean install")
	}
	if sources.IsSourceConfigured(cfg, "dida365") {
		t.Fatal("expected dida365 unconfigured when Dida365 feature is OFF")
	}

	// 2. Legacy config with DidaToken and nil Features preserves backward compatibility
	legacy := domain.DefaultSettings()
	legacy.DidaToken = "legacy-tok"
	if !legacy.EffectiveFeatures().Dida365 {
		t.Fatal("expected legacy DidaToken with nil Features to keep Dida365 enabled")
	}
	if !sources.IsSourceConfigured(legacy, "dida365") {
		t.Fatal("expected legacy DidaToken setup to report configured")
	}

	// 3. Upgrade migration: existing user with saved Features (pre-Dida365) + DidaToken keeps Dida365 until explicitly migrated
	upgraded := legacy
	fOld := domain.FeaturesForRole(domain.RoleDev)
	fOld.Dida365 = false
	upgraded.Features = &fOld
	upgraded.DidaFeatureMigrated = false
	if !upgraded.EffectiveFeatures().Dida365 {
		t.Fatal("expected pre-migration saved settings with DidaToken to preserve Dida365 on upgrade")
	}

	// 3b. Explicit Features.Dida365 = false after migration disables Dida365 even if an old token remains saved
	disabled := legacy
	f := domain.FeaturesForRole(domain.RoleDev)
	f.Dida365 = false
	disabled.Features = &f
	disabled.DidaFeatureMigrated = true
	if disabled.EffectiveFeatures().Dida365 {
		t.Fatal("expected explicit Features.Dida365=false to disable Dida365")
	}
	if sources.IsSourceConfigured(disabled, "dida365") {
		t.Fatal("expected IsSourceConfigured to return false when Features.Dida365=false")
	}

	// 4. Mobile RPC allowlist includes new quick-capture & overdue postpone actions
	if !connect.IsMobileActionAllowed("mobile.parseQuickCapture") {
		t.Fatal("mobile.parseQuickCapture must be allowlisted")
	}
	if !connect.IsMobileActionAllowed("mobile.postponeOverdue") {
		t.Fatal("mobile.postponeOverdue must be allowlisted")
	}

	// 5. Desktop widget RPC lifecycle + postponeOverdueTasks
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	// Toggle desktop widget on
	togRes, err := svc.Call(ctx, "toggleDesktopWidget", nil)
	if err != nil {
		t.Fatalf("toggleDesktopWidget: %v", err)
	}
	tm := togRes.(map[string]any)
	if tm["enabled"] != true {
		t.Fatalf("expected enabled=true, got %+v", tm)
	}

	// Update widget config (pinMode, opacity, locked, view, statusFilter, mode)
	patchRaw, _ := json.Marshal(map[string]any{
		"pinMode":      "topmost",
		"opacity":      78,
		"locked":       true,
		"view":         "week",
		"statusFilter": "review",
		"mode":         "calendar",
	})
	if _, err := svc.Call(ctx, "updateDesktopWidgetConfig", patchRaw); err != nil {
		t.Fatalf("updateDesktopWidgetConfig: %v", err)
	}

	// Verify persisted via getDesktopWidgetState
	stateRes, err := svc.Call(ctx, "getDesktopWidgetState", nil)
	if err != nil {
		t.Fatalf("getDesktopWidgetState: %v", err)
	}
	sm := stateRes.(map[string]any)
	wCfg := sm["config"].(domain.DesktopWidgetConfig)
	if !wCfg.Enabled || wCfg.PinMode != "topmost" || wCfg.Opacity != 78 || !wCfg.Locked || wCfg.View != "week" || wCfg.StatusFilter != "review" || wCfg.Mode != "calendar" {
		t.Fatalf("unexpected persisted widget config: %+v", wCfg)
	}
	layoutRaw, _ := json.Marshal(map[string]any{"mode": "calendar", "drawerOpen": true, "drawerWidth": 360})
	layoutRes, err := svc.Call(ctx, "setDesktopWidgetLayout", layoutRaw)
	if err != nil {
		t.Fatalf("setDesktopWidgetLayout: %v", err)
	}
	lm := layoutRes.(map[string]any)
	if lm["ok"] != true {
		t.Fatalf("expected setDesktopWidgetLayout ok=true, got %+v", lm)
	}

	// Create an overdue local task and postpone it via RPC
	yesterday := time.Now().In(time.Local).AddDate(0, 0, -1).Format("2006-01-02") + " 10:00"
	createRaw, _ := json.Marshal(map[string]any{
		"title":        "测试逾期任务",
		"due":          yesterday,
		"priority":     5,
		"targetSource": "local",
	})
	if _, err := svc.Call(ctx, "createLocalTask", createRaw); err != nil {
		t.Fatalf("createLocalTask: %v", err)
	}
	postRes, err := svc.Call(ctx, "postponeOverdueTasks", nil)
	if err != nil {
		t.Fatalf("postponeOverdueTasks: %v", err)
	}
	pm := postRes.(map[string]any)
	if pm["count"] != 1 {
		t.Fatalf("expected 1 postponed task, got %+v", pm)
	}
	tasks, _ := st.ListTasksLight(ctx)
	todayPrefix := time.Now().In(time.Local).Format("2006-01-02")
	if len(tasks) != 1 || tasks[0].DueAt[:10] != todayPrefix {
		t.Fatalf("expected dueAt shifted to today %s, got %+v", todayPrefix, tasks)
	}
}
