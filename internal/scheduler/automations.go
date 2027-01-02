package scheduler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"

	"github.com/google/uuid"
)

// ParseCronField parses a standard cron field (min/hour/dom/mon/dow) supporting *, */n, a-b, a-b/n, and comma lists.
func ParseCronField(expr string, minVal, maxVal int, allowSevenAsZero bool) (map[int]bool, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, errors.New("cron 字段为空")
	}
	res := map[int]bool{}
	for _, part := range strings.Split(expr, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("无效 cron 片段：%q", expr)
		}
		step := 1
		rangeStr := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangeStr = part[:idx]
			st, err := strconv.Atoi(strings.TrimSpace(part[idx+1:]))
			if err != nil || st <= 0 {
				return nil, fmt.Errorf("无效 cron 步长：%q", part)
			}
			step = st
		}
		var lo, hi int
		if rangeStr == "*" || rangeStr == "" {
			lo, hi = minVal, maxVal
		} else if dash := strings.IndexByte(rangeStr, '-'); dash >= 0 {
			a, err1 := strconv.Atoi(strings.TrimSpace(rangeStr[:dash]))
			b, err2 := strconv.Atoi(strings.TrimSpace(rangeStr[dash+1:]))
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("无效 cron 区间：%q", part)
			}
			lo, hi = a, b
		} else {
			v, err := strconv.Atoi(strings.TrimSpace(rangeStr))
			if err != nil {
				return nil, fmt.Errorf("无效 cron 数值：%q", part)
			}
			lo, hi = v, v
			if strings.Contains(part, "/") {
				hi = maxVal
			}
		}
		maxAllowed := maxVal
		if allowSevenAsZero && maxAllowed < 7 {
			maxAllowed = 7
		}
		if lo < minVal || hi > maxAllowed || lo > hi {
			return nil, fmt.Errorf("cron 数值越界：%q (允许 %d..%d)", part, minVal, maxAllowed)
		}
		for v := lo; v <= hi; v += step {
			if allowSevenAsZero && v == 7 {
				res[0] = true
			} else {
				res[v] = true
			}
		}
	}
	if len(res) == 0 {
		return nil, fmt.Errorf("cron 字段无匹配值：%q", expr)
	}
	return res, nil
}

// NextCronTime computes the next local wall-clock time strictly after `after` matching a 5-field cron expression.
func NextCronTime(expr string, after time.Time) (time.Time, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return time.Time{}, fmt.Errorf("Cron 表达式需为 5 段（分 时 日 月 周），例如 '0 9 * * 1-5'")
	}
	mins, err := ParseCronField(fields[0], 0, 59, false)
	if err != nil {
		return time.Time{}, fmt.Errorf("分钟字段错误：%w", err)
	}
	hours, err := ParseCronField(fields[1], 0, 23, false)
	if err != nil {
		return time.Time{}, fmt.Errorf("小时字段错误：%w", err)
	}
	doms, err := ParseCronField(fields[2], 1, 31, false)
	if err != nil {
		return time.Time{}, fmt.Errorf("日期字段错误：%w", err)
	}
	mons, err := ParseCronField(fields[3], 1, 12, false)
	if err != nil {
		return time.Time{}, fmt.Errorf("月份字段错误：%w", err)
	}
	dows, err := ParseCronField(fields[4], 0, 6, true)
	if err != nil {
		return time.Time{}, fmt.Errorf("星期字段错误：%w", err)
	}
	domWild := fields[2] == "*"
	dowWild := fields[4] == "*"

	loc := after.Location()
	afterLocal := after.In(loc)
	cur := afterLocal.Truncate(time.Minute).Add(time.Minute)
	if _, prevOff := afterLocal.Zone(); true {
		if _, nextOff := cur.Zone(); nextOff < prevOff {
			cur = cur.Add(time.Duration(prevOff-nextOff) * time.Second)
		}
	}
	limit := cur.AddDate(8, 0, 0)

	for cur.Before(limit) {
		if !mons[int(cur.Month())] {
			cur = time.Date(cur.Year(), cur.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		dayOK := false
		if domWild && dowWild {
			dayOK = true
		} else if domWild {
			dayOK = dows[int(cur.Weekday())]
		} else if dowWild {
			dayOK = doms[cur.Day()]
		} else {
			dayOK = doms[cur.Day()] || dows[int(cur.Weekday())]
		}
		if !dayOK {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !hours[cur.Hour()] {
			// Advance strictly forward across DST fall-back ambiguous wall-clock hours without looping
			next := time.Date(cur.Year(), cur.Month(), cur.Day(), cur.Hour()+1, 0, 0, 0, loc)
			if !next.After(cur) {
				next = cur.Truncate(time.Hour).Add(time.Hour)
			}
			cur = next
			continue
		}
		if !mins[cur.Minute()] {
			prev := cur
			cur = cur.Add(time.Minute)
			_, prevOff := prev.Zone()
			_, nextOff := cur.Zone()
			if nextOff < prevOff {
				// Skip repeated wall-clock hour on DST fall-back so daily crons never double-fire.
				cur = cur.Add(time.Duration(prevOff-nextOff) * time.Second)
			}
			continue
		}
		return cur.UTC(), nil
	}
	return time.Time{}, errors.New("未来 8 年内没有匹配该 Cron 表达式的时间")
}

// ComputeNextAutomationRun calculates the next scheduled fire time (UTC) for an enabled automation rule.
func ComputeNextAutomationRun(rule domain.AutomationRule, now time.Time) (*time.Time, error) {
	if !rule.Enabled {
		return nil, nil
	}
	nowLocal := now.Local()
	switch strings.ToLower(strings.TrimSpace(rule.Trigger.Kind)) {
	case "cron":
		t, err := NextCronTime(rule.Trigger.CronExpr, nowLocal)
		if err != nil {
			return nil, err
		}
		return &t, nil
	case "interval":
		mins := rule.Trigger.IntervalMinutes
		if mins < 1 {
			return nil, errors.New("固定间隔分钟数须 >= 1")
		}
		t := now.UTC().Add(time.Duration(mins) * time.Minute)
		return &t, nil
	case "daily":
		h, m, err := parseAutoHHMM(rule.Trigger.TimeOfDay)
		if err != nil {
			return nil, err
		}
		cand := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), h, m, 0, 0, nowLocal.Location())
		if !cand.After(nowLocal) {
			cand = cand.AddDate(0, 0, 1)
		}
		utc := cand.UTC()
		return &utc, nil
	case "weekly":
		h, m, err := parseAutoHHMM(rule.Trigger.TimeOfDay)
		if err != nil {
			return nil, err
		}
		daySet := map[int]bool{}
		for _, wd := range rule.Trigger.Weekdays {
			if wd >= 0 && wd <= 6 {
				daySet[wd] = true
			}
		}
		if len(daySet) == 0 {
			return nil, errors.New("每周定时至少需要选择 1 个星期日")
		}
		for offset := 0; offset <= 7; offset++ {
			d := nowLocal.AddDate(0, 0, offset)
			if !daySet[int(d.Weekday())] {
				continue
			}
			cand := time.Date(d.Year(), d.Month(), d.Day(), h, m, 0, 0, nowLocal.Location())
			if cand.After(nowLocal) {
				utc := cand.UTC()
				return &utc, nil
			}
		}
		return nil, errors.New("无法计算下一次每周执行时间")
	case "manual", "event", "":
		return nil, nil
	default:
		return nil, fmt.Errorf("不支持的触发方式：%s", rule.Trigger.Kind)
	}
}

func parseAutoHHMM(s string) (int, int, error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, 0, errors.New("时间格式需为 HH:MM，例如 09:30")
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, errors.New("时间格式需为合法 24 小时制 HH:MM")
	}
	return h, m, nil
}

func (s *Scheduler) ListAutomations(ctx context.Context) ([]domain.AutomationRule, error) {
	return s.store.ListAutomations(ctx)
}

func (s *Scheduler) ListAutomationRuns(ctx context.Context, automationID string, limit int) ([]domain.AutomationRun, error) {
	return s.store.ListAutomationRuns(ctx, automationID, limit)
}

func (s *Scheduler) cleanupPrunedAutoTasks(ctx context.Context, taskIDs []string) bool {
	removedAny := false
	for _, tid := range taskIDs {
		tid = strings.TrimSpace(tid)
		if !strings.HasPrefix(tid, "auto_tsk_") {
			continue
		}
		if _, _, err := s.store.DeleteTask(ctx, tid, false, func(cur *domain.Task) error {
			if cur.Status == domain.StatusRunning || cur.Status == domain.StatusQueued {
				return errors.New("task still active")
			}
			return nil
		}); err == nil {
			removedAny = true
		}
	}
	return removedAny
}

