package scheduler

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestTerminalTransitionAndReopenTask(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "reopen.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	sched := New(st, nil, nil, nil, nil, nil)

	// 1. Review task accepted -> records EndedFrom=review, EndedAt, CompletedAt -> ReopenTask restores to review preserving context.
	revTask := domain.Task{
		ID:            "tsk_rev_done",
		ExternalID:    "ext_rev_done",
		Source:        domain.SourceLocal,
		Title:         "验收后发现问题需回到待验收",
		Status:        domain.StatusReview,
		StationID:     domain.StationOrca,
		StationName:   "Orca",
		SessionID:     "orca_sess_123",
		OrcaResumeCmd: "orca resume 123",
		WorkspacePath: `D:\tmp\wt1`,
		Summary:       "上一轮分析总结",
		Files:         []domain.FileChange{{Path: "ui/app.js", Add: "+10", Del: "-2"}},
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
		},
	}
	if err := st.SaveTask(ctx, revTask); err != nil {
		t.Fatalf("save revTask: %v", err)
	}
	if _, err := sched.ReviewAccept(ctx, revTask.ID, false, "验收通过"); err != nil {
		t.Fatalf("ReviewAccept: %v", err)
	}
	afterDone, err := st.GetTask(ctx, revTask.ID)
	if err != nil || afterDone == nil {
		t.Fatalf("get afterDone: %v", err)
	}
	if afterDone.Status != domain.StatusDone {
		t.Fatalf("expected StatusDone, got %s", afterDone.Status)
	}
	if afterDone.EndedFrom != domain.StatusReview {
		t.Fatalf("expected EndedFrom=review, got %q", afterDone.EndedFrom)
	}
	if afterDone.EndedAt == nil || afterDone.CompletedAt == nil {
		t.Fatalf("expected EndedAt and CompletedAt set, got endedAt=%v completedAt=%v", afterDone.EndedAt, afterDone.CompletedAt)
	}

	reopened, err := sched.ReopenTask(ctx, revTask.ID, "")
	if err != nil {
		t.Fatalf("ReopenTask(done): %v", err)
	}
	if reopened.Status != domain.StatusReview {
		t.Fatalf("expected reopened status review, got %s", reopened.Status)
	}
	if !reopened.ManuallyReopened {
		t.Fatalf("expected ManuallyReopened=true")
	}
	if reopened.CompletedAt != nil || reopened.EndedAt != nil || reopened.EndedFrom != "" {
		t.Fatalf("expected terminal timestamps cleared, got completedAt=%v endedAt=%v endedFrom=%q", reopened.CompletedAt, reopened.EndedAt, reopened.EndedFrom)
	}
	if reopened.SessionID != "orca_sess_123" || reopened.Summary != "上一轮分析总结" || len(reopened.Files) != 1 || reopened.WorkspacePath != `D:\tmp\wt1` {
		t.Fatalf("expected session/summary/files/workspace preserved on reopen, got %+v", reopened)
	}
	if reopened.Release == nil || !reopened.Release.Blocked {
		t.Fatalf("expected pending_prod release marked blocked on reopen, got %+v", reopened.Release)
	}

	// 2. Failed task -> ReopenTask restores to review, clears LastError, and supports continuing via ReviewRework.
	failAt := time.Now().UTC().Add(-2 * time.Minute)
	failedTask := domain.Task{
		ID:          "tsk_failed_1",
		ExternalID:  "ext_failed_1",
		Source:      domain.SourceLocal,
		Title:       "异常中断后恢复待验收",
		Status:      domain.StatusFailed,
		EndedFrom:   domain.StatusRunning,
		EndedAt:     &failAt,
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "orca_sess_fail",
		LastError:   "transient network timeout",
	}
	if err := st.SaveTask(ctx, failedTask); err != nil {
		t.Fatalf("save failedTask: %v", err)
	}
	reopenedFail, err := sched.ReopenTask(ctx, failedTask.ID, "")
	if err != nil {
		t.Fatalf("ReopenTask(failed): %v", err)
	}
	if reopenedFail.Status != domain.StatusReview || reopenedFail.LastError != "" || reopenedFail.EndedAt != nil {
		t.Fatalf("expected failed task restored cleanly to review, got st=%s err=%q endedAt=%v", reopenedFail.Status, reopenedFail.LastError, reopenedFail.EndedAt)
	}

	// 3. Legacy done task with no EndedFrom and no prior run -> defaults to inbox; explicit target=review overrides to review.
	legacyPlain := domain.Task{
		ID:         "tsk_legacy_plain",
		ExternalID: "ext_legacy_plain",
		Source:     domain.SourceDida,
		Title:      "纯手动完成事务单",
		Status:     domain.StatusDone,
	}
	if err := st.SaveTask(ctx, legacyPlain); err != nil {
		t.Fatalf("save legacyPlain: %v", err)
	}
	reopenedPlain, err := sched.ReopenTask(ctx, legacyPlain.ID, "")
	if err != nil {
		t.Fatalf("ReopenTask(legacyPlain): %v", err)
	}
	if reopenedPlain.Status != domain.StatusInbox || !reopenedPlain.ManuallyReopened {
		t.Fatalf("expected plain legacy task restored to inbox with ManuallyReopened=true, got st=%s manuallyReopened=%v", reopenedPlain.Status, reopenedPlain.ManuallyReopened)
	}

	// 4. CloseTask directly from inbox records EndedFrom=inbox and EndedAt, then explicit target=review restores to review.
	if err := sched.CloseTask(ctx, legacyPlain.ID, "再次关闭", false); err != nil {
		t.Fatalf("CloseTask: %v", err)
	}
	closedAgain, _ := st.GetTask(ctx, legacyPlain.ID)
	if closedAgain.EndedFrom != domain.StatusInbox || closedAgain.EndedAt == nil || closedAgain.ManuallyReopened {
		t.Fatalf("expected EndedFrom=inbox, EndedAt!=nil, ManuallyReopened=false after close, got %+v", closedAgain)
	}
	reopenedToRev, err := sched.ReopenTask(ctx, legacyPlain.ID, "review")
	if err != nil {
		t.Fatalf("ReopenTask(explicit review): %v", err)
	}
	if reopenedToRev.Status != domain.StatusReview {
		t.Fatalf("expected explicit target review, got %s", reopenedToRev.Status)
	}

	// 5. AbortTask records EndedFrom and EndedAt cleanly.
	runTask := domain.Task{
		ID:          "tsk_run_abort",
		ExternalID:  "ext_run_abort",
		Source:      domain.SourceLocal,
		Title:       "运行中手动中止",
		Status:      domain.StatusRunning,
		StationID:   domain.StationOrca,
		StationName: "Orca",
	}
	if err := st.SaveTask(ctx, runTask); err != nil {
		t.Fatalf("save runTask: %v", err)
	}
	if err := sched.AbortTask(ctx, runTask.ID); err != nil {
		t.Fatalf("AbortTask: %v", err)
	}
	aborted, _ := st.GetTask(ctx, runTask.ID)
	if aborted.Status != domain.StatusCancelled || aborted.EndedFrom != domain.StatusRunning || aborted.EndedAt == nil {
		t.Fatalf("expected aborted task to record EndedFrom=running & EndedAt, got st=%s from=%q endedAt=%v", aborted.Status, aborted.EndedFrom, aborted.EndedAt)
	}
}

