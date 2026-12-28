package scheduler

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

	// DismissSourceUpdate clears banner, archives the notice into SourceEvents (marked dismissed), and stores DismissedSourceSig
	if err := sched.DismissSourceUpdate(ctx, task.ID); err != nil {
		t.Fatalf("DismissSourceUpdate: %v", err)
	}
	after, _ := st.GetTaskMeta(ctx, task.ID)
	if after.SourceChanged || after.SourceUpdateMsg != "" || after.DismissedSourceSig == "" {
		t.Fatalf("expected DismissSourceUpdate to clear banner and save sig, got %+v", after)
	}
	if len(after.SourceEvents) != 1 || !after.SourceEvents[0].Dismissed || after.SourceEvents[0].Message != task.SourceUpdateMsg {
		t.Fatalf("expected dismissed notice archived in SourceEvents, got %+v", after.SourceEvents)
	}

	// RestoreSourceNotice recovers the dismissed notice back into the active banner and clears DismissedSourceSig
	if err := sched.RestoreSourceNotice(ctx, task.ID, after.SourceEvents[0].ID); err != nil {
		t.Fatalf("RestoreSourceNotice: %v", err)
	}
	restored, _ := st.GetTaskMeta(ctx, task.ID)
	if !restored.SourceChanged || restored.SourceUpdateMsg != task.SourceUpdateMsg || restored.DismissedSourceSig != "" {
		t.Fatalf("expected RestoreSourceNotice to restore active banner and clear sig, got %+v", restored)
	}
	if len(restored.SourceEvents) != 1 || restored.SourceEvents[0].Dismissed {
		t.Fatalf("expected restored event marked Dismissed=false, got %+v", restored.SourceEvents)
	}

	// DeleteSourceNotices removes active source notice permanently without leaving dismissed residue
	delCnt, err := sched.DeleteSourceNotices(ctx, []string{task.ID}, nil)
	if err != nil || delCnt != 1 {
		t.Fatalf("DeleteSourceNotices active: cnt=%d err=%v", delCnt, err)
	}
	afterDel, _ := st.GetTaskMeta(ctx, task.ID)
	if afterDel.SourceChanged || afterDel.SourceUpdateMsg != "" || afterDel.DismissedSourceSig == "" || len(afterDel.SourceEvents) != 0 {
		t.Fatalf("expected active notice permanently cleared with sig preserved, got %+v", afterDel)
	}

	// Dismissed events can be selectively deleted in batch
	_, _ = st.UpdateTask(ctx, task.ID, func(cur *domain.Task) (bool, error) {
		cur.SourceEvents = []domain.SourceNoticeEvent{
			{ID: "ev_1", Kind: "updated", Message: "历史通知1", Dismissed: true},
			{ID: "ev_2", Kind: "updated", Message: "历史通知2", Dismissed: true},
		}
		return true, nil
	})
	delDisCnt, err := sched.DeleteSourceNotices(ctx, nil, []SourceNoticeRef{{TaskID: task.ID, EventID: "ev_1"}})
	if err != nil || delDisCnt != 1 {
		t.Fatalf("DeleteSourceNotices dismissed: cnt=%d err=%v", delDisCnt, err)
	}
	afterDisDel, _ := st.GetTaskMeta(ctx, task.ID)
	if len(afterDisDel.SourceEvents) != 1 || afterDisDel.SourceEvents[0].ID != "ev_2" {
		t.Fatalf("expected only ev_2 to remain, got %+v", afterDisDel.SourceEvents)
	}

	// DeleteAutomationRuns deletes non-running runs in batch while safely skipping running runs
	_ = st.SaveAutomation(ctx, domain.AutomationRule{ID: "auto_batch_1", Name: "定时同步", Prompt: "run", Enabled: true})
	_ = st.SaveAutomationRun(ctx, domain.AutomationRun{ID: "arun_b1", AutomationID: "auto_batch_1", Status: "completed", StartedAt: time.Now().Add(-3 * time.Minute)})
	_ = st.SaveAutomationRun(ctx, domain.AutomationRun{ID: "arun_b2", AutomationID: "auto_batch_1", Status: "failed", StartedAt: time.Now().Add(-2 * time.Minute)})
	_ = st.SaveAutomationRun(ctx, domain.AutomationRun{ID: "arun_b3", AutomationID: "auto_batch_1", Status: "running", StartedAt: time.Now().Add(-1 * time.Minute)})
	delRuns, err := sched.DeleteAutomationRuns(ctx, []string{"arun_b1", "arun_b2", "arun_b3"})
	if err != nil || delRuns != 2 {
		t.Fatalf("DeleteAutomationRuns: deleted=%d err=%v", delRuns, err)
	}
	remRuns, _ := st.ListAutomationRuns(ctx, "auto_batch_1", 10)
	if len(remRuns) != 1 || remRuns[0].ID != "arun_b3" {
		t.Fatalf("expected only running run arun_b3 to remain, got %+v", remRuns)
	}
}

