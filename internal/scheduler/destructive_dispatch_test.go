package scheduler

import (
	"context"
	"errors"
	"fmt"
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

type destructiveHandle struct {
	sid       string
	detach    bool
	sendErr   error
	aborted   atomic.Bool
	detached  atomic.Bool
	sendCount atomic.Int32
}

func (h *destructiveHandle) SendInput(_ context.Context, _ string) error {
	h.sendCount.Add(1)
	return h.sendErr
}
func (h *destructiveHandle) Abort() error      { h.aborted.Store(true); return nil }
func (h *destructiveHandle) Detach() error     { h.detached.Store(true); return nil }
func (h *destructiveHandle) Detachable() bool  { return h.detach }
func (h *destructiveHandle) SessionID() string { return h.sid }

type destructiveRunner struct {
	id         domain.StationID
	mu         sync.Mutex
	startCount atomic.Int32
	startHook  func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error)
	emits      map[string]func(agents.AgentEvent)
	handles    map[string]*destructiveHandle
}

func (r *destructiveRunner) StationID() domain.StationID { return r.id }
func (r *destructiveRunner) Start(_ context.Context, spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
	r.startCount.Add(1)
	if r.startHook != nil {
		return r.startHook(spec, emit)
	}
	h := &destructiveHandle{sid: "sid-" + spec.RunID, detach: true}
	r.mu.Lock()
	if r.emits == nil {
		r.emits = map[string]func(agents.AgentEvent){}
		r.handles = map[string]*destructiveHandle{}
	}
	r.emits[spec.TaskID] = emit
	r.handles[spec.TaskID] = h
	r.mu.Unlock()
	emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
	return h, nil
}

func newDestructiveHarness(t *testing.T, maxConc int, runner *destructiveRunner) (*store.Store, *Scheduler) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.MaxConcurrency = maxConc
		return nil
	})
	reg := agents.NewRegistry()
	reg.Register(runner)
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, nil, func(string, any) {})
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: true, EffectivePath: "claude"},
		{ID: domain.StationAgy, Name: "Antigravity", Ready: true, SupportsDetach: true, EffectivePath: "agy"},
	}
	sched.mu.Unlock()
	return st, sched
}

// 1. 16 concurrent goroutines hammer Dispatch on the same task -> exactly 1 succeeds, 15 fail, runner starts ONCE.
func TestDestructiveConcurrentDuplicateDispatch(t *testing.T) {
	runner := &destructiveRunner{id: domain.StationClaude}
	st, sched := newDestructiveHarness(t, 4, runner)
	ctx := context.Background()

	tk := domain.Task{ID: "dup_1", Source: domain.SourceLocal, Title: "防并发重复派发", Status: domain.StatusInbox}
	if err := st.SaveTask(ctx, tk); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	const N = 16
	var wg sync.WaitGroup
	var okCnt, errCnt atomic.Int32
	wg.Add(N)
	for i := 0; i < N; i++ {
		go func() {
			defer wg.Done()
			_, err := sched.Dispatch(ctx, domain.DispatchRequest{
				TaskIDs:   []string{"dup_1"},
				StationID: domain.StationClaude,
			})
			if err == nil {
				okCnt.Add(1)
			} else {
				errCnt.Add(1)
			}
		}()
	}
	wg.Wait()

	if okCnt.Load() != 1 || errCnt.Load() != N-1 {
		t.Fatalf("expected 1 success and %d failures, got ok=%d err=%d", N-1, okCnt.Load(), errCnt.Load())
	}
	if runner.startCount.Load() != 1 {
		t.Fatalf("expected runner Start called once, got %d", runner.startCount.Load())
	}
}

// 2. Duplicate IDs ["t1","t1"] must NOT self-merge; invalid states & missing repoPath must be rejected cleanly.
func TestDestructiveDuplicateIDsSelfMergeAndGuards(t *testing.T) {
	runner := &destructiveRunner{id: domain.StationClaude}
	st, sched := newDestructiveHarness(t, 2, runner)
	ctx := context.Background()

	_ = st.SaveTask(ctx, domain.Task{ID: "t1", ExternalID: "t1", Source: domain.SourceLocal, Title: "任务1", Status: domain.StatusInbox})
	_ = st.SaveTask(ctx, domain.Task{ID: "t_arch", ExternalID: "t_arch", Source: domain.SourceLocal, Title: "归档任务", Status: domain.StatusArchived})
	_ = st.SaveTask(ctx, domain.Task{ID: "t_done", ExternalID: "t_done", Source: domain.SourceLocal, Title: "已完成任务", Status: domain.StatusDone})

	// Nonexistent repo path for code task must fail before changing status
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"t1"}, StationID: domain.StationClaude, IsCodeTask: true, RepoPath: filepath.Join(t.TempDir(), "does-not-exist"),
	}); err == nil {
		t.Fatalf("expected error for nonexistent RepoPath")
	}

	// Archived & Done tasks must be rejected
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"t_arch"}, StationID: domain.StationClaude}); err == nil {
		t.Fatalf("expected archived task dispatch to be rejected")
	}
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"t_done"}, StationID: domain.StationClaude}); err == nil {
		t.Fatalf("expected done task dispatch to be rejected")
	}

	// Duplicate IDs ["t1", "t1"] must dedupe into single dispatch, NOT a self-merged batch!
	res, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"t1", "t1"}, Strategy: "merge", StationID: domain.StationClaude,
	})
	if err != nil {
		t.Fatalf("Dispatch deduped single task failed: %v", err)
	}
	if res.ID != "t1" || len(res.Subtasks) != 0 {
		t.Fatalf("expected single task t1 without self-merge batch, got id=%s subtasks=%d", res.ID, len(res.Subtasks))
	}
}