func TestSplitParentAutoPromoteAndReturnToTrack(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "split_promote.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	var (
		readyMu     sync.Mutex
		readyEvents []map[string]any
	)
	sched := New(st, nil, nil, nil, nil, func(ev string, payload any) {
		if ev == "split:parent_ready" {
			if m, ok := payload.(map[string]any); ok {
				readyMu.Lock()
				readyEvents = append(readyEvents, m)
				readyMu.Unlock()
			}
		}
	})

	// Local child + colleague Yunxiao child under one split parent
	localChild := domain.Task{
		ID:         "tsk_sc_local",
		ExternalID: "yx_child_1",
		Source:     domain.SourceYunxiao,
		Title:      "本地负责的子单",
		Status:     domain.StatusInbox,
	}
	parent := domain.Task{
		ID:         "tsk_sp_parent",
		ExternalID: "yx_parent_1",
		Source:     domain.SourceYunxiao,
		Title:      "【服务端】模板事件接入、移除原因与看板对账",
		Status:     domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch_1", Title: "本地负责的子单", LocalTaskID: "tsk_sc_local", YunxiaoID: "yx_child_1", YunxiaoStatus: "处理中", OwnerScope: "self"},
			{ID: "ch_2", Title: "同事负责的子单", YunxiaoID: "yx_child_2", YunxiaoStatus: "已完成", AssigneeName: "陈天城", OwnerScope: "other"},
		},
	}
	if err := st.SaveTask(ctx, localChild); err != nil {
		t.Fatalf("save localChild: %v", err)
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}

	// 1. Only 1/2 done -> MUST stay in StatusInbox and NOT emit split:parent_ready
	prom, doneCnt, totalCnt := sched.EvaluateSplitParentCompletion(ctx, parent.ID)
	if prom || doneCnt != 1 || totalCnt != 2 {
		t.Fatalf("expected 1/2 not promoted, got prom=%v done=%d total=%d", prom, doneCnt, totalCnt)
	}
	p1, _ := st.GetTask(ctx, parent.ID)
	if p1.Status != domain.StatusInbox {
		t.Fatalf("expected parent to remain inbox while 1/2 done, got %s", p1.Status)
	}

	// 2. Completing the remaining local child -> parent auto-promotes to StatusReview and emits split:parent_ready!
	if err := sched.CloseTask(ctx, localChild.ID, "子单完成", false); err != nil {
		t.Fatalf("CloseTask(localChild): %v", err)
	}
	// CloseTask notifies asynchronously; invoke synchronously too so test is 100% deterministic.
	sched.notifySplitParentsOnChildDone(ctx, localChild.ID, localChild.ExternalID, "已完成")
	p2, _ := st.GetTask(ctx, parent.ID)
	if p2.Status != domain.StatusReview || !p2.SplitReadyPrompted {
		t.Fatalf("expected parent auto-promoted to review with SplitReadyPrompted=true, got st=%s prompted=%v", p2.Status, p2.SplitReadyPrompted)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		readyMu.Lock()
		n := len(readyEvents)
		readyMu.Unlock()
		if n >= 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	readyMu.Lock()
	gotReady := append([]map[string]any(nil), readyEvents...)
	readyMu.Unlock()
	if len(gotReady) != 1 || gotReady[0]["taskId"] != parent.ID {
		t.Fatalf("expected exactly 1 split:parent_ready event for %s, got %+v", parent.ID, gotReady)
	}

	// 3. User returns parent back to Split Tracking (inbox) -> MUST NOT immediately bounce back to review!
	returned, err := sched.ReopenTask(ctx, parent.ID, "inbox")
	if err != nil {
		t.Fatalf("ReopenTask(review->inbox): %v", err)
	}
	if returned.Status != domain.StatusInbox || !returned.SplitReadyPrompted {
		t.Fatalf("expected returned split parent in inbox with SplitReadyPrompted=true, got st=%s prompted=%v", returned.Status, returned.SplitReadyPrompted)
	}
	promAgain, _, _ := sched.EvaluateSplitParentCompletion(ctx, parent.ID)
	if promAgain {
		t.Fatalf("expected already-prompted parent not to bounce back immediately")
	}

	// 4. If a child reverts to in-progress, SplitReadyPrompted resets; re-completing promotes again cleanly!
	_, _ = st.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
		cur.SplitChildren[1].YunxiaoStatus = "处理中"
		return true, nil
	})
	sched.EvaluateSplitParentCompletion(ctx, parent.ID)
	pReset, _ := st.GetTask(ctx, parent.ID)
	if pReset.SplitReadyPrompted {
		t.Fatalf("expected SplitReadyPrompted reset when child reverts to in-progress")
	}
	_, _ = st.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
		cur.SplitChildren[1].YunxiaoStatus = "开发完成"
		return true, nil
	})
	promRe, doneRe, totalRe := sched.EvaluateSplitParentCompletion(ctx, parent.ID)
	if !promRe || doneRe != 2 || totalRe != 2 {
		t.Fatalf("expected re-promotion when all children finish again, got prom=%v %d/%d", promRe, doneRe, totalRe)
	}
}

