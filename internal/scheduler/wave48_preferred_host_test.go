package scheduler

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

type preferredHostSchedulerCoord struct {
	*sharedBrokerSyncCoord
	mu              sync.Mutex
	preferredHostID string
	preferredOnline bool
}

func newPreferredHostSchedulerCoord(broker *sharedLeaseBroker, selfHostID, preferredHostID string, preferredOnline bool) *preferredHostSchedulerCoord {
	return &preferredHostSchedulerCoord{
		sharedBrokerSyncCoord: &sharedBrokerSyncCoord{
			broker:       broker,
			selfHostID:   selfHostID,
			selfHostName: "PC-" + selfHostID,
		},
		preferredHostID: preferredHostID,
		preferredOnline: preferredOnline,
	}
}

func (c *preferredHostSchedulerCoord) SetPreferredOnline(online bool) {
	c.mu.Lock()
	c.preferredOnline = online
	c.mu.Unlock()
}

func (c *preferredHostSchedulerCoord) ShouldDeferToPreferredHost(_ context.Context) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.preferredHostID == "" || !c.preferredOnline || c.preferredHostID == c.selfHostID {
		return "", false
	}
	return c.preferredHostID, true
}

func TestWave48AutomationDeferralOverrideAndFailover(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	broker := newSharedLeaseBroker()
	coordB := newPreferredHostSchedulerCoord(broker, "host-B", "host-A", true)

	reg := agents.NewRegistry()
	sched := New(st, nil, nil, reg, nil, nil)
	sched.SetSyncCoordinator(coordB)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: true},
	}
	sched.mu.Unlock()

	now := time.Now().UTC()
	dueAt := now.Add(-2 * time.Minute).Truncate(time.Minute)

	// Rule 1: Unpinned (RunOnHostID == "") — should defer while preferred host-A is online.
	unpinnedRule, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "未指定主机定时巡检",
		Enabled:   true,
		Prompt:    "检查构建状态",
		StationID: domain.StationClaude,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
	})
	if err != nil {
		t.Fatalf("SaveAutomation unpinnedRule: %v", err)
	}
	unpinnedRule.NextRunAt = &dueAt
	if err := st.SaveAutomation(ctx, unpinnedRule); err != nil {
		t.Fatalf("SaveAutomation update unpinnedRule: %v", err)
	}

	// Rule 2: Explicitly pinned to host-B (RunOnHostID == "host-B") — MUST still run even while host-A is preferred & online!
	pinnedRule, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:        "本机专属定时任务",
		Enabled:     true,
		Prompt:      "运行本机检查",
		StationID:   domain.StationClaude,
		RunOnHostID: "host-B",
		Trigger:     domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
	})
	if err != nil {
		t.Fatalf("SaveAutomation pinnedRule: %v", err)
	}
	pinnedRule.NextRunAt = &dueAt
	if err := st.SaveAutomation(ctx, pinnedRule); err != nil {
		t.Fatalf("SaveAutomation update pinnedRule: %v", err)
	}

	slotKey := dueAt.UTC().Truncate(time.Minute).Format(time.RFC3339)
	unpinnedWBKey := "auto_slot:" + store.ComputeAutomationSyncKey(unpinnedRule) + ":" + slotKey
	pinnedWBKey := "auto_slot:" + store.ComputeAutomationSyncKey(pinnedRule) + ":" + slotKey

	// 1. Tick while preferred host-A is ONLINE.
	sched.tickAutomations(ctx, now)

	// Unpinned rule MUST NOT have acquired lease, MUST NOT have recorded slot writeback, and MUST NOT have advanced NextRunAt!
	if has, _ := st.HasWritebackKey(ctx, unpinnedWBKey); has {
		t.Fatalf("expected unpinned rule to defer while preferred host online, but writeback key %q was recorded", unpinnedWBKey)
	}
	unpinnedAfterOnline, _ := st.GetAutomation(ctx, unpinnedRule.ID)
	if unpinnedAfterOnline == nil || unpinnedAfterOnline.NextRunAt == nil || !unpinnedAfterOnline.NextRunAt.Equal(dueAt) {
		t.Fatalf("expected unpinned rule NextRunAt unchanged (%v) while deferred, got %+v", dueAt, unpinnedAfterOnline.NextRunAt)
	}
	broker.mu.Lock()
	for _, acq := range broker.acquiredLog {
		if strings.Contains(acq, store.ComputeAutomationSyncKey(unpinnedRule)) {
			broker.mu.Unlock()
			t.Fatalf("expected unpinned rule NOT to acquire auto:* lease while deferred, got %q", acq)
		}
	}
	broker.mu.Unlock()

	// Pinned rule (RunOnHostID == "host-B") MUST override preferred host and execute immediately!
	if has, _ := st.HasWritebackKey(ctx, pinnedWBKey); !has {
		t.Fatalf("expected explicitly pinned rule (RunOnHostID=host-B) to run despite preferred host-A online")
	}
	pinnedAfterOnline, _ := st.GetAutomation(ctx, pinnedRule.ID)
	if pinnedAfterOnline == nil || pinnedAfterOnline.NextRunAt == nil || !pinnedAfterOnline.NextRunAt.After(now) {
		t.Fatalf("expected pinned rule NextRunAt advanced past now, got %+v", pinnedAfterOnline.NextRunAt)
	}

	// 2. Failover: preferred host-A goes OFFLINE -> next tickAutomations picks up unpinned rule automatically!
	coordB.SetPreferredOnline(false)
	sched.tickAutomations(ctx, now.Add(5*time.Second))

	if has, _ := st.HasWritebackKey(ctx, unpinnedWBKey); !has {
		t.Fatalf("expected unpinned rule to fail over and run once preferred host goes offline")
	}
	unpinnedAfterFailover, _ := st.GetAutomation(ctx, unpinnedRule.ID)
	if unpinnedAfterFailover == nil || unpinnedAfterFailover.NextRunAt == nil || !unpinnedAfterFailover.NextRunAt.After(now) {
		t.Fatalf("expected unpinned rule NextRunAt advanced after failover execution, got %+v", unpinnedAfterFailover.NextRunAt)
	}
}

