package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"starhelm/internal/domain"
)

// ParseFlexibleScheduleTime parses RFC3339 or local "YYYY-MM-DD HH:MM[:SS]" strings into a UTC time.
func ParseFlexibleScheduleTime(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, errors.New("时间不能为空")
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	loc := time.Local
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006/01/02 15:04:05",
		"2006/01/02 15:04",
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析时间格式：%s", s)
}

// MarkPendingTaskSchedules wakes up the task schedule ticker fast-path after remote sync applies
// tasks that may carry ShelvedUntil or ScheduledDispatchAt timestamps.
func (s *Scheduler) MarkPendingTaskSchedules() {
	if s == nil {
		return
	}
	s.scheduleGen.Add(1)
	s.hasPendingTaskSchedules.Store(true)
	s.nextScheduleUnix.Store(0)
}

// InvalidateScheduleCache forces the next tickTaskSchedules pass to rescan schedule timestamps.
func (s *Scheduler) InvalidateScheduleCache() {
	if s == nil {
		return
	}
	s.scheduleGen.Add(1)
	s.nextScheduleUnix.Store(0)
}

// ShelveTaskUntil moves a non-terminal task into StatusShelved with an optional auto-wake timestamp (Snooze).
// If the task is already shelved, it updates or clears ShelvedUntil in place.
func (s *Scheduler) ShelveTaskUntil(ctx context.Context, taskID string, wakeAt *time.Time) (*domain.Task, error) {
	updated, _, _, err := s.shelveTaskUntil(ctx, taskID, wakeAt, false)
	return updated, err
}

func (s *Scheduler) shelveTaskUntil(ctx context.Context, taskID string, wakeAt *time.Time, deferSideEffects bool) (*domain.Task, bool, bool, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, false, false, errors.New("任务 ID 不能为空")
	}
	now := time.Now().UTC()
	var wakeUTC *time.Time
	if wakeAt != nil && !wakeAt.IsZero() {
		w := wakeAt.UTC()
		if w.Before(now.Add(-30 * time.Second)) {
			return nil, false, false, errors.New("定时唤醒时间必须晚于当前时间")
		}
		wakeUTC = &w
	}
	var (
		preSnap        domain.Task
		prevStatus     domain.TaskStatus
		alreadyShelved bool
		changed        bool
	)
	s.mu.Lock()
	liveScr := s.liveScreens[taskID]
	if liveScr == "" {
		liveScr = s.livePickerScreens[taskID]
	}
	ptyHandle := s.livePTYs[taskID]
	s.mu.Unlock()
	if liveScr == "" && ptyHandle != nil {
		liveScr = ptyHandle.PlainScreen()
	}

	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status == domain.StatusShelved {
			alreadyShelved = true
			sameWake := (cur.ShelvedUntil == nil && wakeUTC == nil) ||
				(cur.ShelvedUntil != nil && wakeUTC != nil && cur.ShelvedUntil.Equal(*wakeUTC))
			clearRemoteOwner := strings.TrimSpace(cur.OwnerHostID) != "" && s.isOwnedByOtherHost(cur.OwnerHostID)
			if sameWake && !clearRemoteOwner {
				return false, nil
			}
			cur.ShelvedUntil = wakeUTC
			cur.ScheduledDispatchAt = nil
			cur.ScheduledDispatch = nil
			if clearRemoteOwner {
				cur.OwnerHostID = ""
				cur.OwnerHostName = ""
			}
			changed = true
			return true, nil
		}
		if cur.Status == domain.StatusDone || cur.Status == domain.StatusCancelled || cur.Status == domain.StatusArchived {
			return false, errors.New("已完成、已中止或已归档的任务不支持搁置")
		}
		preSnap = *cur
		prevStatus = cur.Status
		cur.ShelvedFrom = prevStatus
		cur.ShelvedAt = &now
		cur.ShelvedUntil = wakeUTC
		cur.ScheduledDispatchAt = nil
		cur.ScheduledDispatch = nil
		cur.Status = domain.StatusShelved
		cur.Phase = "已搁置"
		cur.Pinned = false
		cur.Stalled = false
		cur.NeedsMeSince = nil
		cur.ActiveCheckpoint = nil
		cur.QueueOrder = 0
		cur.ActiveRunID = ""
		cur.OwnerHostID = ""
		cur.OwnerHostName = ""
		freezeElapsed(cur, now)
		if cur.StationID == domain.StationOrca || cur.StationID == domain.StationT3Code {
			cur.SessionID = ""
			cur.OrcaPaneKey = ""
		}
		markReleaseBlockedLocked(cur, "任务已搁置")
		changed = true
		return true, nil
	})
	if err != nil {
		return nil, false, false, err
	}
	if updated == nil {
		return nil, false, false, errors.New("任务不存在")
	}
	if wakeUTC != nil {
		s.scheduleGen.Add(1)
		s.hasPendingTaskSchedules.Store(true)
		s.nextScheduleUnix.Store(0)
	}
	if alreadyShelved {
		if changed && !deferSideEffects {
			s.emit("state:changed", nil)
		}
		return updated, false, changed, nil
	}
	if liveScr != "" {
		_ = s.store.SaveTaskScreen(ctx, taskID, liveScr)
	}
	s.uploadTaskScreenAndStepsAsync(taskID)
	if prevStatus == domain.StatusNeedsMe || prevStatus == domain.StatusPaused || prevStatus == domain.StatusRunning {
		_ = s.store.ResolveAllCheckpoints(ctx, taskID, "任务已搁置（可随时恢复继续）")
	}
	s.releaseTaskLease(ctx, taskID)
	s.publishTaskRunProjection(ctx, *updated, "", "")
	s.closeDesktopSessionForTask(ctx, preSnap)
	needPromote := prevStatus.OccupiesSlot()
	if !deferSideEffects {
		if needPromote {
			s.PromoteQueue(ctx)
		}
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	return updated, needPromote, true, nil
}

