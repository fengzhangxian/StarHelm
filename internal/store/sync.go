package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"starhelm/internal/buildinfo"
	"starhelm/internal/domain"

	"github.com/google/uuid"
)

// WriteOrigin distinguishes locally-authored mutations from remote sync materializations
// so OriginRemoteSync writes never generate echo sync_ops.
type WriteOrigin string

const (
	OriginLocal      WriteOrigin = "local"
	OriginRemoteSync WriteOrigin = "remote_sync"
)

type writeOriginContextKey struct{}

// WithWriteOrigin attaches a WriteOrigin to ctx.
func WithWriteOrigin(ctx context.Context, origin WriteOrigin) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if origin != OriginRemoteSync {
		origin = OriginLocal
	}
	return context.WithValue(ctx, writeOriginContextKey{}, origin)
}

// WriteOriginFromContext extracts WriteOrigin from ctx, defaulting to OriginLocal.
func WriteOriginFromContext(ctx context.Context) WriteOrigin {
	if ctx == nil {
		return OriginLocal
	}
	if v, ok := ctx.Value(writeOriginContextKey{}).(WriteOrigin); ok && v == OriginRemoteSync {
		return OriginRemoteSync
	}
	return OriginLocal
}

// SetSyncRecorder attaches (or clears when hostID=="" or nextHLC==nil) the single-transaction
// OpLog recorder hook on Store. When active, OriginLocal mutations atomically write sync_ops
// and update sync_field_clocks in the same SQLite transaction.
func (s *Store) SetSyncRecorder(hostID string, nextHLC func() string) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.syncHostID = strings.TrimSpace(hostID)
	s.syncNextHLC = nextHLC
}

// SetSyncWriteNotifier registers a non-blocking callback invoked whenever local unuploaded
// sync_ops are appended, waking the debounced uploader so cross-device sync stays sub-2s.
func (s *Store) SetSyncWriteNotifier(fn func()) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.syncWriteNotify = fn
}

// SetSyncCredentialsEnabled controls whether opt-in credential sync is active on this store.
func (s *Store) SetSyncCredentialsEnabled(enabled bool) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.syncCreds = enabled
}

func (s *Store) syncRecorder(ctx context.Context) (string, func() string, bool) {
	if WriteOriginFromContext(ctx) == OriginRemoteSync {
		return "", nil, false
	}
	s.syncMu.RLock()
	hostID := s.syncHostID
	nextHLC := s.syncNextHLC
	s.syncMu.RUnlock()
	if hostID == "" || nextHLC == nil {
		return "", nil, false
	}
	return hostID, nextHLC, true
}

func (s *Store) nextOpID(hlc, hostID string) string {
	seq := s.syncSeq.Add(1)
	return fmt.Sprintf("%s_%s_%d", hlc, hostID, seq)
}

// FormatHistoricalHLC formats a deterministic fixed-width HLC string using a record's real
// historical timestamp (physicalMs_hex16-counter_hex4-hostId).
func FormatHistoricalHLC(ts time.Time, counter uint16, hostID string) string {
	ms := int64(0)
	if !ts.IsZero() {
		ms = ts.UTC().UnixMilli()
		if ms < 0 {
			ms = 0
		}
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		hostID = "local"
	}
	return fmt.Sprintf("%016x-%04x-%s", uint64(ms), counter, hostID)
}

func parseHLCTime(hlc string) time.Time {
	return parseHLCTimeOrFallback(hlc, time.Now().UTC())
}

func parseHLCTimeOrFallback(hlc string, fallback time.Time) time.Time {
	parts := strings.SplitN(strings.TrimSpace(hlc), "-", 3)
	if len(parts) > 0 && len(parts[0]) == 16 {
		if ms, err := strconv.ParseUint(parts[0], 16, 64); err == nil && ms > 0 {
			return time.UnixMilli(int64(ms)).UTC()
		}
	}
	return fallback
}

// =========================================================================
// Hot SQLite Backups (VACUUM INTO) & Pre-Migration Safety
// =========================================================================

func sanitizeBackupToken(in, fallback string) string {
	in = strings.TrimSpace(in)
	if in == "" {
		return fallback
	}
	var b strings.Builder
	for _, r := range in {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_.")
	if out == "" {
		return fallback
	}
	return out
}

func (s *Store) vacuumBackup(ctx context.Context, prefix string, keep int) (string, error) {
	backupsDir := filepath.Join(s.rootDir, "backups")
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return "", fmt.Errorf("store: mkdir backups: %w", err)
	}
	ts := time.Now().UTC().Format("20060102-150405")
	dst := filepath.Join(backupsDir, fmt.Sprintf("%s-%s.sqlite", prefix, ts))
	if _, err := os.Stat(dst); err == nil {
		dst = filepath.Join(backupsDir, fmt.Sprintf("%s-%s-%09d.sqlite", prefix, ts, time.Now().UTC().Nanosecond()))
	}
	escaped := strings.ReplaceAll(filepath.ToSlash(dst), "'", "''")
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return "", fmt.Errorf("store: vacuum into %s: %w", dst, err)
	}
	pruneBackups(backupsDir, prefix+"-", keep)
	return dst, nil
}

func pruneBackups(backupsDir, prefix string, keep int) {
	if keep <= 0 {
		return
	}
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return
	}
	type bakFile struct {
		path    string
		modTime time.Time
		name    string
	}
	var files []bakFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".sqlite") {
			continue
		}
		info, iErr := e.Info()
		mt := time.Time{}
		if iErr == nil {
			mt = info.ModTime()
		}
		files = append(files, bakFile{
			path:    filepath.Join(backupsDir, name),
			modTime: mt,
			name:    name,
		})
	}
	if len(files) <= keep {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].modTime.Equal(files[j].modTime) {
			return files[i].modTime.After(files[j].modTime)
		}
		return files[i].name > files[j].name
	})
	for _, f := range files[keep:] {
		_ = os.Remove(f.path)
	}
}

// createPreSyncMigrationBackup creates a consistent hot backup before upgrading a pre-sync DB.
// Retains at most 3 latest starhelm-pre-sync-* backups.
func (s *Store) createPreSyncMigrationBackup(ctx context.Context) (string, error) {
	ver := sanitizeBackupToken(buildinfo.Version, "0")
	backupsDir := filepath.Join(s.rootDir, "backups")
	if err := os.MkdirAll(backupsDir, 0o755); err != nil {
		return "", fmt.Errorf("store: mkdir backups: %w", err)
	}
	ts := time.Now().UTC().Format("20060102-150405")
	dst := filepath.Join(backupsDir, fmt.Sprintf("starhelm-pre-sync-%s-%s.sqlite", ver, ts))
	if _, err := os.Stat(dst); err == nil {
		dst = filepath.Join(backupsDir, fmt.Sprintf("starhelm-pre-sync-%s-%s-%09d.sqlite", ver, ts, time.Now().UTC().Nanosecond()))
	}
	escaped := strings.ReplaceAll(filepath.ToSlash(dst), "'", "''")
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return "", fmt.Errorf("store: pre-sync vacuum into %s: %w", dst, err)
	}
	pruneBackups(backupsDir, "starhelm-pre-sync-", 3)
	return dst, nil
}

// CreateBackup executes a hot SQLite VACUUM INTO backup under <rootDir>/backups/ using the given label,
// retaining up to 5 latest backups for that label.
func (s *Store) CreateBackup(ctx context.Context, label string) (string, error) {
	tok := sanitizeBackupToken(label, "manual")
	return s.vacuumBackup(ctx, "starhelm-"+tok, 5)
}

// =========================================================================
// Idempotent Schema Migration, sync_key Calculation & Backfill
// =========================================================================

func (s *Store) hasTable(ctx context.Context, table string) bool {
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name)
	return err == nil && name == table
}

func (s *Store) hasColumn(ctx context.Context, table, col string) bool {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			if strings.EqualFold(name, col) {
				return true
			}
		}
	}
	return false
}

// ComputeTaskSyncKey returns the deterministic cross-host sync_key for a Task.
func ComputeTaskSyncKey(t domain.Task) string {
	if existing := strings.TrimSpace(t.SyncKey); existing != "" {
		return existing
	}
	switch t.Source {
	case domain.SourceYunxiao:
		ext := strings.TrimSpace(t.ExternalID)
		if ext != "" {
			return fmt.Sprintf("yunxiao:%s:%s", strings.TrimSpace(t.SourceOrgID), ext)
		}
	case domain.SourceDida:
		ext := strings.TrimSpace(t.ExternalID)
		if ext != "" {
			return "dida365:" + ext
		}
	case domain.SourceDingTalkDida:
		if anchor := strings.TrimSpace(t.DingTalkAnchor); anchor != "" {
			if strings.HasPrefix(anchor, "dingtalk:") {
				return anchor
			}
			return "dingtalk:" + anchor
		}
		if ext := strings.TrimSpace(t.ExternalID); ext != "" {
			return "dida365:" + ext
		}
	}
	if id := strings.TrimSpace(t.ID); id != "" {
		return "local:" + id
	}
	return "local:" + uuid.NewString()
}

// ComputeCodeReviewSyncKey returns the deterministic sync_key for a CodeReviewItem.
func ComputeCodeReviewSyncKey(item domain.CodeReviewItem) string {
	if existing := strings.TrimSpace(item.SyncKey); existing != "" {
		return existing
	}
	rk := codeReviewRepoKey(item.RepoID, item.RepoName)
	lid := strings.TrimSpace(item.LocalID)
	if rk != "" && lid != "" {
		return fmt.Sprintf("cr:%s:%s", rk, lid)
	}
	return "cr:" + strings.TrimSpace(item.ID)
}

// ComputeAutomationSyncKey returns the deterministic sync_key for an AutomationRule.
func ComputeAutomationSyncKey(rule domain.AutomationRule) string {
	if existing := strings.TrimSpace(rule.SyncKey); existing != "" {
		return existing
	}
	return "auto:" + strings.TrimSpace(rule.ID)
}

// ComputeChatSessionSyncKey returns the deterministic sync_key for a ChatSession.
func ComputeChatSessionSyncKey(sess domain.ChatSession) string {
	if existing := strings.TrimSpace(sess.SyncKey); existing != "" {
		return existing
	}
	return "chat:" + strings.TrimSpace(sess.ID)
}

// DeterministicBatchSyncKey computes an order-independent deterministic sync_key for a batch task
// from its constituent subtask sync_keys.
func DeterministicBatchSyncKey(subSyncKeys []string) string {
	seen := make(map[string]struct{}, len(subSyncKeys))
	uniq := make([]string, 0, len(subSyncKeys))
	for _, k := range subSyncKeys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		uniq = append(uniq, k)
	}
	sort.Strings(uniq)
	sum := sha256.Sum256([]byte(strings.Join(uniq, "\n")))
	return "batch:" + hex.EncodeToString(sum[:16])
}

// LifecycleBundleFromTask extracts the atomic 11-state lifecycle bundle from a Task.
func LifecycleBundleFromTask(t domain.Task) domain.LifecycleBundle {
	return domain.LifecycleBundle{
		Status:           t.Status,
		ShelvedFrom:      t.ShelvedFrom,
		ShelvedAt:        t.ShelvedAt,
		ShelvedUntil:     t.ShelvedUntil,
		EndedFrom:        t.EndedFrom,
		EndedAt:          t.EndedAt,
		ManuallyReopened: t.ManuallyReopened,
		ManuallyArchived: t.ManuallyArchived,
		CompletedAt:      t.CompletedAt,
	}
}

func applyLifecycleBundle(t *domain.Task, lb domain.LifecycleBundle) {
	t.Status = lb.Status
	t.ShelvedFrom = lb.ShelvedFrom
	t.ShelvedAt = lb.ShelvedAt
	t.ShelvedUntil = lb.ShelvedUntil
	t.EndedFrom = lb.EndedFrom
	t.EndedAt = lb.EndedAt
	t.ManuallyReopened = lb.ManuallyReopened
	t.ManuallyArchived = lb.ManuallyArchived
	t.CompletedAt = lb.CompletedAt
}

