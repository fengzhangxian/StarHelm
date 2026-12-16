package scheduler

import (
	"context"
	"fmt"
	"strings"
	"time"

	"starhelm/internal/domain"
)

// ParseTaskDueTime parses StarHelm's common due-date formats into local time.
// Returns (parsedTime, hasExplicitClock, ok). Date-only strings default to 09:00 local time for reminders
// and end-of-day (23:59) when computing overdue status.
func ParseTaskDueTime(raw string, loc *time.Location) (time.Time, bool, bool) {
	if loc == nil {
		loc = time.Local
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, false
	}
	// Strip Chinese/display suffixes if present
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.000-0700",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04",
		"2006/01/02 15:04",
	} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.In(loc), true, true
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
	// Support short "MM-DD HH:MM" or "MM-DD" in current year
	now := time.Now().In(loc)
	if t, err := time.ParseInLocation("01-02 15:04", s, loc); err == nil {
		return time.Date(now.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc), true, true
	}
	if t, err := time.ParseInLocation("01-02", s, loc); err == nil {
		return time.Date(now.Year(), t.Month(), t.Day(), 23, 59, 0, 0, loc), false, true
	}
	return time.Time{}, false, false
}

// isTaskOverdueAt reports whether an active task's due time is strictly before now.
func isTaskOverdueAt(t domain.Task, now time.Time) bool {
	switch t.Status {
	case domain.StatusDone, domain.StatusCancelled, domain.StatusArchived, domain.StatusShelved:
		return false
	}
	dueAt, hasClock, ok := ParseTaskDueTime(t.DueAt, now.Location())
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
	s.mu.Lock()
	if !s.lastDueReminderCheck.IsZero() && now.Sub(s.lastDueReminderCheck) < 30*time.Second {
		s.mu.Unlock()
		return
	}
	s.lastDueReminderCheck = now
	s.mu.Unlock()

	s.CheckDueRemindersAt(ctx, now)
}

// CheckDueRemindersAt checks all active tasks against now and fires deduplicated due reminders.
// Exported for deterministic unit testing.
func (s *Scheduler) CheckDueRemindersAt(ctx context.Context, now time.Time) int {
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return 0
	}
	wCfg := domain.NormalizeDesktopWidgetConfig(cfg.DesktopWidget)
	if !wCfg.DueReminderEnabled {
		return 0
	}
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return 0
	}
	localNow := now.In(time.Local)
	inDnd := IsInDND(cfg, localNow)
	fired := 0

	// Prune old notification keys (>48h) so memory stays bounded.
	s.mu.Lock()
	if s.notifiedDueReminders == nil {
		s.notifiedDueReminders = map[string]time.Time{}
	}
	for k, ts := range s.notifiedDueReminders {
		if now.Sub(ts) > 48*time.Hour {
			delete(s.notifiedDueReminders, k)
		}
	}
	s.mu.Unlock()

	for _, t := range tasks {
		switch t.Status {
		case domain.StatusDone, domain.StatusCancelled, domain.StatusArchived, domain.StatusShelved:
			continue
		}
		dueAt, hasClock, ok := ParseTaskDueTime(t.DueAt, localNow.Location())
		if !ok {
			continue
		}
		// For date-only tasks without explicit time, trigger a gentle morning reminder at 09:00 on the due day.
		triggerAt := dueAt
		if !hasClock {
			triggerAt = time.Date(dueAt.Year(), dueAt.Month(), dueAt.Day(), 9, 0, 0, 0, localNow.Location())
		}
		delta := localNow.Sub(triggerAt)
		if delta < -1*time.Minute || delta > 10*time.Minute {
			continue
		}
		key := t.ID + "|" + strings.TrimSpace(t.DueAt)
		s.mu.Lock()
		_, already := s.notifiedDueReminders[key]
		if !already {
			s.notifiedDueReminders[key] = now
		}
		s.mu.Unlock()
		if already {
			continue
		}

		dueText := triggerAt.Format("15:04")
		body := fmt.Sprintf("%s（截止 %s）", t.Title, dueText)
		if s.notifier != nil {
			s.notifier.Notify("星舵 · 待办到期提醒", body, inDnd)
			if !inDnd && cfg.SoundEnabled {
				preset := strings.TrimSpace(cfg.SoundAttention)
				if preset == "" {
					preset = "alert"
				}
				s.notifier.PlaySound(preset, cfg.SoundVolume)
			}
		}
		s.emit("task:due-reminder", map[string]any{
			"taskId":   t.ID,
			"title":    t.Title,
			"due":      t.DueAt,
			"priority": t.Priority,
		})
		fired++
	}
	return fired
}

// PostponeOverdueTasks shifts all active overdue tasks to today's target deadline (23:59) in one click,
// matching TickTick's iconic "顺延" interaction across Desktop Widget & Mobile.
func (s *Scheduler) PostponeOverdueTasks(ctx context.Context) (int, error) {
	now := time.Now().In(time.Local)
	todayDate := now.Format("2006-01-02")
	tasks, err := s.store.ListTasksLight(ctx)
	if err != nil {
		return 0, err
	}
	cfg, _ := s.store.LoadSettings(ctx)
	postponed := 0
	for _, t := range tasks {
		if !isTaskOverdueAt(t, now) {
			continue
		}
		origDue, hasClock, ok := ParseTaskDueTime(t.DueAt, now.Location())
		newDue := todayDate + " 23:59"
		if ok && hasClock {
			cand := time.Date(now.Year(), now.Month(), now.Day(), origDue.Hour(), origDue.Minute(), 0, 0, now.Location())
			if cand.After(now.Add(15 * time.Minute)) {
				newDue = cand.Format("2006-01-02 15:04")
			}
		}
		updated, uErr := s.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			cur.DueAt = newDue
			return true, nil
		})
		if uErr == nil && updated != nil {
			postponed++
			if s.syncer != nil {
				taskCopy := *updated
				go func() {
					rCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
					defer cancel()
					_ = s.syncer.UpdateRemoteTask(rCtx, cfg, taskCopy)
				}()
			}
		}
	}
	if postponed > 0 {
		s.emit("state:changed", nil)
	}
	return postponed, nil
}
