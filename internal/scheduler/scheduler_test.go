package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type mockSession struct {
	mu         sync.Mutex
	spec       agents.RunSpec
	sid        string
	detachable bool
	aborted    bool
	detached   bool
	inputs     []string
	sendErr    error
	emit       func(agents.AgentEvent)
}

func (m *mockSession) SendInput(_ context.Context, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return m.sendErr
	}
	m.inputs = append(m.inputs, text)
	return nil
}
func (m *mockSession) Abort() error  { m.mu.Lock(); m.aborted = true; m.mu.Unlock(); return nil }
func (m *mockSession) Detach() error { m.mu.Lock(); m.detached = true; m.mu.Unlock(); return nil }
func (m *mockSession) SessionID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sid
}
func (m *mockSession) Detachable() bool { return m.detachable }

type mockRunner struct {
	id         domain.StationID
	mu         sync.Mutex
	sessions   map[string]*mockSession
	lastPrompt string
}

func (r *mockRunner) StationID() domain.StationID { return r.id }
func (r *mockRunner) Start(_ context.Context, spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		r.sessions = map[string]*mockSession{}
	}
	r.lastPrompt = spec.Prompt
	ms := &mockSession{spec: spec, sid: "sess-" + spec.TaskID, detachable: true, emit: emit}
	r.sessions[spec.TaskID] = ms
	emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: ms.sid})
	return ms, nil
}

type mockNotifier struct {
	mu     sync.Mutex
	notifs []string
	sounds []string
	trayR  int
	trayA  int
}

func (n *mockNotifier) Notify(title, body string, _ bool) {
	n.mu.Lock()
	n.notifs = append(n.notifs, title+": "+body)
	n.mu.Unlock()
}
func (n *mockNotifier) UpdateTray(r, nm, rv int) {
	n.mu.Lock()
	n.trayR = r
	n.trayA = nm + rv
	n.mu.Unlock()
}
func (n *mockNotifier) PlaySound(preset string, _ int) {
	n.mu.Lock()
	n.sounds = append(n.sounds, preset)
	n.mu.Unlock()
}

func TestSchedulerConcurrencyQueueCheckpointsAttachmentsAndReview(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	claudeMock := &mockRunner{id: domain.StationClaude}
	reg.Register(claudeMock)

	notif := &mockNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, notif, nil)
	// Inject ready Claude station probe
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: true}}
	sched.mu.Unlock()

	// Seed 6 inbox tasks
	for i := 1; i <= 6; i++ {
		_ = st.SaveTask(ctx, domain.Task{
			ID:     "t" + string(rune('0'+i)),
			Source: domain.SourceLocal, ExternalID: "e" + string(rune('0'+i)),
			Title: "任务 " + string(rune('0'+i)), Status: domain.StatusInbox,
		})
	}

	// Dispatch 6 non-code tasks -> 4 running, 2 queued (B3)
	for i := 1; i <= 6; i++ {
		id := "t" + string(rune('0'+i))
		if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
			TaskIDs: []string{id}, StationID: domain.StationClaude, IsCodeTask: false, PermissionMode: domain.PermEditable, ExtraNotes: "补充测试说明",
		}); err != nil {
			t.Fatalf("Dispatch %s: %v", id, err)
		}
	}

	snap, _ := sched.Snapshot(ctx)
	if snap.UsedSlots != 4 {
		t.Fatalf("expected 4 used slots, got %d", snap.UsedSlots)
	}
	t5, _ := st.GetTask(ctx, "t5")
	t6, _ := st.GetTask(ctx, "t6")
	if t5.Status != domain.StatusQueued || t6.Status != domain.StatusQueued {
		t.Fatalf("expected t5,t6 queued, got %s %s", t5.Status, t6.Status)
	}

	// Duplicate dispatch guard (§4.3)
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"t1"}, StationID: domain.StationClaude}); err == nil {
		t.Fatalf("expected duplicate dispatch rejection for running t1")
	}

	// Withdraw t6 back to inbox (B3)
	if err := sched.WithdrawQueued(ctx, "t6"); err != nil {
		t.Fatalf("WithdrawQueued: %v", err)
	}
	t6, _ = st.GetTask(ctx, "t6")
	if t6.Status != domain.StatusInbox {
		t.Fatalf("expected t6 back in inbox, got %s", t6.Status)
	}

	// Attachment 50MB isolation & immediate delivery to running task (E1)
	tmpFile := filepath.Join(t.TempDir(), "log.txt")
	_ = os.WriteFile(tmpFile, []byte("504 gateway timeout"), 0o644)
	att, err := sched.AttachFile(ctx, "t1", tmpFile)
	if err != nil || !att.Delivered {
		t.Fatalf("AttachFile running task failed: %+v err=%v", att, err)
	}
	if !strings.Contains(att.StoredPath, "attachments") {
		t.Fatalf("attachment not isolated: %s", att.StoredPath)
	}

	// Trigger checkpoint -> needs_me -> reply -> running (D1/D2)
	claudeMock.sessions["t1"].emit(agents.AgentEvent{
		Kind: agents.EventCheckpoint,
		Checkpoint: &domain.Checkpoint{ID: "cp1", TaskID: "t1", RunID: "run", Kind: "high_risk", Prompt: "确认 git push?", HighRisk: true},
	})
	t1, _ := st.GetTask(ctx, "t1")
	if t1.Status != domain.StatusNeedsMe {
		t.Fatalf("expected t1 needs_me, got %s", t1.Status)
	}
	if err := sched.ReplyCheckpoint(ctx, "t1", "拒绝推送，仅保留本地提交"); err != nil {
		t.Fatalf("ReplyCheckpoint: %v", err)
	}
	t1, _ = st.GetTask(ctx, "t1")
	if t1.Status != domain.StatusRunning {
		t.Fatalf("expected t1 back to running, got %s", t1.Status)
	}

	// Completion moves t1 to review & releases slot -> t5 auto-promotes to running! (B3/F1)
	claudeMock.sessions["t1"].emit(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "修改完成并通过单测"})
	t1, _ = st.GetTask(ctx, "t1")
	t5, _ = st.GetTask(ctx, "t5")
	if t1.Status != domain.StatusReview || t5.Status != domain.StatusRunning {
		t.Fatalf("expected t1=review and t5=running, got t1=%s t5=%s", t1.Status, t5.Status)
	}

	// DND overnight check (22:00-08:00) (D4)
	cfg := domain.DefaultSettings()
	cfg.DNDEnabled = true
	if !IsInDND(cfg, time.Date(2026, 11, 28, 23, 30, 0, 0, time.Local)) {
		t.Fatalf("expected 23:30 to be inside 22:00-08:00 DND")
	}
	if IsInDND(cfg, time.Date(2026, 11, 28, 14, 0, 0, 0, time.Local)) {
		t.Fatalf("expected 14:00 to be outside 22:00-08:00 DND")
	}

	// Quit plan check (H2)
	plan := sched.BuildQuitPlan(ctx)
	if plan.ActiveCount != 4 || len(plan.DetachableTasks) != 4 {
		t.Fatalf("expected 4 detachable tasks in quit plan, got %+v", plan)
	}
}

func TestSchedulerStallAutoPauseRecoveryAndBatchMerge(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	claudeMock := &mockRunner{id: domain.StationClaude}
	reg.Register(claudeMock)

	sched := New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched.StallThreshold = 10 * time.Minute
	sched.NeedsMeTimeout = 30 * time.Minute
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: true}}
	sched.mu.Unlock()

	// Seed 2 inbox tasks with a pre-staged text attachment on m1, then batch-merge them into 1 slot
	_ = st.SaveTask(ctx, domain.Task{ID: "m1", Source: domain.SourceLocal, ExternalID: "m1", Title: "合并任务1", Status: domain.StatusInbox})
	_ = st.SaveTask(ctx, domain.Task{ID: "m2", Source: domain.SourceLocal, ExternalID: "m2", Title: "合并任务2", Status: domain.StatusInbox})
	if _, err := sched.AttachText(ctx, "m1", "ctx.txt", "extra context"); err != nil {
		t.Fatalf("AttachText: %v", err)
	}
	batch, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"m1", "m2"}, StationID: domain.StationClaude, Strategy: "merge", IsCodeTask: false, ExtraNotes: "一次性处理完",
	})
	if err != nil {
		t.Fatalf("batch merge dispatch: %v", err)
	}
	if len(batch.Subtasks) != 2 || batch.Status != domain.StatusRunning {
		t.Fatalf("expected running batch with 2 subtasks, got %+v", batch)
	}
	if len(batch.Attachments) != 1 {
		t.Fatalf("expected subtask attachment to carry over to merged batch, got %d", len(batch.Attachments))
	}

	// Simulate 11-minute silence -> stall flag flips true (C2)
	old := time.Now().UTC().Add(-11 * time.Minute)
	batch.LastOutputAt = &old
	_ = st.SaveTask(ctx, *batch)
	sched.watchdogTick(ctx, time.Now().UTC())
	reloaded, _ := st.GetTask(ctx, batch.ID)
	if !reloaded.Stalled {
		t.Fatalf("expected batch task to be marked Stalled after 11m silence")
	}

	// Trigger checkpoint and simulate 31-minute wait -> auto-pause releases slot (D4)
	claudeMock.sessions[batch.ID].emit(agents.AgentEvent{
		Kind: agents.EventCheckpoint,
		Checkpoint: &domain.Checkpoint{ID: "cp-timeout", TaskID: batch.ID, RunID: reloaded.ActiveRunID, Kind: "question", Prompt: "选择方案 A 或 B？"},
	})
	reloaded, _ = st.GetTask(ctx, batch.ID)
	oldNeeds := time.Now().UTC().Add(-31 * time.Minute)
	reloaded.NeedsMeSince = &oldNeeds
	_ = st.SaveTask(ctx, *reloaded)
	sched.watchdogTick(ctx, time.Now().UTC())
	reloaded, _ = st.GetTask(ctx, batch.ID)
	if reloaded.Status != domain.StatusPaused {
		t.Fatalf("expected auto-pause after 31m needs_me, got %s", reloaded.Status)
	}

	// Reply to paused task -> re-queues & immediately resumes (D2/D4)
	if err := sched.ReplyCheckpoint(ctx, batch.ID, "选方案 A"); err != nil {
		t.Fatalf("ReplyCheckpoint on paused: %v", err)
	}
	reloaded, _ = st.GetTask(ctx, batch.ID)
	if reloaded.Status != domain.StatusRunning {
		t.Fatalf("expected paused task to resume running after reply, got %s", reloaded.Status)
	}

	// Restart recovery: detachable stays running (and SendSteer reconnects via --resume); non-detachable marks failed (G1)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "non-det", Source: domain.SourceLocal, ExternalID: "nd1", Title: "不可脱离任务",
		Status: domain.StatusRunning, Detachable: false, SessionID: "",
	})
	sched2 := New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched2.mu.Lock()
	sched2.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: true}}
	sched2.mu.Unlock()
	sched2.RecoverOnStartup(ctx)

	nd, _ := st.GetTask(ctx, "non-det")
	det, _ := st.GetTask(ctx, batch.ID)
	if nd.Status != domain.StatusFailed {
		t.Fatalf("expected non-detachable task to be failed after restart, got %s", nd.Status)
	}
	if det.Status != domain.StatusPaused {
		t.Fatalf("expected detachable task to be recovered as paused (ready for one-click --resume), got %s", det.Status)
	}
	if err := sched2.ReplyCheckpoint(ctx, batch.ID, "重启后继续"); err != nil {
		t.Fatalf("ReplyCheckpoint reconnect failed: %v", err)
	}
	if _, ok := sched2.sessions[batch.ID]; !ok {
		t.Fatalf("expected ReplyCheckpoint to reconnect recovered detachable session via --resume")
	}
	// Idempotent / live-session safe: calling RecoverOnStartup again (e.g. from async Bootstrap) must never clobber a resumed live session.
	sched2.RecoverOnStartup(ctx)
	resumed, _ := st.GetTask(ctx, batch.ID)
	if resumed.Status != domain.StatusRunning {
		t.Fatalf("expected live resumed session to stay running across second RecoverOnStartup call, got %s", resumed.Status)
	}
}

