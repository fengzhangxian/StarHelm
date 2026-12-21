package scheduler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

type depExplicitLocalTriggerKey struct{}

func withExplicitLocalDepTrigger(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, depExplicitLocalTriggerKey{}, true)
}

func isExplicitLocalDepTrigger(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(depExplicitLocalTriggerKey{}).(bool)
	return v
}

// SetTaskDependency configures or clears a task's predecessor dependency with strict self-dependency
// and cycle rejection, then emits state:changed (#15).
func (s *Scheduler) SetTaskDependency(ctx context.Context, taskID, dependsOnID string, autoDispatch bool) (*domain.Task, error) {
	tid := strings.TrimSpace(taskID)
	depID := strings.TrimSpace(dependsOnID)
	if tid == "" {
		return nil, errors.New("任务 ID 不能为空")
	}
	t, err := s.store.GetTask(ctx, tid)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errors.New("任务不存在")
	}

	if depID != "" {
		if depID == tid {
			return nil, errors.New("任务不能依赖自身")
		}
		pred, pErr := s.store.GetTask(ctx, depID)
		if pErr != nil {
			return nil, pErr
		}
		if pred == nil {
			return nil, fmt.Errorf("前置依赖任务不存在：%s", depID)
		}
		allTasks, lErr := s.store.ListTasksLight(ctx)
		if lErr != nil {
			return nil, lErr
		}
		if depHasCycle(tid, depID, allTasks) {
			return nil, errors.New("检测到循环依赖，无法设置该前置任务")
		}
	} else {
		autoDispatch = false
	}

	updated, err := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
		cur.DependsOnTaskID = depID
		cur.AutoDispatchOnDep = autoDispatch
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	s.emit("state:changed", nil)
	return updated, nil
}

// TriggerDependentTasks finds all StatusInbox tasks waiting on finishedTaskID with AutoDispatchOnDep,
// builds and persists predecessor handoff context into HandoffContext + ExtraNotes, and auto-dispatches
// each dependent task inheriting the predecessor's execution settings (#15).
func (s *Scheduler) TriggerDependentTasks(ctx context.Context, finishedTaskID string) {
	if store.WriteOriginFromContext(ctx) == store.OriginRemoteSync {
		return
	}
	predID := strings.TrimSpace(finishedTaskID)
	if predID == "" {
		return
	}
	pred, err := s.store.GetTask(ctx, predID)
	if err != nil || pred == nil {
		return
	}
	predOwnedByOther := s.isOwnedByOtherHost(pred.OwnerHostID)
	explicitLocal := isExplicitLocalDepTrigger(ctx)
	selfHostID := s.syncSelfHostID()
	predSyncKey := taskCanonicalSyncKey(*pred)

	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}

	var dependents []domain.Task
	for _, t := range tasks {
		if t.Status != domain.StatusInbox || strings.TrimSpace(t.ParentBatchID) != "" {
			continue
		}
		depRef := strings.TrimSpace(t.DependsOnTaskID)
		if !t.AutoDispatchOnDep || (depRef != predID && (predSyncKey == "" || depRef != predSyncKey)) {
			continue
		}
		// Never steal a dependent task that is explicitly owned by or targeted to another host.
		if s.isOwnedByOtherHost(t.OwnerHostID) || s.isTargetedToOtherHost(t.TargetHostID) {
			continue
		}
		// Respect space-wide execution policy for unpinned background dependency auto-dispatches.
		if strings.TrimSpace(t.OwnerHostID) == "" && strings.TrimSpace(t.TargetHostID) == "" && !explicitLocal && s.shouldDeferAutoExecForWork(ctx, "task:"+taskCanonicalSyncKey(t)) {
			continue
		}
		// If the predecessor was owned by another host, still allow triggering when:
		// 1) the user explicitly closed/accepted the predecessor on this host, OR
		// 2) the dependent task itself is explicitly owned by or targeted to this host.
		if predOwnedByOther && !explicitLocal {
			depOwnedOrTargetedHere := selfHostID != "" &&
				(strings.TrimSpace(t.OwnerHostID) == selfHostID || strings.TrimSpace(t.TargetHostID) == selfHostID)
			if !depOwnedOrTargetedHere {
				continue
			}
		}
		dependents = append(dependents, t)
	}
	if len(dependents) == 0 {
		return
	}

	handoffCtx := depBuildHandoffContext(pred)
	stationID, stationOK := depPickReadyStation(s, pred.StationID)

	for _, dt := range dependents {
		depSyncKey := taskCanonicalSyncKey(dt)
		releaseDep, won := s.acquireShortSyncLease(ctx, "dep_trigger:"+depSyncKey, 30*time.Second)
		if !won {
			continue
		}
		func() {
			defer releaseDep()
			claimed := false
			_, uErr := s.store.UpdateTask(ctx, dt.ID, func(cur *domain.Task) (bool, error) {
				if cur.Status != domain.StatusInbox {
					return false, nil
				}
				cur.HandoffContext = handoffCtx
				cur.ExtraNotes = depMergeNotes(cur.ExtraNotes, handoffCtx)
				claimed = true
				return true, nil
			})
			if uErr != nil || !claimed {
				return
			}

			if !stationOK {
				_, _ = s.store.AppendStep(ctx, domain.StepEvent{
					TaskID: dt.ID,
					RunID:  "dependency",
					Kind:   "SYSTEM",
					Title:  fmt.Sprintf("前置任务「%s」已完成并写入交接上下文，但当前无就绪工位，未自动派发", pred.Title),
				})
				s.emit("state:changed", nil)
				return
			}

			repoPath := strings.TrimSpace(dt.RepoPath)
			isCodeTask := dt.IsCodeTask
			if repoPath == "" {
				repoPath = strings.TrimSpace(pred.RepoPath)
				isCodeTask = pred.IsCodeTask
			}
			if isCodeTask && repoPath == "" {
				isCodeTask = false
			}

			_, _ = s.store.AppendStep(ctx, domain.StepEvent{
				TaskID: dt.ID,
				RunID:  "dependency",
				Kind:   "SYSTEM",
				Title:  fmt.Sprintf("前置任务「%s」已完成，已注入交接上下文并自动派发", pred.Title),
			})

			_, dErr := s.Dispatch(ctx, domain.DispatchRequest{
				TaskIDs:        []string{dt.ID},
				StationID:      stationID,
				Strategy:       "single",
				RepoPath:       repoPath,
				IsCodeTask:     isCodeTask,
				PermissionMode: pred.PermissionMode,
				Model:          pred.Model,
				Effort:         pred.Effort,
				Sandbox:        pred.Sandbox,
				SubAgent:       pred.SubAgent,
			})
			if dErr != nil {
				_, _ = s.store.AppendStep(ctx, domain.StepEvent{
					TaskID: dt.ID,
					RunID:  "dependency",
					Kind:   "SYSTEM",
					Title:  "前置依赖触发自动派发失败：" + dErr.Error(),
				})
				s.emit("state:changed", nil)
			}
		}()
	}
}