// migrateSyncSchema runs idempotent sync column additions, new table creations, deterministic
// sync_key backfill (resolving historical duplicate anchors into task_aliases), task_local_runtime
// backfill, and unique index creation.
func (s *Store) migrateSyncSchema(ctx context.Context) error {
	// 1. Add sync_key columns idempotently via PRAGMA table_info.
	for _, tbl := range []string{"tasks", "code_review_items", "automations", "chat_sessions"} {
		if !s.hasColumn(ctx, tbl, "sync_key") {
			if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN sync_key TEXT NOT NULL DEFAULT ''`, tbl)); err != nil {
				return fmt.Errorf("store: add sync_key to %s: %w", tbl, err)
			}
		}
	}

	// 2. Create all incremental sync tables from design doc Section 3.3.
	const syncDDL = `
CREATE TABLE IF NOT EXISTS sync_tombstones (
	entity_type TEXT NOT NULL,
	sync_key TEXT NOT NULL,
	deleted_hlc TEXT NOT NULL,
	deleted_at TEXT NOT NULL,
	PRIMARY KEY (entity_type, sync_key)
);

CREATE TABLE IF NOT EXISTS sync_space_meta (
	id TEXT PRIMARY KEY,
	space_id TEXT NOT NULL,
	group_epoch INTEGER NOT NULL DEFAULT 1,
	mailbox_kind TEXT NOT NULL,
	sync_credentials INTEGER NOT NULL DEFAULT 0,
	payload_json TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS task_local_runtime (
	task_id TEXT PRIMARY KEY,
	repo_path TEXT NOT NULL DEFAULT '',
	workspace_path TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	orca_pane_key TEXT NOT NULL DEFAULT '',
	orca_worktree_id TEXT NOT NULL DEFAULT '',
	local_worktree_dirty INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS task_runs (
	run_id TEXT PRIMARY KEY,
	sync_key TEXT NOT NULL,
	owner_host_id TEXT NOT NULL,
	owner_host_name TEXT NOT NULL,
	status TEXT NOT NULL,
	phase TEXT NOT NULL DEFAULT '',
	station_id TEXT NOT NULL DEFAULT '',
	repo_canonical_id TEXT NOT NULL DEFAULT '',
	branch_name TEXT NOT NULL DEFAULT '',
	base_commit_sha TEXT NOT NULL DEFAULT '',
	delta_blob_sha256 TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL,
	heartbeat_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_task_runs_sync_key ON task_runs(sync_key, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_task_runs_status_upd ON task_runs(status, updated_at DESC);

CREATE TABLE IF NOT EXISTS sync_ops (
	op_id TEXT PRIMARY KEY,
	hlc TEXT NOT NULL,
	host_id TEXT NOT NULL,
	entity_type TEXT NOT NULL,
	entity_key TEXT NOT NULL,
	field TEXT NOT NULL,
	op_kind TEXT NOT NULL,
	value_json TEXT NOT NULL,
	uploaded INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sync_ops_pending ON sync_ops(uploaded, hlc);
CREATE INDEX IF NOT EXISTS idx_sync_ops_entity ON sync_ops(entity_type, entity_key, field);
CREATE INDEX IF NOT EXISTS idx_sync_ops_prune ON sync_ops(uploaded, created_at) WHERE uploaded = 1;

CREATE TABLE IF NOT EXISTS sync_field_clocks (
	entity_type TEXT NOT NULL,
	entity_key TEXT NOT NULL,
	field TEXT NOT NULL,
	hlc TEXT NOT NULL,
	PRIMARY KEY (entity_type, entity_key, field)
);

CREATE TABLE IF NOT EXISTS task_aliases (
	alias_key TEXT PRIMARY KEY,
	canonical_key TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	hlc TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sync_cursors (
	host_id TEXT PRIMARY KEY,
	host_name TEXT NOT NULL DEFAULT '',
	last_chunk TEXT NOT NULL DEFAULT '',
	last_snapshot TEXT NOT NULL DEFAULT '',
	last_seen_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS local_repo_mappings (
	repo_canonical_id TEXT PRIMARY KEY,
	repo_name TEXT NOT NULL,
	local_path TEXT NOT NULL,
	wip_branch_mode TEXT NOT NULL DEFAULT 'off',
	updated_at TEXT NOT NULL
);
`
	if _, err := s.db.ExecContext(ctx, syncDDL); err != nil {
		return fmt.Errorf("store: migrate sync tables: %w", err)
	}

	// Ensure payload_json exists on sync_space_meta if table predated this migration.
	if !s.hasColumn(ctx, "sync_space_meta", "payload_json") {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE sync_space_meta ADD COLUMN payload_json TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("store: add payload_json to sync_space_meta: %w", err)
		}
	}
	// Ensure blob_sha256 exists on task_attachments so orphan blob GC never re-hashes disk files.
	if !s.hasColumn(ctx, "task_attachments", "blob_sha256") {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE task_attachments ADD COLUMN blob_sha256 TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("store: add blob_sha256 to task_attachments: %w", err)
		}
	}

	// 3. Backfill deterministic sync_key & task_local_runtime before creating UNIQUE indexes.
	if err := s.backfillTasksSyncKeyAndRuntime(ctx); err != nil {
		return err
	}
	if err := s.backfillCodeReviewsSyncKey(ctx); err != nil {
		return err
	}
	if err := s.backfillAutomationsSyncKey(ctx); err != nil {
		return err
	}
	if err := s.backfillChatSessionsSyncKey(ctx); err != nil {
		return err
	}

	// 4. Create unique indexes safely after deduplication & backfill.
	const idxDDL = `
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_sync_key ON tasks(sync_key) WHERE sync_key != '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_code_reviews_sync_key ON code_review_items(sync_key) WHERE sync_key != '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_automations_sync_key ON automations(sync_key) WHERE sync_key != '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_chat_sessions_sync_key ON chat_sessions(sync_key) WHERE sync_key != '';
`
	if _, err := s.db.ExecContext(ctx, idxDDL); err != nil {
		return fmt.Errorf("store: create sync_key unique indexes: %w", err)
	}
	return nil
}

func (s *Store) backfillTasksSyncKeyAndRuntime(ctx context.Context) error {
	// Quick check: do any tasks lack sync_key, or lack task_local_runtime backfill?
	var missingSync, missingRuntime int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE sync_key = ''`).Scan(&missingSync)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks t LEFT JOIN task_local_runtime r ON r.task_id = t.id WHERE r.task_id IS NULL`).Scan(&missingRuntime)
	if missingSync == 0 && missingRuntime == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin tasks backfill: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	type rowItem struct {
		id        string
		syncKey   string
		updatedAt string
		task      domain.Task
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, sync_key, payload_json, updated_at FROM tasks`)
	if err != nil {
		return fmt.Errorf("store: query tasks backfill: %w", err)
	}
	var all []rowItem
	for rows.Next() {
		var id, sk, raw, upd string
		if err := rows.Scan(&id, &sk, &raw, &upd); err != nil {
			continue
		}
		var t domain.Task
		if json.Unmarshal([]byte(raw), &t) != nil {
			t.ID = id
		}
		if t.ID == "" {
			t.ID = id
		}
		all = append(all, rowItem{id: id, syncKey: strings.TrimSpace(sk), updatedAt: upd, task: t})
	}
	_ = rows.Close()

	// Group by desired sync_key to detect duplicates (e.g., duplicate DingTalk anchors in old DBs).
	groups := make(map[string][]int, len(all))
	usedKeys := make(map[string]bool, len(all))
	for i := range all {
		desired := all[i].syncKey
		if desired == "" {
			desired = ComputeTaskSyncKey(all[i].task)
		}
		groups[desired] = append(groups[desired], i)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	for desired, indices := range groups {
		if len(indices) == 1 {
			usedKeys[desired] = true
			continue
		}
		// Keep canonical/newest row: prefer non-archived over archived, then newest UpdatedAt, then smallest ID.
		sort.Slice(indices, func(a, b int) bool {
			ta := all[indices[a]].task
			tb := all[indices[b]].task
			aArch := ta.Status == domain.StatusArchived
			bArch := tb.Status == domain.StatusArchived
			if aArch != bArch {
				return !aArch
			}
			if !ta.UpdatedAt.Equal(tb.UpdatedAt) {
				return ta.UpdatedAt.After(tb.UpdatedAt)
			}
			if all[indices[a]].updatedAt != all[indices[b]].updatedAt {
				return all[indices[a]].updatedAt > all[indices[b]].updatedAt
			}
			return ta.ID < tb.ID
		})
		usedKeys[desired] = true
		groups[desired] = indices
	}

	// Plan final unique sync_keys and duplicate aliases first, then apply in two phases
	// (Phase 1: clear changing sync_keys to '' to release partial UNIQUE index slots;
	//  Phase 2: write final unique sync_keys & aliases) so rank-0 rows can never collide with
	//  rank-1 rows that already hold the same sync_key in an existing DB!
	type plannedTaskUpdate struct {
		idx      int
		finalKey string
		aliasOf  string
		rank     int
	}
	var updates []plannedTaskUpdate
	for desired, indices := range groups {
		for rank, idx := range indices {
			item := &all[idx]
			finalKey := desired
			aliasOf := ""
			needTaskUpdate := item.syncKey != desired || item.task.SyncKey != desired
			if rank > 0 {
				// Duplicate row: allocate a unique alias key, record in task_aliases, and archive duplicate.
				aliasKey := ""
				if ext := strings.TrimSpace(item.task.ExternalID); ext != "" {
					cand := "dida365:" + ext
					if item.task.Source == domain.SourceYunxiao {
						cand = fmt.Sprintf("yunxiao:%s:%s:dup:%s", strings.TrimSpace(item.task.SourceOrgID), ext, item.id)
					}
					if !usedKeys[cand] {
						aliasKey = cand
					}
				}
				if aliasKey == "" || usedKeys[aliasKey] {
					aliasKey = "dup:" + item.id
					for suffix := 1; usedKeys[aliasKey]; suffix++ {
						aliasKey = fmt.Sprintf("dup:%s:%d", item.id, suffix)
					}
				}
				usedKeys[aliasKey] = true
				finalKey = aliasKey
				aliasOf = desired
				item.task.Status = domain.StatusArchived
				needTaskUpdate = true
			}
			if needTaskUpdate {
				updates = append(updates, plannedTaskUpdate{
					idx:      idx,
					finalKey: finalKey,
					aliasOf:  aliasOf,
					rank:     rank,
				})
			}
		}
	}

	// Phase 1: release existing sync_keys for any row whose sync_key is changing.
	for _, u := range updates {
		item := &all[u.idx]
		if item.syncKey != "" && item.syncKey != u.finalKey {
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET sync_key = '' WHERE id = ?`, item.id); err != nil {
				return fmt.Errorf("store: release task sync_key %s: %w", item.id, err)
			}
		}
	}

	// Phase 2: write final unique sync_keys and duplicate aliases.
	for _, u := range updates {
		item := &all[u.idx]
		if u.aliasOf != "" {
			hlc := FormatHistoricalHLC(item.task.UpdatedAt, uint16(u.rank), "migration")
			if _, err := tx.ExecContext(ctx, `
INSERT INTO task_aliases(alias_key, canonical_key, reason, hlc) VALUES(?, ?, ?, ?)
ON CONFLICT(alias_key) DO UPDATE SET canonical_key = excluded.canonical_key, reason = excluded.reason, hlc = excluded.hlc
`, u.finalKey, u.aliasOf, "migration_duplicate_sync_key", hlc); err != nil {
				return fmt.Errorf("store: insert migration alias %s: %w", u.finalKey, err)
			}
		}
		item.task.SyncKey = u.finalKey
		b, mErr := json.Marshal(item.task)
		if mErr != nil {
			return fmt.Errorf("store: marshal migrated task %s: %w", item.id, mErr)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET sync_key = ?, status = ?, payload_json = ? WHERE id = ?`,
			u.finalKey, string(item.task.Status), string(b), item.id); err != nil {
			return fmt.Errorf("store: update task sync_key %s: %w", item.id, err)
		}
	}

	// Phase 3: backfill task_local_runtime rows (INSERT OR IGNORE so existing runtime data is preserved).
	for i := range all {
		item := &all[i]
		rtUpdated := item.updatedAt
		if rtUpdated == "" {
			rtUpdated = nowStr
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO task_local_runtime(task_id, repo_path, workspace_path, session_id, orca_pane_key, orca_worktree_id, local_worktree_dirty, updated_at)
VALUES(?, ?, ?, ?, ?, ?, 0, ?)
`, item.id, item.task.RepoPath, item.task.WorkspacePath, item.task.SessionID, item.task.OrcaPaneKey, item.task.OrcaWorktreeID, rtUpdated); err != nil {
			return fmt.Errorf("store: backfill task_local_runtime %s: %w", item.id, err)
		}
	}
	return tx.Commit()
}

func (s *Store) backfillCodeReviewsSyncKey(ctx context.Context) error {
	var missing int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM code_review_items WHERE sync_key = ''`).Scan(&missing)
	if missing == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id, repo_key, local_id, payload_json FROM code_review_items WHERE sync_key = ''`)
	if err != nil {
		return err
	}
	type crRow struct {
		id, rk, lid, raw string
	}
	var list []crRow
	for rows.Next() {
		var r crRow
		if rows.Scan(&r.id, &r.rk, &r.lid, &r.raw) == nil {
			list = append(list, r)
		}
	}
	_ = rows.Close()
	used := map[string]bool{}
	existingRows, _ := tx.QueryContext(ctx, `SELECT sync_key FROM code_review_items WHERE sync_key != ''`)
	if existingRows != nil {
		for existingRows.Next() {
			var k string
			if existingRows.Scan(&k) == nil && k != "" {
				used[k] = true
			}
		}
		_ = existingRows.Close()
	}
	for _, r := range list {
		var item domain.CodeReviewItem
		_ = json.Unmarshal([]byte(r.raw), &item)
		sk := ""
		if strings.TrimSpace(r.rk) != "" && strings.TrimSpace(r.lid) != "" {
			sk = fmt.Sprintf("cr:%s:%s", strings.TrimSpace(r.rk), strings.TrimSpace(r.lid))
		} else {
			sk = "cr:" + strings.TrimSpace(r.id)
		}
		if used[sk] {
			sk = sk + ":" + strings.TrimSpace(r.id)
		}
		used[sk] = true
		item.SyncKey = sk
		if b, mErr := json.Marshal(item); mErr == nil {
			_, _ = tx.ExecContext(ctx, `UPDATE code_review_items SET sync_key = ?, payload_json = ? WHERE id = ?`, sk, string(b), r.id)
		} else {
			_, _ = tx.ExecContext(ctx, `UPDATE code_review_items SET sync_key = ? WHERE id = ?`, sk, r.id)
		}
	}
	return tx.Commit()
}

func (s *Store) backfillAutomationsSyncKey(ctx context.Context) error {
	var missing int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM automations WHERE sync_key = ''`).Scan(&missing)
	if missing == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id, payload_json FROM automations WHERE sync_key = ''`)
	if err != nil {
		return err
	}
	type aRow struct {
		id, raw string
	}
	var list []aRow
	for rows.Next() {
		var r aRow
		if rows.Scan(&r.id, &r.raw) == nil {
			list = append(list, r)
		}
	}
	_ = rows.Close()
	for _, r := range list {
		var rule domain.AutomationRule
		_ = json.Unmarshal([]byte(r.raw), &rule)
		sk := "auto:" + strings.TrimSpace(r.id)
		rule.SyncKey = sk
		if b, mErr := json.Marshal(rule); mErr == nil {
			_, _ = tx.ExecContext(ctx, `UPDATE automations SET sync_key = ?, payload_json = ? WHERE id = ?`, sk, string(b), r.id)
		} else {
			_, _ = tx.ExecContext(ctx, `UPDATE automations SET sync_key = ? WHERE id = ?`, sk, r.id)
		}
	}
	return tx.Commit()
}

func (s *Store) backfillChatSessionsSyncKey(ctx context.Context) error {
	var missing int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_sessions WHERE sync_key = ''`).Scan(&missing)
	if missing == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id, payload_json FROM chat_sessions WHERE sync_key = ''`)
	if err != nil {
		return err
	}
	type cRow struct {
		id, raw string
	}
	var list []cRow
	for rows.Next() {
		var r cRow
		if rows.Scan(&r.id, &r.raw) == nil {
			list = append(list, r)
		}
	}
	_ = rows.Close()
	for _, r := range list {
		var sess domain.ChatSession
		_ = json.Unmarshal([]byte(r.raw), &sess)
		sk := "chat:" + strings.TrimSpace(r.id)
		sess.SyncKey = sk
		if b, mErr := json.Marshal(sess); mErr == nil {
			_, _ = tx.ExecContext(ctx, `UPDATE chat_sessions SET sync_key = ?, payload_json = ? WHERE id = ?`, sk, string(b), r.id)
		} else {
			_, _ = tx.ExecContext(ctx, `UPDATE chat_sessions SET sync_key = ? WHERE id = ?`, sk, r.id)
		}
	}
	return tx.Commit()
}

// =========================================================================
// Cross-Entity Reference Translation Helpers (task_id <-> sync_key)
// =========================================================================

// ResolveTaskIDBySyncKey resolves a canonical or aliased sync_key to its local tasks.id.
func (s *Store) ResolveTaskIDBySyncKey(ctx context.Context, syncKey string) (string, error) {
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" {
		return "", nil
	}
	canonical, err := s.ResolveCanonicalSyncKey(ctx, syncKey)
	if err != nil {
		return "", err
	}
	var id string
	err = s.rdb().QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, canonical).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		if canonical != syncKey {
			err = s.rdb().QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, syncKey).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return "", nil
			}
			return id, err
		}
		return "", nil
	}
	return id, err
}

// ResolveSyncKeyByTaskID resolves a local tasks.id to its deterministic sync_key.
func (s *Store) ResolveSyncKeyByTaskID(ctx context.Context, taskID string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return "", nil
	}
	var sk string
	err := s.rdb().QueryRowContext(ctx, `SELECT sync_key FROM tasks WHERE id = ?`, taskID).Scan(&sk)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sk, err
}

func resolveCanonicalSyncKeyTx(ctx context.Context, tx *sql.Tx, syncKey string) string {
	cur := strings.TrimSpace(syncKey)
	if cur == "" {
		return ""
	}
	seen := map[string]bool{cur: true}
	for i := 0; i < 8; i++ {
		var next string
		err := tx.QueryRowContext(ctx, `SELECT canonical_key FROM task_aliases WHERE alias_key = ?`, cur).Scan(&next)
		if err != nil || strings.TrimSpace(next) == "" || seen[next] {
			break
		}
		cur = strings.TrimSpace(next)
		seen[cur] = true
	}
	return cur
}

func resolveSyncKeyByTaskIDTx(ctx context.Context, tx *sql.Tx, taskID string) string {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ""
	}
	var sk string
	if err := tx.QueryRowContext(ctx, `SELECT sync_key FROM tasks WHERE id = ?`, taskID).Scan(&sk); err == nil && strings.TrimSpace(sk) != "" {
		return strings.TrimSpace(sk)
	}
	return taskID
}

func resolveSyncKeyByTaskIDCachedTx(ctx context.Context, tx *sql.Tx, taskID string, taskSyncByID map[string]string) string {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ""
	}
	if taskSyncByID != nil {
		if sk, ok := taskSyncByID[taskID]; ok && sk != "" {
			return sk
		}
		return taskID
	}
	return resolveSyncKeyByTaskIDTx(ctx, tx, taskID)
}

func resolveTaskIDBySyncKeyTx(ctx context.Context, tx *sql.Tx, syncKey string) string {
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" {
		return ""
	}
	canonical := resolveCanonicalSyncKeyTx(ctx, tx, syncKey)
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, canonical).Scan(&id); err == nil && id != "" {
		return id
	}
	if canonical != syncKey {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, syncKey).Scan(&id); err == nil && id != "" {
			return id
		}
	}
	return syncKey
}

// ensureUniqueTaskSyncKeyTx ensures task t has a sync_key that does not collide with another task row's sync_key.
// If another task already owns the desired sync_key (e.g. concurrent DingTalk duplicate), it records an alias
// mapping the fallback key to the canonical key so the UNIQUE index never fails.
func ensureUniqueTaskSyncKeyTx(ctx context.Context, tx *sql.Tx, t *domain.Task) (string, error) {
	desired := ComputeTaskSyncKey(*t)
	var ownerID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, desired).Scan(&ownerID)
	if err == nil && ownerID != "" && ownerID != t.ID {
		aliasKey := ""
		if ext := strings.TrimSpace(t.ExternalID); ext != "" {
			cand := "dida365:" + ext
			if t.Source == domain.SourceYunxiao {
				cand = fmt.Sprintf("yunxiao:%s:%s:dup:%s", strings.TrimSpace(t.SourceOrgID), ext, t.ID)
			}
			var tmp string
			if qErr := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, cand).Scan(&tmp); errors.Is(qErr, sql.ErrNoRows) || tmp == t.ID {
				aliasKey = cand
			}
		}
		if aliasKey == "" {
			aliasKey = "dup:" + t.ID
		}
		hlc := FormatHistoricalHLC(t.UpdatedAt, 0, "local")
		_, _ = tx.ExecContext(ctx, `
INSERT INTO task_aliases(alias_key, canonical_key, reason, hlc) VALUES(?, ?, ?, ?)
ON CONFLICT(alias_key) DO UPDATE SET canonical_key = excluded.canonical_key, reason = excluded.reason, hlc = excluded.hlc
`, aliasKey, desired, "duplicate_sync_key", hlc)
		t.SyncKey = aliasKey
		return aliasKey, nil
	}
	t.SyncKey = desired
	return desired, nil
}

func upsertTaskLocalRuntimeTx(ctx context.Context, tx *sql.Tx, t domain.Task) error {
	now := t.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO task_local_runtime(task_id, repo_path, workspace_path, session_id, orca_pane_key, orca_worktree_id, local_worktree_dirty, updated_at)
VALUES(?, ?, ?, ?, ?, ?, 0, ?)
ON CONFLICT(task_id) DO UPDATE SET
	repo_path = excluded.repo_path,
	workspace_path = excluded.workspace_path,
	session_id = excluded.session_id,
	orca_pane_key = excluded.orca_pane_key,
	orca_worktree_id = excluded.orca_worktree_id,
	updated_at = excluded.updated_at
`, t.ID, t.RepoPath, t.WorkspacePath, t.SessionID, t.OrcaPaneKey, t.OrcaWorktreeID, now.UTC().Format(time.RFC3339Nano))
	return err
}

func preserveLocalRuntimeFields(dst *domain.Task, existing *domain.Task) {
	if dst == nil || existing == nil {
		return
	}
	dst.RepoPath = existing.RepoPath
	dst.WorkspacePath = existing.WorkspacePath
	dst.SessionID = existing.SessionID
	dst.OrcaPaneKey = existing.OrcaPaneKey
	dst.OrcaSessionID = existing.OrcaSessionID
	dst.OrcaWorktreeID = existing.OrcaWorktreeID
	dst.OrcaResumeCmd = existing.OrcaResumeCmd
	dst.ActiveRunID = existing.ActiveRunID
	dst.Baseline = existing.Baseline
	dst.ElapsedSec = existing.ElapsedSec
	dst.LastOutputAt = existing.LastOutputAt
	dst.CheckpointWaitSec = existing.CheckpointWaitSec
}

// =========================================================================
// Sync CRUD Helpers (Section 3.3 Tables)
// =========================================================================

// GetSyncSpaceMeta loads the local database's Sync Space binding (nil, nil if unbound).
func (s *Store) GetSyncSpaceMeta(ctx context.Context) (*domain.SyncSpaceMeta, error) {
	var spaceID, mailboxKind, payload, updatedStr string
	var epoch, syncCreds int
	err := s.rdb().QueryRowContext(ctx, `
SELECT space_id, group_epoch, mailbox_kind, sync_credentials, payload_json, updated_at
FROM sync_space_meta WHERE id = 'self'`).Scan(&spaceID, &epoch, &mailboxKind, &syncCreds, &payload, &updatedStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var meta domain.SyncSpaceMeta
	if strings.TrimSpace(payload) != "" {
		if uErr := json.Unmarshal([]byte(payload), &meta); uErr != nil {
			return nil, uErr
		}
	}
	meta.SpaceID = spaceID
	meta.GroupEpoch = epoch
	meta.MailboxKind = mailboxKind
	meta.SyncCredentials = syncCreds != 0
	if meta.UpdatedAt.IsZero() && updatedStr != "" {
		meta.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedStr)
	}
	return &meta, nil
}

// SaveSyncSpaceMeta persists the local Sync Space binding atomically.
func (s *Store) SaveSyncSpaceMeta(ctx context.Context, meta domain.SyncSpaceMeta) error {
	if meta.UpdatedAt.IsZero() {
		meta.UpdatedAt = time.Now().UTC()
	}
	if meta.GroupEpoch <= 0 {
		meta.GroupEpoch = 1
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	sc := 0
	if meta.SyncCredentials {
		sc = 1
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO sync_space_meta(id, space_id, group_epoch, mailbox_kind, sync_credentials, payload_json, updated_at)
VALUES('self', ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	space_id = excluded.space_id,
	group_epoch = excluded.group_epoch,
	mailbox_kind = excluded.mailbox_kind,
	sync_credentials = excluded.sync_credentials,
	payload_json = excluded.payload_json,
	updated_at = excluded.updated_at
`, meta.SpaceID, meta.GroupEpoch, meta.MailboxKind, sc, string(raw), meta.UpdatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// DeleteSyncSpaceMeta removes the local Sync Space binding.
func (s *Store) DeleteSyncSpaceMeta(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sync_space_meta WHERE id = 'self'`)
	return err
}

// GetTaskLocalRuntime retrieves the machine-local execution fields for taskID (nil, nil if absent).
func (s *Store) GetTaskLocalRuntime(ctx context.Context, taskID string) (*domain.TaskLocalRuntime, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, nil
	}
	var rt domain.TaskLocalRuntime
	var dirty int
	var upd string
	err := s.rdb().QueryRowContext(ctx, `
SELECT task_id, repo_path, workspace_path, session_id, orca_pane_key, orca_worktree_id, local_worktree_dirty, updated_at
FROM task_local_runtime WHERE task_id = ?`, taskID).Scan(
		&rt.TaskID, &rt.RepoPath, &rt.WorkspacePath, &rt.SessionID, &rt.OrcaPaneKey, &rt.OrcaWorktreeID, &dirty, &upd,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rt.LocalWorktreeDirty = dirty != 0
	rt.UpdatedAt, _ = time.Parse(time.RFC3339Nano, upd)
	return &rt, nil
}

// SaveTaskLocalRuntime upserts machine-local execution fields for a task. Never emits sync_ops.
func (s *Store) SaveTaskLocalRuntime(ctx context.Context, rt domain.TaskLocalRuntime) error {
	rt.TaskID = strings.TrimSpace(rt.TaskID)
	if rt.TaskID == "" {
		return errors.New("store: task local runtime task_id is required")
	}
	if rt.UpdatedAt.IsZero() {
		rt.UpdatedAt = time.Now().UTC()
	}
	dirty := 0
	if rt.LocalWorktreeDirty {
		dirty = 1
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO task_local_runtime(task_id, repo_path, workspace_path, session_id, orca_pane_key, orca_worktree_id, local_worktree_dirty, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(task_id) DO UPDATE SET
	repo_path = excluded.repo_path,
	workspace_path = excluded.workspace_path,
	session_id = excluded.session_id,
	orca_pane_key = excluded.orca_pane_key,
	orca_worktree_id = excluded.orca_worktree_id,
	local_worktree_dirty = excluded.local_worktree_dirty,
	updated_at = excluded.updated_at
`, rt.TaskID, rt.RepoPath, rt.WorkspacePath, rt.SessionID, rt.OrcaPaneKey, rt.OrcaWorktreeID, dirty, rt.UpdatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// UpsertTaskRun persists a single-writer-per-run cross-host execution projection.
func (s *Store) UpsertTaskRun(ctx context.Context, run domain.TaskRunProjection) error {
	run.RunID = strings.TrimSpace(run.RunID)
	if run.RunID == "" {
		return errors.New("store: task run id is required")
	}
	now := time.Now().UTC()
	if run.HeartbeatAt.IsZero() {
		run.HeartbeatAt = now
	}
	if run.UpdatedAt.IsZero() {
		run.UpdatedAt = now
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := upsertTaskRunTx(ctx, tx, run); err != nil {
		return err
	}
	if hostID, nextHLC, ok := s.syncRecorder(ctx); ok {
		hlc := nextHLC()
		run.HLC = hlc
		if err := upsertTaskRunTx(ctx, tx, run); err != nil {
			return err
		}
		raw, mErr := json.Marshal(run)
		if mErr != nil {
			return mErr
		}
		op := domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "run",
			EntityKey:  run.RunID,
			Field:      "projection",
			OpKind:     "set",
			ValueJSON:  string(raw),
			CreatedAt:  now,
		}
		if err := s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func upsertTaskRunTx(ctx context.Context, tx *sql.Tx, run domain.TaskRunProjection) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO task_runs(
	run_id, sync_key, owner_host_id, owner_host_name, status, phase, station_id,
	repo_canonical_id, branch_name, base_commit_sha, delta_blob_sha256,
	payload_json, heartbeat_at, updated_at
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(run_id) DO UPDATE SET
	sync_key = excluded.sync_key,
	owner_host_id = excluded.owner_host_id,
	owner_host_name = excluded.owner_host_name,
	status = excluded.status,
	phase = excluded.phase,
	station_id = excluded.station_id,
	repo_canonical_id = excluded.repo_canonical_id,
	branch_name = excluded.branch_name,
	base_commit_sha = excluded.base_commit_sha,
	delta_blob_sha256 = excluded.delta_blob_sha256,
	payload_json = excluded.payload_json,
	heartbeat_at = excluded.heartbeat_at,
	updated_at = excluded.updated_at
`, run.RunID, run.SyncKey, run.OwnerHostID, run.OwnerHostName, string(run.Status), run.Phase, string(run.StationID),
		run.RepoCanonicalID, run.BranchName, run.BaseCommitSHA, run.DeltaBlobSHA256,
		string(raw), run.HeartbeatAt.UTC().Format(time.RFC3339Nano), run.UpdatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// ListTaskRunsBySyncKey lists all run projections for a task sync_key ordered newest first.
func (s *Store) ListTaskRunsBySyncKey(ctx context.Context, syncKey string) ([]domain.TaskRunProjection, error) {
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" {
		return nil, nil
	}
	rows, err := s.rdb().QueryContext(ctx, `SELECT payload_json FROM task_runs WHERE sync_key = ? ORDER BY updated_at DESC`, syncKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.TaskRunProjection, 0, 4)
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			continue
		}
		var r domain.TaskRunProjection
		if json.Unmarshal([]byte(raw), &r) == nil && r.RunID != "" {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// ListActiveTaskRuns returns all running/needs_me projections whose heartbeat is within maxHeartbeatAge (if > 0).
func (s *Store) ListActiveTaskRuns(ctx context.Context, maxHeartbeatAge time.Duration) ([]domain.TaskRunProjection, error) {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT payload_json FROM task_runs
WHERE status IN (?, ?)
ORDER BY updated_at DESC`, string(domain.StatusRunning), string(domain.StatusNeedsMe))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cutoff time.Time
	if maxHeartbeatAge > 0 {
		cutoff = time.Now().UTC().Add(-maxHeartbeatAge)
	}
	out := make([]domain.TaskRunProjection, 0, 8)
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			continue
		}
		var r domain.TaskRunProjection
		if json.Unmarshal([]byte(raw), &r) != nil || r.RunID == "" {
			continue
		}
		if !cutoff.IsZero() && r.HeartbeatAt.Before(cutoff) {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetLatestActiveRun returns the most recently updated active run projection for syncKey within maxHeartbeatAge.
func (s *Store) GetLatestActiveRun(ctx context.Context, syncKey string, maxHeartbeatAge time.Duration) (*domain.TaskRunProjection, error) {
	runs, err := s.ListTaskRunsBySyncKey(ctx, syncKey)
	if err != nil {
		return nil, err
	}
	var cutoff time.Time
	if maxHeartbeatAge > 0 {
		cutoff = time.Now().UTC().Add(-maxHeartbeatAge)
	}
	for i := range runs {
		r := runs[i]
		if r.Status != domain.StatusRunning && r.Status != domain.StatusNeedsMe {
			continue
		}
		if !cutoff.IsZero() && r.HeartbeatAt.Before(cutoff) {
			continue
		}
		return &r, nil
	}
	return nil, nil
}

// AppendSyncOps appends ops to sync_ops and advances sync_field_clocks inside a transaction.
func (s *Store) AppendSyncOps(ctx context.Context, ops []domain.SyncOp) error {
	if len(ops) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.AppendSyncOpsTx(ctx, tx, ops); err != nil {
		return err
	}
	return tx.Commit()
}

// AppendSyncOpsTx appends ops to sync_ops and advances sync_field_clocks inside tx.
func (s *Store) AppendSyncOpsTx(ctx context.Context, tx *sql.Tx, ops []domain.SyncOp) error {
	if len(ops) == 0 {
		return nil
	}
	now := time.Now().UTC()
	hasLocalUnuploaded := false
	for _, op := range ops {
		if op.CreatedAt.IsZero() {
			op.CreatedAt = now
		}
		up := 0
		if op.Uploaded {
			up = 1
		} else {
			hasLocalUnuploaded = true
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO sync_ops(op_id, hlc, host_id, entity_type, entity_key, field, op_kind, value_json, uploaded, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(op_id) DO NOTHING
`, op.OpID, op.HLC, op.HostID, op.EntityType, op.EntityKey, op.Field, op.OpKind, op.ValueJSON, up, op.CreatedAt.UTC().Format(time.RFC3339Nano)); err != nil {
			return fmt.Errorf("store: append sync op %s: %w", op.OpID, err)
		}
		if err := advanceFieldClockTx(ctx, tx, op.EntityType, op.EntityKey, op.Field, op.HLC); err != nil {
			return err
		}
	}
	if hasLocalUnuploaded {
		s.syncMu.RLock()
		notify := s.syncWriteNotify
		s.syncMu.RUnlock()
		if notify != nil {
			notify()
		}
	}
	return nil
}

func advanceFieldClockTx(ctx context.Context, tx *sql.Tx, entityType, entityKey, field, hlc string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO sync_field_clocks(entity_type, entity_key, field, hlc)
VALUES(?, ?, ?, ?)
ON CONFLICT(entity_type, entity_key, field) DO UPDATE SET
	hlc = excluded.hlc
WHERE excluded.hlc > sync_field_clocks.hlc
`, entityType, entityKey, field, hlc)
	return err
}

// ListPendingSyncOps returns up to limit not-yet-uploaded sync_ops ordered by HLC ascending.
func (s *Store) ListPendingSyncOps(ctx context.Context, limit int) ([]domain.SyncOp, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT op_id, hlc, host_id, entity_type, entity_key, field, op_kind, value_json, uploaded, created_at
FROM sync_ops
WHERE uploaded = 0
ORDER BY hlc ASC, op_id ASC
LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.SyncOp, 0, min(limit, 64))
	for rows.Next() {
		var op domain.SyncOp
		var up int
		var ts string
		if err := rows.Scan(&op.OpID, &op.HLC, &op.HostID, &op.EntityType, &op.EntityKey, &op.Field, &op.OpKind, &op.ValueJSON, &up, &ts); err != nil {
			return nil, err
		}
		op.Uploaded = up != 0
		op.CreatedAt, _ = time.Parse(time.RFC3339Nano, ts)
		out = append(out, op)
	}
	return out, rows.Err()
}

// MarkSyncOpsUploaded marks the given op IDs as uploaded = 1 in a single transaction.
func (s *Store) MarkSyncOpsUploaded(ctx context.Context, opIDs []string) error {
	if len(opIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `UPDATE sync_ops SET uploaded = 1 WHERE op_id = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, id := range opIDs {
		if id = strings.TrimSpace(id); id != "" {
			if _, err := stmt.ExecContext(ctx, id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// CountPendingSyncOps returns the number of locally queued sync_ops waiting for upload.
func (s *Store) CountPendingSyncOps(ctx context.Context) (int, error) {
	var cnt int
	err := s.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE uploaded = 0`).Scan(&cnt)
	return cnt, err
}

// PruneUploadedSyncOpsBefore deletes already-uploaded sync_ops created strictly before cutoff.
func (s *Store) PruneUploadedSyncOpsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sync_ops WHERE uploaded = 1 AND created_at < ?`, cutoff.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// GetFieldClock returns the highest recorded HLC for (entityType, entityKey, field), or "" if absent.
func (s *Store) GetFieldClock(ctx context.Context, entityType, entityKey, field string) (string, error) {
	var hlc string
	err := s.rdb().QueryRowContext(ctx, `
SELECT hlc FROM sync_field_clocks WHERE entity_type = ? AND entity_key = ? AND field = ?`,
		entityType, entityKey, field).Scan(&hlc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return hlc, err
}

// IsFieldOwnedByRemotePeer returns true when distributed sync is active on this store and the
// latest recorded HLC for (entityType, entityKey, field) originated from a different host.
func (s *Store) IsFieldOwnedByRemotePeer(ctx context.Context, entityType, entityKey, field string) bool {
	s.syncMu.RLock()
	localHost := s.syncHostID
	s.syncMu.RUnlock()
	if localHost == "" || strings.TrimSpace(entityKey) == "" {
		return false
	}
	hlc, err := s.GetFieldClock(ctx, entityType, entityKey, field)
	if err != nil || strings.TrimSpace(hlc) == "" {
		return false
	}
	parts := strings.SplitN(strings.TrimSpace(hlc), "-", 3)
	if len(parts) < 3 {
		return false
	}
	ownerHost := strings.TrimSpace(parts[2])
	return ownerHost != "" && ownerHost != "local" && ownerHost != localHost
}

// UpsertSyncTombstone persists a cross-entity deletion tombstone, keeping the highest deleted_hlc.
func (s *Store) UpsertSyncTombstone(ctx context.Context, tb domain.SyncTombstone) error {
	if tb.DeletedAt.IsZero() {
		tb.DeletedAt = time.Now().UTC()
	}
	if tb.DeletedHLC == "" {
		tb.DeletedHLC = FormatHistoricalHLC(tb.DeletedAt, 0, "local")
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO sync_tombstones(entity_type, sync_key, deleted_hlc, deleted_at)
VALUES(?, ?, ?, ?)
ON CONFLICT(entity_type, sync_key) DO UPDATE SET
	deleted_hlc = CASE WHEN excluded.deleted_hlc > sync_tombstones.deleted_hlc THEN excluded.deleted_hlc ELSE sync_tombstones.deleted_hlc END,
	deleted_at = CASE WHEN excluded.deleted_hlc > sync_tombstones.deleted_hlc THEN excluded.deleted_at ELSE sync_tombstones.deleted_at END
`, tb.EntityType, tb.SyncKey, tb.DeletedHLC, tb.DeletedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func upsertSyncTombstoneTx(ctx context.Context, tx *sql.Tx, tb domain.SyncTombstone) error {
	if tb.DeletedAt.IsZero() {
		tb.DeletedAt = time.Now().UTC()
	}
	if tb.DeletedHLC == "" {
		tb.DeletedHLC = FormatHistoricalHLC(tb.DeletedAt, 0, "local")
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO sync_tombstones(entity_type, sync_key, deleted_hlc, deleted_at)
VALUES(?, ?, ?, ?)
ON CONFLICT(entity_type, sync_key) DO UPDATE SET
	deleted_hlc = CASE WHEN excluded.deleted_hlc > sync_tombstones.deleted_hlc THEN excluded.deleted_hlc ELSE sync_tombstones.deleted_hlc END,
	deleted_at = CASE WHEN excluded.deleted_hlc > sync_tombstones.deleted_hlc THEN excluded.deleted_at ELSE sync_tombstones.deleted_at END
`, tb.EntityType, tb.SyncKey, tb.DeletedHLC, tb.DeletedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// IsSyncTombstoned reports whether (entityType, syncKey) has a recorded deletion tombstone.
func (s *Store) IsSyncTombstoned(ctx context.Context, entityType, syncKey string) (bool, error) {
	var cnt int
	err := s.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_tombstones WHERE entity_type = ? AND sync_key = ?`,
		strings.TrimSpace(entityType), strings.TrimSpace(syncKey)).Scan(&cnt)
	return cnt > 0, err
}

// ListSyncTombstones returns all persisted cross-entity tombstones.
func (s *Store) ListSyncTombstones(ctx context.Context) ([]domain.SyncTombstone, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT entity_type, sync_key, deleted_hlc, deleted_at FROM sync_tombstones ORDER BY deleted_hlc ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.SyncTombstone, 0, 16)
	for rows.Next() {
		var tb domain.SyncTombstone
		var ts string
		if err := rows.Scan(&tb.EntityType, &tb.SyncKey, &tb.DeletedHLC, &ts); err != nil {
			return nil, err
		}
		tb.DeletedAt, _ = time.Parse(time.RFC3339Nano, ts)
		out = append(out, tb)
	}
	return out, rows.Err()
}

// UpsertTaskAlias records a duplicate/merged alias_key -> canonical_key mapping.
func (s *Store) UpsertTaskAlias(ctx context.Context, alias domain.TaskAlias) error {
	if strings.TrimSpace(alias.AliasKey) == "" || strings.TrimSpace(alias.CanonicalKey) == "" {
		return errors.New("store: alias_key and canonical_key are required")
	}
	if alias.HLC == "" {
		alias.HLC = FormatHistoricalHLC(time.Now().UTC(), 0, "local")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `
INSERT INTO task_aliases(alias_key, canonical_key, reason, hlc)
VALUES(?, ?, ?, ?)
ON CONFLICT(alias_key) DO UPDATE SET
	canonical_key = excluded.canonical_key,
	reason = excluded.reason,
	hlc = excluded.hlc
WHERE excluded.hlc >= task_aliases.hlc
`, strings.TrimSpace(alias.AliasKey), strings.TrimSpace(alias.CanonicalKey), alias.Reason, alias.HLC)
	if err != nil {
		return err
	}
	if hostID, nextHLC, ok := s.syncRecorder(ctx); ok {
		hlc := nextHLC()
		alias.HLC = hlc
		raw, _ := json.Marshal(alias)
		op := domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "alias",
			EntityKey:  strings.TrimSpace(alias.AliasKey),
			Field:      "canonical",
			OpKind:     "set",
			ValueJSON:  string(raw),
			CreatedAt:  time.Now().UTC(),
		}
		if err := s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ResolveCanonicalSyncKey follows task_aliases to the canonical sync_key (cycle-safe).
func (s *Store) ResolveCanonicalSyncKey(ctx context.Context, syncKey string) (string, error) {
	cur := strings.TrimSpace(syncKey)
	if cur == "" {
		return "", nil
	}
	seen := map[string]bool{cur: true}
	for i := 0; i < 8; i++ {
		var next string
		err := s.rdb().QueryRowContext(ctx, `SELECT canonical_key FROM task_aliases WHERE alias_key = ?`, cur).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return cur, nil
		}
		if err != nil {
			return cur, err
		}
		next = strings.TrimSpace(next)
		if next == "" || seen[next] {
			return cur, nil
		}
		cur = next
		seen[cur] = true
	}
	return cur, nil
}

// ListTaskAliases returns all recorded sync_key alias mappings.
func (s *Store) ListTaskAliases(ctx context.Context) ([]domain.TaskAlias, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT alias_key, canonical_key, reason, hlc FROM task_aliases ORDER BY alias_key ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.TaskAlias, 0, 8)
	for rows.Next() {
		var a domain.TaskAlias
		if err := rows.Scan(&a.AliasKey, &a.CanonicalKey, &a.Reason, &a.HLC); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetSyncCursor retrieves the sync cursor for one remote peer hostID (nil, nil if absent).
func (s *Store) GetSyncCursor(ctx context.Context, hostID string) (*domain.SyncCursor, error) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return nil, nil
	}
	var c domain.SyncCursor
	var ts string
	err := s.rdb().QueryRowContext(ctx, `SELECT host_id, host_name, last_chunk, last_snapshot, last_seen_at FROM sync_cursors WHERE host_id = ?`, hostID).
		Scan(&c.HostID, &c.HostName, &c.LastChunk, &c.LastSnapshot, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.LastSeenAt, _ = time.Parse(time.RFC3339Nano, ts)
	return &c, nil
}

// SaveSyncCursor upserts one peer host's sync cursor.
func (s *Store) SaveSyncCursor(ctx context.Context, cur domain.SyncCursor) error {
	cur.HostID = strings.TrimSpace(cur.HostID)
	if cur.HostID == "" {
		return errors.New("store: sync cursor host_id is required")
	}
	if cur.LastSeenAt.IsZero() {
		cur.LastSeenAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO sync_cursors(host_id, host_name, last_chunk, last_snapshot, last_seen_at)
VALUES(?, ?, ?, ?, ?)
ON CONFLICT(host_id) DO UPDATE SET
	host_name = CASE WHEN excluded.host_name != '' THEN excluded.host_name ELSE sync_cursors.host_name END,
	last_chunk = CASE WHEN excluded.last_chunk != '' THEN excluded.last_chunk ELSE sync_cursors.last_chunk END,
	last_snapshot = CASE WHEN excluded.last_snapshot != '' THEN excluded.last_snapshot ELSE sync_cursors.last_snapshot END,
	last_seen_at = excluded.last_seen_at
`, cur.HostID, cur.HostName, cur.LastChunk, cur.LastSnapshot, cur.LastSeenAt.UTC().Format(time.RFC3339Nano))
	return err
}

// ListSyncCursors lists all tracked remote host cursors ordered by most recently seen.
func (s *Store) ListSyncCursors(ctx context.Context) ([]domain.SyncCursor, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT host_id, host_name, last_chunk, last_snapshot, last_seen_at FROM sync_cursors ORDER BY last_seen_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.SyncCursor, 0, 8)
	for rows.Next() {
		var c domain.SyncCursor
		var ts string
		if err := rows.Scan(&c.HostID, &c.HostName, &c.LastChunk, &c.LastSnapshot, &ts); err != nil {
			return nil, err
		}
		c.LastSeenAt, _ = time.Parse(time.RFC3339Nano, ts)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListLocalRepoMappings returns all canonical repo -> local path mappings.
func (s *Store) ListLocalRepoMappings(ctx context.Context) ([]domain.LocalRepoMapping, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT repo_canonical_id, repo_name, local_path, wip_branch_mode, updated_at FROM local_repo_mappings ORDER BY repo_name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.LocalRepoMapping, 0, 16)
	for rows.Next() {
		var m domain.LocalRepoMapping
		var ts string
		if err := rows.Scan(&m.RepoCanonicalID, &m.RepoName, &m.LocalPath, &m.WIPBranchMode, &ts); err != nil {
			return nil, err
		}
		m.UpdatedAt, _ = time.Parse(time.RFC3339Nano, ts)
		out = append(out, m)
	}
	return out, rows.Err()
}

// UpsertLocalRepoMapping saves a machine-local canonical git repository mapping.
func (s *Store) UpsertLocalRepoMapping(ctx context.Context, m domain.LocalRepoMapping) error {
	m.RepoCanonicalID = strings.TrimSpace(m.RepoCanonicalID)
	if m.RepoCanonicalID == "" {
		return errors.New("store: repo_canonical_id is required")
	}
	if m.WIPBranchMode == "" {
		m.WIPBranchMode = domain.WIPModeOff
	}
	if m.UpdatedAt.IsZero() {
		m.UpdatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO local_repo_mappings(repo_canonical_id, repo_name, local_path, wip_branch_mode, updated_at)
VALUES(?, ?, ?, ?, ?)
ON CONFLICT(repo_canonical_id) DO UPDATE SET
	repo_name = excluded.repo_name,
	local_path = excluded.local_path,
	wip_branch_mode = excluded.wip_branch_mode,
	updated_at = excluded.updated_at
`, m.RepoCanonicalID, m.RepoName, m.LocalPath, m.WIPBranchMode, m.UpdatedAt.UTC().Format(time.RFC3339Nano))
	return err
}

// DeleteLocalRepoMapping deletes a local repository mapping by its canonical ID.
func (s *Store) DeleteLocalRepoMapping(ctx context.Context, repoCanonicalID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM local_repo_mappings WHERE repo_canonical_id = ?`, strings.TrimSpace(repoCanonicalID))
	return err
}

// =========================================================================
// Shared KV Whitelist & Shared Settings Extraction (Section 3.1)
// =========================================================================

var sharedKVWhitelist = map[string]string{
	// LWW shared keys
	"dingtalk_voice_profile_v1": "lww",
	"release_step_durations":    "lww",
	"calendar_holidays_v1":      "lww",
	// Monotonic max-timestamp cursor keys
	"dingtalk_fallback_cursor":       "max_ts",
	"dingtalk_fallback_cursor_atme":  "max_ts",
	"dingtalk_fallback_cursor_at_me": "max_ts",
	"dingtalk_fallback_cursor_conv":  "max_ts",
	// Item / set union-merge keys
	"dingtalk_processed_msgids":  "msgids_union",
	"quality_lessons_v1":         "lessons_union",
	"dingtalk_voice_samples_v1":  "voice_samples_union",
	"dingtalk_voice_excluded_v1": "string_set_union",
	"release_version_archives":   "release_archives_union",
	"split_jobs_v1":              "split_jobs_union",
	"split_jobs_persist":         "split_jobs_union",
}

func isCRDTMergeKVMode(mode string) bool {
	return mode != "" && mode != "lww"
}

func isCRDTMergeSettingOp(op domain.SyncOp) bool {
	if op.EntityType != "setting" {
		return false
	}
	if strings.HasPrefix(op.EntityKey, "kv:") {
		kvKey := strings.TrimSpace(strings.TrimPrefix(op.EntityKey, "kv:"))
		return isCRDTMergeKVMode(sharedKVWhitelist[kvKey])
	}
	return false
}

// IsSharedKVKey reports whether a kv_settings key is on the cross-host sync whitelist.
func IsSharedKVKey(key string) bool {
	_, ok := sharedKVWhitelist[strings.TrimSpace(key)]
	return ok
}

// sharedSettingsFields lists the JSON keys of AppSettings allowed to sync across hosts.
// Strictly excludes local paths (repos, dwsPath, t3DbPath, defaultWorkspace), CLI overrides
// (stationOverrides), local MCPServers, appearance/window/widget/connect/sync-local config,
// and all credentials (handled separately only when syncCredentials == true).
var sharedAppSettingsKeys = []string{
	"splitRoles",
	"splitMemberProfiles",
	"splitRoleAssignees",
	"splitGlobalRules",
	"splitProjectRules",
	"splitAmbiguityPolicy",
	"splitMaxConcurrency",
	"dndEnabled",
	"dndStart",
	"dndEnd",
	"promptTemplates",
	"dingTalkMode",
	"dingTalkMcpEndpoint",
	"dingTalkAgentStation",
	"dingTalkActiveDays",
	"dingTalkStartTime",
	"dingTalkEndTime",
	"dingTalkAtMeAlways",
	"dingTalkWatchDirect",
	"dingTalkWatchGroup",
	"dingTalkWatchSelfReply",
	"dingTalkBlockAtMeIgnored",
	"dingTalkAtMeDebounceSec",
	"dingTalkMsgDebounceSec",
	"dingTalkFallbackMin",
	"dingTalkCatchupEnabled",
	"dingTalkCatchupMaxHours",
	"dingTalkCatchupUnit",
	"dingTalkSyncToDida",
	"dingTalkWatchGroups",
	"dingTalkIgnoreGroups",
	"dingTalkIgnoreUsers",
	"dingTalkIgnoreKeywords",
	"dingTalkSelfAliases",
	"dingTalkSelfOpenId",
	"dingTalkVoiceLearnEnabled",
	"dingTalkVoiceLearnIntervalHours",
	"didaIncludeLists",
	"excludedDidaLists",
	"didaIncludeInbox",
	"didaKinds",
	"didaPriorities",
	"didaTags",
	"didaTimeRange",
	"didaStartDate",
	"didaEndDate",
	"didaStatuses",
	"didaSyncIntervalSec",
	"didaTwoWaySync",
	"didaAuthMode",
	"didaEndpoint",
	"includedYunxiaoProjects",
	"yunxiaoCategories",
	"yunxiaoScope",
	"yunxiaoPriorities",
	"yunxiaoTimeRange",
	"yunxiaoStartDate",
	"yunxiaoEndDate",
	"yunxiaoStatusScope",
	"yunxiaoSelectedStatuses",
	"yunxiaoCustomStatus",
	"yunxiaoPerPage",
	"yunxiaoOrderBy",
	"yunxiaoSyncIntervalSec",
	"yunxiaoTwoWaySync",
	"yunxiaoEndpoint",
	"yunxiaoOrgId",
	"codeReview",
	"customAgents",
	"autoArchiveDays",
	"autoCrossReviewDefault",
	"isolationPolicy",
	"roleProfile",
	"features",
	"cloudAiProtocol",
	"cloudAiBaseUrl",
	"cloudAiModel",
	"cloudAiSystemPrompt",
	"polishAgentStation",
	"polishBaseUrl",
	"polishModel",
}

var sharedAppSettingsKeySet = func() map[string]bool {
	m := make(map[string]bool, len(sharedAppSettingsKeys))
	for _, k := range sharedAppSettingsKeys {
		m[k] = true
	}
	return m
}()

type syncedCredentialsBundle struct {
	DidaToken          string            `json:"didaToken,omitempty"`
	DidaRefreshToken   string            `json:"didaRefreshToken,omitempty"`
	DidaTokenExpiresAt string            `json:"didaTokenExpiresAt,omitempty"`
	DidaMCPHeaders     string            `json:"didaMcpHeaders,omitempty"`
	YunxiaoToken       string            `json:"yunxiaoToken,omitempty"`
	DingTalkToken      string            `json:"dingTalkToken,omitempty"`
	DingTalkAppKey     string            `json:"dingTalkAppKey,omitempty"`
	DingTalkAppSecret  string            `json:"dingTalkAppSecret,omitempty"`
	PolishAPIKey       string            `json:"polishApiKey,omitempty"`
	CloudAIAPIKey      string            `json:"cloudAiApiKey,omitempty"`
	CustomAgentKeys    map[string]string `json:"customAgentKeys,omitempty"`
	ExplicitClear      []string          `json:"explicitClear,omitempty"`
}

func computeClearedCredentialFields(prev, cur syncedCredentialsBundle) []string {
	var cleared []string
	check := func(name, oldVal, newVal string) {
		if oldVal != "" && newVal == "" {
			cleared = append(cleared, name)
		}
	}
	check("didaToken", prev.DidaToken, cur.DidaToken)
	check("didaRefreshToken", prev.DidaRefreshToken, cur.DidaRefreshToken)
	check("didaTokenExpiresAt", prev.DidaTokenExpiresAt, cur.DidaTokenExpiresAt)
	check("didaMcpHeaders", prev.DidaMCPHeaders, cur.DidaMCPHeaders)
	check("yunxiaoToken", prev.YunxiaoToken, cur.YunxiaoToken)
	check("dingTalkToken", prev.DingTalkToken, cur.DingTalkToken)
	check("dingTalkAppKey", prev.DingTalkAppKey, cur.DingTalkAppKey)
	check("dingTalkAppSecret", prev.DingTalkAppSecret, cur.DingTalkAppSecret)
	check("polishApiKey", prev.PolishAPIKey, cur.PolishAPIKey)
	check("cloudAiApiKey", prev.CloudAIAPIKey, cur.CloudAIAPIKey)
	if len(prev.CustomAgentKeys) > 0 {
		var agentIDs []string
		for id, oldVal := range prev.CustomAgentKeys {
			if oldVal != "" && cur.CustomAgentKeys[id] == "" {
				agentIDs = append(agentIDs, id)
			}
		}
		sort.Strings(agentIDs)
		for _, id := range agentIDs {
			cleared = append(cleared, "customAgentKey:"+id)
		}
	}
	return cleared
}

func extractSharedSettingsMap(cfg domain.AppSettings) map[string]string {
	// Strip APIKey from customAgents before serializing shared definitions.
	clean := cfg
	if len(cfg.CustomAgents) > 0 {
		sanitized := make([]domain.CustomAgentConfig, len(cfg.CustomAgents))
		for i, ca := range cfg.CustomAgents {
			ca.APIKey = ""
			ca.HasAPIKey = false
			sanitized[i] = ca
		}
		clean.CustomAgents = sanitized
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return nil
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(b, &rawMap); err != nil {
		return nil
	}
	out := make(map[string]string, len(sharedAppSettingsKeys))
	for _, k := range sharedAppSettingsKeys {
		if v, ok := rawMap[k]; ok {
			out[k] = string(v)
		}
	}
	return out
}

func extractCredentialsBundle(cfg domain.AppSettings) syncedCredentialsBundle {
	b := syncedCredentialsBundle{
		DidaToken:          cfg.DidaToken,
		DidaRefreshToken:   cfg.DidaRefreshToken,
		DidaTokenExpiresAt: cfg.DidaTokenExpiresAt,
		DidaMCPHeaders:     cfg.DidaMCPHeaders,
		YunxiaoToken:       cfg.YunxiaoToken,
		DingTalkToken:      cfg.DingTalkToken,
		DingTalkAppKey:     cfg.DingTalkAppKey,
		DingTalkAppSecret:  cfg.DingTalkAppSecret,
		PolishAPIKey:       cfg.PolishAPIKey,
		CloudAIAPIKey:      cfg.CloudAIAPIKey,
	}
	for _, ca := range cfg.CustomAgents {
		if ca.ID != "" && ca.APIKey != "" {
			if b.CustomAgentKeys == nil {
				b.CustomAgentKeys = map[string]string{}
			}
			b.CustomAgentKeys[ca.ID] = ca.APIKey
		}
	}
	return b
}

func (s *Store) isSyncCredentialsEnabledTx(ctx context.Context, tx *sql.Tx, cfg *domain.AppSettings) bool {
	if cfg != nil && cfg.EffectiveSyncConfig().SyncCredentials {
		return true
	}
	s.syncMu.RLock()
	inMem := s.syncCreds
	s.syncMu.RUnlock()
	if inMem {
		return true
	}
	var sc int
	if tx != nil {
		if err := tx.QueryRowContext(ctx, `SELECT sync_credentials FROM sync_space_meta WHERE id = 'self'`).Scan(&sc); err == nil && sc != 0 {
			return true
		}
	}
	return false
}

// =========================================================================
// Single-Transaction OpLog Recording Helpers
// =========================================================================

func marshalJSONString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

func jsonEqual(a, b any) bool {
	ba, ea := json.Marshal(a)
	bb, eb := json.Marshal(b)
	if ea != nil || eb != nil {
		return reflect.DeepEqual(a, b)
	}
	return string(ba) == string(bb)
}

func sanitizeSourceMediaForSync(in []domain.SourceMedia) []domain.SourceMedia {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.SourceMedia, len(in))
	for i, m := range in {
		m.LocalPath = ""
		out[i] = m
	}
	return out
}

func normalizeSignedMediaURLForDiff(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.Contains(raw, "?") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return raw
	}
	q := u.Query()
	volatile := false
	for key := range q {
		lk := strings.ToLower(strings.TrimSpace(key))
		if lk == "expires" || lk == "ossaccesskeyid" || lk == "signature" ||
			lk == "token" || lk == "sig" || lk == "auth_key" ||
			lk == "security-token" || strings.HasPrefix(lk, "x-oss-") ||
			strings.HasPrefix(lk, "x-amz-") {
			q.Del(key)
			volatile = true
		}
	}
	if !volatile {
		return raw
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func normalizeSourceMediaForDiff(in []domain.SourceMedia) []domain.SourceMedia {
	sanitized := sanitizeSourceMediaForSync(in)
	for i := range sanitized {
		sanitized[i].RemoteURL = normalizeSignedMediaURLForDiff(sanitized[i].RemoteURL)
	}
	return sanitized
}

func translateSubtasksToSyncKeysTx(ctx context.Context, tx *sql.Tx, in []domain.BatchSubtask, taskSyncByID map[string]string) []domain.BatchSubtask {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.BatchSubtask, len(in))
	for i, sub := range in {
		if sub.TaskID != "" {
			sub.TaskID = resolveSyncKeyByTaskIDCachedTx(ctx, tx, sub.TaskID, taskSyncByID)
		}
		out[i] = sub
	}
	return out
}

func translateSubtasksToLocalIDsTx(ctx context.Context, tx *sql.Tx, in []domain.BatchSubtask) []domain.BatchSubtask {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.BatchSubtask, len(in))
	for i, sub := range in {
		if sub.TaskID != "" {
			sub.TaskID = resolveTaskIDBySyncKeyTx(ctx, tx, sub.TaskID)
		}
		out[i] = sub
	}
	return out
}

func translateSplitChildrenToSyncKeysTx(ctx context.Context, tx *sql.Tx, in []domain.SplitChildRecord, taskSyncByID map[string]string) []domain.SplitChildRecord {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.SplitChildRecord, len(in))
	for i, ch := range in {
		if ch.LocalTaskID != "" {
			ch.LocalTaskID = resolveSyncKeyByTaskIDCachedTx(ctx, tx, ch.LocalTaskID, taskSyncByID)
		}
		out[i] = ch
	}
	return out
}

func translateSplitChildrenToLocalIDsTx(ctx context.Context, tx *sql.Tx, in []domain.SplitChildRecord) []domain.SplitChildRecord {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.SplitChildRecord, len(in))
	for i, ch := range in {
		if ch.LocalTaskID != "" {
			ch.LocalTaskID = resolveTaskIDBySyncKeyTx(ctx, tx, ch.LocalTaskID)
		}
		out[i] = ch
	}
	return out
}

func sanitizeScheduledDispatchToSyncKeysTx(ctx context.Context, tx *sql.Tx, in *domain.DispatchRequest, taskSyncByID map[string]string) *domain.DispatchRequest {
	if in == nil {
		return nil
	}
	out := *in
	if strings.TrimSpace(out.RepoPath) != "__noncode__" {
		out.RepoPath = ""
	}
	if len(in.TaskIDs) > 0 {
		out.TaskIDs = append([]string(nil), in.TaskIDs...)
	}
	if len(in.AttachmentIDs) > 0 {
		out.AttachmentIDs = append([]string(nil), in.AttachmentIDs...)
	}
	if strings.TrimSpace(out.DependsOnTaskID) != "" {
		out.DependsOnTaskID = resolveSyncKeyByTaskIDCachedTx(ctx, tx, out.DependsOnTaskID, taskSyncByID)
	}
	if len(in.ReferenceTaskIDs) > 0 {
		refs := make([]string, len(in.ReferenceTaskIDs))
		for i, id := range in.ReferenceTaskIDs {
			if strings.TrimSpace(id) != "" {
				refs[i] = resolveSyncKeyByTaskIDCachedTx(ctx, tx, id, taskSyncByID)
			}
		}
		out.ReferenceTaskIDs = refs
	}
	return &out
}

func translateScheduledDispatchToLocalIDsTx(ctx context.Context, tx *sql.Tx, in *domain.DispatchRequest) *domain.DispatchRequest {
	if in == nil {
		return nil
	}
	out := *in
	if strings.TrimSpace(out.RepoPath) != "__noncode__" {
		out.RepoPath = ""
	}
	if len(in.TaskIDs) > 0 {
		out.TaskIDs = append([]string(nil), in.TaskIDs...)
	}
	if len(in.AttachmentIDs) > 0 {
		out.AttachmentIDs = append([]string(nil), in.AttachmentIDs...)
	}
	if strings.TrimSpace(out.DependsOnTaskID) != "" {
		out.DependsOnTaskID = resolveTaskIDBySyncKeyTx(ctx, tx, out.DependsOnTaskID)
	}
	if len(in.ReferenceTaskIDs) > 0 {
		refs := make([]string, len(in.ReferenceTaskIDs))
		for i, sk := range in.ReferenceTaskIDs {
			if strings.TrimSpace(sk) != "" {
				refs[i] = resolveTaskIDBySyncKeyTx(ctx, tx, sk)
			}
		}
		out.ReferenceTaskIDs = refs
	}
	return &out
}

func sanitizeChatQueuedMessagesForSync(in []domain.ChatQueuedMessage) []domain.ChatQueuedMessage {
	if len(in) == 0 {
		return in
	}
	out := make([]domain.ChatQueuedMessage, len(in))
	for i, qm := range in {
		if len(qm.Attachments) > 0 {
			atts := make([]domain.ChatAttachment, len(qm.Attachments))
			for j, a := range qm.Attachments {
				a.Path = ""
				atts[j] = a
			}
			qm.Attachments = atts
		}
		out[i] = qm
	}
	return out
}

func translateReleaseToSyncKeysTx(ctx context.Context, tx *sql.Tx, in *domain.ReleaseRecord, taskSyncByID map[string]string) *domain.ReleaseRecord {
	if in == nil {
		return nil
	}
	out := *in
	if len(in.SourceTaskIDs) > 0 {
		ids := make([]string, len(in.SourceTaskIDs))
		for i, id := range in.SourceTaskIDs {
			if strings.TrimSpace(id) != "" {
				ids[i] = resolveSyncKeyByTaskIDCachedTx(ctx, tx, id, taskSyncByID)
			} else {
				ids[i] = id
			}
		}
		out.SourceTaskIDs = ids
	}
	if strings.TrimSpace(in.VerifyTaskID) != "" {
		out.VerifyTaskID = resolveSyncKeyByTaskIDCachedTx(ctx, tx, in.VerifyTaskID, taskSyncByID)
	}
	if strings.TrimSpace(in.DeployTaskID) != "" {
		out.DeployTaskID = resolveSyncKeyByTaskIDCachedTx(ctx, tx, in.DeployTaskID, taskSyncByID)
	}
	if strings.TrimSpace(in.RollbackTaskID) != "" {
		out.RollbackTaskID = resolveSyncKeyByTaskIDCachedTx(ctx, tx, in.RollbackTaskID, taskSyncByID)
	}
	if strings.TrimSpace(in.RollbackOfTaskID) != "" {
		out.RollbackOfTaskID = resolveSyncKeyByTaskIDCachedTx(ctx, tx, in.RollbackOfTaskID, taskSyncByID)
	}
	if len(in.Repos) > 0 {
		repos := make([]domain.ReleaseRepoEntry, len(in.Repos))
		for i, r := range in.Repos {
			r.Dir = "" // Strip machine-local directory path on outbound sync; retain RepoCanonicalID.
			repos[i] = r
		}
		out.Repos = repos
	}
	return &out
}

func translateReleaseToLocalIDsTx(ctx context.Context, tx *sql.Tx, in *domain.ReleaseRecord) *domain.ReleaseRecord {
	if in == nil {
		return nil
	}
	out := *in
	if len(in.SourceTaskIDs) > 0 {
		ids := make([]string, len(in.SourceTaskIDs))
		for i, id := range in.SourceTaskIDs {
			if strings.TrimSpace(id) != "" {
				ids[i] = resolveTaskIDBySyncKeyTx(ctx, tx, id)
			} else {
				ids[i] = id
			}
		}
		out.SourceTaskIDs = ids
	}
	if strings.TrimSpace(in.VerifyTaskID) != "" {
		out.VerifyTaskID = resolveTaskIDBySyncKeyTx(ctx, tx, in.VerifyTaskID)
	}
	if strings.TrimSpace(in.DeployTaskID) != "" {
		out.DeployTaskID = resolveTaskIDBySyncKeyTx(ctx, tx, in.DeployTaskID)
	}
	if strings.TrimSpace(in.RollbackTaskID) != "" {
		out.RollbackTaskID = resolveTaskIDBySyncKeyTx(ctx, tx, in.RollbackTaskID)
	}
	if strings.TrimSpace(in.RollbackOfTaskID) != "" {
		out.RollbackOfTaskID = resolveTaskIDBySyncKeyTx(ctx, tx, in.RollbackOfTaskID)
	}
	return &out
}

// buildTaskFieldOps constructs field-level sync ops for newTask relative to oldTask (nil means full create).
// Strictly enforces:
//   - High-frequency timer blacklist: ElapsedSec, LastOutputAt, CheckpointWaitSec NEVER emit ops.
//   - Local runtime fields (RepoPath, WorkspacePath, SessionID, Orca*, ActiveRunID, Baseline, etc.) NEVER emit ops.
//   - Atomic lifecycle_bundle for the 11-state lifecycle.
//   - Cross-entity FK translation (ParentBatchID, DependsOnTaskID, Subtasks[].TaskID, SplitChildren[].LocalTaskID -> sync_key).
func (s *Store) buildTaskFieldOps(
	ctx context.Context,
	tx *sql.Tx,
	oldTask *domain.Task,
	newTask domain.Task,
	hostID string,
	hlcFn func() string,
	now time.Time,
	isBaseline bool,
	taskSyncByID map[string]string,
) []domain.SyncOp {
	entityKey := strings.TrimSpace(newTask.SyncKey)
	if entityKey == "" {
		entityKey = ComputeTaskSyncKey(newTask)
	}
	var ops []domain.SyncOp
	var hlc string
	getHLC := func() string {
		if hlc == "" {
			hlc = hlcFn()
		}
		return hlc
	}
	emit := func(field, opKind string, val any) {
		h := getHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(h, hostID),
			HLC:        h,
			HostID:     hostID,
			EntityType: "task",
			EntityKey:  entityKey,
			Field:      field,
			OpKind:     opKind,
			ValueJSON:  marshalJSONString(val),
			CreatedAt:  now,
		})
	}
	emitIfChanged := func(field string, oldVal, newVal any, omitZeroOnCreate bool) {
		if oldTask == nil {
			if omitZeroOnCreate && isEmptyValue(newVal) {
				return
			}
			emit(field, "set", newVal)
			return
		}
		if !jsonEqual(oldVal, newVal) {
			emit(field, "set", newVal)
		}
	}

	// 1. Atomic lifecycle_bundle
	newLB := LifecycleBundleFromTask(newTask)
	if isBaseline {
		// Section 7.2 rule 4: historical stuck running/needs_me without an active run downgrades cleanly.
		if newLB.Status == domain.StatusRunning {
			newLB.Status = domain.StatusPaused
		} else if newLB.Status == domain.StatusNeedsMe {
			newLB.Status = domain.StatusReview
		}
	}
	if oldTask == nil {
		emit("lifecycle_bundle", "set", newLB)
	} else {
		oldLB := LifecycleBundleFromTask(*oldTask)
		if !jsonEqual(oldLB, newLB) {
			emit("lifecycle_bundle", "set", newLB)
		}
	}

	// Helper to read old field safely
	var ot domain.Task
	if oldTask != nil {
		ot = *oldTask
	}

	// 2. Source metadata
	emitIfChanged("source", ot.Source, newTask.Source, false)
	emitIfChanged("external_id", ot.ExternalID, newTask.ExternalID, true)
	emitIfChanged("source_project_id", ot.SourceProjectID, newTask.SourceProjectID, true)
	emitIfChanged("source_project", ot.SourceProject, newTask.SourceProject, true)
	emitIfChanged("source_org_id", ot.SourceOrgID, newTask.SourceOrgID, true)
	emitIfChanged("source_label", ot.SourceLabel, newTask.SourceLabel, true)
	emitIfChanged("source_url", ot.SourceURL, newTask.SourceURL, true)
	emitIfChanged("source_status", ot.SourceStatus, newTask.SourceStatus, true)
	emitIfChanged("source_status_id", ot.SourceStatusID, newTask.SourceStatusID, true)
	emitIfChanged("source_work_item_type_id", ot.SourceWorkItemTypeID, newTask.SourceWorkItemTypeID, true)
	emitIfChanged("source_requester", ot.SourceRequester, newTask.SourceRequester, true)
	emitIfChanged("source_channel", ot.SourceChannel, newTask.SourceChannel, true)
	emitIfChanged("source_assignee", ot.SourceAssignee, newTask.SourceAssignee, true)
	emitIfChanged("source_assignee_id", ot.SourceAssigneeID, newTask.SourceAssigneeID, true)
	emitIfChanged("source_created_at", ot.SourceCreatedAt, newTask.SourceCreatedAt, true)
	emitIfChanged("source_category", ot.SourceCategory, newTask.SourceCategory, true)
	emitIfChanged("source_changed", ot.SourceChanged, newTask.SourceChanged, true)
	emitIfChanged("source_update_msg", ot.SourceUpdateMsg, newTask.SourceUpdateMsg, true)
	emitIfChanged("dismissed_source_sig", ot.DismissedSourceSig, newTask.DismissedSourceSig, true)
	emitIfChanged("dingtalk_anchor", ot.DingTalkAnchor, newTask.DingTalkAnchor, true)
	emitIfChanged("dingtalk_cat", ot.DingTalkCat, newTask.DingTalkCat, true)
	emitIfChanged("dingtalk_conv_type", ot.DingTalkConvType, newTask.DingTalkConvType, true)
	emitIfChanged("dingtalk_sender_id", ot.DingTalkSenderID, newTask.DingTalkSenderID, true)

	// 3. Core content
	emitIfChanged("title", ot.Title, newTask.Title, false)
	emitIfChanged("description", ot.Description, newTask.Description, true)
	emitIfChanged("priority", ot.Priority, newTask.Priority, true)
	emitIfChanged("start_at", ot.StartAt, newTask.StartAt, true)
	emitIfChanged("due_at", ot.DueAt, newTask.DueAt, true)
	emitIfChanged("progress", ot.Progress, newTask.Progress, true)
	emitIfChanged("fields", ot.Fields, newTask.Fields, true)
	if oldTask == nil {
		if len(newTask.SourceMedia) > 0 {
			emit("source_media", "set", sanitizeSourceMediaForSync(newTask.SourceMedia))
		}
	} else if !jsonEqual(normalizeSourceMediaForDiff(ot.SourceMedia), normalizeSourceMediaForDiff(newTask.SourceMedia)) {
		emit("source_media", "set", sanitizeSourceMediaForSync(newTask.SourceMedia))
	}
	emitIfChanged("latest_progress", ot.LatestProgress, newTask.LatestProgress, true)

	// 4. Scheduling, ownership & non-local execution parameters
	emitIfChanged("scheduled_dispatch_at", ot.ScheduledDispatchAt, newTask.ScheduledDispatchAt, true)
	var oldSched *domain.DispatchRequest
	if oldTask != nil {
		oldSched = sanitizeScheduledDispatchToSyncKeysTx(ctx, tx, ot.ScheduledDispatch, taskSyncByID)
	}
	newSched := sanitizeScheduledDispatchToSyncKeysTx(ctx, tx, newTask.ScheduledDispatch, taskSyncByID)
	emitIfChanged("scheduled_dispatch", oldSched, newSched, true)
	emitIfChanged("pinned", ot.Pinned, newTask.Pinned, true)
	emitIfChanged("handed_off_to", ot.HandedOffTo, newTask.HandedOffTo, true)
	emitIfChanged("handed_off_to_id", ot.HandedOffToID, newTask.HandedOffToID, true)
	emitIfChanged("handed_off_at", ot.HandedOffAt, newTask.HandedOffAt, true)
	emitIfChanged("queue_order", ot.QueueOrder, newTask.QueueOrder, true)
	emitIfChanged("station_id", ot.StationID, newTask.StationID, true)
	emitIfChanged("station_name", ot.StationName, newTask.StationName, true)
	emitIfChanged("owner_host_id", ot.OwnerHostID, newTask.OwnerHostID, true)
	emitIfChanged("owner_host_name", ot.OwnerHostName, newTask.OwnerHostName, true)
	emitIfChanged("target_host_id", ot.TargetHostID, newTask.TargetHostID, true)
	emitIfChanged("sub_agent", ot.SubAgent, newTask.SubAgent, true)
	emitIfChanged("detachable", ot.Detachable, newTask.Detachable, true)

	emitIfChanged("repo_label", ot.RepoLabel, newTask.RepoLabel, true)
	emitIfChanged("branch_name", ot.BranchName, newTask.BranchName, true)
	emitIfChanged("is_code_task", ot.IsCodeTask, newTask.IsCodeTask, true)
	emitIfChanged("permission_mode", ot.PermissionMode, newTask.PermissionMode, true)
	emitIfChanged("model", ot.Model, newTask.Model, true)
	emitIfChanged("effort", ot.Effort, newTask.Effort, true)
	emitIfChanged("sandbox", ot.Sandbox, newTask.Sandbox, true)
	emitIfChanged("extra_notes", ot.ExtraNotes, newTask.ExtraNotes, true)
	emitIfChanged("phase", ot.Phase, newTask.Phase, true)
	emitIfChanged("started_at", ot.StartedAt, newTask.StartedAt, true)

	// 5. Results & writeback
	emitIfChanged("summary", ot.Summary, newTask.Summary, true)
	emitIfChanged("verify_result", ot.VerifyResult, newTask.VerifyResult, true)
	emitIfChanged("caveats", ot.Caveats, newTask.Caveats, true)
	emitIfChanged("artifact_ref", ot.ArtifactRef, newTask.ArtifactRef, true)
	emitIfChanged("writeback_draft", ot.WritebackDraft, newTask.WritebackDraft, true)
	emitIfChanged("writeback_status", ot.WritebackStatus, newTask.WritebackStatus, true)
	emitIfChanged("writeback_error", ot.WritebackError, newTask.WritebackError, true)
	emitIfChanged("writeback_key", ot.WritebackKey, newTask.WritebackKey, true)
	emitIfChanged("last_error", ot.LastError, newTask.LastError, true)
	emitIfChanged("files", ot.Files, newTask.Files, true)

	// 6. Cross-entity references translated to target sync_key!
	oldParentKey := ""
	if oldTask != nil && ot.ParentBatchID != "" {
		oldParentKey = resolveSyncKeyByTaskIDCachedTx(ctx, tx, ot.ParentBatchID, taskSyncByID)
	}
	newParentKey := ""
	if newTask.ParentBatchID != "" {
		newParentKey = resolveSyncKeyByTaskIDCachedTx(ctx, tx, newTask.ParentBatchID, taskSyncByID)
	}
	emitIfChanged("parent_batch_id", oldParentKey, newParentKey, true)

	oldDepKey := ""
	if oldTask != nil && ot.DependsOnTaskID != "" {
		oldDepKey = resolveSyncKeyByTaskIDCachedTx(ctx, tx, ot.DependsOnTaskID, taskSyncByID)
	}
	newDepKey := ""
	if newTask.DependsOnTaskID != "" {
		newDepKey = resolveSyncKeyByTaskIDCachedTx(ctx, tx, newTask.DependsOnTaskID, taskSyncByID)
	}
	emitIfChanged("depends_on_task_id", oldDepKey, newDepKey, true)

	var oldSubs []domain.BatchSubtask
	if oldTask != nil {
		oldSubs = translateSubtasksToSyncKeysTx(ctx, tx, ot.Subtasks, taskSyncByID)
	}
	newSubs := translateSubtasksToSyncKeysTx(ctx, tx, newTask.Subtasks, taskSyncByID)
	emitIfChanged("subtasks", oldSubs, newSubs, true)

	var oldSplit []domain.SplitChildRecord
	if oldTask != nil {
		oldSplit = translateSplitChildrenToSyncKeysTx(ctx, tx, ot.SplitChildren, taskSyncByID)
	}
	newSplit := translateSplitChildrenToSyncKeysTx(ctx, tx, newTask.SplitChildren, taskSyncByID)
	emitIfChanged("split_children", oldSplit, newSplit, true)

	// 7. Orchestration & quality metadata
	emitIfChanged("auto_dispatch_on_dep", ot.AutoDispatchOnDep, newTask.AutoDispatchOnDep, true)
	emitIfChanged("handoff_context", ot.HandoffContext, newTask.HandoffContext, true)
	emitIfChanged("use_worktree", ot.UseWorktree, newTask.UseWorktree, true)
	emitIfChanged("auto_cross_review", ot.AutoCrossReview, newTask.AutoCrossReview, true)
	emitIfChanged("cross_review_status", ot.CrossReviewStatus, newTask.CrossReviewStatus, true)
	emitIfChanged("review_findings", ot.ReviewFindings, newTask.ReviewFindings, true)
	emitIfChanged("rework_count", ot.ReworkCount, newTask.ReworkCount, true)
	emitIfChanged("rework_history", ot.ReworkHistory, newTask.ReworkHistory, true)
	emitIfChanged("queued_messages", ot.QueuedMessages, newTask.QueuedMessages, true)
	emitIfChanged("devops", ot.DevOps, newTask.DevOps, true)
	var oldRelease *domain.ReleaseRecord
	if oldTask != nil {
		oldRelease = translateReleaseToSyncKeysTx(ctx, tx, ot.Release, taskSyncByID)
	}
	newRelease := translateReleaseToSyncKeysTx(ctx, tx, newTask.Release, taskSyncByID)
	emitIfChanged("release", oldRelease, newRelease, true)
	emitIfChanged("split_reviewed", ot.SplitReviewed, newTask.SplitReviewed, true)
	emitIfChanged("split_review_note", ot.SplitReviewNote, newTask.SplitReviewNote, true)
	emitIfChanged("split_ready_prompted", ot.SplitReadyPrompted, newTask.SplitReadyPrompted, true)

	if oldTask == nil && !newTask.CreatedAt.IsZero() {
		emit("created_at", "set", newTask.CreatedAt.UTC().Format(time.RFC3339Nano))
	}

	// 8. Item-level sets: tags, comments, source_events
	// Tags
	oldTagSet := make(map[string]bool, len(ot.Tags))
	for _, tg := range ot.Tags {
		if tg = strings.TrimSpace(tg); tg != "" {
			oldTagSet[tg] = true
		}
	}
	newTagSet := make(map[string]bool, len(newTask.Tags))
	for _, tg := range newTask.Tags {
		if tg = strings.TrimSpace(tg); tg != "" {
			newTagSet[tg] = true
			if oldTask == nil || !oldTagSet[tg] {
				emit("tags:item:"+tg, "add", tg)
			}
		}
	}
	if oldTask != nil {
		for tg := range oldTagSet {
			if !newTagSet[tg] {
				emit("tags:item:"+tg, "remove", tg)
			}
		}
	}

	// Comments
	oldComments := make(map[string]domain.TaskComment, len(ot.Comments))
	for _, c := range ot.Comments {
		if c.ID != "" {
			oldComments[c.ID] = c
		}
	}
	newComments := make(map[string]domain.TaskComment, len(newTask.Comments))
	for _, c := range newTask.Comments {
		if c.ID == "" {
			continue
		}
		newComments[c.ID] = c
		prev, existed := oldComments[c.ID]
		if oldTask == nil || !existed {
			emit("comments:item:"+c.ID, "add", c)
		} else if !jsonEqual(prev, c) {
			emit("comments:item:"+c.ID, "set", c)
		}
	}
	if oldTask != nil {
		for id := range oldComments {
			if _, still := newComments[id]; !still {
				emit("comments:item:"+id, "remove", id)
			}
		}
	}

	// SourceEvents
	oldEvents := make(map[string]domain.SourceNoticeEvent, len(ot.SourceEvents))
	for _, ev := range ot.SourceEvents {
		if ev.ID != "" {
			oldEvents[ev.ID] = ev
		}
	}
	newEvents := make(map[string]domain.SourceNoticeEvent, len(newTask.SourceEvents))
	for _, ev := range newTask.SourceEvents {
		if ev.ID == "" {
			continue
		}
		newEvents[ev.ID] = ev
		prev, existed := oldEvents[ev.ID]
		if oldTask == nil || !existed {
			emit("source_events:item:"+ev.ID, "add", ev)
		} else if !jsonEqual(prev, ev) {
			emit("source_events:item:"+ev.ID, "set", ev)
		}
	}
	if oldTask != nil {
		for id := range oldEvents {
			if _, still := newEvents[id]; !still {
				emit("source_events:item:"+id, "remove", id)
			}
		}
	}

	return ops
}

func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String, reflect.Slice, reflect.Map:
		return rv.Len() == 0
	case reflect.Bool:
		return !rv.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() == 0
	case reflect.Ptr, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

func (s *Store) recordTaskOpsTx(ctx context.Context, tx *sql.Tx, oldTask *domain.Task, newTask domain.Task) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	ops := s.buildTaskFieldOps(ctx, tx, oldTask, newTask, hostID, nextHLC, time.Now().UTC(), false, nil)
	return s.AppendSyncOpsTx(ctx, tx, ops)
}

type checkpointSyncPayload struct {
	Checkpoint *domain.Checkpoint `json:"checkpoint,omitempty"`
	Resolved   bool               `json:"resolved,omitempty"`
	Resolution string             `json:"resolution,omitempty"`
	ResolvedAt *time.Time         `json:"resolvedAt,omitempty"`
}

func (s *Store) recordCheckpointOpTx(ctx context.Context, tx *sql.Tx, taskID string, cp *domain.Checkpoint, resolved bool, resolution string, resolvedAt *time.Time) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	taskSyncKey := resolveSyncKeyByTaskIDTx(ctx, tx, taskID)
	if strings.TrimSpace(taskSyncKey) == "" {
		return nil
	}
	var cpCopy *domain.Checkpoint
	if cp != nil {
		c := *cp
		c.TaskID = taskSyncKey
		cpCopy = &c
	}
	hlc := nextHLC()
	now := time.Now().UTC()
	payload := checkpointSyncPayload{
		Checkpoint: cpCopy,
		Resolved:   resolved,
		Resolution: resolution,
		ResolvedAt: resolvedAt,
	}
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "task",
		EntityKey:  taskSyncKey,
		Field:      "active_checkpoint",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(payload),
		CreatedAt:  now,
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordAttachmentBlobRefOpTx(ctx context.Context, tx *sql.Tx, att domain.Attachment, blobSHA, opKind string) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	taskSyncKey := resolveSyncKeyByTaskIDTx(ctx, tx, att.TaskID)
	if strings.TrimSpace(taskSyncKey) == "" || strings.TrimSpace(att.ID) == "" {
		return nil
	}
	if opKind == "" {
		opKind = "set"
	}
	createdAt := att.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	sha := strings.ToLower(strings.TrimSpace(blobSHA))
	hlc := nextHLC()
	payload := attachmentBlobRefPayload{
		ID:                    att.ID,
		TaskSyncKey:           taskSyncKey,
		Name:                  att.Name,
		SizeBytes:             att.SizeBytes,
		MimeType:              att.MimeType,
		BlobSHA256:            sha,
		CreatedAt:             createdAt.UTC().Format(time.RFC3339Nano),
		EligibleForBlobUpload: opKind != "remove" && sha != "",
	}
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "blob_ref",
		EntityKey:  taskSyncKey,
		Field:      "att:" + att.ID,
		OpKind:     opKind,
		ValueJSON:  marshalJSONString(payload),
		CreatedAt:  time.Now().UTC(),
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

type automationRunDeleteRef struct {
	RunID        string
	AutomationID string
}

func (s *Store) recordAutomationRunDeleteOpsTx(ctx context.Context, tx *sql.Tx, refs []automationRunDeleteRef) error {
	if len(refs) == 0 {
		return nil
	}
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	autoSyncCache := make(map[string]string, len(refs))
	resolveAutoSyncKey := func(autoID string) string {
		autoID = strings.TrimSpace(autoID)
		if sk, exists := autoSyncCache[autoID]; exists {
			return sk
		}
		sk := "auto:" + autoID
		if autoID != "" {
			var dbSK string
			if err := tx.QueryRowContext(ctx, `SELECT sync_key FROM automations WHERE id = ?`, autoID).Scan(&dbSK); err == nil && strings.TrimSpace(dbSK) != "" {
				sk = strings.TrimSpace(dbSK)
			}
		}
		autoSyncCache[autoID] = sk
		return sk
	}
	now := time.Now().UTC()
	ops := make([]domain.SyncOp, 0, len(refs))
	for _, ref := range refs {
		rid := strings.TrimSpace(ref.RunID)
		if rid == "" {
			continue
		}
		autoSK := resolveAutoSyncKey(ref.AutomationID)
		hlc := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "automation",
			EntityKey:  autoSK,
			Field:      "run:" + rid,
			OpKind:     "remove",
			ValueJSON:  marshalJSONString(rid),
			CreatedAt:  now,
		})
	}
	return s.AppendSyncOpsTx(ctx, tx, ops)
}

type writebackSyncPayload struct {
	IdempotencyKey string            `json:"idempotencyKey"`
	TaskSyncKey    string            `json:"taskSyncKey"`
	Source         domain.SourceKind `json:"source"`
	ExternalID     string            `json:"externalId"`
	Content        string            `json:"content"`
	CreatedAt      string            `json:"createdAt"`
}

func (s *Store) recordWritebackOpTx(ctx context.Context, tx *sql.Tx, key, taskID string, src domain.SourceKind, extID, content string, now time.Time) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	taskSyncKey := resolveSyncKeyByTaskIDTx(ctx, tx, taskID)
	hlc := nextHLC()
	payload := writebackSyncPayload{
		IdempotencyKey: key,
		TaskSyncKey:    taskSyncKey,
		Source:         src,
		ExternalID:     extID,
		Content:        content,
		CreatedAt:      now.UTC().Format(time.RFC3339Nano),
	}
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "writeback",
		EntityKey:  key,
		Field:      "entry",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(payload),
		CreatedAt:  now,
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordWritebackDeleteOpsTx(ctx context.Context, tx *sql.Tx, taskID string, deletedKeys []string) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	taskSyncKey := resolveSyncKeyByTaskIDTx(ctx, tx, taskID)
	now := time.Now().UTC()
	var ops []domain.SyncOp
	for _, k := range deletedKeys {
		hlc := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "writeback",
			EntityKey:  k,
			Field:      "entry",
			OpKind:     "remove",
			ValueJSON:  marshalJSONString(map[string]string{"idempotencyKey": k, "taskSyncKey": taskSyncKey}),
			CreatedAt:  now,
		})
	}
	if taskSyncKey != "" {
		hlc := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "writeback",
			EntityKey:  "task:" + taskSyncKey,
			Field:      "clear_for_task",
			OpKind:     "remove",
			ValueJSON:  marshalJSONString(map[string]string{"taskSyncKey": taskSyncKey}),
			CreatedAt:  now,
		})
	}
	return s.AppendSyncOpsTx(ctx, tx, ops)
}

func (s *Store) recordTombstoneAndOpTx(ctx context.Context, tx *sql.Tx, entityType, syncKey string, now time.Time) error {
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" {
		return nil
	}
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	hlc := FormatHistoricalHLC(now, 0, "local")
	if ok {
		hlc = nextHLC()
	}
	tb := domain.SyncTombstone{
		EntityType: entityType,
		SyncKey:    syncKey,
		DeletedHLC: hlc,
		DeletedAt:  now.UTC(),
	}
	if err := upsertSyncTombstoneTx(ctx, tx, tb); err != nil {
		return err
	}
	if !ok {
		return nil
	}
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "tombstone",
		EntityKey:  entityType + ":" + syncKey,
		Field:      "deleted",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(tb),
		CreatedAt:  now,
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordCodeReviewOpTx(ctx context.Context, tx *sql.Tx, item domain.CodeReviewItem) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	clean := item
	clean.RepoPath = ""
	clean.InspectedLocalRepo = ""
	hlc := nextHLC()
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "code_review",
		EntityKey:  ComputeCodeReviewSyncKey(item),
		Field:      "item",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(clean),
		CreatedAt:  time.Now().UTC(),
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordAutomationOpTx(ctx context.Context, tx *sql.Tx, rule domain.AutomationRule) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	clean := rule
	clean.RepoPath = ""
	hlc := nextHLC()
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "automation",
		EntityKey:  ComputeAutomationSyncKey(rule),
		Field:      "rule",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(clean),
		CreatedAt:  time.Now().UTC(),
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordAutomationRunOpTx(ctx context.Context, tx *sql.Tx, run domain.AutomationRun) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	autoSyncKey := "auto:" + strings.TrimSpace(run.AutomationID)
	var dbAutoSK string
	if err := tx.QueryRowContext(ctx, `SELECT sync_key FROM automations WHERE id = ?`, run.AutomationID).Scan(&dbAutoSK); err == nil && strings.TrimSpace(dbAutoSK) != "" {
		autoSyncKey = strings.TrimSpace(dbAutoSK)
	}
	clean := run
	if clean.TaskID != "" {
		clean.TaskID = resolveSyncKeyByTaskIDTx(ctx, tx, clean.TaskID)
	}
	clean.AutomationID = autoSyncKey
	hlc := nextHLC()
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "automation",
		EntityKey:  autoSyncKey,
		Field:      "run:" + run.ID,
		OpKind:     "set",
		ValueJSON:  marshalJSONString(clean),
		CreatedAt:  time.Now().UTC(),
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordChatSessionOpTx(ctx context.Context, tx *sql.Tx, sess domain.ChatSession) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	clean := sess
	clean.RepoPath = ""
	clean.Running = false
	clean.QueuedMessages = sanitizeChatQueuedMessagesForSync(sess.QueuedMessages)
	hlc := nextHLC()
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "chat",
		EntityKey:  ComputeChatSessionSyncKey(sess),
		Field:      "session",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(clean),
		CreatedAt:  time.Now().UTC(),
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordChatMessageOpTx(ctx context.Context, tx *sql.Tx, msg domain.ChatMessage) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	sessSyncKey := "chat:" + strings.TrimSpace(msg.SessionID)
	var dbSK string
	if err := tx.QueryRowContext(ctx, `SELECT sync_key FROM chat_sessions WHERE id = ?`, msg.SessionID).Scan(&dbSK); err == nil && strings.TrimSpace(dbSK) != "" {
		sessSyncKey = strings.TrimSpace(dbSK)
	}
	clean := msg
	if len(msg.Attachments) > 0 {
		atts := make([]domain.ChatAttachment, len(msg.Attachments))
		for i, a := range msg.Attachments {
			a.Path = ""
			atts[i] = a
		}
		clean.Attachments = atts
	}
	hlc := nextHLC()
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "chat",
		EntityKey:  sessSyncKey,
		Field:      "msg:" + msg.ID,
		OpKind:     "add",
		ValueJSON:  marshalJSONString(clean),
		CreatedAt:  time.Now().UTC(),
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordChatMessageDeleteOpsTx(ctx context.Context, tx *sql.Tx, sessionID string, ids []string) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	sessSyncKey := "chat:" + strings.TrimSpace(sessionID)
	var dbSK string
	if err := tx.QueryRowContext(ctx, `SELECT sync_key FROM chat_sessions WHERE id = ?`, sessionID).Scan(&dbSK); err == nil && strings.TrimSpace(dbSK) != "" {
		sessSyncKey = strings.TrimSpace(dbSK)
	}
	now := time.Now().UTC()
	var ops []domain.SyncOp
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		hlc := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "chat",
			EntityKey:  sessSyncKey,
			Field:      "msg:" + id,
			OpKind:     "remove",
			ValueJSON:  marshalJSONString(id),
			CreatedAt:  now,
		})
	}
	return s.AppendSyncOpsTx(ctx, tx, ops)
}