func TestDispatchOrcaAgentAndModelPropagation(t *testing.T) {
	ctx := context.Background()
	specs := make(chan agents.RunSpec, 6)
	orcaRunner := &destructiveRunner{
		id: domain.StationOrca,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			specs <- spec
			h := &destructiveHandle{sid: "term_cap_" + spec.RunID, detach: true}
			emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
			return h, nil
		},
	}
	t3Runner := &destructiveRunner{
		id: domain.StationT3Code,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			specs <- spec
			h := &destructiveHandle{sid: "thread_cap_" + spec.RunID, detach: true}
			emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
			return h, nil
		},
	}
	st, sched := newDestructiveHarness(t, 6, orcaRunner)
	sched.registry.Register(t3Runner)
	sched.mu.Lock()
	sched.stations = append(sched.stations,
		domain.StationProbe{
			ID:            domain.StationOrca,
			Name:          "Orca",
			Ready:         true,
			EffectivePath: `C:\fake\orca.exe`,
		},
		domain.StationProbe{
			ID:            domain.StationT3Code,
			Name:          "T3 Code",
			Ready:         true,
			EffectivePath: `C:\fake\t3.cmd`,
			SubAgents: []domain.SubAgentOption{
				{ID: "claudeAgent", Name: "Claude Code", DefaultModel: "claude-opus-5-5", AvailableModels: []string{"claude-opus-5-5"}},
				{ID: "antigravity", Name: "Antigravity", DefaultModel: "gemini-4-neon", AvailableModels: []string{"gemini-4-neon"}},
			},
		},
	)
	sched.mu.Unlock()

	// Configure default internal sub-agents for both Orca and T3 Code in settings overrides
	cfg, _ := st.LoadSettings(ctx)
	cfg.StationOverrides[domain.StationOrca] = domain.StationOverride{
		StationID:       domain.StationOrca,
		DefaultSubAgent: "antigravity",
		Enabled:         true,
	}
	cfg.StationOverrides[domain.StationT3Code] = domain.StationOverride{
		StationID:       domain.StationT3Code,
		DefaultSubAgent: "antigravity",
		Enabled:         true,
	}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// 1. Explicit SubAgent + Model overrides station default and reaches RunSpec
	t1 := domain.Task{
		ID:         "orca_agent_1",
		Source:     domain.SourceLocal,
		ExternalID: "orca_agent_1",
		Title:      "指定 Claude 派发",
		Status:     domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, t1); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	disp1, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{t1.ID},
		StationID: domain.StationOrca,
		Strategy:  "single",
		SubAgent:  "claude",
		Model:     "opus",
		Effort:    "high",
	})
	if err != nil {
		t.Fatalf("Dispatch t1: %v", err)
	}
	if disp1.SubAgent != "claude" || disp1.Model != "opus" {
		t.Fatalf("expected persisted SubAgent=claude Model=opus, got %+v", disp1)
	}
	spec1 := <-specs
	if spec1.SubAgent != "claude" || spec1.Model != "opus" || spec1.Effort != "high" {
		t.Fatalf("RunSpec did not carry explicit SubAgent/Model/Effort: %+v", spec1)
	}

	// 2. Empty req.SubAgent falls back to station override DefaultSubAgent (including merged batch dispatch)
	t2 := domain.Task{ID: "orca_agent_2", Source: domain.SourceLocal, ExternalID: "orca_agent_2", Title: "批处理项1", Status: domain.StatusInbox}
	t3 := domain.Task{ID: "orca_agent_3", Source: domain.SourceLocal, ExternalID: "orca_agent_3", Title: "批处理项2", Status: domain.StatusInbox}
	_ = st.SaveTask(ctx, t2)
	_ = st.SaveTask(ctx, t3)
	batch, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{t2.ID, t3.ID},
		StationID: domain.StationOrca,
		Strategy:  "merge",
		Model:     "gemini-4-neon-high",
	})
	if err != nil {
		t.Fatalf("Dispatch merge: %v", err)
	}
	if batch.SubAgent != "antigravity" {
		t.Fatalf("expected batch SubAgent fallback to antigravity, got %q", batch.SubAgent)
	}
	spec2 := <-specs
	if spec2.SubAgent != "antigravity" || spec2.Model != "gemini-4-neon-high" {
		t.Fatalf("batch RunSpec mismatch: %+v", spec2)
	}

	// 3. Re-dispatching a paused Orca task with a different SubAgent clears stale SessionID
	t4 := domain.Task{
		ID:         "orca_agent_4",
		Source:     domain.SourceLocal,
		ExternalID: "orca_agent_4",
		Title:      "暂停后切换智能体",
		Status:     domain.StatusPaused,
		StationID:  domain.StationOrca,
		SubAgent:   "claude",
		SessionID:  "term_old_claude",
	}
	_ = st.SaveTask(ctx, t4)
	disp4, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{t4.ID},
		StationID: domain.StationOrca,
		Strategy:  "single",
		SubAgent:  "antigravity",
	})
	if err != nil {
		t.Fatalf("Dispatch paused switch: %v", err)
	}
	if disp4.SubAgent != "antigravity" {
		t.Fatalf("expected updated SubAgent=antigravity, got %q", disp4.SubAgent)
	}
	spec4 := <-specs
	if spec4.ResumeSessionID != "" || spec4.SubAgent != "antigravity" {
		t.Fatalf("expected stale SessionID cleared when switching SubAgent, got %+v", spec4)
	}

	// 4. T3 Code dispatch inherits DefaultSubAgent from settings and populates SubAgentDefaultModel for `--provider --model`
	t5 := domain.Task{ID: "t3_agent_5", Source: domain.SourceLocal, ExternalID: "t3_agent_5", Title: "T3 默认内部智能体", Status: domain.StatusInbox}
	_ = st.SaveTask(ctx, t5)
	disp5, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{t5.ID},
		StationID: domain.StationT3Code,
		Strategy:  "single",
	})
	if err != nil {
		t.Fatalf("Dispatch t5: %v", err)
	}
	if disp5.SubAgent != "antigravity" {
		t.Fatalf("expected T3 task SubAgent=antigravity from override, got %q", disp5.SubAgent)
	}
	spec5 := <-specs
	if spec5.SubAgent != "antigravity" || spec5.SubAgentDefaultModel != "gemini-4-neon" {
		t.Fatalf("expected T3 RunSpec SubAgent=antigravity SubAgentDefaultModel=gemini-4-neon, got %+v", spec5)
	}
}

