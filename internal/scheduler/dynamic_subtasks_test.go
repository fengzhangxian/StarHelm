package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
)

type captureHandle struct {
	sid    string
	detach bool
	mu     sync.Mutex
	inputs []string
	aborted bool
}

func (h *captureHandle) SendInput(_ context.Context, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inputs = append(h.inputs, text)
	return nil
}
func (h *captureHandle) Abort() error      { h.mu.Lock(); h.aborted = true; h.mu.Unlock(); return nil }
func (h *captureHandle) Detach() error     { return nil }
func (h *captureHandle) Detachable() bool  { return h.detach }
func (h *captureHandle) SessionID() string { return h.sid }
func (h *captureHandle) snapshotInputs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	cp := make([]string, len(h.inputs))
	copy(cp, h.inputs)
	return cp
}

func TestDynamicAppendAndRemoveOnRunningSingleTask(t *testing.T) {
	ctx := context.Background()
	h := &captureHandle{sid: "sid-live-1", detach: true}
	runner := &destructiveRunner{
		id: domain.StationClaude,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
			return h, nil
		},
	}
	st, sched := newDestructiveHarness(t, 2, runner)

	// Seed 2 inbox tasks, plus a local attachment on sub2.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "host-1", Source: domain.SourceLocal, ExternalID: "host-1",
		SourceLabel: "本地任务", Title: "修复登录态过期", Description: "排查 token 刷新失败",
		Status: domain.StatusInbox,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub-2", Source: domain.SourceLocal, ExternalID: "sub-2",
		SourceLabel: "本地任务", Title: "顺带修复退出按钮抖动", Description: "点击退出后偶发二次弹窗",
		Status: domain.StatusInbox,
	})
	tmpFile := filepath.Join(t.TempDir(), "repro.txt")
	_ = os.WriteFile(tmpFile, []byte("repro log"), 0o644)
	if _, err := sched.workspace.AddAttachment(ctx, "sub-2", tmpFile); err != nil {
		t.Fatalf("AddAttachment sub-2: %v", err)
	}

	// Dispatch host-1 so it is actively running with handle h.
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"host-1"}, StationID: domain.StationClaude, IsCodeTask: false,
	}); err != nil {
		t.Fatalf("DispatchBatch host-1: %v", err)
	}

	// Dynamically append sub-2 into running host-1 (in-place host promotion).
	res, err := sched.AppendSubtasksToTask(ctx, "host-1", []string{"sub-2"}, "这个顺手一起修")
	if err != nil {
		t.Fatalf("AppendSubtasksToTask: %v", err)
	}
	if res.NotifyStatus != "sent_live" {
		t.Fatalf("expected sent_live, got %s (%s)", res.NotifyStatus, res.NotifyHint)
	}
	if res.Task == nil || len(res.Task.Subtasks) != 2 {
		t.Fatalf("expected 2 subtasks after host promotion, got %+v", res.Task)
	}
	if !res.Task.Subtasks[0].IsHost || res.Task.Subtasks[0].TaskID != "host-1" {
		t.Fatalf("expected Subtasks[0] to be IsHost host-1, got %+v", res.Task.Subtasks[0])
	}
	if res.Task.Subtasks[1].TaskID != "sub-2" || res.Task.Subtasks[1].IsHost {
		t.Fatalf("expected Subtasks[1] to be sub-2, got %+v", res.Task.Subtasks[1])
	}
	// Verify live handle was NOT killed/restarted and received the append prompt + carried attachment!
	if h.aborted || runner.startCount.Load() != 1 {
		t.Fatalf("expected live session preserved without restart, aborted=%v starts=%d", h.aborted, runner.startCount.Load())
	}
	inputs := h.snapshotInputs()
	if len(inputs) != 1 || !strings.Contains(inputs[0], "顺带修复退出按钮抖动") || !strings.Contains(inputs[0], "repro.txt") || !strings.Contains(inputs[0], "这个顺手一起修") {
		t.Fatalf("unexpected live append prompt: %#v", inputs)
	}
	// Verify sub-2 is archived & bound to host-1
	sub2, _ := st.GetTask(ctx, "sub-2")
	if sub2 == nil || sub2.Status != domain.StatusArchived || sub2.ParentBatchID != "host-1" {
		t.Fatalf("expected sub-2 archived with ParentBatchID=host-1, got %+v", sub2)
	}
	// Attempting to remove the host task itself must fail cleanly.
	if _, err := sched.RemoveSubtaskFromTask(ctx, "host-1", "host-1", "", false); err == nil {
		t.Fatalf("expected removing IsHost subtask to be rejected")
	}

	// Remove sub-2 from host-1 with revertChanges=true.
	rmRes, err := sched.RemoveSubtaskFromTask(ctx, "host-1", "sub-2", "需求先不做", true)
	if err != nil {
		t.Fatalf("RemoveSubtaskFromTask: %v", err)
	}
	if rmRes.NotifyStatus != "sent_live" {
		t.Fatalf("expected sent_live on remove, got %s", rmRes.NotifyStatus)
	}
	// Host-promoted task should cleanly demote back to single task (len(Subtasks) == 0).
	if rmRes.Task == nil || len(rmRes.Task.Subtasks) != 0 {
		t.Fatalf("expected host task to demote back to single task, got subtasks=%+v", rmRes.Task.Subtasks)
	}
	// Removed sub-2 must immediately return to StatusInbox with ParentBatchID cleared.
	sub2After, _ := st.GetTask(ctx, "sub-2")
	if sub2After == nil || sub2After.Status != domain.StatusInbox || sub2After.ParentBatchID != "" {
		t.Fatalf("expected sub-2 restored to inbox, got %+v", sub2After)
	}
	inputs = h.snapshotInputs()
	if len(inputs) != 2 || !strings.Contains(inputs[1], "移出子任务") || !strings.Contains(inputs[1], "回滚该子任务相关的改动") || !strings.Contains(inputs[1], "需求先不做") {
		t.Fatalf("unexpected live remove prompt: %#v", inputs)
	}
}