func (s *Store) recordSharedKVOpTx(ctx context.Context, tx *sql.Tx, key, val string) error {
	if !IsSharedKVKey(key) {
		return nil
	}
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	hlc := nextHLC()
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "setting",
		EntityKey:  "kv:" + strings.TrimSpace(key),
		Field:      "value",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(val),
		CreatedAt:  time.Now().UTC(),
	}
	return s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op})
}

func (s *Store) recordSharedSettingsOpsTx(ctx context.Context, tx *sql.Tx, prevRaw string, cfg domain.AppSettings) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	var prevShared map[string]string
	var prevCreds syncedCredentialsBundle
	hasPrev := strings.TrimSpace(prevRaw) != ""
	if hasPrev {
		if prevCfg, err := decodeAppSettings(true, prevRaw); err == nil {
			prevShared = extractSharedSettingsMap(prevCfg)
			prevCreds = extractCredentialsBundle(prevCfg)
		}
	}
	curShared := extractSharedSettingsMap(cfg)
	now := time.Now().UTC()
	var ops []domain.SyncOp
	emittedKeys := make(map[string]bool, len(sharedAppSettingsKeys))
	for _, k := range sharedAppSettingsKeys {
		newVal, exists := curShared[k]
		prevVal, hadPrev := prevShared[k]
		if !exists {
			if !hasPrev || !hadPrev || prevVal == "" || prevVal == "null" {
				continue
			}
			// An omitempty field was explicitly cleared back to its zero value: emit a null clear op.
			newVal = "null"
		} else if hasPrev && prevVal == newVal {
			continue
		}
		emittedKeys[k] = true
		hlc := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "setting",
			EntityKey:  "app_settings",
			Field:      k,
			OpKind:     "set",
			ValueJSON:  newVal,
			CreatedAt:  now,
		})
	}
	// Keep Yunxiao status scope coherent with its companion filter fields when scope changes.
	if emittedKeys["yunxiaoStatusScope"] {
		for _, depKey := range []string{"yunxiaoSelectedStatuses", "yunxiaoCustomStatus"} {
			if emittedKeys[depKey] {
				continue
			}
			val := curShared[depKey]
			if val == "" {
				val = "null"
			}
			hlc := nextHLC()
			ops = append(ops, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "setting",
				EntityKey:  "app_settings",
				Field:      depKey,
				OpKind:     "set",
				ValueJSON:  val,
				CreatedAt:  now,
			})
		}
	}
	// Credentials are NEVER synced unless syncCredentials is explicitly enabled.
	if s.isSyncCredentialsEnabledTx(ctx, tx, &cfg) {
		curCreds := extractCredentialsBundle(cfg)
		if hasPrev {
			curCreds.ExplicitClear = computeClearedCredentialFields(prevCreds, curCreds)
		}
		if !hasPrev || !jsonEqual(prevCreds, curCreds) {
			hlc := nextHLC()
			ops = append(ops, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "setting",
				EntityKey:  "app_settings",
				Field:      "credentials",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(curCreds),
				CreatedAt:  now,
			})
		}
	}
	return s.AppendSyncOpsTx(ctx, tx, ops)
}