const (
	defaultMaxAutomationRetainRuns = 200
	defaultMaxAutomationRetainDays = 90
)

func (s *Scheduler) pruneAutomationRunsForRule(ctx context.Context, rule domain.AutomationRule) int {
	if rule.ID == "" {
		return 0
	}
	maxRuns := rule.MaxRetainRuns
	maxDays := rule.MaxRetainDays
	if maxRuns <= 0 && maxDays <= 0 {
		maxRuns = defaultMaxAutomationRetainRuns
		maxDays = defaultMaxAutomationRetainDays
	}
	deleted, taskIDs, err := s.store.PruneAutomationRuns(ctx, rule.ID, maxRuns, maxDays, time.Now().UTC())
	if err != nil || deleted == 0 {
		return 0
	}
	if s.cleanupPrunedAutoTasks(ctx, taskIDs) {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	return deleted
}

func (s *Scheduler) DeleteAutomationRun(ctx context.Context, runID string) error {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return errors.New("执行记录 ID 不能为空")
	}
	autoID, taskID, err := s.store.DeleteAutomationRun(ctx, runID)
	if err != nil {
		return err
	}
	if autoID != "" {
		s.syncAutomationLastStatus(ctx, autoID)
	}
	if taskID != "" && s.cleanupPrunedAutoTasks(ctx, []string{taskID}) {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	s.emit("automation:changed", nil)
	return nil
}

func (s *Scheduler) DeleteAutomationRuns(ctx context.Context, runIDs []string) (int, error) {
	deleted, autoIDs, taskIDs, err := s.store.DeleteAutomationRuns(ctx, runIDs)
	if err != nil {
		return 0, err
	}
	if deleted == 0 {
		return 0, nil
	}
	for _, aid := range autoIDs {
		s.syncAutomationLastStatus(ctx, aid)
	}
	if len(taskIDs) > 0 && s.cleanupPrunedAutoTasks(ctx, taskIDs) {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	s.emit("automation:changed", nil)
	return deleted, nil
}

func isAutomationTaskID(taskID string) bool {
	return strings.HasPrefix(strings.TrimSpace(taskID), "auto_tsk_")
}

func isAutomationTaskActiveStatus(st domain.TaskStatus) bool {
	return st == domain.StatusRunning || st == domain.StatusQueued || st == domain.StatusNeedsMe
}

func (s *Scheduler) isAutomationRunTaskActive(ctx context.Context, run domain.AutomationRun) bool {
	if !strings.EqualFold(strings.TrimSpace(run.Status), "running") {
		return false
	}
	selfHostID := s.syncSelfHostID()
	remoteRun := selfHostID != "" && strings.TrimSpace(run.HostID) != "" && !strings.EqualFold(strings.TrimSpace(run.HostID), selfHostID)
	tid := strings.TrimSpace(run.TaskID)
	if tid == "" {
		return true
	}
	tk, err := s.store.GetTaskMeta(ctx, tid)
	if err != nil || tk == nil {
		return remoteRun
	}
	return isAutomationTaskActiveStatus(tk.Status)
}

func (s *Scheduler) syncAutomationLastStatus(ctx context.Context, automationID string) {
	rule, err := s.store.GetAutomation(ctx, automationID)
	if err != nil || rule == nil {
		return
	}
	runs, err := s.store.ListAutomationRuns(ctx, automationID, 5)
	if err != nil {
		return
	}
	nextStatus := ""
	for _, r := range runs {
		if s.isAutomationRunTaskActive(ctx, r) {
			nextStatus = "running"
			break
		}
	}
	if nextStatus == "" && len(runs) > 0 {
		for _, r := range runs {
			if !strings.EqualFold(strings.TrimSpace(r.Status), "running") {
				nextStatus = r.Status
				break
			}
		}
		if nextStatus == "" {
			nextStatus = "failed"
		}
	}
	if rule.LastStatus != nextStatus {
		rule.LastStatus = nextStatus
		_ = s.store.SaveAutomation(ctx, *rule)
	}
}

// reconcileOrphanedAutomationRuns marks leftover status='running' runs as failed on host boot when their linked task is missing, paused/interrupted, or already terminal,
// and ensures unattended automation tasks never remain stuck in StatusPaused ("重启待续接" / "超时已暂停").
func (s *Scheduler) reconcileOrphanedAutomationRuns(ctx context.Context) {
	now := time.Now().UTC()
	touchedRules := map[string]bool{}
	tasksChanged := false

	failStalePausedAutoTask := func(tid string) (errMsg string, changed bool) {
		errMsg = "宿主重启后自动化任务已中断"
		_, _ = s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
			if cur.Status != domain.StatusPaused {
				return false, nil
			}
			freezeElapsed(cur, now)
			recordTerminalTransition(cur, domain.StatusFailed, now)
			if cur.Phase == "超时已暂停" {
				cur.Phase = "超时已中断"
				errMsg = "自动化任务等待响应超时，已自动中断"
			} else {
				cur.Phase = "重启已中断"
				errMsg = "宿主重启后自动化任务已中断"
			}
			cur.LastError = errMsg
			changed = true
			return true, nil
		})
		return errMsg, changed
	}

	selfHostID := s.syncSelfHostID()
	syncEnabled := selfHostID != ""

	runs, err := s.store.ListAutomationRuns(ctx, "", 120)
	if err == nil {
		for _, run := range runs {
			if !strings.EqualFold(strings.TrimSpace(run.Status), "running") {
				continue
			}
			runHost := strings.TrimSpace(run.HostID)
			if syncEnabled && runHost != "" && !strings.EqualFold(runHost, selfHostID) {
				// Owned by another host in multi-host sync; never mark interrupted locally.
				continue
			}
			orphaned := true
			finalStatus := "failed"
			summary := ""
			errMsg := "宿主重启后原自动化会话已中断"
			if tid := strings.TrimSpace(run.TaskID); tid != "" {
				if tk, tErr := s.store.GetTaskMeta(ctx, tid); tErr == nil && tk != nil {
					if s.isOwnedByOtherHost(tk.OwnerHostID) {
						continue
					}
					switch tk.Status {
					case domain.StatusRunning, domain.StatusQueued, domain.StatusNeedsMe:
						orphaned = false
					case domain.StatusPaused:
						s.mu.Lock()
						isLive := s.sessions[tid] != nil || s.activeRunID[tid] != ""
						s.mu.Unlock()
						if isLive {
							orphaned = false
						} else {
							msg, ch := failStalePausedAutoTask(tid)
							if ch {
								tasksChanged = true
							}
							finalStatus = "failed"
							errMsg = msg
						}
					case domain.StatusDone, domain.StatusReview:
						finalStatus = "completed"
						summary = strings.TrimSpace(tk.Summary)
						errMsg = ""
					case domain.StatusCancelled:
						finalStatus = "failed"
						errMsg = "关联自动化任务已取消"
					case domain.StatusFailed:
						finalStatus = "failed"
						errMsg = firstNonEmpty(tk.LastError, errMsg)
					}
				} else if syncEnabled && !strings.EqualFold(runHost, selfHostID) {
					// Linked task has not arrived via sync yet and run was not created by this host; skip safely.
					continue
				}
			} else if syncEnabled && !strings.EqualFold(runHost, selfHostID) {
				continue
			}
			if !orphaned {
				continue
			}
			run.Status = finalStatus
			run.FinishedAt = &now
			run.DurationSec = max(0, int(now.Sub(run.StartedAt).Seconds()))
			if summary != "" {
				run.Summary = summary
			}
			run.Error = errMsg
			_ = s.store.SaveAutomationRun(ctx, run)
			touchedRules[run.AutomationID] = true
		}
	}

	// Also sweep any leftover paused automation tasks (even if their run record was outside the latest 120 or pruned).
	if lightTasks, lErr := s.store.ListTasksLight(ctx); lErr == nil {
		for _, t := range lightTasks {
			if !isAutomationTaskID(t.ID) || t.Status != domain.StatusPaused {
				continue
			}
			if s.isOwnedByOtherHost(t.OwnerHostID) {
				continue
			}
			s.mu.Lock()
			isLive := s.sessions[t.ID] != nil || s.activeRunID[t.ID] != ""
			s.mu.Unlock()
			if isLive {
				continue
			}
			if _, ch := failStalePausedAutoTask(t.ID); ch {
				tasksChanged = true
			}
		}
	}

	// Ensure no rule stays stuck with LastStatus="running" when no active run remains.
	if allRules, rErr := s.store.ListAutomations(ctx); rErr == nil {
		for _, r := range allRules {
			if strings.EqualFold(strings.TrimSpace(r.LastStatus), "running") {
				touchedRules[r.ID] = true
			}
		}
	}

	for autoID := range touchedRules {
		s.syncAutomationLastStatus(ctx, autoID)
		if rule, gErr := s.store.GetAutomation(ctx, autoID); gErr == nil && rule != nil {
			s.pruneAutomationRunsForRule(ctx, *rule)
		}
	}
	if tasksChanged {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	if len(touchedRules) > 0 {
		s.emit("automation:changed", nil)
	}
}

func (s *Scheduler) ClearAutomationRuns(ctx context.Context, automationID string) (int, error) {
	deleted, taskIDs, err := s.store.ClearAutomationRuns(ctx, automationID)
	if err != nil {
		return 0, err
	}
	if len(taskIDs) > 0 && s.cleanupPrunedAutoTasks(ctx, taskIDs) {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	s.emit("automation:changed", nil)
	return deleted, nil
}

func (s *Scheduler) SaveAutomation(ctx context.Context, rule domain.AutomationRule) (domain.AutomationRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	rule.Prompt = strings.TrimSpace(rule.Prompt)
	if rule.Name == "" {
		return domain.AutomationRule{}, errors.New("自动化名称不能为空")
	}
	if rule.Prompt == "" {
		return domain.AutomationRule{}, errors.New("执行提示词不能为空")
	}
	if rule.ID == "" {
		rule.ID = "auto_" + uuid.NewString()[:8]
	} else if existing, err := s.store.GetAutomation(ctx, rule.ID); err == nil && existing != nil {
		rule.CreatedAt = existing.CreatedAt
		rule.LastRunAt = existing.LastRunAt
		rule.LastStatus = existing.LastStatus
		rule.RunCount = existing.RunCount
		if strings.TrimSpace(rule.SyncKey) == "" {
			rule.SyncKey = existing.SyncKey
		}
		if strings.TrimSpace(rule.RepoCanonicalID) == "" && strings.TrimSpace(rule.RepoPath) == strings.TrimSpace(existing.RepoPath) {
			rule.RepoCanonicalID = existing.RepoCanonicalID
		}
	}
	if strings.TrimSpace(rule.SyncKey) == "" {
		rule.SyncKey = store.ComputeAutomationSyncKey(rule)
	}
	rule.RunOnHostID = strings.TrimSpace(rule.RunOnHostID)
	rule.RepoCanonicalID = strings.TrimSpace(rule.RepoCanonicalID)
	isRemoteHost := s.isTargetedToOtherHost(rule.RunOnHostID)
	if rp := strings.TrimSpace(rule.RepoPath); rp != "" {
		if isRemoteHost {
			if info, stErr := os.Stat(rp); stErr == nil && info.IsDir() {
				if rule.RepoCanonicalID == "" {
					if cid := s.detectRepoCanonicalID(ctx, rp); cid != "" {
						rule.RepoCanonicalID = cid
					}
				}
				if rule.RepoCanonicalID != "" {
					rule.RepoPath = ""
				}
			} else if rule.RepoCanonicalID == "" {
				if cid := s.detectRepoCanonicalID(ctx, rp); cid != "" {
					rule.RepoCanonicalID = cid
				}
			}
		} else if cid := s.detectRepoCanonicalID(ctx, rp); cid != "" {
			rule.RepoCanonicalID = cid
		}
	}
	if rule.Trigger.Kind == "" {
		rule.Trigger.Kind = "cron"
	}
	if rule.StationID == "" {
		cfg, _ := s.store.LoadSettings(ctx)
		if !cfg.EffectiveFeatures().CLIStations && cfg.EffectiveFeatures().CloudAIStation {
			rule.StationID = domain.StationCloudAI
		} else {
			rule.StationID = domain.StationOrca
		}
	}
	if rule.PermissionMode == "" {
		rule.PermissionMode = domain.PermAutonomousLocal
	}
	for i := range rule.Callbacks {
		if strings.TrimSpace(rule.Callbacks[i].ID) == "" {
			rule.Callbacks[i].ID = "cb_" + uuid.NewString()[:6]
		}
		if strings.TrimSpace(rule.Callbacks[i].OnStatus) == "" {
			rule.Callbacks[i].OnStatus = "all"
		}
	}
	if rule.MaxRetainRuns < 0 {
		rule.MaxRetainRuns = 0
	}
	if rule.MaxRetainRuns > 1000 {
		rule.MaxRetainRuns = 1000
	}
	if rule.MaxRetainDays < 0 {
		rule.MaxRetainDays = 0
	}
	if rule.MaxRetainDays > 3650 {
		rule.MaxRetainDays = 3650
	}
	// Validate trigger even when rule is currently disabled so invalid Cron/HH:MM/interval is caught on save.
	probe := rule
	probe.Enabled = true
	if _, err := ComputeNextAutomationRun(probe, time.Now()); err != nil {
		return domain.AutomationRule{}, err
	}
	nextRun, err := ComputeNextAutomationRun(rule, time.Now())
	if err != nil {
		return domain.AutomationRule{}, err
	}
	rule.NextRunAt = nextRun
	if err := s.store.SaveAutomation(ctx, rule); err != nil {
		return domain.AutomationRule{}, err
	}
	s.InvalidateAutomationsCache()
	s.pruneAutomationRunsForRule(ctx, rule)
	s.emit("automation:changed", nil)
	return rule, nil
}

func (s *Scheduler) DeleteAutomation(ctx context.Context, id string) error {
	taskIDs, err := s.store.DeleteAutomation(ctx, id)
	if err != nil {
		return err
	}
	autoRuleLaunchMu.Delete(strings.TrimSpace(id))
	s.InvalidateAutomationsCache()
	if len(taskIDs) > 0 && s.cleanupPrunedAutoTasks(ctx, taskIDs) {
		s.refreshTrayBadge(ctx)
		s.emit("state:changed", nil)
	}
	s.emit("automation:changed", nil)
	return nil
}

func (s *Scheduler) ToggleAutomation(ctx context.Context, id string, enabled bool) (domain.AutomationRule, error) {
	rule, err := s.store.GetAutomation(ctx, id)
	if err != nil || rule == nil {
		return domain.AutomationRule{}, errors.New("自动化规则不存在")
	}
	rule.Enabled = enabled
	nextRun, err := ComputeNextAutomationRun(*rule, time.Now())
	if err != nil {
		return domain.AutomationRule{}, err
	}
	rule.NextRunAt = nextRun
	if err := s.store.SaveAutomation(ctx, *rule); err != nil {
		return domain.AutomationRule{}, err
	}
	s.InvalidateAutomationsCache()
	s.emit("automation:changed", nil)
	return *rule, nil
}

type autoRuleLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	// autoRuleLaunchMu is retained solely for backward-compatible legacy test hooks (getAutoRuleMutex).
	// Production locking uses the ref-counted autoRuleLocks table below, which never leaks entries,
	// eliminates mutex deletion races, and isolates distinct Scheduler instances.
	autoRuleLaunchMu sync.Map

	autoRuleLocksMu sync.Mutex
	autoRuleLocks   = make(map[string]*autoRuleLockEntry)
)

func getAutoRuleMutex(automationID string) *sync.Mutex {
	v, _ := autoRuleLaunchMu.LoadOrStore(strings.TrimSpace(automationID), &sync.Mutex{})
	return v.(*sync.Mutex)
}

func (s *Scheduler) autoRuleLockKey(automationID string) string {
	id := strings.TrimSpace(automationID)
	if s == nil {
		return id
	}
	return fmt.Sprintf("%p:%s", s, id)
}

// acquireAutoRuleLock serializes launch/advance critical sections for a single (Scheduler, automationID)
// using a reference-counted lock table so map entries are reclaimed automatically once refs reaches 0.
func (s *Scheduler) acquireAutoRuleLock(automationID string) func() {
	id := strings.TrimSpace(automationID)
	var legacyMu *sync.Mutex
	if v, ok := autoRuleLaunchMu.Load(id); ok {
		if m, ok := v.(*sync.Mutex); ok {
			legacyMu = m
			legacyMu.Lock()
		}
	}

	key := s.autoRuleLockKey(id)
	autoRuleLocksMu.Lock()
	entry := autoRuleLocks[key]
	if entry == nil {
		entry = &autoRuleLockEntry{}
		autoRuleLocks[key] = entry
	}
	entry.refs++
	autoRuleLocksMu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			autoRuleLocksMu.Lock()
			entry.refs--
			if entry.refs == 0 && autoRuleLocks[key] == entry {
				delete(autoRuleLocks, key)
			}
			autoRuleLocksMu.Unlock()
			if legacyMu != nil {
				legacyMu.Unlock()
			}
		})
	}
}