func TestDynamicClassicBatchRemoveAndAppendOnQueuedTask(t *testing.T) {
	ctx := context.Background()
	runner := &destructiveRunner{id: domain.StationClaude}
	// maxConc=1 with a blocker running so the batch stays StatusQueued.
	st, sched := newDestructiveHarness(t, 1, runner)

	_ = st.SaveTask(ctx, domain.Task{ID: "blocker", Source: domain.SourceLocal, ExternalID: "blocker", Title: "占用槽位", Status: domain.StatusInbox})
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"blocker"}, StationID: domain.StationClaude}); err != nil {
		t.Fatalf("dispatch blocker: %v", err)
	}
	for _, id := range []string{"b1", "b2", "b3", "extra4"} {
		_ = st.SaveTask(ctx, domain.Task{
			ID: id, Source: domain.SourceLocal, ExternalID: id, SourceLabel: "本地任务",
			Title: "子项-" + id, Description: "详情-" + id, Status: domain.StatusInbox,
		})
	}
	batch, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs: []string{"b1", "b2", "b3"}, StationID: domain.StationClaude, Strategy: "merge",
	})
	if err != nil {
		t.Fatalf("DispatchBatch merge: %v", err)
	}
	if batch.Status != domain.StatusQueued || len(batch.Subtasks) != 3 {
		t.Fatalf("expected queued batch with 3 subtasks, got status=%s n=%d", batch.Status, len(batch.Subtasks))
	}

	// Remove b2 while queued -> 2 subtasks left, description & label rebuilt, b2 back in inbox.
	rmRes, err := sched.RemoveSubtaskFromTask(ctx, batch.ID, "b2", "", false)
	if err != nil {
		t.Fatalf("RemoveSubtaskFromTask b2: %v", err)
	}
	if rmRes.NotifyStatus != "queued_updated" || len(rmRes.Task.Subtasks) != 2 {
		t.Fatalf("unexpected remove result: %+v", rmRes)
	}
	if strings.Contains(rmRes.Task.Description, "子项-b2") || !strings.Contains(rmRes.Task.Description, "子项-b1") || !strings.Contains(rmRes.Task.Description, "子项-b3") {
		t.Fatalf("expected batch description rebuilt without b2, got:\n%s", rmRes.Task.Description)
	}
	b2, _ := st.GetTask(ctx, "b2")
	if b2 == nil || b2.Status != domain.StatusInbox || b2.ParentBatchID != "" {
		t.Fatalf("expected b2 restored to inbox, got %+v", b2)
	}

	// Append extra4 while queued -> 3 subtasks, description includes extra4.
	apRes, err := sched.AppendSubtasksToTask(ctx, batch.ID, []string{"extra4"}, "")
	if err != nil {
		t.Fatalf("AppendSubtasksToTask extra4: %v", err)
	}
	if apRes.NotifyStatus != "queued_updated" || len(apRes.Task.Subtasks) != 3 {
		t.Fatalf("unexpected append result: %+v", apRes)
	}
	if !strings.Contains(apRes.Task.Description, "子项-extra4") || apRes.Task.SourceLabel != "批量 3 项" {
		t.Fatalf("expected rebuilt metadata with extra4, got label=%q desc=%q", apRes.Task.SourceLabel, apRes.Task.Description)
	}

	// Remove down to 1 subtask, then verify removing the last subtask is rejected cleanly.
	if _, err := sched.RemoveSubtaskFromTask(ctx, batch.ID, "b3", "", false); err != nil {
		t.Fatalf("remove b3: %v", err)
	}
	if _, err := sched.RemoveSubtaskFromTask(ctx, batch.ID, "extra4", "", false); err != nil {
		t.Fatalf("remove extra4: %v", err)
	}
	if _, err := sched.RemoveSubtaskFromTask(ctx, batch.ID, "b1", "", false); err == nil {
		t.Fatalf("expected removing final remaining subtask of classic batch to fail")
	}
}

