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
	"math"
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

func isValidHLCFormat(hlc string) bool {
	parts := strings.SplitN(strings.TrimSpace(hlc), "-", 3)
	if len(parts) != 3 || len(parts[0]) != 16 || len(parts[1]) != 4 || parts[2] == "" {
		return false
	}
	ms, err := strconv.ParseUint(parts[0], 16, 64)
	if err != nil || ms > math.MaxInt64 {
		return false
	}
	if _, err := strconv.ParseUint(parts[1], 16, 16); err != nil {
		return false
	}
	return true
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

type lifecycleBundleWire struct {
	domain.LifecycleBundle
	NeedsMeSince *time.Time `json:"nms,omitempty"`
}

func lifecycleBundleWireFromTask(t domain.Task) lifecycleBundleWire {
	return lifecycleBundleWire{
		LifecycleBundle: LifecycleBundleFromTask(t),
		NeedsMeSince:    t.NeedsMeSince,
	}
}

func applyLifecycleBundleWire(t *domain.Task, lb lifecycleBundleWire) {
	applyLifecycleBundle(t, lb.LifecycleBundle)
	t.NeedsMeSince = lb.NeedsMeSince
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
CREATE INDEX IF NOT EXISTS idx_sync_tombstones_deleted_at ON sync_tombstones(deleted_at);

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
CREATE INDEX IF NOT EXISTS idx_task_runs_delta ON task_runs(delta_blob_sha256) WHERE delta_blob_sha256 != '';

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

CREATE INDEX IF NOT EXISTS idx_task_aliases_canonical ON task_aliases(canonical_key);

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
CREATE INDEX IF NOT EXISTS idx_att_blobs_created ON task_attachments(created_at DESC) WHERE blob_sha256 != '';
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
		id              string
		syncKey         string
		updatedAt       string
		task            domain.Task
		unmarshalFailed bool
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
		unmarshalFailed := false
		if json.Unmarshal([]byte(raw), &t) != nil {
			unmarshalFailed = true
			t.ID = id
		}
		if t.ID == "" {
			t.ID = id
		}
		all = append(all, rowItem{id: id, syncKey: strings.TrimSpace(sk), updatedAt: upd, task: t, unmarshalFailed: unmarshalFailed})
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
					cand := ""
					switch item.task.Source {
					case domain.SourceDida, domain.SourceDingTalkDida:
						if !strings.HasPrefix(ext, "dingtalk:") {
							cand = "dida365:" + ext
						}
					case domain.SourceYunxiao:
						cand = fmt.Sprintf("yunxiao:%s:%s:dup:%s", strings.TrimSpace(item.task.SourceOrgID), ext, item.id)
					}
					if cand != "" && !usedKeys[cand] {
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
		if item.unmarshalFailed {
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET sync_key = ? WHERE id = ?`, u.finalKey, item.id); err != nil {
				return fmt.Errorf("store: update task sync_key %s: %w", item.id, err)
			}
			continue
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
	return s.commitTxWith(tx, s.InvalidateTaskCache)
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
		if err := json.Unmarshal([]byte(r.raw), &item); err != nil {
			continue
		}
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
	return s.commitTxWith(tx, s.invalidateCodeReviewsCache)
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
		if err := json.Unmarshal([]byte(r.raw), &rule); err != nil {
			continue
		}
		sk := "auto:" + strings.TrimSpace(r.id)
		rule.SyncKey = sk
		if b, mErr := json.Marshal(rule); mErr == nil {
			_, _ = tx.ExecContext(ctx, `UPDATE automations SET sync_key = ?, payload_json = ? WHERE id = ?`, sk, string(b), r.id)
		} else {
			_, _ = tx.ExecContext(ctx, `UPDATE automations SET sync_key = ? WHERE id = ?`, sk, r.id)
		}
	}
	return s.commitTxWith(tx, s.invalidateAutomationsCache)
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
		if err := json.Unmarshal([]byte(r.raw), &sess); err != nil {
			continue
		}
		sk := "chat:" + strings.TrimSpace(r.id)
		sess.SyncKey = sk
		if b, mErr := json.Marshal(sess); mErr == nil {
			_, _ = tx.ExecContext(ctx, `UPDATE chat_sessions SET sync_key = ?, payload_json = ? WHERE id = ?`, sk, string(b), r.id)
		} else {
			_, _ = tx.ExecContext(ctx, `UPDATE chat_sessions SET sync_key = ? WHERE id = ?`, sk, r.id)
		}
	}
	return s.commitTxWith(tx, s.invalidateChatSessionsCache)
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
	var id string
	err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		canonical := resolveCanonicalFromMap(st.aliases, syncKey)
		if tid, ok := st.bySyncKey[canonical]; ok {
			id = tid
			return
		}
		if canonical != syncKey {
			id = st.bySyncKey[syncKey]
		}
	})
	return id, err
}

// ResolveSyncKeyByTaskID resolves a local tasks.id to its deterministic sync_key.
func (s *Store) ResolveSyncKeyByTaskID(ctx context.Context, taskID string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return "", nil
	}
	var sk string
	err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		if t, ok := st.byID[taskID]; ok {
			sk = t.SyncKey
		}
	})
	return sk, err
}

func resolveCanonicalFromMap(aliases map[string]string, syncKey string) string {
	cur := strings.TrimSpace(syncKey)
	if cur == "" || len(aliases) == 0 {
		return cur
	}
	next, ok := aliases[cur]
	if !ok || next == "" || next == cur {
		return cur
	}
	seen := map[string]bool{cur: true}
	for i := 0; i < 8; i++ {
		next, ok = aliases[cur]
		if !ok || next == "" || seen[next] {
			break
		}
		cur = next
		seen[cur] = true
	}
	return cur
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
// mapping the fallback key to the canonical key so the UNIQUE index never fails, and emits an alias SyncOp.
func (s *Store) ensureUniqueTaskSyncKeyTx(ctx context.Context, tx *sql.Tx, t *domain.Task) (string, string, string, error) {
	desired := ComputeTaskSyncKey(*t)
	var ownerID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, desired).Scan(&ownerID)
	if err == nil && ownerID != "" && ownerID != t.ID {
		aliasKey := ""
		if ext := strings.TrimSpace(t.ExternalID); ext != "" {
			cand := ""
			switch t.Source {
			case domain.SourceDida, domain.SourceDingTalkDida:
				if !strings.HasPrefix(ext, "dingtalk:") {
					cand = "dida365:" + ext
				}
			case domain.SourceYunxiao:
				cand = fmt.Sprintf("yunxiao:%s:%s:dup:%s", strings.TrimSpace(t.SourceOrgID), ext, t.ID)
			}
			if cand != "" {
				var tmp string
				if qErr := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE sync_key = ?`, cand).Scan(&tmp); errors.Is(qErr, sql.ErrNoRows) || tmp == t.ID {
					aliasKey = cand
				}
			}
		}
		if aliasKey == "" {
			aliasKey = "dup:" + t.ID
		}
		hlc := FormatHistoricalHLC(t.UpdatedAt, 0, "local")
		hostID, nextHLC, recOK := s.syncRecorder(ctx)
		if recOK {
			hlc = nextHLC()
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO task_aliases(alias_key, canonical_key, reason, hlc) VALUES(?, ?, ?, ?)
ON CONFLICT(alias_key) DO UPDATE SET canonical_key = excluded.canonical_key, reason = excluded.reason, hlc = excluded.hlc
`, aliasKey, desired, "duplicate_sync_key", hlc); err != nil {
			return "", "", "", err
		}
		if recOK {
			alias := domain.TaskAlias{
				AliasKey:     aliasKey,
				CanonicalKey: desired,
				Reason:       "duplicate_sync_key",
				HLC:          hlc,
			}
			op := domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "alias",
				EntityKey:  aliasKey,
				Field:      "canonical",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(alias),
				CreatedAt:  time.Now().UTC(),
			}
			if err := s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op}); err != nil {
				return "", "", "", err
			}
		}
		t.SyncKey = aliasKey
		return aliasKey, desired, hlc, nil
	}
	t.SyncKey = desired
	return desired, "", "", nil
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
	dst.ExternalTranscriptPath = existing.ExternalTranscriptPath
	dst.ActiveRunID = existing.ActiveRunID
	dst.Baseline = existing.Baseline
	dst.ElapsedSec = existing.ElapsedSec
	dst.LastOutputAt = existing.LastOutputAt
	dst.CheckpointWaitSec = existing.CheckpointWaitSec
	dst.Stalled = existing.Stalled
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
	defer s.rollbackTx(tx)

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
	return s.commitTx(tx)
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
	defer s.rollbackTx(tx)
	if err := s.AppendSyncOpsTx(ctx, tx, ops); err != nil {
		return err
	}
	return s.commitTx(tx)
}

func (s *Store) markTxSyncPending(tx *sql.Tx) {
	if tx == nil {
		return
	}
	s.syncMu.Lock()
	if s.syncPendingTxs == nil {
		s.syncPendingTxs = make(map[*sql.Tx]bool, 4)
	}
	s.syncPendingTxs[tx] = true
	s.syncMu.Unlock()
}

func (s *Store) clearTxSyncPending(tx *sql.Tx) bool {
	if tx == nil {
		return false
	}
	s.syncMu.Lock()
	pending := s.syncPendingTxs[tx]
	if pending {
		delete(s.syncPendingTxs, tx)
	}
	s.syncMu.Unlock()
	return pending
}

func (s *Store) rollbackTx(tx *sql.Tx) {
	if tx == nil {
		return
	}
	s.clearTxSyncPending(tx)
	_ = tx.Rollback()
}

func (s *Store) commitTx(tx *sql.Tx) error {
	return s.commitTxWith(tx, nil)
}

func (s *Store) commitTxWith(tx *sql.Tx, postCommit func()) error {
	s.commitOrderMu.Lock()
	err := tx.Commit()
	pending := s.clearTxSyncPending(tx)
	if err != nil {
		s.commitOrderMu.Unlock()
		return err
	}
	if postCommit != nil {
		postCommit()
	}
	s.bumpMutation()
	s.commitOrderMu.Unlock()
	if pending {
		s.syncMu.RLock()
		notify := s.syncWriteNotify
		s.syncMu.RUnlock()
		if notify != nil {
			notify()
		}
	}
	return nil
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
		if op.EntityType == "setting" && up == 0 {
			if _, err := tx.ExecContext(ctx, `
DELETE FROM sync_ops
WHERE uploaded = 0 AND entity_type = 'setting' AND entity_key = ? AND field = ? AND op_id != ?`,
				op.EntityKey, op.Field, op.OpID); err != nil {
				return fmt.Errorf("store: coalesce pending setting sync op %s: %w", op.OpID, err)
			}
		}
		if op.EntityType == "blob_ref" {
			if _, err := tx.ExecContext(ctx, `
DELETE FROM sync_ops
WHERE entity_type = 'blob_ref' AND entity_key = ? AND field = ? AND uploaded = 1 AND op_id != ?`,
				op.EntityKey, op.Field, op.OpID); err != nil {
				return fmt.Errorf("store: dedupe uploaded blob_ref sync op %s: %w", op.OpID, err)
			}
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
		s.markTxSyncPending(tx)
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

// MarkSyncOpsUploaded immediately deletes uploaded known-schema non-blob_ref ops and
// preserves uploaded = 1 ONLY for entity_type = 'blob_ref' and unknown-schema forward-compat ops,
// deduplicating superseded uploaded blob_ref rows for the same (entity_key, field).
// Commits directly via tx.Commit() so uploading does not bump mutationSeq or thrash read caches.
func (s *Store) MarkSyncOpsUploaded(ctx context.Context, opIDs []string) error {
	cleanIDs := make([]string, 0, len(opIDs))
	seen := make(map[string]struct{}, len(opIDs))
	for _, id := range opIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleanIDs = append(cleanIDs, id)
	}
	if len(cleanIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	type opMeta struct {
		opID       string
		entityType string
		entityKey  string
		field      string
	}
	var toDelete []string
	var toPreserve []opMeta

	const chunkSize = 400
	for start := 0; start < len(cleanIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(cleanIDs) {
			end = len(cleanIDs)
		}
		sub := cleanIDs[start:end]
		placeholders := strings.Repeat("?,", len(sub))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(sub))
		for i, id := range sub {
			args[i] = id
		}
		rows, qErr := tx.QueryContext(ctx,
			`SELECT op_id, entity_type, entity_key, field FROM sync_ops WHERE op_id IN (`+placeholders+`) ORDER BY hlc ASC, op_id ASC`,
			args...)
		if qErr != nil {
			return qErr
		}
		for rows.Next() {
			var m opMeta
			if sErr := rows.Scan(&m.opID, &m.entityType, &m.entityKey, &m.field); sErr != nil {
				_ = rows.Close()
				return sErr
			}
			if m.entityType != "blob_ref" && isKnownSyncOpSchema(m.entityType, m.entityKey, m.field) {
				toDelete = append(toDelete, m.opID)
			} else {
				toPreserve = append(toPreserve, m)
			}
		}
		if rErr := rows.Err(); rErr != nil {
			_ = rows.Close()
			return rErr
		}
		_ = rows.Close()
	}

	if len(toDelete) > 0 {
		delStmt, err := tx.PrepareContext(ctx, `DELETE FROM sync_ops WHERE op_id = ?`)
		if err != nil {
			return err
		}
		for _, id := range toDelete {
			if _, err := delStmt.ExecContext(ctx, id); err != nil {
				_ = delStmt.Close()
				return err
			}
		}
		_ = delStmt.Close()
	}

	if len(toPreserve) > 0 {
		updStmt, err := tx.PrepareContext(ctx, `UPDATE sync_ops SET uploaded = 1 WHERE op_id = ?`)
		if err != nil {
			return err
		}
		dedupeStmt, err := tx.PrepareContext(ctx, `DELETE FROM sync_ops WHERE entity_type = 'blob_ref' AND entity_key = ? AND field = ? AND uploaded = 1 AND op_id != ?`)
		if err != nil {
			_ = updStmt.Close()
			return err
		}
		for _, m := range toPreserve {
			if m.entityType == "blob_ref" {
				if _, err := dedupeStmt.ExecContext(ctx, m.entityKey, m.field, m.opID); err != nil {
					_ = dedupeStmt.Close()
					_ = updStmt.Close()
					return err
				}
			}
			if _, err := updStmt.ExecContext(ctx, m.opID); err != nil {
				_ = dedupeStmt.Close()
				_ = updStmt.Close()
				return err
			}
		}
		_ = dedupeStmt.Close()
		_ = updStmt.Close()
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	s.syncOpsSeq.Add(1)
	return nil
}

// CountPendingSyncOps returns the number of locally queued sync_ops waiting for upload.
func (s *Store) CountPendingSyncOps(ctx context.Context) (int, error) {
	var cnt int
	err := s.rdb().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_ops WHERE uploaded = 0`).Scan(&cnt)
	return cnt, err
}

var knownTaskSyncFields = map[string]bool{
	"lifecycle_bundle": true, "source": true, "external_id": true,
	"source_project_id": true, "source_project": true, "source_org_id": true,
	"source_label": true, "source_url": true, "source_status": true,
	"source_status_id": true, "source_work_item_type_id": true,
	"source_requester": true, "source_channel": true, "source_assignee": true,
	"source_assignee_id": true, "source_created_at": true, "source_category": true,
	"source_changed": true, "source_update_msg": true, "dismissed_source_sig": true,
	"dingtalk_anchor": true, "dingtalk_cat": true, "dingtalk_conv_type": true,
	"dingtalk_sender_id": true, "title": true, "description": true, "priority": true,
	"start_at": true, "due_at": true, "progress": true, "fields": true,
	"source_media": true, "latest_progress": true, "scheduled_dispatch_at": true,
	"scheduled_dispatch": true, "pinned": true, "starred": true, "linked_contexts": true, "handed_off_to": true,
	"handed_off_to_id": true, "handed_off_at": true, "queue_order": true,
	"station_id": true, "station_name": true, "owner_host_id": true,
	"owner_host_name": true, "target_host_id": true, "sub_agent": true,
	"detachable": true, "repo_label": true, "branch_name": true, "is_code_task": true,
	"permission_mode": true, "model": true, "effort": true, "sandbox": true,
	"extra_notes": true, "phase": true, "started_at": true, "summary": true,
	"verify_result": true, "caveats": true, "artifact_ref": true,
	"writeback_draft": true, "writeback_status": true, "writeback_error": true,
	"writeback_key": true, "last_error": true, "files": true, "parent_batch_id": true,
	"depends_on_task_id": true, "subtasks": true, "split_children": true,
	"auto_dispatch_on_dep": true, "handoff_context": true, "use_worktree": true,
	"auto_cross_review": true, "cross_review_status": true, "review_findings": true,
	"rework_count": true, "rework_history": true, "queued_messages": true,
	"devops": true, "release": true, "active_checkpoint": true, "split_reviewed": true,
	"split_review_note": true, "split_ready_prompted": true,
	"screen_blob_sha256": true, "steps_blob_sha256": true, "diffs_blob_sha256": true, "created_at": true,
}