func TestOrcaFailedSendSelfHealsWhenDesktopAgentStillWorking(t *testing.T) {
	ctx := context.Background()
	started := make(chan agents.RunSpec, 4)
	st, sched := newDestructiveHarness(t, 2, &destructiveRunner{
		id: domain.StationOrca,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			started <- spec
			h := &destructiveHandle{sid: spec.ResumeSessionID, detach: true}
			emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
			return h, nil
		},
	})
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{
		ID:            domain.StationOrca,
		Name:          "Orca",
		Ready:         true,
		EffectivePath: `C:\fake\orca.exe`,
	}}
	sched.mu.Unlock()

	if !isTransientDesktopErr("向 Orca 终端发送任务内容失败： (exit status 1)") {
		t.Fatalf("expected Orca send failure to be classified as transient desktop error for self-healing")
	}

	task1 := domain.Task{
		ID:         "batch_send_heal",
		Source:     domain.SourceLocal,
		ExternalID: "batch_send_heal",
		Title:      "批处理：参赛管理移出帖子",
		Status:     domain.StatusFailed,
		Phase:      "执行失败",
		LastError:  "向 Orca 终端发送任务内容失败： (exit status 1)",
		StationID:  domain.StationOrca,
		SessionID:  "term_live_working_1",
	}
	// Also verify passive self-healing even for a non-transient error message when SessionID is still alive & working!
	task2 := domain.Task{
		ID:         "batch_any_failed_heal",
		Source:     domain.SourceLocal,
		ExternalID: "batch_any_failed_heal",
		Title:      "任意失败原因但终端仍在运行",
		Status:     domain.StatusFailed,
		Phase:      "执行失败",
		LastError:  "未知异常中断",
		StationID:  domain.StationOrca,
		SessionID:  "term_live_working_2",
	}
	if err := st.SaveTask(ctx, task1); err != nil {
		t.Fatalf("save task1: %v", err)
	}
	if err := st.SaveTask(ctx, task2); err != nil {
		t.Fatalf("save task2: %v", err)
	}

	sched.inspectDesktopFn = func(_ context.Context, _ domain.StationID, _ string, sid string) (agents.DesktopSessionInfo, error) {
		return agents.DesktopSessionInfo{
			Found:      true,
			SessionID:  sid,
			State:      "working",
			LiveScreen: "● Explored 7 files\n● Agent(research) · Reading file · 21s",
		}, nil
	}

	sched.reconcileDesktopPass(ctx, true)

	gotSIDs := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case sp := <-started:
			gotSIDs[sp.ResumeSessionID] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("expected both failed tasks with live working Orca terminals to self-heal, got %v", gotSIDs)
		}
	}
	if !gotSIDs["term_live_working_1"] || !gotSIDs["term_live_working_2"] {
		t.Fatalf("unexpected reattached SessionIDs: %v", gotSIDs)
	}
	for _, tid := range []string{task1.ID, task2.ID} {
		cur, err := st.GetTask(ctx, tid)
		if err != nil {
			t.Fatalf("get healed task %s: %v", tid, err)
		}
		if cur.Status != domain.StatusRunning && cur.Status != domain.StatusQueued {
			t.Fatalf("expected %s healed status running/queued, got %s (lastError=%q)", tid, cur.Status, cur.LastError)
		}
		if cur.LastError != "" {
			t.Fatalf("expected %s LastError cleared after self-heal, got %q", tid, cur.LastError)
		}
	}
}

