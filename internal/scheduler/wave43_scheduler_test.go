package scheduler

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave43RecoverOnStartupSettlesInterruptedAutomationRuns(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var eventsMu sync.Mutex
	events := map[string]int{}
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(name string, _ any) {
		eventsMu.Lock()
		events[name]++
		eventsMu.Unlock()
	})

	startedAt := time.Now().UTC().Add(-2 * time.Minute)

	// 1) Detachable CLI automation task
	ruleDetach, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "Detachable CLI Auto",
		Enabled:   true,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
		Prompt:    "run detachable check",
		StationID: domain.StationClaude,
	})
	if err != nil {
		t.Fatalf("SaveAutomation(detach): %v", err)
	}
	ruleDetach.LastStatus = "running"
	if err := st.SaveAutomation(ctx, ruleDetach); err != nil {
		t.Fatalf("st.SaveAutomation(detach): %v", err)
	}
	const detachTaskID = "auto_tsk_wave43_detach"
	if err := st.SaveTask(ctx, domain.Task{
		ID:         detachTaskID,
		Source:     domain.SourceLocal,
		Title:      "Auto Detachable Task",
		Status:     domain.StatusRunning,
		Phase:      "执行中",
		StationID:  domain.StationClaude,
		Detachable: true,
		SessionID:  "sess-wave43-auto-detach",
	}); err != nil {
		t.Fatalf("SaveTask(detach): %v", err)
	}
	if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
		ID:             "arun_wave43_detach",
		AutomationID:   ruleDetach.ID,
		AutomationName: ruleDetach.Name,
		TriggerReason:  "cron",
		TaskID:         detachTaskID,
		Status:         "running",
		StartedAt:      startedAt,
	}); err != nil {
		t.Fatalf("SaveAutomationRun(detach): %v", err)
	}

	// 2) Non-detachable cloud_ai automation task
	ruleCloud, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "Cloud AI Auto",
		Enabled:   true,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 60},
		Prompt:    "run cloud check",
		StationID: domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SaveAutomation(cloud): %v", err)
	}
	ruleCloud.LastStatus = "running"
	if err := st.SaveAutomation(ctx, ruleCloud); err != nil {
		t.Fatalf("st.SaveAutomation(cloud): %v", err)
	}
	const cloudTaskID = "auto_tsk_wave43_cloud"
	if err := st.SaveTask(ctx, domain.Task{
		ID:         cloudTaskID,
		Source:     domain.SourceLocal,
		Title:      "Auto Cloud AI Task",
		Status:     domain.StatusRunning,
		Phase:      "执行中",
		StationID:  domain.StationCloudAI,
		Detachable: false,
	}); err != nil {
		t.Fatalf("SaveTask(cloud): %v", err)
	}
	if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
		ID:             "arun_wave43_cloud",
		AutomationID:   ruleCloud.ID,
		AutomationName: ruleCloud.Name,
		TriggerReason:  "manual",
		TaskID:         cloudTaskID,
		Status:         "running",
		StartedAt:      startedAt,
	}); err != nil {
		t.Fatalf("SaveAutomationRun(cloud): %v", err)
	}

	// Reset event counts after seeding rules via sched.SaveAutomation.
	eventsMu.Lock()
	events = map[string]int{}
	eventsMu.Unlock()

	sched.RecoverOnStartup(ctx)

	cases := []struct {
		label      string
		taskID     string
		ruleID     string
		wantErrMsg string
	}{
		{
			label:      "detachable CLI auto_tsk_*",
			taskID:     detachTaskID,
			ruleID:     ruleDetach.ID,
			wantErrMsg: "宿主重启后自动化会话已中断",
		},
		{
			label:      "non-detachable cloud_ai auto_tsk_*",
			taskID:     cloudTaskID,
			ruleID:     ruleCloud.ID,
			wantErrMsg: "重启后会话不可续接",
		},
	}

	for _, tc := range cases {
		gotTask, err := st.GetTask(ctx, tc.taskID)
		if err != nil || gotTask == nil {
			t.Fatalf("[%s] GetTask(%s): %v", tc.label, tc.taskID, err)
		}
		if gotTask.Status != domain.StatusFailed {
			t.Fatalf("[%s] expected task StatusFailed, got %s", tc.label, gotTask.Status)
		}

		gotRun, err := st.GetAutomationRunByTask(ctx, tc.taskID)
		if err != nil || gotRun == nil {
			t.Fatalf("[%s] GetAutomationRunByTask(%s): %v", tc.label, tc.taskID, err)
		}
		if gotRun.Status != "failed" {
			t.Fatalf("[%s] expected AutomationRun.Status=\"failed\", got %q", tc.label, gotRun.Status)
		}
		if gotRun.FinishedAt == nil {
			t.Fatalf("[%s] expected AutomationRun.FinishedAt non-nil", tc.label)
		}
		if gotRun.Error != tc.wantErrMsg {
			t.Fatalf("[%s] expected AutomationRun.Error=%q, got %q", tc.label, tc.wantErrMsg, gotRun.Error)
		}
		if gotRun.DurationSec <= 0 {
			t.Fatalf("[%s] expected positive AutomationRun.DurationSec, got %d", tc.label, gotRun.DurationSec)
		}

		gotRule, err := st.GetAutomation(ctx, tc.ruleID)
		if err != nil || gotRule == nil {
			t.Fatalf("[%s] GetAutomation(%s): %v", tc.label, tc.ruleID, err)
		}
		if gotRule.LastStatus != "failed" {
			t.Fatalf("[%s] expected AutomationRule.LastStatus=\"failed\", got %q", tc.label, gotRule.LastStatus)
		}
	}

	eventsMu.Lock()
	autoChangedCount := events["automation:changed"]
	stateChangedCount := events["state:changed"]
	eventsMu.Unlock()
	if autoChangedCount != 1 {
		t.Fatalf("expected automation:changed emitted once, got %d", autoChangedCount)
	}
	if stateChangedCount != 1 {
		t.Fatalf("expected state:changed emitted once, got %d", stateChangedCount)
	}
}