// RunAutomationNow creates a real StarHelm task from the rule, dispatches it to the configured agent/model,
// and records a live AutomationRun that automatically triggers callbacks once the task completes or fails.
func (s *Scheduler) RunAutomationNow(ctx context.Context, automationID, triggerReason, eventContext string) (domain.AutomationRun, error) {
	unlock := s.acquireAutoRuleLock(automationID)
	defer unlock()

	rule, err := s.store.GetAutomation(ctx, automationID)
	if err != nil || rule == nil {
		return domain.AutomationRun{}, errors.New("自动化规则不存在")
	}
	if triggerReason == "" {
		triggerReason = "manual"
	}
	if triggerReason != "manual" && rule.SkipIfRunning && s.isAutomationCurrentlyRunning(ctx, *rule) {
		return domain.AutomationRun{}, errors.New("规则正在执行中，已跳过本次重复触发")
	}
	nowLocal := time.Now()
	now := nowLocal.UTC()
	runID := "arun_" + uuid.NewString()[:8]
	selfHostID := s.syncSelfHostID()
	effectiveRepoPath := s.resolveLocalRepoPath(ctx, rule.RepoPath, rule.RepoCanonicalID)
	promptRule := *rule
	promptRule.RepoPath = effectiveRepoPath

	promptText := expandAutomationPromptVars(rule.Prompt, promptRule, nowLocal)
	if strings.TrimSpace(eventContext) != "" {
		promptText = promptText + "\n\n【触发事件上下文】\n" + strings.TrimSpace(eventContext)
	}
	taskTitle := fmt.Sprintf("[自动] %s", expandAutomationPromptVars(rule.Name, promptRule, nowLocal))

	taskID := "auto_tsk_" + uuid.NewString()[:8]
	t := domain.Task{
		ID:          taskID,
		ExternalID:  taskID,
		Source:      domain.SourceLocal,
		SourceLabel: "自动化",
		Title:       taskTitle,
		Description: promptText,
		Tags:        []string{"自动化", rule.ID},
		RepoPath:    effectiveRepoPath,
		IsCodeTask:  rule.IsCodeTask,
		Status:      domain.StatusInbox,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.store.SaveTask(ctx, t); err != nil {
		fin := time.Now().UTC()
		failedRun := domain.AutomationRun{
			ID:             runID,
			AutomationID:   rule.ID,
			AutomationName: rule.Name,
			HostID:         selfHostID,
			TriggerReason:  triggerReason,
			Status:         "failed",
			StartedAt:      now,
			FinishedAt:     &fin,
			DurationSec:    max(0, int(fin.Sub(now).Seconds())),
			Error:          "创建自动化任务失败：" + err.Error(),
		}
		_ = s.store.SaveAutomationRun(ctx, failedRun)
		rule.LastRunAt = &now
		rule.RunCount++
		if triggerReason != "manual" && (rule.NextRunAt == nil || !rule.NextRunAt.After(now)) {
			if nextRun, nErr := ComputeNextAutomationRun(*rule, now); nErr == nil {
				rule.NextRunAt = nextRun
			}
		}
		_ = s.store.SaveAutomation(ctx, *rule)
		s.syncAutomationLastStatus(ctx, rule.ID)
		s.pruneAutomationRunsForRule(ctx, *rule)
		ruleCopy := *rule
		unlock()
		failedRun.CallbackResults = s.executeAutomationCallbacks(ctx, ruleCopy, failedRun)
		_ = s.store.SaveAutomationRun(ctx, failedRun)
		s.emit("automation:changed", nil)
		return failedRun, err
	}

	run := domain.AutomationRun{
		ID:             runID,
		AutomationID:   rule.ID,
		AutomationName: rule.Name,
		HostID:         selfHostID,
		TriggerReason:  triggerReason,
		TaskID:         taskID,
		Status:         "running",
		StartedAt:      now,
	}
	_ = s.store.SaveAutomationRun(ctx, run)

	rule.LastRunAt = &now
	rule.LastStatus = "running"
	rule.RunCount++
	if triggerReason != "manual" && (rule.NextRunAt == nil || !rule.NextRunAt.After(now)) {
		if nextRun, nErr := ComputeNextAutomationRun(*rule, now); nErr == nil {
			rule.NextRunAt = nextRun
		}
	}
	_ = s.store.SaveAutomation(ctx, *rule)
	unlock()

	_, dispErr := s.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:         []string{taskID},
		StationID:       rule.StationID,
		Strategy:        "single",
		RepoPath:        effectiveRepoPath,
		RepoCanonicalID: strings.TrimSpace(rule.RepoCanonicalID),
		IsCodeTask:      rule.IsCodeTask,
		PermissionMode:  rule.PermissionMode,
		Model:           strings.TrimSpace(rule.Model),
		Effort:          strings.TrimSpace(rule.Effort),
		Sandbox:         strings.TrimSpace(rule.Sandbox),
		SubAgent:        strings.TrimSpace(rule.SubAgent),
		ExtraNotes:      "",
	})
	if dispErr != nil {
		fin := time.Now().UTC()
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			recordTerminalTransition(cur, domain.StatusFailed, fin)
			cur.Phase = "自动化派发失败"
			cur.LastError = dispErr.Error()
			return true, nil
		})
		run.Status = "failed"
		run.FinishedAt = &fin
		run.DurationSec = max(0, int(fin.Sub(run.StartedAt).Seconds()))
		run.Error = dispErr.Error()
		_ = s.store.SaveAutomationRun(ctx, run)
		run.CallbackResults = s.executeAutomationCallbacks(ctx, *rule, run)
		_ = s.store.SaveAutomationRun(ctx, run)
		s.syncAutomationLastStatus(ctx, rule.ID)
		if freshRule, rErr := s.store.GetAutomation(ctx, rule.ID); rErr == nil && freshRule != nil {
			s.pruneAutomationRunsForRule(ctx, *freshRule)
		}
		s.emit("automation:changed", nil)
		s.emit("state:changed", nil)
		return run, dispErr
	}

	s.emit("automation:changed", nil)
	s.emit("state:changed", nil)
	return run, nil
}

