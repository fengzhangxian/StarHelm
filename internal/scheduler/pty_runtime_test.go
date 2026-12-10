package scheduler

import (
	"context"
	"encoding/base64"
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

type mockNativePTYHandle struct {
	mu           sync.Mutex
	sid          string
	runID        string
	alive        bool
	gracefulQuit int
	aborted      int
	detached     int
	written      []byte
	cols, rows   int
	snap         []byte
	seq          uint64
	plain          string
	turnActive     bool
	immediateTexts []string
	normalTexts    []string
}

func (m *mockNativePTYHandle) SendInput(_ context.Context, text string) error {
	m.mu.Lock()
	m.written = append(m.written, []byte(text+"\r")...)
	m.normalTexts = append(m.normalTexts, text)
	m.mu.Unlock()
	return nil
}
func (m *mockNativePTYHandle) SendTerminalInput(_ context.Context, text string, enter, interrupt, raw bool) error {
	m.mu.Lock()
	if interrupt {
		m.written = append(m.written, 0x03)
	} else {
		m.written = append(m.written, []byte(text)...)
		if enter && !raw {
			m.written = append(m.written, '\r')
			m.normalTexts = append(m.normalTexts, text)
		}
	}
	m.mu.Unlock()
	return nil
}
func (m *mockNativePTYHandle) SendTerminalInputImmediate(_ context.Context, text string, enter, interrupt, raw bool) error {
	m.mu.Lock()
	if interrupt {
		m.written = append(m.written, 0x03)
	} else {
		m.written = append(m.written, []byte(text)...)
		if enter && !raw {
			m.written = append(m.written, '\r')
			m.immediateTexts = append(m.immediateTexts, text)
		}
	}
	m.mu.Unlock()
	return nil
}
func (m *mockNativePTYHandle) WriteRaw(data []byte) error {
	m.mu.Lock()
	m.written = append(m.written, data...)
	if strings.Contains(string(data), "\r") && !strings.HasPrefix(strings.TrimSpace(string(data)), "/") && strings.TrimSpace(string(data)) != "" {
		m.turnActive = true
	}
	m.mu.Unlock()
	return nil
}
func (m *mockNativePTYHandle) IsTurnActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.turnActive
}
func (m *mockNativePTYHandle) Resize(cols, rows int) error {
	m.mu.Lock()
	m.cols, m.rows = cols, rows
	m.mu.Unlock()
	return nil
}
func (m *mockNativePTYHandle) ReplaySnapshot() ([]byte, uint64, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.snap...), m.seq, m.cols, m.rows
}
func (m *mockNativePTYHandle) PlainScreen() string { return m.plain }
func (m *mockNativePTYHandle) IsAlive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.alive
}
func (m *mockNativePTYHandle) GracefulQuit() error {
	m.mu.Lock()
	m.gracefulQuit++
	m.alive = false
	m.mu.Unlock()
	return nil
}
func (m *mockNativePTYHandle) SetRunID(rid string) {
	m.mu.Lock()
	m.runID = rid
	m.mu.Unlock()
}
func (m *mockNativePTYHandle) Abort() error {
	m.mu.Lock()
	m.aborted++
	m.alive = false
	m.mu.Unlock()
	return nil
}
func (m *mockNativePTYHandle) Detach() error {
	m.mu.Lock()
	m.detached++
	m.alive = false
	m.mu.Unlock()
	return nil
}
func (m *mockNativePTYHandle) SessionID() string { return m.sid }
func (m *mockNativePTYHandle) Detachable() bool  { return false }