func isKnownSyncOpSchema(entityType, entityKey, field string) bool {
	switch entityType {
	case "blob_ref":
		return false // Always preserve blob_ref ops for deferred attachment materialization & GC refs
	case "task":
		return knownTaskSyncFields[field] ||
			strings.HasPrefix(field, "tags:item:") ||
			strings.HasPrefix(field, "comments:item:") ||
			strings.HasPrefix(field, "source_events:item:")
	case "automation":
		return field == "rule" || strings.HasPrefix(field, "run:")
	case "chat":
		return field == "session" || strings.HasPrefix(field, "msg:")
	case "setting":
		if entityKey == "app_settings" {
			_, isAlias := parseSyncMemberAliasField(field)
			return field == "credentials" || sharedAppSettingsKeySet[field] || isAlias ||
				field == syncPreferredExecHostField || field == syncExecModeField || field == syncExecHostOrderField
		}
		if strings.HasPrefix(entityKey, "kv:") {
			kvKey := strings.TrimSpace(strings.TrimPrefix(entityKey, "kv:"))
			_, allowed := sharedKVWhitelist[kvKey]
			return allowed
		}
		return false
	case "run", "writeback", "tombstone", "alias", "code_review", "host_cmd":
		return true
	default:
		return false
	}
}

// PruneUploadedSyncOpsBefore deletes already-uploaded sync_ops created strictly before cutoff,
// excluding preserved entity_type = 'blob_ref' ops and preserved unknown-schema ops.
func (s *Store) PruneUploadedSyncOpsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	cutoffStr := cutoff.UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
SELECT op_id, entity_type, entity_key, field
FROM sync_ops
WHERE uploaded = 1 AND created_at < ? AND entity_type != 'blob_ref'`, cutoffStr)
	if err != nil {
		return 0, err
	}
	var toDelete []string
	for rows.Next() {
		var opID, et, ek, field string
		if rows.Scan(&opID, &et, &ek, &field) != nil {
			continue
		}
		if isKnownSyncOpSchema(et, ek, field) {
			toDelete = append(toDelete, opID)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	if len(toDelete) == 0 {
		return 0, nil
	}
	stmt, err := tx.PrepareContext(ctx, `DELETE FROM sync_ops WHERE op_id = ?`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	var pruned int64
	for _, opID := range toDelete {
		res, dErr := stmt.ExecContext(ctx, opID)
		if dErr != nil {
			return 0, dErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			pruned += n
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if pruned > 0 {
		_ = s.CheckpointAndReclaim(ctx)
	}
	return pruned, nil
}

// GetTaskFieldClocks returns all recorded per-field HLC clocks for a task sync_key in a single read query.
func (s *Store) GetTaskFieldClocks(ctx context.Context, syncKey string) (map[string]string, error) {
	syncKey = strings.TrimSpace(syncKey)
	clocks := make(map[string]string)
	if syncKey == "" {
		return clocks, nil
	}
	rows, err := s.rdb().QueryContext(ctx, `SELECT field, hlc FROM sync_field_clocks WHERE entity_type = 'task' AND entity_key = ?`, syncKey)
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

// PruneStaleSyncMetadata cleans up aged sync tombstones (and their orphaned field clocks),
// old finished task_runs (retaining at least the latest run per sync_key), and aged
// writeback_ledger entries belonging to completed/archived/cancelled or deleted tasks.
func (s *Store) PruneStaleSyncMetadata(ctx context.Context, retention time.Duration) error {
	if retention <= 0 {
		retention = 90 * 24 * time.Hour
	}
	now := time.Now().UTC()
	tombstoneCutoff := now.Add(-retention).Format(time.RFC3339Nano)
	runsCutoff := now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
	wbCutoff := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// 1. Collect and prune aged sync_tombstones along with their orphaned sync_field_clocks.
	type tbKey struct {
		entityType string
		syncKey    string
	}
	var prunedTBs []tbKey
	tbRows, err := tx.QueryContext(ctx, `SELECT entity_type, sync_key FROM sync_tombstones WHERE deleted_at < ?`, tombstoneCutoff)
	if err != nil {
		return fmt.Errorf("store: query stale sync_tombstones: %w", err)
	}
	for tbRows.Next() {
		var k tbKey
		if tbRows.Scan(&k.entityType, &k.syncKey) == nil {
			prunedTBs = append(prunedTBs, k)
		}
	}
	if err := tbRows.Err(); err != nil {
		_ = tbRows.Close()
		return err
	}
	_ = tbRows.Close()

	if len(prunedTBs) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sync_tombstones WHERE deleted_at < ?`, tombstoneCutoff); err != nil {
			return fmt.Errorf("store: prune sync_tombstones: %w", err)
		}
		fcStmt, err := tx.PrepareContext(ctx, `DELETE FROM sync_field_clocks WHERE entity_type = ? AND entity_key = ?`)
		if err != nil {
			return err
		}
		for _, k := range prunedTBs {
			if _, err := fcStmt.ExecContext(ctx, k.entityType, k.syncKey); err != nil {
				_ = fcStmt.Close()
				return fmt.Errorf("store: prune orphaned sync_field_clocks: %w", err)
			}
		}
		_ = fcStmt.Close()
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM deleted_task_tombstones WHERE deleted_at < ?`, tombstoneCutoff); err != nil {
		return fmt.Errorf("store: prune deleted_task_tombstones: %w", err)
	}

	// 2. Prune finished task_runs older than 30d while keeping at least the latest run per sync_key.
	if _, err := tx.ExecContext(ctx, `
DELETE FROM task_runs
WHERE status NOT IN ('running', 'needs_me', 'queued')
  AND updated_at < ?
  AND run_id NOT IN (
      SELECT run_id FROM (
          SELECT run_id, ROW_NUMBER() OVER (PARTITION BY sync_key ORDER BY updated_at DESC, run_id DESC) AS rn
          FROM task_runs
      ) WHERE rn = 1
  )`, runsCutoff); err != nil {
		return fmt.Errorf("store: prune stale task_runs: %w", err)
	}

	// 3. Prune writeback_ledger entries older than 60d whose tasks are done/archived/cancelled or deleted.
	if _, err := tx.ExecContext(ctx, `
DELETE FROM writeback_ledger
WHERE created_at < ?
  AND (
      NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = writeback_ledger.task_id)
      OR EXISTS (SELECT 1 FROM tasks t WHERE t.id = writeback_ledger.task_id AND t.status IN ('done', 'archived', 'cancelled'))
  )`, wbCutoff); err != nil {
		return fmt.Errorf("store: prune stale writeback_ledger: %w", err)
	}

	// 4. Prune heavy DiffPreview payloads on terminal (passed/closed) code_review_items older than 7 days.
	crDiffCutoff := now.Add(-7 * 24 * time.Hour).Format(time.RFC3339Nano)
	crDiffPruned := false
	crRows, crErr := tx.QueryContext(ctx, `
SELECT id, payload_json
FROM code_review_items
WHERE status IN ('passed', 'closed')
  AND updated_at < ?
  AND payload_json LIKE '%"diffPreview":%'`, crDiffCutoff)
	if crErr != nil {
		return fmt.Errorf("store: query stale code_review diff previews: %w", crErr)
	}
	type crSlimUpdate struct {
		id  string
		raw string
	}
	var crUpdates []crSlimUpdate
	for crRows.Next() {
		var id, raw string
		if crRows.Scan(&id, &raw) != nil {
			continue
		}
		var item domain.CodeReviewItem
		if json.Unmarshal([]byte(raw), &item) != nil || item.DiffPreview == "" {
			continue
		}
		item.DiffPreview = ""
		if b, mErr := json.Marshal(item); mErr == nil {
			crUpdates = append(crUpdates, crSlimUpdate{id: id, raw: string(b)})
		}
	}
	if err := crRows.Err(); err != nil {
		_ = crRows.Close()
		return err
	}
	_ = crRows.Close()
	if len(crUpdates) > 0 {
		updCRStmt, uErr := tx.PrepareContext(ctx, `UPDATE code_review_items SET payload_json = ? WHERE id = ?`)
		if uErr != nil {
			return uErr
		}
		for _, u := range crUpdates {
			if _, eErr := updCRStmt.ExecContext(ctx, u.raw, u.id); eErr != nil {
				_ = updCRStmt.Close()
				return fmt.Errorf("store: prune code_review diff preview %s: %w", u.id, eErr)
			}
			crDiffPruned = true
		}
		_ = updCRStmt.Close()
	}

	// 5. Prune orphan sync_field_clocks for tasks that exist in neither tasks nor sync_tombstones.
	if _, err := tx.ExecContext(ctx, `
DELETE FROM sync_field_clocks
WHERE entity_type = 'task'
  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.sync_key = sync_field_clocks.entity_key)
  AND NOT EXISTS (SELECT 1 FROM sync_tombstones tb WHERE tb.entity_type = 'task' AND tb.sync_key = sync_field_clocks.entity_key)`); err != nil {
		return fmt.Errorf("store: prune orphan task sync_field_clocks: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	if crDiffPruned {
		s.invalidateCodeReviewsCache()
	}
	s.deletedExtTombstonesPlus1.Store(0)
	_ = s.CheckpointAndReclaim(ctx)
	return nil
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
	alias.AliasKey = strings.TrimSpace(alias.AliasKey)
	alias.CanonicalKey = strings.TrimSpace(alias.CanonicalKey)
	if alias.AliasKey == "" || alias.CanonicalKey == "" {
		return errors.New("store: alias_key and canonical_key are required")
	}
	if alias.AliasKey == alias.CanonicalKey {
		return nil
	}
	alias.HLC = strings.TrimSpace(alias.HLC)
	hostID, nextHLC, recOK := s.syncRecorder(ctx)
	if !isValidHLCFormat(alias.HLC) {
		if recOK {
			alias.HLC = nextHLC()
		} else {
			alias.HLC = FormatHistoricalHLC(time.Now().UTC(), 0, "local")
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	res, err := tx.ExecContext(ctx, `
INSERT INTO task_aliases(alias_key, canonical_key, reason, hlc)
VALUES(?, ?, ?, ?)
ON CONFLICT(alias_key) DO UPDATE SET
	canonical_key = excluded.canonical_key,
	reason = excluded.reason,
	hlc = excluded.hlc
WHERE excluded.hlc >= task_aliases.hlc
`, alias.AliasKey, alias.CanonicalKey, alias.Reason, alias.HLC)
	if err != nil {
		return err
	}
	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected <= 0 {
		return nil
	}
	if recOK {
		raw, _ := json.Marshal(alias)
		op := domain.SyncOp{
			OpID:       s.nextOpID(alias.HLC, hostID),
			HLC:        alias.HLC,
			HostID:     hostID,
			EntityType: "alias",
			EntityKey:  alias.AliasKey,
			Field:      "canonical",
			OpKind:     "set",
			ValueJSON:  string(raw),
			CreatedAt:  time.Now().UTC(),
		}
		if err := s.AppendSyncOpsTx(ctx, tx, []domain.SyncOp{op}); err != nil {
			return err
		}
	}
	return s.commitTxWith(tx, func() {
		s.cachePutAlias(alias.AliasKey, alias.CanonicalKey, alias.HLC)
	})
}

// ResolveCanonicalSyncKey follows task_aliases to the canonical sync_key (cycle-safe).
func (s *Store) ResolveCanonicalSyncKey(ctx context.Context, syncKey string) (string, error) {
	cur := strings.TrimSpace(syncKey)
	if cur == "" {
		return "", nil
	}
	var out string
	err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		out = resolveCanonicalFromMap(st.aliases, cur)
	})
	if err != nil {
		return cur, err
	}
	return out, nil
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
	if err == nil {
		s.bumpMutation()
	}
	return err
}

// DeleteLocalRepoMapping deletes a local repository mapping by its canonical ID.
func (s *Store) DeleteLocalRepoMapping(ctx context.Context, repoCanonicalID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM local_repo_mappings WHERE repo_canonical_id = ?`, strings.TrimSpace(repoCanonicalID))
	if err == nil {
		s.bumpMutation()
	}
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

const (
	syncMemberAliasFieldPrefix = "sync_member_alias:"
	syncMemberAliasMaxRunes    = 32
	syncPreferredExecHostField = "sync_preferred_exec_host_id"
	syncExecModeField          = "sync_exec_mode"
	syncExecHostOrderField     = "sync_exec_host_order"
)

func parseSyncMemberAliasField(field string) (string, bool) {
	if !strings.HasPrefix(field, syncMemberAliasFieldPrefix) {
		return "", false
	}
	hid := strings.TrimSpace(strings.TrimPrefix(field, syncMemberAliasFieldPrefix))
	if hid == "" {
		return "", false
	}
	return hid, true
}

func normalizeSyncMemberAlias(customName string) string {
	cleaned := strings.Join(strings.Fields(customName), " ")
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) > syncMemberAliasMaxRunes {
		cleaned = strings.TrimSpace(string(runes[:syncMemberAliasMaxRunes]))
	}
	return cleaned
}