// 3. runner.Start() error MUST roll back StatusRunning -> StatusFailed and free concurrency slot immediately!
func TestDestructiveStartFailureNeverLeaksSlot(t *testing.T) {
	failFirst := atomic.Bool{}
	failFirst.Store(true)
	runner := &destructiveRunner{
		id: domain.StationClaude,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			if failFirst.Swap(false) {
				return nil, errors.New("simulated CLI spawn failure")
			}
			h := &destructiveHandle{sid: "sid-ok", detach: true}
			emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
			return h, nil
		},
	}
	st, sched := newDestructiveHarness(t, 1, runner)
	ctx := context.Background()

	if err := st.SaveTask(ctx, domain.Task{ID: "fail_a", ExternalID: "fail_a", Source: domain.SourceLocal, Title: "启动失败任务", Status: domain.StatusInbox}); err != nil {
		t.Fatalf("SaveTask fail_a: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{ID: "ok_b", ExternalID: "ok_b", Source: domain.SourceLocal, Title: "后续正常任务", Status: domain.StatusInbox}); err != nil {
		t.Fatalf("SaveTask ok_b: %v", err)
	}

	_, _ = sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"fail_a"}, StationID: domain.StationClaude})
	ta, _ := st.GetTask(ctx, "fail_a")
	if ta.Status != domain.StatusFailed {
		t.Fatalf("P0 slot-leak regression: fail_a status=%s, want failed", ta.Status)
	}

	// With MaxConcurrency=1, ok_b MUST start immediately (proving slot was NOT leaked!)
	_, err := sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"ok_b"}, StationID: domain.StationClaude})
	if err != nil {
		t.Fatalf("Dispatch ok_b: %v", err)
	}
	tb, _ := st.GetTask(ctx, "ok_b")
	if tb.Status != domain.StatusRunning {
		t.Fatalf("expected ok_b running (slot freed), got %s", tb.Status)
	}
}

// 4. AbortTask called while runner.Start() is in flight MUST immediately kill returned handle (zero zombie!).
func TestDestructiveAbortDuringStartupKillsHandle(t *testing.T) {
	inStart := make(chan struct{})
	releaseStart := make(chan struct{})
	createdHandle := &destructiveHandle{sid: "sid-race", detach: true}
	runner := &destructiveRunner{
		id: domain.StationClaude,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			close(inStart)
			<-releaseStart
			return createdHandle, nil
		},
	}
	st, sched := newDestructiveHarness(t, 2, runner)
	ctx := context.Background()

	_ = st.SaveTask(ctx, domain.Task{ID: "race_1", Source: domain.SourceLocal, Title: "启动中即中止", Status: domain.StatusInbox})

	doneCh := make(chan error, 1)
	go func() {
		_, err := sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"race_1"}, StationID: domain.StationClaude})
		doneCh <- err
	}()

	<-inStart
	if err := sched.AbortTask(ctx, "race_1"); err != nil {
		t.Fatalf("AbortTask during startup: %v", err)
	}
	close(releaseStart)
	if err := <-doneCh; err != nil {
		t.Fatalf("Dispatch returned err: %v", err)
	}

	if !createdHandle.aborted.Load() {
		t.Fatalf("P0 zombie regression: handle returned after AbortTask was NOT aborted!")
	}
	tk, _ := st.GetTask(ctx, "race_1")
	if tk.Status != domain.StatusCancelled {
		t.Fatalf("expected race_1 cancelled, got %s", tk.Status)
	}
}

