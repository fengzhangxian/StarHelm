package scheduler

import (
	"context"
	"path/filepath"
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

	var readyEvents []map[string]any
	sched := New(st, nil, nil, nil, nil, func(ev string, payload any) {
		if ev == "split:parent_ready" {
			if m, ok := payload.(map[string]any); ok {
				readyEvents = append(readyEvents, m)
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
	if len(readyEvents) != 1 || readyEvents[0]["taskId"] != parent.ID {
		t.Fatalf("expected exactly 1 split:parent_ready event for %s, got %+v", parent.ID, readyEvents)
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