func TestOrcaAndT3BidirectionalDesktopSyncAndConcurrency(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	orcaMock := &mockRunner{id: domain.StationOrca}
	t3Mock := &mockRunner{id: domain.StationT3Code}
	reg := agents.NewRegistry()
	reg.Register(orcaMock)
	reg.Register(t3Mock)

	sched := New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationOrca, Name: "Orca", Ready: true, SupportsDetach: true, EffectivePath: "orca.exe"},
		{ID: domain.StationT3Code, Name: "T3 Code", Ready: true, SupportsDetach: true, EffectivePath: "t3.cmd"},
	}
	sched.mu.Unlock()

	t1, _ := sched.CreateTask(ctx, "local", "Orca 双向同步测试", "检查桌面端卡点自动清除", "", "", 3, false)
	t2, _ := sched.CreateTask(ctx, "local", "T3 双向同步与退回测试", "检查退回增量提示词", "", "", 3, false)

	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{t1.ID}, StationID: domain.StationOrca, Strategy: "single",
	}); err != nil {
		t.Fatalf("dispatch orca: %v", err)
	}
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{t2.ID}, StationID: domain.StationT3Code, Strategy: "single",
	}); err != nil {
		t.Fatalf("dispatch t3: %v", err)
	}

	// 1. Bidirectional checkpoint sync: Orca emits checkpoint -> user answers in Orca Desktop -> EventCheckpointCleared -> EventCompleted MUST succeed!
	s1 := orcaMock.sessions[t1.ID]
	s1.emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: "term_orca_1"})
	s1.emit(agents.AgentEvent{
		Kind:       agents.EventCheckpoint,
		Checkpoint: &domain.Checkpoint{ID: "cp-orca-1", TaskID: t1.ID, RunID: s1.spec.RunID, Kind: "question", Prompt: "在桌面端确认"},
	})
	cur1, _ := st.GetTask(ctx, t1.ID)
	if cur1.Status != domain.StatusNeedsMe {
		t.Fatalf("expected StatusNeedsMe after checkpoint, got %s", cur1.Status)
	}
	s1.emit(agents.AgentEvent{Kind: agents.EventCheckpointCleared})
	cur1, _ = st.GetTask(ctx, t1.ID)
	if cur1.Status != domain.StatusRunning {
		t.Fatalf("expected StatusRunning after EventCheckpointCleared, got %s", cur1.Status)
	}
	// Heartbeat refreshes LastOutputAt & clears Stalled without step spam
	oldTime := time.Now().UTC().Add(-15 * time.Minute)
	cur1.LastOutputAt = &oldTime
	cur1.Stalled = true
	_ = st.SaveTask(ctx, *cur1)
	sched.mu.Lock()
	delete(sched.lastStepTouch, t1.ID)
	sched.mu.Unlock()
	s1.emit(agents.AgentEvent{Kind: agents.EventHeartbeat})
	cur1, _ = st.GetTask(ctx, t1.ID)
	if cur1.Stalled {
		t.Fatalf("expected EventHeartbeat to clear Stalled flag")
	}
	s1.emit(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "Orca 已完成本轮"})
	cur1, _ = st.GetTask(ctx, t1.ID)
	if cur1.Status != domain.StatusReview {
		t.Fatalf("expected StatusReview after EventCheckpointCleared + EventCompleted, got %s", cur1.Status)
	}

	// 2. Rework on same T3 Code station sends concise ResumePrompt (NOT full BuildUnifiedPrompt)
	s2 := t3Mock.sessions[t2.ID]
	s2.emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: "thread:project:1:abc"})
	s2.emit(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "初版完成"})
	if err := sched.ReviewRework(ctx, t2.ID, "请补充错误重试单测", ""); err != nil {
		t.Fatalf("ReviewRework t3: %v", err)
	}
	s2Rework := t3Mock.sessions[t2.ID]
	if s2Rework == nil || s2Rework.spec.ResumeSessionID != "thread:project:1:abc" || s2Rework.spec.ResumePrompt != "请补充错误重试单测" {
		t.Fatalf("expected concise ResumePrompt on rework, got sid=%q resumePrompt=%q", s2Rework.spec.ResumeSessionID, s2Rework.spec.ResumePrompt)
	}

	// 3. CloseTask on running T3 Code task stops the active session cleanly when entering StatusDone.
	if err := sched.CloseTask(ctx, t2.ID, "已在桌面端接管完成", false); err != nil {
		t.Fatalf("CloseTask t3: %v", err)
	}
	if !s2Rework.aborted {
		t.Fatalf("expected CloseTask on T3 Code to stop/abort active session (detached=%v aborted=%v)", s2Rework.detached, s2Rework.aborted)
	}

	// 4. Stale abortedRuns entries >10m old are pruned by watchdogTick (zero unbounded map growth)
	sched.mu.Lock()
	sched.abortedRuns["run_ancient"] = time.Now().Add(-20 * time.Minute)
	sched.mu.Unlock()
	sched.watchdogTick(ctx, time.Now())
	sched.mu.Lock()
	_, stillPresent := sched.abortedRuns["run_ancient"]
	sched.mu.Unlock()
	if stillPresent {
		t.Fatalf("expected watchdogTick to prune stale abortedRuns entry")
	}

	// 5. SendSteer on a completed StatusReview detachable session seamlessly queues & resumes with the follow-up message
	if err := sched.SendSteer(ctx, t1.ID, "再帮我顺手核对下回滚方案"); err != nil {
		t.Fatalf("SendSteer on review task failed: %v", err)
	}
	cur1, _ = st.GetTask(ctx, t1.ID)
	if cur1.Status != domain.StatusRunning {
		t.Fatalf("expected SendSteer on review task to resume running, got %s", cur1.Status)
	}
	s1Resumed := orcaMock.sessions[t1.ID]
	if s1Resumed == nil || s1Resumed.spec.ResumePrompt != "再帮我顺手核对下回滚方案" {
		t.Fatalf("expected resumed Orca session with follow-up prompt, got %+v", s1Resumed)
	}
}

func TestWatchdogNeedsMeTOCTOUAndBatchMergeDescription(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mock := &mockRunner{id: domain.StationClaude}
	reg := agents.NewRegistry()
	reg.Register(mock)
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched.NeedsMeTimeout = 10 * time.Minute
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true, EffectivePath: "claude.exe"}}
	sched.mu.Unlock()

	// 1) Watchdog must NOT abort a task that transitioned back to StatusRunning (e.g. concurrent ReplyCheckpoint)
	t1, _ := sched.CreateTask(ctx, "local", "TOCTOU 守护测试", "原始需求", "", "", 0, false)
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{t1.ID}, StationID: domain.StationClaude, Strategy: "single",
	}); err != nil {
		t.Fatalf("dispatch t1: %v", err)
	}
	sess1 := mock.sessions[t1.ID]
	if sess1 == nil {
		t.Fatalf("expected active session for t1")
	}
	// Mark NeedsMeSince in the past while status is StatusRunning (simulating freshly resumed task)
	past := time.Now().UTC().Add(-40 * time.Minute)
	_, _ = st.UpdateTask(ctx, t1.ID, func(cur *domain.Task) (bool, error) {
		cur.NeedsMeSince = &past
		cur.Status = domain.StatusRunning
		return true, nil
	})
	sched.watchdogTick(ctx, time.Now().UTC())
	if sess1.aborted {
		t.Fatalf("watchdogTick must not abort a running session")
	}
	// Now actually put it in StatusNeedsMe past timeout -> watchdog must pause and abort cleanly
	_, _ = st.UpdateTask(ctx, t1.ID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusNeedsMe
		cur.NeedsMeSince = &past
		return true, nil
	})
	sched.watchdogTick(ctx, time.Now().UTC())
	cur1, _ := st.GetTask(ctx, t1.ID)
	if cur1.Status != domain.StatusPaused || !sess1.aborted {
		t.Fatalf("expected timed-out StatusNeedsMe to pause and abort session, got status=%s aborted=%v", cur1.Status, sess1.aborted)
	}

	// 2) Batch merge must assemble subtasks' descriptions into batch.Description AND ArchiveTask must reject StatusQueued
	m1, _ := sched.CreateTask(ctx, "local", "任务甲", "甲的详细背景与验收标准", "", "", 0, false)
	m2, _ := sched.CreateTask(ctx, "local", "任务乙", "乙的接口文档与边界条件", "", "", 0, false)
	batch, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{m1.ID, m2.ID}, StationID: domain.StationClaude, Strategy: "merge",
	})
	if err != nil {
		t.Fatalf("batch dispatch: %v", err)
	}
	if !strings.Contains(batch.Description, "甲的详细背景与验收标准") || !strings.Contains(batch.Description, "乙的接口文档与边界条件") {
		t.Fatalf("expected batch.Description to include merged subtask descriptions, got %q", batch.Description)
	}

	// Verify ArchiveTask rejects StatusQueued
	qTask := domain.Task{ID: "queued-guard-1", Source: domain.SourceLocal, ExternalID: "queued-guard-1", Title: "排队任务", Status: domain.StatusQueued}
	_ = st.SaveTask(ctx, qTask)
	if err := sched.ArchiveTask(ctx, qTask.ID); err == nil {
		t.Fatalf("expected ArchiveTask to reject StatusQueued task")
	}
}

func TestStartTaskRunRehydratesAttachmentsSendSteerCleanupAndPrepareQuitIdempotent(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mock := &mockRunner{id: domain.StationClaude}
	reg := agents.NewRegistry()
	reg.Register(mock)
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: false, EffectivePath: "claude.exe"}}
	sched.mu.Unlock()

	// 1) Pre-staged attachment MUST survive UpdateTask in startTaskRun, appear in launch prompt, and be marked Delivered=true
	t1, _ := sched.CreateTask(ctx, "local", "预挂附件派发验证", "请参考附件分析", "", "", 0, false)
	if err := st.SaveAttachment(ctx, domain.Attachment{
		ID: "att_pre_1", TaskID: t1.ID, Name: "repro-stacktrace.log", StoredPath: "/tmp/repro-stacktrace.log", Delivered: false,
	}); err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{t1.ID}, StationID: domain.StationClaude, Strategy: "single",
	}); err != nil {
		t.Fatalf("dispatch t1: %v", err)
	}
	if !strings.Contains(mock.lastPrompt, "repro-stacktrace.log") {
		t.Fatalf("expected pre-staged attachment in launch prompt, got: %q", mock.lastPrompt)
	}
	atts, _ := st.ListAttachments(ctx, t1.ID)
	if len(atts) != 1 || !atts[0].Delivered {
		t.Fatalf("expected pre-staged attachment marked Delivered=true at launch, got %+v", atts)
	}

	// 2) SendSteer failure on non-detachable StatusNeedsMe must abort & remove live session handle
	sess1 := mock.sessions[t1.ID]
	sess1.detachable = false
	sess1.sendErr = context.DeadlineExceeded
	_, _ = st.UpdateTask(ctx, t1.ID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusNeedsMe
		cur.Detachable = false
		return true, nil
	})
	if err := sched.SendSteer(ctx, t1.ID, "继续执行"); err == nil {
		t.Fatalf("expected SendSteer to fail when SendInput errors")
	}
	if !sess1.aborted {
		t.Fatalf("expected failed SendSteer on non-detachable NeedsMe to abort session")
	}
	sched.mu.Lock()
	_, stillTracked := sched.sessions[t1.ID]
	sched.mu.Unlock()
	if stillTracked {
		t.Fatalf("expected failed SendSteer on non-detachable NeedsMe to delete session from s.sessions")
	}

	// 3) PrepareQuit called twice must be idempotent (second call is a safe no-op)
	sched.PrepareQuit(ctx, true)
	sched.PrepareQuit(ctx, false)
	if !sched.quitKeepDetachable.Load() {
		t.Fatalf("expected second PrepareQuit call to be a no-op preserving first policy")
	}
}

