package scheduler

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

type execPolicySchedulerCoord struct {
	*sharedBrokerSyncCoord
	mu           sync.Mutex
	workOwners   map[string]string
	defaultOwner string
	queriedKeys  []string
}

func newExecPolicySchedulerCoord(broker *sharedLeaseBroker, selfHostID, defaultOwner string, workOwners map[string]string) *execPolicySchedulerCoord {
	cp := make(map[string]string, len(workOwners))
	for k, v := range workOwners {
		cp[k] = v
	}
	return &execPolicySchedulerCoord{
		sharedBrokerSyncCoord: &sharedBrokerSyncCoord{
			broker:       broker,
			selfHostID:   selfHostID,
			selfHostName: "PC-" + selfHostID,
		},
		workOwners:   cp,
		defaultOwner: defaultOwner,
	}
}

func (c *execPolicySchedulerCoord) ShouldDeferAutoExecution(_ context.Context, workKey string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queriedKeys = append(c.queriedKeys, workKey)
	owner, ok := c.workOwners[workKey]
	if !ok {
		owner = c.defaultOwner
	}
	if owner == "" || owner == c.selfHostID {
		return owner, false
	}
	return owner, true
}

func (c *execPolicySchedulerCoord) HasQueriedWorkKey(workKey string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range c.queriedKeys {
		if k == workKey {
			return true
		}
	}
	return false
}

func TestWave50AutomationPerSlotRoutingAndPinPrecedence(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	broker := newSharedLeaseBroker()
	reg := agents.NewRegistry()
	sched := New(st, nil, nil, reg, nil, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: true},
	}
	sched.mu.Unlock()

	now := time.Now().UTC()
	dueAt := now.Add(-2 * time.Minute).Truncate(time.Minute)

	ruleForA, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "轮询归属主机A的规则",
		Enabled:   true,
		Prompt:    "检查任务A",
		StationID: domain.StationClaude,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
	})
	if err != nil {
		t.Fatalf("SaveAutomation ruleForA: %v", err)
	}
	ruleForA.NextRunAt = &dueAt
	if err := st.SaveAutomation(ctx, ruleForA); err != nil {
		t.Fatalf("save ruleForA: %v", err)
	}

	ruleForB, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "轮询归属主机B的规则",
		Enabled:   true,
		Prompt:    "检查任务B",
		StationID: domain.StationClaude,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
	})
	if err != nil {
		t.Fatalf("SaveAutomation ruleForB: %v", err)
	}
	ruleForB.NextRunAt = &dueAt
	if err := st.SaveAutomation(ctx, ruleForB); err != nil {
		t.Fatalf("save ruleForB: %v", err)
	}

	pinnedRuleB, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:        "显式固定主机B的规则",
		Enabled:     true,
		Prompt:      "本机固定巡检",
		StationID:   domain.StationClaude,
		RunOnHostID: "host-B",
		Trigger:     domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
	})
	if err != nil {
		t.Fatalf("SaveAutomation pinnedRuleB: %v", err)
	}
	pinnedRuleB.NextRunAt = &dueAt
	if err := st.SaveAutomation(ctx, pinnedRuleB); err != nil {
		t.Fatalf("save pinnedRuleB: %v", err)
	}

	slotKey := dueAt.UTC().Truncate(time.Minute).Format(time.RFC3339)
	syncKeyA := store.ComputeAutomationSyncKey(ruleForA)
	syncKeyB := store.ComputeAutomationSyncKey(ruleForB)
	syncKeyPinned := store.ComputeAutomationSyncKey(pinnedRuleB)

	workKeyA := fmt.Sprintf("auto:%s:%s", syncKeyA, slotKey)
	workKeyB := fmt.Sprintf("auto:%s:%s", syncKeyB, slotKey)
	workKeyPinned := fmt.Sprintf("auto:%s:%s", syncKeyPinned, slotKey)

	coordB := newExecPolicySchedulerCoord(broker, "host-B", "host-A", map[string]string{
		workKeyA:      "host-A",
		workKeyB:      "host-B",
		workKeyPinned: "host-A", // Explicit RunOnHostID="host-B" MUST override policy!
	})
	sched.SetSyncCoordinator(coordB)

	sched.tickAutomations(ctx, now)

	// Rule A: deferred to host-A (no writeback key, no lease acquired, NextRunAt untouched).
	if !coordB.HasQueriedWorkKey(workKeyA) {
		t.Fatalf("expected tickAutomations to query workKey %q", workKeyA)
	}
	if has, _ := st.HasWritebackKey(ctx, "auto_slot:"+syncKeyA+":"+slotKey); has {
		t.Fatalf("expected ruleForA to defer to host-A, but slot writeback was recorded")
	}
	gotA, _ := st.GetAutomation(ctx, ruleForA.ID)
	if gotA == nil || gotA.NextRunAt == nil || !gotA.NextRunAt.Equal(dueAt) {
		t.Fatalf("expected ruleForA NextRunAt unchanged (%v), got %+v", dueAt, gotA.NextRunAt)
	}
	broker.mu.Lock()
	for _, acq := range broker.acquiredLog {
		if strings.Contains(acq, syncKeyA) {
			broker.mu.Unlock()
			t.Fatalf("expected ruleForA NOT to acquire lease while deferred, got %q", acq)
		}
	}
	broker.mu.Unlock()

	// Rule B: assigned to host-B via per-slot workKey -> executes immediately!
	if !coordB.HasQueriedWorkKey(workKeyB) {
		t.Fatalf("expected tickAutomations to query workKey %q", workKeyB)
	}
	if has, _ := st.HasWritebackKey(ctx, "auto_slot:"+syncKeyB+":"+slotKey); !has {
		t.Fatalf("expected ruleForB assigned to host-B to execute immediately")
	}
	gotB, _ := st.GetAutomation(ctx, ruleForB.ID)
	if gotB == nil || gotB.NextRunAt == nil || !gotB.NextRunAt.After(now) {
		t.Fatalf("expected ruleForB NextRunAt advanced past now, got %+v", gotB.NextRunAt)
	}

	// Pinned Rule B: explicit RunOnHostID="host-B" overrides policy and executes without deferring!
	if has, _ := st.HasWritebackKey(ctx, "auto_slot:"+syncKeyPinned+":"+slotKey); !has {
		t.Fatalf("expected pinnedRuleB (RunOnHostID=host-B) to override policy and execute")
	}
	if coordB.HasQueriedWorkKey(workKeyPinned) {
		t.Fatalf("expected pinnedRuleB NOT to consult auto-exec deferral policy when RunOnHostID is set")
	}
}