func TestWave48QueuedTaskDeferralAndExplicitTargetOverride(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	broker := newSharedLeaseBroker()
	coordB := newPreferredHostSchedulerCoord(broker, "host-B", "host-A", true)

	reg := agents.NewRegistry()
	sched := New(st, nil, nil, reg, nil, nil)
	sched.SetSyncCoordinator(coordB)
	// Do NOT mark claude ready so startTaskRun attempts fail deterministically into StatusFailed,
	// giving us an exact observable marker of whether promoteQueueLocked tried to start a task.
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: false},
	}
	sched.mu.Unlock()

	now := time.Now().UTC()
	unpinnedQueued := domain.Task{
		ID:          "tsk_unpinned_q",
		ExternalID:  "loc_unpinned_q",
		Source:      domain.SourceLocal,
		Title:       "未指定主机排队任务",
		Status:      domain.StatusQueued,
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		QueueOrder:  1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	pinnedQueued := domain.Task{
		ID:           "tsk_pinned_q",
		ExternalID:   "loc_pinned_q",
		Source:       domain.SourceLocal,
		Title:        "显式指定本机排队任务",
		Status:       domain.StatusQueued,
		TargetHostID: "host-B",
		StationID:    domain.StationClaude,
		StationName:  "Claude Code",
		QueueOrder:   2,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := st.SaveTask(ctx, unpinnedQueued); err != nil {
		t.Fatalf("save unpinnedQueued: %v", err)
	}
	if err := st.SaveTask(ctx, pinnedQueued); err != nil {
		t.Fatalf("save pinnedQueued: %v", err)
	}

	if !sched.shouldDeferAutoExecToPreferredHost(ctx) {
		t.Fatalf("expected shouldDeferAutoExecToPreferredHost=true while host-A online")
	}

	// 1. Promote while preferred host-A is online: unpinned task stays StatusQueued; pinned task is attempted!
	sched.promoteQueueLocked(ctx)

	gotUnpinned, _ := st.GetTask(ctx, unpinnedQueued.ID)
	if gotUnpinned == nil || gotUnpinned.Status != domain.StatusQueued {
		t.Fatalf("expected unpinned queued task to stay StatusQueued while preferred host online, got %+v", gotUnpinned)
	}
	gotPinned, _ := st.GetTask(ctx, pinnedQueued.ID)
	if gotPinned == nil || gotPinned.Status == domain.StatusQueued {
		t.Fatalf("expected explicitly targeted task (TargetHostID=host-B) to be promoted immediately, got status=%v", gotPinned.Status)
	}

	// 2. Preferred host-A goes offline -> promoteQueueLocked picks up the unpinned queued task!
	coordB.SetPreferredOnline(false)
	if sched.shouldDeferAutoExecToPreferredHost(ctx) {
		t.Fatalf("expected shouldDeferAutoExecToPreferredHost=false after host-A offline")
	}
	sched.promoteQueueLocked(ctx)

	gotUnpinnedAfter, _ := st.GetTask(ctx, unpinnedQueued.ID)
	if gotUnpinnedAfter == nil || gotUnpinnedAfter.Status == domain.StatusQueued {
		t.Fatalf("expected unpinned queued task to fail over and be promoted after preferred host offline, got status=%v", gotUnpinnedAfter.Status)
	}
}