// InvalidateAutomationsCache forces the next tickAutomations pass to reload rules from SQLite.
func (s *Scheduler) InvalidateAutomationsCache() {
	if s == nil {
		return
	}
	s.automationsGen.Add(1)
	s.automationsDirty.Store(true)
	s.nextAutomationUnix.Store(0)
}

// tickAutomations evaluates all enabled time-based automation rules every 5 seconds in RunBackgroundLoops.
func (s *Scheduler) tickAutomations(ctx context.Context, now time.Time) {
	if s.quitting.Load() || ctx.Err() != nil {
		return
	}
	nowUTC := now.UTC()
	nowUnix := nowUTC.Unix()
	storeGen := s.store.AutomationCacheGen()
	if !s.automationsDirty.Load() && s.automationsStoreGen.Load() == storeGen {
		next := s.nextAutomationUnix.Load()
		if next == -1 || (next > 0 && nowUnix < next) {
			return
		}
	}
	gen := s.automationsGen.Load()
	expectedStoreGen := storeGen
	rules, err := s.store.ListAutomations(ctx)
	if err != nil {
		return
	}
	if len(rules) == 0 {
		if s.automationsGen.Load() == gen && s.store.AutomationCacheGen() == expectedStoreGen {
			s.automationsStoreGen.Store(expectedStoreGen)
			s.nextAutomationUnix.Store(-1)
			s.automationsDirty.Store(false)
		}
		return
	}
	// Periodically enforce retention (every 30 minutes) even for idle rules
	prevSweep := s.lastAutoRetentionSweepUnix.Load()
	if nowUnix-prevSweep >= 1800 && s.lastAutoRetentionSweepUnix.CompareAndSwap(prevSweep, nowUnix) {
		prunedAny := false
		for _, r := range rules {
			if s.pruneAutomationRunsForRule(ctx, r) > 0 {
				prunedAny = true
			}
		}
		if prunedAny {
			s.emit("automation:changed", nil)
		}
	}
	var earliestNext int64
	hasRetention := len(rules) > 0
	hadDeferredDueRule := false
	for _, rule := range rules {
		if !rule.Enabled || rule.NextRunAt == nil || rule.NextRunAt.IsZero() {
			continue
		}
		if nowUTC.Before(*rule.NextRunAt) {
			if ts := rule.NextRunAt.UTC().Unix(); earliestNext == 0 || ts < earliestNext {
				earliestNext = ts
			}
			continue
		}
		ruleSyncKey := store.ComputeAutomationSyncKey(rule)
		slotKey := rule.NextRunAt.UTC().Truncate(time.Minute).Format(time.RFC3339)
		slotWBKey := "auto_slot:" + ruleSyncKey + ":" + slotKey
		// Check synced writeback ledger BEFORE acquiring lease so a host waking from sleep >2min later never re-runs an old slot.
		if has, _ := s.store.HasWritebackKey(ctx, slotWBKey); has {
			unlockRule := s.acquireAutoRuleLock(rule.ID)
			fresh, fErr := s.store.GetAutomation(ctx, rule.ID)
			if fErr != nil {
				unlockRule()
				hadDeferredDueRule = true
				continue
			}
			if fresh == nil || !fresh.Enabled || fresh.NextRunAt == nil || fresh.NextRunAt.IsZero() {
				unlockRule()
				continue
			}
			if nowUTC.Before(*fresh.NextRunAt) {
				if ts := fresh.NextRunAt.UTC().Unix(); earliestNext == 0 || ts < earliestNext {
					earliestNext = ts
				}
				unlockRule()
				continue
			}
			if nextRun, nErr := ComputeNextAutomationRun(*fresh, nowUTC); nErr == nil {
				fresh.NextRunAt = nextRun
				if s.store.SaveAutomation(ctx, *fresh) == nil {
					expectedStoreGen++
					if nextRun != nil && !nextRun.IsZero() {
						if ts := nextRun.UTC().Unix(); earliestNext == 0 || ts < earliestNext {
							earliestNext = ts
						}
					}
				} else {
					hadDeferredDueRule = true
				}
			} else {
				hadDeferredDueRule = true
			}
			unlockRule()
			continue
		}
		workKey := fmt.Sprintf("auto:%s:%s", ruleSyncKey, slotKey)
		if coord := s.activeSyncCoord(); coord != nil {
			if s.isTargetedToOtherHost(rule.RunOnHostID) {
				continue
			}
			if strings.TrimSpace(rule.RunOnHostID) == "" {
				if s.shouldDeferAutoExecForWork(ctx, workKey) {
					hadDeferredDueRule = true
					continue
				}
			}
			leaseName := workKey
			_, won, lErr := coord.AcquireLease(ctx, leaseName, rule.ID, 2*time.Minute)
			if !won || lErr != nil {
				hadDeferredDueRule = true
				continue
			}
		}
		// Advance NextRunAt under per-rule mutex on a fresh copy before async launch so concurrent edits
		// are never clobbered and unpersisted updates never fall through to launch RunAutomationNow.
		unlockRule := s.acquireAutoRuleLock(rule.ID)
		fresh, fErr := s.store.GetAutomation(ctx, rule.ID)
		if fErr != nil {
			unlockRule()
			hadDeferredDueRule = true
			continue
		}
		if fresh == nil || !fresh.Enabled || fresh.NextRunAt == nil || fresh.NextRunAt.IsZero() {
			unlockRule()
			continue
		}
		if nowUTC.Before(*fresh.NextRunAt) {
			if ts := fresh.NextRunAt.UTC().Unix(); earliestNext == 0 || ts < earliestNext {
				earliestNext = ts
			}
			unlockRule()
			continue
		}
		if coord := s.activeSyncCoord(); coord != nil {
			if s.isTargetedToOtherHost(fresh.RunOnHostID) {
				unlockRule()
				continue
			}
			if strings.TrimSpace(fresh.RunOnHostID) == "" {
				if s.shouldDeferAutoExecForWork(ctx, workKey) {
					unlockRule()
					hadDeferredDueRule = true
					continue
				}
			}
		}
		nextRun, nErr := ComputeNextAutomationRun(*fresh, nowUTC)
		if nErr != nil {
			unlockRule()
			hadDeferredDueRule = true
			continue
		}
		fresh.NextRunAt = nextRun
		if err := s.store.SaveAutomation(ctx, *fresh); err != nil {
			unlockRule()
			hadDeferredDueRule = true
			continue
		}
		expectedStoreGen++
		if nextRun != nil && !nextRun.IsZero() {
			if ts := nextRun.UTC().Unix(); earliestNext == 0 || ts < earliestNext {
				earliestNext = ts
			}
		}
		skipRunning := fresh.SkipIfRunning && s.isAutomationCurrentlyRunning(ctx, *fresh)
		rCopy := *fresh
		unlockRule()

		if skipRunning {
			continue
		}
		_ = s.store.RecordWritebackSuccess(ctx, slotWBKey, rCopy.ID, domain.SourceLocal, rCopy.ID, slotKey)
		go func() {
			rCtx, rCancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer rCancel()
			_, _ = s.RunAutomationNow(rCtx, rCopy.ID, rCopy.Trigger.Kind, "")
		}()
	}
	if !hadDeferredDueRule && s.automationsGen.Load() == gen && s.store.AutomationCacheGen() == expectedStoreGen {
		if hasRetention {
			nextSweepAt := s.lastAutoRetentionSweepUnix.Load() + 1800
			if nextSweepAt <= nowUnix {
				nextSweepAt = nowUnix + 1800
			}
			if earliestNext == 0 || nextSweepAt < earliestNext {
				earliestNext = nextSweepAt
			}
		}
		if earliestNext == 0 {
			s.nextAutomationUnix.Store(-1)
		} else {
			s.nextAutomationUnix.Store(earliestNext)
		}
		s.automationsStoreGen.Store(expectedStoreGen)
		s.automationsDirty.Store(false)
	} else if hadDeferredDueRule {
		s.nextAutomationUnix.Store(0)
	}
}