func TestReconcileDesktopPassAutoReopensFocusedReviewClosedSession(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)
	ctx := context.Background()
	orcaRunner := &destructiveRunner{id: domain.StationOrca}
	st, sched := newDestructiveHarness(t, 4, orcaRunner)
	sched.mu.Lock()
	sched.stations = append(sched.stations, domain.StationProbe{
		ID:            domain.StationOrca,
		Name:          "Orca",
		Ready:         true,
		EffectivePath: `C:\fake\orca.exe`,
	})
	sched.mu.Unlock()

	task := domain.Task{
		ID:            "tsk_review_closed_reopen",
		Source:        domain.SourceLocal,
		ExternalID:    "tsk_review_closed_reopen",
		Title:         "待验收会话关闭后自动恢复",
		Status:        domain.StatusReview,
		Phase:         "待验收",
		StationID:     domain.StationOrca,
		SessionID:     "term_old_closed",
		OrcaResumeCmd: "agy --conversation=40a15319-e1eb-44ad-8748-a84aa42ac5a2",
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("save task: %v", err)
	}
	var inspected atomic.Bool
	sched.inspectDesktopFn = func(_ context.Context, _ domain.StationID, _ string, _ string) (agents.DesktopSessionInfo, error) {
		inspected.Store(true)
		return agents.DesktopSessionInfo{
			Found:         true,
			Reopened:      true,
			SessionID:     "term_new_reopened",
			OrcaResumeCmd: task.OrcaResumeCmd,
			State:         "done",
			LiveScreen:    "> 你好\n已恢复会话。\nResume with -c (or command below):\nagy --conversation=40a15319-e1eb-44ad-8748-a84aa42ac5a2",
		}, nil
	}
	sched.SetFocusedTask(ctx, task.ID)

	sched.reconcileDesktopPass(ctx, false)

	if !inspected.Load() {
		t.Fatalf("expected focused StatusReview task to be inspected during reconcileDesktopPass")
	}
	after, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if after.SessionID != "term_new_reopened" {
		t.Fatalf("expected closed review session automatically rebound to term_new_reopened, got %q", after.SessionID)
	}
	if strings.Contains(after.LiveScreen, "Resume with") || strings.Contains(after.LiveScreen, "--conversation=") {
		t.Fatalf("expected exit notice stripped from persisted LiveScreen, got:\n%s", after.LiveScreen)
	}
}