func TestPrepareQuitGracefullyStopsManagedPTYWhileDetachingOrca(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)

	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_pty_active",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-pty-1",
		Title:       "Claude 原生终端任务",
		Status:      domain.StatusRunning,
		ActiveRunID: "run_pty_1",
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		SessionID:   "claude-uuid-1",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_pty_parked",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-pty-2",
		Title:       "Codex 待验收驻留终端",
		Status:      domain.StatusReview,
		StationID:   domain.StationCodex,
		StationName: "Codex",
		SessionID:   "codex-uuid-2",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_orca_remote",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-orca-3",
		Title:       "Orca 远程保活任务",
		Status:      domain.StatusRunning,
		ActiveRunID: "run_orca_3",
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_orca_live",
		Detachable:  true,
	})

	activePTY := &mockNativePTYHandle{sid: "claude-uuid-1", alive: true, plain: "Claude final screen"}
	parkedPTY := &mockNativePTYHandle{sid: "codex-uuid-2", alive: true, plain: "Codex parked screen"}
	orcaSess := &mockSession{sid: "term_orca_live", detachable: true}

	sched.mu.Lock()
	sched.sessions["task_pty_active"] = activePTY
	sched.activeRunID["task_pty_active"] = "run_pty_1"
	sched.registerManagedPTYLocked("task_pty_active", domain.StationClaude, "fp1", activePTY)
	sched.registerManagedPTYLocked("task_pty_parked", domain.StationCodex, "fp2", parkedPTY)
	sched.sessions["task_orca_remote"] = orcaSess
	sched.activeRunID["task_orca_remote"] = "run_orca_3"
	sched.mu.Unlock()

	// Normal StarHelm quit (keepDetachable=true):
	// - StarHelm-managed PTYs (active & parked) MUST gracefully stop & pause active as "重启待续接"
	// - Orca-managed session MUST Detach (NOT Abort!)
	sched.PrepareQuit(ctx, true)

	if activePTY.gracefulQuit != 1 || parkedPTY.gracefulQuit != 1 {
		t.Fatalf("expected both StarHelm-managed PTYs to GracefulQuit once, got active=%d parked=%d", activePTY.gracefulQuit, parkedPTY.gracefulQuit)
	}
	if !orcaSess.detached || orcaSess.aborted {
		t.Fatalf("expected Orca session to Detach (not Abort), got detached=%v aborted=%v", orcaSess.detached, orcaSess.aborted)
	}
	gotActive, _ := st.GetTask(ctx, "task_pty_active")
	if gotActive.Status != domain.StatusPaused || gotActive.Phase != "重启待续接" || gotActive.SessionID != "claude-uuid-1" {
		t.Fatalf("expected active managed PTY task to pause cleanly for --resume, got status=%s phase=%q sid=%q", gotActive.Status, gotActive.Phase, gotActive.SessionID)
	}
	if gotActive.LiveScreen != "Claude final screen" {
		t.Fatalf("expected final PTY screen persisted on quit, got %q", gotActive.LiveScreen)
	}
}

func TestAttachWriteResizeAndWarmPTYTurnActive(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_pty_warm",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-pty-warm",
		Title:       "Claude 待验收终端交互",
		Status:      domain.StatusReview,
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		SessionID:   "claude-warm-1",
	})

	warmPTY := &mockNativePTYHandle{
		sid:   "claude-warm-1",
		alive: true,
		cols:  120,
		rows:  36,
		snap:  []byte("\x1b[32mReady>\x1b[0m "),
		seq:   15,
	}
	sched.mu.Lock()
	sched.registerManagedPTYLocked("task_pty_warm", domain.StationClaude, "fp_warm", warmPTY)
	sched.mu.Unlock()

	info, err := sched.AttachPTY(ctx, "task_pty_warm")
	if err != nil || !info.Supported || !info.Live || info.Seq != 15 {
		t.Fatalf("AttachPTY unexpected: %+v err=%v", info, err)
	}
	raw, _ := base64.StdEncoding.DecodeString(info.SnapshotB64)
	if string(raw) != "\x1b[32mReady>\x1b[0m " {
		t.Fatalf("AttachPTY snapshot mismatch: %q", string(raw))
	}

	if err := sched.ResizePTY(ctx, "task_pty_warm", 140, 42); err != nil {
		t.Fatalf("ResizePTY: %v", err)
	}
	if warmPTY.cols != 140 || warmPTY.rows != 42 {
		t.Fatalf("expected resize 140x42, got %dx%d", warmPTY.cols, warmPTY.rows)
	}

	if err := sched.WritePTYInput(ctx, "task_pty_warm", "/model\r", false); err != nil {
		t.Fatalf("WritePTYInput: %v", err)
	}
	if string(warmPTY.written) != "/model\r" {
		t.Fatalf("unexpected written bytes: %q", string(warmPTY.written))
	}

	// Simulate user typing a follow-up prompt directly inside the parked xterm.js -> EventTurnActive transitions StatusReview back to StatusRunning!
	sched.handleAgentEvent("task_pty_warm", "old_run", agents.AgentEvent{Kind: agents.EventTurnActive})
	got, _ := st.GetTask(ctx, "task_pty_warm")
	if got.Status != domain.StatusRunning || got.ActiveRunID == "" {
		t.Fatalf("expected parked PTY EventTurnActive to transition StatusReview -> StatusRunning, got status=%s run=%q", got.Status, got.ActiveRunID)
	}
}