func TestSplitParentAutoDemoteOnChildRevertAndSelfHeal(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "split_demote.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	sched := New(st, nil, nil, nil, nil, nil)

	// 1. Pure split parent promoted to StatusReview, then Yunxiao child reverts from "已完成" -> "处理中"
	parent := domain.Task{
		ID:         "tsk_sp_revert_parent",
		ExternalID: "yx_revert_parent",
		Source:     domain.SourceYunxiao,
		Title:      "新建Banner选择跳转活动时可以选择定时发布未上线内容",
		Status:     domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch_r1", Title: "管理端 Banner 跳转选择放开定时未上线活动", YunxiaoID: "yx_r_child", YunxiaoSerial: "WTFP-1572", YunxiaoStatus: "已完成", AssigneeName: "曹胜东", OwnerScope: "other"},
		},
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("save parent: %v", err)
	}
	prom, doneCnt, totalCnt := sched.EvaluateSplitParentCompletion(ctx, parent.ID)
	if !prom || doneCnt != 1 || totalCnt != 1 {
		t.Fatalf("expected auto-promote on 1/1 done, got prom=%v %d/%d", prom, doneCnt, totalCnt)
	}

	// Child reverts to "处理中" in Yunxiao -> pure split parent MUST automatically return to StatusInbox ("拆分追踪中")
	_, _ = st.UpdateTask(ctx, parent.ID, func(cur *domain.Task) (bool, error) {
		cur.SplitChildren[0].YunxiaoStatus = "处理中"
		return true, nil
	})
	prom2, done2, total2 := sched.EvaluateSplitParentCompletion(ctx, parent.ID)
	if prom2 || done2 != 0 || total2 != 1 {
		t.Fatalf("expected 0/1 not promoted, got prom=%v %d/%d", prom2, done2, total2)
	}
	afterRevert, _ := st.GetTask(ctx, parent.ID)
	if afterRevert.Status != domain.StatusInbox || afterRevert.Phase != "拆分追踪中" || afterRevert.SplitReadyPrompted {
		t.Fatalf("expected pure split parent demoted to inbox/拆分追踪中 with SplitReadyPrompted=false, got st=%s phase=%q prompted=%v", afterRevert.Status, afterRevert.Phase, afterRevert.SplitReadyPrompted)
	}
	steps, _ := st.ListSteps(ctx, parent.ID, 20)
	foundRevertStep := false
	for _, s := range steps {
		if s.RunID == "split_reverted" && strings.Contains(s.Title, "WTFP-1572 处理中") {
			foundRevertStep = true
			break
		}
	}
	if !foundRevertStep {
		t.Fatalf("expected split_reverted step mentioning WTFP-1572 处理中, got %+v", steps)
	}

	// 2. Self-heal: existing stuck parent already in StatusReview with SplitReadyPrompted=false and 0/1 child
	stuck := domain.Task{
		ID:                 "tsk_sp_stuck",
		ExternalID:         "yx_stuck_parent",
		Source:             domain.SourceYunxiao,
		Title:              "历史卡住的待验收父单",
		Status:             domain.StatusReview,
		Phase:              "待验收",
		SplitReadyPrompted: false,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch_s1", Title: "未完成子单", YunxiaoID: "yx_s_child", YunxiaoSerial: "WTFP-1572", YunxiaoStatus: "处理中", OwnerScope: "other"},
		},
	}
	if err := st.SaveTask(ctx, stuck); err != nil {
		t.Fatalf("save stuck: %v", err)
	}
	sched.EvaluateSplitParentCompletion(ctx, stuck.ID)
	healed, _ := st.GetTask(ctx, stuck.ID)
	if healed.Status != domain.StatusInbox || healed.Phase != "拆分追踪中" {
		t.Fatalf("expected stuck pure split parent self-healed to inbox/拆分追踪中, got st=%s phase=%q", healed.Status, healed.Phase)
	}

	// 3. Guard: split parent with real agent output in StatusReview MUST NOT be auto-demoted when a child reverts
	withAgent := domain.Task{
		ID:                 "tsk_sp_with_agent",
		ExternalID:         "yx_agent_parent",
		Source:             domain.SourceYunxiao,
		Title:              "已有智能体产出的父单",
		Status:             domain.StatusReview,
		Phase:              "待验收",
		StationID:          domain.StationOrca,
		Summary:            "已完成联调验证",
		SplitReadyPrompted: true,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch_a1", Title: "回退子单", YunxiaoID: "yx_a_child", YunxiaoStatus: "处理中", OwnerScope: "other"},
		},
	}
	if err := st.SaveTask(ctx, withAgent); err != nil {
		t.Fatalf("save withAgent: %v", err)
	}
	sched.EvaluateSplitParentCompletion(ctx, withAgent.ID)
	kept, _ := st.GetTask(ctx, withAgent.ID)
	if kept.Status != domain.StatusReview || kept.SplitReadyPrompted {
		t.Fatalf("expected agent-worked parent to stay in StatusReview with SplitReadyPrompted=false, got st=%s prompted=%v", kept.Status, kept.SplitReadyPrompted)
	}

	// 4. Local child reopened after completion -> notifies parent and demotes pure split parent back to inbox
	localChild := domain.Task{
		ID:         "tsk_reopen_child",
		ExternalID: "local_reopen_child",
		Source:     domain.SourceLocal,
		Title:      "本地子单",
		Status:     domain.StatusInbox,
	}
	localParent := domain.Task{
		ID:         "tsk_reopen_parent",
		ExternalID: "local_reopen_parent",
		Source:     domain.SourceLocal,
		Title:      "本地父单",
		Status:     domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch_l1", Title: "本地子单", LocalTaskID: "tsk_reopen_child", OwnerScope: "self"},
		},
	}
	if err := st.SaveTask(ctx, localChild); err != nil {
		t.Fatalf("save localChild: %v", err)
	}
	if err := st.SaveTask(ctx, localParent); err != nil {
		t.Fatalf("save localParent: %v", err)
	}
	if err := sched.CloseTask(ctx, localChild.ID, "完成", false); err != nil {
		t.Fatalf("CloseTask: %v", err)
	}
	sched.notifySplitParentsOnChildDone(ctx, localChild.ID, "", "已完成")
	lpProm, _ := st.GetTask(ctx, localParent.ID)
	if lpProm.Status != domain.StatusReview {
		t.Fatalf("expected localParent promoted to review, got %s", lpProm.Status)
	}
	if _, err := sched.ReopenTask(ctx, localChild.ID, "inbox"); err != nil {
		t.Fatalf("ReopenTask(localChild): %v", err)
	}
	sched.notifySplitParentsOnChildReopened(ctx, localChild.ID, "", "待处理")
	lpDem, _ := st.GetTask(ctx, localParent.ID)
	if lpDem.Status != domain.StatusInbox || lpDem.Phase != "拆分追踪中" {
		t.Fatalf("expected localParent demoted to inbox after child reopen, got st=%s phase=%q", lpDem.Status, lpDem.Phase)
	}

	// 5. Yunxiao live non-done status refreshed strictly after local completion overrides stale local done
	tDone := time.Now().UTC().Add(-5 * time.Minute)
	tFreshYX := time.Now().UTC()
	staleLocal := domain.Task{
		ID:          "tsk_stale_local",
		ExternalID:  "yx_reopened_child",
		Source:      domain.SourceYunxiao,
		Title:       "本地曾完结但云效重新打开的子单",
		Status:      domain.StatusDone,
		CompletedAt: &tDone,
	}
	staleParent := domain.Task{
		ID:                 "tsk_stale_parent",
		ExternalID:         "yx_stale_parent",
		Source:             domain.SourceYunxiao,
		Title:              "父需求",
		Status:             domain.StatusReview,
		Phase:              "待验收",
		SplitReadyPrompted: true,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch_st1", Title: "子单", LocalTaskID: "tsk_stale_local", YunxiaoID: "yx_reopened_child", YunxiaoSerial: "WTFP-1599", YunxiaoStatus: "处理中", StatusUpdatedAt: &tFreshYX},
		},
	}
	if err := st.SaveTask(ctx, staleLocal); err != nil {
		t.Fatalf("save staleLocal: %v", err)
	}
	if err := st.SaveTask(ctx, staleParent); err != nil {
		t.Fatalf("save staleParent: %v", err)
	}
	_, doneStale, totalStale := sched.EvaluateSplitParentCompletion(ctx, staleParent.ID)
	if doneStale != 0 || totalStale != 1 {
		t.Fatalf("expected newer Yunxiao 处理中 to override stale local done (0/1), got %d/%d", doneStale, totalStale)
	}
	spAfter, _ := st.GetTask(ctx, staleParent.ID)
	if spAfter.Status != domain.StatusInbox || spAfter.Phase != "拆分追踪中" {
		t.Fatalf("expected staleParent demoted to inbox, got st=%s phase=%q", spAfter.Status, spAfter.Phase)
	}
}

