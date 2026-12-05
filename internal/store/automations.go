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
	rows, err := s.rdb().QueryContext(ctx, `SELECT payload_json FROM automations ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.AutomationRule, 0, 16)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		var r domain.AutomationRule
		if json.Unmarshal([]byte(raw), &r) == nil && r.ID != "" {
			out = append(out, r)
		}
	}
	return out, nil
}

// GetAutomation fetches a single automation rule by ID.
func (s *Store) GetAutomation(ctx context.Context, id string) (*domain.AutomationRule, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	var raw string
	err := s.rdb().QueryRowContext(ctx, `SELECT payload_json FROM automations WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r domain.AutomationRule
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// SaveAutomation upserts an AutomationRule.
func (s *Store) SaveAutomation(ctx context.Context, rule domain.AutomationRule) error {
	now := time.Now().UTC()
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = now
	}
	rule.UpdatedAt = now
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
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO automations(id, name, enabled, next_run_at, payload_json, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			enabled = excluded.enabled,
			next_run_at = excluded.next_run_at,
			payload_json = excluded.payload_json,
			updated_at = excluded.updated_at
	`, rule.ID, rule.Name, en, nextStr, string(b), rule.CreatedAt.UTC().Format(time.RFC3339), rule.UpdatedAt.UTC().Format(time.RFC3339))
	return err
}

// DeleteAutomation removes an AutomationRule and its run history.
func (s *Store) DeleteAutomation(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM automation_runs WHERE automation_id = ?`, id)
	_, err := s.db.ExecContext(ctx, `DELETE FROM automations WHERE id = ?`, id)
	return err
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
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO automation_runs(id, automation_id, task_id, status, started_at, payload_json)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			task_id = excluded.task_id,
			status = excluded.status,
			payload_json = excluded.payload_json
	`, run.ID, run.AutomationID, run.TaskID, run.Status, run.StartedAt.UTC().Format(time.RFC3339), string(b))
	return err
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