func TestWave50QueuedTaskPerTaskRouting(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	taskForA := domain.Task{
		ID:          "tsk_w50_a",
		ExternalID:  "loc_w50_a",
		Source:      domain.SourceLocal,
		Title:       "分配给主机A的排队任务",
		Status:      domain.StatusQueued,
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		QueueOrder:  1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	taskForB := domain.Task{
		ID:          "tsk_w50_b",
		ExternalID:  "loc_w50_b",
		Source:      domain.SourceLocal,
		Title:       "分配给主机B的排队任务",
		Status:      domain.StatusQueued,
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		QueueOrder:  2,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	pinnedTaskB := domain.Task{
		ID:           "tsk_w50_pinned",
		ExternalID:   "loc_w50_pinned",
		Source:       domain.SourceLocal,
		Title:        "显式指定主机B的排队任务",
		Status:       domain.StatusQueued,
		TargetHostID: "host-B",
		StationID:    domain.StationClaude,
		StationName:  "Claude Code",
		QueueOrder:   3,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	for _, tk := range []domain.Task{taskForA, taskForB, pinnedTaskB} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("save %s: %v", tk.ID, err)
		}
	}

	keyA := "task:" + taskCanonicalSyncKey(taskForA)
	keyB := "task:" + taskCanonicalSyncKey(taskForB)
	keyPinned := "task:" + taskCanonicalSyncKey(pinnedTaskB)

	broker := newSharedLeaseBroker()
	coordB := newExecPolicySchedulerCoord(broker, "host-B", "host-A", map[string]string{
		keyA:      "host-A",
		keyB:      "host-B",
		keyPinned: "host-A", // Explicit TargetHostID="host-B" MUST override policy!
	})

	reg := agents.NewRegistry()
	sched := New(st, nil, nil, reg, nil, nil)
	sched.SetSyncCoordinator(coordB)
	// Keep claude non-ready so startTaskRun deterministically marks attempted tasks StatusFailed.
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: false},
	}
	sched.mu.Unlock()

	sched.promoteQueueLocked(ctx)

	if !coordB.HasQueriedWorkKey(keyA) || !coordB.HasQueriedWorkKey(keyB) {
		t.Fatalf("expected promoteQueueLocked to query per-task workKeys %q and %q", keyA, keyB)
	}
	gotA, _ := st.GetTask(ctx, taskForA.ID)
	if gotA == nil || gotA.Status != domain.StatusQueued {
		t.Fatalf("expected taskForA assigned to host-A to stay StatusQueued, got %+v", gotA)
	}
	gotB, _ := st.GetTask(ctx, taskForB.ID)
	if gotB == nil || gotB.Status == domain.StatusQueued {
		t.Fatalf("expected taskForB assigned to host-B to be promoted, got status=%v", gotB.Status)
	}
	gotPinned, _ := st.GetTask(ctx, pinnedTaskB.ID)
	if gotPinned == nil || gotPinned.Status == domain.StatusQueued {
		t.Fatalf("expected pinnedTaskB (TargetHostID=host-B) to override policy and be promoted, got status=%v", gotPinned.Status)
	}
}