func TestAttachPTYHealsCorruptedLegacyDormantVTScreen(t *testing.T) {
	ctx := context.Background()
	_, sched := newDestructiveHarness(t, 2, &destructiveRunner{id: domain.StationClaude})
	corrupted := strings.Join([]string{
		strings.Repeat(" ", 100) + "┌──────────┬──────",
		"──────┐" + strings.Repeat(" ", 95) + "│ 时间     │ 结果",
		"      │" + strings.Repeat(" ", 95) + "╞══════════╪══════════",
		"══════╡" + strings.Repeat(" ", 95) + "│ 16:44:26 │ 诺维签票成功",
	}, "\n")
	if !isCorruptedLegacyVTScreen(corrupted) {
		t.Fatalf("expected corrupted legacy CJK-drift VTScreen to be detected")
	}
	clean := "┌──────────┬──────────┐\n│ 时间     │ 结果     │\n└──────────┴──────────┘"
	if isCorruptedLegacyVTScreen(clean) {
		t.Fatalf("expected clean VTScreen NOT to be flagged as corrupted")
	}

	task := domain.Task{
		ID:         "pty_heal_1",
		Source:     domain.SourceLocal,
		ExternalID: "pty_heal_1",
		Title:      "测试休眠终端快照自愈",
		Status:     domain.StatusPaused,
		StationID:  domain.StationClaude,
		Summary:    "已从测试环境 K8s 查到通话成功。",
	}
	if err := sched.store.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := sched.store.SaveTaskScreen(ctx, task.ID, corrupted); err != nil {
		t.Fatalf("SaveTaskScreen: %v", err)
	}
	_, _ = sched.store.AppendStep(ctx, domain.StepEvent{
		TaskID: task.ID, RunID: "r1", Kind: "OUT", Title: "已从测试环境 K8s 查到通话成功。", Raw: `{"type":"assistant"}`,
	})

	info, err := sched.AttachPTY(ctx, task.ID)
	if err != nil {
		t.Fatalf("AttachPTY: %v", err)
	}
	if strings.Contains(info.PlainScreen, "┌──────────┬──────") || strings.Contains(info.PlainScreen, `{"type":"assistant"}`) {
		t.Fatalf("expected AttachPTY to replace corrupted snapshot with clean readable fallback, got:\n%s", info.PlainScreen)
	}
	if !strings.Contains(info.PlainScreen, "已从测试环境 K8s 查到通话成功。") {
		t.Fatalf("expected fallback to include clean assistant reply, got:\n%s", info.PlainScreen)
	}
}