func TestHostPromotedLifecycleWithdrawAbortAndReview(t *testing.T) {
	ctx := context.Background()
	runner := &destructiveRunner{id: domain.StationClaude}
	st, sched := newDestructiveHarness(t, 1, runner)

	// 1) Queued host-promoted task -> WithdrawQueued restores BOTH host (not archived!) and child to inbox.
	_ = st.SaveTask(ctx, domain.Task{ID: "blk", Source: domain.SourceLocal, ExternalID: "blk", Title: "占位", Status: domain.StatusInbox})
	_, _ = sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"blk"}, StationID: domain.StationClaude})
	_ = st.SaveTask(ctx, domain.Task{ID: "qh1", Source: domain.SourceLocal, ExternalID: "qh1", Title: "排队主任务", Status: domain.StatusInbox})
	_ = st.SaveTask(ctx, domain.Task{ID: "qc1", Source: domain.SourceLocal, ExternalID: "qc1", Title: "排队追加项", Status: domain.StatusInbox})
	_, _ = sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"qh1"}, StationID: domain.StationClaude})
	if _, err := sched.AppendSubtasksToTask(ctx, "qh1", []string{"qc1"}, ""); err != nil {
		t.Fatalf("append queued: %v", err)
	}
	if err := sched.WithdrawQueued(ctx, "qh1"); err != nil {
		t.Fatalf("WithdrawQueued host-promoted: %v", err)
	}
	qh1, _ := st.GetTask(ctx, "qh1")
	qc1, _ := st.GetTask(ctx, "qc1")
	if qh1 == nil || qh1.Status != domain.StatusInbox || len(qh1.Subtasks) != 0 {
		t.Fatalf("expected host qh1 restored to clean inbox task, got %+v", qh1)
	}
	if qc1 == nil || qc1.Status != domain.StatusInbox || qc1.ParentBatchID != "" {
		t.Fatalf("expected child qc1 restored to inbox, got %+v", qc1)
	}

	// 2) Running host-promoted task -> AbortTask keeps host StatusCancelled (not Archived!) and restores child to inbox.
	_ = st.SaveTask(ctx, domain.Task{ID: "ac1", Source: domain.SourceLocal, ExternalID: "ac1", Title: "运行追加项", Status: domain.StatusInbox})
	if _, err := sched.AppendSubtasksToTask(ctx, "blk", []string{"ac1"}, ""); err != nil {
		t.Fatalf("append running blk: %v", err)
	}
	if err := sched.AbortTask(ctx, "blk"); err != nil {
		t.Fatalf("AbortTask host-promoted: %v", err)
	}
	blkAfter, _ := st.GetTask(ctx, "blk")
	ac1After, _ := st.GetTask(ctx, "ac1")
	if blkAfter == nil || blkAfter.Status != domain.StatusCancelled || len(blkAfter.Subtasks) != 0 {
		t.Fatalf("expected host blk cancelled & demoted, got %+v", blkAfter)
	}
	if ac1After == nil || ac1After.Status != domain.StatusInbox || ac1After.ParentBatchID != "" {
		t.Fatalf("expected child ac1 restored to inbox on abort, got %+v", ac1After)
	}

	// 3) Review task -> Remove without revert does NOT wake agent; Append auto-resumes detachable session!
	_ = st.SaveTask(ctx, domain.Task{
		ID: "rv1", Source: domain.SourceLocal, ExternalID: "rv1", Title: "待验收主任务",
		Status: domain.StatusReview, StationID: domain.StationClaude, StationName: "Claude Code",
		SessionID: "sid-rv1", Detachable: true,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "rv1", Title: "待验收主任务", IsHost: true},
			{TaskID: "rvsub1", Title: "待验收子项", SourceLbl: "本地"},
		},
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "rvsub1", Source: domain.SourceLocal, ExternalID: "rvsub1", Title: "待验收子项",
		Status: domain.StatusArchived, ParentBatchID: "rv1",
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "rvadd1", Source: domain.SourceLocal, ExternalID: "rvadd1", Title: "待验收新追加项",
		Status: domain.StatusInbox,
	})
	startsBefore := runner.startCount.Load()
	rmRev, err := sched.RemoveSubtaskFromTask(ctx, "rv1", "rvsub1", "", false)
	if err != nil {
		t.Fatalf("remove on review: %v", err)
	}
	if rmRev.NotifyStatus != "not_needed" || runner.startCount.Load() != startsBefore {
		t.Fatalf("expected review remove without revert not to wake agent, status=%s starts=%d->%d", rmRev.NotifyStatus, startsBefore, runner.startCount.Load())
	}
	apRev, err := sched.AppendSubtasksToTask(ctx, "rv1", []string{"rvadd1"}, "顺便补做这项")
	if err != nil {
		t.Fatalf("append on review: %v", err)
	}
	if apRev.NotifyStatus != "resumed" {
		t.Fatalf("expected review append to auto-resume detachable session, got %s (%s)", apRev.NotifyStatus, apRev.NotifyHint)
	}
	if runner.startCount.Load() != startsBefore+1 {
		t.Fatalf("expected runner to resume session once, starts=%d->%d", startsBefore, runner.startCount.Load())
	}
}