func TestWave43DingTalkWorkerReleasesExtraMsgIDsFromInFlight(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	w := newDingTalkWorker(sched)
	defer w.clearBatchTimer()

	markInFlight := func(ids ...string) {
		w.seenMu.Lock()
		for _, id := range ids {
			w.inFlightMsg[id] = true
		}
		w.seenMu.Unlock()
		for _, id := range ids {
			if !w.isInFlight(id) {
				t.Fatalf("expected %q to be inFlight before cleanup", id)
			}
		}
	}
	assertCleared := func(phase string, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if w.isInFlight(id) {
				t.Fatalf("[%s] expected %q cleared from inFlightMsg, still inFlight", phase, id)
			}
		}
	}

	// 1) clearBatchTimer() clears meta.MsgID, extraMsgIDs, and meta.MergedMsgIDs.
	clearIDs := []string{"m-clear-main", "m-clear-extra-1", "m-clear-extra-2", "m-clear-merged-1"}
	markInFlight(clearIDs...)
	w.batchMu.Lock()
	w.pending["cid-clear"] = []dingTalkQueuedEvent{
		{
			kind: "direct",
			prio: dingTalkKindPriority("direct"),
			meta: sources.DingTalkEventMeta{
				CID:          "cid-clear",
				MsgID:        "m-clear-main",
				MergedMsgIDs: []string{"m-clear-merged-1"},
			},
			extraMsgIDs: []string{"m-clear-extra-1", "m-clear-extra-2"},
		},
	}
	w.batchMu.Unlock()
	w.clearBatchTimer()
	assertCleared("clearBatchTimer", clearIDs...)

	// 2) Per-CID queue cap (20) overflow eviction clears evicted meta.MsgID, extraMsgIDs, and meta.MergedMsgIDs.
	evictIDs := []string{"m-evict-main", "m-evict-extra-1", "m-evict-merged-1"}
	markInFlight(evictIDs...)
	seedList := make([]dingTalkQueuedEvent, 0, 20)
	seedList = append(seedList, dingTalkQueuedEvent{
		kind: "group",
		prio: dingTalkKindPriority("group"),
		meta: sources.DingTalkEventMeta{
			CID:          "cid-cap",
			MsgID:        "m-evict-main",
			MergedMsgIDs: []string{"m-evict-merged-1"},
		},
		extraMsgIDs: []string{"m-evict-extra-1"},
	})
	for i := 1; i < 20; i++ {
		mid := fmt.Sprintf("m-cap-keep-%02d", i)
		seedList = append(seedList, dingTalkQueuedEvent{
			kind: "direct",
			prio: dingTalkKindPriority("direct"),
			meta: sources.DingTalkEventMeta{CID: "cid-cap", MsgID: mid},
		})
	}
	w.batchMu.Lock()
	w.pending["cid-cap"] = seedList
	w.batchMu.Unlock()

	w.enqueuePending(ctx, "cid-cap", "direct", sources.DingTalkEventMeta{
		CID:   "cid-cap",
		MsgID: "m-cap-new-21",
	}, time.Hour)
	assertCleared("per-CID cap eviction", evictIDs...)
	if !w.isInFlight("m-cap-new-21") {
		t.Fatalf("[per-CID cap eviction] expected newly enqueued m-cap-new-21 to remain inFlight")
	}
	w.clearBatchTimer()

	// 3) Pre-coalesce already-committed skip in flushPendingCID clears meta.MsgID, extraMsgIDs, and meta.MergedMsgIDs.
	skipIDs := []string{"m-skip-main", "m-skip-extra-1", "m-skip-merged-1"}
	markInFlight(skipIDs...)
	w.seenMu.Lock()
	w.seenMsgIDs["m-skip-main"] = dingTalkKindPriority("direct")
	w.seenMu.Unlock()
	w.batchMu.Lock()
	w.pending["cid-skip"] = []dingTalkQueuedEvent{
		{
			kind: "direct",
			prio: dingTalkKindPriority("direct"),
			meta: sources.DingTalkEventMeta{
				CID:          "cid-skip",
				MsgID:        "m-skip-main",
				MergedMsgIDs: []string{"m-skip-merged-1"},
			},
			extraMsgIDs: []string{"m-skip-extra-1"},
		},
	}
	w.batchMu.Unlock()

	w.flushPendingCID(ctx, "cid-skip", nil)
	assertCleared("flushPendingCID pre-coalesce skip", skipIDs...)

	// 4) clearPendingCIDAndInFlight also clears meta.MsgID, extraMsgIDs, and meta.MergedMsgIDs.
	cancelIDs := []string{"m-cancel-main", "m-cancel-extra-1", "m-cancel-merged-1"}
	markInFlight(cancelIDs...)
	w.batchMu.Lock()
	w.pending["cid-cancel"] = []dingTalkQueuedEvent{
		{
			kind: "direct",
			prio: dingTalkKindPriority("direct"),
			meta: sources.DingTalkEventMeta{
				CID:          "cid-cancel",
				MsgID:        "m-cancel-main",
				MergedMsgIDs: []string{"m-cancel-merged-1"},
			},
			extraMsgIDs: []string{"m-cancel-extra-1"},
		},
	}
	w.batchMu.Unlock()
	w.clearPendingCIDAndInFlight("cid-cancel", nil)
	assertCleared("clearPendingCIDAndInFlight", cancelIDs...)
}
