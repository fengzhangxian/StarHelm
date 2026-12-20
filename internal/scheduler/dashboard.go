package scheduler

import (
	"context"
	"sort"
	"strings"
	"time"

	"starhelm/internal/domain"
)

// GetDashboardStats computes real-time task throughput, backlog, overdue count, source/station
// distribution, and daily trend points directly from SQLite in the host's local timezone.
// Results are cached by (stateVersion, days, localDate) so repeat dashboard opens do 0 SQLite queries.
func (s *Scheduler) GetDashboardStats(ctx context.Context, days int) (domain.DashboardStats, error) {
	normDays := days
	if normDays <= 0 {
		normDays = 7
	} else if normDays > 90 {
		normDays = 90
	}
	now := time.Now()
	localDate := now.Format("2006-01-02")
	ver := s.stateVersion.Load()
	storeSeq := s.store.MutationSeq()
	cacheGen := s.snapCacheGen.Load()
	if ver > 0 || storeSeq > 0 {
		s.dashCacheMu.Lock()
		c := s.dashCache
		s.dashCacheMu.Unlock()
		if c != nil && c.stateVersion == ver && c.storeSeq == storeSeq && c.cacheGen == cacheGen && c.days == normDays && c.localDate == localDate {
			if c.stats.RunningCount == 0 || now.Sub(c.cachedAt) < 15*time.Second {
				return c.stats, nil
			}
		}
	}
	stats, err := s.getDashboardStatsAt(ctx, normDays, now)
	if err != nil {
		return stats, err
	}
	if (ver > 0 || storeSeq > 0) && s.stateVersion.Load() == ver && s.store.MutationSeq() == storeSeq && s.snapCacheGen.Load() == cacheGen {
		s.dashCacheMu.Lock()
		s.dashCache = &dashboardCacheEntry{
			stateVersion: ver,
			storeSeq:     storeSeq,
			cacheGen:     cacheGen,
			days:         normDays,
			localDate:    localDate,
			cachedAt:     now,
			stats:        stats,
		}
		s.dashCacheMu.Unlock()
	}
	return stats, nil
}