func TestAppendRejectsInvalidTargetsAtomically(t *testing.T) {
	ctx := context.Background()
	runner := &destructiveRunner{id: domain.StationClaude}
	st, sched := newDestructiveHarness(t, 2, runner)

	_ = st.SaveTask(ctx, domain.Task{ID: "run1", Source: domain.SourceLocal, ExternalID: "run1", Title: "运行中", Status: domain.StatusRunning, StationID: domain.StationClaude})
	_ = st.SaveTask(ctx, domain.Task{ID: "good1", Source: domain.SourceLocal, ExternalID: "good1", Title: "正常待办", Status: domain.StatusInbox})
	_ = st.SaveTask(ctx, domain.Task{ID: "done1", Source: domain.SourceLocal, ExternalID: "done1", Title: "已完成", Status: domain.StatusDone})

	// Appending [good1, done1] must fail atomically and NOT archive good1!
	if _, err := sched.AppendSubtasksToTask(ctx, "run1", []string{"good1", "done1"}, ""); err == nil {
		t.Fatalf("expected appending done task to fail")
	}
	good1, _ := st.GetTask(ctx, "good1")
	if good1 == nil || good1.Status != domain.StatusInbox || good1.ParentBatchID != "" {
		t.Fatalf("expected atomic rollback leaving good1 in inbox, got %+v", good1)
	}
	// Self-append rejected
	if _, err := sched.AppendSubtasksToTask(ctx, "run1", []string{"run1"}, ""); err == nil {
		t.Fatalf("expected self-append to be rejected")
	}
}