func TestSourceAwareCloseAndStatusTransitions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)

	// 1) Yunxiao task closed with explicit target status "已修复" preserves exact status name (never overwritten with "已关闭")
	yx := domain.Task{
		ID: "yx-bug-1", Source: domain.SourceYunxiao, ExternalID: "wi-1", SourceOrgID: "org-1",
		SourceLabel: "云效 · 缺陷", Title: "修复登录偶发超时", Status: domain.StatusInbox,
		SourceStatusID: "100005", SourceStatus: "待处理",
	}
	_ = st.SaveTask(ctx, yx)
	if err := sched.CloseTaskWithStatus(ctx, yx.ID, "已修复并部署测试环境", false, "29", "已修复"); err != nil {
		t.Fatalf("CloseTaskWithStatus yunxiao: %v", err)
	}
	gotYX, _ := st.GetTask(ctx, yx.ID)
	if gotYX.Status != domain.StatusDone || gotYX.SourceStatusID != "29" || gotYX.SourceStatus != "已修复" {
		t.Fatalf("expected StatusDone + 已修复, got status=%s sid=%q sname=%q", gotYX.Status, gotYX.SourceStatusID, gotYX.SourceStatus)
	}

	// Reopening via EditTask ("待处理") moves back to StatusInbox; setting "暂不修复" moves to StatusCancelled
	if _, _ = sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID: yx.ID, Title: yx.Title, StatusID: "100005", StatusName: "待处理",
	}); true {
		gotReopen, _ := st.GetTask(ctx, yx.ID)
		if gotReopen.Status != domain.StatusInbox {
			t.Fatalf("expected reopen to StatusInbox, got %s", gotReopen.Status)
		}
	}
	if _, _ = sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID: yx.ID, Title: yx.Title, StatusID: "31", StatusName: "暂不修复",
	}); true {
		gotCancel, _ := st.GetTask(ctx, yx.ID)
		if gotCancel.Status != domain.StatusCancelled {
			t.Fatalf("expected 暂不修复 -> StatusCancelled, got %s", gotCancel.Status)
		}
	}

	// 2) Pure native-dws DingTalk task (no SourceProjectID) closes cleanly even with syncRemote=true
	dt := domain.Task{
		ID: "dt-dws-1", Source: domain.SourceDingTalkDida, ExternalID: "msg-999",
		SourceLabel: "钉钉 · 研发群", Title: "排查推送延迟", Status: domain.StatusInbox,
	}
	_ = st.SaveTask(ctx, dt)
	if err := sched.CloseTaskWithStatus(ctx, dt.ID, "已群里回复确认", true, "", ""); err != nil {
		t.Fatalf("expected pure dws DingTalk close to succeed without Dida project_id error, got: %v", err)
	}
	gotDT, _ := st.GetTask(ctx, dt.ID)
	if gotDT.Status != domain.StatusDone {
		t.Fatalf("expected StatusDone for pure dws task, got %s", gotDT.Status)
	}
}

type mockYunxiaoStatusAdapter struct {
	gotStatusID   string
	gotStatusName string
	gotNote       string
}

func (m *mockYunxiaoStatusAdapter) ID() string   { return "yunxiao" }
func (m *mockYunxiaoStatusAdapter) Name() string { return "云效Mock" }
func (m *mockYunxiaoStatusAdapter) FetchOpen(context.Context, domain.AppSettings) (sources.FetchResult, error) {
	return sources.FetchResult{}, nil
}
func (m *mockYunxiaoStatusAdapter) Writeback(ctx context.Context, cfg domain.AppSettings, task domain.Task, note string) (string, error) {
	_, _, hint, err := m.WritebackWithStatus(ctx, cfg, task, note, "", "")
	return hint, err
}
func (m *mockYunxiaoStatusAdapter) WritebackWithStatus(_ context.Context, _ domain.AppSettings, _ domain.Task, note, targetStatusID, targetStatusName string) (string, string, string, error) {
	m.gotNote = note
	m.gotStatusID = targetStatusID
	m.gotStatusName = targetStatusName
	if targetStatusID == "" {
		return "29", "已修复", "", nil
	}
	return targetStatusID, targetStatusName, "", nil
}
func (m *mockYunxiaoStatusAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, task domain.Task) (domain.Task, error) {
	return task, nil
}
func (m *mockYunxiaoStatusAdapter) UpdateRemoteTask(context.Context, domain.AppSettings, domain.Task) error {
	return nil
}

func TestReviewAcceptWithStatusAndHistoryArchiving(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mockYX := &mockYunxiaoStatusAdapter{}
	sched := New(st, probe.New(), sources.NewSyncer(st, mockYX), agents.NewRegistry(), nil, nil)

	// 1) ReviewAcceptWithStatus forwards targetStatusID/Name to Yunxiao adapter and persists SourceStatus
	yxRev := domain.Task{
		ID: "yx-rev-1", Source: domain.SourceYunxiao, ExternalID: "wi-99", SourceOrgID: "org-1",
		SourceLabel: "云效 · 缺陷", Title: "图片上传失败", Status: domain.StatusReview,
		SourceStatusID: "100010", SourceStatus: "处理中",
	}
	_ = st.SaveTask(ctx, yxRev)
	if _, err := sched.ReviewAcceptWithStatus(ctx, yxRev.ID, true, "已修复上传超时", "29", "已修复"); err != nil {
		t.Fatalf("ReviewAcceptWithStatus yunxiao: %v", err)
	}
	if mockYX.gotStatusID != "29" || mockYX.gotStatusName != "已修复" {
		t.Fatalf("expected adapter to receive 29/已修复, got %q/%q", mockYX.gotStatusID, mockYX.gotStatusName)
	}
	gotYX, _ := st.GetTask(ctx, yxRev.ID)
	if gotYX.Status != domain.StatusDone || gotYX.SourceStatusID != "29" || gotYX.SourceStatus != "已修复" || gotYX.WritebackStatus != domain.WritebackSucceeded {
		t.Fatalf("unexpected persisted Yunxiao task after writeback: %+v", gotYX)
	}

	// 2) Pure native-dws DingTalk review task accepts cleanly without Dida error
	dtRev := domain.Task{
		ID: "dt-rev-1", Source: domain.SourceDingTalkDida, ExternalID: "dws-88",
		SourceLabel: "钉钉 · 研发群", Title: "核对线上日志", Status: domain.StatusReview,
	}
	_ = st.SaveTask(ctx, dtRev)
	hint, err := sched.ReviewAcceptWithStatus(ctx, dtRev.ID, true, "已确认无异常", "", "")
	if err != nil || !strings.Contains(hint, "回复钉钉") {
		t.Fatalf("expected clean hint for pure dws review accept, got hint=%q err=%v", hint, err)
	}

	// 3) AutoArchiveStaleHistory archives old finished items (>AutoArchiveDays) and skips recent & failed-writeback items
	now := time.Now().UTC()
	oldDone := now.Add(-20 * 24 * time.Hour)
	recentDone := now.Add(-2 * 24 * time.Hour)
	if err := st.SaveTask(ctx, domain.Task{
		ID: "hist-old-ok", Source: domain.SourceLocal, ExternalID: "loc-old-ok", Title: "20天前已完成",
		Status: domain.StatusDone, WritebackStatus: domain.WritebackNone, CompletedAt: &oldDone,
	}); err != nil {
		t.Fatalf("save hist-old-ok: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID: "hist-old-wbfail", Source: domain.SourceYunxiao, ExternalID: "yx-old-fail", Title: "20天前回写失败",
		Status: domain.StatusDone, WritebackStatus: domain.WritebackFailed, CompletedAt: &oldDone,
	}); err != nil {
		t.Fatalf("save hist-old-wbfail: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID: "hist-recent-ok", Source: domain.SourceLocal, ExternalID: "loc-recent-ok", Title: "2天前已完成",
		Status: domain.StatusDone, WritebackStatus: domain.WritebackNone, CompletedAt: &recentDone,
	}); err != nil {
		t.Fatalf("save hist-recent-ok: %v", err)
	}
	if n := sched.AutoArchiveStaleHistory(ctx, now); n != 1 {
		t.Fatalf("expected AutoArchiveStaleHistory to archive 1 stale item, got %d", n)
	}
	tOld, _ := st.GetTask(ctx, "hist-old-ok")
	tFail, _ := st.GetTask(ctx, "hist-old-wbfail")
	tRecent, _ := st.GetTask(ctx, "hist-recent-ok")
	if tOld.Status != domain.StatusArchived || tFail.Status != domain.StatusDone || tRecent.Status != domain.StatusDone {
		t.Fatalf("unexpected statuses after auto-archive: old=%s fail=%s recent=%s", tOld.Status, tFail.Status, tRecent.Status)
	}

	// 4) UnarchiveTask restores archived task to inbox (clearing CompletedAt) and done cleanly
	if err := sched.UnarchiveTask(ctx, "hist-old-ok", "inbox"); err != nil {
		t.Fatalf("UnarchiveTask inbox: %v", err)
	}
	tRestored, _ := st.GetTask(ctx, "hist-old-ok")
	if tRestored.Status != domain.StatusInbox || tRestored.CompletedAt != nil {
		t.Fatalf("expected restored inbox task with nil CompletedAt, got status=%s completedAt=%v", tRestored.Status, tRestored.CompletedAt)
	}

	// 5) ArchiveAllHistory archives all remaining eligible done/failed/cancelled tasks, skipping WritebackFailed
	nBatch, err := sched.ArchiveAllHistory(ctx)
	if err != nil {
		t.Fatalf("ArchiveAllHistory: %v", err)
	}
	if nBatch != 3 { // yx-rev-1, dt-rev-1, hist-recent-ok
		t.Fatalf("expected ArchiveAllHistory to archive 3 eligible tasks, got %d", nBatch)
	}
	tFailAfter, _ := st.GetTask(ctx, "hist-old-wbfail")
	if tFailAfter.Status != domain.StatusDone {
		t.Fatalf("expected WritebackFailed task to remain unarchived, got %s", tFailAfter.Status)
	}
}

func TestDingTalkWorkerAnchorAndFallbackCursor(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	sched := New(st, nil, nil, nil, nil, nil)
	w := newDingTalkWorker(sched)

	// 1. Dida-synced DingTalk task stores anchor in DingTalkAnchor even when ExternalID is Dida ID
	if err := st.SaveTask(ctx, domain.Task{
		ID:             "dt-dida-anchor",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "dida_69b01234",
		DingTalkAnchor: "dingtalk:cidOONA123:msgAnchored001",
		SourceChannel:  "钉钉 · OONA 开发沟通群",
		Title:          "确认 1.2 提测时间",
		Status:         domain.StatusInbox,
	}); err != nil {
		t.Fatalf("save anchored task: %v", err)
	}
	active := w.activeConversationCIDs(ctx)
	if !active["cidOONA123"] || !active["name:OONA 开发沟通群"] {
		t.Fatalf("expected activeConversationCIDs to include both CID from DingTalkAnchor and normalized group name, got %+v", active)
	}
	if !w.alreadyProcessed(ctx, "cidOONA123", "msgAnchored001") {
		t.Fatalf("expected alreadyProcessed to detect msgID in DingTalkAnchor")
	}
	if w.alreadyProcessed(ctx, "cidOONA123", "msgUnseen999") {
		t.Fatalf("expected unseen msgID not to be marked alreadyProcessed")
	}
	if normalizeDingTalkChannelName("钉钉 · 单聊") != "" || normalizeDingTalkChannelName("钉钉 · OONA 开发沟通群") != "OONA 开发沟通群" {
		t.Fatalf("unexpected normalizeDingTalkChannelName output")
	}

	// 2. Fallback cursor: first run looks back 4h; persisted cursor uses cursor-5m overlap; manual looks back 24h
	now := time.Date(2026, 11, 30, 9, 15, 0, 0, time.Local)
	firstSince := w.computeFallbackSince(ctx, now, false)
	if diff := now.Sub(firstSince); diff < 3*time.Hour+59*time.Minute || diff > 4*time.Hour+1*time.Minute {
		t.Fatalf("expected first-run lookback ~4h, got %v", diff)
	}
	cursorAt := now.Add(-20 * time.Minute)
	if err := st.SetKV(ctx, dtFallbackCursorKVKey, cursorAt.Format(time.RFC3339)); err != nil {
		t.Fatalf("SetKV cursor: %v", err)
	}
	nextSince := w.computeFallbackSince(ctx, now, false)
	if diff := cursorAt.Sub(nextSince); diff < 4*time.Minute+59*time.Second || diff > 5*time.Minute+1*time.Second {
		t.Fatalf("expected persisted cursor to apply 5m safety overlap, got %v", diff)
	}
	manualSince := w.computeFallbackSince(ctx, now, true)
	if diff := now.Sub(manualSince); diff < 23*time.Hour+59*time.Minute || diff > 24*time.Hour+1*time.Minute {
		t.Fatalf("expected manual fallback lookback ~24h, got %v", diff)
	}
}