// EmitCredentialsSyncOp explicitly appends a credentials SyncOp for the current AppSettings
// (used when toggling syncCredentials from false -> true without modifying stored tokens).
func (s *Store) EmitCredentialsSyncOp(ctx context.Context) error {
	hostID, nextHLC, ok := s.syncRecorder(ctx)
	if !ok {
		return nil
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var raw string
	qErr := tx.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&raw)
	if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
		return qErr
	}
	cfg, err := decodeAppSettings(qErr == nil && strings.TrimSpace(raw) != "", raw)
	if err != nil {
		return err
	}
	curCreds := extractCredentialsBundle(cfg)
	hlc := nextHLC()
	op := domain.SyncOp{
		OpID:       s.nextOpID(hlc, hostID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "setting",
		EntityKey:  "app_settings",
		Field:      "credentials",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(curCreds),
		CreatedAt:  time.Now().UTC(),
	}
	if err := s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op}); err != nil {
		return err
	}
	return tx.Commit()
}

func isAppSettingsSyncOp(op domain.SyncOp) bool {
	return op.EntityType == "setting" && strings.TrimSpace(op.EntityKey) == "app_settings"
}

// =========================================================================
// Remote Op Application (OriginRemoteSync, Forward Compatible, Zero Echo)
// =========================================================================

// RemoteSyncChangeSummary summarizes which entity domains changed during a remote sync batch
// so callers (UI events, scheduler timers, process cleanup) can react precisely.
type RemoteSyncChangeSummary struct {
	Applied                    int                          `json:"applied"`
	TasksChanged               bool                         `json:"tasksChanged"`
	AutomationsChanged         bool                         `json:"automationsChanged"`
	CodeReviewsChanged         bool                         `json:"codeReviewsChanged"`
	ChatsChanged               bool                         `json:"chatsChanged"`
	SplitJobsChanged           bool                         `json:"splitJobsChanged"`
	DingTalkVoiceChanged       bool                         `json:"dingTalkVoiceChanged"`
	SettingsChanged            bool                         `json:"settingsChanged"`
	HasPendingScheduleOrShelve bool                         `json:"hasPendingScheduleOrShelve"`
	TerminatedTaskIDs          []string                     `json:"terminatedTaskIds,omitempty"`
	RemoteUpdateCommands       []domain.RemoteUpdateCommand `json:"remoteUpdateCommands,omitempty"`
}

func (s *RemoteSyncChangeSummary) addTerminatedTaskID(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	for _, existing := range s.TerminatedTaskIDs {
		if existing == id {
			return
		}
	}
	s.TerminatedTaskIDs = append(s.TerminatedTaskIDs, id)
}

func (s *RemoteSyncChangeSummary) addRemoteUpdateCommand(cmd domain.RemoteUpdateCommand) {
	reqID := strings.TrimSpace(cmd.RequestID)
	if reqID == "" {
		return
	}
	for _, existing := range s.RemoteUpdateCommands {
		if existing.RequestID == reqID {
			return
		}
	}
	s.RemoteUpdateCommands = append(s.RemoteUpdateCommands, cmd)
}

// Merge folds another RemoteSyncChangeSummary into s, deduplicating TerminatedTaskIDs and RemoteUpdateCommands.
func (s *RemoteSyncChangeSummary) Merge(other RemoteSyncChangeSummary) {
	s.Applied += other.Applied
	s.TasksChanged = s.TasksChanged || other.TasksChanged
	s.AutomationsChanged = s.AutomationsChanged || other.AutomationsChanged
	s.CodeReviewsChanged = s.CodeReviewsChanged || other.CodeReviewsChanged
	s.ChatsChanged = s.ChatsChanged || other.ChatsChanged
	s.SplitJobsChanged = s.SplitJobsChanged || other.SplitJobsChanged
	s.DingTalkVoiceChanged = s.DingTalkVoiceChanged || other.DingTalkVoiceChanged
	s.SettingsChanged = s.SettingsChanged || other.SettingsChanged
	s.HasPendingScheduleOrShelve = s.HasPendingScheduleOrShelve || other.HasPendingScheduleOrShelve
	for _, id := range other.TerminatedTaskIDs {
		s.addTerminatedTaskID(id)
	}
	for _, cmd := range other.RemoteUpdateCommands {
		s.addRemoteUpdateCommand(cmd)
	}
}

type remoteTaskOpEffect struct {
	hasPendingScheduleOrShelve bool
	terminatedTaskID           string
}