func TestQueuedMessages_FIFOAutoDrainAndPreempt(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_qm_1",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-qm-1",
		Title:       "测试立即发送与队列模式",
		Status:      domain.StatusRunning,
		ActiveRunID: "run_qm_1",
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		SessionID:   "claude-qm-1",
		Detachable:  true,
	})

	livePTY := &mockNativePTYHandle{
		sid:   "claude-qm-1",
		alive: true,
		cols:  120,
		rows:  36,
	}
	sched.mu.Lock()
	sched.sessions["task_qm_1"] = livePTY
	sched.activeRunID["task_qm_1"] = "run_qm_1"
	sched.registerManagedPTYLocked("task_qm_1", domain.StationClaude, "fp_qm", livePTY)
	sched.mu.Unlock()

	// 1. Enqueue 3 messages while agent is running (does NOT interrupt or write to PTY!)
	q1, err := sched.EnqueueMessage(ctx, "task_qm_1", "第一条排队指令", nil)
	if err != nil || len(q1) != 1 {
		t.Fatalf("EnqueueMessage #1 failed: q=%+v err=%v", q1, err)
	}
	q2, err := sched.EnqueueMessage(ctx, "task_qm_1", "第二条排队指令", nil)
	if err != nil || len(q2) != 2 {
		t.Fatalf("EnqueueMessage #2 failed: q=%+v err=%v", q2, err)
	}
	q3, err := sched.EnqueueMessage(ctx, "task_qm_1", "第三条排队指令", nil)
	if err != nil || len(q3) != 3 {
		t.Fatalf("EnqueueMessage #3 failed: q=%+v err=%v", q3, err)
	}
	if len(livePTY.written) != 0 {
		t.Fatalf("EnqueueMessage must NOT send immediately to PTY, got %q", string(livePTY.written))
	}

	// 2b. Edit #1 in-place via UpdateQueuedMessage
	edited, err := sched.UpdateQueuedMessage(ctx, "task_qm_1", q1[0].ID, "第一条排队指令（已修改）")
	if err != nil || len(edited) != 3 || edited[0].Text != "第一条排队指令（已修改）" {
		t.Fatalf("UpdateQueuedMessage failed: edited=%+v err=%v", edited, err)
	}

	// 2c. Reorder [#3, #1] omitting #2 -> puts #3, #1 first and preserves #2 at the tail (no message lost!)
	reordered, err := sched.ReorderQueuedMessages(ctx, "task_qm_1", []string{q3[2].ID, q1[0].ID})
	if err != nil || len(reordered) != 3 || reordered[0].ID != q3[2].ID || reordered[1].ID != q1[0].ID || reordered[2].ID != q2[1].ID {
		t.Fatalf("ReorderQueuedMessages failed: reordered=%+v err=%v", reordered, err)
	}

	// 2d. Preempt #2 (now at index 2) via SendQueuedMessageNow -> immediately delivers #2, leaves [#3, #1]
	if err := sched.SendQueuedMessageNow(ctx, "task_qm_1", q2[1].ID); err != nil {
		t.Fatalf("SendQueuedMessageNow failed: %v", err)
	}
	if !strings.Contains(string(livePTY.written), "第二条排队指令") {
		t.Fatalf("expected #2 immediately sent to PTY, got %q", string(livePTY.written))
	}
	gotAfterPreempt, _ := st.GetTask(ctx, "task_qm_1")
	if len(gotAfterPreempt.QueuedMessages) != 2 || gotAfterPreempt.QueuedMessages[0].Text != "第三条排队指令" || gotAfterPreempt.QueuedMessages[1].Text != "第一条排队指令（已修改）" {
		t.Fatalf("unexpected remaining queue after preempt: %+v", gotAfterPreempt.QueuedMessages)
	}

	// 3. Remove #3 -> leaves [#1（已修改）]
	rem, err := sched.RemoveQueuedMessage(ctx, "task_qm_1", q3[2].ID)
	if err != nil || len(rem) != 1 || rem[0].Text != "第一条排队指令（已修改）" {
		t.Fatalf("RemoveQueuedMessage failed: rem=%+v err=%v", rem, err)
	}

	// 4. Current turn completes (EventCompleted) -> auto-drains #1 FIFO into the live parked PTY!
	livePTY.mu.Lock()
	livePTY.written = nil
	livePTY.mu.Unlock()
	sched.handleAgentEvent("task_qm_1", "run_qm_1", agents.AgentEvent{
		Kind:    agents.EventCompleted,
		Summary: "第 1 轮已完成",
	})
	deadline := time.Now().Add(2 * time.Second)
	var drainedOut string
	for time.Now().Before(deadline) {
		livePTY.mu.Lock()
		drainedOut = string(livePTY.written)
		livePTY.mu.Unlock()
		if strings.Contains(drainedOut, "第一条排队指令（已修改）") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !strings.Contains(drainedOut, "第一条排队指令（已修改）") {
		t.Fatalf("expected EventCompleted to auto-drain edited queued message #1 into PTY, got %q", drainedOut)
	}
	gotFinal, _ := st.GetTask(ctx, "task_qm_1")
	if len(gotFinal.QueuedMessages) != 0 {
		t.Fatalf("expected queue empty after auto-drain, got %+v", gotFinal.QueuedMessages)
	}
}