// expandAutomationPromptVars renders dynamic placeholders ({{date}}, {{time}}, {{weekday}}, {{week_range}}, {{repo}}, {{repo_path}}, {{rule_name}})
// using the caller's wall-clock timezone so scheduled prompts always carry fresh dates and context.
func expandAutomationPromptVars(raw string, rule domain.AutomationRule, now time.Time) string {
	if !strings.Contains(raw, "{{") {
		return raw
	}
	if now.IsZero() {
		now = time.Now()
	}
	weekdays := [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	offsetToMon := (int(now.Weekday()) + 6) % 7
	mon := now.AddDate(0, 0, -offsetToMon)
	sun := mon.AddDate(0, 0, 6)
	weekRange := mon.Format("2006-01-02") + " ~ " + sun.Format("2006-01-02")

	repoPath := strings.TrimSpace(rule.RepoPath)
	repoName := "未指定仓库"
	if repoPath != "" {
		clean := strings.TrimRight(strings.ReplaceAll(repoPath, "\\", "/"), "/")
		if idx := strings.LastIndex(clean, "/"); idx >= 0 && idx+1 < len(clean) {
			repoName = clean[idx+1:]
		} else if clean != "" {
			repoName = clean
		}
	}

	repl := strings.NewReplacer(
		"{{date}}", now.Format("2006-01-02"),
		"{{time}}", now.Format("15:04"),
		"{{weekday}}", weekdays[int(now.Weekday())],
		"{{week_range}}", weekRange,
		"{{repo}}", repoName,
		"{{repo_path}}", repoPath,
		"{{rule_name}}", strings.TrimSpace(rule.Name),
	)
	return repl.Replace(raw)
}

func (s *Scheduler) isAutomationCurrentlyRunning(ctx context.Context, rule domain.AutomationRule) bool {
	if !strings.EqualFold(strings.TrimSpace(rule.LastStatus), "running") {
		return false
	}
	runs, err := s.store.ListAutomationRuns(ctx, rule.ID, 1)
	if err != nil || len(runs) == 0 {
		return false
	}
	latest := runs[0]
	return s.isAutomationRunTaskActive(ctx, latest)
}

// onTaskTerminalForAutomation closes the automation execution loop when a task finishes (completed/failed):
// updates the AutomationRun, fires configured callbacks (Webhook/DingTalk/Notify/Follow-up task),
// and triggers any event-based automations subscribed to task_completed / task_failed.
// SetRemoteAutomationTriggerFn registers a callback to forward event-triggered automations
// pinned to a remote host (rule.RunOnHostID) via peer.runAutomationNow.
func (s *Scheduler) SetRemoteAutomationTriggerFn(fn func(ctx context.Context, targetHostID, ruleID, syncKey, reason string) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.remoteAutomationTriggerFn = fn
	s.mu.Unlock()
}

func (s *Scheduler) onTaskTerminalForAutomation(ctx context.Context, taskID, finalStatus, summary, errMsg string) {
	if strings.TrimSpace(taskID) == "" || s.quitting.Load() {
		return
	}
	if store.WriteOriginFromContext(ctx) == store.OriginRemoteSync {
		return
	}
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()

		// 1. Complete any AutomationRun that owns this taskID and fire its callbacks
		if run, err := s.store.GetAutomationRunByTask(bgCtx, taskID); err == nil && run != nil && run.Status == "running" {
			fin := time.Now().UTC()
			run.Status = finalStatus
			run.FinishedAt = &fin
			run.DurationSec = max(0, int(fin.Sub(run.StartedAt).Seconds()))
			run.Summary = strings.TrimSpace(summary)
			run.Error = strings.TrimSpace(errMsg)
			// Persist terminal status immediately so slow callbacks can never leave a run stuck as "running"
			_ = s.store.SaveAutomationRun(bgCtx, *run)
			// Sync safe non-executable output files referenced in the run report via Sync Space encrypted blobs
			// so other desktop hosts and mobile devices can open them seamlessly even when this host goes offline.
			if run.Summary != "" {
				s.syncSummaryReferencedOutputFiles(bgCtx, taskID, run.Summary)
			}

			if rule, rErr := s.store.GetAutomation(bgCtx, run.AutomationID); rErr == nil && rule != nil {
				run.CallbackResults = s.executeAutomationCallbacks(bgCtx, *rule, *run)
				persistCtx, persistCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = s.store.SaveAutomationRun(persistCtx, *run)
				// Re-fetch rule before writing LastStatus so user edits/toggles during callback I/O are never clobbered
				// and overlapping active runs keep LastStatus = "running".
				if freshRule, fErr := s.store.GetAutomation(persistCtx, rule.ID); fErr == nil && freshRule != nil {
					stillRunning := false
					if latestRuns, lrErr := s.store.ListAutomationRuns(persistCtx, rule.ID, 5); lrErr == nil {
						for _, lr := range latestRuns {
							if lr.ID != run.ID && s.isAutomationRunTaskActive(persistCtx, lr) {
								stillRunning = true
								break
							}
						}
					}
					if stillRunning {
						freshRule.LastStatus = "running"
					} else {
						freshRule.LastStatus = finalStatus
					}
					_ = s.store.SaveAutomation(persistCtx, *freshRule)
				}
				if finalStatus == "completed" && rule.AutoAccept {
					_, _ = s.ReviewAccept(persistCtx, taskID, false, "自动化规则执行完成并自动归档验收")
				}
				s.pruneAutomationRunsForRule(persistCtx, *rule)
				persistCancel()
			}
			s.emit("automation:changed", nil)
		}

		// 2. Evaluate event-triggered automations (skip tasks created by automations to prevent infinite recursion!)
		if strings.HasPrefix(taskID, "auto_tsk_") {
			return
		}
		eventName := "task_completed"
		if finalStatus == "failed" {
			eventName = "task_failed"
		}
		rules, err := s.store.ListAutomations(bgCtx)
		if err != nil {
			return
		}
		taskObj, _ := s.store.GetTask(bgCtx, taskID)
		if taskObj != nil && s.isOwnedByOtherHost(taskObj.OwnerHostID) {
			return
		}
		taskTitle := taskID
		taskKey := taskID
		if taskObj != nil {
			taskTitle = taskObj.Title
			taskKey = store.ComputeTaskSyncKey(*taskObj)
		}
		coord := s.activeSyncCoord()
		for _, rule := range rules {
			if !rule.Enabled || strings.ToLower(strings.TrimSpace(rule.Trigger.Kind)) != "event" {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(rule.Trigger.EventKind), eventName) {
				continue
			}
			ruleSyncKey := store.ComputeAutomationSyncKey(rule)
			wbKey := fmt.Sprintf("auto_event:%s:%s:%s", ruleSyncKey, taskKey, eventName)
			remoteTarget := ""
			pinnedRemote := false
			if coord != nil && s.isTargetedToOtherHost(rule.RunOnHostID) {
				remoteTarget = strings.TrimSpace(rule.RunOnHostID)
				pinnedRemote = true
			} else if coord != nil && strings.TrimSpace(rule.RunOnHostID) == "" {
				if polHost, deferExec := shouldDeferAutoExecution(bgCtx, coord, "auto_ev:"+ruleSyncKey+":"+taskKey+":"+eventName); deferExec && strings.TrimSpace(polHost) != "" {
					remoteTarget = strings.TrimSpace(polHost)
				}
			}
			if remoteTarget != "" {
				s.mu.Lock()
				remoteFn := s.remoteAutomationTriggerFn
				s.mu.Unlock()
				if remoteFn == nil {
					if pinnedRemote {
						continue
					}
				} else {
					if has, _ := s.store.HasWritebackKey(bgCtx, wbKey); has {
						continue
					}
					releaseEv, won := s.acquireShortSyncLease(bgCtx, "auto_ev:"+ruleSyncKey+":"+taskKey+":"+eventName, 30*time.Second)
					if !won {
						continue
					}
					if has, _ := s.store.HasWritebackKey(bgCtx, wbKey); has {
						releaseEv()
						continue
					}
					evCtx := fmt.Sprintf("事件：%s\n关联任务：%s (%s)\n结果摘要：%s\n错误信息：%s", eventName, taskTitle, taskID, summary, errMsg)
					if rErr := remoteFn(bgCtx, remoteTarget, rule.ID, ruleSyncKey, "event:"+eventName+"\n"+evCtx); rErr == nil {
						_ = s.store.RecordWritebackSuccess(bgCtx, wbKey, taskID, domain.SourceLocal, rule.ID, eventName)
						releaseEv()
						continue
					} else if pinnedRemote {
						if !isBenignAutomationSkipErr(rErr) {
							now := time.Now().UTC()
							failedRun := domain.AutomationRun{
								ID:             "arun_" + uuid.NewString()[:8],
								AutomationID:   rule.ID,
								AutomationName: rule.Name,
								HostID:         s.syncSelfHostID(),
								TriggerReason:  "event:" + eventName,
								Status:         "failed",
								StartedAt:      now,
								FinishedAt:     &now,
								DurationSec:    0,
								Error:          "目标主机离线或触发失败: " + rErr.Error(),
							}
							_ = s.store.SaveAutomationRun(bgCtx, failedRun)
							if freshRule, fErr := s.store.GetAutomation(bgCtx, rule.ID); fErr == nil && freshRule != nil {
								freshRule.LastRunAt = &now
								freshRule.LastStatus = "failed"
								_ = s.store.SaveAutomation(bgCtx, *freshRule)
								s.pruneAutomationRunsForRule(bgCtx, *freshRule)
							}
							s.emit("automation:changed", nil)
							s.notifyWithSound(bgCtx, "星舵 · 跨主机自动化触发失败", fmt.Sprintf("规则「%s」触发失败：%s", rule.Name, rErr.Error()), "attention")
						}
						releaseEv()
						continue
					} else if isBenignAutomationSkipErr(rErr) {
						releaseEv()
						continue
					}
					// Policy-selected remote host failed/unreachable: release lease and fall back cleanly to local execution.
					releaseEv()
				}
			}
			if rule.SkipIfRunning && s.isAutomationCurrentlyRunning(bgCtx, rule) {
				continue
			}
			if has, _ := s.store.HasWritebackKey(bgCtx, wbKey); has {
				continue
			}
			releaseEv, won := s.acquireShortSyncLease(bgCtx, "auto_ev:"+ruleSyncKey+":"+taskKey+":"+eventName, 30*time.Second)
			if !won {
				continue
			}
			if has, _ := s.store.HasWritebackKey(bgCtx, wbKey); has {
				releaseEv()
				continue
			}
			evCtx := fmt.Sprintf("事件：%s\n关联任务：%s (%s)\n结果摘要：%s\n错误信息：%s", eventName, taskTitle, taskID, summary, errMsg)
			if _, rErr := s.RunAutomationNow(bgCtx, rule.ID, "event:"+eventName, evCtx); rErr == nil {
				_ = s.store.RecordWritebackSuccess(bgCtx, wbKey, taskID, domain.SourceLocal, rule.ID, eventName)
			}
			releaseEv()
		}
	}()
}

func isBenignAutomationSkipErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(msg, "已跳过") ||
		strings.Contains(msg, "正在执行中") ||
		strings.Contains(msg, "skipifrunning") ||
		strings.Contains(msg, "already running")
}

// TestAutomationCallback executes a single callback immediately with a test payload for user verification.
func (s *Scheduler) TestAutomationCallback(ctx context.Context, cb domain.AutomationCallback) domain.AutomationCallbackResult {
	now := time.Now().UTC()
	sampleRule := domain.AutomationRule{
		ID:   "auto_test",
		Name: "回调连通性测试",
	}
	sampleRun := domain.AutomationRun{
		ID:             "arun_test",
		AutomationID:   "auto_test",
		AutomationName: "回调连通性测试",
		TriggerReason:  "manual_test",
		Status:         "completed",
		StartedAt:      now,
		FinishedAt:     &now,
		DurationSec:    1,
		Summary:        "这是一条来自星舵（StarHelm）自动化面板的回调测试消息。",
	}
	cb.Enabled = true
	cb.OnStatus = "all"
	results := s.executeAutomationCallbacks(ctx, sampleRule, sampleRun, cb)
	if len(results) > 0 {
		return results[0]
	}
	return domain.AutomationCallbackResult{
		CallbackID: cb.ID,
		Kind:       cb.Kind,
		Success:    false,
		Detail:     "未匹配到可执行回调",
		SentAt:     time.Now().UTC(),
	}
}