func canonicalizeSyncMemberAliases(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		hk := strings.TrimSpace(k)
		if hk == "" {
			continue
		}
		hv := normalizeSyncMemberAlias(v)
		if hv == "" {
			continue
		}
		out[hk] = hv
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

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
	if cfg != nil && cfg.Sync != nil {
		return cfg.Sync.SyncCredentials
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
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	switch va := a.(type) {
	case string:
		if vb, ok := b.(string); ok {
			return va == vb
		}
	case bool:
		if vb, ok := b.(bool); ok {
			return va == vb
		}
	case int:
		if vb, ok := b.(int); ok {
			return va == vb
		}
	case int64:
		if vb, ok := b.(int64); ok {
			return va == vb
		}
	case float64:
		if vb, ok := b.(float64); ok {
			return va == vb
		}
	case domain.SourceKind:
		if vb, ok := b.(domain.SourceKind); ok {
			return va == vb
		}
	case domain.TaskStatus:
		if vb, ok := b.(domain.TaskStatus); ok {
			return va == vb
		}
	case domain.WritebackStatus:
		if vb, ok := b.(domain.WritebackStatus); ok {
			return va == vb
		}
	case domain.StationID:
		if vb, ok := b.(domain.StationID); ok {
			return va == vb
		}
	case domain.PermissionMode:
		if vb, ok := b.(domain.PermissionMode); ok {
			return va == vb
		}
	case *time.Time:
		if vb, ok := b.(*time.Time); ok {
			if va == vb {
				return true
			}
			if va == nil || vb == nil {
				return false
			}
			return va.Equal(*vb)
		}
	}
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

func mergeSourceMediaPreservingLocal(existing, incoming []domain.SourceMedia) []domain.SourceMedia {
	if len(incoming) == 0 {
		return nil
	}
	byID := make(map[string]domain.SourceMedia, len(existing))
	byRemoteID := make(map[string]domain.SourceMedia, len(existing))
	for _, em := range existing {
		if id := strings.TrimSpace(em.ID); id != "" {
			byID[id] = em
		}
		if rid := strings.TrimSpace(em.RemoteID); rid != "" {
			if _, exists := byRemoteID[rid]; !exists {
				byRemoteID[rid] = em
			}
		}
	}
	out := make([]domain.SourceMedia, len(incoming))
	copy(out, incoming)
	for i := range out {
		var matched domain.SourceMedia
		var ok bool
		if id := strings.TrimSpace(out[i].ID); id != "" {
			matched, ok = byID[id]
		}
		if !ok {
			if rid := strings.TrimSpace(out[i].RemoteID); rid != "" {
				matched, ok = byRemoteID[rid]
			}
		}
		if !ok {
			continue
		}
		if strings.TrimSpace(out[i].LocalPath) == "" && strings.TrimSpace(matched.LocalPath) != "" {
			out[i].LocalPath = matched.LocalPath
		}
		if strings.TrimSpace(out[i].BlobSHA256) == "" && strings.TrimSpace(matched.BlobSHA256) != "" {
			out[i].BlobSHA256 = matched.BlobSHA256
		}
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
	newLB := lifecycleBundleWireFromTask(newTask)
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
		oldLB := lifecycleBundleWireFromTask(*oldTask)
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
	emitIfChanged("starred", ot.Starred, newTask.Starred, true)
	emitIfChanged("linked_contexts", ot.LinkedContexts, newTask.LinkedContexts, true)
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
	emitIfChanged("screen_blob_sha256", ot.ScreenBlobSHA256, newTask.ScreenBlobSHA256, true)
	emitIfChanged("steps_blob_sha256", ot.StepsBlobSHA256, newTask.StepsBlobSHA256, true)
	emitIfChanged("diffs_blob_sha256", ot.DiffsBlobSHA256, newTask.DiffsBlobSHA256, true)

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
	clean.DiffPreview = ""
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
	clean.RemoteRunning = false
	clean.NativeSessionID = ""
	clean.NativeEngine = ""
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
	var prevAliases map[string]string
	var prevPreferredExecHostID string
	var prevExecMode string
	var prevExecHostOrder []string
	prevSyncCreds := false
	hasPrev := strings.TrimSpace(prevRaw) != ""
	if hasPrev {
		if prevCfg, err := decodeAppSettings(true, prevRaw); err == nil {
			prevShared = extractSharedSettingsMap(prevCfg)
			prevCreds = extractCredentialsBundle(prevCfg)
			prevSyncCreds = prevCfg.EffectiveSyncConfig().SyncCredentials
			prevAliases = canonicalizeSyncMemberAliases(prevCfg.SyncMemberAliases)
			prevPreferredExecHostID = strings.TrimSpace(prevCfg.SyncPreferredExecHostID)
			prevExecMode = normalizePersistedSyncExecMode(prevCfg.SyncExecMode)
			prevExecHostOrder = normalizeSyncExecHostOrder(prevCfg.SyncExecHostOrder)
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
	// Per-member LWW CRDT sync for custom space member names (sync_member_alias:<hostId>).
	curAliases := canonicalizeSyncMemberAliases(cfg.SyncMemberAliases)
	if len(prevAliases) > 0 || len(curAliases) > 0 {
		aliasKeys := make([]string, 0, len(prevAliases)+len(curAliases))
		seen := make(map[string]bool, len(prevAliases)+len(curAliases))
		for hid := range prevAliases {
			if !seen[hid] {
				seen[hid] = true
				aliasKeys = append(aliasKeys, hid)
			}
		}
		for hid := range curAliases {
			if !seen[hid] {
				seen[hid] = true
				aliasKeys = append(aliasKeys, hid)
			}
		}
		sort.Strings(aliasKeys)
		hasCaseInsensitiveAliasKey := func(m map[string]string, target string) bool {
			for k := range m {
				if strings.EqualFold(k, target) {
					return true
				}
			}
			return false
		}
		for _, hid := range aliasKeys {
			prevVal := prevAliases[hid]
			curVal := curAliases[hid]
			if hasPrev && prevVal == curVal {
				continue
			}
			if !hasPrev && curVal == "" {
				continue
			}
			if curVal == "" && hasCaseInsensitiveAliasKey(curAliases, hid) {
				continue
			}
			hlc := nextHLC()
			ops = append(ops, domain.SyncOp{
				OpID:       s.nextOpID(hlc, hostID),
				HLC:        hlc,
				HostID:     hostID,
				EntityType: "setting",
				EntityKey:  "app_settings",
				Field:      syncMemberAliasFieldPrefix + hid,
				OpKind:     "set",
				ValueJSON:  marshalJSONString(curVal),
				CreatedAt:  now,
			})
		}
	}
	// LWW CRDT sync for space-wide preferred execution host (sync_preferred_exec_host_id).
	curPreferredExecHostID := strings.TrimSpace(cfg.SyncPreferredExecHostID)
	if (!hasPrev && curPreferredExecHostID != "") || (hasPrev && prevPreferredExecHostID != curPreferredExecHostID) {
		hlc := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "setting",
			EntityKey:  "app_settings",
			Field:      syncPreferredExecHostField,
			OpKind:     "set",
			ValueJSON:  marshalJSONString(curPreferredExecHostID),
			CreatedAt:  now,
		})
	}
	// LWW CRDT sync for space-wide execution policy mode (sync_exec_mode).
	curExecMode := normalizePersistedSyncExecMode(cfg.SyncExecMode)
	if (!hasPrev && curExecMode != "") || (hasPrev && prevExecMode != curExecMode) {
		hlc := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "setting",
			EntityKey:  "app_settings",
			Field:      syncExecModeField,
			OpKind:     "set",
			ValueJSON:  marshalJSONString(curExecMode),
			CreatedAt:  now,
		})
	}
	// LWW CRDT sync for space-wide execution host priority order (sync_exec_host_order).
	curExecHostOrder := normalizeSyncExecHostOrder(cfg.SyncExecHostOrder)
	if (!hasPrev && len(curExecHostOrder) > 0) || (hasPrev && !stringSlicesEqual(prevExecHostOrder, curExecHostOrder)) {
		orderPayload := curExecHostOrder
		if orderPayload == nil {
			orderPayload = []string{}
		}
		hlc := nextHLC()
		ops = append(ops, domain.SyncOp{
			OpID:       s.nextOpID(hlc, hostID),
			HLC:        hlc,
			HostID:     hostID,
			EntityType: "setting",
			EntityKey:  "app_settings",
			Field:      syncExecHostOrderField,
			OpKind:     "set",
			ValueJSON:  marshalJSONString(orderPayload),
			CreatedAt:  now,
		})
	}
	// Credentials are NEVER synced unless syncCredentials is explicitly enabled.
	if s.isSyncCredentialsEnabledTx(ctx, tx, &cfg) {
		curCreds := extractCredentialsBundle(cfg)
		if hasPrev {
			curCreds.ExplicitClear = computeClearedCredentialFields(prevCreds, curCreds)
		}
		optedIn := hasPrev && !prevSyncCreds && cfg.EffectiveSyncConfig().SyncCredentials
		if !hasPrev || optedIn || !jsonEqual(prevCreds, curCreds) {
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
	defer s.rollbackTx(tx)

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
	return s.commitTx(tx)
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

type cachedTask struct {
	syncKey     string
	task        domain.Task
	existing    *domain.Task
	hadExisting bool
	dirty       bool
	wasNew      bool
}

type cachedAppSettings struct {
	loaded     bool
	dirty      bool
	rawMap     map[string]json.RawMessage
	lastNowStr string
}

type clockMapKey struct {
	entityType string
	entityKey  string
	field      string
}

type entityPairKey struct {
	entityType string
	entityKey  string
}

type tombstoneMapKey struct {
	entityType string
	syncKey    string
}

type remoteChunkCache struct {
	tasks       map[string]*cachedTask
	taskIDs     map[string]string
	dirtyKeys   map[string]bool
	createdAny  bool
	appSettings *cachedAppSettings

	aliasesLoaded           bool
	aliases                 map[string]string
	aliasHLC                map[string]string
	tombstonesLoaded        bool
	tombstones              map[tombstoneMapKey]string
	clocksLoaded            bool
	loadedClockEnts         map[entityPairKey]bool
	clocks                  map[clockMapKey]string
	dirtyClocks             map[clockMapKey]string
	preloadedTaskKeys       map[string]bool
	checkedSeedIDs                 map[string]bool
	takenSeedIDs                   map[string]bool
	hasPendingBlobRefsKnown        bool
	hasPendingBlobRefs             bool
	needsFullTaskCacheInvalidation bool
}

func newRemoteChunkCache() *remoteChunkCache {
	return &remoteChunkCache{
		tasks:     make(map[string]*cachedTask, 16),
		taskIDs:   make(map[string]string, 16),
		dirtyKeys: make(map[string]bool, 16),
	}
}

func (c *remoteChunkCache) preloadForChunkTx(ctx context.Context, s *Store, tx *sql.Tx, chunk []domain.SyncOp) error {
	if c == nil || len(chunk) == 0 {
		return nil
	}

	// 1. Preload task_aliases once per chunk (or seed directly from hot taskCache).
	if s == nil || !s.seedRemoteAliasesFromTaskCache(c) {
		c.aliases = make(map[string]string, 16)
		c.aliasHLC = make(map[string]string, 16)
		alRows, err := tx.QueryContext(ctx, `SELECT alias_key, canonical_key, hlc FROM task_aliases`)
		if err != nil {
			return err
		}
		for alRows.Next() {
			var ak, ck, hlc string
			if alRows.Scan(&ak, &ck, &hlc) == nil {
				ak = strings.TrimSpace(ak)
				ck = strings.TrimSpace(ck)
				if ak != "" && ck != "" {
					c.aliases[ak] = ck
					c.aliasHLC[ak] = strings.TrimSpace(hlc)
				}
			}
		}
		if rErr := alRows.Err(); rErr != nil {
			_ = alRows.Close()
			return rErr
		}
		_ = alRows.Close()
		c.aliasesLoaded = true
	}

	// 2. Preload sync_tombstones once per chunk.
	c.tombstones = make(map[tombstoneMapKey]string, 16)
	tbRows, err := tx.QueryContext(ctx, `SELECT entity_type, sync_key, deleted_hlc FROM sync_tombstones`)
	if err != nil {
		return err
	}
	for tbRows.Next() {
		var et, sk, hlc string
		if tbRows.Scan(&et, &sk, &hlc) == nil && et != "" && sk != "" {
			c.tombstones[tombstoneMapKey{entityType: et, syncKey: sk}] = hlc
		}
	}
	if rErr := tbRows.Err(); rErr != nil {
		_ = tbRows.Close()
		return rErr
	}
	_ = tbRows.Close()
	c.tombstonesLoaded = true

	// 3. Collect distinct (entity_type, entity_key) pairs referenced in the chunk.
	keysByType := make(map[string][]string, 4)
	seenPair := make(map[entityPairKey]bool, len(chunk))
	addPair := func(et, ek string) {
		if et == "" || ek == "" {
			return
		}
		p := entityPairKey{entityType: et, entityKey: ek}
		if seenPair[p] {
			return
		}
		seenPair[p] = true
		keysByType[et] = append(keysByType[et], ek)
	}
	for _, op := range chunk {
		ek := strings.TrimSpace(op.EntityKey)
		if op.EntityType == "task" {
			ek = c.resolveCanonicalTx(ctx, tx, ek)
		} else if op.EntityType == "blob_ref" {
			addPair(op.EntityType, ek)
			ek = c.resolveCanonicalTx(ctx, tx, ek)
		}
		addPair(op.EntityType, ek)
	}

	// 4. Batch-load sync_field_clocks in chunks of <=400 keys per entity_type.
	c.loadedClockEnts = make(map[entityPairKey]bool, len(seenPair))
	c.clocks = make(map[clockMapKey]string, len(chunk))
	c.dirtyClocks = make(map[clockMapKey]string, len(chunk))
	const maxInChunk = 400
	for et, keys := range keysByType {
		for start := 0; start < len(keys); start += maxInChunk {
			end := start + maxInChunk
			if end > len(keys) {
				end = len(keys)
			}
			sub := keys[start:end]
			placeholders := strings.Repeat("?,", len(sub))
			placeholders = placeholders[:len(placeholders)-1]
			args := make([]any, 0, len(sub)+1)
			args = append(args, et)
			for _, k := range sub {
				c.loadedClockEnts[entityPairKey{entityType: et, entityKey: k}] = true
				args = append(args, k)
			}
			fcRows, fcErr := tx.QueryContext(ctx,
				`SELECT entity_key, field, hlc FROM sync_field_clocks WHERE entity_type = ? AND entity_key IN (`+placeholders+`)`,
				args...)
			if fcErr != nil {
				return fcErr
			}
			for fcRows.Next() {
				var ek, field, hlc string
				if fcRows.Scan(&ek, &field, &hlc) == nil {
					c.clocks[clockMapKey{entityType: et, entityKey: ek, field: field}] = hlc
				}
			}
			if rErr := fcRows.Err(); rErr != nil {
				_ = fcRows.Close()
				return rErr
			}
			_ = fcRows.Close()
		}
	}
	c.clocksLoaded = true

	// 5. Batch-load existing tasks and candidate seed IDs for task ops in the chunk.
	// When the in-memory taskCache is already warm, seed directly from RAM to avoid SQLite queries & JSON unmarshaling.
	if taskKeys := keysByType["task"]; len(taskKeys) > 0 && (s == nil || !s.seedRemoteChunkFromTaskCache(taskKeys, c)) {
		c.preloadedTaskKeys = make(map[string]bool, len(taskKeys))
		for start := 0; start < len(taskKeys); start += maxInChunk {
			end := start + maxInChunk
			if end > len(taskKeys) {
				end = len(taskKeys)
			}
			sub := taskKeys[start:end]
			placeholders := strings.Repeat("?,", len(sub))
			placeholders = placeholders[:len(placeholders)-1]
			args := make([]any, len(sub))
			for i, k := range sub {
				c.preloadedTaskKeys[k] = true
				args[i] = k
			}
			tRows, tErr := tx.QueryContext(ctx,
				`SELECT sync_key, payload_json FROM tasks WHERE sync_key IN (`+placeholders+`)`,
				args...)
			if tErr != nil {
				return tErr
			}
			for tRows.Next() {
				var sk, raw string
				if tRows.Scan(&sk, &raw) == nil {
					var cur domain.Task
					if json.Unmarshal([]byte(raw), &cur) == nil {
						orig := cur
						c.trackTask(&cachedTask{
							syncKey:     sk,
							task:        cur,
							existing:    &orig,
							hadExisting: true,
						})
					}
				}
			}
			if rErr := tRows.Err(); rErr != nil {
				_ = tRows.Close()
				return rErr
			}
			_ = tRows.Close()
		}

		var missingSeedIDs []string
		seenSeed := make(map[string]bool)
		for _, sk := range taskKeys {
			if c.tasks[sk] != nil {
				continue
			}
			candID := seedTaskFromSyncKey(sk, time.Time{}).ID
			if candID != "" && !seenSeed[candID] {
				seenSeed[candID] = true
				missingSeedIDs = append(missingSeedIDs, candID)
			}
		}
		if len(missingSeedIDs) > 0 {
			c.checkedSeedIDs = make(map[string]bool, len(missingSeedIDs))
			c.takenSeedIDs = make(map[string]bool)
			for start := 0; start < len(missingSeedIDs); start += maxInChunk {
				end := start + maxInChunk
				if end > len(missingSeedIDs) {
					end = len(missingSeedIDs)
				}
				sub := missingSeedIDs[start:end]
				placeholders := strings.Repeat("?,", len(sub))
				placeholders = placeholders[:len(placeholders)-1]
				args := make([]any, len(sub))
				for i, id := range sub {
					c.checkedSeedIDs[id] = true
					args[i] = id
				}
				idRows, idErr := tx.QueryContext(ctx,
					`SELECT id FROM tasks WHERE id IN (`+placeholders+`)`, args...)
				if idErr != nil {
					return idErr
				}
				for idRows.Next() {
					var id string
					if idRows.Scan(&id) == nil && id != "" {
						c.takenSeedIDs[id] = true
					}
				}
				_ = idRows.Close()
			}
		}
	}

	// 6. Probe once whether any pending blob_ref ops exist so new-task flushes skip N+1 queries when none exist.
	var one int
	if pErr := tx.QueryRowContext(ctx, `SELECT 1 FROM sync_ops WHERE entity_type = 'blob_ref' LIMIT 1`).Scan(&one); pErr == nil {
		c.hasPendingBlobRefs = true
	}
	c.hasPendingBlobRefsKnown = true
	return nil
}

func (c *remoteChunkCache) resolveCanonicalTx(ctx context.Context, tx *sql.Tx, syncKey string) string {
	cur := strings.TrimSpace(syncKey)
	if cur == "" {
		return ""
	}
	if c == nil || !c.aliasesLoaded {
		return resolveCanonicalSyncKeyTx(ctx, tx, cur)
	}
	if len(c.aliases) == 0 {
		return cur
	}
	next, ok := c.aliases[cur]
	if !ok || next == "" || next == cur {
		return cur
	}
	seen := map[string]bool{cur: true}
	for i := 0; i < 8; i++ {
		next, ok = c.aliases[cur]
		if !ok || next == "" || seen[next] {
			break
		}
		cur = next
		seen[cur] = true
	}
	return cur
}

func (c *remoteChunkCache) recordAlias(aliasKey, canonicalKey, hlc string) {
	if c == nil || !c.aliasesLoaded {
		return
	}
	ak := strings.TrimSpace(aliasKey)
	ck := strings.TrimSpace(canonicalKey)
	if ak == "" || ck == "" || ak == ck {
		return
	}
	hlc = strings.TrimSpace(hlc)
	if prevHLC, ok := c.aliasHLC[ak]; !ok || hlc >= prevHLC {
		c.aliases[ak] = ck
		c.aliasHLC[ak] = hlc
	}
}

func (c *remoteChunkCache) getTombstoneHLCTx(ctx context.Context, tx *sql.Tx, entityType, syncKey string) string {
	if c != nil && c.tombstonesLoaded {
		return c.tombstones[tombstoneMapKey{entityType: entityType, syncKey: syncKey}]
	}
	var tbHLC string
	if qErr := tx.QueryRowContext(ctx, `SELECT deleted_hlc FROM sync_tombstones WHERE entity_type = ? AND sync_key = ?`,
		entityType, syncKey).Scan(&tbHLC); qErr == nil {
		return tbHLC
	}
	return ""
}

func (c *remoteChunkCache) upsertTombstone(entityType, syncKey, deletedHLC string) {
	if c == nil || !c.tombstonesLoaded || entityType == "" || syncKey == "" {
		return
	}
	k := tombstoneMapKey{entityType: entityType, syncKey: syncKey}
	if prev := c.tombstones[k]; prev == "" || deletedHLC > prev {
		c.tombstones[k] = deletedHLC
	}
}

func (c *remoteChunkCache) deleteTombstoneIfOlder(entityType, syncKey, opHLC string) {
	if c == nil || !c.tombstonesLoaded || entityType == "" || syncKey == "" {
		return
	}
	k := tombstoneMapKey{entityType: entityType, syncKey: syncKey}
	if prev := c.tombstones[k]; prev != "" && prev < opHLC {
		delete(c.tombstones, k)
	}
}

func (c *remoteChunkCache) loadEntityClocksTx(ctx context.Context, tx *sql.Tx, entityType, entityKey string) error {
	if c == nil || !c.clocksLoaded {
		return nil
	}
	pair := entityPairKey{entityType: entityType, entityKey: entityKey}
	if c.loadedClockEnts[pair] {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT field, hlc FROM sync_field_clocks WHERE entity_type = ? AND entity_key = ?`, entityType, entityKey)
	if err != nil {
		return err
	}
	for rows.Next() {
		var field, hlc string
		if rows.Scan(&field, &hlc) == nil {
			k := clockMapKey{entityType: entityType, entityKey: entityKey, field: field}
			if hlc > c.clocks[k] {
				c.clocks[k] = hlc
			}
		}
	}
	rErr := rows.Err()
	_ = rows.Close()
	if rErr != nil {
		return rErr
	}
	c.loadedClockEnts[pair] = true
	return nil
}

func (c *remoteChunkCache) getFieldClockTx(ctx context.Context, tx *sql.Tx, entityType, entityKey, field string) (string, error) {
	if c != nil && c.clocksLoaded {
		if !c.loadedClockEnts[entityPairKey{entityType: entityType, entityKey: entityKey}] {
			if err := c.loadEntityClocksTx(ctx, tx, entityType, entityKey); err != nil {
				return "", err
			}
		}
		return c.clocks[clockMapKey{entityType: entityType, entityKey: entityKey, field: field}], nil
	}
	var localHLC string
	err := tx.QueryRowContext(ctx, `
SELECT hlc FROM sync_field_clocks WHERE entity_type = ? AND entity_key = ? AND field = ?`,
		entityType, entityKey, field).Scan(&localHLC)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return localHLC, nil
}

func (c *remoteChunkCache) advanceFieldClockTx(ctx context.Context, tx *sql.Tx, entityType, entityKey, field, hlc string) error {
	if c != nil && c.clocksLoaded {
		if !c.loadedClockEnts[entityPairKey{entityType: entityType, entityKey: entityKey}] {
			if err := c.loadEntityClocksTx(ctx, tx, entityType, entityKey); err != nil {
				return err
			}
		}
		k := clockMapKey{entityType: entityType, entityKey: entityKey, field: field}
		if hlc > c.clocks[k] {
			c.clocks[k] = hlc
			c.dirtyClocks[k] = hlc
		}
		return nil
	}
	return advanceFieldClockTx(ctx, tx, entityType, entityKey, field, hlc)
}

var clockBatch100SQL = func() string {
	var sb strings.Builder
	sb.WriteString(`INSERT INTO sync_field_clocks(entity_type, entity_key, field, hlc) VALUES`)
	for i := 0; i < 100; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`(?,?,?,?)`)
	}
	sb.WriteString(` ON CONFLICT(entity_type, entity_key, field) DO UPDATE SET hlc = excluded.hlc WHERE excluded.hlc > sync_field_clocks.hlc`)
	return sb.String()
}()

func (s *Store) flushDirtyClocksTx(ctx context.Context, tx *sql.Tx, cache *remoteChunkCache) error {
	if cache == nil || len(cache.dirtyClocks) == 0 {
		return nil
	}
	type clockEntry struct {
		k   clockMapKey
		hlc string
	}
	entries := make([]clockEntry, 0, len(cache.dirtyClocks))
	for k, hlc := range cache.dirtyClocks {
		entries = append(entries, clockEntry{k: k, hlc: hlc})
	}
	const batchSize = 100
	args := make([]any, 0, batchSize*4)
	var fullStmt *sql.Stmt
	if len(entries) >= batchSize*2 {
		var err error
		fullStmt, err = tx.PrepareContext(ctx, clockBatch100SQL)
		if err != nil {
			return err
		}
		defer fullStmt.Close()
	}
	var sb strings.Builder
	for start := 0; start < len(entries); start += batchSize {
		end := start + batchSize
		if end > len(entries) {
			end = len(entries)
		}
		sub := entries[start:end]
		args = args[:0]
		for _, e := range sub {
			args = append(args, e.k.entityType, e.k.entityKey, e.k.field, e.hlc)
		}
		if len(sub) == batchSize {
			if fullStmt != nil {
				if _, err := fullStmt.ExecContext(ctx, args...); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, clockBatch100SQL, args...); err != nil {
					return err
				}
			}
			continue
		}
		sb.Reset()
		sb.WriteString(`INSERT INTO sync_field_clocks(entity_type, entity_key, field, hlc) VALUES`)
		for i := range sub {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`(?,?,?,?)`)
		}
		sb.WriteString(` ON CONFLICT(entity_type, entity_key, field) DO UPDATE SET hlc = excluded.hlc WHERE excluded.hlc > sync_field_clocks.hlc`)
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return err
		}
	}
	clear(cache.dirtyClocks)
	return nil
}

func (c *remoteChunkCache) trackTask(ct *cachedTask) {
	if c == nil || ct == nil {
		return
	}
	c.tasks[ct.syncKey] = ct
	if ct.task.ID != "" {
		c.taskIDs[ct.task.ID] = ct.syncKey
	}
	if ct.dirty {
		c.dirtyKeys[ct.syncKey] = true
	}
}

func (c *remoteChunkCache) evictTask(syncKey string) {
	if c == nil || syncKey == "" {
		return
	}
	if ct, ok := c.tasks[syncKey]; ok {
		if ct.task.ID != "" && c.taskIDs[ct.task.ID] == syncKey {
			delete(c.taskIDs, ct.task.ID)
		}
		delete(c.tasks, syncKey)
	}
	if c.preloadedTaskKeys != nil {
		delete(c.preloadedTaskKeys, syncKey)
	}
}

func (c *remoteChunkCache) resolveTaskIDTx(ctx context.Context, tx *sql.Tx, syncKey string) string {
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" {
		return ""
	}
	canonical := c.resolveCanonicalTx(ctx, tx, syncKey)
	if c != nil {
		if ct, ok := c.tasks[canonical]; ok && ct.task.ID != "" {
			return ct.task.ID
		}
		if canonical != syncKey {
			if ct, ok := c.tasks[syncKey]; ok && ct.task.ID != "" {
				return ct.task.ID
			}
		}
	}
	return resolveTaskIDBySyncKeyTx(ctx, tx, syncKey)
}

func (c *remoteChunkCache) findExternalCollisionTx(ctx context.Context, tx *sql.Tx, src domain.SourceKind, extID, excludeID string) (string, domain.Task, bool, error) {
	extID = strings.TrimSpace(extID)
	if src == "" || src == domain.SourceLocal || extID == "" {
		return "", domain.Task{}, false, nil
	}
	if c != nil && len(c.tasks) > 0 {
		isDidaCross := (src == domain.SourceDida || src == domain.SourceDingTalkDida) && !strings.HasPrefix(extID, "dingtalk:")
		for sk, ct := range c.tasks {
			if excludeID != "" && ct.task.ID == excludeID {
				continue
			}
			if strings.TrimSpace(ct.task.ExternalID) != extID {
				continue
			}
			if isDidaCross {
				if ct.task.Source == domain.SourceDida || ct.task.Source == domain.SourceDingTalkDida {
					return sk, ct.task, true, nil
				}
			} else if ct.task.Source == src {
				return sk, ct.task, true, nil
			}
		}
	}
	otherSK, otherTask, found, err := findTaskByExternalCollisionTx(ctx, tx, src, extID, excludeID)
	if err != nil || !found {
		return otherSK, otherTask, found, err
	}
	if c != nil {
		if ct, ok := c.tasks[otherSK]; ok {
			isDidaCross := (src == domain.SourceDida || src == domain.SourceDingTalkDida) && !strings.HasPrefix(extID, "dingtalk:")
			sameExt := strings.TrimSpace(ct.task.ExternalID) == extID
			sameSrc := ct.task.Source == src || (isDidaCross && (ct.task.Source == domain.SourceDida || ct.task.Source == domain.SourceDingTalkDida))
			if !sameExt || !sameSrc || (excludeID != "" && ct.task.ID == excludeID) {
				return "", domain.Task{}, false, nil
			}
			return otherSK, ct.task, true, nil
		}
	}
	return otherSK, otherTask, true, nil
}

const upsertTaskSyncSQL = `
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
`

const insertTaskRuntimeSyncSQL = `
INSERT OR IGNORE INTO task_local_runtime(task_id, repo_path, workspace_path, session_id, orca_pane_key, orca_worktree_id, local_worktree_dirty, updated_at)
VALUES(?, '', '', '', '', '', 0, ?)
`

func (s *Store) flushCachedTaskTx(ctx context.Context, tx *sql.Tx, cache *remoteChunkCache, syncKey string) error {
	return s.flushCachedTaskWithStmtsTx(ctx, tx, cache, syncKey, nil, nil)
}

func (s *Store) flushCachedTaskWithStmtsTx(ctx context.Context, tx *sql.Tx, cache *remoteChunkCache, syncKey string, upsertStmt, runtimeStmt *sql.Stmt) error {
	if cache == nil || syncKey == "" {
		return nil
	}
	ct, ok := cache.tasks[syncKey]
	if !ok || !ct.dirty {
		return nil
	}
	t := ct.task
	stored := t
	stored.Steps = nil
	stored.Attachments = nil
	stored.ActiveCheckpoint = nil
	stored.LiveScreen = ""
	b, mErr := json.Marshal(stored)
	if mErr != nil {
		return mErr
	}
	createdStr := t.CreatedAt.UTC().Format(time.RFC3339Nano)
	updatedStr := t.UpdatedAt.UTC().Format(time.RFC3339Nano)
	if upsertStmt != nil {
		if _, err := upsertStmt.ExecContext(ctx, t.ID, string(t.Source), t.ExternalID, t.SyncKey, string(b), string(t.Status), t.QueueOrder, string(t.WritebackStatus), createdStr, updatedStr); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, upsertTaskSyncSQL, t.ID, string(t.Source), t.ExternalID, t.SyncKey, string(b), string(t.Status), t.QueueOrder, string(t.WritebackStatus), createdStr, updatedStr); err != nil {
			return err
		}
	}
	wasNew := ct.wasNew
	if wasNew {
		if runtimeStmt != nil {
			if _, err := runtimeStmt.ExecContext(ctx, t.ID, updatedStr); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, insertTaskRuntimeSyncSQL, t.ID, updatedStr); err != nil {
				return err
			}
		}
		cache.createdAny = true
	}
	if t.Source != domain.SourceLocal && strings.TrimSpace(t.ExternalID) != "" {
		s.clearDeletedTaskTombstoneTx(ctx, tx, t.Source, t.ExternalID)
	}
	ct.dirty = false
	ct.wasNew = false
	ct.hadExisting = true
	if wasNew {
		if err := s.materializePendingBlobRefsTx(ctx, tx, t.SyncKey, t.ID, cache); err != nil {
			return err
		}
	}
	return nil
}

var upsertTaskBatch25SQL = func() string {
	var sb strings.Builder
	sb.WriteString(`INSERT INTO tasks(id, source, external_id, sync_key, payload_json, status, queue_order, writeback_status, created_at, updated_at) VALUES`)
	for i := 0; i < 25; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`(?,?,?,?,?,?,?,?,?,?)`)
	}
	sb.WriteString(` ON CONFLICT(id) DO UPDATE SET source=excluded.source,external_id=excluded.external_id,sync_key=excluded.sync_key,payload_json=excluded.payload_json,status=excluded.status,queue_order=excluded.queue_order,writeback_status=excluded.writeback_status,updated_at=excluded.updated_at`)
	return sb.String()
}()

func (s *Store) flushAllCachedTasksTx(ctx context.Context, tx *sql.Tx, cache *remoteChunkCache) error {
	if cache == nil || len(cache.tasks) == 0 {
		return nil
	}
	keys := make([]string, 0, len(cache.tasks))
	for k, ct := range cache.tasks {
		if ct.dirty {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	if len(keys) == 1 {
		return s.flushCachedTaskWithStmtsTx(ctx, tx, cache, keys[0], nil, nil)
	}
	sort.Strings(keys)

	type preparedRow struct {
		ct         *cachedTask
		payload    string
		createdStr string
		updatedStr string
		wasNew     bool
	}
	rows := make([]preparedRow, 0, len(keys))
	var newRows []preparedRow
	for _, k := range keys {
		ct, ok := cache.tasks[k]
		if !ok || !ct.dirty {
			continue
		}
		stored := ct.task
		stored.Steps = nil
		stored.Attachments = nil
		stored.ActiveCheckpoint = nil
		stored.LiveScreen = ""
		b, mErr := json.Marshal(stored)
		if mErr != nil {
			return mErr
		}
		pr := preparedRow{
			ct:         ct,
			payload:    string(b),
			createdStr: stored.CreatedAt.UTC().Format(time.RFC3339Nano),
			updatedStr: stored.UpdatedAt.UTC().Format(time.RFC3339Nano),
			wasNew:     ct.wasNew,
		}
		rows = append(rows, pr)
		if pr.wasNew {
			newRows = append(newRows, pr)
		}
	}
	if len(rows) == 0 {
		return nil
	}

	const batchSize = 25
	args := make([]any, 0, batchSize*10)
	var fullStmt *sql.Stmt
	if len(rows) >= batchSize*2 {
		var err error
		fullStmt, err = tx.PrepareContext(ctx, upsertTaskBatch25SQL)
		if err != nil {
			return err
		}
		defer fullStmt.Close()
	}
	var sb strings.Builder
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		sub := rows[start:end]
		args = args[:0]
		for _, r := range sub {
			t := &r.ct.task
			args = append(args, t.ID, string(t.Source), t.ExternalID, t.SyncKey, r.payload, string(t.Status), t.QueueOrder, string(t.WritebackStatus), r.createdStr, r.updatedStr)
		}
		if len(sub) == batchSize {
			if fullStmt != nil {
				if _, err := fullStmt.ExecContext(ctx, args...); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, upsertTaskBatch25SQL, args...); err != nil {
					return err
				}
			}
		} else {
			sb.Reset()
			sb.WriteString(`INSERT INTO tasks(id, source, external_id, sync_key, payload_json, status, queue_order, writeback_status, created_at, updated_at) VALUES`)
			for i := range sub {
				if i > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString(`(?,?,?,?,?,?,?,?,?,?)`)
			}
			sb.WriteString(` ON CONFLICT(id) DO UPDATE SET source=excluded.source,external_id=excluded.external_id,sync_key=excluded.sync_key,payload_json=excluded.payload_json,status=excluded.status,queue_order=excluded.queue_order,writeback_status=excluded.writeback_status,updated_at=excluded.updated_at`)
			if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
				return err
			}
		}
	}

	if len(newRows) > 0 {
		cache.createdAny = true
		const rtBatch = 100
		rtArgs := make([]any, 0, rtBatch*2)
		for start := 0; start < len(newRows); start += rtBatch {
			end := start + rtBatch
			if end > len(newRows) {
				end = len(newRows)
			}
			sub := newRows[start:end]
			sb.Reset()
			sb.WriteString(`INSERT OR IGNORE INTO task_local_runtime(task_id, repo_path, workspace_path, session_id, orca_pane_key, orca_worktree_id, local_worktree_dirty, updated_at) VALUES`)
			rtArgs = rtArgs[:0]
			for i, r := range sub {
				if i > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString(`(?,'','','','','',0,?)`)
				rtArgs = append(rtArgs, r.ct.task.ID, r.updatedStr)
			}
			if _, err := tx.ExecContext(ctx, sb.String(), rtArgs...); err != nil {
				return err
			}
		}
	}

	for _, r := range rows {
		t := &r.ct.task
		if t.Source != domain.SourceLocal && strings.TrimSpace(t.ExternalID) != "" {
			s.clearDeletedTaskTombstoneTx(ctx, tx, t.Source, t.ExternalID)
		}
		r.ct.dirty = false
		r.ct.wasNew = false
		r.ct.hadExisting = true
	}
	for _, r := range newRows {
		t := &r.ct.task
		if err := s.materializePendingBlobRefsTx(ctx, tx, t.SyncKey, t.ID, cache); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) flushCachedAppSettingsTx(ctx context.Context, tx *sql.Tx, cache *remoteChunkCache) error {
	if cache == nil || cache.appSettings == nil || !cache.appSettings.dirty {
		return nil
	}
	b, mErr := json.Marshal(cache.appSettings.rawMap)
	if mErr != nil {
		return mErr
	}
	nowStr := cache.appSettings.lastNowStr
	if nowStr == "" {
		nowStr = time.Now().UTC().Format(time.RFC3339Nano)
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES('app_settings', ?, ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, string(b), nowStr)
	if err != nil {
		return err
	}
	cache.appSettings.dirty = false
	return nil
}

func resolveTaskForwardFKsTx(ctx context.Context, tx *sql.Tx, t *domain.Task) (changed bool, stillUnresolved bool) {
	resolveField := func(val string) string {
		trimmed := strings.TrimSpace(val)
		if trimmed == "" || !strings.Contains(trimmed, ":") {
			return val
		}
		res := resolveTaskIDBySyncKeyTx(ctx, tx, trimmed)
		if res != trimmed {
			changed = true
			return res
		}
		stillUnresolved = true
		return val
	}
	if t.ParentBatchID != "" {
		t.ParentBatchID = resolveField(t.ParentBatchID)
	}
	if t.DependsOnTaskID != "" {
		t.DependsOnTaskID = resolveField(t.DependsOnTaskID)
	}
	for i := range t.Subtasks {
		if t.Subtasks[i].TaskID != "" {
			t.Subtasks[i].TaskID = resolveField(t.Subtasks[i].TaskID)
		}
	}
	for i := range t.SplitChildren {
		if t.SplitChildren[i].LocalTaskID != "" {
			t.SplitChildren[i].LocalTaskID = resolveField(t.SplitChildren[i].LocalTaskID)
		}
	}
	if t.Release != nil {
		if t.Release.DeployTaskID != "" {
			t.Release.DeployTaskID = resolveField(t.Release.DeployTaskID)
		}
		if t.Release.VerifyTaskID != "" {
			t.Release.VerifyTaskID = resolveField(t.Release.VerifyTaskID)
		}
		if t.Release.RollbackTaskID != "" {
			t.Release.RollbackTaskID = resolveField(t.Release.RollbackTaskID)
		}
		if t.Release.RollbackOfTaskID != "" {
			t.Release.RollbackOfTaskID = resolveField(t.Release.RollbackOfTaskID)
		}
		for i := range t.Release.SourceTaskIDs {
			if t.Release.SourceTaskIDs[i] != "" {
				t.Release.SourceTaskIDs[i] = resolveField(t.Release.SourceTaskIDs[i])
			}
		}
	}
	if t.ScheduledDispatch != nil {
		if t.ScheduledDispatch.DependsOnTaskID != "" {
			t.ScheduledDispatch.DependsOnTaskID = resolveField(t.ScheduledDispatch.DependsOnTaskID)
		}
		for i := range t.ScheduledDispatch.ReferenceTaskIDs {
			if t.ScheduledDispatch.ReferenceTaskIDs[i] != "" {
				t.ScheduledDispatch.ReferenceTaskIDs[i] = resolveField(t.ScheduledDispatch.ReferenceTaskIDs[i])
			}
		}
	}
	return changed, stillUnresolved
}

func (s *Store) resolveChunkForwardFKsTx(ctx context.Context, tx *sql.Tx, cache *remoteChunkCache) ([]string, error) {
	if cache == nil || len(cache.dirtyKeys) == 0 {
		return nil, nil
	}
	var unresolvedIDs []string
	for sk := range cache.dirtyKeys {
		var t domain.Task
		var hasTask bool
		if ct, ok := cache.tasks[sk]; ok {
			t = ct.task
			hasTask = true
		} else {
			var raw string
			if qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE sync_key = ?`, sk).Scan(&raw); qErr == nil {
				if json.Unmarshal([]byte(raw), &t) == nil {
					hasTask = true
				}
			}
		}
		if !hasTask {
			continue
		}
		changed, stillUnresolved := resolveTaskForwardFKsTx(ctx, tx, &t)
		if changed {
			stored := t
			stored.Steps = nil
			stored.Attachments = nil
			stored.ActiveCheckpoint = nil
			stored.LiveScreen = ""
			if b, mErr := json.Marshal(stored); mErr == nil {
				if _, err := tx.ExecContext(ctx, `UPDATE tasks SET payload_json = ? WHERE id = ?`, string(b), t.ID); err != nil {
					return nil, err
				}
				if ct, ok := cache.tasks[sk]; ok {
					ct.task = t
				}
			}
		}
		if stillUnresolved && t.ID != "" {
			unresolvedIDs = append(unresolvedIDs, t.ID)
		}
	}
	return unresolvedIDs, nil
}

func (s *Store) resolvePendingForwardFKTaskIDs(ctx context.Context, taskIDs []string) error {
	if len(taskIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	var updatedTasks []domain.Task
	seen := make(map[string]bool, len(taskIDs))
	for _, id := range taskIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		var raw string
		if qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, id).Scan(&raw); qErr != nil {
			continue
		}
		var t domain.Task
		if json.Unmarshal([]byte(raw), &t) != nil {
			continue
		}
		if changed, _ := resolveTaskForwardFKsTx(ctx, tx, &t); changed {
			stored := t
			stored.Steps = nil
			stored.Attachments = nil
			stored.ActiveCheckpoint = nil
			stored.LiveScreen = ""
			if b, mErr := json.Marshal(stored); mErr == nil {
				if _, err := tx.ExecContext(ctx, `UPDATE tasks SET payload_json = ? WHERE id = ?`, string(b), t.ID); err != nil {
					return err
				}
				updatedTasks = append(updatedTasks, stored)
			}
		}
	}
	if len(updatedTasks) == 0 {
		return nil
	}
	return s.commitTxWith(tx, func() {
		s.cacheApplyRemoteTasks(updatedTasks)
	})
}

func (s *Store) clearDeletedTaskTombstoneTx(ctx context.Context, tx *sql.Tx, src domain.SourceKind, extID string) {
	extID = strings.TrimSpace(extID)
	if src == "" || src == domain.SourceLocal || extID == "" {
		return
	}
	cached := s.deletedExtTombstonesPlus1.Load()
	if cached == 1 {
		// Known empty table (0 rows) — skip DELETE entirely.
		return
	}
	if cached == 0 {
		var cnt int64
		if qErr := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM deleted_task_tombstones`).Scan(&cnt); qErr == nil {
			s.deletedExtTombstonesPlus1.Store(cnt + 1)
			if cnt == 0 {
				return
			}
		}
	}
	var (
		res sql.Result
		err error
	)
	if src == domain.SourceDida || src == domain.SourceDingTalkDida {
		res, err = tx.ExecContext(ctx, `DELETE FROM deleted_task_tombstones WHERE source IN (?, ?) AND external_id = ?`,
			string(domain.SourceDida), string(domain.SourceDingTalkDida), extID)
	} else {
		res, err = tx.ExecContext(ctx, `DELETE FROM deleted_task_tombstones WHERE source = ? AND external_id = ?`,
			string(src), extID)
	}
	if err == nil && res != nil {
		if n, _ := res.RowsAffected(); n > 0 {
			s.deletedExtTombstonesPlus1.Store(0)
		}
	}
}

func reparentTaskChildrenTx(ctx context.Context, tx *sql.Tx, fromTaskID, toTaskID string) error {
	fromTaskID = strings.TrimSpace(fromTaskID)
	toTaskID = strings.TrimSpace(toTaskID)
	if fromTaskID == "" || toTaskID == "" || fromTaskID == toTaskID {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_attachments SET task_id = ? WHERE task_id = ?`, toTaskID, fromTaskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_checkpoints SET task_id = ? WHERE task_id = ?`, toTaskID, fromTaskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_steps SET task_id = ? WHERE task_id = ?`, toTaskID, fromTaskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO task_screens(task_id, screen, updated_at)
SELECT ?, screen, updated_at FROM task_screens WHERE task_id = ?`, toTaskID, fromTaskID); err != nil {
		return err
	}
	_, _ = tx.ExecContext(ctx, `DELETE FROM task_screens WHERE task_id = ?`, fromTaskID)
	if _, err := tx.ExecContext(ctx, `UPDATE writeback_ledger SET task_id = ? WHERE task_id = ?`, toTaskID, fromTaskID); err != nil {
		return err
	}
	return nil
}

func (s *Store) materializePendingBlobRefsTx(ctx context.Context, tx *sql.Tx, taskSyncKey, localTaskID string, cache *remoteChunkCache) error {
	taskSyncKey = strings.TrimSpace(taskSyncKey)
	if taskSyncKey == "" || strings.TrimSpace(localTaskID) == "" {
		return nil
	}
	if cache != nil && cache.hasPendingBlobRefsKnown && !cache.hasPendingBlobRefs {
		return nil
	}
	lookupKeys := []string{taskSyncKey}
	if cache != nil && cache.aliasesLoaded {
		for ak, ck := range cache.aliases {
			if ck == taskSyncKey && ak != taskSyncKey {
				lookupKeys = append(lookupKeys, ak)
			}
		}
	} else if alRows, aErr := tx.QueryContext(ctx, `SELECT alias_key FROM task_aliases WHERE canonical_key = ?`, taskSyncKey); aErr == nil {
		for alRows.Next() {
			var ak string
			if alRows.Scan(&ak) == nil && strings.TrimSpace(ak) != "" && ak != taskSyncKey {
				lookupKeys = append(lookupKeys, strings.TrimSpace(ak))
			}
		}
		_ = alRows.Close()
	}
	var pending []domain.SyncOp
	for _, lk := range lookupKeys {
		rows, err := tx.QueryContext(ctx, `
SELECT op_id, hlc, host_id, entity_key, field, op_kind, value_json, created_at
FROM sync_ops
WHERE entity_type = 'blob_ref' AND entity_key = ?
ORDER BY hlc ASC, op_id ASC`, lk)
		if err != nil {
			return err
		}
		for rows.Next() {
			var op domain.SyncOp
			var ts string
			if rows.Scan(&op.OpID, &op.HLC, &op.HostID, &op.EntityKey, &op.Field, &op.OpKind, &op.ValueJSON, &ts) == nil {
				op.EntityType = "blob_ref"
				op.Uploaded = true
				op.CreatedAt, _ = time.Parse(time.RFC3339Nano, ts)
				pending = append(pending, op)
			}
		}
		_ = rows.Close()
	}
	if len(pending) == 0 {
		return nil
	}
	if cache != nil {
		cache.needsFullTaskCacheInvalidation = true
	}
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].HLC != pending[j].HLC {
			return pending[i].HLC < pending[j].HLC
		}
		return pending[i].OpID < pending[j].OpID
	})
	for _, op := range pending {
		localHLC, _ := cache.getFieldClockTx(ctx, tx, "blob_ref", taskSyncKey, op.Field)
		if localHLC != "" && op.HLC <= localHLC {
			continue
		}
		_, deferClock, resolvedKey, err := s.applyRemoteBlobRefOpTx(ctx, tx, taskSyncKey, op, nil)
		if err != nil {
			return err
		}
		if !deferClock {
			if resolvedKey == "" {
				resolvedKey = taskSyncKey
			}
			if err := cache.advanceFieldClockTx(ctx, tx, "blob_ref", resolvedKey, op.Field, op.HLC); err != nil {
				return err
			}
		}
	}
	return nil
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
	defer s.rollbackTx(tx)

	cache := newRemoteChunkCache()
	var summary RemoteSyncChangeSummary
	applied, settingsDirty, err := s.applyRemoteSyncOpTx(ctx, tx, op, &summary, cache)
	if err != nil {
		return false, err
	}
	if !applied {
		return false, nil
	}
	if err := s.flushDirtyClocksTx(ctx, tx, cache); err != nil {
		return false, err
	}
	if err := s.flushAllCachedTasksTx(ctx, tx, cache); err != nil {
		return false, err
	}
	if err := s.flushDirtyClocksTx(ctx, tx, cache); err != nil {
		return false, err
	}
	if err := s.flushCachedAppSettingsTx(ctx, tx, cache); err != nil {
		return false, err
	}
	if _, err := s.resolveChunkForwardFKsTx(ctx, tx, cache); err != nil {
		return false, err
	}
	var updatedTasks []domain.Task
	if !cache.needsFullTaskCacheInvalidation && len(cache.dirtyKeys) > 0 {
		updatedTasks = make([]domain.Task, 0, len(cache.dirtyKeys))
		for sk := range cache.dirtyKeys {
			if ct, ok := cache.tasks[sk]; ok && ct.task.ID != "" {
				updatedTasks = append(updatedTasks, ct.task)
			}
		}
	}
	if err := s.commitTxWith(tx, func() {
		if cache.needsFullTaskCacheInvalidation {
			s.InvalidateTaskCache()
		} else if len(updatedTasks) > 0 {
			s.cacheApplyRemoteTasks(updatedTasks)
		}
		if summary.CodeReviewsChanged {
			s.invalidateCodeReviewsCache()
		}
		if summary.AutomationsChanged {
			s.invalidateAutomationsCache()
		}
		if summary.ChatsChanged {
			s.invalidateChatSessionsCache()
		}
		if settingsDirty {
			s.invalidateSettingsCache()
		}
	}); err != nil {
		return false, err
	}
	return true, nil
}

// ApplyRemoteSyncOpsBatch applies remote SyncOps in transaction chunks of up to 500 ops
// per BeginTx/Commit while preserving exact per-op semantics, lock ordering (settingsMu -> db tx -> settingsCacheMu),
// and zero-echo OriginRemoteSync guarantees.
func (s *Store) ApplyRemoteSyncOpsBatch(ctx context.Context, ops []domain.SyncOp) (int, error) {
	summary, err := s.ApplyRemoteSyncOpsBatchDetailed(ctx, ops)
	return summary.Applied, err
}

// ApplyRemoteSyncOpsBatchDetailed applies remote SyncOps in transaction chunks of up to 500 ops
// and returns a structured summary of changed domains, schedule/shelve triggers, and terminated tasks.
func (s *Store) ApplyRemoteSyncOpsBatchDetailed(ctx context.Context, ops []domain.SyncOp) (RemoteSyncChangeSummary, error) {
	var total RemoteSyncChangeSummary
	if len(ops) == 0 {
		return total, nil
	}
	ctx = WithWriteOrigin(ctx, OriginRemoteSync)
	const maxChunkSize = 500

	var unresolvedFKTaskIDs []string
	createdLaterChunk := false
	chunkIdx := 0

	for i := 0; i < len(ops); {
		if isAppSettingsSyncOp(ops[i]) {
			end := i + 1
			for end < len(ops) && end-i < maxChunkSize && isAppSettingsSyncOp(ops[end]) {
				end++
			}
			chunkSummary, _, _, err := s.applyRemoteSyncOpsChunk(ctx, ops[i:end], true)
			total.Merge(chunkSummary)
			if err != nil {
				return total, err
			}
			i = end
			chunkIdx++
			continue
		}
		end := i + 1
		for end < len(ops) && end-i < maxChunkSize && !isAppSettingsSyncOp(ops[end]) {
			end++
		}
		chunkSummary, unresolved, createdAny, err := s.applyRemoteSyncOpsChunk(ctx, ops[i:end], false)
		total.Merge(chunkSummary)
		if err != nil {
			return total, err
		}
		if chunkIdx > 0 && createdAny && len(unresolvedFKTaskIDs) > 0 {
			createdLaterChunk = true
		}
		if len(unresolved) > 0 {
			unresolvedFKTaskIDs = append(unresolvedFKTaskIDs, unresolved...)
		}
		i = end
		chunkIdx++
	}
	if createdLaterChunk && len(unresolvedFKTaskIDs) > 0 {
		if err := s.resolvePendingForwardFKTaskIDs(ctx, unresolvedFKTaskIDs); err != nil {
			return total, err
		}
	}
	return total, nil
}

func (s *Store) applyRemoteSyncOpsChunk(ctx context.Context, chunk []domain.SyncOp, lockSettings bool) (RemoteSyncChangeSummary, []string, bool, error) {
	var summary RemoteSyncChangeSummary
	if len(chunk) == 0 {
		return summary, nil, false, nil
	}
	if lockSettings {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return summary, nil, false, err
	}
	defer s.rollbackTx(tx)

	cache := newRemoteChunkCache()
	if err := cache.preloadForChunkTx(ctx, s, tx, chunk); err != nil {
		return RemoteSyncChangeSummary{}, nil, false, err
	}
	anySettingsDirty := false
	for _, op := range chunk {
		applied, settingsDirty, err := s.applyRemoteSyncOpTx(ctx, tx, op, &summary, cache)
		if err != nil {
			return RemoteSyncChangeSummary{}, nil, false, err
		}
		if applied {
			summary.Applied++
		}
		if settingsDirty {
			anySettingsDirty = true
		}
	}
	if summary.Applied == 0 {
		return RemoteSyncChangeSummary{}, nil, false, nil
	}
	if err := s.flushAllCachedTasksTx(ctx, tx, cache); err != nil {
		return RemoteSyncChangeSummary{}, nil, false, err
	}
	if err := s.flushDirtyClocksTx(ctx, tx, cache); err != nil {
		return RemoteSyncChangeSummary{}, nil, false, err
	}
	if err := s.flushCachedAppSettingsTx(ctx, tx, cache); err != nil {
		return RemoteSyncChangeSummary{}, nil, false, err
	}
	unresolvedFKs, err := s.resolveChunkForwardFKsTx(ctx, tx, cache)
	if err != nil {
		return RemoteSyncChangeSummary{}, nil, false, err
	}
	var updatedTasks []domain.Task
	if !cache.needsFullTaskCacheInvalidation && len(cache.dirtyKeys) > 0 {
		updatedTasks = make([]domain.Task, 0, len(cache.dirtyKeys))
		for sk := range cache.dirtyKeys {
			if ct, ok := cache.tasks[sk]; ok && ct.task.ID != "" {
				updatedTasks = append(updatedTasks, ct.task)
			}
		}
	}
	if err := s.commitTxWith(tx, func() {
		if cache.needsFullTaskCacheInvalidation {
			s.InvalidateTaskCache()
		} else if len(updatedTasks) > 0 {
			s.cacheApplyRemoteTasks(updatedTasks)
		}
		if summary.CodeReviewsChanged {
			s.invalidateCodeReviewsCache()
		}
		if summary.AutomationsChanged {
			s.invalidateAutomationsCache()
		}
		if summary.ChatsChanged {
			s.invalidateChatSessionsCache()
		}
		if anySettingsDirty {
			s.invalidateSettingsCache()
		}
	}); err != nil {
		return RemoteSyncChangeSummary{}, nil, false, err
	}
	return summary, unresolvedFKs, cache.createdAny, nil
}

func (s *Store) applyRemoteSyncOpTx(ctx context.Context, tx *sql.Tx, op domain.SyncOp, summary *RemoteSyncChangeSummary, cache *remoteChunkCache) (applied bool, settingsDirty bool, err error) {
	// Resolve canonical key for task entity ops.
	effectiveKey := strings.TrimSpace(op.EntityKey)
	if op.EntityType == "task" {
		effectiveKey = cache.resolveCanonicalTx(ctx, tx, effectiveKey)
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
	localHLC, err := cache.getFieldClockTx(ctx, tx, op.EntityType, effectiveKey, op.Field)
	if err != nil {
		return false, false, err
	}
	isCRDTMerge := isCRDTMergeSettingOp(op)
	hlcNewer := localHLC == "" || op.HLC > localHLC
	if !hlcNewer && !isCRDTMerge {
		return false, false, nil
	}

	// Check tombstones for non-tombstone entity mutations.
	if op.EntityType == "task" || op.EntityType == "code_review" || op.EntityType == "automation" || op.EntityType == "chat" {
		if tbHLC := cache.getTombstoneHLCTx(ctx, tx, op.EntityType, effectiveKey); tbHLC != "" {
			if tbHLC >= op.HLC {
				return false, false, nil
			}
			// Only parent-defining fields may resurrect a deleted automation rule or chat session.
			// Ignore trailing non-remove child ops (run:*, msg:*) while a parent tombstone exists.
			if op.EntityType == "automation" && op.Field != "rule" {
				if op.OpKind != "remove" {
					return false, false, nil
				}
			} else if op.EntityType == "chat" && op.Field != "session" {
				if op.OpKind != "remove" {
					return false, false, nil
				}
			} else {
				// Strictly newer parent mutation resurrects the entity: clear the superseded tombstone
				// so future source syncs no longer treat the resurrected entity as deleted.
				_, _ = tx.ExecContext(ctx, `DELETE FROM sync_tombstones WHERE entity_type = ? AND sync_key = ? AND deleted_hlc < ?`,
					op.EntityType, effectiveKey, op.HLC)
				cache.deleteTombstoneIfOlder(op.EntityType, effectiveKey, op.HLC)
				if op.EntityType == "task" {
					if src, extID, ok := parseExternalSourceFromSyncKey(effectiveKey); ok {
						s.clearDeletedTaskTombstoneTx(ctx, tx, src, extID)
					}
					if origKey := strings.TrimSpace(op.EntityKey); origKey != "" && origKey != effectiveKey {
						if src, extID, ok := parseExternalSourceFromSyncKey(origKey); ok {
							s.clearDeletedTaskTombstoneTx(ctx, tx, src, extID)
						}
					}
				}
			}
		}
	}

	preserveRawOp := false
	deferFieldClock := false
	mutated := true
	var taskEffect remoteTaskOpEffect
	var tombstoneEntityType string
	var tombstoneDeletedTaskID string

	switch op.EntityType {
	case "task":
		resolvedKey, unknownField, skipped, eff, aErr := s.applyRemoteTaskOpTx(ctx, tx, effectiveKey, op, cache)
		if aErr != nil {
			return false, false, aErr
		}
		if skipped {
			return false, false, nil
		}
		if resolvedKey != "" {
			effectiveKey = resolvedKey
		}
		if op.Field == "active_checkpoint" && cache != nil {
			cache.needsFullTaskCacheInvalidation = true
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
			if strings.TrimSpace(run.SyncKey) != "" {
				run.SyncKey = cache.resolveCanonicalTx(ctx, tx, run.SyncKey)
			}
			if err := upsertTaskRunTx(ctx, tx, run); err != nil {
				return false, false, err
			}
		}

	case "writeback":
		if err := s.flushAllCachedTasksTx(ctx, tx, cache); err != nil {
			return false, false, err
		}
		if err := s.applyRemoteWritebackOpTx(ctx, tx, op); err != nil {
			return false, false, err
		}

	case "tombstone":
		if err := s.flushAllCachedTasksTx(ctx, tx, cache); err != nil {
			return false, false, err
		}
		tbType, delTaskID, tErr := s.applyRemoteTombstoneOpTx(ctx, tx, op, cache)
		if tErr != nil {
			return false, false, tErr
		}
		if tbType == "task" && cache != nil {
			cache.needsFullTaskCacheInvalidation = true
			var tb domain.SyncTombstone
			_ = json.Unmarshal([]byte(op.ValueJSON), &tb)
			if tb.SyncKey != "" {
				cache.evictTask(tb.SyncKey)
				cache.evictTask(cache.resolveCanonicalTx(ctx, tx, tb.SyncKey))
			}
			if delTaskID != "" {
				if sk, ok := cache.taskIDs[delTaskID]; ok {
					cache.evictTask(sk)
				}
			}
		}
		tombstoneEntityType = tbType
		tombstoneDeletedTaskID = delTaskID

	case "alias":
		if cache != nil {
			cache.needsFullTaskCacheInvalidation = true
		}
		var alias domain.TaskAlias
		if uErr := json.Unmarshal([]byte(op.ValueJSON), &alias); uErr == nil && alias.AliasKey != "" && alias.CanonicalKey != "" {
			if err := s.flushAllCachedTasksTx(ctx, tx, cache); err != nil {
				return false, false, err
			}
			if err := s.flushDirtyClocksTx(ctx, tx, cache); err != nil {
				return false, false, err
			}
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
			cache.recordAlias(alias.AliasKey, alias.CanonicalKey, alias.HLC)
			// If local tasks exist under both alias_key and canonical_key, merge and clean up the duplicate.
			canonicalKey := cache.resolveCanonicalTx(ctx, tx, alias.CanonicalKey)
			if canonicalKey != "" && canonicalKey != alias.AliasKey {
				var aliasRaw, canonRaw string
				aErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE sync_key = ?`, alias.AliasKey).Scan(&aliasRaw)
				cErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE sync_key = ?`, canonicalKey).Scan(&canonRaw)
				if aErr == nil && cErr == nil {
					var aliasTask, canonTask domain.Task
					if json.Unmarshal([]byte(aliasRaw), &aliasTask) == nil && json.Unmarshal([]byte(canonRaw), &canonTask) == nil && aliasTask.ID != canonTask.ID {
						merged, mErr := mergeDuplicateTaskIntoCanonicalTx(ctx, tx, cache, alias.AliasKey, aliasTask, canonicalKey, canonTask, "", "")
						if mErr != nil {
							return false, false, mErr
						}
						merged.SyncKey = canonicalKey
						stored := merged
						stored.Steps = nil
						stored.Attachments = nil
						stored.ActiveCheckpoint = nil
						stored.LiveScreen = ""
						if b, jErr := json.Marshal(stored); jErr == nil {
							if _, uErr := tx.ExecContext(ctx, `
UPDATE tasks SET source=?, external_id=?, sync_key=?, payload_json=?, status=?, queue_order=?, writeback_status=?, updated_at=? WHERE id=?
`, string(merged.Source), merged.ExternalID, merged.SyncKey, string(b), string(merged.Status), merged.QueueOrder, string(merged.WritebackStatus),
								merged.UpdatedAt.UTC().Format(time.RFC3339Nano), merged.ID); uErr != nil {
								return false, false, uErr
							}
						}
						if cache != nil {
							cache.evictTask(alias.AliasKey)
							cache.evictTask(canonicalKey)
						}
					}
				}
			}
		}

	case "code_review":
		if err := s.applyRemoteCodeReviewOpTx(ctx, tx, effectiveKey, op); err != nil {
			return false, false, err
		}

	case "automation":
		if strings.HasPrefix(op.Field, "run:") {
			if err := s.flushAllCachedTasksTx(ctx, tx, cache); err != nil {
				return false, false, err
			}
		}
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
		dirty, unknownField, changed, aErr := s.applyRemoteSettingOpTx(ctx, tx, op, hlcNewer, cache)
		if aErr != nil {
			return false, false, aErr
		}
		settingsDirty = dirty
		preserveRawOp = unknownField
		mutated = changed

	case "blob_ref":
		if cache != nil {
			cache.needsFullTaskCacheInvalidation = true
		}
		keepRaw, deferClock, blobKey, bErr := s.applyRemoteBlobRefOpTx(ctx, tx, effectiveKey, op, cache)
		if bErr != nil {
			return false, false, bErr
		}
		if blobKey != "" {
			effectiveKey = blobKey
		}
		if deferClock && cache != nil {
			cache.hasPendingBlobRefs = true
		}
		preserveRawOp = keepRaw
		deferFieldClock = deferClock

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
		if op.EntityType == "blob_ref" {
			_, _ = tx.ExecContext(ctx, `
DELETE FROM sync_ops
WHERE entity_type = 'blob_ref' AND entity_key = ? AND field = ? AND uploaded = 1 AND hlc <= ? AND op_id != ?`,
				effectiveKey, op.Field, op.HLC, opID)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO sync_ops(op_id, hlc, host_id, entity_type, entity_key, field, op_kind, value_json, uploaded, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
ON CONFLICT(op_id) DO NOTHING
`, opID, op.HLC, op.HostID, op.EntityType, effectiveKey, op.Field, op.OpKind, op.ValueJSON, created.UTC().Format(time.RFC3339Nano)); err != nil {
			return false, false, err
		}
	}

	if !deferFieldClock {
		if err := cache.advanceFieldClockTx(ctx, tx, op.EntityType, effectiveKey, op.Field, op.HLC); err != nil {
			return false, false, err
		}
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

func (s *Store) applyRemoteBlobRefOpTx(ctx context.Context, tx *sql.Tx, effectiveKey string, op domain.SyncOp, cache *remoteChunkCache) (preserveRawOp bool, deferFieldClock bool, resolvedEntityKey string, err error) {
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
	taskSyncKey = cache.resolveCanonicalTx(ctx, tx, taskSyncKey)
	resolvedEntityKey = taskSyncKey
	if resolvedEntityKey == "" {
		resolvedEntityKey = effectiveKey
	}

	if cache != nil && taskSyncKey != "" {
		if fErr := s.flushCachedTaskTx(ctx, tx, cache, taskSyncKey); fErr != nil {
			return true, false, resolvedEntityKey, fErr
		}
	}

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
				return false, false, resolvedEntityKey, err
			}
		}
		// Clear previously preserved blob_ref sync_ops so orphan GC can reclaim deleted attachment blobs.
		_, _ = tx.ExecContext(ctx, `DELETE FROM sync_ops WHERE entity_type = 'blob_ref' AND entity_key = ? AND field = ? AND uploaded = 1`, effectiveKey, op.Field)
		if taskSyncKey != "" && taskSyncKey != effectiveKey {
			_, _ = tx.ExecContext(ctx, `DELETE FROM sync_ops WHERE entity_type = 'blob_ref' AND entity_key = ? AND field = ? AND uploaded = 1`, taskSyncKey, op.Field)
		}
		return false, false, resolvedEntityKey, nil
	}

	if attID != "" && localTaskID == "" {
		// Parent task has not arrived yet: preserve raw blob_ref op in sync_ops (uploaded = 1)
		// and defer advancing sync_field_clocks until the parent task arrives and materializes it.
		return true, true, resolvedEntityKey, nil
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
			return true, false, resolvedEntityKey, err
		}
	}
	return true, false, resolvedEntityKey, nil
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

