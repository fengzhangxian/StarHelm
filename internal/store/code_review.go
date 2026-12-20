package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"starhelm/internal/domain"
)

func codeReviewRepoKey(repoID, repoName string) string {
	if s := strings.TrimSpace(repoID); s != "" {
		return strings.ToLower(s)
	}
	return strings.ToLower(strings.TrimSpace(repoName))
}

// ListCodeReviews returns persisted code review items ordered by most recently updated first.
func (s *Store) ListCodeReviews(ctx context.Context, limit int) ([]domain.CodeReviewItem, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var out []domain.CodeReviewItem
	err := s.withCodeReviewCache(ctx, func(st *codeReviewCacheState) {
		n := len(st.ordered)
		if n > limit {
			n = limit
		}
		out = make([]domain.CodeReviewItem, n)
		for i := 0; i < n; i++ {
			out[i] = cloneCodeReviewItem(st.ordered[i])
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListActiveCodeReviews returns all rows currently in reviewing or queued status regardless of table size.
func (s *Store) ListActiveCodeReviews(ctx context.Context) ([]domain.CodeReviewItem, error) {
	var out []domain.CodeReviewItem
	err := s.withCodeReviewCache(ctx, func(st *codeReviewCacheState) {
		for i := range st.ordered {
			if st.ordered[i].Status == domain.CRStatusReviewing || st.ordered[i].Status == domain.CRStatusQueued {
				out = append(out, cloneCodeReviewItem(st.ordered[i]))
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetCodeReview loads one CodeReviewItem by ID (returns nil, nil if not found).
func (s *Store) GetCodeReview(ctx context.Context, id string) (*domain.CodeReviewItem, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	var out *domain.CodeReviewItem
	err := s.withCodeReviewCache(ctx, func(st *codeReviewCacheState) {
		if idx, ok := st.byID[id]; ok {
			cp := cloneCodeReviewItem(st.ordered[idx])
			out = &cp
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetCodeReviewByMR looks up an existing CodeReviewItem by repository key (repoID or repoName) and MR localId.
func (s *Store) GetCodeReviewByMR(ctx context.Context, repoID, repoName, localID string) (*domain.CodeReviewItem, error) {
	localID = strings.TrimSpace(localID)
	if localID == "" {
		return nil, nil
	}
	keys := make([]string, 0, 2)
	if k1 := strings.ToLower(strings.TrimSpace(repoID)); k1 != "" {
		keys = append(keys, k1)
	}
	if k2 := strings.ToLower(strings.TrimSpace(repoName)); k2 != "" && (len(keys) == 0 || keys[0] != k2) {
		keys = append(keys, k2)
	}
	if len(keys) == 0 {
		return nil, nil
	}
	var out *domain.CodeReviewItem
	err := s.withCodeReviewCache(ctx, func(st *codeReviewCacheState) {
		for _, k := range keys {
			if idx, ok := st.byMR[crMRKey{RepoKey: k, LocalID: localID}]; ok {
				cp := cloneCodeReviewItem(st.ordered[idx])
				out = &cp
				return
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpsertCodeReview persists a CodeReviewItem atomically (deduped by id and repo_key+local_id).
func (s *Store) UpsertCodeReview(ctx context.Context, item domain.CodeReviewItem) error {
	item.ID = strings.TrimSpace(item.ID)
	if item.ID == "" {
		return fmt.Errorf("code review id is required")
	}
	now := time.Now().UTC()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = now
	}
	rk := codeReviewRepoKey(item.RepoID, item.RepoName)
	localID := strings.TrimSpace(item.LocalID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	// Avoid UNIQUE(repo_key, local_id) collision when concurrent sync/manual trigger generated a second ID for the same MR.
	var prevRaw string
	if rk != "" && localID != "" {
		var existingID string
		if qErr := tx.QueryRowContext(ctx, `SELECT id, payload_json FROM code_review_items WHERE repo_key = ? AND local_id = ?`, rk, localID).Scan(&existingID, &prevRaw); qErr == nil && existingID != "" && existingID != item.ID {
			item.ID = existingID
		}
	}
	if prevRaw == "" {
		_ = tx.QueryRowContext(ctx, `SELECT payload_json FROM code_review_items WHERE id = ?`, item.ID).Scan(&prevRaw)
	}
	item.SyncKey = ComputeCodeReviewSyncKey(item)
	mrUpd := ""
	if item.MRUpdatedAt != nil && !item.MRUpdatedAt.IsZero() {
		mrUpd = item.MRUpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO code_review_items (id, repo_key, local_id, sync_key, status, mr_updated_at, updated_at, payload_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			repo_key = excluded.repo_key,
			local_id = excluded.local_id,
			sync_key = excluded.sync_key,
			status = excluded.status,
			mr_updated_at = excluded.mr_updated_at,
			updated_at = excluded.updated_at,
			payload_json = excluded.payload_json`,
		item.ID, rk, localID, item.SyncKey, string(item.Status), mrUpd, item.UpdatedAt.UTC().Format(time.RFC3339Nano), string(raw))
	if err != nil {
		return err
	}
	if !codeReviewSemanticallyEqual(prevRaw, item) {
		if err := s.recordCodeReviewOpTx(ctx, tx, item); err != nil {
			return err
		}
	}
	return s.commitTxWith(tx, s.invalidateCodeReviewsCache)
}

func codeReviewSemanticallyEqual(prevRaw string, next domain.CodeReviewItem) bool {
	if strings.TrimSpace(prevRaw) == "" {
		return false
	}
	var prev domain.CodeReviewItem
	if err := json.Unmarshal([]byte(prevRaw), &prev); err != nil {
		return false
	}
	normalize := func(x domain.CodeReviewItem) string {
		x.CreatedAt = time.Time{}
		x.UpdatedAt = time.Time{}
		x.LastSyncedAt = nil
		x.RepoPath = ""
		x.InspectedLocalRepo = ""
		x.SyncKey = ""
		x.DiffPreview = ""
		x.Stage = ""
		x.ProgressText = ""
		x.CompletedBatches = 0
		x.TotalBatches = 0
		b, _ := json.Marshal(x)
		return string(b)
	}
	return normalize(prev) == normalize(next)
}

// DeleteCodeReview removes a persisted CodeReviewItem by ID.
func (s *Store) DeleteCodeReview(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	var syncKey string
	_ = tx.QueryRowContext(ctx, `SELECT sync_key FROM code_review_items WHERE id = ?`, id).Scan(&syncKey)
	if _, err := tx.ExecContext(ctx, `DELETE FROM code_review_items WHERE id = ?`, id); err != nil {
		return err
	}
	if strings.TrimSpace(syncKey) != "" {
		if err := s.recordTombstoneAndOpTx(ctx, tx, "code_review", syncKey, time.Now().UTC()); err != nil {
			return err
		}
	}
	return s.commitTxWith(tx, s.invalidateCodeReviewsCache)
}

// CountCodeReviewStats computes fast summary counts directly from the write-through cache.
func (s *Store) CountCodeReviewStats(ctx context.Context) (total, pending, passed, issues, running, queued int, err error) {
	err = s.withCodeReviewCache(ctx, func(st *codeReviewCacheState) {
		total = st.total
		pending = st.pending
		passed = st.passed
		issues = st.issues
		running = st.running
		queued = st.queued
	})
	return total, pending, passed, issues, running, queued, err
}