func (s *Scheduler) executeAutomationCallbacks(ctx context.Context, rule domain.AutomationRule, run domain.AutomationRun, override ...domain.AutomationCallback) []domain.AutomationCallbackResult {
	cbs := rule.Callbacks
	if len(override) > 0 {
		cbs = override
	}
	if len(cbs) == 0 {
		return nil
	}
	if len(override) == 0 && store.WriteOriginFromContext(ctx) == store.OriginRemoteSync {
		return nil
	}
	isEventDriven := len(override) == 0 && strings.HasPrefix(strings.ToLower(strings.TrimSpace(run.TriggerReason)), "event:")
	coord := s.activeSyncCoord()
	ruleSyncKey := store.ComputeAutomationSyncKey(rule)
	results := make([]domain.AutomationCallbackResult, 0, len(cbs))
	for _, cb := range cbs {
		if !cb.Enabled {
			continue
		}
		onSt := strings.ToLower(strings.TrimSpace(cb.OnStatus))
		if onSt != "" && onSt != "all" && onSt != strings.ToLower(run.Status) {
			continue
		}
		cbWBKey := ""
		if isEventDriven && coord != nil {
			evKey := fmt.Sprintf("%s:%s:%s", run.TriggerReason, run.ID, cb.ID)
			cbWBKey = fmt.Sprintf("auto_event:%s:%s", ruleSyncKey, evKey)
			if has, _ := s.store.HasWritebackKey(ctx, cbWBKey); has {
				continue
			}
		}
		res := domain.AutomationCallbackResult{
			CallbackID: cb.ID,
			Kind:       cb.Kind,
			SentAt:     time.Now().UTC(),
		}
		switch strings.ToLower(strings.TrimSpace(cb.Kind)) {
		case "webhook":
			code, detail, err := fireAutomationWebhook(ctx, cb, rule, run)
			res.StatusCode = code
			res.Detail = detail
			res.Success = err == nil
			if err != nil {
				res.Detail = err.Error()
			}
		case "dingtalk":
			target := strings.TrimSpace(cb.DingTalkTarget)
			mode := strings.TrimSpace(cb.DingTalkMode)
			if mode == "" {
				mode = "group"
			}
			body := fmt.Sprintf("【星舵自动化：%s】状态：%s（耗时 %ds）\n%s",
				rule.Name, run.Status, run.DurationSec, firstNonEmpty(run.Summary, run.Error, "执行已结束"))
			if target == "" {
				res.Detail = "未配置钉钉目标群聊或人员"
			} else {
				dtRes, err := s.SendDingTalkReply(ctx, domain.DingTalkReplyRequest{
					TaskID:     run.TaskID,
					TargetMode: mode,
					Target:     target,
					Content:    body,
				}, nil)
				if err != nil {
					res.Detail = err.Error()
				} else if !dtRes.Sent {
					res.Success = false
					res.Detail = "钉钉直发未送达（dws 不可用或未登录）：" + firstNonEmpty(dtRes.Message, "未发送")
				} else {
					res.Success = true
					res.Detail = firstNonEmpty(dtRes.Message, "已发送钉钉消息")
				}
			}
		case "notify":
			title := fmt.Sprintf("星舵自动化 · %s (%s)", rule.Name, run.Status)
			msg := firstNonEmpty(run.Summary, run.Error, "自动化执行已完成")
			if r := []rune(msg); len(r) > 140 {
				msg = string(r[:140]) + "…"
			}
			soundEv := "completed"
			if strings.EqualFold(strings.TrimSpace(run.Status), "failed") {
				soundEv = "attention"
			}
			s.notifyWithSound(ctx, title, msg, soundEv)
			res.Success = true
			res.Detail = "已推送桌面通知"
		case "create_task":
			ft := strings.TrimSpace(cb.FollowUpTitle)
			if ft == "" {
				ft = fmt.Sprintf("[自动化后续] %s", rule.Name)
			}
			fp := strings.TrimSpace(cb.FollowUpPrompt)
			desc := fp
			if run.Summary != "" {
				if desc != "" {
					desc += "\n\n"
				}
				desc += "【前置自动化产出】\n" + run.Summary
			}
			now := time.Now().UTC()
			newID := "loc_" + uuid.NewString()[:8]
			newT := domain.Task{
				ID:          newID,
				ExternalID:  newID,
				Source:      domain.SourceLocal,
				SourceLabel: "自动化后续",
				Title:       ft,
				Description: desc,
				RepoPath:    s.resolveLocalRepoPath(ctx, rule.RepoPath, rule.RepoCanonicalID),
				Status:      domain.StatusInbox,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			if err := s.store.SaveTask(ctx, newT); err != nil {
				res.Detail = err.Error()
			} else {
				res.Success = true
				res.Detail = "已创建后续待办：" + newT.ID
				s.emit("state:changed", nil)
			}
		default:
			res.Detail = "未知回调类型：" + cb.Kind
		}
		if res.Success && cbWBKey != "" {
			_ = s.store.RecordWritebackSuccess(ctx, cbWBKey, run.TaskID, domain.SourceLocal, rule.ID, cb.Kind)
		}
		results = append(results, res)
	}
	return results
}

var errBlockedWebhookTarget = errors.New("Webhook 目标地址被安全策略拦截（禁止访问链路本地、云元数据、组播或未指定地址）")

var blockedWebhookPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

func isBlockedWebhookAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
		return true
	}
	for _, pfx := range blockedWebhookPrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func isBlockedWebhookIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedWebhookAddr(addr)
}

func validateWebhookURL(raw string) (*url.URL, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return nil, errors.New("Webhook URL 必须以 http:// 或 https:// 开头")
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed == nil {
		return nil, fmt.Errorf("Webhook URL 格式无效：%w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("Webhook URL 必须以 http:// 或 https:// 开头")
	}
	host := strings.TrimSpace(parsed.Hostname())
	if strings.TrimSpace(parsed.Host) == "" || host == "" {
		return nil, errors.New("Webhook URL 缺少有效主机地址")
	}
	if addr, err := netip.ParseAddr(host); err == nil && isBlockedWebhookAddr(addr) {
		return nil, errBlockedWebhookTarget
	}
	return parsed, nil
}

func webhookSafeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, addr string, _ syscall.RawConn) error {
			h, _, sErr := net.SplitHostPort(addr)
			if sErr != nil {
				return sErr
			}
			parsed, pErr := netip.ParseAddr(h)
			if pErr != nil || isBlockedWebhookAddr(parsed) {
				return errBlockedWebhookTarget
			}
			return nil
		},
	}
	if addr, pErr := netip.ParseAddr(host); pErr == nil {
		if isBlockedWebhookAddr(addr) {
			return nil, errBlockedWebhookTarget
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("无法解析 Webhook 主机地址：%s", host)
	}
	for _, ipAddr := range ips {
		if isBlockedWebhookIP(ipAddr.IP) {
			return nil, errBlockedWebhookTarget
		}
	}
	var lastErr error
	for _, ipAddr := range ips {
		targetHost := ipAddr.IP.String()
		if ipAddr.Zone != "" {
			targetHost += "%" + ipAddr.Zone
		}
		conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(targetHost, port))
		if dErr == nil {
			return conn, nil
		}
		lastErr = dErr
	}
	return nil, lastErr
}