func TestHostPromotedArchiveUnarchiveEditAndCheckpointIsolation(t *testing.T) {
	ctx := context.Background()
	h := &captureHandle{sid: "sid-cp-1", detach: true}
	runner := &destructiveRunner{
		id: domain.StationClaude,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
			return h, nil
		},
	}
	st, sched := newDestructiveHarness(t, 2, runner)

	// 1) Archive unfinished host-promoted task -> UnarchiveTask succeeds (NOT bricked!), child restored to inbox.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "arch-h1", Source: domain.SourceLocal, ExternalID: "arch-h1", Title: "归档测试主任务",
		Status: domain.StatusReview,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "arch-h1", Title: "归档测试主任务", IsHost: true},
			{TaskID: "arch-c1", Title: "归档测试子项", SourceLbl: "本地"},
		},
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "arch-c1", Source: domain.SourceLocal, ExternalID: "arch-c1", Title: "归档测试子项",
		Status: domain.StatusArchived, ParentBatchID: "arch-h1",
	})
	if err := sched.ArchiveTask(ctx, "arch-h1"); err != nil {
		t.Fatalf("ArchiveTask unfinished host-promoted: %v", err)
	}
	c1AfterArch, _ := st.GetTask(ctx, "arch-c1")
	if c1AfterArch == nil || c1AfterArch.Status != domain.StatusInbox || c1AfterArch.ParentBatchID != "" {
		t.Fatalf("expected child restored to inbox on archive, got %+v", c1AfterArch)
	}
	if err := sched.UnarchiveTask(ctx, "arch-h1", "inbox"); err != nil {
		t.Fatalf("UnarchiveTask host-promoted should NOT be bricked: %v", err)
	}
	h1Restored, _ := st.GetTask(ctx, "arch-h1")
	if h1Restored == nil || h1Restored.Status != domain.StatusInbox || len(h1Restored.Subtasks) != 0 {
		t.Fatalf("expected unarchived host in clean inbox state, got %+v", h1Restored)
	}

	// 2) Archive finished host-promoted task -> UnarchiveTask("inbox") demotes host & restores bound child.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "fin-h1", Source: domain.SourceLocal, ExternalID: "fin-h1", Title: "已完成主任务",
		Status: domain.StatusDone,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "fin-h1", Title: "已完成主任务", IsHost: true, Done: true},
			{TaskID: "fin-c1", Title: "已完成子项", SourceLbl: "本地", Done: true},
		},
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "fin-c1", Source: domain.SourceLocal, ExternalID: "fin-c1", Title: "已完成子项",
		Status: domain.StatusDone, ParentBatchID: "fin-h1",
	})
	if err := sched.ArchiveTask(ctx, "fin-h1"); err != nil {
		t.Fatalf("ArchiveTask finished host-promoted: %v", err)
	}
	if err := sched.UnarchiveTask(ctx, "fin-h1", "inbox"); err != nil {
		t.Fatalf("UnarchiveTask finished host-promoted: %v", err)
	}
	finH1, _ := st.GetTask(ctx, "fin-h1")
	finC1, _ := st.GetTask(ctx, "fin-c1")
	if finH1 == nil || finH1.Status != domain.StatusInbox || len(finH1.Subtasks) != 0 {
		t.Fatalf("expected fin-h1 demoted to inbox, got %+v", finH1)
	}
	if finC1 == nil || finC1.Status != domain.StatusInbox || finC1.ParentBatchID != "" {
		t.Fatalf("expected fin-c1 detached and restored to inbox, got %+v", finC1)
	}

	// 3) Unchecking IsHost in ReviewAcceptWithSubtasks / CloseTaskWithSubtasks is rejected cleanly.
	_ = st.SaveTask(ctx, domain.Task{
		ID: "acc-h1", Source: domain.SourceLocal, ExternalID: "acc-h1", Title: "验收主任务",
		Status: domain.StatusReview,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "acc-h1", Title: "验收主任务", IsHost: true},
			{TaskID: "acc-c1", Title: "验收子项", SourceLbl: "本地"},
		},
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "acc-c1", Source: domain.SourceLocal, ExternalID: "acc-c1", Title: "验收子项",
		Status: domain.StatusArchived, ParentBatchID: "acc-h1",
	})
	if _, err := sched.ReviewAcceptWithSubtasks(ctx, "acc-h1", false, "", "", "", []string{"acc-c1"}, true); err == nil {
		t.Fatalf("expected unchecking IsHost in ReviewAcceptWithSubtasks to fail")
	}
	if err := sched.CloseTaskWithSubtasks(ctx, "acc-h1", "", false, "", "", []string{"acc-c1"}, true); err == nil {
		t.Fatalf("expected unchecking IsHost in CloseTaskWithSubtasks to fail")
	}

	// 4) StatusNeedsMe dynamic append buffers into pendingSubtaskPrompt and flushes AFTER ReplyCheckpoint cleanly!
	_ = st.SaveTask(ctx, domain.Task{
		ID: "cp-h1", Source: domain.SourceLocal, ExternalID: "cp-h1", Title: "卡点主任务", Status: domain.StatusInbox,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "cp-c1", Source: domain.SourceLocal, ExternalID: "cp-c1", Title: "修复拒绝按钮文案", Status: domain.StatusInbox,
	})
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{TaskIDs: []string{"cp-h1"}, StationID: domain.StationClaude}); err != nil {
		t.Fatalf("dispatch cp-h1: %v", err)
	}
	_, _ = st.UpdateTask(ctx, "cp-h1", func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusNeedsMe
		return true, nil
	})
	_ = st.SaveCheckpoint(ctx, domain.Checkpoint{
		ID: "chk-1", TaskID: "cp-h1", RunID: "run-1", Kind: "permission", Title: "允许执行", Prompt: "Allow bash?",
	})
	apCP, err := sched.AppendSubtasksToTask(ctx, "cp-h1", []string{"cp-c1"}, "")
	if err != nil {
		t.Fatalf("append on needs_me: %v", err)
	}
	if apCP.NotifyStatus != "recorded_only" {
		t.Fatalf("expected recorded_only on needs_me, got %s", apCP.NotifyStatus)
	}
	if len(h.snapshotInputs()) != 0 {
		t.Fatalf("expected NO SendInput during needs_me checkpoint wait, got %#v", h.snapshotInputs())
	}
	if err := sched.ReplyCheckpoint(ctx, "cp-h1", "允许"); err != nil {
		t.Fatalf("ReplyCheckpoint: %v", err)
	}
	cpInputs := h.snapshotInputs()
	if len(cpInputs) != 2 || cpInputs[0] != "允许" || !strings.Contains(cpInputs[1], "修复拒绝按钮文案") {
		t.Fatalf("expected clean checkpoint reply first then separate subtask follow-up, got %#v", cpInputs)
	}

	// 5) Attachment carryover dedup & clean Name preservation (no att_<id>_ double prefix)
	tmpF := filepath.Join(t.TempDir(), "spec.txt")
	_ = os.WriteFile(tmpF, []byte("spec content"), 0o644)
	_ = st.SaveTask(ctx, domain.Task{ID: "att-sub", Source: domain.SourceLocal, ExternalID: "att-sub", Title: "带附件待办", Status: domain.StatusInbox})
	if _, err := sched.workspace.AddAttachment(ctx, "att-sub", tmpF); err != nil {
		t.Fatalf("AddAttachment: %v", err)
	}
	if _, err := sched.AppendSubtasksToTask(ctx, "cp-h1", []string{"att-sub"}, ""); err != nil {
		t.Fatalf("append att-sub 1: %v", err)
	}
	if _, err := sched.RemoveSubtaskFromTask(ctx, "cp-h1", "att-sub", "", false); err != nil {
		t.Fatalf("remove att-sub: %v", err)
	}
	if _, err := sched.AppendSubtasksToTask(ctx, "cp-h1", []string{"att-sub"}, ""); err != nil {
		t.Fatalf("append att-sub 2: %v", err)
	}
	attsAfter, _ := st.ListAttachments(ctx, "cp-h1")
	if len(attsAfter) != 1 || attsAfter[0].Name != "spec.txt" || !attsAfter[0].Delivered {
		t.Fatalf("expected 1 deduplicated attachment named spec.txt delivered=true, got %+v", attsAfter)
	}
}