// BatchCloseTasks closes or archives multiple tasks in a single batch and returns per-item outcomes (#7).
func (s *Scheduler) BatchCloseTasks(ctx context.Context, req domain.BatchCloseRequest) (domain.BatchCloseResult, error) {
	res := domain.BatchCloseResult{
		Results: make([]domain.BatchCloseItemResult, 0, len(req.Items)),
	}
	for _, item := range req.Items {
		tid := strings.TrimSpace(item.TaskID)
		if tid == "" {
			res.Failed++
			res.Results = append(res.Results, domain.BatchCloseItemResult{
				TaskID: tid,
				OK:     false,
				Error:  "任务 ID 不能为空",
			})
			continue
		}

		title := ""
		if meta, mErr := s.store.GetTaskMeta(ctx, tid); mErr == nil && meta != nil {
			title = meta.Title
		}

		var opErr error
		if strings.EqualFold(strings.TrimSpace(item.Action), "archive") {
			opErr = s.ArchiveTask(ctx, tid)
		} else {
			opErr = s.CloseTaskWithStatus(ctx, tid, item.Note, item.SyncRemote, item.TargetStatusID, item.TargetStatus)
		}

		if opErr != nil {
			res.Failed++
			res.Results = append(res.Results, domain.BatchCloseItemResult{
				TaskID: tid,
				Title:  title,
				OK:     false,
				Error:  opErr.Error(),
			})
		} else {
			res.Succeeded++
			res.Results = append(res.Results, domain.BatchCloseItemResult{
				TaskID: tid,
				Title:  title,
				OK:     true,
			})
		}
	}
	return res, nil
}

// ---- Package-private helpers (all prefixed with dep to avoid symbol collisions) ----

func depHasCycle(taskID, dependsOnID string, allTasks []domain.Task) bool {
	depMap := make(map[string]string, len(allTasks))
	for _, t := range allTasks {
		if d := strings.TrimSpace(t.DependsOnTaskID); d != "" {
			depMap[t.ID] = d
		}
	}
	visited := map[string]bool{taskID: true}
	cur := dependsOnID
	for cur != "" {
		if visited[cur] {
			return true
		}
		visited[cur] = true
		cur = depMap[cur]
	}
	return false
}

func depBuildHandoffContext(pred *domain.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "【前置任务交接】%s (%s)", pred.Title, pred.ID)
	if br := strings.TrimSpace(pred.BranchName); br != "" {
		fmt.Fprintf(&b, "\n- 分支：%s", br)
	}
	ws := strings.TrimSpace(pred.WorkspacePath)
	if ws == "" {
		ws = strings.TrimSpace(pred.RepoPath)
	}
	if ws != "" {
		fmt.Fprintf(&b, "\n- 工作区：%s", ws)
	}
	if sum := strings.TrimSpace(pred.Summary); sum != "" {
		fmt.Fprintf(&b, "\n- 交付摘要：%s", sum)
	}
	if len(pred.Files) > 0 {
		fileNames := make([]string, 0, len(pred.Files))
		for _, fc := range pred.Files {
			if p := strings.TrimSpace(fc.Path); p != "" {
				fileNames = append(fileNames, p)
			}
		}
		if len(fileNames) > 0 {
			fmt.Fprintf(&b, "\n- 变更文件：%s", strings.Join(fileNames, ", "))
		}
	}
	return b.String()
}

func depPickReadyStation(s *Scheduler, preferred domain.StationID) (domain.StationID, bool) {
	if preferred != "" {
		if st, ok := s.stationProbe(preferred); ok && st.Ready {
			return st.ID, true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.stations {
		if st.Ready {
			return st.ID, true
		}
	}
	return "", false
}

func depMergeNotes(existing, added string) string {
	existing = strings.TrimSpace(existing)
	added = strings.TrimSpace(added)
	if added == "" {
		return existing
	}
	if existing == "" {
		return added
	}
	if strings.Contains(existing, added) {
		return existing
	}
	return existing + "\n\n" + added
}
