package scheduler

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

var (
	dueTimeOnlyRe = regexp.MustCompile(`(?i)(今天|今日|明天|明日|后天)?\s*(\d{1,2}):(\d{2})`)
	dueDateYMDRe  = regexp.MustCompile(`\b(20\d{2})[-/](\d{1,2})[-/](\d{1,2})(?:\s+(\d{1,2}):(\d{2}))?\b`)
)

// ParseTaskDueTime parses StarHelm's common due-date formats into the reference location.
// Returns (parsedTime, hasExplicitClock, ok).
func ParseTaskDueTime(raw string, loc *time.Location) (time.Time, bool, bool) {
	return ParseTaskDueTimeAt(raw, time.Now().In(safeLoc(loc)))
}

// ParseTaskDueTimeAt parses a due string deterministically relative to refNow (preserving refNow.Location()).
func ParseTaskDueTimeAt(raw string, refNow time.Time) (time.Time, bool, bool) {
	loc := safeLoc(refNow.Location())
	ref := refNow.In(loc)
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.000-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"2006/01/02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04",
		"2006/01/02 15:04",
	} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			lt := t.In(loc)
			// Treat 00:00 and 23:59 sentinel times as date-only so date-only tasks don't trigger midnight/23:59 alarms.
			hasClock := !((lt.Hour() == 0 && lt.Minute() == 0 && lt.Second() == 0) || (lt.Hour() == 23 && lt.Minute() == 59))
			return lt, hasClock, true
		}
	}
	for _, layout := range []string{
		"2006-01-02",
		"2006/01/02",
	} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 0, 0, loc), false, true
		}
	}
	// Support short "MM-DD HH:MM" or "MM-DD" with +-180-day year rollover inference
	if t, err := time.ParseInLocation("01-02 15:04", s, loc); err == nil {
		yr := inferYearNear(ref, t.Month(), t.Day())
		lt := time.Date(yr, t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc)
		hasClock := !((lt.Hour() == 0 && lt.Minute() == 0) || (lt.Hour() == 23 && lt.Minute() == 59))
		return lt, hasClock, true
	}
	if t, err := time.ParseInLocation("01-02", s, loc); err == nil {
		yr := inferYearNear(ref, t.Month(), t.Day())
		return time.Date(yr, t.Month(), t.Day(), 23, 59, 0, 0, loc), false, true
	}
	// Support legacy persisted relative strings ("今日", "今日 23:59", "今天 14:30", "明日", "明天 18:00", "后天", "昨日", "昨天")
	if t, hasClock, ok := parseLegacyRelativeDueAt(s, ref, loc); ok {
		return t, hasClock, true
	}
	return time.Time{}, false, false
}

func isLegacyRelativeDue(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return false
	}
	for _, prefix := range []string{"今日", "今天", "today", "明日", "明天", "tomorrow", "后天", "昨日", "昨天", "yesterday"} {
		if low == prefix || strings.HasPrefix(low, prefix+" ") || strings.HasPrefix(low, prefix+"\t") {
			return true
		}
	}
	return false
}

func parseLegacyRelativeDueAt(s string, ref time.Time, loc *time.Location) (time.Time, bool, bool) {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return time.Time{}, false, false
	}
	relDays := []struct {
		prefix string
		delta  int
	}{
		{"今日", 0}, {"今天", 0}, {"today", 0},
		{"明日", 1}, {"明天", 1}, {"tomorrow", 1},
		{"后天", 2},
		{"昨日", -1}, {"昨天", -1}, {"yesterday", -1},
	}
	for _, rd := range relDays {
		if low == rd.prefix || strings.HasPrefix(low, rd.prefix+" ") || strings.HasPrefix(low, rd.prefix+"\t") {
			day := ref.AddDate(0, 0, rd.delta)
			rest := strings.TrimSpace(s[len(rd.prefix):])
			if rest == "" {
				return time.Date(day.Year(), day.Month(), day.Day(), 23, 59, 0, 0, loc), false, true
			}
			for _, layout := range []string{"15:04:05", "15:04"} {
				if hm, err := time.ParseInLocation(layout, rest, loc); err == nil {
					lt := time.Date(day.Year(), day.Month(), day.Day(), hm.Hour(), hm.Minute(), hm.Second(), 0, loc)
					hasClock := !((lt.Hour() == 0 && lt.Minute() == 0 && lt.Second() == 0) || (lt.Hour() == 23 && lt.Minute() == 59))
					return lt, hasClock, true
				}
			}
		}
	}
	return time.Time{}, false, false
}

