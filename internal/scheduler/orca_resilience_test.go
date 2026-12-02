package scheduler

import (
	"context"
	"strings"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
)

func TestOrcaTransientUnavailableSelfHealsOnLiveSync(t *testing.T) {
	ctx := context.Background()
	_, sched := newDestructiveHarness(t, 2, &destructiveRunner{id: domain.StationOrca})

	// 1. Verify isTransientDesktopErr covers "工位 orca 当前不可用" / "未就绪"
	for _, msg := range []string{"工位 orca 当前不可用", "工位 orca 未就绪"} {
		if !isTransientDesktopErr(msg) {
			t.Fatalf("expected isTransientDesktopErr(%q) to be true", msg)
		}
	}

	// 2. Simulate Orca probe transiently marked Ready=false while EffectivePath is still set,
	// and a live Orca task that previously failed with "工位 orca 当前不可用".
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{
		ID:            domain.StationOrca,
		Name:          "Orca",
		Ready:         false,
		Reason:        "版本探测超时（>12s）",
		EffectivePath: `C:\fake\orca.exe`,
	}}
	sched.mu.Unlock()

	task := domain.Task{
		ID:         "orca_heal_1",
		Source:     domain.SourceLocal,
		ExternalID: "orca_heal_1",
		Title:      "测试 Orca 工位自愈",
		Status:     domain.StatusFailed,
		StationID:  domain.StationOrca,
		StationName: "Orca",
		SessionID:  "term_live_1",
		LastError:  "工位 orca 当前不可用",
		Phase:      "启动失败",
	}
	if err := sched.store.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	sched.inspectDesktopFn = func(_ context.Context, _ domain.StationID, _ string, sid string) (agents.DesktopSessionInfo, error) {
		return agents.DesktopSessionInfo{
			Found:     true,
			SessionID: sid,
			State:     "done",
		}, nil
	}

	upd, _, err := sched.syncDesktopSessionInternal(ctx, task.ID, false, false, true, false)
	if err != nil {
		t.Fatalf("syncDesktopSessionInternal: %v", err)
	}
	// Station cache MUST self-heal to Ready=true once Orca CLI responded with Found=true!
	st, ok := sched.stationProbe(domain.StationOrca)
	if !ok || !st.Ready {
		t.Fatalf("expected Orca station probe to self-heal to Ready=true, got %+v (ok=%v)", st, ok)
	}
	// Previously-failed task with transient "工位 orca 当前不可用" MUST recover cleanly to StatusReview!
	if upd == nil || upd.Status != domain.StatusReview || upd.LastError != "" {
		t.Fatalf("expected task to recover from transient station unavailable to review, got %+v", upd)
	}
}

func TestPromoteQueueDeduplicatesIdenticalStartFailureSteps(t *testing.T) {
	ctx := context.Background()
	_, sched := newDestructiveHarness(t, 2, &destructiveRunner{id: domain.StationOrca})
	// Ensure station is genuinely unavailable and no prober can revive it.
	sched.prober = nil
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{
		ID:    domain.StationOrca,
		Name:  "Orca",
		Ready: false,
	}}
	sched.mu.Unlock()

	task := domain.Task{
		ID:         "orca_dedup_fail",
		Source:     domain.SourceLocal,
		ExternalID: "orca_dedup_fail",
		Title:      "去重启动失败日志",
		Status:     domain.StatusQueued,
		StationID:  domain.StationOrca,
		StationName: "Orca",
	}
	if err := sched.store.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	sched.PromoteQueue(ctx)
	// Re-queue once more and fail with the exact same error
	_, _ = sched.store.UpdateTask(ctx, task.ID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusQueued
		return true, nil
	})
	sched.PromoteQueue(ctx)

	got, err := sched.store.GetTask(ctx, task.ID)
	if err != nil || got == nil {
		t.Fatalf("GetTask: %v", err)
	}
	failSteps := 0
	for _, st := range got.Steps {
		if st.Title == "启动失败：工位 orca 当前不可用" {
			failSteps++
		}
	}
	if failSteps != 1 {
		t.Fatalf("expected exactly 1 deduplicated start-failure step, got %d (%+v)", failSteps, got.Steps)
	}
}

func TestOrcaMCPPickerPreservedInSnapshotAndDismissSourceUpdate(t *testing.T) {
	ctx := context.Background()
	st, sched := newDestructiveHarness(t, 2, &destructiveRunner{id: domain.StationOrca})

	task := domain.Task{
		ID:              "t-orca-mcp",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "ext-mcp-1",
		Title:           "验证新版上线后的接口性能",
		Status:          domain.StatusRunning,
		StationID:       domain.StationOrca,
		ActiveRunID:     "run-mcp-1",
		SourceChanged:   true,
		SourceUpdateMsg: "来源有新进展：【进展】11-27 15:54 旧进展",
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	sched.mu.Lock()
	sched.activeRunID[task.ID] = "run-mcp-1"
	sched.liveScreens[task.ID] = "之前的正常对话内容\n> "
	sched.mu.Unlock()

	mcpScreen := "MCP Servers\nConfigured (~/.gemini/config/mcp_config.json)\n> ✓ magpie  [Authed]\n  ✓ agy-fast\nKeyboard: ↑/↓ navigate  Enter select  Esc go back"
	if !agents.IsOrcaTUIPickerScreen(mcpScreen) {
		t.Fatalf("expected IsOrcaTUIPickerScreen=true for /mcp screen")
	}
	sched.handleAgentEvent(task.ID, "run-mcp-1", agents.AgentEvent{Kind: agents.EventTermScreen, Screen: mcpScreen})

	snap, err := sched.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	var gotSnap *domain.Task
	for i := range snap.Tasks {
		if snap.Tasks[i].ID == task.ID {
			gotSnap = &snap.Tasks[i]
			break
		}
	}
	if gotSnap == nil || !strings.Contains(gotSnap.LiveScreen, "MCP Servers") {
		t.Fatalf("expected Snapshot to preserve live /mcp picker screen, got %+v", gotSnap)
	}
	// Non-picker screen restores normal screen and clears picker overlay
	sched.handleAgentEvent(task.ID, "run-mcp-1", agents.AgentEvent{Kind: agents.EventTermScreen, Screen: "已退出 MCP 面板\n> "})
	snap2, _ := sched.Snapshot(ctx)
	for i := range snap2.Tasks {
		if snap2.Tasks[i].ID == task.ID && strings.Contains(snap2.Tasks[i].LiveScreen, "MCP Servers") {
			t.Fatalf("expected picker screen cleared after non-picker frame, got %q", snap2.Tasks[i].LiveScreen)
		}
	}

	// DismissSourceUpdate clears banner and stores DismissedSourceSig
	if err := sched.DismissSourceUpdate(ctx, task.ID); err != nil {
		t.Fatalf("DismissSourceUpdate: %v", err)
	}
	after, _ := st.GetTaskMeta(ctx, task.ID)
	if after.SourceChanged || after.SourceUpdateMsg != "" || after.DismissedSourceSig == "" {
		t.Fatalf("expected DismissSourceUpdate to clear banner and save sig, got %+v", after)
	}
}