type mockHeadlessHandle struct {
	mu      sync.Mutex
	aborted bool
}

func (m *mockHeadlessHandle) SessionID() string                             { return "headless-sid-1" }
func (m *mockHeadlessHandle) Detachable() bool                              { return true }
func (m *mockHeadlessHandle) SendInput(context.Context, string) error       { return nil }
func (m *mockHeadlessHandle) ResolveCheckpoint(context.Context, string) error { return nil }
func (m *mockHeadlessHandle) Detach() error                                 { return nil }
func (m *mockHeadlessHandle) Abort() error {
	m.mu.Lock()
	m.aborted = true
	m.mu.Unlock()
	return nil
}

func TestCancelCurrentTurn_InteractiveEscAndHeadlessSoftStop(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)

	// Case A: Interactive PTY task -> CancelCurrentTurn sends Esc (\x1b) and suppresses immediate auto-drain
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_cancel_pty",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-cancel-pty",
		Title:       "测试实时终端取消本轮",
		Status:      domain.StatusRunning,
		ActiveRunID: "run_c_pty",
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		SessionID:   "claude-c-1",
		Detachable:  true,
	})
	livePTY := &mockNativePTYHandle{sid: "claude-c-1", alive: true, cols: 120, rows: 36}
	sched.mu.Lock()
	sched.sessions["task_cancel_pty"] = livePTY
	sched.activeRunID["task_cancel_pty"] = "run_c_pty"
	sched.registerManagedPTYLocked("task_cancel_pty", domain.StationClaude, "fp_c", livePTY)
	sched.mu.Unlock()
	if _, err := sched.EnqueueMessage(ctx, "task_cancel_pty", "待发队列不应在手动取消时误发", nil); err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	mode, err := sched.CancelCurrentTurn(ctx, "task_cancel_pty")
	if err != nil || mode != "esc" {
		t.Fatalf("CancelCurrentTurn PTY failed: mode=%q err=%v", mode, err)
	}
	livePTY.mu.Lock()
	sentEsc := string(livePTY.written)
	livePTY.mu.Unlock()
	if !strings.Contains(sentEsc, "\x1b") {
		t.Fatalf("expected Esc (0x1b) written to PTY, got %q", sentEsc)
	}
	// If agent emits EventCompleted right after manual cancel, queue must NOT auto-drain!
	sched.handleAgentEvent("task_cancel_pty", "run_c_pty", agents.AgentEvent{Kind: agents.EventCompleted, Summary: "已中断"})
	time.Sleep(120 * time.Millisecond)
	afterPTY, _ := st.GetTask(ctx, "task_cancel_pty")
	if len(afterPTY.QueuedMessages) != 1 {
		t.Fatalf("expected queued message preserved after manual cancel, got %+v", afterPTY.QueuedMessages)
	}

	// Case B: Non-terminal / headless runner -> CancelCurrentTurn aborts active run only, preserves SessionID in StatusReview
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_cancel_hl",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-cancel-hl",
		Title:       "测试非终端任务取消本轮",
		Status:      domain.StatusRunning,
		ActiveRunID: "run_c_hl",
		StationID:   domain.StationID("ai_cloud"),
		StationName: "AI 助手（云端）",
		SessionID:   "cloud-session-keep-me",
		Detachable:  true,
	})
	hl := &mockHeadlessHandle{}
	sched.mu.Lock()
	sched.sessions["task_cancel_hl"] = hl
	sched.activeRunID["task_cancel_hl"] = "run_c_hl"
	sched.mu.Unlock()
	mode2, err := sched.CancelCurrentTurn(ctx, "task_cancel_hl")
	if err != nil || mode2 != "soft_stop" {
		t.Fatalf("CancelCurrentTurn headless failed: mode=%q err=%v", mode2, err)
	}
	hl.mu.Lock()
	wasAborted := hl.aborted
	hl.mu.Unlock()
	if !wasAborted {
		t.Fatalf("expected headless handle Abort() called")
	}
	afterHL, _ := st.GetTask(ctx, "task_cancel_hl")
	if afterHL.Status != domain.StatusReview || afterHL.Phase != "已取消本轮" || afterHL.SessionID != "cloud-session-keep-me" {
		t.Fatalf("expected StatusReview + preserved SessionID after soft_stop, got status=%s phase=%q sid=%q", afterHL.Status, afterHL.Phase, afterHL.SessionID)
	}
}