func (s *Scheduler) getDashboardStatsAt(ctx context.Context, days int, now time.Time) (domain.DashboardStats, error) {
	if days <= 0 {
		days = 7
	} else if days > 90 {
		days = 90
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return domain.DashboardStats{}, err
	}

	loc := now.Location()
	nowLocal := now.In(loc)
	todayStart := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	todayEnd := todayStart.AddDate(0, 0, 1)
	yesterdayStart := todayStart.AddDate(0, 0, -1)
	rangeStart := todayStart.AddDate(0, 0, -(days - 1))

	daily := make([]domain.DashboardDailyPoint, days)
	dayIdx := make(map[string]int, days)
	for i := 0; i < days; i++ {
		d := rangeStart.AddDate(0, 0, i)
		key := d.Format("2006-01-02")
		daily[i] = domain.DashboardDailyPoint{
			Date:  key,
			Label: d.Format("01-02"),
		}
		dayIdx[key] = i
	}

	srcOrder := []struct {
		key   string
		label string
	}{
		{string(domain.SourceYunxiao), "云效"},
		{string(domain.SourceDida), "滴答清单"},
		{string(domain.SourceDingTalkDida), "钉钉消息"},
		{string(domain.SourceLocal), "本地任务"},
	}
	srcMap := make(map[string]*domain.DashboardSourceStat, len(srcOrder))
	for _, so := range srcOrder {
		srcMap[so.key] = &domain.DashboardSourceStat{Source: so.key, Label: so.label}
	}

	stationNames := map[domain.StationID]string{
		domain.StationOrca:            "Orca",
		domain.StationT3Code:          "T3 Code",
		domain.StationClaude:          "Claude Code",
		domain.StationAgy:             "Antigravity",
		domain.StationCodex:           "Codex",
		domain.StationCursor:          "Cursor",
		domain.StationDeepSeekHarness: "DeepSeek Harness",
	}
	stMap := map[domain.StationID]*domain.DashboardStationStat{}
	getStationStat := func(id domain.StationID, fallbackName string) *domain.DashboardStationStat {
		if st, ok := stMap[id]; ok {
			return st
		}
		name := strings.TrimSpace(fallbackName)
		if name == "" {
			name = stationNames[id]
		}
		if name == "" {
			name = string(id)
		}
		st := &domain.DashboardStationStat{StationID: string(id), StationName: name}
		stMap[id] = st
		return st
	}

	stats := domain.DashboardStats{
		Days:        days,
		GeneratedAt: nowLocal.Format("2006-01-02 15:04:05"),
	}

	weekStart := todayStart.AddDate(0, 0, -6)

	type doneRec struct {
		item domain.DashboardTaskItem
		ts   time.Time
	}
	type focusRec struct {
		item  domain.DashboardFocusItem
		score int
		ts    time.Time
	}
	var todayDoneRecs []doneRec
	var recentDoneRecs []doneRec
	var weeklyDoneRecs []doneRec
	var weeklyActiveRecs []doneRec
	var focusRecs []focusRec
	var rangeTimedCount int
	var inboxWaitTotalSec int64
	var inboxWaitCount int

	projMap := map[string]*domain.DashboardGroupStat{}
	reqMap := map[string]*domain.DashboardGroupStat{}
	bumpGroup := func(m map[string]*domain.DashboardGroupStat, key string, isOpen, isDone bool, sec int) {
		key = strings.TrimSpace(key)
		if key == "" {
			return
		}
		g, ok := m[key]
		if !ok {
			g = &domain.DashboardGroupStat{Name: key}
			m[key] = g
		}
		g.Total++
		if isOpen {
			g.Open++
		}
		if isDone {
			g.Completed++
		}
		g.ElapsedSec += sec
	}

	taskProjectLabel := func(t domain.Task) string {
		if s := strings.TrimSpace(t.SourceChannel); s != "" {
			return s
		}
		if s := strings.TrimSpace(t.RepoLabel); s != "" {
			return s
		}
		if s := strings.TrimSpace(t.SourceLabel); s != "" {
			return s
		}
		return "本地任务"
	}

	for _, t := range tasks {
		// Skip in-progress archived child rows belonging to an active merged batch so we don't double-count,
		// while preserving completed archived children in historical completion metrics.
		if t.Status == domain.StatusArchived && t.ParentBatchID != "" && t.CompletedAt == nil {
			continue
		}
		stats.TotalTasks++

		// Live elapsed seconds (including currently running tasks whose StartedAt is active)
		sec := t.ElapsedSec
		if sec < 0 {
			sec = 0
		}
		if t.Status == domain.StatusRunning && t.StartedAt != nil && !t.StartedAt.IsZero() {
			if delta := int(now.Sub(*t.StartedAt).Seconds()); delta > 0 {
				sec += delta
			}
		}

		// Determine effective created & completed timestamps in local timezone
		createdAt := t.CreatedAt
		if createdAt.IsZero() {
			createdAt = t.UpdatedAt
		}
		createdLocal := createdAt.In(loc)

		isDone := t.Status == domain.StatusDone || (t.Status == domain.StatusArchived && t.CompletedAt != nil)
		var completedLocal time.Time
		if isDone {
			if t.CompletedAt != nil && !t.CompletedAt.IsZero() {
				completedLocal = t.CompletedAt.In(loc)
			} else {
				completedLocal = t.UpdatedAt.In(loc)
			}
		}

		// Status counters
		switch t.Status {
		case domain.StatusInbox:
			stats.InboxCount++
			if !createdAt.IsZero() && now.After(createdAt) {
				inboxWaitTotalSec += int64(now.Sub(createdAt).Seconds())
				inboxWaitCount++
			}
		case domain.StatusRunning:
			stats.RunningCount++
		case domain.StatusQueued:
			stats.QueuedCount++
		case domain.StatusNeedsMe, domain.StatusPaused:
			stats.NeedsMeCount++
		case domain.StatusReview:
			stats.ReviewCount++
		case domain.StatusFailed:
			stats.FailedCount++
		}

		// Pending remote writeback count: excludes local tasks and pure native-dws DingTalk tasks;
		// for host-promoted tasks whose own host subtask already succeeded, avoid double-counting alongside failed children.
		hasRemoteOrigin := t.Source != domain.SourceLocal && !(t.Source == domain.SourceDingTalkDida && strings.TrimSpace(t.SourceProjectID) == "")
		hostAlreadyDone := false
		for _, ref := range t.Subtasks {
			if (ref.IsHost || strings.TrimSpace(ref.TaskID) == t.ID) && ref.Done {
				hostAlreadyDone = true
				break
			}
		}
		if hasRemoteOrigin && !hostAlreadyDone {
			if (t.Status == domain.StatusReview && t.WritebackStatus != domain.WritebackSucceeded) ||
				(t.Status == domain.StatusDone && (t.WritebackStatus == domain.WritebackPending || t.WritebackStatus == domain.WritebackFailed)) {
				stats.PendingWritebackCount++
			}
		}

		isOpen := !isDone && t.Status != domain.StatusCancelled && t.Status != domain.StatusArchived
		isOverdue := false
		isDueToday := false
		if isOpen {
			isOverdue = isTaskDueOverdue(t.DueAt, nowLocal, todayStart, loc)
			if isOverdue {
				stats.OverdueCount++
			} else {
				isDueToday = isTaskDueToday(t.DueAt, nowLocal, todayStart, todayEnd, loc)
			}
		}

		projName := taskProjectLabel(t)

		// Action Focus candidates (needs_me / review / overdue / due today / high-priority or pinned inbox)
		if isOpen {
			var cat, reason string
			score := 0
			switch {
			case t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused:
				cat, reason, score = "attention", "卡点待确认", 100
			case t.Status == domain.StatusReview:
				cat, reason, score = "attention", "待验收", 92
			case t.Status == domain.StatusFailed:
				cat, reason, score = "attention", "执行异常", 88
			case isOverdue:
				cat, reason, score = "due", "已逾期", 82
			case isDueToday:
				cat, reason, score = "due", "今日到期", 74
			case t.Status == domain.StatusInbox && (t.Priority >= 5 || t.Pinned):
				cat = "high_inbox"
				if t.Pinned {
					reason, score = "置顶待派发", 66
				} else {
					reason, score = "高优待派发", 62
				}
			}
			if score > 0 {
				if t.Priority >= 5 {
					score += 4
				}
				if t.Pinned {
					score += 3
				}
				focusRecs = append(focusRecs, focusRec{
					score: score,
					ts:    t.UpdatedAt,
					item: domain.DashboardFocusItem{
						ID:          t.ID,
						Title:       t.Title,
						Status:      string(t.Status),
						Category:    cat,
						Reason:      reason,
						SourceLabel: t.SourceLabel,
						Project:     projName,
						Requester:   strings.TrimSpace(t.SourceRequester),
						StationName: t.StationName,
						Due:         strings.TrimSpace(t.DueAt),
						Priority:    t.Priority,
						CanQuickRun: t.Status == domain.StatusInbox,
					},
				})
			}
		}

		// Daily inflow bucket
		inRangeCreated := !createdLocal.Before(rangeStart) && createdLocal.Before(todayEnd)
		if inRangeCreated {
			if idx, ok := dayIdx[createdLocal.Format("2006-01-02")]; ok {
				daily[idx].Created++
				stats.RangeCreated++
			}
		}

		// Completion counters & daily completion/time buckets
		inRangeDone := false
		if isDone {
			stats.AllCompleted++
			if !completedLocal.Before(todayStart) && completedLocal.Before(todayEnd) {
				stats.TodayCompleted++
				stats.TodayElapsedSec += sec
				todayDoneRecs = append(todayDoneRecs, doneRec{
					ts: completedLocal,
					item: domain.DashboardTaskItem{
						ID:          t.ID,
						Title:       t.Title,
						Status:      string(t.Status),
						SourceLabel: t.SourceLabel,
						Project:     projName,
						StationName: t.StationName,
						ElapsedSec:  sec,
						Summary:     firstSentence(t.Summary),
						CompletedAt: completedLocal.Format("15:04"),
					},
				})
			} else if !completedLocal.Before(yesterdayStart) && completedLocal.Before(todayStart) {
				stats.YesterdayCompleted++
			}
			if !completedLocal.Before(weekStart) && completedLocal.Before(todayEnd) {
				weeklyDoneRecs = append(weeklyDoneRecs, doneRec{
					ts: completedLocal,
					item: domain.DashboardTaskItem{
						ID:          t.ID,
						Title:       t.Title,
						Status:      string(t.Status),
						SourceLabel: t.SourceLabel,
						Project:     projName,
						StationName: t.StationName,
						ElapsedSec:  sec,
						Summary:     firstSentence(t.Summary),
						CompletedAt: completedLocal.Format("01-02"),
					},
				})
			}
			if !completedLocal.Before(rangeStart) && completedLocal.Before(todayEnd) {
				inRangeDone = true
				stats.RangeCompleted++
				stats.RangeElapsedSec += sec
				if sec > 0 {
					rangeTimedCount++
				}
				if idx, ok := dayIdx[completedLocal.Format("2006-01-02")]; ok {
					daily[idx].Completed++
					daily[idx].ElapsedSec += sec
				}
				recentDoneRecs = append(recentDoneRecs, doneRec{
					ts: completedLocal,
					item: domain.DashboardTaskItem{
						ID:          t.ID,
						Title:       t.Title,
						Status:      string(t.Status),
						SourceLabel: t.SourceLabel,
						Project:     projName,
						StationName: t.StationName,
						ElapsedSec:  sec,
						Summary:     firstSentence(t.Summary),
						CompletedAt: completedLocal.Format("01-02 15:04"),
					},
				})
			}
		} else if t.Status == domain.StatusRunning || t.Status == domain.StatusQueued || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused || t.Status == domain.StatusReview {
			weeklyActiveRecs = append(weeklyActiveRecs, doneRec{
				ts: t.UpdatedAt,
				item: domain.DashboardTaskItem{
					ID:          t.ID,
					Title:       t.Title,
					Status:      string(t.Status),
					SourceLabel: t.SourceLabel,
					Project:     projName,
					StationName: t.StationName,
					ElapsedSec:  sec,
					Summary:     firstSentence(t.Summary),
				},
			})
			if sec > 0 {
				// Include active / review tasks' elapsed time on their active date so live work shows up immediately.
				refLocal := t.UpdatedAt.In(loc)
				if t.Status == domain.StatusRunning {
					refLocal = nowLocal
				}
				if !refLocal.Before(todayStart) && refLocal.Before(todayEnd) {
					stats.TodayElapsedSec += sec
				}
				if !refLocal.Before(rangeStart) && refLocal.Before(todayEnd) {
					stats.RangeElapsedSec += sec
					rangeTimedCount++
					if idx, ok := dayIdx[refLocal.Format("2006-01-02")]; ok {
						daily[idx].ElapsedSec += sec
					}
				}
			}
		}

		// Project & Requester load ranking (open tasks OR created/completed within range)
		if isOpen || inRangeCreated || inRangeDone {
			bumpGroup(projMap, projName, isOpen, isDone, sec)
			if req := strings.TrimSpace(t.SourceRequester); req != "" {
				bumpGroup(reqMap, req, isOpen, isDone, sec)
			}
		}

		// Source breakdown
		sk := string(t.Source)
		ss, ok := srcMap[sk]
		if !ok {
			lbl := t.SourceLabel
			if lbl == "" {
				lbl = sk
			}
			ss = &domain.DashboardSourceStat{Source: sk, Label: lbl}
			srcMap[sk] = ss
		}
		ss.Total++
		if t.Status == domain.StatusInbox {
			ss.Inbox++
		} else if isDone {
			ss.Completed++
		} else if t.Status == domain.StatusRunning || t.Status == domain.StatusQueued || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused || t.Status == domain.StatusReview {
			ss.Active++
		}

		// Station breakdown (for any task that was dispatched to an agent station)
		if t.StationID != "" {
			st := getStationStat(t.StationID, t.StationName)
			st.Dispatched++
			st.TotalElapsedSec += sec
			if isDone {
				st.Completed++
			} else if t.Status == domain.StatusFailed {
				st.Failed++
			} else if t.Status == domain.StatusRunning || t.Status == domain.StatusQueued || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused || t.Status == domain.StatusReview {
				st.Active++
			}
		}
	}

	if rangeTimedCount > 0 {
		stats.AvgElapsedSec = stats.RangeElapsedSec / rangeTimedCount
	}
	if inboxWaitCount > 0 {
		stats.AvgInboxWaitSec = int(inboxWaitTotalSec / int64(inboxWaitCount))
	}
	stats.NetCleared = stats.RangeCompleted - stats.RangeCreated
	stats.Daily = daily

	for _, so := range srcOrder {
		if ss := srcMap[so.key]; ss != nil && ss.Total > 0 {
			stats.BySource = append(stats.BySource, *ss)
		}
	}
	var unknownSrcKeys []string
	for k, ss := range srcMap {
		known := false
		for _, so := range srcOrder {
			if so.key == k {
				known = true
				break
			}
		}
		if !known && ss.Total > 0 {
			unknownSrcKeys = append(unknownSrcKeys, k)
		}
	}
	sort.Strings(unknownSrcKeys)
	for _, k := range unknownSrcKeys {
		stats.BySource = append(stats.BySource, *srcMap[k])
	}

	for _, st := range stMap {
		if st.Dispatched > 0 {
			st.AvgElapsedSec = st.TotalElapsedSec / st.Dispatched
		}
		stats.ByStation = append(stats.ByStation, *st)
	}
	sort.Slice(stats.ByStation, func(i, j int) bool {
		if stats.ByStation[i].Dispatched != stats.ByStation[j].Dispatched {
			return stats.ByStation[i].Dispatched > stats.ByStation[j].Dispatched
		}
		return stats.ByStation[i].StationID < stats.ByStation[j].StationID
	})

	sort.Slice(todayDoneRecs, func(i, j int) bool { return todayDoneRecs[i].ts.After(todayDoneRecs[j].ts) })
	for i, r := range todayDoneRecs {
		if i >= 30 {
			break
		}
		stats.TodayDone = append(stats.TodayDone, r.item)
	}
	sort.Slice(recentDoneRecs, func(i, j int) bool { return recentDoneRecs[i].ts.After(recentDoneRecs[j].ts) })
	for i, r := range recentDoneRecs {
		if i >= 20 {
			break
		}
		stats.RecentDone = append(stats.RecentDone, r.item)
	}
	sort.Slice(weeklyDoneRecs, func(i, j int) bool { return weeklyDoneRecs[i].ts.After(weeklyDoneRecs[j].ts) })
	for i, r := range weeklyDoneRecs {
		if i >= 40 {
			break
		}
		stats.WeeklyDone = append(stats.WeeklyDone, r.item)
	}
	sort.Slice(weeklyActiveRecs, func(i, j int) bool { return weeklyActiveRecs[i].ts.After(weeklyActiveRecs[j].ts) })
	for i, r := range weeklyActiveRecs {
		if i >= 20 {
			break
		}
		stats.WeeklyActive = append(stats.WeeklyActive, r.item)
	}

	sort.Slice(focusRecs, func(i, j int) bool {
		if focusRecs[i].score != focusRecs[j].score {
			return focusRecs[i].score > focusRecs[j].score
		}
		return focusRecs[i].ts.After(focusRecs[j].ts)
	})
	for i, r := range focusRecs {
		if i >= 8 {
			break
		}
		stats.FocusItems = append(stats.FocusItems, r.item)
	}

	sortGroupMap := func(m map[string]*domain.DashboardGroupStat, limit int) []domain.DashboardGroupStat {
		out := make([]domain.DashboardGroupStat, 0, len(m))
		for _, g := range m {
			out = append(out, *g)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Open != out[j].Open {
				return out[i].Open > out[j].Open
			}
			if out[i].Total != out[j].Total {
				return out[i].Total > out[j].Total
			}
			if out[i].ElapsedSec != out[j].ElapsedSec {
				return out[i].ElapsedSec > out[j].ElapsedSec
			}
			return out[i].Name < out[j].Name
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out
	}
	stats.ByProject = sortGroupMap(projMap, 6)
	stats.ByRequester = sortGroupMap(reqMap, 6)

	return stats, nil
}

func isTaskDueToday(raw string, nowLocal, todayStart, todayEnd time.Time, loc *time.Location) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "今日") || strings.HasPrefix(s, "今天") {
		return true
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006/01/02 15:04",
		"2006-01-02",
		"2006/01/02",
		time.RFC3339,
	} {
		if tm, err := time.ParseInLocation(layout, s, loc); err == nil {
			return !tm.Before(todayStart) && tm.Before(todayEnd)
		}
	}
	for _, layout := range []string{"01-02 15:04", "01-02"} {
		if tm, err := time.ParseInLocation(layout, s, loc); err == nil {
			due := time.Date(nowLocal.Year(), tm.Month(), tm.Day(), tm.Hour(), tm.Minute(), 0, 0, loc)
			return !due.Before(todayStart) && due.Before(todayEnd)
		}
	}
	return false
}