// ApplyRemoteSyncOp compares op.HLC against sync_field_clocks and, if strictly newer,
// applies the entity mutation inside a single SQLite transaction under OriginRemoteSync
// without emitting any new sync_ops. Unknown entity_types or fields are preserved without
// error for minor-version forward compatibility.
func (s *Store) ApplyRemoteSyncOp(ctx context.Context, op domain.SyncOp) (bool, error) {
	ctx = WithWriteOrigin(ctx, OriginRemoteSync)
	// Serialize remote app_settings mutations with concurrent UpdateSettings/SaveSettings
	// BEFORE beginning the SQLite transaction (same lock order: settingsMu -> db tx -> settingsCacheMu).
	if isAppSettingsSyncOp(op) {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var summary RemoteSyncChangeSummary
	applied, settingsDirty, err := s.applyRemoteSyncOpTx(ctx, tx, op, &summary)
	if err != nil {
		return false, err
	}
	if !applied {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if settingsDirty {
		s.settingsCacheMu.Lock()
		s.settingsCached = false
		s.settingsCacheMu.Unlock()
	}
	return true, nil
}

// ApplyRemoteSyncOpsBatch applies remote SyncOps in transaction chunks of up to 250 ops
// per BeginTx/Commit while preserving exact per-op semantics, lock ordering (settingsMu -> db tx -> settingsCacheMu),
// and zero-echo OriginRemoteSync guarantees.
func (s *Store) ApplyRemoteSyncOpsBatch(ctx context.Context, ops []domain.SyncOp) (int, error) {
	summary, err := s.ApplyRemoteSyncOpsBatchDetailed(ctx, ops)
	return summary.Applied, err
}

// ApplyRemoteSyncOpsBatchDetailed applies remote SyncOps in transaction chunks of up to 250 ops
// and returns a structured summary of changed domains, schedule/shelve triggers, and terminated tasks.
func (s *Store) ApplyRemoteSyncOpsBatchDetailed(ctx context.Context, ops []domain.SyncOp) (RemoteSyncChangeSummary, error) {
	var total RemoteSyncChangeSummary
	if len(ops) == 0 {
		return total, nil
	}
	ctx = WithWriteOrigin(ctx, OriginRemoteSync)
	const maxChunkSize = 250

	for i := 0; i < len(ops); {
		if isAppSettingsSyncOp(ops[i]) {
			end := i + 1
			for end < len(ops) && end-i < maxChunkSize && isAppSettingsSyncOp(ops[end]) {
				end++
			}
			chunkSummary, err := s.applyRemoteSyncOpsChunk(ctx, ops[i:end], true)
			total.Merge(chunkSummary)
			if err != nil {
				return total, err
			}
			i = end
			continue
		}
		end := i + 1
		for end < len(ops) && end-i < maxChunkSize && !isAppSettingsSyncOp(ops[end]) {
			end++
		}
		chunkSummary, err := s.applyRemoteSyncOpsChunk(ctx, ops[i:end], false)
		total.Merge(chunkSummary)
		if err != nil {
			return total, err
		}
		i = end
	}
	return total, nil
}

func (s *Store) applyRemoteSyncOpsChunk(ctx context.Context, chunk []domain.SyncOp, lockSettings bool) (RemoteSyncChangeSummary, error) {
	var summary RemoteSyncChangeSummary
	if len(chunk) == 0 {
		return summary, nil
	}
	if lockSettings {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return summary, err
	}
	defer func() { _ = tx.Rollback() }()

	anySettingsDirty := false
	for _, op := range chunk {
		applied, settingsDirty, err := s.applyRemoteSyncOpTx(ctx, tx, op, &summary)
		if err != nil {
			return RemoteSyncChangeSummary{}, err
		}
		if applied {
			summary.Applied++
		}
		if settingsDirty {
			anySettingsDirty = true
		}
	}
	if summary.Applied == 0 {
		return RemoteSyncChangeSummary{}, nil
	}
	if err := tx.Commit(); err != nil {
		return RemoteSyncChangeSummary{}, err
	}
	if anySettingsDirty {
		s.settingsCacheMu.Lock()
		s.settingsCached = false
		s.settingsCacheMu.Unlock()
	}
	return summary, nil
}

func (s *Store) applyRemoteSyncOpTx(ctx context.Context, tx *sql.Tx, op domain.SyncOp, summary *RemoteSyncChangeSummary) (applied bool, settingsDirty bool, err error) {
	// Resolve canonical key for task entity ops.
	effectiveKey := strings.TrimSpace(op.EntityKey)
	if op.EntityType == "task" {
		effectiveKey = resolveCanonicalSyncKeyTx(ctx, tx, effectiveKey)
	}

	// Gate opt-in remote credentials BEFORE advancing sync_field_clocks so opt-out never poisons
	// the credentials field clock and future opt-in can cleanly apply previously skipped ops.
	if op.EntityType == "setting" && effectiveKey == "app_settings" && op.Field == "credentials" {
		if !s.isSyncCredentialsEnabledTx(ctx, tx, nil) {
			return false, false, nil
		}
	}

	// Check local field clock (strict HLC ordering).
	// CRDT monotonic-max and union/set-merge KV keys never short-circuit on op.HLC <= localHLC:
	// they always execute their commutative merge and advance sync_field_clocks only if op.HLC > localHLC.
	var localHLC string
	err = tx.QueryRowContext(ctx, `
SELECT hlc FROM sync_field_clocks WHERE entity_type = ? AND entity_key = ? AND field = ?`,
		op.EntityType, effectiveKey, op.Field).Scan(&localHLC)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}
	isCRDTMerge := isCRDTMergeSettingOp(op)
	hlcNewer := localHLC == "" || op.HLC > localHLC
	if !hlcNewer && !isCRDTMerge {
		return false, false, nil
	}

	// Check tombstones for non-tombstone entity mutations.
	if op.EntityType == "task" || op.EntityType == "code_review" || op.EntityType == "automation" || op.EntityType == "chat" {
		var tbHLC string
		if qErr := tx.QueryRowContext(ctx, `SELECT deleted_hlc FROM sync_tombstones WHERE entity_type = ? AND sync_key = ?`,
			op.EntityType, effectiveKey).Scan(&tbHLC); qErr == nil && tbHLC != "" {
			if tbHLC >= op.HLC {
				return false, false, nil
			}
			// Strictly newer mutation resurrects the entity: clear the superseded tombstone so future
			// source syncs no longer treat the resurrected entity as deleted.
			_, _ = tx.ExecContext(ctx, `DELETE FROM sync_tombstones WHERE entity_type = ? AND sync_key = ? AND deleted_hlc < ?`,
				op.EntityType, effectiveKey, op.HLC)
			if op.EntityType == "task" {
				_, _ = tx.ExecContext(ctx, `DELETE FROM deleted_task_tombstones WHERE external_id = ?`, effectiveKey)
			}
		}
	}

	preserveRawOp := false
	mutated := true
	var taskEffect remoteTaskOpEffect
	var tombstoneEntityType string
	var tombstoneDeletedTaskID string

	switch op.EntityType {
	case "task":
		resolvedKey, unknownField, eff, aErr := s.applyRemoteTaskOpTx(ctx, tx, effectiveKey, op)
		if aErr != nil {
			return false, false, aErr
		}
		if resolvedKey != "" {
			effectiveKey = resolvedKey
		}
		preserveRawOp = unknownField
		taskEffect = eff

	case "run":
		var run domain.TaskRunProjection
		if uErr := json.Unmarshal([]byte(op.ValueJSON), &run); uErr != nil {
			preserveRawOp = true
		} else {
			if run.RunID == "" {
				run.RunID = effectiveKey
			}
			if err := upsertTaskRunTx(ctx, tx, run); err != nil {
				return false, false, err
			}
		}

	case "writeback":
		if err := s.applyRemoteWritebackOpTx(ctx, tx, op); err != nil {
			return false, false, err
		}

	case "tombstone":
		tbType, delTaskID, tErr := s.applyRemoteTombstoneOpTx(ctx, tx, op)
		if tErr != nil {
			return false, false, tErr
		}
		tombstoneEntityType = tbType
		tombstoneDeletedTaskID = delTaskID

	case "alias":
		var alias domain.TaskAlias
		if uErr := json.Unmarshal([]byte(op.ValueJSON), &alias); uErr == nil && alias.AliasKey != "" && alias.CanonicalKey != "" {
			if alias.HLC == "" {
				alias.HLC = op.HLC
			}
			_, err = tx.ExecContext(ctx, `
INSERT INTO task_aliases(alias_key, canonical_key, reason, hlc) VALUES(?, ?, ?, ?)
ON CONFLICT(alias_key) DO UPDATE SET canonical_key = excluded.canonical_key, reason = excluded.reason, hlc = excluded.hlc
WHERE excluded.hlc >= task_aliases.hlc`,
				alias.AliasKey, alias.CanonicalKey, alias.Reason, alias.HLC)
			if err != nil {
				return false, false, err
			}
		}

	case "code_review":
		if err := s.applyRemoteCodeReviewOpTx(ctx, tx, effectiveKey, op); err != nil {
			return false, false, err
		}

	case "automation":
		unknownField, aErr := s.applyRemoteAutomationOpTx(ctx, tx, effectiveKey, op)
		if aErr != nil {
			return false, false, aErr
		}
		preserveRawOp = unknownField

	case "chat":
		unknownField, aErr := s.applyRemoteChatOpTx(ctx, tx, effectiveKey, op)
		if aErr != nil {
			return false, false, aErr
		}
		preserveRawOp = unknownField

	case "setting":
		dirty, unknownField, changed, aErr := s.applyRemoteSettingOpTx(ctx, tx, op, hlcNewer)
		if aErr != nil {
			return false, false, aErr
		}
		settingsDirty = dirty
		preserveRawOp = unknownField
		mutated = changed

	case "blob_ref":
		keepRaw, bErr := s.applyRemoteBlobRefOpTx(ctx, tx, effectiveKey, op)
		if bErr != nil {
			return false, false, bErr
		}
		preserveRawOp = keepRaw

	case "host_cmd":
		// Host control-plane commands (e.g. remote_update) are not written to business tables;
		// preserve raw op as uploaded and surface them in RemoteSyncChangeSummary.
		preserveRawOp = true

	default:
		// Forward compatibility: unknown entity_type from newer minor version.
		// Preserve raw op as already-uploaded (never re-uploaded as local) and advance clock without error!
		preserveRawOp = true
	}

	if !hlcNewer && !mutated && !preserveRawOp {
		return false, false, nil
	}

	if preserveRawOp {
		created := op.CreatedAt
		if created.IsZero() {
			created = parseHLCTime(op.HLC)
		}
		opID := op.OpID
		if opID == "" {
			opID = s.nextOpID(op.HLC, op.HostID)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO sync_ops(op_id, hlc, host_id, entity_type, entity_key, field, op_kind, value_json, uploaded, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
ON CONFLICT(op_id) DO NOTHING
`, opID, op.HLC, op.HostID, op.EntityType, effectiveKey, op.Field, op.OpKind, op.ValueJSON, created.UTC().Format(time.RFC3339Nano)); err != nil {
			return false, false, err
		}
	}

	if err := advanceFieldClockTx(ctx, tx, op.EntityType, effectiveKey, op.Field, op.HLC); err != nil {
		return false, false, err
	}

	if summary != nil {
		switch op.EntityType {
		case "task":
			summary.TasksChanged = true
			if taskEffect.hasPendingScheduleOrShelve {
				summary.HasPendingScheduleOrShelve = true
			}
			if taskEffect.terminatedTaskID != "" {
				summary.addTerminatedTaskID(taskEffect.terminatedTaskID)
			}
		case "run", "blob_ref", "writeback":
			summary.TasksChanged = true
		case "automation":
			summary.AutomationsChanged = true
		case "code_review":
			summary.CodeReviewsChanged = true
		case "chat":
			summary.ChatsChanged = true
		case "setting":
			if strings.HasPrefix(op.EntityKey, "kv:") {
				kvKey := strings.TrimSpace(strings.TrimPrefix(op.EntityKey, "kv:"))
				if sharedKVWhitelist[kvKey] == "split_jobs_union" {
					summary.SplitJobsChanged = true
				}
				if strings.HasPrefix(kvKey, "dingtalk_voice_") {
					summary.DingTalkVoiceChanged = true
				}
			} else if effectiveKey == "app_settings" && settingsDirty {
				summary.SettingsChanged = true
			}
		case "host_cmd":
			if op.Field == "remote_update" {
				var cmd domain.RemoteUpdateCommand
				if json.Unmarshal([]byte(op.ValueJSON), &cmd) == nil &&
					strings.TrimSpace(cmd.RequestID) != "" &&
					strings.TrimSpace(cmd.TargetHostID) != "" {
					summary.addRemoteUpdateCommand(cmd)
				}
			}
		case "tombstone":
			switch tombstoneEntityType {
			case "task":
				summary.TasksChanged = true
				if tombstoneDeletedTaskID != "" {
					summary.addTerminatedTaskID(tombstoneDeletedTaskID)
				}
			case "automation":
				summary.AutomationsChanged = true
			case "code_review":
				summary.CodeReviewsChanged = true
			case "chat":
				summary.ChatsChanged = true
			}
		}
	}
	return true, settingsDirty, nil
}

func (s *Store) applyRemoteBlobRefOpTx(ctx context.Context, tx *sql.Tx, effectiveKey string, op domain.SyncOp) (preserveRawOp bool, err error) {
	var payload attachmentBlobRefPayload
	_ = json.Unmarshal([]byte(op.ValueJSON), &payload)

	attID := strings.TrimSpace(payload.ID)
	if attID == "" && strings.HasPrefix(op.Field, "att:") {
		attID = strings.TrimSpace(strings.TrimPrefix(op.Field, "att:"))
	}
	taskSyncKey := strings.TrimSpace(payload.TaskSyncKey)
	if taskSyncKey == "" {
		taskSyncKey = strings.TrimSpace(effectiveKey)
	}
	taskSyncKey = resolveCanonicalSyncKeyTx(ctx, tx, taskSyncKey)

	var localTaskID string
	if taskSyncKey != "" {
		_ = tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, taskSyncKey).Scan(&localTaskID)
		if localTaskID == "" {
			_ = tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id = ?`, taskSyncKey).Scan(&localTaskID)
		}
	}

	if op.OpKind == "remove" {
		if attID != "" {
			if localTaskID != "" {
				_, err = tx.ExecContext(ctx, `DELETE FROM task_attachments WHERE task_id = ? AND id = ?`, localTaskID, attID)
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM task_attachments WHERE id = ?`, attID)
			}
			if err != nil {
				return false, err
			}
		}
		// Clear previously preserved blob_ref sync_ops so orphan GC can reclaim deleted attachment blobs.
		_, _ = tx.ExecContext(ctx, `DELETE FROM sync_ops WHERE entity_type = 'blob_ref' AND entity_key = ? AND field = ? AND uploaded = 1`, effectiveKey, op.Field)
		return false, nil
	}

	if attID != "" && localTaskID != "" {
		var existingPath string
		_ = tx.QueryRowContext(ctx, `SELECT stored_path FROM task_attachments WHERE id = ?`, attID).Scan(&existingPath)
		storedPath := ""
		if p := strings.TrimSpace(existingPath); p != "" {
			if info, sErr := os.Stat(p); sErr == nil && info.Mode().IsRegular() {
				storedPath = p
			}
		}
		createdAt := strings.TrimSpace(payload.CreatedAt)
		if createdAt == "" {
			createdAt = parseHLCTime(op.HLC).UTC().Format(time.RFC3339Nano)
		}
		blobSHA := strings.ToLower(strings.TrimSpace(payload.BlobSHA256))
		_, err = tx.ExecContext(ctx, `
INSERT INTO task_attachments(id, task_id, name, stored_path, size_bytes, mime_type, delivered, blob_sha256, created_at)
VALUES(?, ?, ?, ?, ?, ?, 0, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	task_id = excluded.task_id,
	name = CASE WHEN excluded.name != '' THEN excluded.name ELSE task_attachments.name END,
	stored_path = excluded.stored_path,
	size_bytes = CASE WHEN excluded.size_bytes > 0 THEN excluded.size_bytes ELSE task_attachments.size_bytes END,
	mime_type = CASE WHEN excluded.mime_type != '' THEN excluded.mime_type ELSE task_attachments.mime_type END,
	blob_sha256 = CASE WHEN excluded.blob_sha256 != '' THEN excluded.blob_sha256 ELSE task_attachments.blob_sha256 END
`, attID, localTaskID, payload.Name, storedPath, payload.SizeBytes, payload.MimeType, blobSHA, createdAt)
		if err != nil {
			return true, err
		}
	}
	return true, nil
}

func seedTaskFromSyncKey(syncKey string, ts time.Time) domain.Task {
	t := domain.Task{
		SyncKey:         syncKey,
		Status:          domain.StatusInbox,
		WritebackStatus: domain.WritebackNone,
		CreatedAt:       ts,
		UpdatedAt:       ts,
	}
	switch {
	case strings.HasPrefix(syncKey, "yunxiao:"):
		rest := strings.TrimPrefix(syncKey, "yunxiao:")
		parts := strings.SplitN(rest, ":", 2)
		t.Source = domain.SourceYunxiao
		if len(parts) == 2 {
			t.SourceOrgID = parts[0]
			t.ExternalID = parts[1]
		} else {
			t.ExternalID = rest
		}
		t.ID = "tsk_" + shortHashKey(syncKey)
	case strings.HasPrefix(syncKey, "dida365:"):
		t.Source = domain.SourceDida
		t.ExternalID = strings.TrimPrefix(syncKey, "dida365:")
		t.ID = "tsk_" + shortHashKey(syncKey)
	case strings.HasPrefix(syncKey, "dingtalk:"):
		t.Source = domain.SourceDingTalkDida
		t.DingTalkAnchor = syncKey
		t.ExternalID = syncKey
		t.ID = "dt_" + shortHashKey(syncKey)
	case strings.HasPrefix(syncKey, "local:"):
		t.Source = domain.SourceLocal
		localID := strings.TrimPrefix(syncKey, "local:")
		t.ID = localID
		t.ExternalID = localID
	default:
		t.Source = domain.SourceLocal
		id := "tsk_" + shortHashKey(syncKey)
		t.ID = id
		t.ExternalID = id
	}
	return t
}

func shortHashKey(in string) string {
	sum := sha256.Sum256([]byte(in))
	return hex.EncodeToString(sum[:8])
}

func findTaskByExternalCollisionTx(ctx context.Context, tx *sql.Tx, src domain.SourceKind, extID, excludeID string) (otherSyncKey string, otherTask domain.Task, found bool, err error) {
	extID = strings.TrimSpace(extID)
	if src == "" || src == domain.SourceLocal || extID == "" {
		return "", domain.Task{}, false, nil
	}
	var raw string
	var qErr error
	if (src == domain.SourceDida || src == domain.SourceDingTalkDida) && !strings.HasPrefix(extID, "dingtalk:") {
		if excludeID != "" {
			qErr = tx.QueryRowContext(ctx, `
SELECT sync_key, payload_json FROM tasks WHERE source IN (?, ?) AND external_id = ? AND id != ? LIMIT 1`,
				string(domain.SourceDida), string(domain.SourceDingTalkDida), extID, excludeID).Scan(&otherSyncKey, &raw)
		} else {
			qErr = tx.QueryRowContext(ctx, `
SELECT sync_key, payload_json FROM tasks WHERE source IN (?, ?) AND external_id = ? LIMIT 1`,
				string(domain.SourceDida), string(domain.SourceDingTalkDida), extID).Scan(&otherSyncKey, &raw)
		}
	} else {
		if excludeID != "" {
			qErr = tx.QueryRowContext(ctx, `
SELECT sync_key, payload_json FROM tasks WHERE source = ? AND external_id = ? AND id != ? LIMIT 1`,
				string(src), extID, excludeID).Scan(&otherSyncKey, &raw)
		} else {
			qErr = tx.QueryRowContext(ctx, `
SELECT sync_key, payload_json FROM tasks WHERE source = ? AND external_id = ? LIMIT 1`,
				string(src), extID).Scan(&otherSyncKey, &raw)
		}
	}
	if errors.Is(qErr, sql.ErrNoRows) {
		return "", domain.Task{}, false, nil
	}
	if qErr != nil {
		return "", domain.Task{}, false, qErr
	}
	if uErr := json.Unmarshal([]byte(raw), &otherTask); uErr != nil {
		return "", domain.Task{}, false, uErr
	}
	otherSyncKey = strings.TrimSpace(otherSyncKey)
	if otherSyncKey == "" {
		otherSyncKey = ComputeTaskSyncKey(otherTask)
	}
	return otherSyncKey, otherTask, true, nil
}

func loadTaskFieldClocksTx(ctx context.Context, tx *sql.Tx, entityKey string) (map[string]string, error) {
	clocks := make(map[string]string)
	rows, err := tx.QueryContext(ctx, `SELECT field, hlc FROM sync_field_clocks WHERE entity_type = 'task' AND entity_key = ?`, entityKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var field, hlc string
		if rows.Scan(&field, &hlc) == nil {
			field = strings.TrimSpace(field)
			hlc = strings.TrimSpace(hlc)
			if field != "" && hlc != "" {
				clocks[field] = hlc
			}
		}
	}
	return clocks, rows.Err()
}

func recordTaskAliasCollisionTx(ctx context.Context, tx *sql.Tx, aliasKey, canonicalKey, hlc string) error {
	aliasKey = strings.TrimSpace(aliasKey)
	canonicalKey = strings.TrimSpace(canonicalKey)
	if aliasKey == "" || canonicalKey == "" || aliasKey == canonicalKey {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO task_aliases(alias_key, canonical_key, reason, hlc) VALUES(?, ?, 'external_id_collision', ?)
ON CONFLICT(alias_key) DO UPDATE SET canonical_key = excluded.canonical_key, reason = excluded.reason, hlc = excluded.hlc
WHERE excluded.hlc >= task_aliases.hlc`,
		aliasKey, canonicalKey, hlc)
	return err
}

func (s *Store) applyRemoteTaskOpTx(ctx context.Context, tx *sql.Tx, syncKey string, op domain.SyncOp) (resolvedSyncKey string, unknownField bool, effect remoteTaskOpEffect, err error) {
	resolvedSyncKey = syncKey
	var raw string
	var existing *domain.Task
	qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE sync_key = ?`, syncKey).Scan(&raw)
	if qErr == nil {
		var cur domain.Task
		if uErr := json.Unmarshal([]byte(raw), &cur); uErr == nil {
			existing = &cur
		}
	} else if !errors.Is(qErr, sql.ErrNoRows) {
		return resolvedSyncKey, false, effect, qErr
	}

	opTime := parseHLCTime(op.HLC)
	rawVal := []byte(op.ValueJSON)

	// Guard against UNIQUE(source, external_id) collisions when the same external task already exists
	// locally under another sync_key (e.g. dida365:<id> vs dingtalk:<anchor> or yunxiao org variance).
	if existing == nil {
		seed := seedTaskFromSyncKey(syncKey, opTime)
		candSource := seed.Source
		candExtID := seed.ExternalID
		if op.Field == "source" {
			_ = json.Unmarshal(rawVal, &candSource)
		} else if op.Field == "external_id" {
			_ = json.Unmarshal(rawVal, &candExtID)
		}
		if otherSyncKey, otherTask, found, cErr := findTaskByExternalCollisionTx(ctx, tx, candSource, candExtID, ""); cErr != nil {
			return resolvedSyncKey, false, effect, cErr
		} else if found {
			if aErr := recordTaskAliasCollisionTx(ctx, tx, syncKey, otherSyncKey, op.HLC); aErr != nil {
				return resolvedSyncKey, false, effect, aErr
			}
			resolvedSyncKey = otherSyncKey
			// Respect existing canonical field clock so older colliding ops do not regress newer fields.
			var canonHLC string
			if ckErr := tx.QueryRowContext(ctx, `
SELECT hlc FROM sync_field_clocks WHERE entity_type = 'task' AND entity_key = ? AND field = ?`,
				otherSyncKey, op.Field).Scan(&canonHLC); ckErr == nil && canonHLC != "" && op.HLC <= canonHLC {
				return resolvedSyncKey, false, effect, nil
			}
			existing = &otherTask
			syncKey = otherSyncKey
		}
	}

	var t domain.Task
	var prevStatus domain.TaskStatus
	hadExisting := existing != nil
	if existing != nil {
		t = *existing
		prevStatus = existing.Status
	} else {
		t = seedTaskFromSyncKey(syncKey, opTime)
		// Ensure generated local ID doesn't collide with an existing local task ID.
		var tmp string
		if cErr := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id = ?`, t.ID).Scan(&tmp); cErr == nil {
			t.ID = "tsk_" + uuid.NewString()[:12]
		}
	}

	var cpSync *checkpointSyncPayload

	switch {
	case op.Field == "lifecycle_bundle":
		var lb domain.LifecycleBundle
		if uErr := json.Unmarshal(rawVal, &lb); uErr != nil {
			return resolvedSyncKey, false, effect, uErr
		}
		applyLifecycleBundle(&t, lb)
	case op.Field == "source":
		_ = json.Unmarshal(rawVal, &t.Source)
	case op.Field == "external_id":
		_ = json.Unmarshal(rawVal, &t.ExternalID)
	case op.Field == "source_project_id":
		_ = json.Unmarshal(rawVal, &t.SourceProjectID)
	case op.Field == "source_project":
		_ = json.Unmarshal(rawVal, &t.SourceProject)
	case op.Field == "source_org_id":
		_ = json.Unmarshal(rawVal, &t.SourceOrgID)
	case op.Field == "source_label":
		_ = json.Unmarshal(rawVal, &t.SourceLabel)
	case op.Field == "source_url":
		_ = json.Unmarshal(rawVal, &t.SourceURL)
	case op.Field == "source_status":
		_ = json.Unmarshal(rawVal, &t.SourceStatus)
	case op.Field == "source_status_id":
		_ = json.Unmarshal(rawVal, &t.SourceStatusID)
	case op.Field == "source_work_item_type_id":
		_ = json.Unmarshal(rawVal, &t.SourceWorkItemTypeID)
	case op.Field == "source_requester":
		_ = json.Unmarshal(rawVal, &t.SourceRequester)
	case op.Field == "source_channel":
		_ = json.Unmarshal(rawVal, &t.SourceChannel)
	case op.Field == "source_assignee":
		_ = json.Unmarshal(rawVal, &t.SourceAssignee)
	case op.Field == "source_assignee_id":
		_ = json.Unmarshal(rawVal, &t.SourceAssigneeID)
	case op.Field == "source_created_at":
		_ = json.Unmarshal(rawVal, &t.SourceCreatedAt)
	case op.Field == "source_category":
		_ = json.Unmarshal(rawVal, &t.SourceCategory)
	case op.Field == "source_changed":
		_ = json.Unmarshal(rawVal, &t.SourceChanged)
	case op.Field == "source_update_msg":
		_ = json.Unmarshal(rawVal, &t.SourceUpdateMsg)
	case op.Field == "dismissed_source_sig":
		_ = json.Unmarshal(rawVal, &t.DismissedSourceSig)
	case op.Field == "dingtalk_anchor":
		_ = json.Unmarshal(rawVal, &t.DingTalkAnchor)
	case op.Field == "dingtalk_cat":
		_ = json.Unmarshal(rawVal, &t.DingTalkCat)
	case op.Field == "dingtalk_conv_type":
		_ = json.Unmarshal(rawVal, &t.DingTalkConvType)
	case op.Field == "dingtalk_sender_id":
		_ = json.Unmarshal(rawVal, &t.DingTalkSenderID)
	case op.Field == "title":
		_ = json.Unmarshal(rawVal, &t.Title)
	case op.Field == "description":
		_ = json.Unmarshal(rawVal, &t.Description)
	case op.Field == "priority":
		_ = json.Unmarshal(rawVal, &t.Priority)
	case op.Field == "start_at":
		_ = json.Unmarshal(rawVal, &t.StartAt)
	case op.Field == "due_at":
		_ = json.Unmarshal(rawVal, &t.DueAt)
	case op.Field == "progress":
		_ = json.Unmarshal(rawVal, &t.Progress)
	case op.Field == "fields":
		_ = json.Unmarshal(rawVal, &t.Fields)
	case op.Field == "source_media":
		var media []domain.SourceMedia
		if json.Unmarshal(rawVal, &media) == nil {
			// Preserve any existing local cached LocalPath by media ID.
			localPaths := map[string]string{}
			for _, em := range t.SourceMedia {
				if em.ID != "" && em.LocalPath != "" {
					localPaths[em.ID] = em.LocalPath
				}
			}
			for i := range media {
				media[i].LocalPath = localPaths[media[i].ID]
			}
			t.SourceMedia = media
		}
	case op.Field == "latest_progress":
		_ = json.Unmarshal(rawVal, &t.LatestProgress)
	case op.Field == "scheduled_dispatch_at":
		_ = json.Unmarshal(rawVal, &t.ScheduledDispatchAt)
	case op.Field == "scheduled_dispatch":
		var sd *domain.DispatchRequest
		if json.Unmarshal(rawVal, &sd) == nil {
			t.ScheduledDispatch = translateScheduledDispatchToLocalIDsTx(ctx, tx, sd)
		}
	case op.Field == "pinned":
		_ = json.Unmarshal(rawVal, &t.Pinned)
	case op.Field == "handed_off_to":
		_ = json.Unmarshal(rawVal, &t.HandedOffTo)
	case op.Field == "handed_off_to_id":
		_ = json.Unmarshal(rawVal, &t.HandedOffToID)
	case op.Field == "handed_off_at":
		_ = json.Unmarshal(rawVal, &t.HandedOffAt)
	case op.Field == "queue_order":
		_ = json.Unmarshal(rawVal, &t.QueueOrder)
	case op.Field == "station_id":
		_ = json.Unmarshal(rawVal, &t.StationID)
	case op.Field == "station_name":
		_ = json.Unmarshal(rawVal, &t.StationName)
	case op.Field == "owner_host_id":
		_ = json.Unmarshal(rawVal, &t.OwnerHostID)
	case op.Field == "owner_host_name":
		_ = json.Unmarshal(rawVal, &t.OwnerHostName)
	case op.Field == "target_host_id":
		_ = json.Unmarshal(rawVal, &t.TargetHostID)
	case op.Field == "sub_agent":
		_ = json.Unmarshal(rawVal, &t.SubAgent)
	case op.Field == "detachable":
		_ = json.Unmarshal(rawVal, &t.Detachable)
	case op.Field == "repo_label":
		_ = json.Unmarshal(rawVal, &t.RepoLabel)
	case op.Field == "branch_name":
		_ = json.Unmarshal(rawVal, &t.BranchName)
	case op.Field == "is_code_task":
		_ = json.Unmarshal(rawVal, &t.IsCodeTask)
	case op.Field == "permission_mode":
		_ = json.Unmarshal(rawVal, &t.PermissionMode)
	case op.Field == "model":
		_ = json.Unmarshal(rawVal, &t.Model)
	case op.Field == "effort":
		_ = json.Unmarshal(rawVal, &t.Effort)
	case op.Field == "sandbox":
		_ = json.Unmarshal(rawVal, &t.Sandbox)
	case op.Field == "extra_notes":
		_ = json.Unmarshal(rawVal, &t.ExtraNotes)
	case op.Field == "phase":
		_ = json.Unmarshal(rawVal, &t.Phase)
	case op.Field == "started_at":
		_ = json.Unmarshal(rawVal, &t.StartedAt)
	case op.Field == "summary":
		_ = json.Unmarshal(rawVal, &t.Summary)
	case op.Field == "verify_result":
		_ = json.Unmarshal(rawVal, &t.VerifyResult)
	case op.Field == "caveats":
		_ = json.Unmarshal(rawVal, &t.Caveats)
	case op.Field == "artifact_ref":
		_ = json.Unmarshal(rawVal, &t.ArtifactRef)
	case op.Field == "writeback_draft":
		_ = json.Unmarshal(rawVal, &t.WritebackDraft)
	case op.Field == "writeback_status":
		_ = json.Unmarshal(rawVal, &t.WritebackStatus)
	case op.Field == "writeback_error":
		_ = json.Unmarshal(rawVal, &t.WritebackError)
	case op.Field == "writeback_key":
		_ = json.Unmarshal(rawVal, &t.WritebackKey)
	case op.Field == "last_error":
		_ = json.Unmarshal(rawVal, &t.LastError)
	case op.Field == "files":
		_ = json.Unmarshal(rawVal, &t.Files)
	case op.Field == "parent_batch_id":
		var pk string
		if json.Unmarshal(rawVal, &pk) == nil {
			t.ParentBatchID = resolveTaskIDBySyncKeyTx(ctx, tx, pk)
		}
	case op.Field == "depends_on_task_id":
		var dk string
		if json.Unmarshal(rawVal, &dk) == nil {
			t.DependsOnTaskID = resolveTaskIDBySyncKeyTx(ctx, tx, dk)
		}
	case op.Field == "subtasks":
		var subs []domain.BatchSubtask
		if json.Unmarshal(rawVal, &subs) == nil {
			t.Subtasks = translateSubtasksToLocalIDsTx(ctx, tx, subs)
		}
	case op.Field == "split_children":
		var children []domain.SplitChildRecord
		if json.Unmarshal(rawVal, &children) == nil {
			t.SplitChildren = translateSplitChildrenToLocalIDsTx(ctx, tx, children)
		}
	case op.Field == "auto_dispatch_on_dep":
		_ = json.Unmarshal(rawVal, &t.AutoDispatchOnDep)
	case op.Field == "handoff_context":
		_ = json.Unmarshal(rawVal, &t.HandoffContext)
	case op.Field == "use_worktree":
		_ = json.Unmarshal(rawVal, &t.UseWorktree)
	case op.Field == "auto_cross_review":
		_ = json.Unmarshal(rawVal, &t.AutoCrossReview)
	case op.Field == "cross_review_status":
		_ = json.Unmarshal(rawVal, &t.CrossReviewStatus)
	case op.Field == "review_findings":
		_ = json.Unmarshal(rawVal, &t.ReviewFindings)
	case op.Field == "rework_count":
		_ = json.Unmarshal(rawVal, &t.ReworkCount)
	case op.Field == "rework_history":
		_ = json.Unmarshal(rawVal, &t.ReworkHistory)
	case op.Field == "queued_messages":
		_ = json.Unmarshal(rawVal, &t.QueuedMessages)
	case op.Field == "devops":
		_ = json.Unmarshal(rawVal, &t.DevOps)
	case op.Field == "release":
		var rel *domain.ReleaseRecord
		if json.Unmarshal(rawVal, &rel) == nil {
			if rel != nil {
				rel = translateReleaseToLocalIDsTx(ctx, tx, rel)
				// Preserve existing machine-local repo Dir when remote stripped Dir.
				if t.Release != nil && len(t.Release.Repos) > 0 && len(rel.Repos) > 0 {
					dirByCanon := make(map[string]string, len(t.Release.Repos))
					dirByName := make(map[string]string, len(t.Release.Repos))
					for _, er := range t.Release.Repos {
						if strings.TrimSpace(er.Dir) == "" {
							continue
						}
						if c := strings.TrimSpace(er.RepoCanonicalID); c != "" {
							dirByCanon[c] = er.Dir
						}
						if n := strings.TrimSpace(er.Name); n != "" {
							dirByName[n] = er.Dir
						}
					}
					for i := range rel.Repos {
						if strings.TrimSpace(rel.Repos[i].Dir) != "" {
							continue
						}
						if c := strings.TrimSpace(rel.Repos[i].RepoCanonicalID); c != "" && dirByCanon[c] != "" {
							rel.Repos[i].Dir = dirByCanon[c]
						} else if n := strings.TrimSpace(rel.Repos[i].Name); n != "" && dirByName[n] != "" {
							rel.Repos[i].Dir = dirByName[n]
						}
					}
				}
			}
			t.Release = rel
		}
	case op.Field == "active_checkpoint":
		if op.OpKind == "remove" {
			cpSync = &checkpointSyncPayload{Resolved: true, Resolution: "remote_resolved"}
		} else {
			var p checkpointSyncPayload
			if uErr := json.Unmarshal(rawVal, &p); uErr == nil {
				cpSync = &p
			}
		}
	case op.Field == "split_reviewed":
		_ = json.Unmarshal(rawVal, &t.SplitReviewed)
	case op.Field == "split_review_note":
		_ = json.Unmarshal(rawVal, &t.SplitReviewNote)
	case op.Field == "split_ready_prompted":
		_ = json.Unmarshal(rawVal, &t.SplitReadyPrompted)
	case op.Field == "created_at":
		var ts string
		if json.Unmarshal(rawVal, &ts) == nil {
			if parsed, pErr := time.Parse(time.RFC3339Nano, ts); pErr == nil {
				t.CreatedAt = parsed
			}
		}
	case strings.HasPrefix(op.Field, "tags:item:"):
		tag := strings.TrimPrefix(op.Field, "tags:item:")
		if op.OpKind == "remove" {
			filtered := make([]string, 0, len(t.Tags))
			for _, existingTag := range t.Tags {
				if existingTag != tag {
					filtered = append(filtered, existingTag)
				}
			}
			t.Tags = filtered
		} else {
			found := false
			for _, existingTag := range t.Tags {
				if existingTag == tag {
					found = true
					break
				}
			}
			if !found {
				t.Tags = append(t.Tags, tag)
			}
		}
	case strings.HasPrefix(op.Field, "comments:item:"):
		cid := strings.TrimPrefix(op.Field, "comments:item:")
		if op.OpKind == "remove" {
			filtered := make([]domain.TaskComment, 0, len(t.Comments))
			for _, c := range t.Comments {
				if c.ID != cid {
					filtered = append(filtered, c)
				}
			}
			t.Comments = filtered
		} else {
			var c domain.TaskComment
			if json.Unmarshal(rawVal, &c) == nil {
				if c.ID == "" {
					c.ID = cid
				}
				replaced := false
				for i := range t.Comments {
					if t.Comments[i].ID == c.ID {
						t.Comments[i] = c
						replaced = true
						break
					}
				}
				if !replaced {
					t.Comments = append(t.Comments, c)
				}
			}
		}
	case strings.HasPrefix(op.Field, "source_events:item:"):
		eid := strings.TrimPrefix(op.Field, "source_events:item:")
		if op.OpKind == "remove" {
			filtered := make([]domain.SourceNoticeEvent, 0, len(t.SourceEvents))
			for _, ev := range t.SourceEvents {
				if ev.ID != eid {
					filtered = append(filtered, ev)
				}
			}
			t.SourceEvents = filtered
		} else {
			var ev domain.SourceNoticeEvent
			if json.Unmarshal(rawVal, &ev) == nil {
				if ev.ID == "" {
					ev.ID = eid
				}
				replaced := false
				for i := range t.SourceEvents {
					if t.SourceEvents[i].ID == ev.ID {
						t.SourceEvents[i] = ev
						replaced = true
						break
					}
				}
				if !replaced {
					t.SourceEvents = append(t.SourceEvents, ev)
				}
			}
		}
	default:
		// Unknown task field from a newer minor version: preserve raw op without error!
		return resolvedSyncKey, true, effect, nil
	}

	// Never overwrite local runtime fields during remote sync.
	preserveLocalRuntimeFields(&t, existing)

	if t.ExternalID == "" {
		t.ExternalID = t.ID
	}
	if t.WritebackStatus == "" {
		t.WritebackStatus = domain.WritebackNone
	}

	// Second collision guard: if a subsequent field mutation (e.g. external_id or source) would collide
	// with another existing task row's UNIQUE(source, external_id), merge onto that existing row and alias.
	if t.Source != domain.SourceLocal && strings.TrimSpace(t.ExternalID) != "" {
		if otherSyncKey, otherTask, found, cErr := findTaskByExternalCollisionTx(ctx, tx, t.Source, t.ExternalID, t.ID); cErr != nil {
			return resolvedSyncKey, false, effect, cErr
		} else if found {
			if aErr := recordTaskAliasCollisionTx(ctx, tx, syncKey, otherSyncKey, op.HLC); aErr != nil {
				return resolvedSyncKey, false, effect, aErr
			}
			srcClocks, scErr := loadTaskFieldClocksTx(ctx, tx, syncKey)
			if scErr != nil {
				return resolvedSyncKey, false, effect, scErr
			}
			otherClocks, ocErr := loadTaskFieldClocksTx(ctx, tx, otherSyncKey)
			if ocErr != nil {
				return resolvedSyncKey, false, effect, ocErr
			}
			// The current op has already been applied onto t, while sync_field_clocks is advanced
			// only after applyRemoteTaskOpTx returns. Include op.Field/op.HLC in srcClocks so it
			// participates in HLC comparison consistently.
			if op.Field != "" && op.HLC != "" && op.HLC > srcClocks[op.Field] {
				srcClocks[op.Field] = op.HLC
			}

			merged := otherTask
			var winningClocks [][2]string
			srcWins := func(field string) bool {
				srcHLC := srcClocks[field]
				if srcHLC == "" {
					return false
				}
				if otherHLC := otherClocks[field]; otherHLC != "" && srcHLC <= otherHLC {
					return false
				}
				winningClocks = append(winningClocks, [2]string{field, srcHLC})
				return true
			}

			if srcWins("lifecycle_bundle") {
				applyLifecycleBundle(&merged, LifecycleBundleFromTask(t))
			}
			if srcWins("handed_off_to") {
				merged.HandedOffTo = t.HandedOffTo
			}
			if srcWins("handed_off_to_id") {
				merged.HandedOffToID = t.HandedOffToID
			}
			if srcWins("handed_off_at") {
				merged.HandedOffAt = t.HandedOffAt
			}
			if srcWins("parent_batch_id") {
				merged.ParentBatchID = t.ParentBatchID
			}
			if srcWins("due_at") {
				merged.DueAt = t.DueAt
			}
			if srcWins("start_at") {
				merged.StartAt = t.StartAt
			}
			if srcWins("title") {
				merged.Title = t.Title
			}
			if srcWins("description") {
				merged.Description = t.Description
			}
			if srcWins("source_status") {
				merged.SourceStatus = t.SourceStatus
			}
			if srcWins("source_status_id") {
				merged.SourceStatusID = t.SourceStatusID
			}
			if srcWins("writeback_status") {
				merged.WritebackStatus = t.WritebackStatus
			}
			if srcWins("priority") {
				merged.Priority = t.Priority
			}
			if srcWins("fields") {
				merged.Fields = t.Fields
			}
			if srcWins("dingtalk_anchor") {
				merged.DingTalkAnchor = t.DingTalkAnchor
			}
			if srcWins("summary") {
				merged.Summary = t.Summary
			}
			if srcWins("extra_notes") {
				merged.ExtraNotes = t.ExtraNotes
			}
			if srcWins("pinned") {
				merged.Pinned = t.Pinned
			}
			if srcWins("source_url") {
				merged.SourceURL = t.SourceURL
			}
			if srcWins("source_project") {
				merged.SourceProject = t.SourceProject
			}
			if srcWins("source_project_id") {
				merged.SourceProjectID = t.SourceProjectID
			}
			if srcWins("source_org_id") {
				merged.SourceOrgID = t.SourceOrgID
			}
			if srcWins("source_assignee") {
				merged.SourceAssignee = t.SourceAssignee
			}
			if srcWins("source_assignee_id") {
				merged.SourceAssigneeID = t.SourceAssigneeID
			}
			if srcWins("dingtalk_cat") {
				merged.DingTalkCat = t.DingTalkCat
			}
			if srcWins("dingtalk_conv_type") {
				merged.DingTalkConvType = t.DingTalkConvType
			}
			if srcWins("dingtalk_sender_id") {
				merged.DingTalkSenderID = t.DingTalkSenderID
			}
			if srcWins("progress") {
				merged.Progress = t.Progress
			}
			if srcWins("latest_progress") {
				merged.LatestProgress = t.LatestProgress
			}
			if srcWins("scheduled_dispatch_at") {
				merged.ScheduledDispatchAt = t.ScheduledDispatchAt
			}
			if srcWins("scheduled_dispatch") {
				merged.ScheduledDispatch = t.ScheduledDispatch
			}
			if srcWins("writeback_draft") {
				merged.WritebackDraft = t.WritebackDraft
			}
			if srcWins("writeback_error") {
				merged.WritebackError = t.WritebackError
			}
			if srcWins("writeback_key") {
				merged.WritebackKey = t.WritebackKey
			}
			if srcWins("verify_result") {
				merged.VerifyResult = t.VerifyResult
			}
			if srcWins("caveats") {
				merged.Caveats = t.Caveats
			}
			if srcWins("artifact_ref") {
				merged.ArtifactRef = t.ArtifactRef
			}
			if srcWins("source_label") {
				merged.SourceLabel = t.SourceLabel
			}
			if srcWins("source_work_item_type_id") {
				merged.SourceWorkItemTypeID = t.SourceWorkItemTypeID
			}
			if srcWins("source_requester") {
				merged.SourceRequester = t.SourceRequester
			}
			if srcWins("source_channel") {
				merged.SourceChannel = t.SourceChannel
			}
			if srcWins("source_created_at") {
				merged.SourceCreatedAt = t.SourceCreatedAt
			}
			if srcWins("source_category") {
				merged.SourceCategory = t.SourceCategory
			}
			if srcWins("source_changed") {
				merged.SourceChanged = t.SourceChanged
			}
			if srcWins("source_update_msg") {
				merged.SourceUpdateMsg = t.SourceUpdateMsg
			}
			if srcWins("dismissed_source_sig") {
				merged.DismissedSourceSig = t.DismissedSourceSig
			}
			if srcWins("source_media") {
				localPaths := make(map[string]string, len(merged.SourceMedia))
				for _, em := range merged.SourceMedia {
					if em.ID != "" && em.LocalPath != "" {
						localPaths[em.ID] = em.LocalPath
					}
				}
				media := append([]domain.SourceMedia(nil), t.SourceMedia...)
				for i := range media {
					if media[i].LocalPath == "" && media[i].ID != "" {
						media[i].LocalPath = localPaths[media[i].ID]
					}
				}
				merged.SourceMedia = media
			}
			if srcWins("queue_order") {
				merged.QueueOrder = t.QueueOrder
			}
			if srcWins("station_id") {
				merged.StationID = t.StationID
			}
			if srcWins("station_name") {
				merged.StationName = t.StationName
			}
			if srcWins("owner_host_id") {
				merged.OwnerHostID = t.OwnerHostID
			}
			if srcWins("owner_host_name") {
				merged.OwnerHostName = t.OwnerHostName
			}
			if srcWins("target_host_id") {
				merged.TargetHostID = t.TargetHostID
			}
			if srcWins("sub_agent") {
				merged.SubAgent = t.SubAgent
			}
			if srcWins("detachable") {
				merged.Detachable = t.Detachable
			}
			if srcWins("repo_label") {
				merged.RepoLabel = t.RepoLabel
			}
			if srcWins("branch_name") {
				merged.BranchName = t.BranchName
			}
			if srcWins("is_code_task") {
				merged.IsCodeTask = t.IsCodeTask
			}
			if srcWins("permission_mode") {
				merged.PermissionMode = t.PermissionMode
			}
			if srcWins("model") {
				merged.Model = t.Model
			}
			if srcWins("effort") {
				merged.Effort = t.Effort
			}
			if srcWins("sandbox") {
				merged.Sandbox = t.Sandbox
			}
			if srcWins("phase") {
				merged.Phase = t.Phase
			}
			if srcWins("started_at") {
				merged.StartedAt = t.StartedAt
			}
			if srcWins("last_error") {
				merged.LastError = t.LastError
			}
			if srcWins("files") {
				merged.Files = t.Files
			}
			if srcWins("depends_on_task_id") {
				merged.DependsOnTaskID = t.DependsOnTaskID
			}
			if srcWins("subtasks") {
				merged.Subtasks = t.Subtasks
			}
			if srcWins("split_children") {
				merged.SplitChildren = t.SplitChildren
			}
			if srcWins("auto_dispatch_on_dep") {
				merged.AutoDispatchOnDep = t.AutoDispatchOnDep
			}
			if srcWins("handoff_context") {
				merged.HandoffContext = t.HandoffContext
			}
			if srcWins("use_worktree") {
				merged.UseWorktree = t.UseWorktree
			}
			if srcWins("auto_cross_review") {
				merged.AutoCrossReview = t.AutoCrossReview
			}
			if srcWins("cross_review_status") {
				merged.CrossReviewStatus = t.CrossReviewStatus
			}
			if srcWins("review_findings") {
				merged.ReviewFindings = t.ReviewFindings
			}
			if srcWins("rework_count") {
				merged.ReworkCount = t.ReworkCount
			}
			if srcWins("rework_history") {
				merged.ReworkHistory = t.ReworkHistory
			}
			if srcWins("queued_messages") {
				merged.QueuedMessages = t.QueuedMessages
			}
			if srcWins("devops") {
				merged.DevOps = t.DevOps
			}
			if srcWins("release") {
				if t.Release != nil {
					relCopy := *t.Release
					if len(t.Release.Repos) > 0 {
						relCopy.Repos = append([]domain.ReleaseRepoEntry(nil), t.Release.Repos...)
					}
					if merged.Release != nil && len(merged.Release.Repos) > 0 && len(relCopy.Repos) > 0 {
						dirByCanon := make(map[string]string, len(merged.Release.Repos))
						dirByName := make(map[string]string, len(merged.Release.Repos))
						for _, er := range merged.Release.Repos {
							if strings.TrimSpace(er.Dir) == "" {
								continue
							}
							if c := strings.TrimSpace(er.RepoCanonicalID); c != "" {
								dirByCanon[c] = er.Dir
							}
							if n := strings.TrimSpace(er.Name); n != "" {
								dirByName[n] = er.Dir
							}
						}
						for i := range relCopy.Repos {
							if strings.TrimSpace(relCopy.Repos[i].Dir) != "" {
								continue
							}
							if c := strings.TrimSpace(relCopy.Repos[i].RepoCanonicalID); c != "" && dirByCanon[c] != "" {
								relCopy.Repos[i].Dir = dirByCanon[c]
							} else if n := strings.TrimSpace(relCopy.Repos[i].Name); n != "" && dirByName[n] != "" {
								relCopy.Repos[i].Dir = dirByName[n]
							}
						}
					}
					merged.Release = &relCopy
				} else {
					merged.Release = nil
				}
			}
			if srcWins("split_reviewed") {
				merged.SplitReviewed = t.SplitReviewed
			}
			if srcWins("split_review_note") {
				merged.SplitReviewNote = t.SplitReviewNote
			}
			if srcWins("split_ready_prompted") {
				merged.SplitReadyPrompted = t.SplitReadyPrompted
			}

			// Set/list union merge with per-item HLC precedence and clock migration for tags, comments, and source_events.
			mergedTagSet := make(map[string]bool, len(merged.Tags))
			for _, existingTag := range merged.Tags {
				if tg := strings.TrimSpace(existingTag); tg != "" {
					mergedTagSet[tg] = true
				}
			}
			srcTagSet := make(map[string]bool, len(t.Tags))
			for _, rawTag := range t.Tags {
				tg := strings.TrimSpace(rawTag)
				if tg == "" {
					continue
				}
				srcTagSet[tg] = true
				f := "tags:item:" + tg
				srcHLC := srcClocks[f]
				otherHLC := otherClocks[f]
				if mergedTagSet[tg] {
					if srcHLC != "" && (otherHLC == "" || srcHLC > otherHLC) {
						winningClocks = append(winningClocks, [2]string{f, srcHLC})
					}
					continue
				}
				if otherHLC != "" && (srcHLC == "" || otherHLC >= srcHLC) {
					continue
				}
				merged.Tags = append(merged.Tags, tg)
				mergedTagSet[tg] = true
				if srcHLC != "" {
					winningClocks = append(winningClocks, [2]string{f, srcHLC})
				}
			}
			for f := range srcClocks {
				if !strings.HasPrefix(f, "tags:item:") {
					continue
				}
				tg := strings.TrimPrefix(f, "tags:item:")
				if !srcTagSet[tg] && srcWins(f) {
					filtered := make([]string, 0, len(merged.Tags))
					for _, existingTag := range merged.Tags {
						if existingTag != tg {
							filtered = append(filtered, existingTag)
						}
					}
					merged.Tags = filtered
					delete(mergedTagSet, tg)
				}
			}

			mergedCommentIdx := make(map[string]int, len(merged.Comments))
			for i, c := range merged.Comments {
				if c.ID != "" {
					mergedCommentIdx[c.ID] = i
				}
			}
			srcCommentSet := make(map[string]bool, len(t.Comments))
			for _, c := range t.Comments {
				if c.ID == "" {
					continue
				}
				srcCommentSet[c.ID] = true
				f := "comments:item:" + c.ID
				srcHLC := srcClocks[f]
				otherHLC := otherClocks[f]
				if idx, exists := mergedCommentIdx[c.ID]; exists {
					if srcHLC != "" && (otherHLC == "" || srcHLC > otherHLC) {
						merged.Comments[idx] = c
						winningClocks = append(winningClocks, [2]string{f, srcHLC})
					}
					continue
				}
				if otherHLC != "" && (srcHLC == "" || otherHLC >= srcHLC) {
					continue
				}
				mergedCommentIdx[c.ID] = len(merged.Comments)
				merged.Comments = append(merged.Comments, c)
				if srcHLC != "" {
					winningClocks = append(winningClocks, [2]string{f, srcHLC})
				}
			}
			for f := range srcClocks {
				if !strings.HasPrefix(f, "comments:item:") {
					continue
				}
				cid := strings.TrimPrefix(f, "comments:item:")
				if !srcCommentSet[cid] && srcWins(f) {
					filtered := make([]domain.TaskComment, 0, len(merged.Comments))
					for _, c := range merged.Comments {
						if c.ID != cid {
							filtered = append(filtered, c)
						}
					}
					merged.Comments = filtered
				}
			}

			mergedEventIdx := make(map[string]int, len(merged.SourceEvents))
			for i, ev := range merged.SourceEvents {
				if ev.ID != "" {
					mergedEventIdx[ev.ID] = i
				}
			}
			srcEventSet := make(map[string]bool, len(t.SourceEvents))
			for _, ev := range t.SourceEvents {
				if ev.ID == "" {
					continue
				}
				srcEventSet[ev.ID] = true
				f := "source_events:item:" + ev.ID
				srcHLC := srcClocks[f]
				otherHLC := otherClocks[f]
				if idx, exists := mergedEventIdx[ev.ID]; exists {
					if srcHLC != "" && (otherHLC == "" || srcHLC > otherHLC) {
						merged.SourceEvents[idx] = ev
						winningClocks = append(winningClocks, [2]string{f, srcHLC})
					}
					continue
				}
				if otherHLC != "" && (srcHLC == "" || otherHLC >= srcHLC) {
					continue
				}
				mergedEventIdx[ev.ID] = len(merged.SourceEvents)
				merged.SourceEvents = append(merged.SourceEvents, ev)
				if srcHLC != "" {
					winningClocks = append(winningClocks, [2]string{f, srcHLC})
				}
			}
			for f := range srcClocks {
				if !strings.HasPrefix(f, "source_events:item:") {
					continue
				}
				eid := strings.TrimPrefix(f, "source_events:item:")
				if !srcEventSet[eid] && srcWins(f) {
					filtered := make([]domain.SourceNoticeEvent, 0, len(merged.SourceEvents))
					for _, ev := range merged.SourceEvents {
						if ev.ID != eid {
							filtered = append(filtered, ev)
						}
					}
					merged.SourceEvents = filtered
				}
			}
			if op.Field == "external_id" && strings.TrimSpace(t.ExternalID) != "" {
				if srcWins("external_id") || strings.TrimSpace(merged.ExternalID) == "" {
					merged.ExternalID = t.ExternalID
				}
			}
			if op.Field == "source" && t.Source != "" {
				if srcWins("source") {
					merged.Source = t.Source
				}
			}
			if merged.DingTalkAnchor == "" && t.DingTalkAnchor != "" {
				merged.DingTalkAnchor = t.DingTalkAnchor
			}
			if merged.Title == "" && t.Title != "" {
				merged.Title = t.Title
			}
			if merged.Description == "" && t.Description != "" {
				merged.Description = t.Description
			}
			if len(winningClocks) > 0 && t.UpdatedAt.After(merged.UpdatedAt) {
				merged.UpdatedAt = t.UpdatedAt
			}
			for _, wc := range winningClocks {
				if ckErr := advanceFieldClockTx(ctx, tx, "task", otherSyncKey, wc[0], wc[1]); ckErr != nil {
					return resolvedSyncKey, false, effect, ckErr
				}
			}
			preserveLocalRuntimeFields(&merged, &otherTask)
			if existing != nil && existing.ID != "" && existing.ID != merged.ID {
				_, _ = tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, existing.ID)
			}
			t = merged
			syncKey = otherSyncKey
			resolvedSyncKey = otherSyncKey
		}
	}

	t.SyncKey = syncKey
	if opTime.After(t.UpdatedAt) || t.UpdatedAt.IsZero() {
		t.UpdatedAt = opTime
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = t.UpdatedAt
	}

	stored := t
	stored.Steps = nil
	stored.Attachments = nil
	stored.ActiveCheckpoint = nil
	stored.LiveScreen = ""
	b, mErr := json.Marshal(stored)
	if mErr != nil {
		return resolvedSyncKey, false, effect, mErr
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO tasks(id, source, external_id, sync_key, payload_json, status, queue_order, writeback_status, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	source = excluded.source,
	external_id = excluded.external_id,
	sync_key = excluded.sync_key,
	payload_json = excluded.payload_json,
	status = excluded.status,
	queue_order = excluded.queue_order,
	writeback_status = excluded.writeback_status,
	updated_at = excluded.updated_at
`, t.ID, string(t.Source), t.ExternalID, t.SyncKey, string(b), string(t.Status), t.QueueOrder, string(t.WritebackStatus),
		t.CreatedAt.UTC().Format(time.RFC3339Nano), t.UpdatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return resolvedSyncKey, false, effect, err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO task_local_runtime(task_id, repo_path, workspace_path, session_id, orca_pane_key, orca_worktree_id, local_worktree_dirty, updated_at)
VALUES(?, '', '', '', '', '', 0, ?)
`, t.ID, t.UpdatedAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return resolvedSyncKey, false, effect, err
	}

	// Materialize synced active_checkpoint AFTER tasks row exists to satisfy FOREIGN KEY(task_id).
	if cpSync != nil {
		if cpSync.Resolved {
			resolvedAt := opTime
			if cpSync.ResolvedAt != nil && !cpSync.ResolvedAt.IsZero() {
				resolvedAt = cpSync.ResolvedAt.UTC()
			}
			if cpSync.Checkpoint != nil && strings.TrimSpace(cpSync.Checkpoint.ID) != "" {
				cp := *cpSync.Checkpoint
				cp.TaskID = t.ID
				if cp.CreatedAt.IsZero() {
					cp.CreatedAt = opTime
				}
				if cp.ResolvedAt == nil {
					cp.ResolvedAt = &resolvedAt
				}
				if cp.Resolution == "" {
					cp.Resolution = cpSync.Resolution
				}
				if cpBytes, cErr := json.Marshal(cp); cErr == nil {
					_, err = tx.ExecContext(ctx, `
INSERT INTO task_checkpoints(id, task_id, run_id, payload_json, resolved, created_at)
VALUES(?, ?, ?, ?, 1, ?)
ON CONFLICT(id) DO UPDATE SET payload_json = excluded.payload_json, resolved = 1
`, cp.ID, t.ID, cp.RunID, string(cpBytes), cp.CreatedAt.UTC().Format(time.RFC3339Nano))
					if err != nil {
						return resolvedSyncKey, false, effect, err
					}
				}
			}
			if _, rErr := resolveAllCheckpointsLocalTx(ctx, tx, t.ID, cpSync.Resolution, resolvedAt); rErr != nil {
				return resolvedSyncKey, false, effect, rErr
			}
		} else if cpSync.Checkpoint != nil && strings.TrimSpace(cpSync.Checkpoint.ID) != "" {
			cp := *cpSync.Checkpoint
			cp.TaskID = t.ID
			cp.ResolvedAt = nil
			if cp.CreatedAt.IsZero() {
				cp.CreatedAt = opTime
			}
			// Mark any older different unresolved checkpoints on this task as superseded so ActiveCheckpoint returns cp.
			_, _ = tx.ExecContext(ctx, `UPDATE task_checkpoints SET resolved = 1 WHERE task_id = ? AND resolved = 0 AND id != ?`, t.ID, cp.ID)
			cpBytes, cErr := json.Marshal(cp)
			if cErr != nil {
				return resolvedSyncKey, false, effect, cErr
			}
			_, err = tx.ExecContext(ctx, `
INSERT INTO task_checkpoints(id, task_id, run_id, payload_json, resolved, created_at)
VALUES(?, ?, ?, ?, 0, ?)
ON CONFLICT(id) DO UPDATE SET task_id = excluded.task_id, run_id = excluded.run_id, payload_json = excluded.payload_json, resolved = 0
`, cp.ID, t.ID, cp.RunID, string(cpBytes), cp.CreatedAt.UTC().Format(time.RFC3339Nano))
			if err != nil {
				return resolvedSyncKey, false, effect, err
			}
		}
	}

	// Compute task change effects for precise scheduler/UI notification.
	switch op.Field {
	case "scheduled_dispatch_at":
		if t.ScheduledDispatchAt != nil && !t.ScheduledDispatchAt.IsZero() {
			effect.hasPendingScheduleOrShelve = true
		}
	case "scheduled_dispatch":
		if t.ScheduledDispatch != nil {
			effect.hasPendingScheduleOrShelve = true
		}
	case "lifecycle_bundle":
		if (t.Status == domain.StatusShelved && t.ShelvedUntil != nil && !t.ShelvedUntil.IsZero()) ||
			(t.ScheduledDispatchAt != nil && !t.ScheduledDispatchAt.IsZero()) {
			effect.hasPendingScheduleOrShelve = true
		}
		if hadExisting && prevStatus != t.Status {
			wasActive := prevStatus == domain.StatusRunning || prevStatus == domain.StatusNeedsMe || prevStatus == domain.StatusQueued
			isActive := t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusQueued
			isTerminal := t.Status == domain.StatusCancelled || t.Status == domain.StatusArchived || t.Status == domain.StatusDone || t.Status == domain.StatusFailed
			if isTerminal || (wasActive && !isActive) {
				effect.terminatedTaskID = t.ID
			}
		}
	}

	return resolvedSyncKey, false, effect, nil
}

func (s *Store) applyRemoteWritebackOpTx(ctx context.Context, tx *sql.Tx, op domain.SyncOp) error {
	if op.OpKind == "remove" {
		if op.Field == "clear_for_task" {
			var m map[string]string
			_ = json.Unmarshal([]byte(op.ValueJSON), &m)
			tsk := m["taskSyncKey"]
			if tsk == "" {
				tsk = strings.TrimPrefix(op.EntityKey, "task:")
			}
			localTaskID := resolveTaskIDBySyncKeyTx(ctx, tx, tsk)
			_, err := tx.ExecContext(ctx, `DELETE FROM writeback_ledger WHERE task_id = ? OR task_id = ?`, localTaskID, tsk)
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM writeback_ledger WHERE idempotency_key = ?`, op.EntityKey)
		return err
	}
	var payload writebackSyncPayload
	if err := json.Unmarshal([]byte(op.ValueJSON), &payload); err != nil {
		return err
	}
	if payload.IdempotencyKey == "" {
		payload.IdempotencyKey = op.EntityKey
	}
	localTaskID := resolveTaskIDBySyncKeyTx(ctx, tx, payload.TaskSyncKey)
	createdAt := payload.CreatedAt
	if createdAt == "" {
		createdAt = parseHLCTime(op.HLC).Format(time.RFC3339Nano)
	}
	_, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO writeback_ledger(idempotency_key, task_id, source, external_id, content, created_at)
VALUES(?, ?, ?, ?, ?, ?)
`, payload.IdempotencyKey, localTaskID, string(payload.Source), payload.ExternalID, payload.Content, createdAt)
	return err
}

func parseExternalSourceFromSyncKey(syncKey string) (domain.SourceKind, string, bool) {
	sk := strings.TrimSpace(syncKey)
	switch {
	case strings.HasPrefix(sk, "yunxiao:"):
		rest := strings.TrimPrefix(sk, "yunxiao:")
		parts := strings.SplitN(rest, ":", 2)
		ext := strings.TrimSpace(rest)
		if len(parts) == 2 {
			ext = strings.TrimSpace(parts[1])
		}
		if ext != "" {
			return domain.SourceYunxiao, ext, true
		}
	case strings.HasPrefix(sk, "dida365:"):
		ext := strings.TrimSpace(strings.TrimPrefix(sk, "dida365:"))
		if ext != "" {
			return domain.SourceDida, ext, true
		}
	case strings.HasPrefix(sk, "dingtalk:"):
		if strings.TrimSpace(strings.TrimPrefix(sk, "dingtalk:")) != "" {
			return domain.SourceDingTalkDida, sk, true
		}
	}
	return "", "", false
}

func (s *Store) applyRemoteTombstoneOpTx(ctx context.Context, tx *sql.Tx, op domain.SyncOp) (entityType string, deletedTaskID string, err error) {
	var tb domain.SyncTombstone
	if json.Unmarshal([]byte(op.ValueJSON), &tb) != nil || tb.EntityType == "" || tb.SyncKey == "" {
		parts := strings.SplitN(op.EntityKey, ":", 2)
		if len(parts) == 2 {
			tb.EntityType = parts[0]
			tb.SyncKey = parts[1]
		}
	}
	if tb.DeletedHLC == "" {
		tb.DeletedHLC = op.HLC
	}
	if tb.DeletedAt.IsZero() {
		tb.DeletedAt = parseHLCTime(op.HLC)
	}
	if err := upsertSyncTombstoneTx(ctx, tx, tb); err != nil {
		return tb.EntityType, "", err
	}
	switch tb.EntityType {
	case "task":
		canonical := resolveCanonicalSyncKeyTx(ctx, tx, tb.SyncKey)
		if canonical != "" && canonical != tb.SyncKey {
			canonTB := tb
			canonTB.SyncKey = canonical
			if err := upsertSyncTombstoneTx(ctx, tx, canonTB); err != nil {
				return tb.EntityType, "", err
			}
		}
		deletedAtStr := tb.DeletedAt.UTC().Format(time.RFC3339Nano)
		recordExternalTombstone := func(src, extID string) {
			src = strings.TrimSpace(src)
			extID = strings.TrimSpace(extID)
			if src == "" || src == string(domain.SourceLocal) || extID == "" {
				return
			}
			_, _ = tx.ExecContext(ctx, `
INSERT INTO deleted_task_tombstones(source, external_id, deleted_at) VALUES(?, ?, ?)
ON CONFLICT(source, external_id) DO UPDATE SET deleted_at = excluded.deleted_at
`, src, extID, deletedAtStr)
		}
		// Always record external (source, external_id) tombstones derived from the sync_key
		// even when no matching row currently exists in local tasks, preventing resurrection on poll.
		if src, extID, ok := parseExternalSourceFromSyncKey(tb.SyncKey); ok {
			recordExternalTombstone(string(src), extID)
		}
		if canonical != tb.SyncKey {
			if src, extID, ok := parseExternalSourceFromSyncKey(canonical); ok {
				recordExternalTombstone(string(src), extID)
			}
		}

		var id, source, extID string
		qErr := tx.QueryRowContext(ctx, `SELECT id, source, external_id FROM tasks WHERE sync_key = ?`, canonical).Scan(&id, &source, &extID)
		if errors.Is(qErr, sql.ErrNoRows) && canonical != tb.SyncKey {
			qErr = tx.QueryRowContext(ctx, `SELECT id, source, external_id FROM tasks WHERE sync_key = ?`, tb.SyncKey).Scan(&id, &source, &extID)
		}
		if qErr == nil {
			deletedTaskID = id
			recordExternalTombstone(source, extID)
			_, _ = tx.ExecContext(ctx, `DELETE FROM writeback_ledger WHERE task_id = ?`, id)
			_, _ = tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id)
		}
	case "code_review":
		_, _ = tx.ExecContext(ctx, `DELETE FROM code_review_items WHERE sync_key = ?`, tb.SyncKey)
	case "automation":
		var id string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM automations WHERE sync_key = ?`, tb.SyncKey).Scan(&id); err == nil && id != "" {
			_, _ = tx.ExecContext(ctx, `DELETE FROM automation_runs WHERE automation_id = ?`, id)
			_, _ = tx.ExecContext(ctx, `DELETE FROM automations WHERE id = ?`, id)
		}
	case "chat":
		var id string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM chat_sessions WHERE sync_key = ?`, tb.SyncKey).Scan(&id); err == nil && id != "" {
			_, _ = tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id = ?`, id)
			_, _ = tx.ExecContext(ctx, `DELETE FROM chat_sessions WHERE id = ?`, id)
		}
	}
	return tb.EntityType, deletedTaskID, nil
}

func (s *Store) applyRemoteCodeReviewOpTx(ctx context.Context, tx *sql.Tx, syncKey string, op domain.SyncOp) error {
	var item domain.CodeReviewItem
	if err := json.Unmarshal([]byte(op.ValueJSON), &item); err != nil {
		return err
	}
	item.SyncKey = syncKey
	rk := codeReviewRepoKey(item.RepoID, item.RepoName)
	localID := strings.TrimSpace(item.LocalID)
	// Preserve local ID & local paths if existing row matches by sync_key or (repo_key, local_id).
	var existingID, existingRaw string
	if err := tx.QueryRowContext(ctx, `SELECT id, payload_json FROM code_review_items WHERE sync_key = ?`, syncKey).Scan(&existingID, &existingRaw); err != nil && rk != "" && localID != "" {
		_ = tx.QueryRowContext(ctx, `SELECT id, payload_json FROM code_review_items WHERE repo_key = ? AND local_id = ?`, rk, localID).Scan(&existingID, &existingRaw)
	}
	if existingID != "" {
		item.ID = existingID
		var prev domain.CodeReviewItem
		if json.Unmarshal([]byte(existingRaw), &prev) == nil {
			item.RepoPath = prev.RepoPath
			item.InspectedLocalRepo = prev.InspectedLocalRepo
		}
	}
	if item.ID == "" {
		item.ID = "cr_" + shortHashKey(syncKey)
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = parseHLCTime(op.HLC)
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = item.UpdatedAt
	}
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
	payload_json = excluded.payload_json
`, item.ID, rk, localID, item.SyncKey, string(item.Status), mrUpd, item.UpdatedAt.UTC().Format(time.RFC3339Nano), string(raw))
	return err
}

func (s *Store) applyRemoteAutomationOpTx(ctx context.Context, tx *sql.Tx, syncKey string, op domain.SyncOp) (bool, error) {
	switch {
	case op.Field == "rule":
		var rule domain.AutomationRule
		if err := json.Unmarshal([]byte(op.ValueJSON), &rule); err != nil {
			return false, err
		}
		rule.SyncKey = syncKey
		var existingID, existingRaw string
		if err := tx.QueryRowContext(ctx, `SELECT id, payload_json FROM automations WHERE sync_key = ?`, syncKey).Scan(&existingID, &existingRaw); err == nil && existingID != "" {
			rule.ID = existingID
			var prev domain.AutomationRule
			if json.Unmarshal([]byte(existingRaw), &prev) == nil {
				rule.RepoPath = prev.RepoPath
			}
		}
		if rule.ID == "" {
			rule.ID = strings.TrimPrefix(syncKey, "auto:")
		}
		if rule.UpdatedAt.IsZero() {
			rule.UpdatedAt = parseHLCTime(op.HLC)
		}
		if rule.CreatedAt.IsZero() {
			rule.CreatedAt = rule.UpdatedAt
		}
		raw, err := json.Marshal(rule)
		if err != nil {
			return false, err
		}
		en := 0
		if rule.Enabled {
			en = 1
		}
		nextStr := ""
		if rule.NextRunAt != nil && !rule.NextRunAt.IsZero() {
			nextStr = rule.NextRunAt.UTC().Format(time.RFC3339)
		}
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
`, rule.ID, rule.Name, en, nextStr, rule.SyncKey, string(raw), rule.CreatedAt.UTC().Format(time.RFC3339), rule.UpdatedAt.UTC().Format(time.RFC3339))
		return false, err

	case strings.HasPrefix(op.Field, "run:"):
		if op.OpKind == "remove" {
			runID := strings.TrimSpace(strings.TrimPrefix(op.Field, "run:"))
			if runID == "" {
				_ = json.Unmarshal([]byte(op.ValueJSON), &runID)
				runID = strings.TrimSpace(runID)
			}
			if runID == "" {
				return false, nil
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM automation_runs WHERE id = ?`, runID)
			return false, err
		}
		var run domain.AutomationRun
		if err := json.Unmarshal([]byte(op.ValueJSON), &run); err != nil {
			return false, err
		}
		// Resolve automation_id & task_id from sync_keys.
		var localAutoID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM automations WHERE sync_key = ?`, syncKey).Scan(&localAutoID); err == nil && localAutoID != "" {
			run.AutomationID = localAutoID
		} else {
			run.AutomationID = strings.TrimPrefix(syncKey, "auto:")
		}
		if run.TaskID != "" {
			run.TaskID = resolveTaskIDBySyncKeyTx(ctx, tx, run.TaskID)
		}
		if run.StartedAt.IsZero() {
			run.StartedAt = parseHLCTime(op.HLC)
		}
		raw, err := json.Marshal(run)
		if err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO automation_runs(id, automation_id, task_id, status, started_at, payload_json)
VALUES(?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	task_id = excluded.task_id,
	status = excluded.status,
	payload_json = excluded.payload_json
`, run.ID, run.AutomationID, run.TaskID, run.Status, run.StartedAt.UTC().Format(time.RFC3339), string(raw))
		return false, err

	default:
		return true, nil
	}
}