func TestParkedPTYInputImmediatelyPromotesReviewToRunning(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var evMu sync.Mutex
	var stateChangedCount int
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, func(ev string, _ any) {
		if ev == "state:changed" {
			evMu.Lock()
			stateChangedCount++
			evMu.Unlock()
		}
	})

	// Case 1: SendTerminalInput on parked PTY in StatusReview
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_review_term",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-rev-term",
		Title:       "待验收快捷终端输入立即切运行",
		Status:      domain.StatusReview,
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		SessionID:   "claude-rev-1",
	})
	pty1 := &mockNativePTYHandle{sid: "claude-rev-1", alive: true, cols: 120, rows: 36}
	sched.mu.Lock()
	sched.registerManagedPTYLocked("task_review_term", domain.StationClaude, "fp1", pty1)
	sched.mu.Unlock()

	// Slash command must NOT promote StatusReview -> StatusRunning
	if _, err := sched.SendTerminalInput(ctx, "task_review_term", "/model", true, false, false); err != nil {
		t.Fatalf("SendTerminalInput /model: %v", err)
	}
	gotSlash, _ := st.GetTask(ctx, "task_review_term")
	if gotSlash.Status != domain.StatusReview {
		t.Fatalf("expected /model to keep StatusReview, got %s", gotSlash.Status)
	}

	verBefore := sched.CurrentStateVersion()
	if _, err := sched.SendTerminalInput(ctx, "task_review_term", "请继续补充边界校验", true, false, false); err != nil {
		t.Fatalf("SendTerminalInput follow-up: %v", err)
	}
	gotAfterSend, _ := st.GetTask(ctx, "task_review_term")
	if gotAfterSend.Status != domain.StatusRunning || gotAfterSend.ActiveRunID == "" {
		t.Fatalf("expected synchronous StatusReview -> StatusRunning on SendTerminalInput, got st=%s run=%q", gotAfterSend.Status, gotAfterSend.ActiveRunID)
	}
	if sched.CurrentStateVersion() <= verBefore {
		t.Fatalf("expected stateVersion bump on immediate transition")
	}

	// Case 2: Direct xterm.js WritePTYInput on parked PTY in StatusReview
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_review_raw",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-rev-raw",
		Title:       "待验收 xterm 直接输入立即切运行",
		Status:      domain.StatusReview,
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		SessionID:   "claude-rev-2",
	})
	pty2 := &mockNativePTYHandle{sid: "claude-rev-2", alive: true, cols: 120, rows: 36}
	sched.mu.Lock()
	sched.registerManagedPTYLocked("task_review_raw", domain.StationClaude, "fp2", pty2)
	sched.mu.Unlock()

	verBefore2 := sched.CurrentStateVersion()
	if err := sched.WritePTYInput(ctx, "task_review_raw", "把测试也补全\r", false); err != nil {
		t.Fatalf("WritePTYInput: %v", err)
	}
	gotAfterRaw, _ := st.GetTask(ctx, "task_review_raw")
	if gotAfterRaw.Status != domain.StatusRunning || gotAfterRaw.ActiveRunID == "" {
		t.Fatalf("expected synchronous StatusReview -> StatusRunning on WritePTYInput, got st=%s run=%q", gotAfterRaw.Status, gotAfterRaw.ActiveRunID)
	}
	if sched.CurrentStateVersion() <= verBefore2 {
		t.Fatalf("expected stateVersion bump on WritePTYInput transition")
	}
	evMu.Lock()
	sc := stateChangedCount
	evMu.Unlock()
	if sc < 2 {
		t.Fatalf("expected state:changed emitted for both immediate transitions, got %d", sc)
	}
}