func fireAutomationWebhook(ctx context.Context, cb domain.AutomationCallback, rule domain.AutomationRule, run domain.AutomationRun) (int, string, error) {
	parsedURL, err := validateWebhookURL(cb.URL)
	if err != nil {
		return 0, "", err
	}
	payload := map[string]any{
		"event":          "starhelm.automation." + run.Status,
		"automationId":   rule.ID,
		"automationName": rule.Name,
		"runId":          run.ID,
		"taskId":         run.TaskID,
		"triggerReason":  run.TriggerReason,
		"status":         run.Status,
		"durationSec":    run.DurationSec,
		"summary":        run.Summary,
		"error":          run.Error,
		"timestamp":      time.Now().UTC().Format(time.RFC3339),
	}
	rawBody, _ := json.Marshal(payload)
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, parsedURL.String(), bytes.NewReader(rawBody))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "StarHelm-Automation/1.0")
	for k, v := range cb.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
	if sec := strings.TrimSpace(cb.Secret); sec != "" {
		mac := hmac.New(sha256.New, []byte(sec))
		mac.Write(rawBody)
		req.Header.Set("X-StarHelm-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.DialContext = webhookSafeDialContext
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Timeout:   15 * time.Second,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	respSnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	snippet := strings.TrimSpace(string(respSnippet))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, snippet, fmt.Errorf("Webhook 拒绝跟随重定向 (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, snippet, fmt.Errorf("HTTP %d %s", resp.StatusCode, snippet)
	}
	if snippet == "" {
		snippet = fmt.Sprintf("HTTP %d OK", resp.StatusCode)
	}
	return resp.StatusCode, snippet, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

var (
	autoSummaryMdLinkRe    = regexp.MustCompile(`\[[^\]]{1,240}\]\((?:<([^<>\r\n]+)>|([^()\s\r\n]+))\)`)
	autoSummaryBacktickRe  = regexp.MustCompile("`([^`\r\n]{3,320})`")
	autoSummaryFileLineRe  = regexp.MustCompile(`(?:#L?\d+(?:-L?\d+)?|:\d+(?::\d+|-\d+)?)$`)
	autoSummaryBlockedExts = map[string]bool{
		".exe": true, ".bat": true, ".cmd": true, ".com": true, ".msi": true,
		".ps1": true, ".vbs": true, ".vbe": true, ".jse": true, ".wsf": true,
		".wsh": true, ".scr": true, ".pif": true, ".cpl": true, ".hta": true,
		".dll": true, ".sys": true, ".drv": true, ".app": true, ".dmg": true,
		".pkg": true, ".sh": true, ".command": true, ".so": true, ".dylib": true,
	}
)

func cleanSummaryOutputFilePath(raw string) string {
	p := strings.Trim(strings.TrimSpace(raw), "<>`'\" ")
	if p == "" {
		return ""
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "mailto:") {
		return ""
	}
	p = autoSummaryFileLineRe.ReplaceAllString(p, "")
	if strings.HasPrefix(strings.ToLower(p), "file://") {
		rest := p[len("file://"):]
		if strings.HasPrefix(rest, "//") {
			return ""
		}
		if strings.HasPrefix(rest, "/") {
			rest = strings.TrimPrefix(rest, "/")
			if runtime.GOOS != "windows" {
				rest = "/" + rest
			}
		} else if strings.HasPrefix(strings.ToLower(rest), "localhost/") {
			rest = rest[len("localhost/"):]
			if runtime.GOOS != "windows" {
				rest = "/" + rest
			}
		}
		if dec, err := url.PathUnescape(rest); err == nil {
			p = dec
		} else {
			p = rest
		}
	}
	p = autoSummaryFileLineRe.ReplaceAllString(p, "")
	p = strings.Trim(strings.TrimSpace(p), "<>`'\" ")
	if p == "" || strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		return ""
	}
	p = filepath.FromSlash(p)
	if !filepath.IsAbs(p) {
		return ""
	}
	return p
}

// extractSummaryOutputFilePaths collects deduplicated absolute local file paths referenced in
// Markdown links ([label](<file:///...>), [label](file:///...), [label](D:/...)) or backticks.
func extractSummaryOutputFilePaths(summary string) []string {
	if strings.TrimSpace(summary) == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	add := func(raw string) {
		p := cleanSummaryOutputFilePath(raw)
		if p == "" {
			return
		}
		ext := strings.ToLower(filepath.Ext(p))
		if ext == "" || autoSummaryBlockedExts[ext] {
			return
		}
		key := strings.ToLower(filepath.ToSlash(filepath.Clean(p)))
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, p)
	}
	for _, m := range autoSummaryMdLinkRe.FindAllStringSubmatch(summary, -1) {
		if len(m) >= 3 {
			if m[1] != "" {
				add(m[1])
			} else if m[2] != "" {
				add(m[2])
			}
		}
	}
	for _, m := range autoSummaryBacktickRe.FindAllStringSubmatch(summary, -1) {
		if len(m) >= 2 {
			add(m[1])
		}
	}
	return out
}

// syncSummaryReferencedOutputFiles uploads safe non-executable output files referenced in an automation
// run summary to Sync Space encrypted blob storage and records CRDT-synced TaskAttachment rows on taskID
// so every paired desktop/mobile client can open them even when the executing host later goes offline.
func (s *Scheduler) syncSummaryReferencedOutputFiles(ctx context.Context, taskID, summary string) int {
	taskID = strings.TrimSpace(taskID)
	if s == nil || s.store == nil || taskID == "" || strings.TrimSpace(summary) == "" {
		return 0
	}
	paths := extractSummaryOutputFilePaths(summary)
	if len(paths) == 0 {
		return 0
	}
	const (
		maxFilesPerRun  = 8
		maxBytesPerFile = 10 * 1024 * 1024
	)
	uploadFn := s.getBlobUploadFn()
	synced := 0
	for _, rawPath := range paths {
		if synced >= maxFilesPerRun || ctx.Err() != nil {
			break
		}
		absPath, err := filepath.Abs(rawPath)
		if err != nil || strings.HasPrefix(absPath, `\\`) {
			continue
		}
		fi, err := os.Stat(absPath)
		if err != nil || fi.IsDir() || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxBytesPerFile {
			continue
		}
		data, err := os.ReadFile(absPath)
		if err != nil || len(data) == 0 || int64(len(data)) > maxBytesPerFile {
			continue
		}
		sum := sha256.Sum256(data)
		blobSHA := hex.EncodeToString(sum[:])
		if uploadFn != nil {
			uCtx, uCancel := context.WithTimeout(ctx, 12*time.Second)
			_ = uploadFn(uCtx, blobSHA, data)
			uCancel()
		}
		pathKey := strings.ToLower(filepath.ToSlash(filepath.Clean(absPath)))
		idSum := sha256.Sum256([]byte(taskID + "|" + pathKey))
		attID := "out_" + hex.EncodeToString(idSum[:6])
		ext := strings.ToLower(filepath.Ext(absPath))
		mt := mime.TypeByExtension(ext)
		if mt == "" {
			switch ext {
			case ".html", ".htm":
				mt = "text/html"
			case ".md", ".markdown":
				mt = "text/markdown"
			default:
				mt = "application/octet-stream"
			}
		}
		att := domain.Attachment{
			ID:         attID,
			TaskID:     taskID,
			Name:       filepath.Base(absPath),
			StoredPath: absPath,
			SizeBytes:  int64(len(data)),
			MimeType:   mt,
			Delivered:  true,
			BlobSHA256: blobSHA,
			CreatedAt:  time.Now().UTC(),
		}
		if err := s.store.SaveAttachment(ctx, att); err == nil {
			synced++
		}
	}
	return synced
}