// ShelveTasksUntil shelves one or more tasks in a single batch with an optional shared auto-wake timestamp.
func (s *Scheduler) ShelveTasksUntil(ctx context.Context, taskIDs []string, wakeAt *time.Time) (int, error) {
	count := 0
	anyPromote := false
	anyChanged := false
	var lastErr error
	seen := map[string]bool{}
	for _, rawID := range taskIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		_, needPromote, didChange, err := s.shelveTaskUntil(ctx, id, wakeAt, true)
		if err != nil {
			lastErr = err
			continue
		}
		if needPromote {
			anyPromote = true
		}
		if didChange {
			anyChanged = true
		}
		count++
	}
	if anyPromote {
		s.PromoteQueue(ctx)
	}
	if anyChanged {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	if count == 0 && lastErr != nil {
		return 0, lastErr
	}
	return count, nil
}

// ScheduleDispatch schedules a single dispatchable task to launch automatically at runAt.
func (s *Scheduler) ScheduleDispatch(ctx context.Context, taskID string, runAt time.Time, req domain.DispatchRequest) (*domain.Task, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("任务 ID 不能为空")
	}
	now := time.Now().UTC()
	runUTC := runAt.UTC()
	if runUTC.IsZero() || runUTC.Before(now.Add(-30*time.Second)) {
		return nil, errors.New("预约开工时间必须晚于当前时间")
	}
	cleanReq := req
	cleanReq.TaskIDs = []string{taskID}
	cleanReq.Strategy = "single"
	cleanReq.TargetHostID = strings.TrimSpace(cleanReq.TargetHostID)
	cleanReq.RepoCanonicalID = strings.TrimSpace(cleanReq.RepoCanonicalID)
	selfID := s.syncSelfHostID()
	if cleanReq.TargetHostID == "" && selfID != "" {
		cleanReq.TargetHostID = selfID
	}
	isRemoteTarget := cleanReq.TargetHostID != "" && selfID != "" && !strings.EqualFold(cleanReq.TargetHostID, selfID)
	if isRemoteTarget {
		if selfName := s.syncSelfHostName(); selfName != "" && strings.EqualFold(cleanReq.TargetHostID, selfName) {
			isRemoteTarget = false
		}
	}

	// Resolve target station cleanly; allow specifying station or falling back to ready station.
	// For remote hosts, accept an explicit station ID directly without requiring it to exist locally.
	stID := domain.StationID(strings.TrimSpace(string(req.StationID)))
	if stID == "" {
		s.mu.Lock()
		for _, st := range s.stations {
			if st.Ready {
				stID = st.ID
				break
			}
		}
		if stID == "" && len(s.stations) > 0 {
			stID = s.stations[0].ID
		}
		s.mu.Unlock()
	}
	if isRemoteTarget {
		if stID == "" {
			return nil, errors.New("跨端预约开工必须指定目标工位")
		}
		cleanReq.StationID = stID
	} else {
		station, ok := s.stationProbe(stID)
		if !ok {
			return nil, fmt.Errorf("未知工位：%s", stID)
		}
		cleanReq.StationID = station.ID
	}

	if isRemoteTarget {
		if cleanReq.IsCodeTask {
			if rp := strings.TrimSpace(cleanReq.RepoPath); rp != "" {
				if info, stErr := os.Stat(rp); stErr == nil && info.IsDir() {
					if cleanReq.RepoCanonicalID == "" {
						if cid := s.detectRepoCanonicalID(ctx, rp); cid != "" {
							cleanReq.RepoCanonicalID = cid
						}
					}
					// Clear source host's local path so target host maps via RepoCanonicalID or its default workspace.
					cleanReq.RepoPath = ""
				} else if cleanReq.RepoCanonicalID == "" {
					if cid := s.detectRepoCanonicalID(ctx, rp); cid != "" {
						cleanReq.RepoCanonicalID = cid
					}
				}
			}
		} else if rp := strings.TrimSpace(cleanReq.RepoPath); rp != "" && cleanReq.RepoCanonicalID == "" {
			if cid := s.detectRepoCanonicalID(ctx, rp); cid != "" {
				cleanReq.RepoCanonicalID = cid
			}
		}
	} else {
		if cleanReq.IsCodeTask {
			rp := strings.TrimSpace(cleanReq.RepoPath)
			if cleanReq.RepoCanonicalID != "" {
				needResolve := rp == ""
				if !needResolve {
					if info, stErr := os.Stat(rp); stErr != nil || !info.IsDir() {
						needResolve = true
					}
				}
				if needResolve {
					if mapped := s.resolveLocalRepoByCanonicalID(ctx, cleanReq.RepoCanonicalID); mapped != "" {
						rp = mapped
						cleanReq.RepoPath = mapped
					}
				}
			}
			if rp == "" {
				return nil, errors.New("代码类任务必须选择有效的本地代码仓库")
			}
			if info, stErr := os.Stat(rp); stErr != nil || !info.IsDir() {
				return nil, fmt.Errorf("所选代码仓库路径不存在或不是目录：%s", rp)
			}
		}
		if rp := strings.TrimSpace(cleanReq.RepoPath); rp != "" && cleanReq.RepoCanonicalID == "" {
			if cid := s.detectRepoCanonicalID(ctx, rp); cid != "" {
				cleanReq.RepoCanonicalID = cid
			}
		}
	}

	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusQueued {
			return false, fmt.Errorf("任务「%s」当前正在执行或排队中，无需预约开工", cur.Title)
		}
		if cur.Status == domain.StatusArchived || cur.ParentBatchID != "" {
			return false, fmt.Errorf("任务「%s」已归档或已合并，无法预约开工", cur.Title)
		}
		if cur.Status == domain.StatusDone || cur.Status == domain.StatusReview {
			return false, fmt.Errorf("任务「%s」已完成或待验收，无法预约开工", cur.Title)
		}
		if cur.Status == domain.StatusShelved {
			return false, fmt.Errorf("任务「%s」当前已搁置，请先恢复后再预约开工", cur.Title)
		}
		cur.ScheduledDispatchAt = &runUTC
		reqCopy := cleanReq
		cur.ScheduledDispatch = &reqCopy
		if strings.TrimSpace(cleanReq.TargetHostID) != "" {
			cur.TargetHostID = strings.TrimSpace(cleanReq.TargetHostID)
		}
		if cur.Status == domain.StatusInbox {
			cur.Phase = "已预约开工"
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	s.scheduleGen.Add(1)
	s.hasPendingTaskSchedules.Store(true)
	s.nextScheduleUnix.Store(0)
	s.emit("state:changed", nil)
	return updated, nil
}