func TestPromoteQueueEmitsStateChangedImmediately(t *testing.T) {
	ctx := context.Background()
	st, sched := newDestructiveHarness(t, 2, &destructiveRunner{id: domain.StationClaude})
	_ = st.SaveTask(ctx, domain.Task{
		ID:         "task_q_emit",
		Source:     domain.SourceLocal,
		ExternalID: "ext-q-emit",
		Title:      "排队任务推进立即通知",
		Status:     domain.StatusQueued,
		StationID:  domain.StationClaude,
		QueueOrder: 1,
	})
	verBefore := sched.CurrentStateVersion()
	sched.PromoteQueue(ctx)
	got, _ := st.GetTask(ctx, "task_q_emit")
	if got.Status != domain.StatusRunning {
		t.Fatalf("expected queued task promoted to StatusRunning, got %s", got.Status)
	}
	if sched.CurrentStateVersion() <= verBefore {
		t.Fatalf("expected PromoteQueue/startTaskRun to emit state:changed immediately (verBefore=%d verAfter=%d)", verBefore, sched.CurrentStateVersion())
	}
}

func TestEnqueueMessageOnIdleReviewAutoDrainsAndNoBounceBetweenTurns(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "task_qm_idle_drain",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-qm-idle",
		Title:       "空闲入队自动消费与轮次切换防闪烁",
		Status:      domain.StatusReview,
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		SessionID:   "claude-qm-idle",
		Detachable:  true,
	})
	livePTY := &mockNativePTYHandle{sid: "claude-qm-idle", alive: true, cols: 120, rows: 36}
	sched.mu.Lock()
	sched.registerManagedPTYLocked("task_qm_idle_drain", domain.StationClaude, "fp_qm_idle", livePTY)
	sched.mu.Unlock()

	// 1. Enqueue while already idle in StatusReview -> must auto-drain instead of stranding forever!
	if _, err := sched.EnqueueMessage(ctx, "task_qm_idle_drain", "空闲时入队的自动消费消息", nil); err != nil {
		t.Fatalf("EnqueueMessage on idle review: %v", err)
	}
	gotImmediate, _ := st.GetTask(ctx, "task_qm_idle_drain")
	if gotImmediate.Status != domain.StatusRunning {
		t.Fatalf("expected idle enqueue auto-drain to immediately promote task to StatusRunning, got %s", gotImmediate.Status)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		livePTY.mu.Lock()
		w := string(livePTY.written)
		livePTY.mu.Unlock()
		if strings.Contains(w, "空闲时入队的自动消费消息") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	livePTY.mu.Lock()
	delivered := string(livePTY.written)
	livePTY.mu.Unlock()
	if !strings.Contains(delivered, "空闲时入队的自动消费消息") {
		t.Fatalf("expected idle-enqueued message auto-delivered to parked PTY, got %q", delivered)
	}

	// 2. While running: EnqueueMessage stays queued, and SendQueuedMessageNow routes through ImmediateTerminalHandle!
	livePTY.mu.Lock()
	livePTY.turnActive = true
	livePTY.immediateTexts = nil
	livePTY.normalTexts = nil
	livePTY.mu.Unlock()
	sched.mu.Lock()
	sched.sessions["task_qm_idle_drain"] = livePTY
	sched.activeRunID["task_qm_idle_drain"] = "run_imm_test"
	sched.mu.Unlock()

	enqQueue, err := sched.EnqueueMessage(ctx, "task_qm_idle_drain", "数据展示形式excel", nil)
	if err != nil {
		t.Fatalf("EnqueueMessage while running: %v", err)
	}
	if len(enqQueue) != 1 {
		t.Fatalf("expected 1 queued message while running, got %d", len(enqQueue))
	}
	if err := sched.SendQueuedMessageNow(ctx, "task_qm_idle_drain", enqQueue[0].ID); err != nil {
		t.Fatalf("SendQueuedMessageNow: %v", err)
	}
	livePTY.mu.Lock()
	immGot := append([]string(nil), livePTY.immediateTexts...)
	livePTY.mu.Unlock()
	if len(immGot) != 1 || immGot[0] != "数据展示形式excel" {
		t.Fatalf("expected SendQueuedMessageNow to dispatch via SendTerminalInputImmediate, got %v", immGot)
	}
}