func parseTaskDueForTask(t domain.Task, now time.Time) (time.Time, bool, bool) {
	loc := safeLoc(now.Location())
	localNow := now.In(loc)
	ref := localNow
	if isLegacyRelativeDue(t.DueAt) {
		startOfNowDay := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
		if t.LastSyncedAt != nil && !t.LastSyncedAt.IsZero() {
			syncedLocal := t.LastSyncedAt.In(loc)
			if syncedLocal.Before(startOfNowDay) {
				ref = syncedLocal
			}
		} else if !t.CreatedAt.IsZero() {
			createdLocal := t.CreatedAt.In(loc)
			if createdLocal.Before(startOfNowDay) {
				ref = createdLocal
			}
		}
	}
	return ParseTaskDueTimeAt(t.DueAt, ref)
}

func safeLoc(loc *time.Location) *time.Location {
	if loc == nil {
		return time.Local
	}
	return loc
}

func inferYearNear(ref time.Time, m time.Month, d int) int {
	yr := ref.Year()
	cand := time.Date(yr, m, d, 12, 0, 0, 0, ref.Location())
	diff := cand.Sub(ref)
	if diff > 180*24*time.Hour {
		return yr - 1
	}
	if diff < -180*24*time.Hour {
		return yr + 1
	}
	return yr
}

// extractHeuristicDue extracts an explicit deadline string ("YYYY-MM-DD" or "YYYY-MM-DD HH:MM") from raw Chinese/ISO quick-capture notes.
func extractHeuristicDue(raw string, ref time.Time) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	loc := safeLoc(ref.Location())
	now := ref.In(loc)
	if m := dueDateYMDRe.FindStringSubmatch(s); len(m) >= 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			if m[4] != "" && m[5] != "" {
				hh, _ := strconv.Atoi(m[4])
				mm, _ := strconv.Atoi(m[5])
				if hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59 {
					return fmt.Sprintf("%04d-%02d-%02d %02d:%02d", y, mo, d, hh, mm)
				}
			}
			return fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
		}
	}
	if m := dueTimeOnlyRe.FindStringSubmatch(s); len(m) >= 4 {
		hh, _ := strconv.Atoi(m[2])
		mm, _ := strconv.Atoi(m[3])
		if hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59 {
			base := now
			if strings.Contains(m[1], "后") || (m[1] == "" && strings.Contains(s, "后天")) {
				base = now.AddDate(0, 0, 2)
			} else if strings.Contains(m[1], "明") || (m[1] == "" && (strings.Contains(s, "明天") || strings.Contains(s, "明日"))) {
				base = now.AddDate(0, 0, 1)
			}
			return fmt.Sprintf("%s %02d:%02d", base.Format("2006-01-02"), hh, mm)
		}
	}
	if strings.Contains(s, "明天") || strings.Contains(s, "明日") {
		return now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	if strings.Contains(s, "后天") {
		return now.AddDate(0, 0, 2).Format("2006-01-02")
	}
	if strings.Contains(s, "今天") || strings.Contains(s, "今日") {
		return now.Format("2006-01-02")
	}
	return ""
}

// isTaskOverdueAt reports whether an active task's due time is strictly before now.
func isTaskOverdueAt(t domain.Task, now time.Time) bool {
	switch t.Status {
	case domain.StatusDone, domain.StatusCancelled, domain.StatusArchived, domain.StatusShelved:
		return false
	}
	dueAt, hasClock, ok := parseTaskDueForTask(t, now)
	if !ok {
		return false
	}
	if !hasClock {
		startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		return dueAt.Before(startOfToday)
	}
	return dueAt.Before(now)
}