func TestReconcileDesktopSessionsOnStartup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.MaxConcurrency = 4
		return nil
	})

	orcaMock := &mockRunner{id: domain.StationOrca}
	reg := agents.NewRegistry()
	reg.Register(orcaMock)

	sched := New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationOrca, Name: "Orca", Ready: true, SupportsDetach: true, EffectivePath: "/fake/orca"},
	}
	sched.mu.Unlock()

	// Seed 4 realistic persisted tasks before restart:
	// 1) was running -> RecoverOnStartup pauses it -> actually still working in Orca -> must auto-reattach (running)
	// 2) was running -> RecoverOnStartup pauses it -> actually finished in Orca with same summary -> must move to review
	// 3) was review -> user started new turn in Orca while StarHelm closed (waiting) -> must auto-reattach (running)
	// 4) was running -> RecoverOnStartup pauses it -> Orca tab unreachable/not found -> must stay paused safely
	seed := []domain.Task{
		{
			ID: "orca_still_working", Source: domain.SourceLocal, ExternalID: "ow1", Title: "仍在运行的 Orca 任务",
			Status: domain.StatusRunning, StationID: domain.StationOrca, StationName: "Orca",
			Detachable: true, SessionID: "term_working_1",
		},
		{
			ID: "orca_done_while_down", Source: domain.SourceLocal, ExternalID: "od1", Title: "重启期间完成的 Orca 任务",
			Status: domain.StatusRunning, StationID: domain.StationOrca, StationName: "Orca",
			Detachable: true, SessionID: "term_done_1", Summary: "旧摘要不变",
		},
		{
			ID: "orca_review_resumed", Source: domain.SourceLocal, ExternalID: "or1", Title: "验收中在桌面端继续对话的任务",
			Status: domain.StatusReview, StationID: domain.StationOrca, StationName: "Orca",
			Detachable: true, SessionID: "term_waiting_1",
		},
		{
			ID: "orca_not_found", Source: domain.SourceLocal, ExternalID: "on1", Title: "桌面端未启动的任务",
			Status: domain.StatusRunning, StationID: domain.StationOrca, StationName: "Orca",
			Detachable: true, SessionID: "term_missing_1",
		},
	}
	for _, tk := range seed {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	sched.inspectDesktopFn = func(_ context.Context, _ domain.StationID, _ string, sid string) (agents.DesktopSessionInfo, error) {
		switch sid {
		case "term_working_1":
			return agents.DesktopSessionInfo{Found: true, State: "working", LiveScreen: "line1\nworking now..."}, nil
		case "term_done_1":
			return agents.DesktopSessionInfo{Found: true, State: "done", LatestMessage: "旧摘要不变", LiveScreen: "line1\nall done!"}, nil
		case "term_waiting_1":
			return agents.DesktopSessionInfo{Found: true, State: "waiting", LiveScreen: "Question 1/1: 请确认\n> 1. [ ] 方案A"}, nil
		case "term_missing_1":
			return agents.DesktopSessionInfo{Found: false, State: "done"}, nil
		default:
			return agents.DesktopSessionInfo{Found: false}, nil
		}
	}

	sched.RecoverOnStartup(ctx)
	// Orca running tasks must stay visibly running ("正在自动重连…") rather than flashing paused on restart!
	preT1, _ := st.GetTask(ctx, "orca_still_working")
	if preT1.Status != domain.StatusRunning || preT1.Phase != "正在自动重连…" {
		t.Fatalf("expected orca_still_working to stay running/reconnecting on RecoverOnStartup, got %s (%s)", preT1.Status, preT1.Phase)
	}
	needRetry := sched.reconcileDesktopPass(ctx, true)
	if !needRetry {
		t.Fatalf("expected needRetry=true because term_missing_1 was not found")
	}

	t1, _ := st.GetTask(ctx, "orca_still_working")
	if t1.Status != domain.StatusRunning {
		t.Fatalf("expected orca_still_working to auto-reattach to running, got %s (phase=%s)", t1.Status, t1.Phase)
	}
	if sched.sessions["orca_still_working"] == nil {
		t.Fatalf("expected live watcher session mounted for orca_still_working")
	}
	t2, _ := st.GetTask(ctx, "orca_done_while_down")
	if t2.Status != domain.StatusReview {
		t.Fatalf("expected orca_done_while_down to align to review even without summary change, got %s (phase=%s)", t2.Status, t2.Phase)
	}
	if !strings.Contains(t2.LiveScreen, "all done!") {
		t.Fatalf("expected orca_done_while_down LiveScreen refreshed, got %q", t2.LiveScreen)
	}
	t3, _ := st.GetTask(ctx, "orca_review_resumed")
	if t3.Status != domain.StatusRunning {
		t.Fatalf("expected orca_review_resumed (waiting in Orca) to auto-reattach to running, got %s (phase=%s)", t3.Status, t3.Phase)
	}
	// After retries exhaust, unreachable desktop task gracefully settles to StatusPaused so no ghost slot leaks
	sched.settleUnreachableStartupDesktopTasks(ctx)
	t4, _ := st.GetTask(ctx, "orca_not_found")
	if t4.Status != domain.StatusPaused {
		t.Fatalf("expected unreachable orca_not_found to settle safely to paused after retries, got %s", t4.Status)
	}
}

func TestCloseDesktopSessionOnAcceptAndClose(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	reg.Register(&mockRunner{id: domain.StationOrca})
	reg.Register(&mockRunner{id: domain.StationT3Code})

	sched := New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationOrca, Name: "Orca", Ready: true, SupportsDetach: true, EffectivePath: "/fake/orca"},
		{ID: domain.StationT3Code, Name: "T3 Code", Ready: true, SupportsDetach: true, EffectivePath: "/fake/t3"},
	}
	sched.mu.Unlock()

	closedCh := make(chan string, 4)
	sched.closeDesktopFn = func(_ context.Context, stationID domain.StationID, _ string, req agents.OrcaRecoveryRequest) error {
		closedCh <- string(stationID) + ":" + req.SessionID
		return nil
	}

	_ = st.SaveTask(ctx, domain.Task{
		ID: "orca_accept", Source: domain.SourceLocal, ExternalID: "oa1", Title: "验收关闭Orca",
		Status: domain.StatusReview, StationID: domain.StationOrca, StationName: "Orca",
		Detachable: true, SessionID: "term_close_1", OrcaPaneKey: "tab1:leaf1",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t3_close", Source: domain.SourceLocal, ExternalID: "tc1", Title: "完成关闭T3",
		Status: domain.StatusReview, StationID: domain.StationT3Code, StationName: "T3 Code",
		Detachable: true, SessionID: "thread_close_2",
	})

	if _, err := sched.ReviewAccept(ctx, "orca_accept", false, ""); err != nil {
		t.Fatalf("ReviewAccept: %v", err)
	}
	if err := sched.CloseTask(ctx, "t3_close", "已完成", false); err != nil {
		t.Fatalf("CloseTask: %v", err)
	}

	got := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for len(got) < 2 {
		select {
		case item := <-closedCh:
			got[item] = true
		case <-deadline:
			t.Fatalf("timed out waiting for closeDesktopFn calls, got %+v", got)
		}
	}
	if !got["orca:term_close_1"] || !got["t3code:thread_close_2"] {
		t.Fatalf("unexpected closed sessions: %+v", got)
	}
}

func TestBatchTaskCompletionPropagatesToAllSubtasks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)

	// Case 1: ReviewAccept (local-only writeback=false) must still mark ALL original subtasks StatusDone & Done=true.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_a", Source: domain.SourceLocal, ExternalID: "sa", Title: "子任务 A",
		Status: domain.StatusArchived, ParentBatchID: "batch_accept",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_b", Source: domain.SourceDingTalkDida, ExternalID: "dingtalk:cid1:msg1", Title: "子任务 B（钉钉直收）",
		Status: domain.StatusArchived, ParentBatchID: "batch_accept",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "batch_accept", Source: domain.SourceLocal, ExternalID: "batch_accept", Title: "批处理：子任务 A 等 2 项",
		Status: domain.StatusReview,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "sub_a", Title: "子任务 A", SourceLbl: "本地"},
			{TaskID: "sub_b", Title: "子任务 B（钉钉直收）", SourceLbl: "钉钉"},
		},
	})

	if _, err := sched.ReviewAccept(ctx, "batch_accept", false, "全部验证通过"); err != nil {
		t.Fatalf("ReviewAccept batch_accept: %v", err)
	}
	for _, id := range []string{"sub_a", "sub_b"} {
		sub, _ := st.GetTask(ctx, id)
		if sub == nil || sub.Status != domain.StatusDone || sub.CompletedAt == nil {
			t.Fatalf("expected subtask %s to follow StatusDone after batch ReviewAccept, got %+v", id, sub)
		}
	}
	parent, _ := st.GetTask(ctx, "batch_accept")
	if !parent.Subtasks[0].Done || !parent.Subtasks[1].Done {
		t.Fatalf("expected all parent subtask refs marked Done=true, got %+v", parent.Subtasks)
	}

	// Case 2: CloseTaskWithSubtasks with partial selection marks checked done and returns unchecked to StatusInbox!
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_c", Source: domain.SourceLocal, ExternalID: "sc", Title: "子任务 C（已完成）",
		Status: domain.StatusArchived, ParentBatchID: "batch_close",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_d", Source: domain.SourceLocal, ExternalID: "sd", Title: "子任务 D（未完成退回）",
		Status: domain.StatusArchived, ParentBatchID: "batch_close",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "batch_close", Source: domain.SourceLocal, ExternalID: "batch_close", Title: "批处理：子任务 C 等 2 项",
		Status: domain.StatusRunning,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "sub_c", Title: "子任务 C（已完成）", SourceLbl: "本地"},
			{TaskID: "sub_d", Title: "子任务 D（未完成退回）", SourceLbl: "本地"},
		},
	})
	if err := sched.CloseTaskWithSubtasks(ctx, "batch_close", "手工完结", false, "", "", []string{"sub_c"}, true); err != nil {
		t.Fatalf("CloseTaskWithSubtasks batch_close: %v", err)
	}
	subC, _ := st.GetTask(ctx, "sub_c")
	if subC == nil || subC.Status != domain.StatusDone || subC.CompletedAt == nil {
		t.Fatalf("expected checked subtask sub_c to follow StatusDone, got %+v", subC)
	}
	subD, _ := st.GetTask(ctx, "sub_d")
	if subD == nil || subD.Status != domain.StatusInbox || subD.ParentBatchID != "" {
		t.Fatalf("expected unchecked subtask sub_d to return to StatusInbox, got %+v", subD)
	}
	batchClose, _ := st.GetTask(ctx, "batch_close")
	if !batchClose.Subtasks[0].Done || batchClose.Subtasks[1].Done {
		t.Fatalf("expected Done=[true, false], got %+v", batchClose.Subtasks)
	}

	// Case 3: Archiving completed batch task archives its completed subtasks too.
	if err := sched.ArchiveTask(ctx, "batch_accept"); err != nil {
		t.Fatalf("ArchiveTask batch_accept: %v", err)
	}
	subAArch, _ := st.GetTask(ctx, "sub_a")
	if subAArch == nil || subAArch.Status != domain.StatusArchived {
		t.Fatalf("expected sub_a to archive alongside parent batch, got %+v", subAArch)
	}
}