func (s *Store) applyRemoteChatOpTx(ctx context.Context, tx *sql.Tx, syncKey string, op domain.SyncOp) (bool, error) {
	switch {
	case op.Field == "session":
		var sess domain.ChatSession
		if err := json.Unmarshal([]byte(op.ValueJSON), &sess); err != nil {
			return false, err
		}
		sess.SyncKey = syncKey
		sess.Running = false
		sess.QueuedMessages = sanitizeChatQueuedMessagesForSync(sess.QueuedMessages)
		var existingID, existingRaw string
		if err := tx.QueryRowContext(ctx, `SELECT id, payload_json FROM chat_sessions WHERE sync_key = ?`, syncKey).Scan(&existingID, &existingRaw); err == nil && existingID != "" {
			sess.ID = existingID
			var prev domain.ChatSession
			if json.Unmarshal([]byte(existingRaw), &prev) == nil {
				sess.RepoPath = prev.RepoPath
			}
		}
		if sess.ID == "" {
			sess.ID = strings.TrimPrefix(syncKey, "chat:")
		}
		if sess.UpdatedAt.IsZero() {
			sess.UpdatedAt = parseHLCTime(op.HLC)
		}
		if sess.CreatedAt.IsZero() {
			sess.CreatedAt = sess.UpdatedAt
		}
		raw, err := json.Marshal(sess)
		if err != nil {
			return false, err
		}
		pinnedInt := 0
		if sess.Pinned {
			pinnedInt = 1
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO chat_sessions(id, pinned, updated_at, sync_key, payload_json)
VALUES(?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	pinned = excluded.pinned,
	updated_at = excluded.updated_at,
	sync_key = excluded.sync_key,
	payload_json = excluded.payload_json
`, sess.ID, pinnedInt, sess.UpdatedAt.UTC().Format(chatSortTimeLayout), sess.SyncKey, string(raw))
		return false, err

	case strings.HasPrefix(op.Field, "msg:"):
		msgID := strings.TrimPrefix(op.Field, "msg:")
		var localSessID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM chat_sessions WHERE sync_key = ?`, syncKey).Scan(&localSessID); err != nil || localSessID == "" {
			localSessID = strings.TrimPrefix(syncKey, "chat:")
		}
		if op.OpKind == "remove" {
			_, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id = ? AND id = ?`, localSessID, msgID)
			return false, err
		}
		var msg domain.ChatMessage
		if err := json.Unmarshal([]byte(op.ValueJSON), &msg); err != nil {
			return false, err
		}
		if msg.ID == "" {
			msg.ID = msgID
		}
		msg.SessionID = localSessID
		if msg.CreatedAt.IsZero() {
			msg.CreatedAt = parseHLCTime(op.HLC)
		}
		raw, err := json.Marshal(msg)
		if err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO chat_messages(id, session_id, created_at, payload_json)
VALUES(?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET payload_json = excluded.payload_json
`, msg.ID, msg.SessionID, msg.CreatedAt.UTC().Format(chatSortTimeLayout), string(raw))
		return false, err

	default:
		return true, nil
	}
}

func parseRFC3339Flexible(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

type dtProcessedStateJSON struct {
	Order []string       `json:"order"`
	Prios map[string]int `json:"prios"`
}

func parseDTProcessedStateObj(raw string) (dtProcessedStateJSON, bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") {
		return dtProcessedStateJSON{}, false
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal([]byte(s), &probe) != nil {
		return dtProcessedStateJSON{}, false
	}
	_, hasOrder := probe["order"]
	_, hasPrios := probe["prios"]
	if !hasOrder && !hasPrios {
		return dtProcessedStateJSON{}, false
	}
	var st dtProcessedStateJSON
	if json.Unmarshal([]byte(s), &st) != nil {
		return dtProcessedStateJSON{}, false
	}
	if st.Prios == nil {
		st.Prios = map[string]int{}
	}
	return st, true
}

func coerceToDTProcessedState(raw string) dtProcessedStateJSON {
	if st, ok := parseDTProcessedStateObj(raw); ok {
		return st
	}
	out := dtProcessedStateJSON{Prios: map[string]int{}}
	s := strings.TrimSpace(raw)
	if s == "" {
		return out
	}
	var m map[string]int64
	if json.Unmarshal([]byte(s), &m) == nil {
		keys := make([]string, 0, len(m))
		for k := range m {
			if k != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			out.Order = append(out.Order, k)
			out.Prios[k] = int(m[k])
		}
		return out
	}
	var ids []string
	if json.Unmarshal([]byte(s), &ids) == nil {
		for _, id := range ids {
			if id == "" {
				continue
			}
			if _, exists := out.Prios[id]; !exists {
				out.Order = append(out.Order, id)
				out.Prios[id] = 2
			}
		}
	}
	return out
}

func mergeProcessedMsgIDsKV(curVal, remVal string, hlcNewer bool) (string, bool) {
	curTrim := strings.TrimSpace(curVal)
	remTrim := strings.TrimSpace(remVal)
	if remTrim == "" {
		return curVal, false
	}
	if curTrim == "" {
		return remVal, true
	}
	// Format 1: DingTalk worker dtPersistedProcessedState {"order":[...],"prios":{...}}
	_, curIsObj := parseDTProcessedStateObj(curTrim)
	_, remIsObj := parseDTProcessedStateObj(remTrim)
	if curIsObj || remIsObj {
		cur := coerceToDTProcessedState(curTrim)
		rem := coerceToDTProcessedState(remTrim)
		changed := false
		seenRem := make(map[string]bool, len(rem.Order))
		for _, id := range rem.Order {
			if id == "" {
				continue
			}
			seenRem[id] = true
			p := rem.Prios[id]
			if prev, exists := cur.Prios[id]; !exists {
				cur.Order = append(cur.Order, id)
				cur.Prios[id] = p
				changed = true
			} else if p > prev {
				cur.Prios[id] = p
				changed = true
			}
		}
		extra := make([]string, 0)
		for id := range rem.Prios {
			if id != "" && !seenRem[id] {
				extra = append(extra, id)
			}
		}
		sort.Strings(extra)
		for _, id := range extra {
			p := rem.Prios[id]
			if prev, exists := cur.Prios[id]; !exists {
				cur.Order = append(cur.Order, id)
				cur.Prios[id] = p
				changed = true
			} else if p > prev {
				cur.Prios[id] = p
				changed = true
			}
		}
		const maxPersisted = 3000
		if len(cur.Order) > maxPersisted {
			evict := cur.Order[:len(cur.Order)-maxPersisted]
			cur.Order = append([]string(nil), cur.Order[len(cur.Order)-maxPersisted:]...)
			for _, oldID := range evict {
				delete(cur.Prios, oldID)
			}
		}
		if !changed {
			return curVal, false
		}
		if b, err := json.Marshal(cur); err == nil {
			return string(b), true
		}
		return curVal, false
	}
	// Format 2: map[string]int64
	var curMap, remMap map[string]int64
	if json.Unmarshal([]byte(curTrim), &curMap) == nil && json.Unmarshal([]byte(remTrim), &remMap) == nil {
		if curMap == nil {
			curMap = map[string]int64{}
		}
		changed := false
		for k, v := range remMap {
			if prev, ok := curMap[k]; !ok || v > prev {
				curMap[k] = v
				changed = true
			}
		}
		if !changed {
			return curVal, false
		}
		if b, err := json.Marshal(curMap); err == nil {
			return string(b), true
		}
		return curVal, false
	}
	// Format 3: legacy []string
	if merged, ok, changed := mergeStringSetKV(curTrim, remTrim, 3000); ok {
		return merged, changed
	}
	if hlcNewer && remVal != curVal {
		return remVal, true
	}
	return curVal, false
}

func mergeStringSetKV(curVal, remVal string, maxItems int) (merged string, parsed bool, changed bool) {
	curTrim := strings.TrimSpace(curVal)
	remTrim := strings.TrimSpace(remVal)
	if remTrim == "" {
		return curVal, true, false
	}
	if curTrim == "" {
		return remVal, true, true
	}
	var curList, remList []string
	if json.Unmarshal([]byte(curTrim), &curList) != nil || json.Unmarshal([]byte(remTrim), &remList) != nil {
		return curVal, false, false
	}
	seen := make(map[string]bool, len(curList)+len(remList))
	out := make([]string, 0, len(curList)+len(remList))
	for _, s := range curList {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, s := range remList {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		changed = true
	}
	if !changed {
		return curVal, true, false
	}
	if maxItems > 0 && len(out) > maxItems {
		out = out[len(out)-maxItems:]
	}
	b, err := json.Marshal(out)
	if err != nil {
		return curVal, true, false
	}
	return string(b), true, true
}

func extractJSONObjectString(obj map[string]json.RawMessage, key string) string {
	raw, ok := obj[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func extractJSONObjectTime(obj map[string]json.RawMessage, fields []string) time.Time {
	var best time.Time
	for _, f := range fields {
		if s := extractJSONObjectString(obj, f); s != "" {
			if ts, ok := parseRFC3339Flexible(s); ok && ts.After(best) {
				best = ts
			}
		}
	}
	return best
}

func hasJSONObjectDeletedAt(obj map[string]json.RawMessage) bool {
	return extractJSONObjectString(obj, "deletedAt") != ""
}

func mergeObjectSliceKV(curVal, remVal, keyField string, caseInsensitiveKey bool, tsFields []string, maxItems int, preferRemoteOnTie bool) (string, bool) {
	return mergeObjectSliceKVKeys(curVal, remVal, []string{keyField}, caseInsensitiveKey, tsFields, maxItems, preferRemoteOnTie)
}

func mergeObjectSliceKVKeys(curVal, remVal string, keyFields []string, caseInsensitiveKey bool, tsFields []string, maxItems int, preferRemoteOnTie bool) (string, bool) {
	curTrim := strings.TrimSpace(curVal)
	remTrim := strings.TrimSpace(remVal)
	if remTrim == "" {
		return curVal, false
	}
	if curTrim == "" {
		return remVal, true
	}
	var curItems, remItems []map[string]json.RawMessage
	if json.Unmarshal([]byte(curTrim), &curItems) != nil || json.Unmarshal([]byte(remTrim), &remItems) != nil {
		if preferRemoteOnTie && remVal != curVal {
			return remVal, true
		}
		return curVal, false
	}
	normStr := func(s string) string {
		if caseInsensitiveKey {
			return strings.ToLower(s)
		}
		return s
	}
	normKey := func(obj map[string]json.RawMessage) string {
		for _, kf := range keyFields {
			if k := extractJSONObjectString(obj, kf); k != "" {
				return normStr(k)
			}
		}
		return ""
	}
	primaryKey := func(obj map[string]json.RawMessage) string {
		if len(keyFields) == 0 {
			return ""
		}
		return normStr(extractJSONObjectString(obj, keyFields[0]))
	}
	merged := make([]map[string]json.RawMessage, 0, len(curItems)+len(remItems))
	idxByKey := make(map[string]int, len(curItems)+len(remItems))
	for _, item := range curItems {
		k := normKey(item)
		if k != "" {
			if _, exists := idxByKey[k]; exists {
				continue
			}
			idxByKey[k] = len(merged)
		}
		merged = append(merged, item)
	}
	changed := false
	for _, item := range remItems {
		k := normKey(item)
		if k == "" {
			continue
		}
		idx, exists := idxByKey[k]
		if !exists && len(keyFields) > 1 {
			// Rolling-upgrade bridge (forward): incoming item carries primary key (e.g. taskSyncKey)
			// while local item only had fallback key (e.g. taskId) without primary key -> match & promote.
			if pk := primaryKey(item); pk != "" {
				for _, fk := range keyFields[1:] {
					if sec := normStr(extractJSONObjectString(item, fk)); sec != "" {
						if prevIdx, ok := idxByKey[sec]; ok && primaryKey(merged[prevIdx]) == "" {
							idx = prevIdx
							exists = true
							delete(idxByKey, sec)
							idxByKey[k] = idx
							break
						}
					}
				}
			} else {
				// Rolling-upgrade bridge (reverse): older node sent item without primary key (only fallback taskId),
				// while local item already carries primary key (taskSyncKey) + matching fallback key -> match & preserve primary key.
				for i, existing := range merged {
					if primaryKey(existing) == "" {
						continue
					}
					for _, fk := range keyFields[1:] {
						if normStr(extractJSONObjectString(existing, fk)) == k {
							idx = i
							exists = true
							if rawPK, hasPK := existing[keyFields[0]]; hasPK && len(rawPK) > 0 {
								item[keyFields[0]] = rawPK
							}
							break
						}
					}
					if exists {
						break
					}
				}
			}
		}
		if !exists {
			idxByKey[k] = len(merged)
			merged = append(merged, item)
			changed = true
			continue
		}
		tCur := extractJSONObjectTime(merged[idx], tsFields)
		tRem := extractJSONObjectTime(item, tsFields)
		if tRem.After(tCur) {
			merged[idx] = item
			changed = true
		} else if tRem.Equal(tCur) {
			curDel := hasJSONObjectDeletedAt(merged[idx])
			remDel := hasJSONObjectDeletedAt(item)
			if remDel && !curDel {
				// Soft-delete wins ties to prevent deleted records from resurrecting.
				merged[idx] = item
				changed = true
			} else if curDel && !remDel {
				// Keep local soft-deleted tombstone on tie.
			} else if preferRemoteOnTie {
				bCur, _ := json.Marshal(merged[idx])
				bRem, _ := json.Marshal(item)
				if string(bCur) != string(bRem) {
					merged[idx] = item
					changed = true
				}
			}
		}
	}
	if !changed {
		return curVal, false
	}
	if maxItems > 0 && len(merged) > maxItems {
		merged = merged[len(merged)-maxItems:]
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return curVal, false
	}
	return string(b), true
}

func (s *Store) applyRemoteSettingOpTx(ctx context.Context, tx *sql.Tx, op domain.SyncOp, hlcNewer bool) (settingsDirty bool, unknownField bool, changed bool, err error) {
	nowStr := parseHLCTime(op.HLC).Format(time.RFC3339Nano)
	if strings.HasPrefix(op.EntityKey, "kv:") {
		kvKey := strings.TrimSpace(strings.TrimPrefix(op.EntityKey, "kv:"))
		mode, allowed := sharedKVWhitelist[kvKey]
		if !allowed {
			return false, true, false, nil
		}
		var remoteVal string
		if err := json.Unmarshal([]byte(op.ValueJSON), &remoteVal); err != nil {
			remoteVal = op.ValueJSON
		}
		var curVal string
		curErr := tx.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = ?`, kvKey).Scan(&curVal)
		hasCur := curErr == nil && strings.TrimSpace(curVal) != ""

		mergedVal := remoteVal
		didChange := true
		switch mode {
		case "max_ts":
			if hasCur {
				tCur, ok1 := parseRFC3339Flexible(curVal)
				tRem, ok2 := parseRFC3339Flexible(remoteVal)
				if ok1 && ok2 {
					if !tRem.After(tCur) {
						return false, false, false, nil
					}
				} else if !ok2 {
					return false, false, false, nil
				}
			} else if strings.TrimSpace(remoteVal) == "" {
				return false, false, false, nil
			}
		case "msgids_union":
			mergedVal, didChange = mergeProcessedMsgIDsKV(curVal, remoteVal, hlcNewer)
		case "string_set_union":
			if m, ok, ch := mergeStringSetKV(curVal, remoteVal, 2000); ok {
				mergedVal, didChange = m, ch
			} else if !hlcNewer {
				return false, false, false, nil
			}
		case "lessons_union":
			mergedVal, didChange = mergeObjectSliceKV(curVal, remoteVal, "id", false, []string{"updatedAt", "deletedAt", "createdAt"}, 0, hlcNewer)
		case "voice_samples_union":
			mergedVal, didChange = mergeObjectSliceKV(curVal, remoteVal, "id", false, []string{"deletedAt", "sentAt"}, 180, hlcNewer)
		case "release_archives_union":
			mergedVal, didChange = mergeObjectSliceKV(curVal, remoteVal, "version", true, []string{"updatedAt", "deletedAt", "releasedAt"}, 200, hlcNewer)
		case "split_jobs_union":
			mergedVal, didChange = mergeObjectSliceKVKeys(curVal, remoteVal, []string{"taskSyncKey", "taskId"}, false, []string{"updatedAt", "deletedAt", "createdAt"}, 60, hlcNewer)
		default:
			didChange = !hasCur || curVal != remoteVal
		}
		if !didChange {
			return false, false, false, nil
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES(?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, kvKey, mergedVal, nowStr)
		return false, false, err == nil, err
	}

	if op.EntityKey == "app_settings" {
		if op.Field == "credentials" {
			if !s.isSyncCredentialsEnabledTx(ctx, tx, nil) {
				// Respect local opt-out: ignore remote credentials silently.
				return false, false, false, nil
			}
			var creds syncedCredentialsBundle
			if uErr := json.Unmarshal([]byte(op.ValueJSON), &creds); uErr != nil {
				return false, false, false, uErr
			}
			var raw string
			_ = tx.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&raw)
			cfg, _ := decodeAppSettings(strings.TrimSpace(raw) != "", raw)
			for _, cleared := range creds.ExplicitClear {
				switch cleared {
				case "didaToken":
					cfg.DidaToken = ""
					cfg.HasDidaToken = false
				case "didaRefreshToken":
					cfg.DidaRefreshToken = ""
				case "didaTokenExpiresAt":
					cfg.DidaTokenExpiresAt = ""
				case "didaMcpHeaders":
					cfg.DidaMCPHeaders = ""
					cfg.HasDidaMCPHeaders = false
				case "yunxiaoToken":
					cfg.YunxiaoToken = ""
					cfg.HasYunxiaoToken = false
				case "dingTalkToken":
					cfg.DingTalkToken = ""
					cfg.HasDingTalkToken = false
				case "dingTalkAppKey":
					cfg.DingTalkAppKey = ""
				case "dingTalkAppSecret":
					cfg.DingTalkAppSecret = ""
					cfg.HasDingTalkAppSecret = false
				case "polishApiKey":
					cfg.PolishAPIKey = ""
					cfg.HasPolishAPIKey = false
				case "cloudAiApiKey":
					cfg.CloudAIAPIKey = ""
					cfg.HasCloudAIAPIKey = false
				default:
					if strings.HasPrefix(cleared, "customAgentKey:") {
						aid := strings.TrimPrefix(cleared, "customAgentKey:")
						for i := range cfg.CustomAgents {
							if cfg.CustomAgents[i].ID == aid {
								cfg.CustomAgents[i].APIKey = ""
								cfg.CustomAgents[i].HasAPIKey = false
							}
						}
					}
				}
			}
			if creds.DidaToken != "" {
				cfg.DidaToken = creds.DidaToken
			}
			if creds.DidaRefreshToken != "" {
				cfg.DidaRefreshToken = creds.DidaRefreshToken
			}
			if creds.DidaTokenExpiresAt != "" {
				cfg.DidaTokenExpiresAt = creds.DidaTokenExpiresAt
			}
			if creds.DidaMCPHeaders != "" {
				cfg.DidaMCPHeaders = creds.DidaMCPHeaders
			}
			if creds.YunxiaoToken != "" {
				cfg.YunxiaoToken = creds.YunxiaoToken
			}
			if creds.DingTalkToken != "" {
				cfg.DingTalkToken = creds.DingTalkToken
			}
			if creds.DingTalkAppKey != "" {
				cfg.DingTalkAppKey = creds.DingTalkAppKey
			}
			if creds.DingTalkAppSecret != "" {
				cfg.DingTalkAppSecret = creds.DingTalkAppSecret
			}
			if creds.PolishAPIKey != "" {
				cfg.PolishAPIKey = creds.PolishAPIKey
			}
			if creds.CloudAIAPIKey != "" {
				cfg.CloudAIAPIKey = creds.CloudAIAPIKey
			}
			for i := range cfg.CustomAgents {
				if k, ok := creds.CustomAgentKeys[cfg.CustomAgents[i].ID]; ok && k != "" {
					cfg.CustomAgents[i].APIKey = k
				}
			}
			b, mErr := json.Marshal(cfg)
			if mErr != nil {
				return false, false, false, mErr
			}
			_, err = tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES('app_settings', ?, ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, string(b), nowStr)
			return err == nil, false, err == nil, err
		}

		if !sharedAppSettingsKeySet[op.Field] {
			return false, true, false, nil
		}
		var raw string
		_ = tx.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&raw)
		m := map[string]json.RawMessage{}
		if strings.TrimSpace(raw) != "" {
			_ = json.Unmarshal([]byte(raw), &m)
		}
		if op.Field == "customAgents" {
			// Preserve existing local APIKeys on customAgents when merging definitions.
			var existingAgents []domain.CustomAgentConfig
			if prevRaw, ok := m["customAgents"]; ok {
				_ = json.Unmarshal(prevRaw, &existingAgents)
			}
			localKeys := map[string]string{}
			for _, ea := range existingAgents {
				if ea.ID != "" && ea.APIKey != "" {
					localKeys[ea.ID] = ea.APIKey
				}
			}
			var incoming []domain.CustomAgentConfig
			if json.Unmarshal([]byte(op.ValueJSON), &incoming) == nil {
				for i := range incoming {
					incoming[i].APIKey = localKeys[incoming[i].ID]
				}
				if b, mErr := json.Marshal(incoming); mErr == nil {
					m["customAgents"] = b
				}
			}
		} else if strings.TrimSpace(op.ValueJSON) == "null" {
			delete(m, op.Field)
		} else {
			m[op.Field] = json.RawMessage(op.ValueJSON)
		}
		b, mErr := json.Marshal(m)
		if mErr != nil {
			return false, false, false, mErr
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES('app_settings', ?, ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, string(b), nowStr)
		return err == nil, false, err == nil, err
	}

	return false, true, false, nil
}

// =========================================================================
// Historical Baseline Export & Read-Only Dry-Run Merge Preview (Section 7.2)
// =========================================================================

type attachmentBlobRefPayload struct {
	ID                    string `json:"id"`
	TaskSyncKey           string `json:"taskSyncKey"`
	Name                  string `json:"name"`
	SizeBytes             int64  `json:"sizeBytes"`
	MimeType              string `json:"mimeType,omitempty"`
	BlobSHA256            string `json:"blobSha256,omitempty"`
	CreatedAt             string `json:"createdAt"`
	Deferred              bool   `json:"deferred,omitempty"`
	EligibleForBlobUpload bool   `json:"eligibleForBlobUpload,omitempty"`
}

// ExportBaselineOps exports all syncable local records as SyncOps whose HLC physicalMs
// preserves each record's real historical updated_at / created_at timestamp so an older
// host joining later never overwrites newer state on an existing host.
func (s *Store) ExportBaselineOps(ctx context.Context, hostID string, attachmentMaxAgeDays int) ([]domain.SyncOp, error) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		hostID = "local"
	}
	if attachmentMaxAgeDays <= 0 {
		attachmentMaxAgeDays = domain.DefaultAttachmentAgeDays
	}

	tx, err := s.rdb().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var out []domain.SyncOp
	var counter uint16
	nextHistorical := func(ts time.Time) func() string {
		return func() string {
			counter++
			return FormatHistoricalHLC(ts, counter, hostID)
		}
	}
	now := time.Now().UTC()
	attCutoff := now.Add(-time.Duration(attachmentMaxAgeDays) * 24 * time.Hour)

	// Load recorded per-field HLC clocks so baseline/snapshot exports preserve each field's
	// true last-modified HLC instead of inflating unchanged fields to the row's updated_at.
	fieldClocks := make(map[string]map[string]map[string]string)
	if fcRows, fcErr := tx.QueryContext(ctx, `SELECT entity_type, entity_key, field, hlc FROM sync_field_clocks WHERE hlc != ''`); fcErr == nil {
		for fcRows.Next() {
			var et, ek, field, hlc string
			if fcRows.Scan(&et, &ek, &field, &hlc) != nil {
				continue
			}
			hlc = strings.TrimSpace(hlc)
			if hlc == "" {
				continue
			}
			byKey := fieldClocks[et]
			if byKey == nil {
				byKey = make(map[string]map[string]string)
				fieldClocks[et] = byKey
			}
			byField := byKey[ek]
			if byField == nil {
				byField = make(map[string]string)
				byKey[ek] = byField
			}
			byField[field] = hlc
		}
		_ = fcRows.Close()
	}
	recordedFieldHLC := func(entityType, entityKey, field string) string {
		if byKey := fieldClocks[entityType]; byKey != nil {
			if byField := byKey[entityKey]; byField != nil {
				return byField[field]
			}
		}
		return ""
	}

	// 1. Tasks (using per-field sync_field_clocks HLC when recorded, falling back to real historical updated_at)
	taskRows, err := tx.QueryContext(ctx, `SELECT id, sync_key, payload_json, updated_at FROM tasks ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	type taskEntry struct {
		task    domain.Task
		syncKey string
		ts      time.Time
	}
	var tasks []taskEntry
	taskByID := map[string]taskEntry{}
	taskSyncByID := map[string]string{}
	for taskRows.Next() {
		var id, sk, raw, updStr string
		if err := taskRows.Scan(&id, &sk, &raw, &updStr); err != nil {
			continue
		}
		if strings.TrimSpace(sk) != "" {
			taskSyncByID[id] = strings.TrimSpace(sk)
		}
		var t domain.Task
		if json.Unmarshal([]byte(raw), &t) != nil {
			continue
		}
		if strings.TrimSpace(sk) != "" {
			t.SyncKey = strings.TrimSpace(sk)
		} else {
			t.SyncKey = ComputeTaskSyncKey(t)
		}
		ts := t.UpdatedAt
		if ts.IsZero() && updStr != "" {
			ts, _ = time.Parse(time.RFC3339Nano, updStr)
		}
		if ts.IsZero() {
			ts = t.CreatedAt
		}
		te := taskEntry{task: t, syncKey: t.SyncKey, ts: ts}
		tasks = append(tasks, te)
		taskByID[t.ID] = te
		taskSyncByID[t.ID] = t.SyncKey
	}
	_ = taskRows.Close()

	for _, te := range tasks {
		ops := s.buildTaskFieldOps(ctx, tx, nil, te.task, hostID, nextHistorical(te.ts), te.ts, true, taskSyncByID)
		for i := range ops {
			if recHLC := recordedFieldHLC("task", ops[i].EntityKey, ops[i].Field); recHLC != "" {
				ops[i].HLC = recHLC
				ops[i].OpID = s.nextOpID(recHLC, hostID)
				ops[i].CreatedAt = parseHLCTimeOrFallback(recHLC, ops[i].CreatedAt)
			}
		}
		out = append(out, ops...)
	}

	// 1b. Active (unresolved) task_checkpoints (oldest unresolved per task, matching ActiveCheckpoint/ListTasks FIFO)
	cpRows, err := tx.QueryContext(ctx, `SELECT task_id, payload_json, created_at FROM task_checkpoints WHERE resolved = 0 ORDER BY created_at ASC`)
	if err == nil {
		exportedCPTasks := make(map[string]bool)
		for cpRows.Next() {
			var tid, raw, createdStr string
			if cpRows.Scan(&tid, &raw, &createdStr) != nil {
				continue
			}
			if exportedCPTasks[tid] {
				continue
			}
			te, ok := taskByID[tid]
			if !ok {
				continue
			}
			var cp domain.Checkpoint
			if json.Unmarshal([]byte(raw), &cp) != nil || strings.TrimSpace(cp.ID) == "" {
				continue
			}
			exportedCPTasks[tid] = true
			cpTS := cp.CreatedAt
			if cpTS.IsZero() && createdStr != "" {
				cpTS, _ = time.Parse(time.RFC3339Nano, createdStr)
			}
			if cpTS.IsZero() {
				cpTS = te.ts
			}
			cp.TaskID = te.syncKey
			hlc := recordedFieldHLC("task", te.syncKey, "active_checkpoint")
			if hlc == "" {
				hlc = nextHistorical(cpTS)()
			} else {
				cpTS = parseHLCTimeOrFallback(hlc, cpTS)
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "task",
				EntityKey:  te.syncKey,
				Field:      "active_checkpoint",
				OpKind:     "set",
				ValueJSON: marshalJSONString(checkpointSyncPayload{
					Checkpoint: &cp,
					Resolved:   false,
				}),
				CreatedAt: cpTS,
			})
		}
		_ = cpRows.Close()
	}

	// 1c. task_runs: export active runs plus latest paused/review and latest delta-bearing
	// projections per task sync_key so snapshots & newly joined hosts can restore HandoffTaskToLocal
	// workspace deltas and retain referenced delta blobs during orphan GC.
	runRows, err := tx.QueryContext(ctx, `
SELECT run_id, sync_key, status, delta_blob_sha256, payload_json, updated_at
FROM task_runs
WHERE status IN ('running','needs_me','paused','review') OR delta_blob_sha256 != ''
ORDER BY updated_at DESC, run_id DESC`)
	if err == nil {
		exportedRunIDs := make(map[string]bool)
		hasPausedOrReviewByTask := make(map[string]bool)
		hasDeltaByTask := make(map[string]bool)
		for runRows.Next() {
			var runID, sk, status, deltaSHA, raw, updStr string
			if runRows.Scan(&runID, &sk, &status, &deltaSHA, &raw, &updStr) != nil {
				continue
			}
			runID = strings.TrimSpace(runID)
			if runID == "" || exportedRunIDs[runID] {
				continue
			}
			sk = strings.TrimSpace(sk)
			deltaSHA = strings.TrimSpace(deltaSHA)
			isActive := status == string(domain.StatusRunning) || status == string(domain.StatusNeedsMe)
			isPausedOrReview := status == string(domain.StatusPaused) || status == string(domain.StatusReview)
			needForActive := isActive
			needForPausedOrReview := isPausedOrReview && (sk == "" || !hasPausedOrReviewByTask[sk])
			needForDelta := deltaSHA != "" && (sk == "" || !hasDeltaByTask[sk])
			if !needForActive && !needForPausedOrReview && !needForDelta {
				continue
			}
			var run domain.TaskRunProjection
			if json.Unmarshal([]byte(raw), &run) != nil {
				continue
			}
			if strings.TrimSpace(run.RunID) == "" {
				run.RunID = runID
			}
			if strings.TrimSpace(run.SyncKey) == "" {
				run.SyncKey = sk
			}
			exportedRunIDs[runID] = true
			if sk != "" {
				if isPausedOrReview {
					hasPausedOrReviewByTask[sk] = true
				}
				if deltaSHA != "" {
					hasDeltaByTask[sk] = true
				}
			}
			ts := run.UpdatedAt
			if ts.IsZero() && updStr != "" {
				ts, _ = time.Parse(time.RFC3339Nano, updStr)
			}
			if ts.IsZero() {
				ts = run.HeartbeatAt
			}
			hlc := strings.TrimSpace(run.HLC)
			if hlc == "" {
				hlc = nextHistorical(ts)()
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "run",
				EntityKey:  run.RunID,
				Field:      "projection",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(run),
				CreatedAt:  ts,
			})
		}
		_ = runRows.Close()
	}

	// 2. Attachments metadata with 30-day age & non-archived filter
	attRows, err := tx.QueryContext(ctx, `SELECT id, task_id, name, size_bytes, mime_type, blob_sha256, created_at FROM task_attachments ORDER BY created_at ASC`)
	if err == nil {
		for attRows.Next() {
			var aid, tid, name, mime, blobSHA, createdStr string
			var size int64
			if attRows.Scan(&aid, &tid, &name, &size, &mime, &blobSHA, &createdStr) != nil {
				continue
			}
			te, ok := taskByID[tid]
			if !ok {
				continue
			}
			createdAt, _ := time.Parse(time.RFC3339Nano, createdStr)
			if createdAt.IsZero() {
				createdAt = te.ts
			}
			eligible := te.task.Status != domain.StatusArchived && !createdAt.Before(attCutoff)
			opTS := createdAt
			hlc := recordedFieldHLC("blob_ref", te.syncKey, "att:"+aid)
			if hlc == "" {
				hlc = nextHistorical(createdAt)()
			} else {
				opTS = parseHLCTimeOrFallback(hlc, createdAt)
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "blob_ref",
				EntityKey:  te.syncKey,
				Field:      "att:" + aid,
				OpKind:     "set",
				ValueJSON: marshalJSONString(attachmentBlobRefPayload{
					ID:                    aid,
					TaskSyncKey:           te.syncKey,
					Name:                  name,
					SizeBytes:             size,
					MimeType:              mime,
					BlobSHA256:            strings.ToLower(strings.TrimSpace(blobSHA)),
					CreatedAt:             createdAt.UTC().Format(time.RFC3339Nano),
					Deferred:              !eligible,
					EligibleForBlobUpload: eligible,
				}),
				CreatedAt: opTS,
			})
		}
		_ = attRows.Close()
	}

	// 3. writeback_ledger
	wbRows, err := tx.QueryContext(ctx, `SELECT idempotency_key, task_id, source, external_id, content, created_at FROM writeback_ledger ORDER BY created_at ASC`)
	if err == nil {
		for wbRows.Next() {
			var key, tid, src, extID, content, createdStr string
			if wbRows.Scan(&key, &tid, &src, &extID, &content, &createdStr) != nil {
				continue
			}
			ts, _ := time.Parse(time.RFC3339Nano, createdStr)
			if ts.IsZero() {
				if te, ok := taskByID[tid]; ok {
					ts = te.ts
				}
			}
			opTS := ts
			hlc := recordedFieldHLC("writeback", key, "entry")
			if hlc == "" {
				hlc = nextHistorical(ts)()
			} else {
				opTS = parseHLCTimeOrFallback(hlc, ts)
			}
			tsk := resolveSyncKeyByTaskIDCachedTx(ctx, tx, tid, taskSyncByID)
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "writeback",
				EntityKey:  key,
				Field:      "entry",
				OpKind:     "set",
				ValueJSON: marshalJSONString(writebackSyncPayload{
					IdempotencyKey: key,
					TaskSyncKey:    tsk,
					Source:         domain.SourceKind(src),
					ExternalID:     extID,
					Content:        content,
					CreatedAt:      createdStr,
				}),
				CreatedAt: opTS,
			})
		}
		_ = wbRows.Close()
	}

	// 4. sync_tombstones
	tbRows, err := tx.QueryContext(ctx, `SELECT entity_type, sync_key, deleted_hlc, deleted_at FROM sync_tombstones ORDER BY deleted_hlc ASC`)
	if err == nil {
		for tbRows.Next() {
			var et, sk, dhlc, dts string
			if tbRows.Scan(&et, &sk, &dhlc, &dts) != nil {
				continue
			}
			ts, _ := time.Parse(time.RFC3339Nano, dts)
			hlc := dhlc
			if hlc == "" {
				hlc = nextHistorical(ts)()
			}
			tb := domain.SyncTombstone{EntityType: et, SyncKey: sk, DeletedHLC: hlc, DeletedAt: ts}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "tombstone",
				EntityKey:  et + ":" + sk,
				Field:      "deleted",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(tb),
				CreatedAt:  ts,
			})
		}
		_ = tbRows.Close()
	}

	// 5. task_aliases
	alRows, err := tx.QueryContext(ctx, `SELECT alias_key, canonical_key, reason, hlc FROM task_aliases ORDER BY alias_key ASC`)
	if err == nil {
		for alRows.Next() {
			var a domain.TaskAlias
			if alRows.Scan(&a.AliasKey, &a.CanonicalKey, &a.Reason, &a.HLC) != nil {
				continue
			}
			hlc := a.HLC
			if hlc == "" {
				hlc = nextHistorical(time.Time{})()
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "alias",
				EntityKey:  a.AliasKey,
				Field:      "canonical",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(a),
				CreatedAt:  parseHLCTime(hlc),
			})
		}
		_ = alRows.Close()
	}

	// 6. code_review_items
	crRows, err := tx.QueryContext(ctx, `SELECT sync_key, payload_json, updated_at FROM code_review_items ORDER BY updated_at ASC`)
	if err == nil {
		for crRows.Next() {
			var sk, raw, updStr string
			if crRows.Scan(&sk, &raw, &updStr) != nil {
				continue
			}
			var item domain.CodeReviewItem
			if json.Unmarshal([]byte(raw), &item) != nil {
				continue
			}
			if sk != "" {
				item.SyncKey = sk
			} else {
				item.SyncKey = ComputeCodeReviewSyncKey(item)
			}
			item.RepoPath = ""
			item.InspectedLocalRepo = ""
			ts := item.UpdatedAt
			if ts.IsZero() {
				ts, _ = time.Parse(time.RFC3339Nano, updStr)
			}
			hlc := recordedFieldHLC("code_review", item.SyncKey, "item")
			if hlc == "" {
				hlc = nextHistorical(ts)()
			} else {
				ts = parseHLCTimeOrFallback(hlc, ts)
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "code_review",
				EntityKey:  item.SyncKey,
				Field:      "item",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(item),
				CreatedAt:  ts,
			})
		}
		_ = crRows.Close()
	}

	// 7. automations & automation_runs
	autoSyncByID := map[string]string{}
	autoRows, err := tx.QueryContext(ctx, `SELECT id, sync_key, payload_json, updated_at FROM automations ORDER BY created_at ASC`)
	if err == nil {
		for autoRows.Next() {
			var id, sk, raw, updStr string
			if autoRows.Scan(&id, &sk, &raw, &updStr) != nil {
				continue
			}
			var rule domain.AutomationRule
			if json.Unmarshal([]byte(raw), &rule) != nil {
				continue
			}
			if sk != "" {
				rule.SyncKey = sk
			} else {
				rule.SyncKey = ComputeAutomationSyncKey(rule)
			}
			autoSyncByID[id] = rule.SyncKey
			rule.RepoPath = ""
			ts := rule.UpdatedAt
			if ts.IsZero() {
				ts, _ = time.Parse(time.RFC3339, updStr)
			}
			hlc := recordedFieldHLC("automation", rule.SyncKey, "rule")
			if hlc == "" {
				hlc = nextHistorical(ts)()
			} else {
				ts = parseHLCTimeOrFallback(hlc, ts)
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "automation",
				EntityKey:  rule.SyncKey,
				Field:      "rule",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(rule),
				CreatedAt:  ts,
			})
		}
		_ = autoRows.Close()
	}

	arRows, err := tx.QueryContext(ctx, `SELECT payload_json, started_at FROM automation_runs ORDER BY started_at ASC`)
	if err == nil {
		for arRows.Next() {
			var raw, startedStr string
			if arRows.Scan(&raw, &startedStr) != nil {
				continue
			}
			var run domain.AutomationRun
			if json.Unmarshal([]byte(raw), &run) != nil {
				continue
			}
			autoSK := autoSyncByID[run.AutomationID]
			if autoSK == "" {
				autoSK = "auto:" + strings.TrimSpace(run.AutomationID)
			}
			if run.TaskID != "" {
				run.TaskID = resolveSyncKeyByTaskIDCachedTx(ctx, tx, run.TaskID, taskSyncByID)
			}
			run.AutomationID = autoSK
			ts := run.StartedAt
			if ts.IsZero() {
				ts, _ = time.Parse(time.RFC3339, startedStr)
			}
			hlc := recordedFieldHLC("automation", autoSK, "run:"+run.ID)
			if hlc == "" {
				hlc = nextHistorical(ts)()
			} else {
				ts = parseHLCTimeOrFallback(hlc, ts)
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "automation",
				EntityKey:  autoSK,
				Field:      "run:" + run.ID,
				OpKind:     "set",
				ValueJSON:  marshalJSONString(run),
				CreatedAt:  ts,
			})
		}
		_ = arRows.Close()
	}

	// 8. chat_sessions & chat_messages
	chatSyncByID := map[string]string{}
	csRows, err := tx.QueryContext(ctx, `SELECT id, sync_key, payload_json, updated_at FROM chat_sessions ORDER BY updated_at ASC`)
	if err == nil {
		for csRows.Next() {
			var id, sk, raw, updStr string
			if csRows.Scan(&id, &sk, &raw, &updStr) != nil {
				continue
			}
			var sess domain.ChatSession
			if json.Unmarshal([]byte(raw), &sess) != nil {
				continue
			}
			if sk != "" {
				sess.SyncKey = sk
			} else {
				sess.SyncKey = ComputeChatSessionSyncKey(sess)
			}
			chatSyncByID[id] = sess.SyncKey
			sess.RepoPath = ""
			sess.Running = false
			sess.QueuedMessages = sanitizeChatQueuedMessagesForSync(sess.QueuedMessages)
			ts := sess.UpdatedAt
			if ts.IsZero() {
				ts, _ = time.Parse(chatSortTimeLayout, updStr)
			}
			hlc := recordedFieldHLC("chat", sess.SyncKey, "session")
			if hlc == "" {
				hlc = nextHistorical(ts)()
			} else {
				ts = parseHLCTimeOrFallback(hlc, ts)
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "chat",
				EntityKey:  sess.SyncKey,
				Field:      "session",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(sess),
				CreatedAt:  ts,
			})
		}
		_ = csRows.Close()
	}

	cmRows, err := tx.QueryContext(ctx, `SELECT session_id, payload_json, created_at FROM chat_messages ORDER BY created_at ASC`)
	if err == nil {
		for cmRows.Next() {
			var sid, raw, createdStr string
			if cmRows.Scan(&sid, &raw, &createdStr) != nil {
				continue
			}
			var msg domain.ChatMessage
			if json.Unmarshal([]byte(raw), &msg) != nil {
				continue
			}
			chatSK := chatSyncByID[sid]
			if chatSK == "" {
				chatSK = "chat:" + strings.TrimSpace(sid)
			}
			for i := range msg.Attachments {
				msg.Attachments[i].Path = ""
			}
			ts := msg.CreatedAt
			if ts.IsZero() {
				ts, _ = time.Parse(chatSortTimeLayout, createdStr)
			}
			hlc := recordedFieldHLC("chat", chatSK, "msg:"+msg.ID)
			if hlc == "" {
				hlc = nextHistorical(ts)()
			} else {
				ts = parseHLCTimeOrFallback(hlc, ts)
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "chat",
				EntityKey:  chatSK,
				Field:      "msg:" + msg.ID,
				OpKind:     "add",
				ValueJSON:  marshalJSONString(msg),
				CreatedAt:  ts,
			})
		}
		_ = cmRows.Close()
	}

	// 9. Shared kv_settings (whitelist keys & shared app_settings)
	kvRows, err := tx.QueryContext(ctx, `SELECT key, value_json, updated_at FROM kv_settings ORDER BY key ASC`)
	if err == nil {
		for kvRows.Next() {
			var k, v, updStr string
			if kvRows.Scan(&k, &v, &updStr) != nil {
				continue
			}
			ts, _ := time.Parse(time.RFC3339Nano, updStr)
			if k == "app_settings" {
				cfg, dErr := decodeAppSettings(true, v)
				if dErr != nil {
					continue
				}
				shared := extractSharedSettingsMap(cfg)
				for _, sk := range sharedAppSettingsKeys {
					val, ok := shared[sk]
					if !ok {
						continue
					}
					opTS := ts
					hlc := recordedFieldHLC("setting", "app_settings", sk)
					if hlc == "" {
						hlc = nextHistorical(ts)()
					} else {
						opTS = parseHLCTimeOrFallback(hlc, ts)
					}
					out = append(out, domain.SyncOp{
						OpID:       s.nextOpID(hlc, hostID),
						HLC:        hlc,
						HostID:     hostID,
						EntityType: "setting",
						EntityKey:  "app_settings",
						Field:      sk,
						OpKind:     "set",
						ValueJSON:  val,
						CreatedAt:  opTS,
					})
				}
				if s.isSyncCredentialsEnabledTx(ctx, tx, &cfg) {
					opTS := ts
					hlc := recordedFieldHLC("setting", "app_settings", "credentials")
					if hlc == "" {
						hlc = nextHistorical(ts)()
					} else {
						opTS = parseHLCTimeOrFallback(hlc, ts)
					}
					out = append(out, domain.SyncOp{
						OpID:       s.nextOpID(hlc, hostID),
						HLC:        hlc,
						HostID:     hostID,
						EntityType: "setting",
						EntityKey:  "app_settings",
						Field:      "credentials",
						OpKind:     "set",
						ValueJSON:  marshalJSONString(extractCredentialsBundle(cfg)),
						CreatedAt:  opTS,
					})
				}
				continue
			}
			if !IsSharedKVKey(k) {
				continue
			}
			opTS := ts
			hlc := recordedFieldHLC("setting", "kv:"+k, "value")
			if hlc == "" {
				hlc = nextHistorical(ts)()
			} else {
				opTS = parseHLCTimeOrFallback(hlc, ts)
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "setting",
				EntityKey:  "kv:" + k,
				Field:      "value",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(v),
				CreatedAt:  opTS,
			})
		}
		_ = kvRows.Close()
	}

	return out, nil
}