func mergeDuplicateTaskIntoCanonicalTx(
	ctx context.Context,
	tx *sql.Tx,
	cache *remoteChunkCache,
	srcSyncKey string,
	t domain.Task,
	otherSyncKey string,
	otherTask domain.Task,
	currentOpField string,
	currentOpHLC string,
) (domain.Task, error) {
	if cache != nil {
		cache.needsFullTaskCacheInvalidation = true
	}
	srcClocks, scErr := loadTaskFieldClocksTx(ctx, tx, srcSyncKey)
	if scErr != nil {
		return domain.Task{}, scErr
	}
	otherClocks, ocErr := loadTaskFieldClocksTx(ctx, tx, otherSyncKey)
	if ocErr != nil {
		return domain.Task{}, ocErr
	}
	if currentOpField != "" && currentOpHLC != "" && currentOpHLC > srcClocks[currentOpField] {
		srcClocks[currentOpField] = currentOpHLC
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
		applyLifecycleBundleWire(&merged, lifecycleBundleWireFromTask(t))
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
	if srcWins("starred") {
		merged.Starred = t.Starred
	}
	if srcWins("linked_contexts") {
		merged.LinkedContexts = t.LinkedContexts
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
		merged.SourceMedia = mergeSourceMediaPreservingLocal(merged.SourceMedia, t.SourceMedia)
	}
	if srcWins("screen_blob_sha256") {
		merged.ScreenBlobSHA256 = t.ScreenBlobSHA256
	}
	if srcWins("steps_blob_sha256") {
		merged.StepsBlobSHA256 = t.StepsBlobSHA256
	}
	if srcWins("diffs_blob_sha256") {
		merged.DiffsBlobSHA256 = t.DiffsBlobSHA256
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

	// Unconditionally merge external_id and source via HLC precedence.
	if strings.TrimSpace(t.ExternalID) != "" {
		if srcWins("external_id") || strings.TrimSpace(merged.ExternalID) == "" {
			merged.ExternalID = t.ExternalID
		}
	}
	if t.Source != "" {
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
		if ckErr := cache.advanceFieldClockTx(ctx, tx, "task", otherSyncKey, wc[0], wc[1]); ckErr != nil {
			return domain.Task{}, ckErr
		}
	}
	preserveLocalRuntimeFields(&merged, &otherTask)
	if t.ID != "" && t.ID != merged.ID {
		if err := reparentTaskChildrenTx(ctx, tx, t.ID, merged.ID); err != nil {
			return domain.Task{}, err
		}
		_, _ = tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, t.ID)
	}
	return merged, nil
}

func (s *Store) applyRemoteTaskOpTx(ctx context.Context, tx *sql.Tx, syncKey string, op domain.SyncOp, cache *remoteChunkCache) (resolvedSyncKey string, unknownField bool, skipped bool, effect remoteTaskOpEffect, err error) {
	resolvedSyncKey = syncKey
	var ct *cachedTask
	if cache != nil {
		ct = cache.tasks[syncKey]
	}
	if ct == nil && (cache == nil || !cache.preloadedTaskKeys[syncKey]) {
		var raw string
		qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE sync_key = ?`, syncKey).Scan(&raw)
		if qErr == nil {
			var cur domain.Task
			if uErr := json.Unmarshal([]byte(raw), &cur); uErr == nil {
				orig := cur
				ct = &cachedTask{
					syncKey:     syncKey,
					task:        cur,
					existing:    &orig,
					hadExisting: true,
				}
				if cache != nil {
					cache.trackTask(ct)
				}
			}
		} else if !errors.Is(qErr, sql.ErrNoRows) {
			return resolvedSyncKey, false, false, effect, qErr
		}
	}

	opTime := parseHLCTime(op.HLC)
	rawVal := []byte(op.ValueJSON)

	// Guard against UNIQUE(source, external_id) collisions when the same external task already exists
	// locally under another sync_key (e.g. dida365:<id> vs dingtalk:<anchor> or yunxiao org variance).
	if ct == nil {
		seed := seedTaskFromSyncKey(syncKey, opTime)
		candSource := seed.Source
		candExtID := seed.ExternalID
		if op.Field == "source" {
			_ = json.Unmarshal(rawVal, &candSource)
		} else if op.Field == "external_id" {
			_ = json.Unmarshal(rawVal, &candExtID)
		}
		if otherSyncKey, otherTask, found, cErr := cache.findExternalCollisionTx(ctx, tx, candSource, candExtID, ""); cErr != nil {
			return resolvedSyncKey, false, false, effect, cErr
		} else if found {
			if aErr := recordTaskAliasCollisionTx(ctx, tx, syncKey, otherSyncKey, op.HLC); aErr != nil {
				return resolvedSyncKey, false, false, effect, aErr
			}
			cache.recordAlias(syncKey, otherSyncKey, op.HLC)
			resolvedSyncKey = otherSyncKey
			// Respect existing canonical field clock so older colliding ops do not regress newer fields.
			canonHLC, ckErr := cache.getFieldClockTx(ctx, tx, "task", otherSyncKey, op.Field)
			if ckErr == nil && canonHLC != "" && op.HLC <= canonHLC {
				return resolvedSyncKey, false, true, effect, nil
			}
			if cache != nil && cache.tasks[otherSyncKey] != nil {
				ct = cache.tasks[otherSyncKey]
			} else {
				orig := otherTask
				ct = &cachedTask{
					syncKey:     otherSyncKey,
					task:        otherTask,
					existing:    &orig,
					hadExisting: true,
				}
				if cache != nil {
					cache.trackTask(ct)
				}
			}
			syncKey = otherSyncKey
		}
	}

	var t domain.Task
	var prevStatus domain.TaskStatus
	var existing *domain.Task
	hadExisting := ct != nil && ct.hadExisting
	wasNew := ct == nil || ct.wasNew
	if ct != nil {
		t = ct.task
		prevStatus = ct.task.Status
		existing = ct.existing
	} else {
		t = seedTaskFromSyncKey(syncKey, opTime)
		// Ensure generated local ID doesn't collide with an existing local task ID or cached task ID.
		idTaken := cache != nil && (cache.taskIDs[t.ID] != "" || cache.takenSeedIDs[t.ID])
		if !idTaken && (cache == nil || !cache.checkedSeedIDs[t.ID]) {
			var tmp string
			if cErr := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id = ?`, t.ID).Scan(&tmp); cErr == nil {
				idTaken = true
			}
		}
		if idTaken {
			t.ID = "tsk_" + uuid.NewString()[:12]
		}
	}

	var cpSync *checkpointSyncPayload

	switch {
	case op.Field == "lifecycle_bundle":
		var lb lifecycleBundleWire
		if uErr := json.Unmarshal(rawVal, &lb); uErr != nil {
			return resolvedSyncKey, false, false, effect, uErr
		}
		applyLifecycleBundleWire(&t, lb)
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
			t.SourceMedia = mergeSourceMediaPreservingLocal(t.SourceMedia, media)
		}
	case op.Field == "screen_blob_sha256":
		_ = json.Unmarshal(rawVal, &t.ScreenBlobSHA256)
	case op.Field == "steps_blob_sha256":
		_ = json.Unmarshal(rawVal, &t.StepsBlobSHA256)
	case op.Field == "diffs_blob_sha256":
		_ = json.Unmarshal(rawVal, &t.DiffsBlobSHA256)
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
	case op.Field == "starred":
		_ = json.Unmarshal(rawVal, &t.Starred)
	case op.Field == "linked_contexts":
		_ = json.Unmarshal(rawVal, &t.LinkedContexts)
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
			t.ParentBatchID = cache.resolveTaskIDTx(ctx, tx, pk)
		}
	case op.Field == "depends_on_task_id":
		var dk string
		if json.Unmarshal(rawVal, &dk) == nil {
			t.DependsOnTaskID = cache.resolveTaskIDTx(ctx, tx, dk)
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
		return resolvedSyncKey, true, false, effect, nil
	}

	// Never overwrite local runtime fields during remote sync.
	preserveLocalRuntimeFields(&t, existing)

	if t.ExternalID == "" {
		t.ExternalID = t.ID
	}
	if t.WritebackStatus == "" {
		t.WritebackStatus = domain.WritebackNone
	}

	// Second collision guard: run ONLY on newly created remote tasks OR when source/external_id is mutated
	// (avoids redundant collision SQL queries on every title/pinned/tags field op).
	didCollisionMerge := false
	if (!hadExisting || op.Field == "source" || op.Field == "external_id") && t.Source != domain.SourceLocal && strings.TrimSpace(t.ExternalID) != "" {
		if otherSyncKey, otherTask, found, cErr := cache.findExternalCollisionTx(ctx, tx, t.Source, t.ExternalID, t.ID); cErr != nil {
			return resolvedSyncKey, false, false, effect, cErr
		} else if found {
			if aErr := recordTaskAliasCollisionTx(ctx, tx, syncKey, otherSyncKey, op.HLC); aErr != nil {
				return resolvedSyncKey, false, false, effect, aErr
			}
			cache.recordAlias(syncKey, otherSyncKey, op.HLC)
			// If the colliding target task is dirty in cache, flush it first so FK reparenting sees it in SQLite.
			if cache != nil {
				if fErr := s.flushCachedTaskTx(ctx, tx, cache, otherSyncKey); fErr != nil {
					return resolvedSyncKey, false, false, effect, fErr
				}
				if fErr := s.flushDirtyClocksTx(ctx, tx, cache); fErr != nil {
					return resolvedSyncKey, false, false, effect, fErr
				}
			}
			merged, mErr := mergeDuplicateTaskIntoCanonicalTx(ctx, tx, cache, syncKey, t, otherSyncKey, otherTask, op.Field, op.HLC)
			if mErr != nil {
				return resolvedSyncKey, false, false, effect, mErr
			}
			if cache != nil {
				cache.evictTask(syncKey)
			}
			t = merged
			origOther := otherTask
			existing = &origOther
			syncKey = otherSyncKey
			resolvedSyncKey = otherSyncKey
			wasNew = false
			didCollisionMerge = true
			if cache != nil && cache.tasks[otherSyncKey] != nil {
				ct = cache.tasks[otherSyncKey]
			} else {
				ct = &cachedTask{
					syncKey:     otherSyncKey,
					task:        merged,
					existing:    &origOther,
					hadExisting: true,
				}
			}
		}
	}

	t.SyncKey = syncKey
	if opTime.After(t.UpdatedAt) || t.UpdatedAt.IsZero() {
		t.UpdatedAt = opTime
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = t.UpdatedAt
	}

	if ct == nil {
		ct = &cachedTask{
			syncKey:     syncKey,
			task:        t,
			existing:    existing,
			hadExisting: true,
			dirty:       true,
			wasNew:      wasNew,
		}
	} else {
		ct.syncKey = syncKey
		ct.task = t
		ct.existing = existing
		ct.hadExisting = true
		ct.dirty = true
		ct.wasNew = wasNew
	}
	if cache != nil {
		cache.trackTask(ct)
	}

	// Flush immediately if no chunk cache, if a collision merge occurred, or if we need to materialize
	// active_checkpoint (which has FOREIGN KEY(task_id) REFERENCES tasks(id)).
	if cache == nil || didCollisionMerge || cpSync != nil {
		if cache == nil {
			tmpCache := newRemoteChunkCache()
			tmpCache.trackTask(ct)
			if fErr := s.flushCachedTaskTx(ctx, tx, tmpCache, syncKey); fErr != nil {
				return resolvedSyncKey, false, false, effect, fErr
			}
		} else {
			if fErr := s.flushCachedTaskTx(ctx, tx, cache, syncKey); fErr != nil {
				return resolvedSyncKey, false, false, effect, fErr
			}
		}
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
						return resolvedSyncKey, false, false, effect, err
					}
				}
			}
			if _, rErr := resolveAllCheckpointsLocalTx(ctx, tx, t.ID, cpSync.Resolution, resolvedAt); rErr != nil {
				return resolvedSyncKey, false, false, effect, rErr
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
				return resolvedSyncKey, false, false, effect, cErr
			}
			_, err = tx.ExecContext(ctx, `
INSERT INTO task_checkpoints(id, task_id, run_id, payload_json, resolved, created_at)
VALUES(?, ?, ?, ?, 0, ?)
ON CONFLICT(id) DO UPDATE SET task_id = excluded.task_id, run_id = excluded.run_id, payload_json = excluded.payload_json, resolved = 0
`, cp.ID, t.ID, cp.RunID, string(cpBytes), cp.CreatedAt.UTC().Format(time.RFC3339Nano))
			if err != nil {
				return resolvedSyncKey, false, false, effect, err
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
	case "owner_host_id":
		if hadExisting {
			s.syncMu.RLock()
			localHostID := strings.TrimSpace(s.syncHostID)
			s.syncMu.RUnlock()
			newOwner := strings.TrimSpace(t.OwnerHostID)
			isActive := t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe || t.Status == domain.StatusQueued
			if isActive && newOwner != "" && !strings.EqualFold(newOwner, localHostID) {
				effect.terminatedTaskID = t.ID
			}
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

	return resolvedSyncKey, false, false, effect, nil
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

func (s *Store) applyRemoteTombstoneOpTx(ctx context.Context, tx *sql.Tx, op domain.SyncOp, cache *remoteChunkCache) (entityType string, deletedTaskID string, err error) {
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
	cache.upsertTombstone(tb.EntityType, tb.SyncKey, tb.DeletedHLC)
	switch tb.EntityType {
	case "task":
		canonical := cache.resolveCanonicalTx(ctx, tx, tb.SyncKey)
		if canonical != "" && canonical != tb.SyncKey {
			canonTB := tb
			canonTB.SyncKey = canonical
			if err := upsertSyncTombstoneTx(ctx, tx, canonTB); err != nil {
				return tb.EntityType, "", err
			}
			cache.upsertTombstone(canonTB.EntityType, canonTB.SyncKey, canonTB.DeletedHLC)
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
			s.deletedExtTombstonesPlus1.Store(0)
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
			if item.DiffPreview == "" && prev.DiffPreview != "" {
				item.DiffPreview = prev.DiffPreview
			}
		}
	} else {
		// Allocate a non-colliding local ID so an unrelated local row with the same ID is never clobbered.
		if strings.TrimSpace(item.ID) == "" {
			item.ID = "cr_" + shortHashKey(syncKey)
		}
		var takenID string
		if qErr := tx.QueryRowContext(ctx, `SELECT id FROM code_review_items WHERE id = ?`, item.ID).Scan(&takenID); qErr == nil && takenID != "" {
			cand := "cr_" + shortHashKey(syncKey)
			var takenCand string
			if cErr := tx.QueryRowContext(ctx, `SELECT id FROM code_review_items WHERE id = ?`, cand).Scan(&takenCand); cErr == nil && takenCand != "" {
				cand = "cr_" + uuid.NewString()[:12]
			}
			item.ID = cand
		}
	}
	// Reconcile any (repo_key, local_id) UNIQUE constraint conflict with another row cleanly before upsert.
	if rk != "" && localID != "" {
		var conflictID, conflictRaw string
		if cErr := tx.QueryRowContext(ctx, `SELECT id, payload_json FROM code_review_items WHERE repo_key = ? AND local_id = ? AND id != ?`, rk, localID, item.ID).Scan(&conflictID, &conflictRaw); cErr == nil && conflictID != "" {
			var prev domain.CodeReviewItem
			if json.Unmarshal([]byte(conflictRaw), &prev) == nil {
				if item.RepoPath == "" {
					item.RepoPath = prev.RepoPath
				}
				if item.InspectedLocalRepo == "" {
					item.InspectedLocalRepo = prev.InspectedLocalRepo
				}
				if item.DiffPreview == "" && prev.DiffPreview != "" {
					item.DiffPreview = prev.DiffPreview
				}
			}
			if _, dErr := tx.ExecContext(ctx, `DELETE FROM code_review_items WHERE id = ?`, conflictID); dErr != nil {
				return dErr
			}
		}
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
				if rule.IsCodeTask && strings.EqualFold(strings.TrimSpace(rule.RepoCanonicalID), strings.TrimSpace(prev.RepoCanonicalID)) {
					rule.RepoPath = prev.RepoPath
				} else {
					rule.RepoPath = ""
				}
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
		sess.RemoteRunning = false
		sess.NativeSessionID = ""
		sess.NativeEngine = ""
		sess.QueuedMessages = sanitizeChatQueuedMessagesForSync(sess.QueuedMessages)
		var existingID, existingRaw string
		if err := tx.QueryRowContext(ctx, `SELECT id, payload_json FROM chat_sessions WHERE sync_key = ?`, syncKey).Scan(&existingID, &existingRaw); err == nil && existingID != "" {
			sess.ID = existingID
			var prev domain.ChatSession
			if json.Unmarshal([]byte(existingRaw), &prev) == nil {
				if strings.EqualFold(strings.TrimSpace(prev.RepoCanonicalID), strings.TrimSpace(sess.RepoCanonicalID)) {
					sess.RepoPath = prev.RepoPath
				} else {
					sess.RepoPath = ""
				}
				// Preserve host-local CLI resume handle only when execution engine/repo did not change.
				if prev.StationID == sess.StationID &&
					strings.TrimSpace(prev.SubAgent) == strings.TrimSpace(sess.SubAgent) &&
					strings.TrimSpace(prev.Model) == strings.TrimSpace(sess.Model) &&
					strings.EqualFold(strings.TrimSpace(prev.RepoCanonicalID), strings.TrimSpace(sess.RepoCanonicalID)) {
					sess.NativeSessionID = prev.NativeSessionID
					sess.NativeEngine = prev.NativeEngine
				}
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
		blobSHA256s := extractChatMessageBlobSHA256s(msg.Attachments)
		_, err = tx.ExecContext(ctx, `
INSERT INTO chat_messages(id, session_id, created_at, payload_json, blob_sha256s)
VALUES(?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	payload_json = excluded.payload_json,
	blob_sha256s = excluded.blob_sha256s
`, msg.ID, msg.SessionID, msg.CreatedAt.UTC().Format(chatSortTimeLayout), string(raw), blobSHA256s)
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

type dtProcessedStateCompactJSON struct {
	IDs []string `json:"ids"`
	P   []int    `json:"p,omitempty"`
}

type dtProcessedStateProbe struct {
	Order *[]string       `json:"order"`
	Prios *map[string]int `json:"prios"`
	IDs   *[]string       `json:"ids"`
	P     *[]int          `json:"p"`
}

func parseDTProcessedStateObj(raw string) (dtProcessedStateJSON, bool, bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") {
		return dtProcessedStateJSON{}, false, false
	}
	var probe dtProcessedStateProbe
	if json.Unmarshal([]byte(s), &probe) != nil {
		return dtProcessedStateJSON{}, false, false
	}
	if probe.Order == nil && probe.Prios == nil && probe.IDs == nil {
		return dtProcessedStateJSON{}, false, false
	}
	st := dtProcessedStateJSON{Prios: map[string]int{}}
	isCompact := probe.IDs != nil && probe.Order == nil && probe.Prios == nil
	if probe.IDs != nil {
		var pSlice []int
		if probe.P != nil {
			pSlice = *probe.P
		}
		for i, id := range *probe.IDs {
			if id == "" {
				continue
			}
			p := 0
			if i < len(pSlice) {
				p = pSlice[i]
			}
			if prev, exists := st.Prios[id]; !exists {
				st.Order = append(st.Order, id)
				st.Prios[id] = p
			} else if p > prev {
				st.Prios[id] = p
			}
		}
	}
	if probe.Order != nil {
		for _, id := range *probe.Order {
			if id == "" {
				continue
			}
			if _, exists := st.Prios[id]; !exists {
				st.Order = append(st.Order, id)
				st.Prios[id] = 0
			}
		}
	}
	if probe.Prios != nil {
		for id, p := range *probe.Prios {
			if id == "" {
				continue
			}
			if prev, exists := st.Prios[id]; !exists {
				st.Order = append(st.Order, id)
				st.Prios[id] = p
			} else if p > prev {
				st.Prios[id] = p
			}
		}
	}
	return st, true, isCompact
}

func marshalDTProcessedStateCompact(st dtProcessedStateJSON) ([]byte, error) {
	compact := dtProcessedStateCompactJSON{
		IDs: make([]string, 0, len(st.Order)),
	}
	hasNonZero := false
	prios := make([]int, 0, len(st.Order))
	seen := make(map[string]struct{}, len(st.Order))
	for _, id := range st.Order {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		p := st.Prios[id]
		if p != 0 {
			hasNonZero = true
		}
		compact.IDs = append(compact.IDs, id)
		prios = append(prios, p)
	}
	if hasNonZero {
		compact.P = prios
	}
	return json.Marshal(compact)
}

func coerceToDTProcessedState(raw string) dtProcessedStateJSON {
	if st, ok, _ := parseDTProcessedStateObj(raw); ok {
		return st
	}
	return coerceNonObjToDTProcessedState(raw)
}

func coerceNonObjToDTProcessedState(raw string) dtProcessedStateJSON {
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
	// Format 1: DingTalk worker dtPersistedProcessedState (legacy {"order":[...],"prios":{...}} or compact {"ids":[...],"p":[...]})
	// Parse each side ONCE and reuse the parsed structs (2 unmarshals total instead of 8).
	cur, curIsObj, curIsCompact := parseDTProcessedStateObj(curTrim)
	rem, remIsObj, remIsCompact := parseDTProcessedStateObj(remTrim)
	if curIsObj || remIsObj {
		if !curIsObj {
			cur = coerceNonObjToDTProcessedState(curTrim)
		}
		if !remIsObj {
			rem = coerceNonObjToDTProcessedState(remTrim)
		}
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
		const maxPersisted = 1000
		if len(cur.Order) > maxPersisted {
			evict := cur.Order[:len(cur.Order)-maxPersisted]
			cur.Order = append([]string(nil), cur.Order[len(cur.Order)-maxPersisted:]...)
			for _, oldID := range evict {
				delete(cur.Prios, oldID)
			}
			changed = true
		}
		if !changed {
			return curVal, false
		}
		if curIsCompact && remIsCompact {
			if b, err := marshalDTProcessedStateCompact(cur); err == nil {
				return string(b), true
			}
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

func loadCachedAppSettingsMapTx(ctx context.Context, tx *sql.Tx, cache *remoteChunkCache) map[string]json.RawMessage {
	if cache != nil && cache.appSettings != nil && cache.appSettings.loaded {
		return cache.appSettings.rawMap
	}
	var raw string
	_ = tx.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&raw)
	m := map[string]json.RawMessage{}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	if cache != nil {
		if cache.appSettings == nil {
			cache.appSettings = &cachedAppSettings{}
		}
		cache.appSettings.loaded = true
		cache.appSettings.rawMap = m
	}
	return m
}

func (s *Store) applyRemoteSettingOpTx(ctx context.Context, tx *sql.Tx, op domain.SyncOp, hlcNewer bool, cache *remoteChunkCache) (settingsDirty bool, unknownField bool, changed bool, err error) {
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
			m := loadCachedAppSettingsMapTx(ctx, tx, cache)
			var raw string
			if len(m) > 0 {
				if mb, mErr := json.Marshal(m); mErr == nil {
					raw = string(mb)
				}
			}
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
			if cache != nil && cache.appSettings != nil {
				updatedMap := map[string]json.RawMessage{}
				if json.Unmarshal(b, &updatedMap) == nil {
					cache.appSettings.rawMap = updatedMap
					cache.appSettings.dirty = true
					cache.appSettings.lastNowStr = nowStr
					return true, false, true, nil
				}
			}
			_, err = tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES('app_settings', ?, ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, string(b), nowStr)
			return err == nil, false, err == nil, err
		}

		if aliasHostID, isAlias := parseSyncMemberAliasField(op.Field); isAlias {
			var aliasVal string
			trimmedJSON := strings.TrimSpace(op.ValueJSON)
			if trimmedJSON != "" && trimmedJSON != "null" {
				if uErr := json.Unmarshal([]byte(trimmedJSON), &aliasVal); uErr != nil {
					return false, false, false, uErr
				}
			}
			aliasVal = normalizeSyncMemberAlias(aliasVal)

			m := loadCachedAppSettingsMapTx(ctx, tx, cache)
			aliases := map[string]string{}
			if prevRaw, ok := m["syncMemberAliases"]; ok && len(prevRaw) > 0 && strings.TrimSpace(string(prevRaw)) != "null" {
				_ = json.Unmarshal(prevRaw, &aliases)
			}
			if aliases == nil {
				aliases = map[string]string{}
			}
			for k := range aliases {
				if strings.EqualFold(strings.TrimSpace(k), aliasHostID) {
					delete(aliases, k)
				}
			}
			if aliasVal != "" {
				aliases[aliasHostID] = aliasVal
			}
			if len(aliases) == 0 {
				delete(m, "syncMemberAliases")
			} else {
				b, mErr := json.Marshal(aliases)
				if mErr != nil {
					return false, false, false, mErr
				}
				m["syncMemberAliases"] = b
			}
			if cache != nil && cache.appSettings != nil {
				cache.appSettings.rawMap = m
				cache.appSettings.dirty = true
				cache.appSettings.lastNowStr = nowStr
				return true, false, true, nil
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

		if op.Field == syncPreferredExecHostField {
			var prefHostID string
			trimmedJSON := strings.TrimSpace(op.ValueJSON)
			if op.OpKind != "delete" && trimmedJSON != "" && trimmedJSON != "null" {
				if uErr := json.Unmarshal([]byte(trimmedJSON), &prefHostID); uErr != nil {
					return false, false, false, uErr
				}
			}
			prefHostID = strings.TrimSpace(prefHostID)

			m := loadCachedAppSettingsMapTx(ctx, tx, cache)
			if prefHostID == "" {
				delete(m, "syncPreferredExecHostId")
			} else {
				b, mErr := json.Marshal(prefHostID)
				if mErr != nil {
					return false, false, false, mErr
				}
				m["syncPreferredExecHostId"] = b
			}
			if cache != nil && cache.appSettings != nil {
				cache.appSettings.rawMap = m
				cache.appSettings.dirty = true
				cache.appSettings.lastNowStr = nowStr
				return true, false, true, nil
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

		if op.Field == syncExecModeField {
			var execMode string
			trimmedJSON := strings.TrimSpace(op.ValueJSON)
			if op.OpKind != "delete" && trimmedJSON != "" && trimmedJSON != "null" {
				if uErr := json.Unmarshal([]byte(trimmedJSON), &execMode); uErr != nil {
					return false, false, false, uErr
				}
			}
			execMode = normalizePersistedSyncExecMode(execMode)

			m := loadCachedAppSettingsMapTx(ctx, tx, cache)
			if execMode == "" {
				delete(m, "syncExecMode")
			} else {
				b, mErr := json.Marshal(execMode)
				if mErr != nil {
					return false, false, false, mErr
				}
				m["syncExecMode"] = b
			}
			if cache != nil && cache.appSettings != nil {
				cache.appSettings.rawMap = m
				cache.appSettings.dirty = true
				cache.appSettings.lastNowStr = nowStr
				return true, false, true, nil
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

		if op.Field == syncExecHostOrderField {
			var hostOrder []string
			trimmedJSON := strings.TrimSpace(op.ValueJSON)
			if op.OpKind != "delete" && trimmedJSON != "" && trimmedJSON != "null" {
				if uErr := json.Unmarshal([]byte(trimmedJSON), &hostOrder); uErr != nil {
					return false, false, false, uErr
				}
			}
			hostOrder = normalizeSyncExecHostOrder(hostOrder)

			m := loadCachedAppSettingsMapTx(ctx, tx, cache)
			if len(hostOrder) == 0 {
				delete(m, "syncExecHostOrder")
			} else {
				b, mErr := json.Marshal(hostOrder)
				if mErr != nil {
					return false, false, false, mErr
				}
				m["syncExecHostOrder"] = b
			}
			if cache != nil && cache.appSettings != nil {
				cache.appSettings.rawMap = m
				cache.appSettings.dirty = true
				cache.appSettings.lastNowStr = nowStr
				return true, false, true, nil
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

		if !sharedAppSettingsKeySet[op.Field] {
			return false, true, false, nil
		}
		m := loadCachedAppSettingsMapTx(ctx, tx, cache)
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
		} else if op.Field == "dingTalkAgentStation" || op.Field == "polishAgentStation" {
			// Preserve host-local station override when explicitly set locally so workstation
			// CLI station preferences never clobber laptops.
			var localVal string
			if prevRaw, ok := m[op.Field]; ok {
				_ = json.Unmarshal(prevRaw, &localVal)
			}
			if strings.TrimSpace(localVal) != "" {
				return false, false, false, nil
			}
			if strings.TrimSpace(op.ValueJSON) == "null" {
				delete(m, op.Field)
			} else {
				m[op.Field] = json.RawMessage(op.ValueJSON)
			}
		} else if op.Field == "codeReview" {
			// Preserve host-local execution overrides (station, subAgent, maxConcurrency) when set locally.
			var localCR map[string]json.RawMessage
			if prevRaw, ok := m["codeReview"]; ok {
				_ = json.Unmarshal(prevRaw, &localCR)
			}
			if strings.TrimSpace(op.ValueJSON) == "null" {
				if len(localCR) > 0 {
					kept := map[string]json.RawMessage{}
					var st, sa string
					var mc int
					if raw, ok := localCR["station"]; ok && json.Unmarshal(raw, &st) == nil && strings.TrimSpace(st) != "" {
						kept["station"] = raw
					}
					if raw, ok := localCR["subAgent"]; ok && json.Unmarshal(raw, &sa) == nil && strings.TrimSpace(sa) != "" {
						kept["subAgent"] = raw
					}
					if raw, ok := localCR["maxConcurrency"]; ok && json.Unmarshal(raw, &mc) == nil && mc > 0 {
						kept["maxConcurrency"] = raw
					}
					if len(kept) > 0 {
						if b, mErr := json.Marshal(kept); mErr == nil {
							m["codeReview"] = b
						}
					} else {
						delete(m, op.Field)
					}
				} else {
					delete(m, op.Field)
				}
			} else {
				var incomingCR map[string]json.RawMessage
				if json.Unmarshal([]byte(op.ValueJSON), &incomingCR) == nil && incomingCR != nil {
					if len(localCR) > 0 {
						var st, sa string
						var mc int
						if raw, ok := localCR["station"]; ok && json.Unmarshal(raw, &st) == nil && strings.TrimSpace(st) != "" {
							incomingCR["station"] = raw
						}
						if raw, ok := localCR["subAgent"]; ok && json.Unmarshal(raw, &sa) == nil && strings.TrimSpace(sa) != "" {
							incomingCR["subAgent"] = raw
						}
						if raw, ok := localCR["maxConcurrency"]; ok && json.Unmarshal(raw, &mc) == nil && mc > 0 {
							incomingCR["maxConcurrency"] = raw
						}
					}
					if b, mErr := json.Marshal(incomingCR); mErr == nil {
						m["codeReview"] = b
					}
				} else {
					m[op.Field] = json.RawMessage(op.ValueJSON)
				}
			}
		} else if strings.TrimSpace(op.ValueJSON) == "null" {
			delete(m, op.Field)
		} else {
			m[op.Field] = json.RawMessage(op.ValueJSON)
		}
		if cache != nil && cache.appSettings != nil {
			cache.appSettings.rawMap = m
			cache.appSettings.dirty = true
			cache.appSettings.lastNowStr = nowStr
			return true, false, true, nil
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

func newHistoricalHLCAllocator(hostID string) func(ts time.Time) func() string {
	msCounters := make(map[int64]uint16, 64)
	return func(ts time.Time) func() string {
		baseMs := int64(0)
		if !ts.IsZero() {
			baseMs = ts.UTC().UnixMilli()
			if baseMs < 0 {
				baseMs = 0
			}
		}
		curMs := baseMs
		return func() string {
			for {
				c := msCounters[curMs]
				if c < 0xFFFF {
					c++
					msCounters[curMs] = c
					return FormatHistoricalHLC(time.UnixMilli(curMs).UTC(), c, hostID)
				}
				curMs++
			}
		}
	}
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

	selfHostName := ""
	if cfg, cfgErr := s.LoadSettings(ctx); cfgErr == nil && cfg.Connect != nil && strings.TrimSpace(cfg.Connect.HostName) != "" {
		selfHostName = strings.TrimSpace(cfg.Connect.HostName)
	}
	if selfHostName == "" {
		if hn, hnErr := os.Hostname(); hnErr == nil && strings.TrimSpace(hn) != "" {
			selfHostName = strings.TrimSpace(hn)
		}
	}
	if selfHostName == "" {
		selfHostName = hostID
	}

	tx, err := s.rdb().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var out []domain.SyncOp
	nextHistorical := newHistoricalHLCAllocator(hostID)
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

	tasksWithScreen := make(map[string]bool)
	if scrRows, scrErr := tx.QueryContext(ctx, `SELECT task_id FROM task_screens WHERE TRIM(screen) != ''`); scrErr == nil {
		for scrRows.Next() {
			var tid string
			if scrRows.Scan(&tid) == nil && tid != "" {
				tasksWithScreen[tid] = true
			}
		}
		_ = scrRows.Close()
	}
	tasksWithRuntimeSession := make(map[string]bool)
	if rtRows, rtErr := tx.QueryContext(ctx, `SELECT task_id FROM task_local_runtime WHERE TRIM(session_id) != ''`); rtErr == nil {
		for rtRows.Next() {
			var tid string
			if rtRows.Scan(&tid) == nil && tid != "" {
				tasksWithRuntimeSession[tid] = true
			}
		}
		_ = rtRows.Close()
	}

	for _, te := range tasks {
		exportTask := te.task
		if exportTask.StationID != "" && strings.TrimSpace(exportTask.OwnerHostID) == "" {
			switch exportTask.Status {
			case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusReview,
				domain.StatusPaused, domain.StatusDone, domain.StatusFailed:
				if tasksWithScreen[exportTask.ID] ||
					strings.TrimSpace(exportTask.SessionID) != "" ||
					strings.TrimSpace(exportTask.OrcaSessionID) != "" ||
					tasksWithRuntimeSession[exportTask.ID] {
					exportTask.OwnerHostID = hostID
					exportTask.OwnerHostName = selfHostName
				}
			}
		}
		ops := s.buildTaskFieldOps(ctx, tx, nil, exportTask, hostID, nextHistorical(te.ts), te.ts, true, taskSyncByID)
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
	exportedCPTasks := make(map[string]bool)
	cpRows, err := tx.QueryContext(ctx, `SELECT task_id, payload_json, created_at FROM task_checkpoints WHERE resolved = 0 ORDER BY created_at ASC`)
	if err == nil {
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
	// Also emit resolved active_checkpoint ops when sync_field_clocks tracks active_checkpoint
	// for a task that has no unresolved checkpoint, so peers with stale unresolved checkpoints clear them.
	var tasksNeedingResolvedCP []taskEntry
	for _, te := range tasks {
		if exportedCPTasks[te.task.ID] {
			continue
		}
		if recordedFieldHLC("task", te.syncKey, "active_checkpoint") == "" {
			continue
		}
		tasksNeedingResolvedCP = append(tasksNeedingResolvedCP, te)
	}
	if len(tasksNeedingResolvedCP) > 0 {
		resolvedCPByTask := make(map[string]string, len(tasksNeedingResolvedCP))
		if rcpRows, rcpErr := tx.QueryContext(ctx, `
SELECT task_id, payload_json
FROM (
	SELECT task_id, payload_json,
	       ROW_NUMBER() OVER (PARTITION BY task_id ORDER BY created_at DESC) AS rn
	FROM task_checkpoints
	WHERE resolved = 1
) WHERE rn = 1`); rcpErr == nil {
			for rcpRows.Next() {
				var tid, raw string
				if rcpRows.Scan(&tid, &raw) == nil && strings.TrimSpace(raw) != "" {
					resolvedCPByTask[tid] = raw
				}
			}
			_ = rcpRows.Close()
		}
		for _, te := range tasksNeedingResolvedCP {
			recHLC := recordedFieldHLC("task", te.syncKey, "active_checkpoint")
			cpTS := parseHLCTimeOrFallback(recHLC, te.ts)
			payload := checkpointSyncPayload{
				Resolved:   true,
				Resolution: "resolved",
				ResolvedAt: &cpTS,
			}
			if resolvedRaw := resolvedCPByTask[te.task.ID]; resolvedRaw != "" {
				var rcp domain.Checkpoint
				if json.Unmarshal([]byte(resolvedRaw), &rcp) == nil && strings.TrimSpace(rcp.ID) != "" {
					rcp.TaskID = te.syncKey
					payload.Checkpoint = &rcp
					if rcp.Resolution != "" {
						payload.Resolution = rcp.Resolution
					}
					if rcp.ResolvedAt != nil && !rcp.ResolvedAt.IsZero() {
						payload.ResolvedAt = rcp.ResolvedAt
					}
				}
			}
			out = append(out, domain.SyncOp{
				OpID:       s.nextOpID(recHLC, hostID),
				HLC:        recHLC,
				HostID:     hostID,
				EntityType: "task",
				EntityKey:  te.syncKey,
				Field:      "active_checkpoint",
				OpKind:     "set",
				ValueJSON:  marshalJSONString(payload),
				CreatedAt:  cpTS,
			})
		}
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
			item.DiffPreview = ""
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
			sess.RemoteRunning = false
			sess.NativeSessionID = ""
			sess.NativeEngine = ""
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
				if aliases := canonicalizeSyncMemberAliases(cfg.SyncMemberAliases); len(aliases) > 0 {
					aliasHostIDs := make([]string, 0, len(aliases))
					for hid := range aliases {
						aliasHostIDs = append(aliasHostIDs, hid)
					}
					sort.Strings(aliasHostIDs)
					for _, hid := range aliasHostIDs {
						field := syncMemberAliasFieldPrefix + hid
						opTS := ts
						hlc := recordedFieldHLC("setting", "app_settings", field)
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
							Field:      field,
							OpKind:     "set",
							ValueJSON:  marshalJSONString(aliases[hid]),
							CreatedAt:  opTS,
						})
					}
				}
				if prefHostID := strings.TrimSpace(cfg.SyncPreferredExecHostID); prefHostID != "" {
					opTS := ts
					hlc := recordedFieldHLC("setting", "app_settings", syncPreferredExecHostField)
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
						Field:      syncPreferredExecHostField,
						OpKind:     "set",
						ValueJSON:  marshalJSONString(prefHostID),
						CreatedAt:  opTS,
					})
				}
				if execMode := normalizePersistedSyncExecMode(cfg.SyncExecMode); execMode != "" {
					opTS := ts
					hlc := recordedFieldHLC("setting", "app_settings", syncExecModeField)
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
						Field:      syncExecModeField,
						OpKind:     "set",
						ValueJSON:  marshalJSONString(execMode),
						CreatedAt:  opTS,
					})
				}
				if execOrder := normalizeSyncExecHostOrder(cfg.SyncExecHostOrder); len(execOrder) > 0 {
					opTS := ts
					hlc := recordedFieldHLC("setting", "app_settings", syncExecHostOrderField)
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
						Field:      syncExecHostOrderField,
						OpKind:     "set",
						ValueJSON:  marshalJSONString(execOrder),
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
	defer s.rollbackTx(tx)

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
	return s.commitTxWith(tx, func() {
		s.InvalidateTaskCache()
		s.invalidateCodeReviewsCache()
		s.invalidateAutomationsCache()
		s.invalidateChatSessionsCache()
		s.deletedExtTombstonesPlus1.Store(1) // known empty (0 rows)
	})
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

// extractChatMessageBlobSHA256s returns deduplicated, sorted, comma-joined normalized 64-hex
// SHA-256 blob hashes extracted from chat message attachments.
func extractChatMessageBlobSHA256s(attachments []domain.ChatAttachment) string {
	if len(attachments) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(attachments))
	hashes := make([]string, 0, len(attachments))
	for _, att := range attachments {
		norm := normalizeExplicitBlobHash(att.BlobSHA256)
		if !isHex64(norm) {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		hashes = append(hashes, norm)
	}
	if len(hashes) == 0 {
		return ""
	}
	sort.Strings(hashes)
	return strings.Join(hashes, ",")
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
		"contentsha256", "content_sha256", "deltablobsha256", "delta_blob_sha256",
		"screenblobsha256", "screen_blob_sha256", "stepsblobsha256", "steps_blob_sha256",
		"diffsblobsha256", "diffs_blob_sha256":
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
	attRows, err := s.rdb().QueryContext(ctx, `SELECT id, stored_path, blob_sha256 FROM task_attachments`)
	if err != nil {
		return nil, fmt.Errorf("store: list task_attachments blob hashes: %w", err)
	}
	for attRows.Next() {
		var id, storedPath, blobCol string
		if sErr := attRows.Scan(&id, &storedPath, &blobCol); sErr != nil {
			continue
		}
		if norm := normalizeExplicitBlobHash(blobCol); norm != "" {
			refs[norm] = true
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

	// 4. chat_messages (indexed blob_sha256s column; zero full-table LIKE scan, zero JSON unmarshal)
	chatRows, err := s.rdb().QueryContext(ctx, `SELECT blob_sha256s FROM chat_messages WHERE blob_sha256s != ''`)
	if err != nil {
		return nil, fmt.Errorf("store: list referenced chat message blobs: %w", err)
	}
	for chatRows.Next() {
		var blobCSV string
		if sErr := chatRows.Scan(&blobCSV); sErr != nil {
			_ = chatRows.Close()
			return nil, fmt.Errorf("store: scan referenced chat message blobs: %w", sErr)
		}
		for _, tok := range strings.Split(blobCSV, ",") {
			if norm := normalizeExplicitBlobHash(tok); isHex64(norm) {
				refs[norm] = true
			}
		}
	}
	_ = chatRows.Close()
	if err := chatRows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate referenced chat message blobs: %w", err)
	}

	// 5. chat_sessions (queuedMessages[].attachments[].blobSha256) — served directly from chatSessionCache
	// to avoid full-table SQLite LIKE '%blobSha256%' scans and JSON unmarshaling.
	if err := s.withChatSessionCache(ctx, func(st *chatSessionCacheState) {
		for i := range st.ordered {
			for j := range st.ordered[i].QueuedMessages {
				for k := range st.ordered[i].QueuedMessages[j].Attachments {
					if norm := normalizeExplicitBlobHash(st.ordered[i].QueuedMessages[j].Attachments[k].BlobSHA256); norm != "" {
						refs[norm] = true
					}
				}
			}
		}
	}); err != nil {
		return nil, fmt.Errorf("store: list chat_sessions blob hashes: %w", err)
	}

	// 6. tasks (screenBlobSha256, stepsBlobSha256, sourceMedia[].blobSha256) — served directly from taskCache
	// to avoid full-table SQLite LIKE '%blobSha256%' scans and JSON unmarshaling.
	if err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		for _, t := range st.byID {
			if norm := normalizeExplicitBlobHash(t.ScreenBlobSHA256); norm != "" {
				refs[norm] = true
			}
			if norm := normalizeExplicitBlobHash(t.StepsBlobSHA256); norm != "" {
				refs[norm] = true
			}
			if norm := normalizeExplicitBlobHash(t.DiffsBlobSHA256); norm != "" {
				refs[norm] = true
			}
			for _, sm := range t.SourceMedia {
				if norm := normalizeExplicitBlobHash(sm.BlobSHA256); norm != "" {
					refs[norm] = true
				}
			}
		}
	}); err != nil {
		return nil, fmt.Errorf("store: list tasks blob hashes: %w", err)
	}

	return refs, nil
}