func TestResetTaskToInboxClosesSessionAndClearsState(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	reg := agents.NewRegistry()
	pr := probe.New()
	sy := sources.NewSyncer(st)
	sched := New(st, pr, sy, reg, nil, nil)
	sched.stations = []domain.StationProbe{
		{ID: domain.StationOrca, Name: "Orca", Ready: true, EffectivePath: "orca.exe"},
	}

	var (
		closedMu  sync.Mutex
		closedReq agents.OrcaRecoveryRequest
		closedCh  = make(chan struct{}, 1)
	)
	sched.closeDesktopFn = func(_ context.Context, _ domain.StationID, _ string, req agents.OrcaRecoveryRequest) error {
		closedMu.Lock()
		closedReq = req
		closedMu.Unlock()
		select {
		case closedCh <- struct{}{}:
		default:
		}
		return nil
	}

	_ = st.SaveTask(ctx, domain.Task{
		ID:             "task_lost_ctx",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "dt:1",
		Title:          "梳理推荐系统已接入的API接口",
		Status:         domain.StatusReview,
		StationID:      domain.StationOrca,
		StationName:    "Orca",
		ActiveRunID:    "run-old-1",
		SessionID:      "orca_pty:pane-42",
		OrcaPaneKey:    "pane-42",
		OrcaSessionID:  "sess-42",
		OrcaWorktreeID: "wt-42",
		WorkspacePath:  "D:/work/repo",
		BranchName:     "feat/old",
		Phase:          "已就绪",
		Summary:        "上下文丢失",
		LastError:      "stale",
	})
	_ = st.SaveTaskScreen(ctx, "task_lost_ctx", "Antigravity CLI 1.5.20 blank prompt")
	_, _ = st.AppendStep(ctx, domain.StepEvent{TaskID: "task_lost_ctx", RunID: "run-old-1", Kind: "OUT", Title: "old output"})

	sess := &mockSession{sid: "orca_pty:pane-42", detachable: true}
	sched.mu.Lock()
	sched.sessions["task_lost_ctx"] = sess
	sched.activeRunID["task_lost_ctx"] = "run-old-1"
	sched.liveScreens["task_lost_ctx"] = "Antigravity CLI 1.5.20 blank prompt"
	sched.mu.Unlock()

	if err := sched.ResetTaskToInbox(ctx, "task_lost_ctx"); err != nil {
		t.Fatalf("ResetTaskToInbox: %v", err)
	}
	sess.mu.Lock()
	wasAborted := sess.aborted
	sess.mu.Unlock()
	if !wasAborted {
		t.Fatalf("expected active session handle Abort() to be called")
	}
	select {
	case <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected closeDesktopFn to be invoked for Orca session")
	}
	closedMu.Lock()
	gotReq := closedReq
	closedMu.Unlock()
	if gotReq.SessionID != "orca_pty:pane-42" || gotReq.OrcaPaneKey != "pane-42" || gotReq.OrcaSessionID != "sess-42" {
		t.Fatalf("expected original Orca handles passed to closeDesktopFn, got %+v", gotReq)
	}

	got, err := st.GetTask(ctx, "task_lost_ctx")
	if err != nil || got == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != domain.StatusInbox {
		t.Fatalf("expected StatusInbox, got %s", got.Status)
	}
	if got.SessionID != "" || got.OrcaPaneKey != "" || got.OrcaSessionID != "" || got.OrcaWorktreeID != "" || got.ActiveRunID != "" || got.WorkspacePath != "" || got.Summary != "" || got.LastError != "" {
		t.Fatalf("expected stale session/run fields cleared, got %+v", got)
	}
	if scr, _ := st.GetTaskScreen(ctx, "task_lost_ctx"); scr != "" {
		t.Fatalf("expected task screen cleared, got %q", scr)
	}
	if len(got.Steps) != 0 {
		t.Fatalf("expected old steps cleared, got %d", len(got.Steps))
	}
}

func TestLifecycleClosureGuards(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)

	// 1. EditTask title-only change on a running task with stale SourceStatus="closed_at_source" must NOT kill it.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "run_edit_1", Source: domain.SourceYunxiao, ExternalID: "yx-1", Title: "原标题",
		Status: domain.StatusRunning, SourceStatusID: "closed_at_source", SourceStatus: "closed_at_source",
	})
	if _, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID: "run_edit_1", Title: "新标题", StatusID: "closed_at_source", StatusName: "closed_at_source",
	}); err != nil {
		t.Fatalf("EditTask run_edit_1: %v", err)
	}
	gotRun, _ := st.GetTask(ctx, "run_edit_1")
	if gotRun == nil || gotRun.Status != domain.StatusRunning || gotRun.Title != "新标题" {
		t.Fatalf("expected running task preserved after title edit, got %+v", gotRun)
	}

	// 2. EditTask title-only change on a done batch must NOT clobber an unchecked subtask returned to inbox.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_unchecked", Source: domain.SourceLocal, ExternalID: "su", Title: "未勾选子项",
		Status: domain.StatusInbox, ParentBatchID: "",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "batch_done_edit", Source: domain.SourceLocal, ExternalID: "bde", Title: "已完成批次",
		Status: domain.StatusDone, SourceStatusID: "done", SourceStatus: "已完成",
		Subtasks: []domain.BatchSubtask{{TaskID: "sub_unchecked", Title: "未勾选子项", Done: false}},
	})
	if _, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID: "batch_done_edit", Title: "已完成批次（改名）", StatusID: "done", StatusName: "已完成",
	}); err != nil {
		t.Fatalf("EditTask batch_done_edit: %v", err)
	}
	gotUnchecked, _ := st.GetTask(ctx, "sub_unchecked")
	if gotUnchecked == nil || gotUnchecked.Status != domain.StatusInbox {
		t.Fatalf("expected unchecked subtask to stay StatusInbox, got %+v", gotUnchecked)
	}

	// 3. AbortTask on batch dismantles empty batch & prevents UnarchiveTask from duplicating subtasks.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_ab_1", Source: domain.SourceLocal, ExternalID: "sab1", Title: "子项1",
		Status: domain.StatusArchived, ParentBatchID: "batch_ab",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "batch_ab", Source: domain.SourceLocal, ExternalID: "bab", Title: "运行中批次",
		Status: domain.StatusRunning, Subtasks: []domain.BatchSubtask{{TaskID: "sub_ab_1", Title: "子项1"}},
	})
	if err := sched.AbortTask(ctx, "batch_ab"); err != nil {
		t.Fatalf("AbortTask batch_ab: %v", err)
	}
	subAb, _ := st.GetTask(ctx, "sub_ab_1")
	if subAb == nil || subAb.Status != domain.StatusInbox || subAb.ParentBatchID != "" {
		t.Fatalf("expected aborted batch child restored to inbox, got %+v", subAb)
	}
	bAb, _ := st.GetTask(ctx, "batch_ab")
	if bAb == nil || bAb.Status != domain.StatusArchived || !bAb.ManuallyArchived {
		t.Fatalf("expected empty aborted batch archived cleanly, got %+v", bAb)
	}
	if err := sched.UnarchiveTask(ctx, "batch_ab", "inbox"); err == nil {
		t.Fatalf("expected UnarchiveTask to reject aborted dismantled empty batch")
	}

	// 4. Archiving an unfinished batch (review) must restore its hidden subtasks to inbox.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_rev_1", Source: domain.SourceLocal, ExternalID: "srev1", Title: "待验收子项",
		Status: domain.StatusArchived, ParentBatchID: "batch_rev_arch",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "batch_rev_arch", Source: domain.SourceLocal, ExternalID: "bra", Title: "待验收批次",
		Status: domain.StatusReview, Subtasks: []domain.BatchSubtask{{TaskID: "sub_rev_1", Title: "待验收子项"}},
	})
	if err := sched.ArchiveTask(ctx, "batch_rev_arch"); err != nil {
		t.Fatalf("ArchiveTask batch_rev_arch: %v", err)
	}
	subRev, _ := st.GetTask(ctx, "sub_rev_1")
	if subRev == nil || subRev.Status != domain.StatusInbox || subRev.ParentBatchID != "" {
		t.Fatalf("expected unfinished archived batch child restored to inbox, got %+v", subRev)
	}
	if err := sched.UnarchiveTask(ctx, "batch_rev_arch", "inbox"); err == nil {
		t.Fatalf("expected UnarchiveTask to reject dismantled batch")
	}
	if err := sched.ResetTaskToInbox(ctx, "batch_rev_arch"); err == nil {
		t.Fatalf("expected ResetTaskToInbox to reject archived task")
	}

	// 5. Crash-stranded StatusDone + WritebackPending recovers to WritebackFailed on startup.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "done_wb_pending", Source: domain.SourceDida, ExternalID: "dida-1", Title: "中断回写任务",
		Status: domain.StatusDone, WritebackStatus: domain.WritebackPending,
	})
	sched.RecoverOnStartup(ctx)
	wbRec, _ := st.GetTask(ctx, "done_wb_pending")
	if wbRec == nil || wbRec.WritebackStatus != domain.WritebackFailed {
		t.Fatalf("expected WritebackPending recovered to WritebackFailed, got %+v", wbRec)
	}

	// 6. ResetTaskToInbox clears writeback_ledger so future writebacks are not skipped.
	_ = st.RecordWritebackSuccess(ctx, "dida365:dida-1:done_wb_pending", "done_wb_pending", domain.SourceDida, "dida-1", "done")
	if err := sched.ResetTaskToInbox(ctx, "done_wb_pending"); err != nil {
		t.Fatalf("ResetTaskToInbox done_wb_pending: %v", err)
	}
	hasKey, _ := st.HasWritebackKey(ctx, "dida365:dida-1:done_wb_pending")
	if hasKey {
		t.Fatalf("expected writeback_ledger cleared on ResetTaskToInbox")
	}

	// 7. Burst coalescing merges Owen's 3-message DM burst within 3 minutes into ONE triage event preserving all MsgIDs.
	burst := coalesceDingTalkBurstEvents([]dingTalkQueuedEvent{
		{kind: "direct", prio: 2, meta: sources.DingTalkEventMeta{CID: "cidOwen", Sender: "Owen", MsgID: "m1", CreatedAt: "2026-11-30 17:14:01", Text: "当前推荐这边写入是写到测试环境中"}},
		{kind: "direct", prio: 2, meta: sources.DingTalkEventMeta{CID: "cidOwen", Sender: "Owen", MsgID: "m2", CreatedAt: "2026-11-30 17:14:08", Text: "因为之前在测试环境嘛"}},
		{kind: "direct", prio: 2, meta: sources.DingTalkEventMeta{CID: "cidOwen", Sender: "Owen", MsgID: "m3", CreatedAt: "2026-11-30 17:14:15", Text: "现在线上环境数据获取是在哪里获取呀"}},
	})
	if len(burst) != 1 || burst[0].meta.MsgID != "m3" || len(burst[0].extraMsgIDs) != 2 {
		t.Fatalf("expected 3-message burst coalesced into 1 event with 2 extraMsgIDs, got %+v", burst)
	}
	if !strings.Contains(burst[0].meta.Text, "测试环境中") || !strings.Contains(burst[0].meta.Text, "线上环境数据获取") {
		t.Fatalf("expected merged text to preserve all burst lines, got %q", burst[0].meta.Text)
	}
}