func TestWave50ScheduledDispatchAndDependencyPerWorkKeyRouting(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Minute)
	dueAt := now.Add(-1 * time.Minute)

	schedA := domain.Task{
		ID:                  "tsk_sched_a",
		ExternalID:          "loc_sched_a",
		Source:              domain.SourceLocal,
		Title:               "预约归属A",
		Status:              domain.StatusInbox,
		StationID:           domain.StationClaude,
		ScheduledDispatchAt: &dueAt,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	schedB := domain.Task{
		ID:                  "tsk_sched_b",
		ExternalID:          "loc_sched_b",
		Source:              domain.SourceLocal,
		Title:               "预约归属B",
		Status:              domain.StatusInbox,
		StationID:           domain.StationClaude,
		ScheduledDispatchAt: &dueAt,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	pred := domain.Task{
		ID:         "tsk_pred_done",
		ExternalID: "loc_pred_done",
		Source:     domain.SourceLocal,
		Title:      "前置任务",
		Status:     domain.StatusDone,
		StationID:  domain.StationClaude,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	depForA := domain.Task{
		ID:                "tsk_dep_a",
		ExternalID:        "loc_dep_a",
		Source:            domain.SourceLocal,
		Title:             "依赖任务A",
		Status:            domain.StatusInbox,
		DependsOnTaskID:   pred.ID,
		AutoDispatchOnDep: true,
		StationID:         domain.StationClaude,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	depForB := domain.Task{
		ID:                "tsk_dep_b",
		ExternalID:        "loc_dep_b",
		Source:            domain.SourceLocal,
		Title:             "依赖任务B",
		Status:            domain.StatusInbox,
		DependsOnTaskID:   pred.ID,
		AutoDispatchOnDep: true,
		StationID:         domain.StationClaude,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	for _, tk := range []domain.Task{schedA, schedB, pred, depForA, depForB} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("save %s: %v", tk.ID, err)
		}
	}

	schedWorkKeyA := "sched:" + taskCanonicalSyncKey(schedA) + ":" + dueAt.UTC().Format("2006-01-02T15:04")
	schedWorkKeyB := "sched:" + taskCanonicalSyncKey(schedB) + ":" + dueAt.UTC().Format("2006-01-02T15:04")
	depWorkKeyA := "task:" + taskCanonicalSyncKey(depForA)
	depWorkKeyB := "task:" + taskCanonicalSyncKey(depForB)

	broker := newSharedLeaseBroker()
	coordB := newExecPolicySchedulerCoord(broker, "host-B", "host-A", map[string]string{
		schedWorkKeyA: "host-A",
		schedWorkKeyB: "host-B",
		depWorkKeyA:   "host-A",
		depWorkKeyB:   "host-B",
	})

	reg := agents.NewRegistry()
	sched := New(st, nil, nil, reg, nil, nil)
	sched.SetSyncCoordinator(coordB)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: false},
	}
	sched.mu.Unlock()

	// 1. tickTaskSchedules routes by sched:<syncKey>:<YYYY-MM-DDTHH:MM>
	sched.tickTaskSchedules(ctx, now)
	if !coordB.HasQueriedWorkKey(schedWorkKeyA) || !coordB.HasQueriedWorkKey(schedWorkKeyB) {
		t.Fatalf("expected tickTaskSchedules to query %q and %q", schedWorkKeyA, schedWorkKeyB)
	}
	gotSchedA, _ := st.GetTask(ctx, schedA.ID)
	if gotSchedA == nil || gotSchedA.ScheduledDispatchAt == nil {
		t.Fatalf("expected schedA assigned to host-A to stay scheduled (deferred), got %+v", gotSchedA)
	}
	gotSchedB, _ := st.GetTask(ctx, schedB.ID)
	if gotSchedB == nil || gotSchedB.ScheduledDispatchAt != nil {
		t.Fatalf("expected schedB assigned to host-B to be claimed and cleared of ScheduledDispatchAt, got %+v", gotSchedB)
	}

	// 2. TriggerDependentTasks routes by task:<syncKey>
	sched.TriggerDependentTasks(ctx, pred.ID)
	if !coordB.HasQueriedWorkKey(depWorkKeyA) || !coordB.HasQueriedWorkKey(depWorkKeyB) {
		t.Fatalf("expected TriggerDependentTasks to query %q and %q", depWorkKeyA, depWorkKeyB)
	}
	gotDepA, _ := st.GetTask(ctx, depForA.ID)
	if gotDepA == nil || strings.TrimSpace(gotDepA.HandoffContext) != "" {
		t.Fatalf("expected depForA assigned to host-A to remain untouched, got handoff=%q", gotDepA.HandoffContext)
	}
	gotDepB, _ := st.GetTask(ctx, depForB.ID)
	if gotDepB == nil || strings.TrimSpace(gotDepB.HandoffContext) == "" {
		t.Fatalf("expected depForB assigned to host-B to be claimed with HandoffContext, got %+v", gotDepB)
	}
}