func TestDeleteTaskGuardsTombstonesAndCleanup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "delete_task.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	sched := New(st, nil, nil, nil, nil, nil)

	// 1. Running / queued tasks MUST be rejected
	running := domain.Task{ID: "tsk_del_run", ExternalID: "loc_run", Source: domain.SourceLocal, Title: "运行中任务", Status: domain.StatusRunning}
	queued := domain.Task{ID: "tsk_del_q", ExternalID: "loc_q", Source: domain.SourceLocal, Title: "排队中任务", Status: domain.StatusQueued}
	if err := st.SaveTask(ctx, running); err != nil {
		t.Fatalf("save running: %v", err)
	}
	if err := st.SaveTask(ctx, queued); err != nil {
		t.Fatalf("save queued: %v", err)
	}
	if err := sched.DeleteTask(ctx, running.ID); err == nil {
		t.Fatalf("expected DeleteTask to reject running task")
	}
	if err := sched.DeleteTask(ctx, queued.ID); err == nil {
		t.Fatalf("expected DeleteTask to reject queued task")
	}

	// 2. External synced task deletion records anti-resync tombstone
	extTask := domain.Task{ID: "tsk_del_yx", ExternalID: "yx_9999", Source: domain.SourceYunxiao, Title: "误拉取的云效单", Status: domain.StatusInbox}
	if err := st.SaveTask(ctx, extTask); err != nil {
		t.Fatalf("save extTask: %v", err)
	}
	if err := sched.DeleteTask(ctx, extTask.ID); err != nil {
		t.Fatalf("DeleteTask(extTask): %v", err)
	}
	if got, _ := st.GetTask(ctx, extTask.ID); got != nil {
		t.Fatalf("expected deleted external task removed from store")
	}
	if tomb, err := st.IsExternalTaskDeleted(ctx, domain.SourceYunxiao, "yx_9999"); err != nil || !tomb {
		t.Fatalf("expected tombstone recorded for deleted external task, got tomb=%v err=%v", tomb, err)
	}

	// 3. Deleting an unfinished batch rescues hidden child back to inbox; deleting a task clears dependencies & pure-local split child links
	sub := domain.Task{ID: "tsk_batch_sub", ExternalID: "loc_sub", Source: domain.SourceLocal, Title: "批处理子待办", Status: domain.StatusArchived, ParentBatchID: "tsk_batch_p", ManuallyArchived: true}
	batch := domain.Task{
		ID: "tsk_batch_p", ExternalID: "loc_batch_p", Source: domain.SourceLocal, Title: "误建的批处理", Status: domain.StatusReview,
		Subtasks: []domain.BatchSubtask{{TaskID: "tsk_batch_sub", Title: "批处理子待办"}},
	}
	depChild := domain.Task{ID: "tsk_dep_child", ExternalID: "loc_dep_child", Source: domain.SourceLocal, Title: "被依赖且是拆分子单", Status: domain.StatusInbox}
	dependent := domain.Task{ID: "tsk_dependent", ExternalID: "loc_dependent", Source: domain.SourceLocal, Title: "下游任务", Status: domain.StatusInbox, DependsOnTaskID: "tsk_dep_child", AutoDispatchOnDep: true}
	splitParent := domain.Task{
		ID: "tsk_split_p", ExternalID: "loc_split_p", Source: domain.SourceLocal, Title: "父需求", Status: domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{{ID: "ch_loc", Title: "本地子单", LocalTaskID: "tsk_dep_child"}},
	}
	for _, tk := range []domain.Task{sub, batch, depChild, dependent, splitParent} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("save %s: %v", tk.ID, err)
		}
	}

	n, errs, err := sched.DeleteTasks(ctx, []string{batch.ID, depChild.ID, running.ID})
	if err != nil || n != 2 || len(errs) != 1 {
		t.Fatalf("expected DeleteTasks to delete 2 and skip 1 running, got n=%d errs=%v err=%v", n, errs, err)
	}
	rescued, _ := st.GetTask(ctx, sub.ID)
	if rescued == nil || rescued.Status != domain.StatusInbox || rescued.ParentBatchID != "" {
		t.Fatalf("expected unfinished batch subtask rescued to inbox, got %+v", rescued)
	}
	depAfter, _ := st.GetTask(ctx, dependent.ID)
	if depAfter == nil || depAfter.DependsOnTaskID != "" || depAfter.AutoDispatchOnDep {
		t.Fatalf("expected dependency cleared after deleting upstream task, got %+v", depAfter)
	}
	spAfter2, _ := st.GetTask(ctx, splitParent.ID)
	if spAfter2 == nil || len(spAfter2.SplitChildren) != 0 {
		t.Fatalf("expected pure-local split child record removed from parent, got %+v", spAfter2)
	}
}