func TestSeamlessExternalAutoSync(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var stateChanges atomic.Int32
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, _ any) {
		if ev == "state:changed" {
			stateChanges.Add(1)
		}
	})

	_ = st.SaveTask(ctx, domain.Task{
		ID:          "codex_ext_1",
		Source:      domain.SourceLocal,
		ExternalID:  "cx-1",
		Title:       "Codex 双向无感同步测试",
		Status:      domain.StatusReview,
		StationID:   domain.StationCodex,
		StationName: "Codex",
		SessionID:   "019d3e11-test-codex",
		Summary:     "第一轮结果",
		Phase:       "待验收",
		Detachable:  true,
	})

	var (
		mu       sync.Mutex
		mockInfo = agents.DesktopSessionInfo{Found: true, State: "done", LatestMessage: "第一轮结果"}
	)
	sched.inspectDesktopFn = func(_ context.Context, _ domain.StationID, _ string, _ string) (agents.DesktopSessionInfo, error) {
		mu.Lock()
		defer mu.Unlock()
		return mockInfo, nil
	}

	// 1. No-op sync MUST NOT emit state:changed (zero idle UI churn!)
	if _, _, err := sched.syncDesktopSessionInternal(ctx, "codex_ext_1", false, true, true, true); err != nil {
		t.Fatalf("no-op sync: %v", err)
	}
	if got := stateChanges.Load(); got != 0 {
		t.Fatalf("expected 0 state:changed events on no-op sync, got %d", got)
	}

	// 2. External Codex desktop starts a new turn -> mirrors passively to StatusRunning WITHOUT spawning a second runner
	mu.Lock()
	mockInfo = agents.DesktopSessionInfo{Found: true, State: "working", LatestMessage: "第一轮结果"}
	mu.Unlock()
	if _, _, err := sched.syncDesktopSessionInternal(ctx, "codex_ext_1", false, true, true, true); err != nil {
		t.Fatalf("working sync: %v", err)
	}
	gotWorking, _ := st.GetTask(ctx, "codex_ext_1")
	if gotWorking == nil || gotWorking.Status != domain.StatusRunning || gotWorking.Phase != "外部会话执行中（自动同步）" {
		t.Fatalf("expected passive StatusRunning mirror for external Codex turn, got %+v", gotWorking)
	}
	if stateChanges.Load() == 0 {
		t.Fatalf("expected state:changed when external session transitioned to running")
	}

	// 3. External Codex finishes turn -> SetFocusedTask catches up automatically to StatusReview + appends OUT step
	sched.desktopStartupReady.Store(true)
	mu.Lock()
	mockInfo = agents.DesktopSessionInfo{Found: true, State: "done", LatestMessage: "第二轮：桌面端自动同步成功"}
	mu.Unlock()
	sched.SetFocusedTask(ctx, "codex_ext_1")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.GetTask(ctx, "codex_ext_1")
		if cur != nil && cur.Status == domain.StatusReview && cur.Summary == "第二轮：桌面端自动同步成功" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	gotDone, _ := st.GetTask(ctx, "codex_ext_1")
	if gotDone == nil || gotDone.Status != domain.StatusReview || gotDone.Summary != "第二轮：桌面端自动同步成功" {
		t.Fatalf("expected SetFocusedTask to auto-sync Codex reply to StatusReview, got %+v", gotDone)
	}
	foundStep := false
	for _, step := range gotDone.Steps {
		if step.Kind == "OUT" && strings.Contains(step.Title, "桌面端自动同步成功") {
			foundStep = true
			break
		}
	}
	if !foundStep {
		t.Fatalf("expected appended OUT step from automatic external sync, got %+v", gotDone.Steps)
	}

	// 4. Verify tryAcquireAutoReopen enforces cooldown + backoff and resets cleanly
	if !sched.tryAcquireAutoReopen("orca_cool_1") {
		t.Fatalf("first tryAcquireAutoReopen should be allowed")
	}
	if sched.tryAcquireAutoReopen("orca_cool_1") {
		t.Fatalf("second immediate tryAcquireAutoReopen should be blocked by cooldown")
	}
	sched.resetAutoReopenBackoff("orca_cool_1")
	if !sched.tryAcquireAutoReopen("orca_cool_1") {
		t.Fatalf("tryAcquireAutoReopen should succeed after resetAutoReopenBackoff")
	}

	// 5. Idle Orca sync with UNCHANGED LiveScreen MUST NOT emit state:changed or churn SQLite (prevLiveScreen guard)
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "orca_idle_screen_1",
		Source:      domain.SourceLocal,
		ExternalID:  "orca-idle-1",
		Title:       "Orca 静止画面零刷新测试",
		Status:      domain.StatusReview,
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "orca_pty:pane-99",
		Summary:     "已完成",
		Phase:       "待验收",
		Detachable:  true,
	})
	_ = st.SaveTaskScreen(ctx, "orca_idle_screen_1", "claude > same idle screen")
	mu.Lock()
	mockInfo = agents.DesktopSessionInfo{
		Found:         true,
		State:         "done",
		LatestMessage: "已完成",
		LiveScreen:    "claude > same idle screen",
	}
	mu.Unlock()
	beforeIdle := stateChanges.Load()
	if _, _, err := sched.syncDesktopSessionInternal(ctx, "orca_idle_screen_1", false, true, true, true); err != nil {
		t.Fatalf("idle orca screen sync: %v", err)
	}
	if afterIdle := stateChanges.Load(); afterIdle != beforeIdle {
		t.Fatalf("expected 0 state:changed events when LiveScreen is unchanged, got delta=%d", afterIdle-beforeIdle)
	}
}

