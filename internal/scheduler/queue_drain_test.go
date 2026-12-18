package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestDrainIdleQueuedTasks_RecoversStrandedReviewQueue(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	_ = st.SaveTask(ctx, domain.Task{
		ID:         "task_stranded_q",
		Source:     domain.SourceLocal,
		ExternalID: "ext-stranded-q",
		Title:      "测试空闲待验收任务队列自愈出队",
		Status:     domain.StatusReview,
		StationID:  domain.StationClaude,
		SessionID:  "claude-stranded-1",
		Detachable: true,
		QueuedMessages: []domain.QueuedMessage{
			{ID: "qm_1", Text: "第一条遗留排队指令", CreatedAt: time.Now().UTC()},
			{ID: "qm_2", Text: "第二条遗留排队指令", CreatedAt: time.Now().UTC()},
		},
	})

	livePTY := &mockNativePTYHandle{
		sid:   "claude-stranded-1",
		alive: true,
		cols:  120,
		rows:  36,
	}
	sched.mu.Lock()
	sched.registerManagedPTYLocked("task_stranded_q", domain.StationClaude, "fp_stranded", livePTY)
	sched.mu.Unlock()

	// Trigger two concurrent sweeps; only qm_1 should be popped and delivered (no double-pop!)
	sched.drainIdleQueuedTasks(ctx)
	sched.drainIdleQueuedTasks(ctx)

	deadline := time.Now().Add(2 * time.Second)
	var gotOut string
	for time.Now().Before(deadline) {
		livePTY.mu.Lock()
		gotOut = string(livePTY.written)
		livePTY.mu.Unlock()
		if strings.Contains(gotOut, "第一条遗留排队指令") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !strings.Contains(gotOut, "第一条遗留排队指令") {
		t.Fatalf("expected stranded qm_1 to be auto-drained to PTY, got %q", gotOut)
	}
	if strings.Contains(gotOut, "第二条遗留排队指令") {
		t.Fatalf("expected qm_2 to stay queued (no double-pop), got %q", gotOut)
	}
	after, _ := st.GetTask(ctx, "task_stranded_q")
	if after == nil || len(after.QueuedMessages) != 1 || after.QueuedMessages[0].ID != "qm_2" {
		t.Fatalf("expected only qm_2 remaining in queue, got %+v", after)
	}

	// Manually cancelled turn ("已取消本轮") must NOT be auto-drained by background sweep
	_ = st.SaveTask(ctx, domain.Task{
		ID:         "task_cancelled_turn_q",
		Source:     domain.SourceLocal,
		ExternalID: "ext-cancelled-turn-q",
		Title:      "测试手动停止后后台巡检不擅自出队",
		Status:     domain.StatusReview,
		Phase:      "已取消本轮",
		StationID:  domain.StationClaude,
		SessionID:  "claude-cancelled-1",
		Detachable: true,
		QueuedMessages: []domain.QueuedMessage{
			{ID: "qm_keep", Text: "停止后等待人工确认的排队内容", CreatedAt: time.Now().UTC()},
		},
	})
	sched.drainIdleQueuedTasks(ctx)
	kept, _ := st.GetTask(ctx, "task_cancelled_turn_q")
	if kept == nil || kept.Status != domain.StatusReview || len(kept.QueuedMessages) != 1 || kept.QueuedMessages[0].ID != "qm_keep" {
		t.Fatalf("expected manually cancelled turn queue to stay paused, got %+v", kept)
	}
}

func TestEnqueueMessage_IdlePausedTaskAutoDrains(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	_ = st.SaveTask(ctx, domain.Task{
		ID:         "task_paused_q",
		Source:     domain.SourceLocal,
		ExternalID: "ext-paused-q",
		Title:      "测试已停止本轮后再次排队自动发送",
		Status:     domain.StatusPaused,
		Phase:      "已停止本轮，可继续",
		StationID:  domain.StationClaude,
		SessionID:  "claude-paused-1",
		Detachable: true,
	})

	livePTY := &mockNativePTYHandle{
		sid:   "claude-paused-1",
		alive: true,
		cols:  120,
		rows:  36,
	}
	sched.mu.Lock()
	sched.registerManagedPTYLocked("task_paused_q", domain.StationClaude, "fp_paused", livePTY)
	sched.mu.Unlock()

	rem, err := sched.EnqueueMessage(ctx, "task_paused_q", "按新方案继续处理", nil)
	if err != nil {
		t.Fatalf("EnqueueMessage failed: %v", err)
	}
	if len(rem) != 0 {
		t.Fatalf("expected idle paused task to drain enqueued message immediately, remaining=%+v", rem)
	}

	deadline := time.Now().Add(2 * time.Second)
	var gotOut string
	for time.Now().Before(deadline) {
		livePTY.mu.Lock()
		gotOut = string(livePTY.written)
		livePTY.mu.Unlock()
		if strings.Contains(gotOut, "按新方案继续处理") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !strings.Contains(gotOut, "按新方案继续处理") {
		t.Fatalf("expected enqueued prompt delivered to idle paused PTY, got %q", gotOut)
	}
}

func TestDeliverQueuedMessageSync_OrcaEmptySessionRoutesToTerminalRecovery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	// Simulates Orca task whose tab was closed (SessionID == "") while popNextQueuedForAutoDrain set StatusRunning.
	_ = st.SaveTask(ctx, domain.Task{
		ID:            "task_orca_empty_sid",
		Source:        domain.SourceLocal,
		ExternalID:    "ext-orca-empty",
		Title:         "测试 Orca 失联后队列走终端恢复链路",
		Status:        domain.StatusRunning,
		Phase:         "正在自动发送排队消息…",
		StationID:     domain.StationOrca,
		SessionID:     "",
		OrcaResumeCmd: `agy --conversation "11111111-2222-3333-4444-555555555555"`,
		Detachable:    true,
	})

	inspectCalled := false
	sched.inspectDesktopFn = func(_ context.Context, stationID domain.StationID, _ string, _ string) (agents.DesktopSessionInfo, error) {
		inspectCalled = true
		if stationID != domain.StationOrca {
			t.Fatalf("unexpected stationID: %s", stationID)
		}
		return agents.DesktopSessionInfo{Found: false}, nil
	}

	err = sched.deliverQueuedMessageSync(ctx, "task_orca_empty_sid", "继续排查", false)
	if err == nil {
		t.Fatalf("expected error when mock inspect returns Found=false")
	}
	if !inspectCalled {
		t.Fatalf("expected Orca empty-SessionID drain to enter SendTerminalInputWithOpts recovery instead of failing in SendSteerWithOpts (err=%v)", err)
	}
	if strings.Contains(err.Error(), "当前任务会话已不可续接") {
		t.Fatalf("must NOT fall through to SendSteerWithOpts unresumable error, got: %v", err)
	}
}