func TestReopenSingleChildFromCompletedBatchDetachesCleanly(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "reopen_batch_child.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	sched := New(st, nil, nil, nil, nil, nil)
	now := time.Now().UTC()

	doneBatch := domain.Task{
		ID:          "batch_done_1",
		ExternalID:  "batch_done_1",
		Source:      domain.SourceLocal,
		Title:       "已完成批处理",
		Status:      domain.StatusDone,
		CompletedAt: &now,
		Subtasks: []domain.BatchSubtask{
			{TaskID: "sub_wtfp_1511", Title: "WTFP-1511", Done: true},
			{TaskID: "sub_wtfp_1512", Title: "WTFP-1512", Done: true},
		},
	}
	child1 := domain.Task{
		ID:              "sub_wtfp_1511",
		ExternalID:      "ext_1511",
		Source:          domain.SourceYunxiao,
		Title:           "正式环境活动链接及按钮跳转响应过慢",
		Status:          domain.StatusDone,
		ParentBatchID:   doneBatch.ID,
		Phase:           "已随批处理流转：处理中",
		SourceStatus:    "处理中",
		WritebackStatus: domain.WritebackSucceeded,
		WritebackKey:    "yunxiao:ext_1511:sub_wtfp_1511",
		CompletedAt:     &now,
	}
	child2 := domain.Task{
		ID:            "sub_wtfp_1512",
		ExternalID:    "ext_1512",
		Source:        domain.SourceYunxiao,
		Title:         "已修复的同批次其他缺陷",
		Status:        domain.StatusDone,
		ParentBatchID: doneBatch.ID,
		CompletedAt:   &now,
	}
	activeBatch := domain.Task{
		ID:         "batch_active_1",
		ExternalID: "batch_active_1",
		Source:     domain.SourceLocal,
		Title:      "进行中批处理",
		Status:     domain.StatusReview,
		Subtasks:   []domain.BatchSubtask{{TaskID: "sub_active_1", Title: "活跃子任务"}},
	}
	activeChild := domain.Task{
		ID:            "sub_active_1",
		ExternalID:    "ext_active_1",
		Source:        domain.SourceYunxiao,
		Title:         "活跃子任务",
		Status:        domain.StatusDone,
		ParentBatchID: activeBatch.ID,
	}
	for _, tk := range []domain.Task{doneBatch, child1, child2, activeBatch, activeChild} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("save %s: %v", tk.ID, err)
		}
	}

	// 1. Reopening a single child from an already-completed batch succeeds, detaches ParentBatchID, and leaves siblings untouched.
	reopened, err := sched.ReopenTask(ctx, child1.ID, "")
	if err != nil {
		t.Fatalf("ReopenTask(child1) failed: %v", err)
	}
	if reopened.Status != domain.StatusInbox || reopened.ParentBatchID != "" || reopened.WritebackKey != "" || reopened.CompletedAt != nil {
		t.Fatalf("expected detached inbox task with cleared writeback, got st=%s parent=%q wbKey=%q compAt=%v",
			reopened.Status, reopened.ParentBatchID, reopened.WritebackKey, reopened.CompletedAt)
	}
	sib, _ := st.GetTask(ctx, child2.ID)
	if sib == nil || sib.Status != domain.StatusDone || sib.ParentBatchID != doneBatch.ID {
		t.Fatalf("expected sibling child2 untouched in doneBatch, got %+v", sib)
	}

	// 2. Reopening a child belonging to an ACTIVE batch must still be rejected.
	if _, err := sched.ReopenTask(ctx, activeChild.ID, "inbox"); err == nil {
		t.Fatal("expected ReopenTask on active batch child to return error")
	}
}
