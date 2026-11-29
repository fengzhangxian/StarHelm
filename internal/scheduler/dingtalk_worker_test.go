package scheduler

import (
	"context"
	"fmt"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestDingTalkWorkerPriorityDebounceAndStop(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	w := sched.dtWorker

	// 1. Higher-priority event ("at-me") must NOT be overwritten by lower-priority ("group") on same CID
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.enqueuePending(ctx, "cid-1", "at-me", sources.DingTalkEventMeta{CID: "cid-1", MsgID: "m1", Text: "@我 请处理"}, 5*time.Second)
	w.enqueuePending(ctx, "cid-1", "group", sources.DingTalkEventMeta{CID: "cid-1", MsgID: "m2", Text: "收到"}, 10*time.Second)

	w.batchMu.Lock()
	ev := w.pending["cid-1"]
	w.batchMu.Unlock()
	if ev.kind != "at-me" || ev.meta.MsgID != "m1" {
		t.Fatalf("expected at-me event to survive lower-priority group event, got %+v", ev)
	}

	// 2. Higher-priority event arriving later replaces lower-priority and pulls batchFireAt forward
	w.clearBatchTimer()
	w.enqueuePending(ctx, "cid-2", "direct", sources.DingTalkEventMeta{CID: "cid-2", MsgID: "d1", Text: "看下日志"}, 30*time.Second)
	w.batchMu.Lock()
	firstFire := w.batchFireAt
	w.batchMu.Unlock()

	w.enqueuePending(ctx, "cid-2", "at-me", sources.DingTalkEventMeta{CID: "cid-2", MsgID: "a1", Text: "@我 紧急"}, 5*time.Second)
	w.batchMu.Lock()
	ev2 := w.pending["cid-2"]
	secondFire := w.batchFireAt
	w.batchMu.Unlock()
	if ev2.kind != "at-me" || ev2.meta.MsgID != "a1" {
		t.Fatalf("expected at-me to replace direct event, got %+v", ev2)
	}
	if !secondFire.Before(firstFire) {
		t.Fatalf("expected timer fire time to be pulled forward: first=%v second=%v", firstFire, secondFire)
	}

	// 3. Stop() cancels timer and drains pending cleanly
	w.Stop()
	w.batchMu.Lock()
	remPending := len(w.pending)
	remTimer := w.batchTimer
	w.batchMu.Unlock()
	if remPending != 0 || remTimer != nil {
		t.Fatalf("expected Stop() to clear pending and timer, got pending=%d timer=%v", remPending, remTimer)
	}

	// 4. dedupMark priority escalation + bounded FIFO eviction (retains recent IDs)
	if w.dedupMark("msg-p", "group") {
		t.Fatalf("first group msg should not be deduped")
	}
	if !w.dedupMark("msg-p", "group") {
		t.Fatalf("duplicate group msg should be deduped")
	}
	if w.dedupMark("msg-p", "at-me") {
		t.Fatalf("higher-priority at-me on same msgID should pass through")
	}
	if !w.dedupMark("msg-p", "direct") {
		t.Fatalf("lower-priority direct after at-me should be deduped")
	}
	for i := 0; i < 1050; i++ {
		w.dedupMark(fmt.Sprintf("fifo-%d", i), "group")
	}
	if !w.dedupMark("fifo-1049", "group") {
		t.Fatalf("most recent msgID must be retained after FIFO eviction")
	}
	if w.dedupMark("fifo-0", "group") {
		t.Fatalf("oldest msgID should have been evicted")
	}
}

func TestCloseTaskAndEditTaskAbortZombieAgents(t *testing.T) {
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
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: true}}
	sched.mu.Unlock()

	_ = st.SaveTask(ctx, domain.Task{
		ID: "t-close", Source: domain.SourceLocal, ExternalID: "e-close",
		Title: "运行中手动关闭测试", Status: domain.StatusInbox,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t-edit", Source: domain.SourceLocal, ExternalID: "e-edit",
		Title: "运行中编辑关闭测试", Status: domain.StatusInbox,
	})

	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"t-close"}, StationID: domain.StationClaude, IsCodeTask: false,
	}); err != nil {
		t.Fatalf("Dispatch t-close: %v", err)
	}
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"t-edit"}, StationID: domain.StationClaude, IsCodeTask: false,
	}); err != nil {
		t.Fatalf("Dispatch t-edit: %v", err)
	}

	msClose := claudeMock.sessions["t-close"]
	msEdit := claudeMock.sessions["t-edit"]
	if msClose == nil || msEdit == nil {
		t.Fatalf("expected active mock sessions")
	}

	// 1. CloseTask must abort the active session and keep StatusDone even if late EventCompleted/EventFailed arrives
	if err := sched.CloseTask(ctx, "t-close", "人工已确认完成", false); err != nil {
		t.Fatalf("CloseTask: %v", err)
	}
	msClose.mu.Lock()
	abortedClose := msClose.aborted
	msClose.mu.Unlock()
	if !abortedClose {
		t.Fatalf("expected CloseTask to abort active agent session")
	}

	msClose.emit(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "迟到的完成事件"})
	msClose.emit(agents.AgentEvent{Kind: agents.EventFailed, Error: "迟到的失败事件"})

	afterClose, _ := st.GetTask(ctx, "t-close")
	if afterClose == nil || afterClose.Status != domain.StatusDone {
		t.Fatalf("late agent events must NOT revert StatusDone, got %+v", afterClose)
	}

	// 2. EditTask setting local task to done must also abort active session
	if _, err := sched.EditTask(ctx, domain.TaskEditRequest{
		TaskID: "t-edit", Title: "运行中编辑关闭测试", StatusID: "done", StatusName: "已完成",
	}); err != nil {
		t.Fatalf("EditTask: %v", err)
	}
	msEdit.mu.Lock()
	abortedEdit := msEdit.aborted
	msEdit.mu.Unlock()
	if !abortedEdit {
		t.Fatalf("expected EditTask(done) to abort active agent session")
	}
}
