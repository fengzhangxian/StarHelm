package mcpserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestOfflineSaveAndToggleAutomationComputesNextRunAtAndSyncKey(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	srv := NewServer(dir, st, nil)

	// 1. Offline save_automation with enabled=true and omitted defaults populates NextRunAt, SyncKey, StationID, PermissionMode.
	before := time.Now().UTC().Add(-time.Second)
	res, err := srv.callTool(ctx, "save_automation", json.RawMessage(`{
		"rule": {
			"name": "每15分钟巡检",
			"enabled": true,
			"prompt": "巡检线上告警",
			"trigger": {"kind": "interval", "intervalMinutes": 15}
		}
	}`))
	if err != nil {
		t.Fatalf("offline save_automation (enabled interval) failed: %v", err)
	}
	saved, ok := res.(domain.AutomationRule)
	if !ok {
		t.Fatalf("expected domain.AutomationRule result, got %T", res)
	}
	if saved.ID == "" {
		t.Fatal("expected generated rule ID")
	}
	if saved.NextRunAt == nil || !saved.NextRunAt.After(before) {
		t.Fatalf("expected future NextRunAt for enabled rule, got %v", saved.NextRunAt)
	}
	if saved.SyncKey == "" {
		t.Fatal("expected non-empty SyncKey")
	}
	if saved.StationID == "" {
		t.Fatal("expected default StationID populated")
	}
	if saved.PermissionMode != domain.PermAutonomousLocal {
		t.Fatalf("expected default PermissionMode=%q, got %q", domain.PermAutonomousLocal, saved.PermissionMode)
	}

	persisted, err := st.GetAutomation(ctx, saved.ID)
	if err != nil || persisted == nil {
		t.Fatalf("GetAutomation failed: rule=%v err=%v", persisted, err)
	}
	if persisted.NextRunAt == nil || !persisted.NextRunAt.After(before) {
		t.Fatalf("expected persisted NextRunAt to be future time, got %v", persisted.NextRunAt)
	}
	if wantSK := store.ComputeAutomationSyncKey(*persisted); persisted.SyncKey != wantSK {
		t.Fatalf("expected persisted SyncKey %q, got %q", wantSK, persisted.SyncKey)
	}

	// 2. Offline toggle_automation -> disabled clears NextRunAt to nil.
	togOffRes, err := srv.callTool(ctx, "toggle_automation", json.RawMessage(`{"id":"`+saved.ID+`","enabled":false}`))
	if err != nil {
		t.Fatalf("offline toggle_automation(false) failed: %v", err)
	}
	togOff, ok := togOffRes.(*domain.AutomationRule)
	if !ok {
		t.Fatalf("expected *domain.AutomationRule, got %T", togOffRes)
	}
	if togOff.Enabled || togOff.NextRunAt != nil {
		t.Fatalf("expected disabled rule with NextRunAt=nil, got enabled=%v nextRunAt=%v", togOff.Enabled, togOff.NextRunAt)
	}
	persistedOff, err := st.GetAutomation(ctx, saved.ID)
	if err != nil || persistedOff == nil {
		t.Fatalf("GetAutomation after toggle off failed: %v", err)
	}
	if persistedOff.Enabled || persistedOff.NextRunAt != nil {
		t.Fatalf("expected persisted disabled rule with NextRunAt=nil, got enabled=%v nextRunAt=%v", persistedOff.Enabled, persistedOff.NextRunAt)
	}

	// 3. Offline toggle_automation -> enabled recomputes future NextRunAt.
	beforeReenable := time.Now().UTC().Add(-time.Second)
	togOnRes, err := srv.callTool(ctx, "toggle_automation", json.RawMessage(`{"id":"`+saved.ID+`","enabled":true}`))
	if err != nil {
		t.Fatalf("offline toggle_automation(true) failed: %v", err)
	}
	togOn, ok := togOnRes.(*domain.AutomationRule)
	if !ok {
		t.Fatalf("expected *domain.AutomationRule, got %T", togOnRes)
	}
	if !togOn.Enabled || togOn.NextRunAt == nil || !togOn.NextRunAt.After(beforeReenable) {
		t.Fatalf("expected re-enabled rule with future NextRunAt, got enabled=%v nextRunAt=%v", togOn.Enabled, togOn.NextRunAt)
	}
	persistedOn, err := st.GetAutomation(ctx, saved.ID)
	if err != nil || persistedOn == nil {
		t.Fatalf("GetAutomation after toggle on failed: %v", err)
	}
	if !persistedOn.Enabled || persistedOn.NextRunAt == nil || !persistedOn.NextRunAt.After(beforeReenable) {
		t.Fatalf("expected persisted re-enabled rule with future NextRunAt, got enabled=%v nextRunAt=%v", persistedOn.Enabled, persistedOn.NextRunAt)
	}

	// 4. Offline save_automation with enabled=false leaves NextRunAt=nil while still populating SyncKey and Trigger.Kind default.
	disRes, err := srv.callTool(ctx, "save_automation", json.RawMessage(`{
		"rule": {
			"name": "默认 Cron 禁用规则",
			"enabled": false,
			"prompt": "定时汇总",
			"trigger": {"cronExpr": "0 9 * * 1-5"}
		}
	}`))
	if err != nil {
		t.Fatalf("offline save_automation (disabled default cron) failed: %v", err)
	}
	disRule := disRes.(domain.AutomationRule)
	if disRule.Trigger.Kind != "cron" {
		t.Fatalf("expected default Trigger.Kind='cron', got %q", disRule.Trigger.Kind)
	}
	if disRule.NextRunAt != nil {
		t.Fatalf("expected NextRunAt=nil for disabled rule, got %v", disRule.NextRunAt)
	}
	if disRule.SyncKey == "" {
		t.Fatal("expected non-empty SyncKey for disabled rule")
	}

	// 5. Offline save_automation validates trigger even when disabled and rejects invalid cron/timeOfDay.
	if _, err := srv.callTool(ctx, "save_automation", json.RawMessage(`{
		"rule": {
			"name": "非法 Cron 规则",
			"enabled": false,
			"prompt": "测试校验",
			"trigger": {"kind": "cron", "cronExpr": "not a valid cron"}
		}
	}`)); err == nil {
		t.Fatal("expected offline save_automation to reject invalid cron expression even when disabled")
	}
}