// DryRunMergePreview performs a pure read-only in-memory simulation of merging remoteOps
// into the current local database, returning exact preview counts without mutating SQLite.
func (s *Store) DryRunMergePreview(ctx context.Context, spaceID string, remoteOps []domain.SyncOp) (domain.SyncDryRunPreview, error) {
	preview := domain.SyncDryRunPreview{SpaceID: spaceID}

	localTasks, err := s.ListTasksLight(ctx)
	if err != nil {
		return preview, err
	}
	preview.LocalTaskCount = len(localTasks)

	// Load local writeback keys
	localWB := map[string]bool{}
	if rows, rErr := s.rdb().QueryContext(ctx, `SELECT idempotency_key FROM writeback_ledger`); rErr == nil {
		for rows.Next() {
			var k string
			if rows.Scan(&k) == nil && k != "" {
				localWB[k] = true
			}
		}
		_ = rows.Close()
	}

	// Count local attachments eligible for deferral (>30 days or archived task)
	localTaskByID := make(map[string]domain.Task, len(localTasks))
	for _, t := range localTasks {
		localTaskByID[t.ID] = t
	}
	attCutoff := time.Now().UTC().Add(-time.Duration(domain.DefaultAttachmentAgeDays) * 24 * time.Hour)
	if rows, rErr := s.rdb().QueryContext(ctx, `SELECT task_id, created_at FROM task_attachments`); rErr == nil {
		for rows.Next() {
			var tid, tsStr string
			if rows.Scan(&tid, &tsStr) == nil {
				t, ok := localTaskByID[tid]
				createdAt, _ := time.Parse(time.RFC3339Nano, tsStr)
				if (ok && t.Status == domain.StatusArchived) || (!createdAt.IsZero() && createdAt.Before(attCutoff)) {
					preview.AttachmentsDeferred++
				}
			}
		}
		_ = rows.Close()
	}

	type remoteTaskSummary struct {
		syncKey        string
		source         domain.SourceKind
		status         domain.TaskStatus
		statusHLC      string
		dingTalkAnchor string
		maxHLC         string
	}
	remoteTasks := map[string]*remoteTaskSummary{}
	remoteTombstones := map[string]string{} // syncKey -> deletedHLC
	remoteAliases := map[string]string{}    // aliasKey -> canonicalKey
	remoteWB := map[string]bool{}
	remoteDeferredAtts := map[string]bool{}

	for _, op := range remoteOps {
		switch op.EntityType {
		case "tombstone":
			var tb domain.SyncTombstone
			if json.Unmarshal([]byte(op.ValueJSON), &tb) == nil && tb.EntityType == "task" && tb.SyncKey != "" {
				if prev, ok := remoteTombstones[tb.SyncKey]; !ok || tb.DeletedHLC > prev {
					remoteTombstones[tb.SyncKey] = tb.DeletedHLC
				}
			}
		case "alias":
			var a domain.TaskAlias
			if json.Unmarshal([]byte(op.ValueJSON), &a) == nil && a.AliasKey != "" && a.CanonicalKey != "" {
				remoteAliases[a.AliasKey] = a.CanonicalKey
			}
		case "writeback":
			if op.OpKind != "remove" && op.EntityKey != "" {
				remoteWB[op.EntityKey] = true
			}
		case "blob_ref":
			var att attachmentBlobRefPayload
			if json.Unmarshal([]byte(op.ValueJSON), &att) == nil && att.Deferred {
				remoteDeferredAtts[op.EntityKey+":"+op.Field] = true
			}
		case "task":
			key := strings.TrimSpace(op.EntityKey)
			if key == "" {
				continue
			}
			rt, ok := remoteTasks[key]
			if !ok {
				rt = &remoteTaskSummary{syncKey: key}
				remoteTasks[key] = rt
			}
			if op.HLC > rt.maxHLC {
				rt.maxHLC = op.HLC
			}
			switch op.Field {
			case "lifecycle_bundle":
				if op.HLC >= rt.statusHLC {
					var lb domain.LifecycleBundle
					if json.Unmarshal([]byte(op.ValueJSON), &lb) == nil {
						rt.status = lb.Status
						rt.statusHLC = op.HLC
					}
				}
			case "source":
				_ = json.Unmarshal([]byte(op.ValueJSON), &rt.source)
			case "dingtalk_anchor":
				_ = json.Unmarshal([]byte(op.ValueJSON), &rt.dingTalkAnchor)
			}
		}
	}

	// Exclude remote tasks superseded by remote tombstones.
	for sk, delHLC := range remoteTombstones {
		if rt, ok := remoteTasks[sk]; ok && delHLC >= rt.maxHLC {
			delete(remoteTasks, sk)
		}
	}

	preview.RemoteTaskCount = len(remoteTasks)
	preview.AttachmentsDeferred += len(remoteDeferredAtts)
	for wbKey := range remoteWB {
		if !localWB[wbKey] {
			preview.WritebackKeysMerged++
		}
	}

	// Build anchor index on remote tasks for cross-device DingTalk duplicate detection.
	remoteByAnchor := map[string]string{}
	for sk, rt := range remoteTasks {
		anchor := normalizeDingTalkAnchor(rt.dingTalkAnchor)
		if anchor == "" && strings.HasPrefix(sk, "dingtalk:") {
			anchor = sk
		}
		if anchor != "" {
			remoteByAnchor[anchor] = sk
		}
	}

	matchedRemote := map[string]bool{}
	for _, lt := range localTasks {
		lsk := ComputeTaskSyncKey(lt)
		if canon, ok := remoteAliases[lsk]; ok {
			lsk = canon
		}
		if rt, ok := remoteTasks[lsk]; ok {
			matchedRemote[lsk] = true
			if lt.Source != domain.SourceLocal || !strings.HasPrefix(lsk, "local:") {
				preview.MatchedExternalTasks++
			}
			if rt.status != "" && lt.Status != rt.status {
				preview.StatusConflicts++
			}
			continue
		}
		// Check DingTalk anchor duplicate with different sync_key (e.g. dida365:<id> vs dingtalk:<anchor>).
		anchor := normalizeDingTalkAnchor(lt.DingTalkAnchor)
		if anchor != "" {
			if rsk, ok := remoteByAnchor[anchor]; ok {
				matchedRemote[rsk] = true
				preview.DingTalkDupsMerged++
				preview.MatchedExternalTasks++
				if rt := remoteTasks[rsk]; rt != nil && rt.status != "" && lt.Status != rt.status {
					preview.StatusConflicts++
				}
				continue
			}
		}
		preview.LocalOnlyTasksKept++
	}

	for rsk := range remoteTasks {
		if !matchedRemote[rsk] {
			preview.RemoteOnlyTasksAdded++
		}
	}

	return preview, nil
}