// CancelScheduledDispatch removes a pending scheduled dispatch on a task.
func (s *Scheduler) CancelScheduledDispatch(ctx context.Context, taskID string) (*domain.Task, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("任务 ID 不能为空")
	}
	changed := false
	updated, err := s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		if cur.ScheduledDispatchAt == nil && cur.ScheduledDispatch == nil {
			return false, nil
		}
		cur.ScheduledDispatchAt = nil
		cur.ScheduledDispatch = nil
		cur.TargetHostID = ""
		if cur.Status == domain.StatusInbox && cur.Phase == "已预约开工" {
			cur.Phase = "待派发"
		}
		changed = true
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("任务不存在")
	}
	if changed {
		s.nextScheduleUnix.Store(0)
		s.emit("state:changed", nil)
	}
	return updated, nil
}

// tickTaskSchedules checks for due snoozed tasks and due scheduled dispatches.
// Uses an atomic fast-path flag so idle ticks do zero SQLite I/O.
func (s *Scheduler) tickTaskSchedules(ctx context.Context, now time.Time) {
	if s.quitting.Load() || !s.hasPendingTaskSchedules.Load() {
		return
	}
	if next := s.nextScheduleUnix.Load(); next > 0 && now.Unix() < next {
		return
	}
	if !s.taskSchedTickInFlight.CompareAndSwap(false, true) {
		return
	}
	defer s.taskSchedTickInFlight.Store(false)

	gen := s.scheduleGen.Load()
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return
	}
	nowUTC := now.UTC()
	remainingPending := false
	mustRescan := false
	var earliestNext int64
	noteFuture := func(ts time.Time) {
		u := ts.UTC().Unix()
		if u > 0 && (earliestNext == 0 || u < earliestNext) {
			earliestNext = u
		}
	}

	for _, t := range tasks {
		// 1. Snooze auto-wake for shelved tasks
		if t.ShelvedUntil != nil {
			if t.Status != domain.StatusShelved {
				// Defensive cleanup of stale wake timestamp
				_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					if cur.ShelvedUntil == nil {
						return false, nil
					}
					cur.ShelvedUntil = nil
					return true, nil
				})
				continue
			}
			if !nowUTC.Before(t.ShelvedUntil.UTC()) {
				taskKey := taskCanonicalSyncKey(t)
				wakeAt := t.ShelvedUntil.UTC()
				// Acquire a wake-scoped lease with 90s TTL and let it expire naturally so peer PCs
				// do not fire duplicate wakes before CRDT sync propagates the unshelve mutation.
				wakeLeaseKey := fmt.Sprintf("wake:%s:%d", taskKey, wakeAt.Unix())
				if !s.tryAcquireSyncLease(ctx, wakeLeaseKey, 90*time.Second) {
					remainingPending = true
					mustRescan = true
					continue
				}
				fresh, fErr := s.store.GetTaskMeta(ctx, t.ID)
				if fErr != nil || fresh == nil || fresh.Status != domain.StatusShelved || fresh.ShelvedUntil == nil || nowUTC.Before(fresh.ShelvedUntil.UTC()) {
					continue
				}
				woken, uErr := s.UnshelveTask(ctx, t.ID, "")
				if uErr == nil && woken != nil {
					s.notifyWithSound(ctx, "定时唤醒", fmt.Sprintf("搁置任务「%s」已自动恢复", woken.Title), "incoming")
					s.emit("task:woken", map[string]any{
						"taskId": woken.ID,
						"title":  woken.Title,
						"status": woken.Status,
					})
				}
			} else {
				remainingPending = true
				noteFuture(*t.ShelvedUntil)
			}
		}

		// 2. Single-task scheduled dispatch
		if t.ScheduledDispatchAt != nil {
			eligible := t.Status == domain.StatusInbox || t.Status == domain.StatusFailed ||
				t.Status == domain.StatusCancelled || t.Status == domain.StatusPaused
			if !eligible || t.ParentBatchID != "" {
				_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
					if cur.ScheduledDispatchAt == nil && cur.ScheduledDispatch == nil {
						return false, nil
					}
					cur.ScheduledDispatchAt = nil
					cur.ScheduledDispatch = nil
					return true, nil
				})
				continue
			}
			if !nowUTC.Before(t.ScheduledDispatchAt.UTC()) {
				targetHost := strings.TrimSpace(t.TargetHostID)
				if targetHost == "" && t.ScheduledDispatch != nil {
					targetHost = strings.TrimSpace(t.ScheduledDispatch.TargetHostID)
				}
				if s.isTargetedToOtherHost(targetHost) {
					remainingPending = true
					noteFuture(nowUTC.Add(60 * time.Second))
					continue
				}
				if targetHost == "" && s.shouldDeferAutoExecForWork(ctx, "sched:"+taskCanonicalSyncKey(t)+":"+t.ScheduledDispatchAt.UTC().Format("2006-01-02T15:04")) {
					remainingPending = true
					noteFuture(nowUTC.Add(15 * time.Second))
					continue
				}
				// Avoid firing prematurely during cold boot before initial station probe completes.
				s.mu.Lock()
				stationsReady := len(s.stations) > 0
				s.mu.Unlock()
				if !stationsReady {
					remainingPending = true
					mustRescan = true
					continue
				}
				taskKey := taskCanonicalSyncKey(t)
				schedAtUTC := t.ScheduledDispatchAt.UTC().Format(time.RFC3339)
				wbKey := "sched_dispatch:" + taskKey + ":" + schedAtUTC
				if s.store != nil {
					if already, hErr := s.store.HasWritebackKey(ctx, wbKey); hErr == nil && already {
						// Already executed on another host: silently clear local pending schedule without polluting LastError.
						_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
							if cur.ScheduledDispatchAt == nil || !cur.ScheduledDispatchAt.UTC().Equal(t.ScheduledDispatchAt.UTC()) {
								return false, nil
							}
							cur.ScheduledDispatchAt = nil
							cur.ScheduledDispatch = nil
							if cur.Status == domain.StatusInbox && cur.Phase == "已预约开工" {
								cur.Phase = "待派发"
							}
							return true, nil
						})
						continue
					}
				}
				releaseSched, won := s.acquireShortSyncLease(ctx, "sched_dispatch:"+taskKey, 60*time.Second)
				if !won {
					// Another host is claiming/dispatching this scheduled task; skip silently without marking failure.
					remainingPending = true
					mustRescan = true
					continue
				}
				func() {
					defer releaseSched()
					if s.store != nil {
						if already, hErr := s.store.HasWritebackKey(ctx, wbKey); hErr == nil && already {
							return
						}
					}
					fresh, fErr := s.store.GetTaskMeta(ctx, t.ID)
					if fErr != nil || fresh == nil || fresh.ScheduledDispatchAt == nil || nowUTC.Before(fresh.ScheduledDispatchAt.UTC()) {
						return
					}
					if s.isOwnedByOtherHost(fresh.OwnerHostID) {
						return
					}
					freshEligible := fresh.Status == domain.StatusInbox || fresh.Status == domain.StatusFailed ||
						fresh.Status == domain.StatusCancelled || fresh.Status == domain.StatusPaused
					if !freshEligible || fresh.ParentBatchID != "" {
						return
					}
					// Atomically claim & clear schedule before firing so transient errors never loop infinitely.
					var claimedReq *domain.DispatchRequest
					claimed := false
					_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
						if cur.ScheduledDispatchAt == nil || nowUTC.Before(cur.ScheduledDispatchAt.UTC()) {
							return false, nil
						}
						if cur.ScheduledDispatch != nil {
							cp := *cur.ScheduledDispatch
							claimedReq = &cp
						}
						cur.ScheduledDispatchAt = nil
						cur.ScheduledDispatch = nil
						if cur.Status == domain.StatusInbox && cur.Phase == "已预约开工" {
							cur.Phase = "待派发"
						}
						claimed = true
						return true, nil
					})
					if !claimed {
						return
					}
					if s.store != nil {
						_ = s.store.RecordWritebackSuccess(ctx, wbKey, t.ID, t.Source, t.ExternalID, schedAtUTC)
					}
					if claimedReq == nil {
						claimedReq = &domain.DispatchRequest{
							TaskIDs:    []string{t.ID},
							StationID:  t.StationID,
							Strategy:   "single",
							RepoPath:   t.RepoPath,
							IsCodeTask: t.IsCodeTask,
						}
					}
					claimedReq.TaskIDs = []string{t.ID}
					claimedReq.Strategy = "single"
					if strings.TrimSpace(claimedReq.RepoCanonicalID) != "" {
						claimedReq.RepoPath = s.resolveLocalRepoPath(ctx, claimedReq.RepoPath, claimedReq.RepoCanonicalID)
					}

					dispatched, dErr := s.Dispatch(ctx, *claimedReq)
					if dErr != nil {
						errMsg := "预约开工失败：" + dErr.Error()
						_, _ = s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
							cur.LastError = errMsg
							return true, nil
						})
						s.notifyWithSound(ctx, "预约开工失败", fmt.Sprintf("任务「%s」未能启动：%s", t.Title, dErr.Error()), "attention")
						s.emit("task:scheduled_failed", map[string]any{
							"taskId": t.ID,
							"title":  t.Title,
							"error":  dErr.Error(),
						})
						s.emit("state:changed", nil)
					} else if dispatched != nil {
						stName := dispatched.StationName
						if stName == "" {
							stName = string(dispatched.StationID)
						}
						s.notifyWithSound(ctx, "预约开工已启动", fmt.Sprintf("任务「%s」已自动派发至 %s", dispatched.Title, stName), "incoming")
						s.emit("task:scheduled_fired", map[string]any{
							"taskId":      dispatched.ID,
							"title":       dispatched.Title,
							"stationName": stName,
						})
					}
				}()
			} else {
				remainingPending = true
				noteFuture(*t.ScheduledDispatchAt)
			}
		}
	}

	if s.scheduleGen.Load() != gen {
		// Another goroutine scheduled/shelved/updated a task mid-scan; keep pending & force rescan next tick.
		s.nextScheduleUnix.Store(0)
		return
	}
	if !remainingPending {
		s.hasPendingTaskSchedules.Store(false)
		s.nextScheduleUnix.Store(0)
	} else if mustRescan || earliestNext <= 0 {
		s.nextScheduleUnix.Store(0)
	} else {
		s.nextScheduleUnix.Store(earliestNext)
	}
}