func TestBidirectionalSyncAntiFlapAndSessionAutoRecovery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	orcaMock := &mockRunner{id: domain.StationOrca}
	reg.Register(orcaMock)

	notif := &mockNotifier{}
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, notif, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationOrca, Name: "Orca", Ready: true, SupportsDetach: true, EffectivePath: "orca.exe"},
		{ID: domain.StationCodex, Name: "Codex", Ready: true, SupportsDetach: true},
	}
	sched.mu.Unlock()

	var mockMu sync.Mutex
	mockResponses := map[string]agents.DesktopSessionInfo{}
	sched.inspectDesktopFn = func(_ context.Context, _ domain.StationID, _, sid string) (agents.DesktopSessionInfo, error) {
		mockMu.Lock()
		defer mockMu.Unlock()
		return mockResponses[sid], nil
	}

	// 1. Stage-2 Orca Reopened while StatusRunning -> transitions to StatusPaused (NEVER StatusReview!), clears stale OrcaSessionID, plays 0 sounds!
	if err := st.SaveTask(ctx, domain.Task{
		ID:            "orca_reopen_running",
		Source:        domain.SourceLocal,
		ExternalID:    "ext-reopen-running",
		Title:         "运行中被关闭的 Orca 任务",
		Status:        domain.StatusRunning,
		StationID:     domain.StationOrca,
		StationName:   "Orca",
		SessionID:     "term_old_1",
		OrcaSessionID: "osid_old_stale",
		Phase:         "正在执行",
		Detachable:    true,
	}); err != nil {
		t.Fatalf("save task 1: %v", err)
	}
	mockMu.Lock()
	mockResponses["term_old_1"] = agents.DesktopSessionInfo{
		Found:         true,
		State:         "done",
		SessionID:     "term_new_reopened_1",
		OrcaPaneKey:   "tab_new:leaf_1",
		OrcaSessionID: "",
		Rebound:       true,
		Reopened:      true,
	}
	mockMu.Unlock()
	upd, _, err := sched.syncDesktopSessionInternal(ctx, "orca_reopen_running", true, true, true, false)
	if err != nil {
		t.Fatalf("sync reopen running: %v", err)
	}
	if upd.Status != domain.StatusPaused || upd.Phase != "终端已自动恢复，待继续" {
		t.Fatalf("reopened running task must become paused (not review!), got status=%s phase=%q", upd.Status, upd.Phase)
	}
	if upd.SessionID != "term_new_reopened_1" || upd.OrcaSessionID != "" {
		t.Fatalf("expected new handle & cleared stale OrcaSessionID, got sid=%q osid=%q", upd.SessionID, upd.OrcaSessionID)
	}

	// 2. Stage-2 Orca Reopened while StatusNeedsMe -> transitions to StatusPaused ("终端已自动恢复，待继续"), preserves ActiveCheckpoint,
	//    and on Tick 2 (Stage-0 alive, idle/done) stays StatusPaused instead of falsely promoting to StatusReview!
	cp := &domain.Checkpoint{ID: "cp_keep_1", TaskID: "orca_reopen_needsme", Kind: "question", Title: "请确认", Prompt: "继续吗？"}
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "orca_reopen_needsme",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-reopen-needsme",
		Title:       "待我处理中被关闭的 Orca 任务",
		Status:      domain.StatusNeedsMe,
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_old_2",
		Phase:       "待我处理",
		Detachable:  true,
	}); err != nil {
		t.Fatalf("save task 2: %v", err)
	}
	_ = st.SaveCheckpoint(ctx, *cp)
	mockMu.Lock()
	mockResponses["term_old_2"] = agents.DesktopSessionInfo{
		Found:       true,
		State:       "done",
		SessionID:   "term_new_reopened_2",
		OrcaPaneKey: "tab_new:leaf_2",
		Rebound:     true,
		Reopened:    true,
	}
	mockResponses["term_new_reopened_2"] = agents.DesktopSessionInfo{
		Found:       true,
		State:       "done",
		SessionID:   "term_new_reopened_2",
		OrcaPaneKey: "tab_new:leaf_2",
	}
	mockMu.Unlock()
	upd2, _, err := sched.syncDesktopSessionInternal(ctx, "orca_reopen_needsme", true, true, true, false)
	if err != nil {
		t.Fatalf("sync reopen needs_me: %v", err)
	}
	if upd2.Status != domain.StatusPaused || upd2.Phase != "终端已自动恢复，待继续" {
		t.Fatalf("reopened needs_me task must pause cleanly (not review!), got status=%s phase=%q", upd2.Status, upd2.Phase)
	}
	if gotCP, _ := st.ActiveCheckpoint(ctx, "orca_reopen_needsme"); gotCP == nil || gotCP.ID != "cp_keep_1" {
		t.Fatalf("reopened needs_me task must preserve ActiveCheckpoint, got %+v", gotCP)
	}
	// Tick 2 on the freshly reopened idle terminal MUST stay paused and keep checkpoint!
	upd2Tick2, _, err := sched.syncDesktopSessionInternal(ctx, "orca_reopen_needsme", true, true, true, false)
	if err != nil {
		t.Fatalf("sync reopen needs_me tick2: %v", err)
	}
	if upd2Tick2.Status != domain.StatusPaused {
		t.Fatalf("tick 2 after reopen must stay paused (never falsely promote to review!), got %s", upd2Tick2.Status)
	}

	// 3. 30-min watchdog auto-pause ("超时已暂停") MUST NOT ping-pong back to StatusQueued when desktop stays "waiting" (even with LatestMessage != cur.Summary)!
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "orca_timeout_paused",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-timeout-paused",
		Title:       "超时暂停的任务",
		Status:      domain.StatusPaused,
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_wait_3",
		Phase:       "超时已暂停",
		Detachable:  true,
	}); err != nil {
		t.Fatalf("save task 3: %v", err)
	}
	mockMu.Lock()
	mockResponses["term_wait_3"] = agents.DesktopSessionInfo{
		Found:         true,
		State:         "waiting",
		LatestMessage: "请确认是否继续执行？（Turn 1 summary was empty）",
	}
	mockMu.Unlock()
	upd3, _, err := sched.syncDesktopSessionInternal(ctx, "orca_timeout_paused", false, true, true, false)
	if err != nil {
		t.Fatalf("sync timeout paused: %v", err)
	}
	if upd3.Status != domain.StatusPaused {
		t.Fatalf("timeout-paused task must NOT ping-pong to queued on waiting state with LatestMessage, got %s", upd3.Status)
	}

	// 4. Zero-output reattach from StatusReview MUST NOT play completed sound or overwrite real Summary!
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "orca_review_bounce",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-review-bounce",
		Title:       "已完成待验收任务",
		Status:      domain.StatusRunning,
		ActiveRunID: "run_bounce_1",
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_rev_4",
		Summary:     "真实的详细交付摘要内容",
		Phase:       "正在重连桌面端实时追踪",
	}); err != nil {
		t.Fatalf("save task 4: %v", err)
	}
	sched.mu.Lock()
	sched.activeRunID["orca_review_bounce"] = "run_bounce_1"
	sched.reattachRuns["run_bounce_1"] = reattachRunMeta{fromReview: true, prevSummary: "真实的详细交付摘要内容"}
	sched.mu.Unlock()
	soundsBefore := len(notif.sounds)
	sched.handleAgentEvent("orca_review_bounce", "run_bounce_1", agents.AgentEvent{
		Kind:    agents.EventCompleted,
		Summary: "Orca 桌面端本轮执行已完成（会话标签页保持打开，可随时切回 Orca 继续对话）。",
	})
	if len(notif.sounds) != soundsBefore {
		t.Fatalf("zero-output reattach bounce must suppress completed sound, got sounds=%v", notif.sounds)
	}
	gotRev, _ := st.GetTask(ctx, "orca_review_bounce")
	if gotRev.Summary != "真实的详细交付摘要内容" {
		t.Fatalf("generic boilerplate must NOT clobber real Summary, got %q", gotRev.Summary)
	}
	if !sched.inReattachBackoff("orca_review_bounce") {
		t.Fatalf("expected zero-output reattach bounce to arm backoff")
	}

	// 5. EventFailed arriving while task is StatusNeedsMe MUST STILL clean up activeRunID & sessions (zero zombie watcher leak!)
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "orca_zombie_guard",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-zombie-guard",
		Title:       "等待确认中的任务",
		Status:      domain.StatusNeedsMe,
		ActiveRunID: "run_zombie_1",
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_z_5",
	}); err != nil {
		t.Fatalf("save task 5: %v", err)
	}
	sched.mu.Lock()
	sched.activeRunID["orca_zombie_guard"] = "run_zombie_1"
	sched.sessions["orca_zombie_guard"] = &mockSession{sid: "term_z_5"}
	sched.mu.Unlock()
	sched.handleAgentEvent("orca_zombie_guard", "run_zombie_1", agents.AgentEvent{
		Kind:  agents.EventFailed,
		Error: "Orca 终端会话已关闭",
	})
	sched.mu.Lock()
	_, hasSess := sched.sessions["orca_zombie_guard"]
	_, hasRun := sched.activeRunID["orca_zombie_guard"]
	sched.mu.Unlock()
	if hasSess || hasRun {
		t.Fatalf("EventFailed while StatusNeedsMe leaked zombie session/runID: hasSess=%v hasRun=%v", hasSess, hasRun)
	}

	// 6. EventPaused transitions StatusRunning -> StatusPaused cleanly with 0 completed sounds & cleans up session map!
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "orca_ev_paused",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-ev-paused",
		Title:       "运行中关闭恢复暂停",
		Status:      domain.StatusRunning,
		ActiveRunID: "run_pause_1",
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_p_6",
	}); err != nil {
		t.Fatalf("save task 6: %v", err)
	}
	sched.mu.Lock()
	sched.activeRunID["orca_ev_paused"] = "run_pause_1"
	sched.sessions["orca_ev_paused"] = &mockSession{sid: "term_p_6"}
	sched.mu.Unlock()
	soundsBeforePause := len(notif.sounds)
	sched.handleAgentEvent("orca_ev_paused", "run_pause_1", agents.AgentEvent{
		Kind:    agents.EventPaused,
		Phase:   "终端已自动恢复，待继续",
		Summary: "已自动在 Orca 恢复终端",
	})
	gotPaused, _ := st.GetTask(ctx, "orca_ev_paused")
	if gotPaused.Status != domain.StatusPaused || gotPaused.Phase != "终端已自动恢复，待继续" {
		t.Fatalf("expected StatusPaused, got status=%s phase=%q", gotPaused.Status, gotPaused.Phase)
	}
	if len(notif.sounds) != soundsBeforePause {
		t.Fatalf("EventPaused must not play sound, got %v", notif.sounds)
	}

	// 7. Codex "interrupted" -> StatusPaused (never StatusReview!) and frozen JSONL mtime must NOT hijack StatusFailed!
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "codex_interrupted_1",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-codex-int-1",
		Title:       "Codex 中断任务",
		Status:      domain.StatusRunning,
		StationID:   domain.StationCodex,
		StationName: "Codex",
		SessionID:   "codex_sid_1",
	}); err != nil {
		t.Fatalf("save task 7a: %v", err)
	}
	mockMu.Lock()
	mockResponses["codex_sid_1"] = agents.DesktopSessionInfo{
		Found: true,
		State: "interrupted",
	}
	mockMu.Unlock()
	updCodex, _, err := sched.syncDesktopSessionInternal(ctx, "codex_interrupted_1", false, true, true, false)
	if err != nil {
		t.Fatalf("sync codex interrupted: %v", err)
	}
	if updCodex.Status != domain.StatusPaused {
		t.Fatalf("interrupted codex session must become paused, got %s", updCodex.Status)
	}

	if err := st.SaveTask(ctx, domain.Task{
		ID:          "codex_failed_frozen",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-codex-failed-1",
		Title:       "Codex 刚失败任务",
		Status:      domain.StatusFailed,
		StationID:   domain.StationCodex,
		StationName: "Codex",
		SessionID:   "codex_sid_2",
		LastError:   "exit code 1",
	}); err != nil {
		t.Fatalf("save task 7b: %v", err)
	}
	mockMu.Lock()
	mockResponses["codex_sid_2"] = agents.DesktopSessionInfo{
		Found:     true,
		State:     "working",
		UpdatedAt: time.Now().Add(-5 * time.Second), // NOT newer than task.UpdatedAt + 3s!
	}
	mockMu.Unlock()
	updFailed, _, err := sched.syncDesktopSessionInternal(ctx, "codex_failed_frozen", false, true, true, false)
	if err != nil {
		t.Fatalf("sync codex failed frozen: %v", err)
	}
	if updFailed.Status != domain.StatusFailed {
		t.Fatalf("frozen codex JSONL must NOT hijack StatusFailed back to running, got %s", updFailed.Status)
	}

	// 8. Auto-reopen backoff: stability gate preserves backoff during first 2 minutes, and 30m decay unblocks lockout!
	if !sched.tryAcquireAutoReopen("reopen_backoff_task") {
		t.Fatalf("first tryAcquireAutoReopen should succeed")
	}
	sched.resetAutoReopenBackoffIfStable("reopen_backoff_task", domain.StatusPaused)
	if sched.tryAcquireAutoReopen("reopen_backoff_task") {
		t.Fatalf("backoff must NOT be cleared immediately within 2 minutes of reopen")
	}
	sched.mu.Lock()
	sched.autoReopenAttempts["reopen_backoff_task"] = 5
	sched.lastAutoReopen["reopen_backoff_task"] = time.Now().Add(-35 * time.Minute)
	sched.mu.Unlock()
	if !sched.tryAcquireAutoReopen("reopen_backoff_task") {
		t.Fatalf("expected 30m decay to unblock 5-failure auto-reopen lockout")
	}

	// 9. EventCheckpoint deduplication across restart/reattach reuses existing unresolved checkpoint ID (no duplicate rows!)
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "orca_cp_dedup",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-cp-dedup",
		Title:       "审批去重测试",
		Status:      domain.StatusRunning,
		ActiveRunID: "run_cp_2",
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_cp_1",
	}); err != nil {
		t.Fatalf("save task 9: %v", err)
	}
	_ = st.SaveCheckpoint(ctx, domain.Checkpoint{
		ID: "cp_existing_orig", TaskID: "orca_cp_dedup", Kind: "question", Title: "请确认", Prompt: "是否继续部署？",
	})
	sched.mu.Lock()
	sched.activeRunID["orca_cp_dedup"] = "run_cp_2"
	sched.mu.Unlock()
	sched.handleAgentEvent("orca_cp_dedup", "run_cp_2", agents.AgentEvent{
		Kind: agents.EventCheckpoint,
		Checkpoint: &domain.Checkpoint{
			ID:     "cp_new_dup",
			TaskID: "orca_cp_dedup",
			Kind:   "question",
			Title:  "请确认",
			Prompt: "是否继续部署？",
		},
	})
	if activeCP, _ := st.ActiveCheckpoint(ctx, "orca_cp_dedup"); activeCP == nil || activeCP.ID != "cp_existing_orig" {
		t.Fatalf("expected EventCheckpoint to reuse existing checkpoint ID across restart, got %+v", activeCP)
	}

	// 10. StatusPaused with preserved ActiveCheckpoint resolves checkpoint when user continues externally in desktop!
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "orca_paused_ext_resume",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-paused-resume",
		Title:       "暂停后在桌面端继续执行",
		Status:      domain.StatusPaused,
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_paused_res_1",
		Phase:       "终端已自动恢复，待继续",
		Detachable:  true,
	}); err != nil {
		t.Fatalf("save task 10: %v", err)
	}
	_ = st.SaveCheckpoint(ctx, domain.Checkpoint{
		ID: "cp_stale_paused", TaskID: "orca_paused_ext_resume", Kind: "question", Title: "旧确认", Prompt: "继续？",
	})
	mockMu.Lock()
	mockResponses["term_paused_res_1"] = agents.DesktopSessionInfo{
		Found: true,
		State: "working",
	}
	mockMu.Unlock()
	updPausedRes, _, err := sched.syncDesktopSessionInternal(ctx, "orca_paused_ext_resume", false, true, true, false)
	if err != nil {
		t.Fatalf("sync paused external resume: %v", err)
	}
	if updPausedRes.Status != domain.StatusQueued && updPausedRes.Status != domain.StatusRunning {
		t.Fatalf("expected paused task working externally to re-enter active tracking, got %s", updPausedRes.Status)
	}
	if activeCP, _ := st.ActiveCheckpoint(ctx, "orca_paused_ext_resume"); activeCP != nil {
		t.Fatalf("expected stale checkpoint on paused task to be resolved on external resume, got %+v", activeCP)
	}

	// 11. Local-file sync (Codex) StatusPaused/StatusFailed with empty Summary MUST NOT falsely flip to StatusReview from stale pre-existing JSONL!
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "codex_paused_stale",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-codex-paused-stale",
		Title:       "Codex 重启待续接",
		Status:      domain.StatusPaused,
		StationID:   domain.StationCodex,
		StationName: "Codex",
		SessionID:   "codex_sid_stale",
		Summary:     "",
		Phase:       "重启待续接",
	}); err != nil {
		t.Fatalf("save task 11a: %v", err)
	}
	mockMu.Lock()
	mockResponses["codex_sid_stale"] = agents.DesktopSessionInfo{
		Found:         true,
		State:         "done",
		LatestMessage: "旧轮次助手消息",
		UpdatedAt:     time.Now().Add(-10 * time.Second),
	}
	mockMu.Unlock()
	updCodexStale, _, err := sched.syncDesktopSessionInternal(ctx, "codex_paused_stale", false, true, true, false)
	if err != nil {
		t.Fatalf("sync codex paused stale: %v", err)
	}
	if updCodexStale.Status != domain.StatusPaused || updCodexStale.Summary != "" {
		t.Fatalf("stale Codex JSONL with empty Summary must NOT promote StatusPaused to StatusReview, got status=%s summary=%q", updCodexStale.Status, updCodexStale.Summary)
	}

	if err := st.SaveTask(ctx, domain.Task{
		ID:          "codex_failed_stale_done",
		Source:      domain.SourceLocal,
		ExternalID:  "ext-codex-failed-stale-done",
		Title:       "Codex 失败后点击卡片",
		Status:      domain.StatusFailed,
		StationID:   domain.StationCodex,
		StationName: "Codex",
		SessionID:   "codex_sid_failed_done",
		Summary:     "",
		LastError:   "exit code 1",
	}); err != nil {
		t.Fatalf("save task 11b: %v", err)
	}
	mockMu.Lock()
	mockResponses["codex_sid_failed_done"] = agents.DesktopSessionInfo{
		Found:         true,
		State:         "done",
		LatestMessage: "失败前已写入的旧文本",
		UpdatedAt:     time.Now().Add(-10 * time.Second),
	}
	mockMu.Unlock()
	updCodexFailedStale, _, err := sched.syncDesktopSessionInternal(ctx, "codex_failed_stale_done", false, true, true, false)
	if err != nil {
		t.Fatalf("sync codex failed stale done: %v", err)
	}
	if updCodexFailedStale.Status != domain.StatusFailed || updCodexFailedStale.LastError != "exit code 1" {
		t.Fatalf("stale Codex JSONL must NOT flip StatusFailed to StatusReview on focus sync, got status=%s err=%q", updCodexFailedStale.Status, updCodexFailedStale.LastError)
	}
}