// 5. Stale events from an aborted Run 1 (including steps inside the 1.5s throttle window!) MUST be ignored on Run 2.
func TestDestructiveStaleRunEventsRejectedAfterRedispatch(t *testing.T) {
	var run1Emit func(agents.AgentEvent)
	var run1ID string
	var mu sync.Mutex
	runner := &destructiveRunner{
		id: domain.StationClaude,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			mu.Lock()
			if run1Emit == nil {
				run1Emit = emit
				run1ID = spec.RunID
			}
			mu.Unlock()
			return &destructiveHandle{sid: "sid-" + spec.RunID, detach: true}, nil
		},
	}
	st, sched := newDestructiveHarness(t, 2, runner)
	ctx := context.Background()

	_ = st.SaveTask(ctx, domain.Task{ID: "stale_1", Source: domain.SourceLocal, Title: "重派旧事件隔离", Status: domain.StatusInbox})
	_, _ = sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"stale_1"}, StationID: domain.StationClaude})

	// Emit one legitimate step on Run 1 so lastStepTouch["stale_1"] is warm
	run1Emit(agents.AgentEvent{Kind: agents.EventStep, Step: &domain.StepEvent{TaskID: "stale_1", RunID: run1ID, Kind: "OUT", Title: "Run1-合法步骤"}})

	// Abort Run 1, then immediately re-dispatch as Run 2
	_ = sched.AbortTask(ctx, "stale_1")
	_, err := sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"stale_1"}, StationID: domain.StationClaude})
	if err != nil {
		t.Fatalf("Redispatch failed: %v", err)
	}

	// Now flood stale events from Run 1!
	run1Emit(agents.AgentEvent{Kind: agents.EventStep, Step: &domain.StepEvent{TaskID: "stale_1", RunID: run1ID, Kind: "OUT", Title: "STALE_POISON_STEP"}})
	run1Emit(agents.AgentEvent{Kind: agents.EventCheckpoint, Checkpoint: &domain.Checkpoint{ID: "cp_stale", TaskID: "stale_1", RunID: run1ID, Title: "STALE_CP", Prompt: "poison"}})
	run1Emit(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "STALE_COMPLETE"})
	run1Emit(agents.AgentEvent{Kind: agents.EventFailed, Error: "STALE_FAIL"})

	tk, _ := st.GetTask(ctx, "stale_1")
	if tk.Status != domain.StatusRunning {
		t.Fatalf("Run 2 status corrupted by stale Run 1 event: got %s", tk.Status)
	}
	if tk.ActiveCheckpoint != nil {
		t.Fatalf("Run 2 polluted by stale Run 1 checkpoint: %+v", tk.ActiveCheckpoint)
	}
	for _, s := range tk.Steps {
		if strings.Contains(s.Title, "STALE_POISON_STEP") {
			t.Fatalf("Run 2 steps polluted by stale Run 1 step inside throttle window!")
		}
	}
}

// 6. SendSteer on restart-recovered StatusPaused resumes via queue & strictly respects MaxConcurrency.
func TestDestructiveSendSteerResumesPausedRespectingConcurrency(t *testing.T) {
	runner := &destructiveRunner{id: domain.StationClaude}
	st, sched := newDestructiveHarness(t, 1, runner)
	ctx := context.Background()

	// Task A occupies the single slot
	if err := st.SaveTask(ctx, domain.Task{ID: "slot_a", ExternalID: "slot_a", Source: domain.SourceLocal, Title: "占位任务A", Status: domain.StatusInbox}); err != nil {
		t.Fatalf("SaveTask slot_a: %v", err)
	}
	_, _ = sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"slot_a"}, StationID: domain.StationClaude})

	// Task B is restart-recovered StatusPaused detachable session
	if err := st.SaveTask(ctx, domain.Task{
		ID: "paused_b", ExternalID: "paused_b", Source: domain.SourceLocal, Title: "重启暂停任务B",
		Status: domain.StatusPaused, StationID: domain.StationClaude, StationName: "Claude Code",
		Detachable: true, SessionID: "prev-sid-b",
	}); err != nil {
		t.Fatalf("SaveTask paused_b: %v", err)
	}

	if err := sched.SendSteer(ctx, "paused_b", "继续执行剩余测试"); err != nil {
		t.Fatalf("SendSteer on paused_b: %v", err)
	}
	tb, _ := st.GetTask(ctx, "paused_b")
	if tb.Status != domain.StatusQueued {
		t.Fatalf("expected paused_b queued (MaxConcurrency=1 full), got %s", tb.Status)
	}

	// Abort slot_a -> paused_b MUST auto-promote to running!
	_ = sched.AbortTask(ctx, "slot_a")
	tb, _ = st.GetTask(ctx, "paused_b")
	if tb.Status != domain.StatusRunning {
		t.Fatalf("expected paused_b promoted to running after slot_a aborted, got %s", tb.Status)
	}
}