func TestOfflineSaveAutomationRejectsEmptyPromptAndTrimsFields(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	srv := NewServer(dir, st, nil)

	// 1. Empty prompt rejected.
	if _, err := srv.callTool(ctx, "save_automation", json.RawMessage(`{
		"rule": {
			"name": "空提示词规则",
			"enabled": false,
			"prompt": "",
			"trigger": {"kind": "interval", "intervalMinutes": 15}
		}
	}`)); err == nil {
		t.Fatal("expected offline save_automation to reject empty prompt")
	}

	// 2. Whitespace-only prompt rejected.
	if _, err := srv.callTool(ctx, "save_automation", json.RawMessage(`{
		"rule": {
			"name": "空白提示词规则",
			"enabled": false,
			"prompt": "   \t\n  ",
			"trigger": {"kind": "interval", "intervalMinutes": 15}
		}
	}`)); err == nil {
		t.Fatal("expected offline save_automation to reject whitespace-only prompt")
	}

	// 3. RunOnHostID, RepoCanonicalID, Name, and Prompt are trimmed before saving.
	res, err := srv.callTool(ctx, "save_automation", json.RawMessage(`{
		"rule": {
			"name": "  定时清理规则  ",
			"enabled": false,
			"prompt": "  检查磁盘空间  ",
			"runOnHostId": "  host_win_01 \t",
			"repoCanonicalId": "\n github.com/acme/demo  ",
			"trigger": {"kind": "interval", "intervalMinutes": 30}
		}
	}`))
	if err != nil {
		t.Fatalf("offline save_automation failed: %v", err)
	}
	saved, ok := res.(domain.AutomationRule)
	if !ok {
		t.Fatalf("expected domain.AutomationRule, got %T", res)
	}
	if saved.Name != "定时清理规则" || saved.Prompt != "检查磁盘空间" {
		t.Fatalf("expected Name/Prompt trimmed, got name=%q prompt=%q", saved.Name, saved.Prompt)
	}
	if saved.RunOnHostID != "host_win_01" {
		t.Fatalf("expected RunOnHostID trimmed to %q, got %q", "host_win_01", saved.RunOnHostID)
	}
	if saved.RepoCanonicalID != "github.com/acme/demo" {
		t.Fatalf("expected RepoCanonicalID trimmed to %q, got %q", "github.com/acme/demo", saved.RepoCanonicalID)
	}

	persisted, err := st.GetAutomation(ctx, saved.ID)
	if err != nil || persisted == nil {
		t.Fatalf("GetAutomation failed: rule=%v err=%v", persisted, err)
	}
	if persisted.RunOnHostID != "host_win_01" || persisted.RepoCanonicalID != "github.com/acme/demo" || persisted.Prompt != "检查磁盘空间" {
		t.Fatalf("expected persisted fields trimmed, got runOnHostId=%q repoCanonicalId=%q prompt=%q",
			persisted.RunOnHostID, persisted.RepoCanonicalID, persisted.Prompt)
	}
}