func TestShelveAndUnshelveClosesOrcaAndPreservesResumeContext(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	var reworkSpecs []agents.RunSpec
	var reworkSpecMu sync.Mutex
	reg.Register(&destructiveRunner{
		id: domain.StationOrca,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			reworkSpecMu.Lock()
			reworkSpecs = append(reworkSpecs, spec)
			reworkSpecMu.Unlock()
			emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: "term_reopened_shelve"})
			return &captureHandle{sid: "term_reopened_shelve", detach: true}, nil
		},
	})
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, nil, nil)
	// Inject a ready Orca station + capture closeDesktopFn calls
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationOrca, Name: "Orca", Ready: true, SupportsDetach: true, EffectivePath: "orca.exe"},
	}
	sched.mu.Unlock()

	closedCh := make(chan agents.OrcaRecoveryRequest, 4)
	sched.closeDesktopFn = func(_ context.Context, _ domain.StationID, _ string, req agents.OrcaRecoveryRequest) error {
		closedCh <- req
		return nil
	}

	// 1. Shelving a StatusReview Orca task must close its Orca session, save live screen,
	//    preserve OrcaResumeCmd/Summary, and NOT reopen during background silent sync.
	if err := st.SaveTask(ctx, domain.Task{
		ID:            "tsk_rev_shelve",
		Source:        domain.SourceDida,
		ExternalID:    "ext_rev_shelve",
		Title:         "待验收任务搁置测试",
		Status:        domain.StatusReview,
		StationID:     domain.StationOrca,
		StationName:   "Orca",
		SessionID:     "term_live_123",
		OrcaPaneKey:   "pane_abc:def",
		OrcaSessionID: "orca_sid_999",
		OrcaResumeCmd: `agy --conversation "11111111-2222-3333-4444-555555555555"`,
		Detachable:    true,
		Summary:       "已完成代码修改与单测，待发版窗口验收",
	}); err != nil {
		t.Fatalf("SaveTask review: %v", err)
	}
	sched.mu.Lock()
	sched.liveScreens["tsk_rev_shelve"] = "保留的终端输出快照"
	sched.mu.Unlock()

	shelved, err := sched.ShelveTask(ctx, "tsk_rev_shelve")
	if err != nil {
		t.Fatalf("ShelveTask review: %v", err)
	}
	if shelved.Status != domain.StatusShelved || shelved.ShelvedFrom != domain.StatusReview || shelved.ShelvedAt == nil {
		t.Fatalf("unexpected shelved state: %+v", shelved)
	}
	if shelved.SessionID != "" || shelved.OrcaPaneKey != "" {
		t.Fatalf("expected ephemeral closed Orca tab handles cleared, got sid=%q pane=%q", shelved.SessionID, shelved.OrcaPaneKey)
	}
	if shelved.OrcaResumeCmd == "" || shelved.OrcaSessionID != "orca_sid_999" || shelved.Summary == "" {
		t.Fatalf("expected resume context and summary preserved, got %+v", shelved)
	}
	select {
	case req := <-closedCh:
		if req.SessionID != "term_live_123" || req.OrcaPaneKey != "pane_abc:def" {
			t.Fatalf("closeDesktopFn called with wrong handle: %+v", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected closeDesktopFn to be invoked when shelving an Orca task")
	}
	if savedScr, _ := st.GetTaskScreen(ctx, "tsk_rev_shelve"); savedScr != "保留的终端输出快照" {
		t.Fatalf("expected live screen persisted before shelving, got %q", savedScr)
	}

	// Background silent sync must skip shelved tasks without reopening Orca tabs.
	reopenCalled := false
	sched.inspectDesktopFn = func(_ context.Context, _ domain.StationID, _ string, _ string) (agents.DesktopSessionInfo, error) {
		reopenCalled = true
		return agents.DesktopSessionInfo{}, nil
	}
	if _, _, err := sched.syncDesktopSessionInternal(ctx, "tsk_rev_shelve", true, true, true, false); err != nil {
		t.Fatalf("silent sync shelved: %v", err)
	}
	if reopenCalled {
		t.Fatalf("background silent sync must NOT inspect/reopen a shelved Orca task")
	}

	// Unshelve with empty targetStatus smartly restores back to StatusReview because it had prior output!
	restored, err := sched.UnshelveTask(ctx, "tsk_rev_shelve", "")
	if err != nil {
		t.Fatalf("UnshelveTask review: %v", err)
	}
	if restored.Status != domain.StatusReview || restored.ShelvedFrom != "" || restored.OrcaResumeCmd == "" {
		t.Fatalf("expected restore to StatusReview preserving resume cmd, got %+v", restored)
	}

	// Re-shelve and verify ReviewRework works directly from StatusShelved preserving OrcaResumeCmd!
	if _, err := sched.ShelveTask(ctx, "tsk_rev_shelve"); err != nil {
		t.Fatalf("re-shelve: %v", err)
	}
	if err := sched.ReviewRework(ctx, "tsk_rev_shelve", "请继续核验线上日志", ""); err != nil {
		t.Fatalf("ReviewRework from shelved: %v", err)
	}
	afterRework, _ := st.GetTask(ctx, "tsk_rev_shelve")
	if afterRework == nil || (afterRework.Status != domain.StatusQueued && afterRework.Status != domain.StatusRunning) || afterRework.OrcaResumeCmd == "" || afterRework.ShelvedFrom != "" {
		t.Fatalf("expected ReviewRework from shelved to queue/run with preserved OrcaResumeCmd, got %+v", afterRework)
	}
	// ReviewRework on a shelved Orca task with preserved OrcaResumeCmd must retain live screen and pass ResumePrompt into runner!
	if savedScrAfterRework, _ := st.GetTaskScreen(ctx, "tsk_rev_shelve"); savedScrAfterRework != "保留的终端输出快照" {
		t.Fatalf("expected ReviewRework to preserve terminal screen when OrcaResumeCmd is resumable, got %q", savedScrAfterRework)
	}
	reworkSpecMu.Lock()
	gotSpecs := append([]agents.RunSpec(nil), reworkSpecs...)
	reworkSpecMu.Unlock()
	if len(gotSpecs) != 1 || !strings.Contains(gotSpecs[0].ResumePrompt, "请继续核验线上日志") || gotSpecs[0].OrcaResumeCmd == "" {
		t.Fatalf("expected runner to receive preserved OrcaResumeCmd + ResumePrompt on shelved ReviewRework, got %+v", gotSpecs)
	}
	// Subsequent SendSteer while queued with empty SessionID + non-empty OrcaResumeCmd must also append to pendingResumePrompt.
	_ = st.SaveTask(ctx, domain.Task{
		ID:            "tsk_queued_orca_resume",
		Source:        domain.SourceLocal,
		ExternalID:    "tsk_queued_orca_resume",
		Title:         "排队续接的Orca任务",
		Status:        domain.StatusQueued,
		StationID:     domain.StationOrca,
		OrcaResumeCmd: `agy --conversation "22222222-3333-4444-5555-666666666666"`,
		Detachable:    true,
	})
	if err := sched.SendSteer(ctx, "tsk_queued_orca_resume", "顺便查下错误率"); err != nil {
		t.Fatalf("SendSteer while queued: %v", err)
	}
	sched.mu.Lock()
	queuedRP := sched.pendingResumePrompt["tsk_queued_orca_resume"]
	sched.mu.Unlock()
	if !strings.Contains(queuedRP, "顺便查下错误率") {
		t.Fatalf("expected queued Orca task SendSteer to append pendingResumePrompt, got %q", queuedRP)
	}

	// 2. Shelving a plain StatusInbox task and unshelving with empty target restores to StatusInbox.
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "tsk_inb_shelve",
		Source:     domain.SourceLocal,
		ExternalID: "ext_inb_shelve",
		Title:      "待派发搁置测试",
		Status:     domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask inbox: %v", err)
	}
	if _, err := sched.ShelveTask(ctx, "tsk_inb_shelve"); err != nil {
		t.Fatalf("ShelveTask inbox: %v", err)
	}
	restoredInb, err := sched.UnshelveTask(ctx, "tsk_inb_shelve", "")
	if err != nil {
		t.Fatalf("UnshelveTask inbox: %v", err)
	}
	if restoredInb.Status != domain.StatusInbox {
		t.Fatalf("expected shelved inbox task to restore to StatusInbox, got %s", restoredInb.Status)
	}
}

func TestEmitSerializedFullTermScreenAndReadOnlySeqSafety(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	var emittedMu sync.Mutex
	var emitted []map[string]any
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, payload any) {
		if ev != "task:screen" {
			return
		}
		if mp, ok := payload.(map[string]any); ok {
			emittedMu.Lock()
			emitted = append(emitted, mp)
			emittedMu.Unlock()
		}
	})

	const tid = "tsk_remote_seq_safety"
	sched.mu.Lock()
	sched.liveScreens[tid] = "frame 1"
	sched.mu.Unlock()
	sched.emitSerializedFullTermScreen(tid, "frame 1", "sum 1")

	scr1, seq1 := sched.GetLiveOrStoredScreenReadOnly(ctx, tid)
	if scr1 != "frame 1" || seq1 != 1 {
		t.Fatalf("expected (frame 1, seq=1), got (%q, %d)", scr1, seq1)
	}

	// Simulate liveScreens advancing ahead of lastSentScreen (e.g. throttled EventTermScreen):
	// GetLiveOrStoredScreenReadOnly MUST return seq=0 instead of stale seq=1 so sinceSeq never lies unchanged=true!
	sched.mu.Lock()
	sched.liveScreens[tid] = "frame 2 newer"
	sched.mu.Unlock()
	scr2, seq2 := sched.GetLiveOrStoredScreenReadOnly(ctx, tid)
	if scr2 != "frame 2 newer" || seq2 != 0 {
		t.Fatalf("expected (frame 2 newer, seq=0) when liveScreens > lastSentScreen, got (%q, %d)", scr2, seq2)
	}

	// Once emitted via emitSerializedFullTermScreen, seq advances monotonically to 2 and matches!
	sched.emitSerializedFullTermScreen(tid, "frame 2 newer", "sum 2")
	scr3, seq3 := sched.GetLiveOrStoredScreenReadOnly(ctx, tid)
	if scr3 != "frame 2 newer" || seq3 != 2 {
		t.Fatalf("expected (frame 2 newer, seq=2), got (%q, %d)", scr3, seq3)
	}
	emittedMu.Lock()
	nEmitted := len(emitted)
	lastPayload := emitted[nEmitted-1]
	emittedMu.Unlock()
	if nEmitted != 2 || lastPayload["seq"] != uint64(2) {
		t.Fatalf("unexpected emitted payloads: count=%d last=%+v", nEmitted, lastPayload)
	}
}

func TestSyncSummaryReferencedOutputFilesUploadsBlobsAndSavesAttachments(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	outDir := t.TempDir()
	htmlPath := filepath.Join(outDir, "周报_2026-12-21_至_2026-12-27.html")
	htmlBody := "<html><body>周报正文</body></html>"
	if err := os.WriteFile(htmlPath, []byte(htmlBody), 0o644); err != nil {
		t.Fatalf("write html: %v", err)
	}
	blockedExe := filepath.Join(outDir, "bad.exe")
	_ = os.WriteFile(blockedExe, []byte("MZ"), 0o644)

	var uploadMu sync.Mutex
	uploaded := map[string][]byte{}
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	sched.SetBlobTransfer(
		func(_ context.Context, shaHex string, plain []byte) error {
			uploadMu.Lock()
			uploaded[shaHex] = append([]byte(nil), plain...)
			uploadMu.Unlock()
			return nil
		},
		func(_ context.Context, shaHex string) ([]byte, error) {
			uploadMu.Lock()
			defer uploadMu.Unlock()
			if b, ok := uploaded[shaHex]; ok {
				return b, nil
			}
			return nil, os.ErrNotExist
		},
	)

	if err := st.SaveTask(ctx, domain.Task{
		ID:         "auto_tsk_weekly_1",
		Source:     domain.SourceLocal,
		ExternalID: "ext_auto_weekly_1",
		Title:      "每周五自动填写周报",
		Status:     domain.StatusReview,
	}); err != nil {
		t.Fatalf("save task: %v", err)
	}
	fileURI := "file:///" + filepath.ToSlash(htmlPath)
	summary := "周报文件\n- [钉钉日志版](<" + fileURI + ">)\n- [忽略程序](<file:///" + filepath.ToSlash(blockedExe) + ">)"
	count := sched.syncSummaryReferencedOutputFiles(ctx, "auto_tsk_weekly_1", summary)
	if count != 1 {
		t.Fatalf("expected 1 safe output file synced, got %d", count)
	}
	atts, err := st.ListAttachments(ctx, "auto_tsk_weekly_1")
	if err != nil || len(atts) != 1 {
		t.Fatalf("expected 1 synced attachment row, got %+v err=%v", atts, err)
	}
	if atts[0].Name != "周报_2026-12-21_至_2026-12-27.html" || atts[0].BlobSHA256 == "" {
		t.Fatalf("unexpected attachment metadata: %+v", atts[0])
	}
	uploadMu.Lock()
	gotBytes := uploaded[atts[0].BlobSHA256]
	uploadMu.Unlock()
	if string(gotBytes) != htmlBody {
		t.Fatalf("expected uploaded blob %q, got %q", htmlBody, string(gotBytes))
	}
}

func TestMobileDispatchNonGitFolderAutoDowngradesWorktree(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	nonGitDir := t.TempDir()
	ws := NewWorkspaceManager(st.RootDir(), st)
	// Verify non-code preparation on a real non-Git directory returns that exact folder without worktree error.
	dir, branch, err := ws.PrepareWorkspace(ctx, "tsk_nongit_1", nonGitDir, false)
	if err != nil {
		t.Fatalf("PrepareWorkspace(nonGit, isCode=false) failed: %v", err)
	}
	if dir != nonGitDir || branch != "" {
		t.Fatalf("expected (%q, \"\"), got (%q, %q)", nonGitDir, dir, branch)
	}
}







