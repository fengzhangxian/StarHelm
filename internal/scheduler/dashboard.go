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
func (s *Scheduler) GetDashboardStats(ctx context.Context, days int) (domain.DashboardStats, error) {
	return s.getDashboardStatsAt(ctx, days, time.Now())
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
		domain.StationOrca:   "Orca",
		domain.StationT3Code: "T3 Code",
		domain.StationClaude: "Claude Code",
		domain.StationAgy:    "Antigravity",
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

	type doneRec struct {
		item domain.DashboardTaskItem
		ts   time.Time
	}
	var todayDoneRecs []doneRec
	var recentDoneRecs []doneRec
	var rangeTimedCount int

	for _, t := range tasks {
		// Skip archived child rows that belong to a merged batch mission so we don't double-count.
		if t.Status == domain.StatusArchived && t.ParentBatchID != "" {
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
		case domain.StatusRunning:
			stats.RunningCount++
		case domain.StatusQueued:
			stats.QueuedCount++
		case domain.StatusNeedsMe, domain.StatusPaused:
			stats.NeedsMeCount++
		case domain.StatusReview:
			stats.ReviewCount++
		}

		// Overdue detection for unfinished tasks with a due date
		if !isDone && t.Status != domain.StatusCancelled && t.Status != domain.StatusArchived {
			if isTaskDueOverdue(t.DueAt, nowLocal, todayStart, loc) {
				stats.OverdueCount++
			}
		}

		// Daily inflow bucket
		if !createdLocal.Before(rangeStart) && createdLocal.Before(todayEnd) {
			if idx, ok := dayIdx[createdLocal.Format("2006-01-02")]; ok {
				daily[idx].Created++
				stats.RangeCreated++
			}
		}

		// Completion counters & daily completion/time buckets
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
						StationName: t.StationName,
						ElapsedSec:  sec,
						Summary:     firstSentence(t.Summary),
						CompletedAt: completedLocal.Format("15:04"),
					},
				})
			} else if !completedLocal.Before(yesterdayStart) && completedLocal.Before(todayStart) {
				stats.YesterdayCompleted++
			}
			if !completedLocal.Before(rangeStart) && completedLocal.Before(todayEnd) {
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
						StationName: t.StationName,
						ElapsedSec:  sec,
						Summary:     firstSentence(t.Summary),
						CompletedAt: completedLocal.Format("01-02 15:04"),
					},
				})
			}
		} else if sec > 0 && (t.Status == domain.StatusRunning || t.Status == domain.StatusQueued || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusPaused || t.Status == domain.StatusReview) {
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

	return stats, nil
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
			if layout == "01-02" {
				return due.Before(todayStart)
			}
			return due.Before(nowLocal)
		}
	}
	return false
}