// 7. ReplyCheckpoint SendInput error rolls back (no slot leak) + AbortTask clears stale checkpoints + status guards + base64 cap.
func TestDestructiveCheckpointRollbackGuardsAndBase64Cap(t *testing.T) {
	brokenHandle := &destructiveHandle{sid: "", detach: false, sendErr: errors.New("broken stdin pipe")}
	runner := &destructiveRunner{
		id: domain.StationClaude,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			return brokenHandle, nil
		},
	}
	st, sched := newDestructiveHarness(t, 2, runner)
	ctx := context.Background()

	if err := st.SaveTask(ctx, domain.Task{ID: "cp_t", ExternalID: "cp_t", Source: domain.SourceLocal, Title: "卡点坏管道测试", Status: domain.StatusInbox}); err != nil {
		t.Fatalf("SaveTask cp_t: %v", err)
	}
	_, _ = sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"cp_t"}, StationID: domain.StationClaude})
	tk, _ := st.GetTask(ctx, "cp_t")

	// Status guards: ReviewRework, ReviewAccept, and WithdrawQueued MUST reject running task!
	if err := sched.ReviewRework(ctx, "cp_t", "bad", ""); err == nil {
		t.Fatalf("expected ReviewRework to reject running task")
	}
	if _, err := sched.ReviewAccept(ctx, "cp_t", false, ""); err == nil {
		t.Fatalf("expected ReviewAccept to reject running task")
	}
	if err := sched.WithdrawQueued(ctx, "cp_t"); err == nil {
		t.Fatalf("expected WithdrawQueued to reject running task")
	}

	// Trigger checkpoint -> ReplyCheckpoint hits broken SendInput -> MUST mark StatusFailed, NOT stuck StatusRunning!
	sched.handleAgentEvent("cp_t", tk.ActiveRunID, agents.AgentEvent{
		Kind: agents.EventCheckpoint,
		Checkpoint: &domain.Checkpoint{ID: "cp_err_1", TaskID: "cp_t", RunID: tk.ActiveRunID, Title: "确认", Prompt: "是否继续"},
	})
	if err := sched.ReplyCheckpoint(ctx, "cp_t", "继续"); err == nil {
		t.Fatalf("expected ReplyCheckpoint error on broken non-detachable SendInput")
	}
	tk, _ = st.GetTask(ctx, "cp_t")
	if tk.Status != domain.StatusFailed {
		t.Fatalf("P0 regression: broken ReplyCheckpoint left status=%s, want failed", tk.Status)
	}

	// AbortTask on needs_me MUST clear unresolved checkpoints in DB!
	if err := st.SaveTask(ctx, domain.Task{ID: "cp_abort", ExternalID: "cp_abort", Source: domain.SourceLocal, Title: "中止清卡点", Status: domain.StatusInbox}); err != nil {
		t.Fatalf("SaveTask cp_abort: %v", err)
	}
	_, _ = sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"cp_abort"}, StationID: domain.StationClaude})
	t2, _ := st.GetTask(ctx, "cp_abort")
	sched.handleAgentEvent("cp_abort", t2.ActiveRunID, agents.AgentEvent{
		Kind: agents.EventCheckpoint,
		Checkpoint: &domain.Checkpoint{ID: "cp_ab_1", TaskID: "cp_abort", RunID: t2.ActiveRunID, Title: "高危", Prompt: "git push"},
	})
	_ = sched.AbortTask(ctx, "cp_abort")
	t2, _ = st.GetTask(ctx, "cp_abort")
	if t2.ActiveCheckpoint != nil {
		t.Fatalf("expected AbortTask to clear unresolved ActiveCheckpoint, still got %+v", t2.ActiveCheckpoint)
	}

	// Path traversal sanitizeName("..") must NEVER escape tasks/
	if got := sanitizeName(".."); got == ".." || strings.Contains(got, "..") {
		t.Fatalf("sanitizeName path traversal: got %q", got)
	}

	// Oversized base64 rejected BEFORE full decode allocation
	huge := strings.Repeat("A", int(MaxAttachmentBytes*4/3)+100)
	if _, err := decodeBase64Payload(huge); err == nil {
		t.Fatalf("expected oversized base64 payload to be rejected")
	}

	// Max 20 attachments per steer turn enforced
	tooMany := make([]domain.AttachmentInput, 21)
	for i := range tooMany {
		tooMany[i] = domain.AttachmentInput{Name: fmt.Sprintf("f%d.txt", i), DataBase64: "YQ=="}
	}
	if _, err := sched.SendSteerWithAttachments(ctx, "cp_abort", "hi", tooMany); err == nil {
		t.Fatalf("expected >20 attachments per turn to be rejected")
	}
	_ = time.Second
}