// tickDueReminders fires native desktop notifications (and an app event for mobile/UI) when a task's due time arrives.
func (s *Scheduler) tickDueReminders(ctx context.Context, now time.Time) {
	nowWall := now.Round(0)
	s.mu.Lock()
	if !s.lastDueReminderCheck.IsZero() && nowWall.Sub(s.lastDueReminderCheck.Round(0)) < 30*time.Second {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	s.CheckDueRemindersAt(ctx, now)
}

// CheckDueRemindersAt checks all active tasks against now and fires deduplicated due reminders.
// Exported for deterministic unit testing.
func (s *Scheduler) CheckDueRemindersAt(ctx context.Context, now time.Time) int {
	// Strip monotonic clock reading so OS sleep/hibernate jumps are accurately measured via wall time.
	nowWall := now.Round(0)
	s.mu.Lock()
	prevCheck := s.lastDueReminderCheck
	s.lastDueReminderCheck = nowWall
	if s.notifiedDueReminders == nil {
		s.notifiedDueReminders = map[string]time.Time{}
	}
	for k, ts := range s.notifiedDueReminders {
		if nowWall.Sub(ts.Round(0)) > 48*time.Hour {
			delete(s.notifiedDueReminders, k)
		}
	}
	startedAt := s.startedAt
	s.mu.Unlock()

	wakeJump := !prevCheck.IsZero() && nowWall.Sub(prevCheck.Round(0)) > 2*time.Minute

	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return 0
	}
	wCfg := domain.NormalizeDesktopWidgetConfig(cfg.DesktopWidget)
	if !wCfg.DueReminderEnabled {
		return 0
	}
	tasks, err := listTasksByStatusesFast(ctx, s.store,
		domain.StatusInbox,
		domain.StatusQueued,
		domain.StatusRunning,
		domain.StatusNeedsMe,
		domain.StatusPaused,
		domain.StatusFailed,
	)
	if err != nil {
		return 0
	}
	loc := safeLoc(now.Location())
	localNow := nowWall.In(loc)
	inDnd := IsInDND(cfg, localNow)

	type dueHit struct {
		task      domain.Task
		dueText   string
		triggerAt time.Time
		key       string
	}
	var hits []dueHit
	for _, t := range tasks {
		if isAutomationTaskID(t.ID) {
			continue
		}
		switch t.Status {
		case domain.StatusDone, domain.StatusCancelled, domain.StatusArchived, domain.StatusShelved, domain.StatusReview:
			continue
		}
		dueAt, hasClock, ok := parseTaskDueForTask(t, localNow)
		if !ok {
			continue
		}
		// For date-only tasks without explicit time, trigger a gentle morning reminder at 09:00 on the due day.
		triggerAt := dueAt
		if !hasClock {
			triggerAt = time.Date(dueAt.Year(), dueAt.Month(), dueAt.Day(), 9, 0, 0, 0, loc)
		}
		// Avoid re-firing reminders that already passed before StarHelm started up (allow 2m grace for live startup).
		if !startedAt.IsZero() && triggerAt.Before(startedAt.Add(-2*time.Minute)) && localNow.After(startedAt) {
			continue
		}
		delta := localNow.Sub(triggerAt)
		if delta < -1*time.Minute {
			continue
		}
		if delta > 10*time.Minute {
			sameDay := triggerAt.Year() == localNow.Year() &&
				triggerAt.Month() == localNow.Month() &&
				triggerAt.Day() == localNow.Day()
			if !wakeJump || !sameDay || delta > 4*time.Hour {
				continue
			}
		}
		key := t.ID + "|" + strings.TrimSpace(t.DueAt)
		s.mu.Lock()
		_, already := s.notifiedDueReminders[key]
		s.mu.Unlock()
		if already {
			continue
		}
		hits = append(hits, dueHit{task: t, dueText: triggerAt.Format("15:04"), triggerAt: triggerAt, key: key})
	}
	if len(hits) == 0 {
		return 0
	}

	dueWritebackKey := func(h dueHit) (string, string) {
		dueWindow := h.triggerAt.UTC().Format("200601021504")
		return fmt.Sprintf("due_remind:%s:%s", store.ComputeTaskSyncKey(h.task), dueWindow), dueWindow
	}

	// Pre-filter against persistent writeback_ledger BEFORE acquiring a distributed lease so
	// already-notified reminders warm s.notifiedDueReminders and avoid redundant lease RPCs.
	pendingHits := make([]dueHit, 0, len(hits))
	var alreadyWritten []dueHit
	for _, h := range hits {
		wbKey, _ := dueWritebackKey(h)
		if has, _ := s.store.HasWritebackKey(ctx, wbKey); has {
			alreadyWritten = append(alreadyWritten, h)
			continue
		}
		pendingHits = append(pendingHits, h)
	}
	if len(alreadyWritten) > 0 {
		s.mu.Lock()
		if s.notifiedDueReminders == nil {
			s.notifiedDueReminders = map[string]time.Time{}
		}
		for _, h := range alreadyWritten {
			s.notifiedDueReminders[h.key] = nowWall
		}
		s.mu.Unlock()
	}
	fireHits := pendingHits
	if len(fireHits) == 0 {
		return 0
	}

	coord := s.activeSyncCoord()
	if coord != nil {
		// Acquire a window-scoped lease and let it expire naturally (90s TTL) instead of releasing
		// immediately before CRDT sync propagates writeback keys, preventing multi-PC duplicate reminders.
		leaseName := fmt.Sprintf("worker:reminders:%d", nowWall.Unix()/60)
		_, won, lErr := coord.AcquireLease(ctx, leaseName, "due_reminders", 90*time.Second)
		if !won || lErr != nil {
			return 0
		}
		// Re-check persistent writeback_ledger after winning the lease for multi-host race safety.
		rechecked := make([]dueHit, 0, len(fireHits))
		var newlyWritten []dueHit
		for _, h := range fireHits {
			wbKey, _ := dueWritebackKey(h)
			if has, _ := s.store.HasWritebackKey(ctx, wbKey); has {
				newlyWritten = append(newlyWritten, h)
				continue
			}
			rechecked = append(rechecked, h)
		}
		if len(newlyWritten) > 0 {
			s.mu.Lock()
			if s.notifiedDueReminders == nil {
				s.notifiedDueReminders = map[string]time.Time{}
			}
			for _, h := range newlyWritten {
				s.notifiedDueReminders[h.key] = nowWall
			}
			s.mu.Unlock()
		}
		fireHits = rechecked
		if len(fireHits) == 0 {
			return 0
		}
	}

	// Mark notified keys only after lease acquisition and writeback deduplication succeed
	// so transient lease failures never suppress reminders for 48h.
	s.mu.Lock()
	if s.notifiedDueReminders == nil {
		s.notifiedDueReminders = map[string]time.Time{}
	}
	committedHits := make([]dueHit, 0, len(fireHits))
	for _, h := range fireHits {
		if _, already := s.notifiedDueReminders[h.key]; already {
			continue
		}
		s.notifiedDueReminders[h.key] = nowWall
		committedHits = append(committedHits, h)
	}
	s.mu.Unlock()
	fireHits = committedHits
	if len(fireHits) == 0 {
		return 0
	}
	recordWritebacks := fireHits

	// Aggregate simultaneous due reminders into one clean desktop toast + single sound (zero DND violation, zero double-beep).
	if s.notifier != nil && !inDnd {
		var body string
		if len(fireHits) == 1 {
			body = fmt.Sprintf("%s（截止 %s）", fireHits[0].task.Title, fireHits[0].dueText)
		} else {
			body = fmt.Sprintf("%s 等 %d 项待办已到期", fireHits[0].task.Title, len(fireHits))
		}
		preset := strings.ToLower(strings.TrimSpace(cfg.SoundAttention))
		if preset == "" {
			preset = "alert"
		}
		wantSound := cfg.SoundEnabled && cfg.SoundVolume > 0 && preset != "none"
		useSystemChime := wantSound && preset == "system"
		// Pass silent=true when StarHelm plays its own custom synth preset so Windows doesn't double-beep.
		s.notifier.Notify("星舵 · 待办到期提醒", body, !useSystemChime)
		if wantSound {
			if !useSystemChime {
				s.notifier.PlaySound(preset, cfg.SoundVolume)
			}
			s.recordSoundAudit("due_reminder", preset, "星舵 · 待办到期提醒", body)
		}
	}
	for _, h := range fireHits {
		s.emit("task:due-reminder", map[string]any{
			"taskId":   h.task.ID,
			"title":    h.task.Title,
			"due":      h.task.DueAt,
			"priority": h.task.Priority,
		})
	}
	for _, h := range recordWritebacks {
		wbKey, dueWindow := dueWritebackKey(h)
		_ = s.store.RecordWritebackSuccess(ctx, wbKey, h.task.ID, h.task.Source, h.task.ExternalID, dueWindow)
	}
	return len(fireHits)
}

// PostponeOverdueTasks shifts all active overdue tasks to today (or tomorrow if already >=23:55) in one click,
// delegating to the battle-tested PostponeTasks for Dida StartAt alignment, Yunxiao guards, and bounded remote sync.
func (s *Scheduler) PostponeOverdueTasks(ctx context.Context) (int, error) {
	now := time.Now().In(time.Local)
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return 0, err
	}
	var overdueIDs []string
	for _, t := range tasks {
		if isTaskOverdueAt(t, now) {
			overdueIDs = append(overdueIDs, t.ID)
		}
	}
	if len(overdueIDs) == 0 {
		return 0, nil
	}
	targetDay := now.Format("2006-01-02")
	if now.Hour() == 23 && now.Minute() >= 55 {
		targetDay = now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	updated, _, err := s.PostponeTasks(ctx, overdueIDs, targetDay, nil)
	if err != nil {
		return 0, err
	}
	return len(updated), nil
}