func isTaskDueOverdue(raw string, nowLocal, todayStart time.Time, loc *time.Location) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	if strings.Contains(s, "逾期") || strings.HasPrefix(s, "昨日") || strings.HasPrefix(s, "昨天") {
		return true
	}
	for _, pref := range []string{"今日", "今天"} {
		if strings.HasPrefix(s, pref) {
			rest := strings.TrimSpace(strings.TrimPrefix(s, pref))
			if rest == "" {
				return false
			}
			if hm, err := time.ParseInLocation("15:04", rest, loc); err == nil {
				due := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), hm.Hour(), hm.Minute(), 0, 0, loc)
				return due.Before(nowLocal)
			}
			return false
		}
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006/01/02 15:04",
		"2006-01-02",
		"2006/01/02",
		time.RFC3339,
	} {
		if tm, err := time.ParseInLocation(layout, s, loc); err == nil {
			if layout == "2006-01-02" || layout == "2006/01/02" {
				return tm.Before(todayStart)
			}
			return tm.Before(nowLocal)
		}
	}
	for _, layout := range []string{"01-02 15:04", "01-02"} {
		if tm, err := time.ParseInLocation(layout, s, loc); err == nil {
			due := time.Date(nowLocal.Year(), tm.Month(), tm.Day(), tm.Hour(), tm.Minute(), 0, 0, loc)
			// Adjust across Dec/Jan boundary (>180d gap) so "01-05" on Dec 28 is next year, not overdue.
			if nowLocal.Sub(due) > 180*24*time.Hour {
				due = time.Date(nowLocal.Year()+1, tm.Month(), tm.Day(), tm.Hour(), tm.Minute(), 0, 0, loc)
			} else if due.Sub(nowLocal) > 180*24*time.Hour {
				due = time.Date(nowLocal.Year()-1, tm.Month(), tm.Day(), tm.Hour(), tm.Minute(), 0, 0, loc)
			}
			if layout == "01-02" {
				return due.Before(todayStart)
			}
			return due.Before(nowLocal)
		}
	}
	return false
}
