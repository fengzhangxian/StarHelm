package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"starhelm/internal/domain"
)

// ListAutomations returns all automation rules ordered by created_at DESC.
func (s *Store) ListAutomations(ctx context.Context) ([]domain.AutomationRule, error) {
	var out []domain.AutomationRule
	err := s.withAutomationCache(ctx, func(st *automationCacheState) {
		out = make([]domain.AutomationRule, len(st.ordered))
		for i := range st.ordered {
			out[i] = cloneAutomationRule(st.ordered[i])
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetAutomation fetches a single automation rule by ID.
func (s *Store) GetAutomation(ctx context.Context, id string) (*domain.AutomationRule, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	var out *domain.AutomationRule
	err := s.withAutomationCache(ctx, func(st *automationCacheState) {
		if idx, ok := st.byID[id]; ok {
			cp := cloneAutomationRule(st.ordered[idx])
			out = &cp
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SaveAutomation upserts an AutomationRule.
func (s *Store) SaveAutomation(ctx context.Context, rule domain.AutomationRule) error {
	now := time.Now().UTC()
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = now
	}
	rule.UpdatedAt = now
	rule.SyncKey = ComputeAutomationSyncKey(rule)
	b, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	en := 0
	if rule.Enabled {
		en = 1
	}
	nextStr := ""
	if rule.NextRunAt != nil && !rule.NextRunAt.IsZero() {
		nextStr = rule.NextRunAt.UTC().Format(time.RFC3339)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO automations(id, name, enabled, next_run_at, sync_key, payload_json, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			enabled = excluded.enabled,
			next_run_at = excluded.next_run_at,
			sync_key = excluded.sync_key,
			payload_json = excluded.payload_json,
			updated_at = excluded.updated_at
	`, rule.ID, rule.Name, en, nextStr, rule.SyncKey, string(b), rule.CreatedAt.UTC().Format(time.RFC3339), rule.UpdatedAt.UTC().Format(time.RFC3339))
	if err != nil {
		return err
	}
	if err := s.recordAutomationOpTx(ctx, tx, rule); err != nil {
		return err
	}
	return s.commitTxWith(tx, s.invalidateAutomationsCache)
}

// DeleteAutomation removes an AutomationRule and its run history, returning linked task IDs for cleanup.
func (s *Store) DeleteAutomation(ctx context.Context, id string) ([]string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer s.rollbackTx(tx)
	var syncKey string
	err = tx.QueryRowContext(ctx, `SELECT sync_key FROM automations WHERE id = ?`, id).Scan(&syncKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(syncKey) == "" {
		syncKey = "auto:" + id
	}
	var taskIDs []string
	if rows, rErr := tx.QueryContext(ctx, `SELECT task_id FROM automation_runs WHERE automation_id = ?`, id); rErr == nil {
		for rows.Next() {
			var tid string
			if rows.Scan(&tid) == nil && strings.TrimSpace(tid) != "" {
				taskIDs = append(taskIDs, strings.TrimSpace(tid))
			}
		}
		_ = rows.Close()
	}
	_, _ = tx.ExecContext(ctx, `DELETE FROM automation_runs WHERE automation_id = ?`, id)
	res, err := tx.ExecContext(ctx, `DELETE FROM automations WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return taskIDs, nil
	}
	if err := s.recordTombstoneAndOpTx(ctx, tx, "automation", syncKey, time.Now().UTC()); err != nil {
		return nil, err
	}
	if err := s.commitTxWith(tx, s.invalidateAutomationsCache); err != nil {
		return nil, err
	}
	return taskIDs, nil
}

// SaveAutomationRun upserts one AutomationRun history record.
func (s *Store) SaveAutomationRun(ctx context.Context, run domain.AutomationRun) error {
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	b, err := json.Marshal(run)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO automation_runs(id, automation_id, task_id, status, started_at, payload_json)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			task_id = excluded.task_id,
			status = excluded.status,
			payload_json = excluded.payload_json
	`, run.ID, run.AutomationID, run.TaskID, run.Status, run.StartedAt.UTC().Format(time.RFC3339), string(b))
	if err != nil {
		return err
	}
	if err := s.recordAutomationRunOpTx(ctx, tx, run); err != nil {
		return err
	}
	return s.commitTx(tx)
}

// ListAutomationRuns returns recent execution runs (optionally filtered by automationID), ordered newest first.
func (s *Store) ListAutomationRuns(ctx context.Context, automationID string, limit int) ([]domain.AutomationRun, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	automationID = strings.TrimSpace(automationID)
	var (
		rows *sql.Rows
		err  error
	)
	if automationID != "" {
		rows, err = s.rdb().QueryContext(ctx, `SELECT payload_json FROM automation_runs WHERE automation_id = ? ORDER BY started_at DESC LIMIT ?`, automationID, limit)
	} else {
		rows, err = s.rdb().QueryContext(ctx, `SELECT payload_json FROM automation_runs ORDER BY started_at DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.AutomationRun, 0, min(limit, 32))
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		var run domain.AutomationRun
		if json.Unmarshal([]byte(raw), &run) == nil && run.ID != "" {
			out = append(out, run)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// GetAutomationRunByTask finds the latest AutomationRun linked to a dispatched taskID.
func (s *Store) GetAutomationRunByTask(ctx context.Context, taskID string) (*domain.AutomationRun, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, nil
	}
	var raw string
	err := s.rdb().QueryRowContext(ctx, `SELECT payload_json FROM automation_runs WHERE task_id = ? ORDER BY started_at DESC LIMIT 1`, taskID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var run domain.AutomationRun
	if err := json.Unmarshal([]byte(raw), &run); err != nil {
		return nil, err
	}
	return &run, nil
}

// DeleteAutomationRun deletes a single non-running run record by ID and returns its automationID & linked taskID.
func (s *Store) DeleteAutomationRun(ctx context.Context, runID string) (string, string, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return "", "", nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer s.rollbackTx(tx)

	var autoID, taskID, status string
	err = tx.QueryRowContext(ctx, `SELECT automation_id, task_id, status FROM automation_runs WHERE id = ?`, runID).Scan(&autoID, &taskID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if strings.EqualFold(strings.TrimSpace(status), "running") {
		return "", "", errors.New("正在运行中的执行记录不可删除，请先中止任务")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_runs WHERE id = ?`, runID); err != nil {
		return "", "", err
	}
	if err := s.recordAutomationRunDeleteOpsTx(ctx, tx, []automationRunDeleteRef{{RunID: runID, AutomationID: autoID}}); err != nil {
		return "", "", err
	}
	if err := s.commitTx(tx); err != nil {
		return "", "", err
	}
	return strings.TrimSpace(autoID), strings.TrimSpace(taskID), nil
}

// DeleteAutomationRuns deletes multiple non-running execution runs by ID in a single transaction.
// Running records are safely skipped. Returns deleted count, touched automation IDs, and linked task IDs.
func (s *Store) DeleteAutomationRuns(ctx context.Context, runIDs []string) (int, []string, []string, error) {
	seen := make(map[string]bool, len(runIDs))
	cleanIDs := make([]string, 0, len(runIDs))
	for _, raw := range runIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		cleanIDs = append(cleanIDs, id)
	}
	if len(cleanIDs) == 0 {
		return 0, nil, nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	defer s.rollbackTx(tx)

	placeholders := strings.Repeat("?,", len(cleanIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, len(cleanIDs))
	for i, id := range cleanIDs {
		args[i] = id
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, automation_id, task_id FROM automation_runs WHERE status != 'running' AND id IN (`+placeholders+`)`,
		args...,
	)
	if err != nil {
		return 0, nil, nil, err
	}
	var refs []automationRunDeleteRef
	var delArgs []any
	autoSeen := make(map[string]bool)
	var autoIDs []string
	var taskIDs []string
	for rows.Next() {
		var rid, aid, tid string
		if rows.Scan(&rid, &aid, &tid) == nil && rid != "" {
			rid = strings.TrimSpace(rid)
			aid = strings.TrimSpace(aid)
			tid = strings.TrimSpace(tid)
			refs = append(refs, automationRunDeleteRef{RunID: rid, AutomationID: aid})
			delArgs = append(delArgs, rid)
			if aid != "" && !autoSeen[aid] {
				autoSeen[aid] = true
				autoIDs = append(autoIDs, aid)
			}
			if tid != "" {
				taskIDs = append(taskIDs, tid)
			}
		}
	}
	rows.Close()
	if len(refs) == 0 {
		return 0, nil, nil, nil
	}
	delPH := strings.Repeat("?,", len(delArgs))
	delPH = delPH[:len(delPH)-1]
	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_runs WHERE id IN (`+delPH+`)`, delArgs...); err != nil {
		return 0, nil, nil, err
	}
	if err := s.recordAutomationRunDeleteOpsTx(ctx, tx, refs); err != nil {
		return 0, nil, nil, err
	}
	if err := s.commitTx(tx); err != nil {
		return 0, nil, nil, err
	}
	return len(refs), autoIDs, taskIDs, nil
}

// ClearAutomationRuns deletes all non-running execution runs (for one rule or globally when automationID == "").
// Returns deleted count and linked task IDs so callers can clean up orphaned automation tasks.
func (s *Store) ClearAutomationRuns(ctx context.Context, automationID string) (int, []string, error) {
	automationID = strings.TrimSpace(automationID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer s.rollbackTx(tx)

	var rows *sql.Rows
	if automationID != "" {
		rows, err = tx.QueryContext(ctx, `SELECT id, automation_id, task_id FROM automation_runs WHERE automation_id = ? AND status != 'running'`, automationID)
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT id, automation_id, task_id FROM automation_runs WHERE status != 'running'`)
	}
	if err != nil {
		return 0, nil, err
	}
	var refs []automationRunDeleteRef
	var taskIDs []string
	for rows.Next() {
		var rid, aid, tid string
		if rows.Scan(&rid, &aid, &tid) == nil && rid != "" {
			refs = append(refs, automationRunDeleteRef{RunID: rid, AutomationID: aid})
			if tid = strings.TrimSpace(tid); tid != "" {
				taskIDs = append(taskIDs, tid)
			}
		}
	}
	rows.Close()
	if len(refs) == 0 {
		return 0, nil, nil
	}
	if automationID != "" {
		_, err = tx.ExecContext(ctx, `DELETE FROM automation_runs WHERE automation_id = ? AND status != 'running'`, automationID)
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM automation_runs WHERE status != 'running'`)
	}
	if err != nil {
		return 0, nil, err
	}
	if err := s.recordAutomationRunDeleteOpsTx(ctx, tx, refs); err != nil {
		return 0, nil, err
	}
	if err := s.commitTx(tx); err != nil {
		return 0, nil, err
	}
	return len(refs), taskIDs, nil
}

// PruneAutomationRuns enforces per-rule retention limits (maxRuns count and/or maxDays age)
// on finished (non-running) runs for automationID, returning deleted count and linked task IDs.
func (s *Store) PruneAutomationRuns(ctx context.Context, automationID string, maxRuns, maxDays int, now time.Time) (int, []string, error) {
	automationID = strings.TrimSpace(automationID)
	if automationID == "" || (maxRuns <= 0 && maxDays <= 0) {
		return 0, nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := time.Time{}
	if maxDays > 0 {
		cutoff = now.UTC().Add(-time.Duration(maxDays) * 24 * time.Hour)
	}
	rows, err := s.rdb().QueryContext(ctx,
		`SELECT id, task_id, started_at FROM automation_runs WHERE automation_id = ? AND status != 'running' ORDER BY started_at DESC, id DESC`,
		automationID,
	)
	if err != nil {
		return 0, nil, err
	}
	var toDeleteIDs []string
	var toDeleteTasks []string
	idx := 0
	for rows.Next() {
		var rid, tid, startedStr string
		if rows.Scan(&rid, &tid, &startedStr) != nil || rid == "" {
			continue
		}
		overCount := maxRuns > 0 && idx >= maxRuns
		overAge := false
		if !cutoff.IsZero() {
			if ts, pErr := time.Parse(time.RFC3339, strings.TrimSpace(startedStr)); pErr == nil && ts.Before(cutoff) {
				overAge = true
			}
		}
		if overCount || overAge {
			toDeleteIDs = append(toDeleteIDs, rid)
			if tid = strings.TrimSpace(tid); tid != "" {
				toDeleteTasks = append(toDeleteTasks, tid)
			}
		}
		idx++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, nil, err
	}
	rows.Close()
	if len(toDeleteIDs) == 0 {
		return 0, nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer s.rollbackTx(tx)
	stmt, err := tx.PrepareContext(ctx, `DELETE FROM automation_runs WHERE id = ?`)
	if err != nil {
		return 0, nil, err
	}
	refs := make([]automationRunDeleteRef, 0, len(toDeleteIDs))
	for _, rid := range toDeleteIDs {
		if _, err := stmt.ExecContext(ctx, rid); err != nil {
			_ = stmt.Close()
			return 0, nil, err
		}
		refs = append(refs, automationRunDeleteRef{RunID: rid, AutomationID: automationID})
	}
	_ = stmt.Close()
	if err := s.recordAutomationRunDeleteOpsTx(ctx, tx, refs); err != nil {
		return 0, nil, err
	}
	if err := s.commitTx(tx); err != nil {
		return 0, nil, err
	}
	return len(toDeleteIDs), toDeleteTasks, nil
}