func TestAppendSubtaskToUnshelvedOrcaReviewTaskAutoResumes(t *testing.T) {
	ctx := context.Background()
	var capturedSpec agents.RunSpec
	h := &captureHandle{sid: "term_reopened_1", detach: true}
	runner := &destructiveRunner{
		id: domain.StationOrca,
		startHook: func(spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
			capturedSpec = spec
			emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
			return h, nil
		},
	}
	st, sched := newDestructiveHarness(t, 2, runner)
	sched.mu.Lock()
	sched.stations = append(sched.stations, domain.StationProbe{
		ID: domain.StationOrca, Name: "Orca", Ready: true, SupportsDetach: true, EffectivePath: "orca.exe",
	})
	sched.mu.Unlock()
	sched.closeDesktopFn = func(_ context.Context, _ domain.StationID, _ string, _ agents.OrcaRecoveryRequest) error {
		return nil
	}

	_ = st.SaveTask(ctx, domain.Task{
		ID:             "orca-batch-1",
		Source:         domain.SourceLocal,
		ExternalID:     "orca-batch-1",
		Title:          "批处理：承接周报所列重点工作 等 2 项",
		Status:         domain.StatusReview,
		StationID:      domain.StationOrca,
		StationName:    "Orca",
		SessionID:      "term_old_closed",
		OrcaPaneKey:    "pane_old:1",
		OrcaSessionID:  "orca_sid_batch_1",
		OrcaWorktreeID: "folder:wt-1",
		OrcaResumeCmd:  `agy --conversation "d0dd4fae-7544-4f04-9585-85e7e9fb0f20"`,
		Detachable:     true,
		Summary:        "前两项已完成",
		Subtasks: []domain.BatchSubtask{
			{TaskID: "sub-1", Title: "承接周报所列重点工作", SourceLbl: "钉钉→滴答"},
			{TaskID: "sub-2", Title: "评估A/B测试方案", SourceLbl: "钉钉→滴答"},
		},
	})
	_ = st.SaveTask(ctx, domain.Task{ID: "sub-1", Source: domain.SourceLocal, ExternalID: "sub-1", Title: "承接周报所列重点工作", Status: domain.StatusArchived, ParentBatchID: "orca-batch-1"})
	_ = st.SaveTask(ctx, domain.Task{ID: "sub-2", Source: domain.SourceLocal, ExternalID: "sub-2", Title: "评估A/B测试方案", Status: domain.StatusArchived, ParentBatchID: "orca-batch-1"})
	_ = st.SaveTask(ctx, domain.Task{ID: "sub-3", Source: domain.SourceLocal, ExternalID: "sub-3", Title: "完善OONA云侧工作规划", Description: "单列搜索引擎优化", Status: domain.StatusInbox})

	// 1. Shelve closes Orca tab and clears SessionID/OrcaPaneKey while preserving OrcaResumeCmd/OrcaSessionID.
	shelved, err := sched.ShelveTask(ctx, "orca-batch-1")
	if err != nil {
		t.Fatalf("ShelveTask: %v", err)
	}
	if shelved.SessionID != "" || shelved.OrcaPaneKey != "" || shelved.OrcaResumeCmd == "" {
		t.Fatalf("unexpected shelved task state: sid=%q pane=%q resume=%q", shelved.SessionID, shelved.OrcaPaneKey, shelved.OrcaResumeCmd)
	}

	// 2. Unshelve back to review (dragging from shelved -> pending review).
	restored, err := sched.UnshelveTask(ctx, "orca-batch-1", "review")
	if err != nil {
		t.Fatalf("UnshelveTask: %v", err)
	}
	if restored.Status != domain.StatusReview || restored.SessionID != "" {
		t.Fatalf("expected StatusReview with empty SessionID after unshelve, got st=%s sid=%q", restored.Status, restored.SessionID)
	}

	// 3. Appending a new subtask must auto-resume via preserved OrcaResumeCmd rather than leaving it stuck in review!
	apRes, err := sched.AppendSubtasksToTask(ctx, "orca-batch-1", []string{"sub-3"}, "补充搜索引擎优化")
	if err != nil {
		t.Fatalf("AppendSubtasksToTask: %v", err)
	}
	if apRes.NotifyStatus != "resumed" {
		t.Fatalf("expected auto-resume on unshelved Orca review task, got notifyStatus=%q hint=%q", apRes.NotifyStatus, apRes.NotifyHint)
	}
	if runner.startCount.Load() != 1 {
		t.Fatalf("expected runner to start once to reopen Orca session, got %d", runner.startCount.Load())
	}
	if capturedSpec.OrcaResumeCmd != `agy --conversation "d0dd4fae-7544-4f04-9585-85e7e9fb0f20"` || capturedSpec.OrcaSessionID != "orca_sid_batch_1" {
		t.Fatalf("expected preserved Orca recovery fields in RunSpec, got resumeCmd=%q orcaSid=%q", capturedSpec.OrcaResumeCmd, capturedSpec.OrcaSessionID)
	}
	if !strings.Contains(capturedSpec.ResumePrompt, "完善OONA云侧工作规划") {
		t.Fatalf("expected ResumePrompt to contain newly appended subtask title, got %q", capturedSpec.ResumePrompt)
	}
}