func normalizeDingTalkAnchor(anchor string) string {
	anchor = strings.TrimSpace(anchor)
	if anchor == "" {
		return ""
	}
	if strings.HasPrefix(anchor, "dingtalk:") {
		return anchor
	}
	return "dingtalk:" + anchor
}

// ResetSyncableTablesForSpaceJoin atomically clears all syncable entity/metadata tables
// inside a single transaction while preserving local identity, paired devices, kv_settings,
// sync_space_meta, and local_repo_mappings.
func (s *Store) ResetSyncableTablesForSpaceJoin(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin reset syncable tables: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	tables := []string{
		"task_steps",
		"task_checkpoints",
		"task_attachments",
		"task_screens",
		"task_local_runtime",
		"tasks",
		"code_review_items",
		"automation_runs",
		"automations",
		"chat_messages",
		"chat_sessions",
		"writeback_ledger",
		"deleted_task_tombstones",
		"sync_tombstones",
		"sync_field_clocks",
		"task_aliases",
		"sync_cursors",
		"task_runs",
		"sync_ops",
	}
	for _, tbl := range tables {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+tbl); err != nil {
			return fmt.Errorf("store: reset table %s: %w", tbl, err)
		}
	}
	sharedKeys := make([]string, 0, len(sharedKVWhitelist))
	for k := range sharedKVWhitelist {
		sharedKeys = append(sharedKeys, k)
	}
	sort.Strings(sharedKeys)
	for _, k := range sharedKeys {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kv_settings WHERE key = ?`, k); err != nil {
			return fmt.Errorf("store: reset shared kv %s: %w", k, err)
		}
	}
	return tx.Commit()
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func normalizeExplicitBlobHash(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "sha256:")
	s = strings.TrimPrefix(s, "blob:")
	s = strings.TrimPrefix(s, "blobs/")
	s = strings.TrimSuffix(s, ".enc")
	s = strings.TrimSpace(s)
	if isHex64(s) {
		return strings.ToLower(s)
	}
	return s
}

func extractSHA256FromToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	norm := normalizeExplicitBlobHash(s)
	if isHex64(norm) {
		return norm
	}
	base := strings.TrimSuffix(filepath.Base(s), ".enc")
	if isHex64(base) {
		return strings.ToLower(base)
	}
	if ext := filepath.Ext(base); ext != "" {
		stem := strings.TrimSuffix(base, ext)
		if isHex64(stem) {
			return strings.ToLower(stem)
		}
	}
	for _, sep := range []string{":", "/"} {
		for _, part := range strings.Split(s, sep) {
			p := strings.TrimSuffix(strings.TrimSpace(part), ".enc")
			if isHex64(p) {
				return strings.ToLower(p)
			}
		}
	}
	return ""
}

func fileContentSHA256(path string) (string, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 100*1024*1024 {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func isBlobHashJSONKey(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "sha256", "blobsha256", "blob_sha256", "blobhash", "blob_hash", "hash",
		"contentsha256", "content_sha256", "deltablobsha256", "delta_blob_sha256":
		return true
	default:
		return false
	}
}

func collectBlobHashesFromJSONValue(v any, out map[string]bool) {
	switch val := v.(type) {
	case string:
		if h := extractSHA256FromToken(val); h != "" {
			out[h] = true
		}
	case map[string]any:
		for k, sub := range val {
			if s, ok := sub.(string); ok && isBlobHashJSONKey(k) {
				if h := normalizeExplicitBlobHash(s); h != "" {
					out[h] = true
				}
				continue
			}
			collectBlobHashesFromJSONValue(sub, out)
		}
	case []any:
		for _, item := range val {
			collectBlobHashesFromJSONValue(item, out)
		}
	}
}

// ListReferencedBlobHashes returns all SHA-256 blob hashes referenced by task_runs.delta_blob_sha256,
// task_attachments, and sync_ops (entity_type = 'blob_ref') so orphan blob GC never deletes live blobs.
func (s *Store) ListReferencedBlobHashes(ctx context.Context) (map[string]bool, error) {
	refs := make(map[string]bool)

	// 1. task_runs.delta_blob_sha256
	runRows, err := s.rdb().QueryContext(ctx, `SELECT DISTINCT delta_blob_sha256 FROM task_runs WHERE delta_blob_sha256 != ''`)
	if err != nil {
		return nil, fmt.Errorf("store: list task_runs blob hashes: %w", err)
	}
	for runRows.Next() {
		var h string
		if sErr := runRows.Scan(&h); sErr == nil {
			if norm := normalizeExplicitBlobHash(h); norm != "" {
				refs[norm] = true
			}
		}
	}
	_ = runRows.Close()
	if err := runRows.Err(); err != nil {
		return nil, err
	}

	// 2. task_attachments (read persisted blob_sha256 / token directly from SQLite; never open/hash disk files on startup)
	hasBlobCol := s.hasColumn(ctx, "task_attachments", "blob_sha256")
	attQuery := `SELECT id, stored_path FROM task_attachments`
	if hasBlobCol {
		attQuery = `SELECT id, stored_path, blob_sha256 FROM task_attachments`
	}
	attRows, err := s.rdb().QueryContext(ctx, attQuery)
	if err != nil {
		return nil, fmt.Errorf("store: list task_attachments blob hashes: %w", err)
	}
	for attRows.Next() {
		var id, storedPath, blobCol string
		if hasBlobCol {
			if sErr := attRows.Scan(&id, &storedPath, &blobCol); sErr != nil {
				continue
			}
			if norm := normalizeExplicitBlobHash(blobCol); norm != "" {
				refs[norm] = true
			}
		} else {
			if sErr := attRows.Scan(&id, &storedPath); sErr != nil {
				continue
			}
		}
		if h := extractSHA256FromToken(id); h != "" {
			refs[h] = true
		}
		if h := extractSHA256FromToken(storedPath); h != "" {
			refs[h] = true
		} else if strings.HasPrefix(strings.TrimSpace(storedPath), "blobs/") || strings.HasPrefix(strings.TrimSpace(storedPath), "blob:") || strings.HasPrefix(strings.TrimSpace(storedPath), "sha256:") {
			if norm := normalizeExplicitBlobHash(storedPath); norm != "" {
				refs[norm] = true
			}
		}
	}
	_ = attRows.Close()
	if err := attRows.Err(); err != nil {
		return nil, err
	}

	// 3. sync_ops (entity_type = 'blob_ref')
	opRows, err := s.rdb().QueryContext(ctx, `SELECT entity_key, field, value_json FROM sync_ops WHERE entity_type = 'blob_ref'`)
	if err != nil {
		return nil, fmt.Errorf("store: list sync_ops blob_ref hashes: %w", err)
	}
	for opRows.Next() {
		var entityKey, field, valJSON string
		if sErr := opRows.Scan(&entityKey, &field, &valJSON); sErr != nil {
			continue
		}
		if h := extractSHA256FromToken(entityKey); h != "" {
			refs[h] = true
		}
		if h := extractSHA256FromToken(field); h != "" {
			refs[h] = true
		}
		var parsed any
		if json.Unmarshal([]byte(valJSON), &parsed) == nil {
			collectBlobHashesFromJSONValue(parsed, refs)
		} else if h := extractSHA256FromToken(valJSON); h != "" {
			refs[h] = true
		}
	}
	_ = opRows.Close()
	if err := opRows.Err(); err != nil {
		return nil, err
	}

	// 4. chat_messages (attachments[].blobSha256)
	chatRows, err := s.rdb().QueryContext(ctx, `SELECT payload_json FROM chat_messages WHERE payload_json LIKE '%blobSha256%'`)
	if err == nil {
		for chatRows.Next() {
			var payloadJSON string
			if sErr := chatRows.Scan(&payloadJSON); sErr != nil {
				continue
			}
			var parsed any
			if json.Unmarshal([]byte(payloadJSON), &parsed) == nil {
				collectBlobHashesFromJSONValue(parsed, refs)
			}
		}
		_ = chatRows.Close()
	}

	// 5. chat_sessions (queuedMessages[].attachments[].blobSha256)
	chatSessRows, err := s.rdb().QueryContext(ctx, `SELECT payload_json FROM chat_sessions WHERE payload_json LIKE '%blobSha256%'`)
	if err == nil {
		for chatSessRows.Next() {
			var payloadJSON string
			if sErr := chatSessRows.Scan(&payloadJSON); sErr != nil {
				continue
			}
			var parsed any
			if json.Unmarshal([]byte(payloadJSON), &parsed) == nil {
				collectBlobHashesFromJSONValue(parsed, refs)
			}
		}
		_ = chatSessRows.Close()
	}

	return refs, nil
}
