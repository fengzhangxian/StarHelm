package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"starhelm/internal/domain"

	_ "modernc.org/sqlite"
)

// Store provides transactional SQLite persistence for StarHelm tasks, steps, checkpoints, attachments & settings.
type Store struct {
	db              *sql.DB
	readDB          *sql.DB
	rootDir         string
	commitOrderMu   sync.Mutex // strict lock order: s.db (max 1 conn) -> commitOrderMu -> *CacheMu
	settingsMu      sync.Mutex
	settingsCacheMu sync.RWMutex
	settingsCached  bool
	settingsHasRow  bool
	settingsRaw     string
	settingsDecoded domain.AppSettings
	taskCacheMu     sync.RWMutex
	taskCacheGen    atomic.Uint64
	taskCache       taskCacheState
	crCacheMu       sync.RWMutex
	crCacheGen      atomic.Uint64
	crCache         codeReviewCacheState
	autoCacheMu     sync.RWMutex
	autoCacheGen    atomic.Uint64
	autoCache       automationCacheState
	chatCacheMu     sync.RWMutex
	chatCacheGen    atomic.Uint64
	chatCache       chatSessionCacheState
	peerCacheMu     sync.RWMutex
	peerCacheGen    atomic.Uint64
	peerCache       pairedDeviceCacheState
	syncMu          sync.RWMutex
	syncHostID      string
	syncNextHLC     func() string
	syncWriteNotify func()
	syncSeq         atomic.Uint64
	mutationSeq     atomic.Uint64
	syncOpsSeq      atomic.Uint64
	syncCreds       bool
	syncPendingTxs  map[*sql.Tx]bool
	// deletedExtTombstonesPlus1 caches COUNT(*) of deleted_task_tombstones:
	// 0 = unknown/uninitialized, 1 = known empty (0 rows), >1 = count + 1.
	deletedExtTombstonesPlus1 atomic.Int64
}

// MutationSeq returns a monotonic counter bumped on every local or synced store write.
func (s *Store) MutationSeq() uint64 {
	if s == nil {
		return 0
	}
	return s.mutationSeq.Load()
}

// SyncOpsSeq returns a monotonic counter bumped when sync_ops upload/prune state changes
// without bumping MutationSeq (preventing unnecessary dashboard/DingTalk cache invalidations).
func (s *Store) SyncOpsSeq() uint64 {
	if s == nil {
		return 0
	}
	return s.syncOpsSeq.Load()
}

// AutomationCacheGen returns a monotonic counter bumped whenever the automations table is mutated.
func (s *Store) AutomationCacheGen() uint64 {
	if s == nil {
		return 0
	}
	return s.autoCacheGen.Load()
}

func (s *Store) bumpMutation() {
	if s != nil {
		s.mutationSeq.Add(1)
	}
}

func (s *Store) rdb() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// Open initializes (or opens) the SQLite database under rootDir with WAL mode, separate single-writer
// and concurrent read-only connection pools, and schema migrations.
func Open(rootDir string) (*Store, error) {
	if rootDir == "" {
		return nil, errors.New("store: rootDir is required")
	}
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("store: mkdir %s: %w", rootDir, err)
	}
	dbPath := filepath.Join(rootDir, "starhelm.sqlite")
	uriPath := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := &url.URL{Scheme: "file", Path: uriPath}
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", "cache_size(-16000)")
	q.Add("_pragma", "wal_autocheckpoint(1000)")
	q.Add("_pragma", "journal_size_limit(8388608)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1) // SQLite single-writer discipline avoids SQLITE_BUSY under concurrent goroutines
	db.SetMaxIdleConns(1)

	s := &Store{db: db, rootDir: rootDir}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}

	// Open a dedicated concurrent read-only pool leveraging WAL snapshot isolation so UI Snapshot / AttachPTY
	// reads never stall behind write transactions.
	ru := &url.URL{Scheme: "file", Path: uriPath}
	rq := url.Values{}
	rq.Add("_pragma", "query_only(ON)")
	rq.Add("_pragma", "busy_timeout(5000)")
	rq.Add("_pragma", "temp_store(MEMORY)")
	rq.Add("_pragma", "cache_size(-4000)")
	ru.RawQuery = rq.Encode()
	readDB, rErr := sql.Open("sqlite", ru.String())
	if rErr == nil {
		readDB.SetMaxOpenConns(6)
		readDB.SetMaxIdleConns(2)
		readDB.SetConnMaxIdleTime(2 * time.Minute)
		s.readDB = readDB
	}
	return s, nil
}

func (s *Store) RootDir() string { return s.rootDir }

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	var errR, errW error
	if s.readDB != nil {
		errR = s.readDB.Close()
	}
	if s.db != nil {
		_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		_, _ = s.db.Exec("PRAGMA optimize")
		errW = s.db.Close()
	}
	return errors.Join(errR, errW)
}

// CheckpointAndReclaim truncates the SQLite WAL file and runs PRAGMA optimize when
// freelist pages exceed threshold after bulk pruning.
func (s *Store) CheckpointAndReclaim(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	var freelistCount int64
	if err := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freelistCount); err == nil && freelistCount > 512 {
		_, _ = s.db.ExecContext(ctx, `PRAGMA optimize`)
	}
	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	// Detect existing pre-sync database (tasks table already exists without sync_key column)
	// and execute a consistent SQLite hot backup via VACUUM INTO before any DDL changes.
	if s.hasTable(ctx, "tasks") && !s.hasColumn(ctx, "tasks", "sync_key") {
		if _, err := s.createPreSyncMigrationBackup(ctx); err != nil {
			return err
		}
	}
	const ddl = `
CREATE TABLE IF NOT EXISTS kv_settings (
	key TEXT PRIMARY KEY,
	value_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	source TEXT NOT NULL,
	external_id TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	status TEXT NOT NULL,
	queue_order INTEGER NOT NULL DEFAULT 0,
	writeback_status TEXT NOT NULL DEFAULT 'none',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(source, external_id)
);
CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status, queue_order);
CREATE INDEX IF NOT EXISTS idx_tasks_list_order ON tasks(queue_order ASC, updated_at DESC, id ASC);
CREATE INDEX IF NOT EXISTS idx_tasks_status_upd ON tasks(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_tasks_pending_wb ON tasks(writeback_status) WHERE status = 'done' AND writeback_status IN ('pending', 'failed');

CREATE TABLE IF NOT EXISTS task_steps (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	ts TEXT NOT NULL,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	diff TEXT NOT NULL DEFAULT '',
	raw TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_steps_task ON task_steps(task_id, id);

CREATE TABLE IF NOT EXISTS task_checkpoints (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	resolved INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_cp_task ON task_checkpoints(task_id, resolved, created_at);
CREATE INDEX IF NOT EXISTS idx_cp_unresolved ON task_checkpoints(created_at) WHERE resolved = 0;

CREATE TABLE IF NOT EXISTS task_attachments (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	name TEXT NOT NULL,
	stored_path TEXT NOT NULL,
	size_bytes INTEGER NOT NULL,
	mime_type TEXT NOT NULL DEFAULT '',
	delivered INTEGER NOT NULL DEFAULT 0,
	blob_sha256 TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_att_task ON task_attachments(task_id, created_at);

CREATE TABLE IF NOT EXISTS writeback_ledger (
	idempotency_key TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	source TEXT NOT NULL,
	external_id TEXT NOT NULL,
	content TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_writeback_task ON writeback_ledger(task_id);
CREATE INDEX IF NOT EXISTS idx_writeback_created_at ON writeback_ledger(created_at);

CREATE TABLE IF NOT EXISTS task_screens (
	task_id TEXT PRIMARY KEY,
	screen TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	FOREIGN KEY(task_id) REFERENCES tasks(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_steps_task_desc ON task_steps(task_id, id DESC);

CREATE TABLE IF NOT EXISTS automations (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	next_run_at TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_automations_enabled ON automations(enabled, next_run_at);

CREATE TABLE IF NOT EXISTS automation_runs (
	id TEXT PRIMARY KEY,
	automation_id TEXT NOT NULL,
	task_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	started_at TEXT NOT NULL,
	payload_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_automation_runs_auto ON automation_runs(automation_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_automation_runs_task ON automation_runs(task_id);
CREATE INDEX IF NOT EXISTS idx_automation_runs_started ON automation_runs(started_at DESC);

CREATE TABLE IF NOT EXISTS deleted_task_tombstones (
	source TEXT NOT NULL,
	external_id TEXT NOT NULL,
	deleted_at TEXT NOT NULL,
	PRIMARY KEY(source, external_id)
);

CREATE TABLE IF NOT EXISTS code_review_items (
	id TEXT PRIMARY KEY,
	repo_key TEXT NOT NULL,
	local_id TEXT NOT NULL,
	status TEXT NOT NULL,
	mr_updated_at TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	payload_json TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_code_reviews_mr ON code_review_items(repo_key, local_id);
CREATE INDEX IF NOT EXISTS idx_code_reviews_status_upd ON code_review_items(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_code_reviews_upd ON code_review_items(updated_at DESC);

CREATE TABLE IF NOT EXISTS connect_host_identity (
	id TEXT PRIMARY KEY,
	host_id TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS connect_paired_devices (
	id TEXT PRIMARY KEY,
	device_pub_key TEXT NOT NULL UNIQUE,
	fingerprint TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS chat_sessions (
	id TEXT PRIMARY KEY,
	pinned INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	payload_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chat_sessions_order ON chat_sessions(pinned DESC, updated_at DESC);

CREATE TABLE IF NOT EXISTS chat_messages (
	id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL,
	created_at TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	blob_sha256s TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_chat_messages_session ON chat_messages(session_id, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_chat_messages_created ON chat_messages(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_connect_devices_upd ON connect_paired_devices(updated_at DESC);
`
	_, err := s.db.ExecContext(ctx, ddl)
	if err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	if err := s.migrateSyncSchema(ctx); err != nil {
		return err
	}
	if err := s.migrateChatMessageBlobs(ctx); err != nil {
		return err
	}
	if err := s.migrateTaskLogsFTS5(ctx); err != nil {
		return err
	}
	s.migrateDingTalkFastDefaults(ctx)
	s.migrateRichPushDefault(ctx)
	return nil
}

// migrateChatMessageBlobs ensures chat_messages.blob_sha256s exists, executes a one-time backfill
// for legacy rows carrying attachment blob hashes (guarded by a kv_settings flag so subsequent
// startups stay instant), and creates the partial index used by ListReferencedBlobHashes.
func (s *Store) migrateChatMessageBlobs(ctx context.Context) error {
	if !s.hasColumn(ctx, "chat_messages", "blob_sha256s") {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE chat_messages ADD COLUMN blob_sha256s TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("store: add blob_sha256s to chat_messages: %w", err)
		}
	}

	const flagKey = "chat_messages_blob_sha256s_v1"
	var done string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = ?`, flagKey).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: check %s: %w", flagKey, err)
	}
	if strings.TrimSpace(done) == "" {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: begin chat_messages blob_sha256s backfill: %w", err)
		}
		defer s.rollbackTx(tx)

		rows, err := tx.QueryContext(ctx, `SELECT id, payload_json FROM chat_messages WHERE blob_sha256s = '' AND payload_json LIKE '%blobSha256%'`)
		if err != nil {
			return fmt.Errorf("store: query legacy chat_messages blobs: %w", err)
		}
		type backfillRow struct {
			id    string
			blobs string
		}
		var updates []backfillRow
		for rows.Next() {
			var id, payloadJSON string
			if scanErr := rows.Scan(&id, &payloadJSON); scanErr != nil {
				_ = rows.Close()
				return fmt.Errorf("store: scan legacy chat_messages blobs: %w", scanErr)
			}
			var msg domain.ChatMessage
			if json.Unmarshal([]byte(payloadJSON), &msg) != nil {
				continue
			}
			if blobs := extractChatMessageBlobSHA256s(msg.Attachments); blobs != "" {
				updates = append(updates, backfillRow{id: id, blobs: blobs})
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: iterate legacy chat_messages blobs: %w", err)
		}
		_ = rows.Close()

		if len(updates) > 0 {
			stmt, err := tx.PrepareContext(ctx, `UPDATE chat_messages SET blob_sha256s = ? WHERE id = ?`)
			if err != nil {
				return fmt.Errorf("store: prepare chat_messages blob_sha256s backfill: %w", err)
			}
			for _, u := range updates {
				if _, err := stmt.ExecContext(ctx, u.blobs, u.id); err != nil {
					_ = stmt.Close()
					return fmt.Errorf("store: update chat_messages blob_sha256s %s: %w", u.id, err)
				}
			}
			_ = stmt.Close()
		}

		if _, err := tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES(?, '"1"', ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, flagKey, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return fmt.Errorf("store: mark %s: %w", flagKey, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit chat_messages blob_sha256s backfill: %w", err)
		}
	}

	if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_chat_messages_blobs ON chat_messages(id) WHERE blob_sha256s != ''`); err != nil {
		return fmt.Errorf("store: create idx_chat_messages_blobs: %w", err)
	}
	return nil
}

// migrateTaskLogsFTS5 creates external-content trigram FTS5 virtual tables and maintenance triggers
// for task_steps and task_screens (including a BEFORE DELETE trigger on tasks so ON DELETE CASCADE
// always fires child FTS5 delete triggers), and performs a one-time idempotent rebuild.
func (s *Store) migrateTaskLogsFTS5(ctx context.Context) error {
	const ftsDDL = `
CREATE VIRTUAL TABLE IF NOT EXISTS task_steps_fts USING fts5(
	title,
	raw,
	diff,
	content='task_steps',
	content_rowid='id',
	tokenize='trigram'
);

CREATE TRIGGER IF NOT EXISTS task_steps_fts_ai AFTER INSERT ON task_steps BEGIN
	INSERT INTO task_steps_fts(rowid, title, raw, diff) VALUES (new.id, new.title, new.raw, new.diff);
END;

CREATE TRIGGER IF NOT EXISTS task_steps_fts_ad AFTER DELETE ON task_steps BEGIN
	INSERT INTO task_steps_fts(task_steps_fts, rowid, title, raw, diff) VALUES ('delete', old.id, old.title, old.raw, old.diff);
END;

CREATE TRIGGER IF NOT EXISTS task_steps_fts_au AFTER UPDATE ON task_steps BEGIN
	INSERT INTO task_steps_fts(task_steps_fts, rowid, title, raw, diff) VALUES ('delete', old.id, old.title, old.raw, old.diff);
	INSERT INTO task_steps_fts(rowid, title, raw, diff) VALUES (new.id, new.title, new.raw, new.diff);
END;

CREATE TRIGGER IF NOT EXISTS tasks_fts_bd BEFORE DELETE ON tasks BEGIN
	DELETE FROM task_steps WHERE task_id = old.id;
	DELETE FROM task_screens WHERE task_id = old.id;
END;
`
	if _, err := s.db.ExecContext(ctx, ftsDDL); err != nil {
		return fmt.Errorf("store: migrate task logs fts5: %w", err)
	}

	// Wave-16 / Wave-28 / Wave-29: Use a regular content-owning FTS5 table for task_screens_fts with an
	// unindexed task_id column, a tiny PK-indexed sidecar map (task_screens_fts_map) for O(1) FTS5 rowid
	// lookups/deletes, and AI + AD triggers ONLY (explicitly dropping task_screens_fts_au).
	// Keying by task_id via task_screens_fts_map (referencing FTS5's explicit INTEGER PRIMARY KEY
	// task_screens_fts_content.id, which SQLite guarantees is never renumbered by VACUUM / VACUUM INTO)
	// makes task_screens_fts 100% immune to VACUUM rowid shifts while avoiding full FTS5 table scans and
	// live-streaming trigram write amplification.
	var screensV4 string
	v4Err := s.db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'fts5_task_screens_v4'`).Scan(&screensV4)
	if v4Err != nil && !errors.Is(v4Err, sql.ErrNoRows) {
		return fmt.Errorf("store: check fts5_task_screens_v4: %w", v4Err)
	}
	needsV4 := strings.TrimSpace(screensV4) == ""
	if !needsV4 {
		var ftsSQL string
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT sql FROM sqlite_master WHERE type='table' AND name='task_screens_fts'), '')`).Scan(&ftsSQL); err != nil {
			return fmt.Errorf("store: inspect task_screens_fts schema: %w", err)
		}
		var mapCount int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='task_screens_fts_map'`).Scan(&mapCount); err != nil {
			return fmt.Errorf("store: inspect task_screens_fts_map schema: %w", err)
		}
		if !strings.Contains(strings.ToLower(ftsSQL), "task_id") || mapCount == 0 {
			needsV4 = true
		}
	}
	if needsV4 {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: begin fts5_task_screens_v4: %w", err)
		}
		defer s.rollbackTx(tx)
		const screensV4DDL = `
DROP TRIGGER IF EXISTS task_screens_fts_ai;
DROP TRIGGER IF EXISTS task_screens_fts_ad;
DROP TRIGGER IF EXISTS task_screens_fts_au;
DROP TABLE IF EXISTS task_screens_fts_map;
DROP TABLE IF EXISTS task_screens_fts;

CREATE VIRTUAL TABLE task_screens_fts USING fts5(
	task_id UNINDEXED,
	screen,
	tokenize='trigram'
);

CREATE TABLE IF NOT EXISTS task_screens_fts_map (
	task_id TEXT PRIMARY KEY,
	fts_rowid INTEGER NOT NULL
);

CREATE TRIGGER task_screens_fts_ai AFTER INSERT ON task_screens BEGIN
	DELETE FROM task_screens_fts WHERE rowid = (SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = new.task_id);
	DELETE FROM task_screens_fts_map WHERE task_id = new.task_id;
	INSERT INTO task_screens_fts(task_id, screen)
	SELECT new.task_id, new.screen WHERE new.screen != '';
	INSERT OR REPLACE INTO task_screens_fts_map(task_id, fts_rowid)
	SELECT new.task_id, last_insert_rowid() WHERE new.screen != '';
END;

CREATE TRIGGER task_screens_fts_ad AFTER DELETE ON task_screens BEGIN
	DELETE FROM task_screens_fts WHERE rowid = (SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = old.task_id);
	DELETE FROM task_screens_fts_map WHERE task_id = old.task_id;
END;
`
		if _, err := tx.ExecContext(ctx, screensV4DDL); err != nil {
			return fmt.Errorf("store: migrate task_screens_fts v4: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO task_screens_fts(task_id, screen)
SELECT task_id, screen FROM task_screens WHERE screen != ''
`); err != nil {
			return fmt.Errorf("store: populate task_screens_fts v4: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO task_screens_fts_map(task_id, fts_rowid)
SELECT task_id, rowid FROM task_screens_fts
`); err != nil {
			return fmt.Errorf("store: populate task_screens_fts_map v4: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES('fts5_task_screens_v4', '"1"', ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return fmt.Errorf("store: mark fts5_task_screens_v4: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit fts5_task_screens_v4: %w", err)
		}
	} else {
		const ensureScreenFTSDDL = `
DROP TRIGGER IF EXISTS task_screens_fts_au;
CREATE TABLE IF NOT EXISTS task_screens_fts_map (
	task_id TEXT PRIMARY KEY,
	fts_rowid INTEGER NOT NULL
);
CREATE TRIGGER IF NOT EXISTS task_screens_fts_ai AFTER INSERT ON task_screens BEGIN
	DELETE FROM task_screens_fts WHERE rowid = (SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = new.task_id);
	DELETE FROM task_screens_fts_map WHERE task_id = new.task_id;
	INSERT INTO task_screens_fts(task_id, screen)
	SELECT new.task_id, new.screen WHERE new.screen != '';
	INSERT OR REPLACE INTO task_screens_fts_map(task_id, fts_rowid)
	SELECT new.task_id, last_insert_rowid() WHERE new.screen != '';
END;
CREATE TRIGGER IF NOT EXISTS task_screens_fts_ad AFTER DELETE ON task_screens BEGIN
	DELETE FROM task_screens_fts WHERE rowid = (SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = old.task_id);
	DELETE FROM task_screens_fts_map WHERE task_id = old.task_id;
END;
`
		if _, err := s.db.ExecContext(ctx, ensureScreenFTSDDL); err != nil {
			return fmt.Errorf("store: ensure task_screens_fts triggers: %w", err)
		}
	}

	var done string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'fts5_task_logs_v1'`).Scan(&done)
	if err == nil && strings.TrimSpace(done) != "" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: check fts5_task_logs_v1: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin fts5 rebuild: %w", err)
	}
	defer s.rollbackTx(tx)
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_steps_fts(task_steps_fts) VALUES('rebuild')`); err != nil {
		return fmt.Errorf("store: rebuild task_steps_fts: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES('fts5_task_logs_v1', '"1"', ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("store: mark fts5_task_logs_v1: %w", err)
	}
	return tx.Commit()
}

// migrateRichPushDefault runs once for existing installations so previously persisted default
// `connect.privacyPushMode: true` switches to rich scenario notifications (showing task title & details),
// while preserving any future explicit opt-in to privacy masking.
func (s *Store) migrateRichPushDefault(ctx context.Context) {
	const flagKey = "push_rich_content_v1"
	var flag string
	if err := s.db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = ?`, flagKey).Scan(&flag); err == nil && flag != "" {
		return
	}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&raw)
	if err == nil && strings.TrimSpace(raw) != "" {
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) == nil {
			if conn, ok := m["connect"].(map[string]any); ok {
				if pm, hasPM := conn["privacyPushMode"].(bool); hasPM && pm {
					conn["privacyPushMode"] = false
					if updated, mErr := json.Marshal(m); mErr == nil {
						_, _ = s.db.ExecContext(ctx, `UPDATE kv_settings SET value_json = ? WHERE key = 'app_settings'`, string(updated))
					}
				}
			}
		}
	}
	_, _ = s.db.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES(?, '1', ?)
ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at
`, flagKey, time.Now().UTC().Format(time.RFC3339Nano))
}

// migrateDingTalkFastDefaults performs a one-time upgrade for existing installations still on the old slow
// DingTalk timing defaults (10s / 30s / 15m) to the faster defaults (3s / 8s / 5m) while never touching
// customized user values or overriding future manual edits.
func (s *Store) migrateDingTalkFastDefaults(ctx context.Context) {
	const flagKey = "dingtalk_fast_defaults_v1"
	var flag string
	if err := s.db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = ?`, flagKey).Scan(&flag); err == nil && flag != "" {
		return
	}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&raw)
	if err == nil && strings.TrimSpace(raw) != "" {
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) == nil {
			numOf := func(k string) (int, bool) {
				v, ok := m[k]
				if !ok || v == nil {
					return 0, false
				}
				if f, ok := v.(float64); ok {
					return int(f), true
				}
				return 0, false
			}
			atMe, ok1 := numOf("dingTalkAtMeDebounceSec")
			msgDeb, ok2 := numOf("dingTalkMsgDebounceSec")
			fbMin, ok3 := numOf("dingTalkFallbackMin")
			if ok1 && ok2 && ok3 && atMe == 10 && msgDeb == 30 && fbMin == 15 {
				m["dingTalkAtMeDebounceSec"] = 3
				m["dingTalkMsgDebounceSec"] = 8
				m["dingTalkFallbackMin"] = 5
				if _, hasCatchup := m["dingTalkCatchupEnabled"]; !hasCatchup {
					m["dingTalkCatchupEnabled"] = true
				}
				if _, hasCatchup := m["dingTalkCatchupMaxHours"]; !hasCatchup {
					m["dingTalkCatchupMaxHours"] = 24
				}
				if _, hasUnit := m["dingTalkCatchupUnit"]; !hasUnit {
					m["dingTalkCatchupUnit"] = "hour"
				}
				if updated, mErr := json.Marshal(m); mErr == nil {
					_, _ = s.db.ExecContext(ctx, `UPDATE kv_settings SET value_json = ? WHERE key = 'app_settings'`, string(updated))
				}
			}
		}
	}
	_, _ = s.db.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES(?, '1', ?)
ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at
`, flagKey, time.Now().UTC().Format(time.RFC3339Nano))
}

func (s *Store) invalidateSettingsCache() {
	s.settingsCacheMu.Lock()
	s.settingsCached = false
	s.settingsHasRow = false
	s.settingsRaw = ""
	s.settingsDecoded = domain.AppSettings{}
	s.settingsCacheMu.Unlock()
}

func cloneStringSlice(in []string) []string {
	if in == nil {
		return nil
	}
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneIntSlice(in []int) []int {
	if in == nil {
		return nil
	}
	if len(in) == 0 {
		return []int{}
	}
	out := make([]int, len(in))
	copy(out, in)
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneAppSettings(src domain.AppSettings) domain.AppSettings {
	dst := src
	dst.DidaIncludeLists = cloneStringSlice(src.DidaIncludeLists)
	dst.ExcludedDidaLists = cloneStringSlice(src.ExcludedDidaLists)
	dst.DidaKinds = cloneStringSlice(src.DidaKinds)
	dst.DidaPriorities = cloneIntSlice(src.DidaPriorities)
	dst.DidaTags = cloneStringSlice(src.DidaTags)
	dst.DidaStatuses = cloneStringSlice(src.DidaStatuses)

	dst.IncludedYXProjects = cloneStringSlice(src.IncludedYXProjects)
	dst.YunxiaoCategories = cloneStringSlice(src.YunxiaoCategories)
	dst.YunxiaoPriorities = cloneStringSlice(src.YunxiaoPriorities)
	dst.YunxiaoSelectedStatuses = cloneStringSlice(src.YunxiaoSelectedStatuses)

	if src.SplitRoles != nil {
		if len(src.SplitRoles) == 0 {
			dst.SplitRoles = []domain.SplitRoleConfig{}
		} else {
			dst.SplitRoles = make([]domain.SplitRoleConfig, len(src.SplitRoles))
			copy(dst.SplitRoles, src.SplitRoles)
		}
	}
	if src.SplitMemberProfiles != nil {
		if len(src.SplitMemberProfiles) == 0 {
			dst.SplitMemberProfiles = []domain.SplitMemberProfile{}
		} else {
			dst.SplitMemberProfiles = make([]domain.SplitMemberProfile, len(src.SplitMemberProfiles))
			for i, p := range src.SplitMemberProfiles {
				p.Roles = cloneStringSlice(p.Roles)
				dst.SplitMemberProfiles[i] = p
			}
		}
	}
	if src.SplitRoleAssignees != nil {
		dst.SplitRoleAssignees = make(map[string]domain.SplitRoleAssignee, len(src.SplitRoleAssignees))
		for k, v := range src.SplitRoleAssignees {
			dst.SplitRoleAssignees[k] = v
		}
	}
	dst.SplitProjectRules = cloneStringMap(src.SplitProjectRules)

	dst.DingTalkActiveDays = cloneIntSlice(src.DingTalkActiveDays)
	dst.DingTalkWatchGroups = cloneStringSlice(src.DingTalkWatchGroups)
	dst.DingTalkIgnoreGroups = cloneStringSlice(src.DingTalkIgnoreGroups)
	dst.DingTalkIgnoreUsers = cloneStringSlice(src.DingTalkIgnoreUsers)
	dst.DingTalkIgnoreKeywords = cloneStringSlice(src.DingTalkIgnoreKeywords)
	dst.DingTalkSelfAliases = cloneStringSlice(src.DingTalkSelfAliases)

	if src.PromptTemplates != nil {
		if len(src.PromptTemplates) == 0 {
			dst.PromptTemplates = []domain.PromptTemplate{}
		} else {
			dst.PromptTemplates = make([]domain.PromptTemplate, len(src.PromptTemplates))
			copy(dst.PromptTemplates, src.PromptTemplates)
		}
	}
	if src.Repos != nil {
		if len(src.Repos) == 0 {
			dst.Repos = []domain.RepoEntry{}
		} else {
			dst.Repos = make([]domain.RepoEntry, len(src.Repos))
			copy(dst.Repos, src.Repos)
		}
	}
	if src.StationOverrides != nil {
		dst.StationOverrides = make(map[domain.StationID]domain.StationOverride, len(src.StationOverrides))
		for k, v := range src.StationOverrides {
			dst.StationOverrides[k] = v
		}
	}
	if src.CustomAgents != nil {
		if len(src.CustomAgents) == 0 {
			dst.CustomAgents = []domain.CustomAgentConfig{}
		} else {
			dst.CustomAgents = make([]domain.CustomAgentConfig, len(src.CustomAgents))
			for i, ca := range src.CustomAgents {
				if ca.Temperature != nil {
					tv := *ca.Temperature
					ca.Temperature = &tv
				}
				ca.EnabledTools = cloneStringSlice(ca.EnabledTools)
				ca.MCPServerIDs = cloneStringSlice(ca.MCPServerIDs)
				dst.CustomAgents[i] = ca
			}
		}
	}
	if src.MCPServers != nil {
		if len(src.MCPServers) == 0 {
			dst.MCPServers = []domain.MCPServerConfig{}
		} else {
			dst.MCPServers = make([]domain.MCPServerConfig, len(src.MCPServers))
			for i, srv := range src.MCPServers {
				srv.Args = cloneStringSlice(srv.Args)
				srv.Env = cloneStringMap(srv.Env)
				srv.Headers = cloneStringMap(srv.Headers)
				dst.MCPServers[i] = srv
			}
		}
	}
	if src.Features != nil {
		f := *src.Features
		dst.Features = &f
	}
	if src.CodeReview != nil {
		cr := *src.CodeReview
		cr.ProtectedBranches = cloneStringSlice(cr.ProtectedBranches)
		cr.SensitivePathKeywords = cloneStringSlice(cr.SensitivePathKeywords)
		cr.IncludeRepos = cloneStringSlice(cr.IncludeRepos)
		cr.ExcludeRepos = cloneStringSlice(cr.ExcludeRepos)
		cr.RepoRules = cloneStringMap(cr.RepoRules)
		dst.CodeReview = &cr
	}
	if src.Connect != nil {
		c := *src.Connect
		dst.Connect = &c
	}
	if src.Sync != nil {
		sy := *src.Sync
		dst.Sync = &sy
	}
	dst.SyncMemberAliases = cloneStringMap(src.SyncMemberAliases)
	dst.SyncPreferredExecHostID = strings.TrimSpace(src.SyncPreferredExecHostID)
	dst.SyncExecMode = normalizePersistedSyncExecMode(src.SyncExecMode)
	dst.SyncExecHostOrder = normalizeSyncExecHostOrder(src.SyncExecHostOrder)
	if src.DesktopWidget != nil {
		dw := *src.DesktopWidget
		dst.DesktopWidget = &dw
	}
	return dst
}

// LoadSettings returns persisted AppSettings merged with defaults (using in-memory decoded cache).
func (s *Store) LoadSettings(ctx context.Context) (domain.AppSettings, error) {
	s.settingsCacheMu.RLock()
	if s.settingsCached {
		cloned := cloneAppSettings(s.settingsDecoded)
		s.settingsCacheMu.RUnlock()
		return cloned, nil
	}
	s.settingsCacheMu.RUnlock()
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.loadSettingsLocked(ctx)
}

func (s *Store) loadSettingsLocked(ctx context.Context) (domain.AppSettings, error) {
	s.settingsCacheMu.RLock()
	if s.settingsCached {
		cloned := cloneAppSettings(s.settingsDecoded)
		s.settingsCacheMu.RUnlock()
		return cloned, nil
	}
	s.settingsCacheMu.RUnlock()

	var raw string
	err := s.rdb().QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		def := domain.DefaultSettings()
		s.settingsCacheMu.Lock()
		s.settingsCached = true
		s.settingsHasRow = false
		s.settingsRaw = ""
		s.settingsDecoded = cloneAppSettings(def)
		s.settingsCacheMu.Unlock()
		return def, nil
	}
	if err != nil {
		return domain.DefaultSettings(), fmt.Errorf("store: load settings: %w", err)
	}
	decoded, decErr := decodeAppSettings(true, raw)
	if decErr != nil {
		return decoded, decErr
	}
	s.settingsCacheMu.Lock()
	s.settingsCached = true
	s.settingsHasRow = true
	s.settingsRaw = raw
	s.settingsDecoded = cloneAppSettings(decoded)
	s.settingsCacheMu.Unlock()
	return decoded, nil
}

func decodeAppSettings(hasRow bool, raw string) (domain.AppSettings, error) {
	def := domain.DefaultSettings()
	if !hasRow {
		return def, nil
	}
	if err := json.Unmarshal([]byte(raw), &def); err != nil {
		return domain.DefaultSettings(), fmt.Errorf("store: decode settings: %w", err)
	}
	// Seamless upgrade for existing users: legacy kv_settings rows without roleProfile/onboardingCompleted
	// stay on full RoleDev with onboarding already completed so they see zero interruption.
	var rawKeys map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &rawKeys) == nil {
		_, hasRole := rawKeys["roleProfile"]
		_, hasOnboard := rawKeys["onboardingCompleted"]
		if !hasRole && !hasOnboard {
			def.RoleProfile = domain.RoleDev
			f := domain.FeaturesForRole(domain.RoleDev)
			def.Features = &f
			def.OnboardingCompleted = true
		}
	}
	if def.Features == nil {
		f := domain.FeaturesForRole(def.EffectiveRoleProfile())
		def.Features = &f
	}
	if def.GlassOpacity < 0 {
		def.GlassOpacity = 0
	} else if def.GlassOpacity > 100 {
		def.GlassOpacity = 100
	}
	if def.MaxConcurrency < 1 {
		def.MaxConcurrency = 4
	}
	if def.SplitMaxConcurrency < 1 {
		def.SplitMaxConcurrency = 3
	} else if def.SplitMaxConcurrency > 12 {
		def.SplitMaxConcurrency = 12
	}
	if def.SyncIntervalMin < 1 {
		def.SyncIntervalMin = 5
	}
	if def.RetentionDays < 1 {
		def.RetentionDays = 30
	}
	if def.AutoArchiveDays == 0 {
		def.AutoArchiveDays = 14
	} else if def.AutoArchiveDays < -1 {
		def.AutoArchiveDays = -1
	} else if def.AutoArchiveDays > 365 {
		def.AutoArchiveDays = 365
	}
	if def.IncomingToastSec < 0 {
		def.IncomingToastSec = 0
	} else if def.IncomingToastSec > 60 {
		def.IncomingToastSec = 60
	}
	if def.SoundVolume < 0 {
		def.SoundVolume = 0
	} else if def.SoundVolume > 100 {
		def.SoundVolume = 100
	}
	if def.SoundIncoming == "" {
		def.SoundIncoming = "duang"
	}
	if def.SoundCompleted == "" {
		def.SoundCompleted = "success"
	}
	if def.SoundAttention == "" {
		def.SoundAttention = "alert"
	}
	if def.DingTalkMode == "" || def.DingTalkMode == "t3_dida" || (def.DingTalkMode == "mcp" && def.DingTalkMCPEndpoint == "") {
		def.DingTalkMode = "native_dws"
	}
	if len(def.DingTalkActiveDays) == 0 {
		def.DingTalkActiveDays = []int{1, 2, 3, 4, 5}
	}
	if def.DingTalkStartTime == "" {
		def.DingTalkStartTime = "00:00"
	}
	if def.DingTalkEndTime == "" {
		def.DingTalkEndTime = "24:00"
	}
	if def.DingTalkFallbackMin < 0 {
		def.DingTalkFallbackMin = 0
	} else if def.DingTalkFallbackMin > 120 {
		def.DingTalkFallbackMin = 120
	}
	if rawKeys != nil {
		_, hasEnabled := rawKeys["dingTalkCatchupEnabled"]
		_, hasHours := rawKeys["dingTalkCatchupMaxHours"]
		if !hasEnabled {
			if hasHours && def.DingTalkCatchupMaxHours <= 0 {
				def.DingTalkCatchupEnabled = false
				def.DingTalkCatchupMaxHours = 24
			} else {
				def.DingTalkCatchupEnabled = true
			}
		}
		if !hasHours {
			def.DingTalkCatchupMaxHours = 24
		}
	}
	if def.DingTalkCatchupMaxHours < 1 {
		def.DingTalkCatchupMaxHours = 24
	} else if def.DingTalkCatchupMaxHours > 720 {
		def.DingTalkCatchupMaxHours = 720
	}
	if def.DingTalkCatchupUnit != "day" {
		def.DingTalkCatchupUnit = "hour"
	}
	if rawKeys != nil {
		if _, hasVoiceEn := rawKeys["dingTalkVoiceLearnEnabled"]; !hasVoiceEn {
			def.DingTalkVoiceLearnEnabled = true
		}
		if _, hasVoiceInt := rawKeys["dingTalkVoiceLearnIntervalHours"]; !hasVoiceInt {
			def.DingTalkVoiceLearnIntervalHours = 24
		}
	}
	if def.DingTalkVoiceLearnIntervalHours < 0 {
		def.DingTalkVoiceLearnIntervalHours = 0
	} else if def.DingTalkVoiceLearnIntervalHours > 720 {
		def.DingTalkVoiceLearnIntervalHours = 720
	}
	if def.DingTalkAtMeDebounceSec < 0 {
		def.DingTalkAtMeDebounceSec = 0
	} else if def.DingTalkAtMeDebounceSec > 120 {
		def.DingTalkAtMeDebounceSec = 120
	}
	if def.DingTalkMsgDebounceSec < 0 {
		def.DingTalkMsgDebounceSec = 0
	} else if def.DingTalkMsgDebounceSec > 180 {
		def.DingTalkMsgDebounceSec = 180
	}
	if def.StationOverrides == nil {
		def.StationOverrides = map[domain.StationID]domain.StationOverride{}
	}
	if def.DidaIncludeLists == nil {
		def.DidaIncludeLists = []string{}
	}
	if def.ExcludedDidaLists == nil {
		def.ExcludedDidaLists = []string{}
	}
	if def.DidaKinds == nil {
		def.DidaKinds = []string{"TEXT", "CHECKLIST", "NOTE"}
	}
	if def.DidaPriorities == nil {
		def.DidaPriorities = []int{}
	}
	if def.DidaTags == nil {
		def.DidaTags = []string{}
	}
	if len(def.DidaStatuses) == 0 {
		def.DidaStatuses = []string{"undone"}
	}
	if def.DidaTimeRange == "" {
		def.DidaTimeRange = "all"
	}
	if def.IncludedYXProjects == nil {
		def.IncludedYXProjects = []string{}
	}
	if len(def.YunxiaoCategories) == 0 {
		def.YunxiaoCategories = []string{"Req", "Task", "Bug"}
	}
	if def.YunxiaoScope == "" {
		def.YunxiaoScope = "assigned_self"
	}
	if def.YunxiaoPriorities == nil {
		def.YunxiaoPriorities = []string{}
	}
	if def.YunxiaoTimeRange == "" {
		def.YunxiaoTimeRange = "all"
	}
	if def.YunxiaoStatusScope == "" {
		def.YunxiaoStatusScope = "open"
	}
	if def.YunxiaoPerPage < 1 || def.YunxiaoPerPage > 200 {
		def.YunxiaoPerPage = 100
	}
	if def.YunxiaoOrderBy == "" {
		def.YunxiaoOrderBy = "gmtCreate"
	}
	if def.Repos == nil {
		def.Repos = []domain.RepoEntry{}
	}
	def.SyncPreferredExecHostID = strings.TrimSpace(def.SyncPreferredExecHostID)
	def.SyncExecMode = normalizePersistedSyncExecMode(def.SyncExecMode)
	def.SyncExecHostOrder = normalizeSyncExecHostOrder(def.SyncExecHostOrder)
	return def, nil
}

// SaveSettings persists AppSettings atomically (allowing GlassOpacity down to 0%).
func (s *Store) SaveSettings(ctx context.Context, cfg domain.AppSettings) error {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.saveSettingsLocked(ctx, &cfg)
}

func (s *Store) saveSettingsLocked(ctx context.Context, cfg *domain.AppSettings) error {
	if cfg.GlassOpacity < 0 {
		cfg.GlassOpacity = 0
	} else if cfg.GlassOpacity > 100 {
		cfg.GlassOpacity = 100
	}
	if cfg.MaxConcurrency < 1 {
		cfg.MaxConcurrency = 1
	}
	if cfg.SplitMaxConcurrency < 1 {
		cfg.SplitMaxConcurrency = 3
	} else if cfg.SplitMaxConcurrency > 12 {
		cfg.SplitMaxConcurrency = 12
	}
	if cfg.IncomingToastSec < 0 {
		cfg.IncomingToastSec = 0
	} else if cfg.IncomingToastSec > 60 {
		cfg.IncomingToastSec = 60
	}
	if cfg.AutoArchiveDays == 0 {
		cfg.AutoArchiveDays = 14
	} else if cfg.AutoArchiveDays < -1 {
		cfg.AutoArchiveDays = -1
	} else if cfg.AutoArchiveDays > 365 {
		cfg.AutoArchiveDays = 365
	}
	if cfg.DingTalkVoiceLearnIntervalHours < 0 {
		cfg.DingTalkVoiceLearnIntervalHours = 0
	} else if cfg.DingTalkVoiceLearnIntervalHours > 720 {
		cfg.DingTalkVoiceLearnIntervalHours = 720
	}
	cfg.SyncMemberAliases = canonicalizeSyncMemberAliases(cfg.SyncMemberAliases)
	cfg.SyncPreferredExecHostID = strings.TrimSpace(cfg.SyncPreferredExecHostID)
	cfg.SyncExecMode = normalizePersistedSyncExecMode(cfg.SyncExecMode)
	cfg.SyncExecHostOrder = normalizeSyncExecHostOrder(cfg.SyncExecHostOrder)
	b, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("store: encode settings: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin save settings: %w", err)
	}
	defer s.rollbackTx(tx)
	var prevRaw string
	_ = tx.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&prevRaw)
	_, err = tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES('app_settings', ?, ?)
ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at
`, string(b), now)
	if err != nil {
		return fmt.Errorf("store: save settings: %w", err)
	}
	if cfg.Sync != nil {
		sc := 0
		if cfg.Sync.SyncCredentials {
			sc = 1
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sync_space_meta SET sync_credentials = ? WHERE id = 'self'`, sc); err != nil {
			return fmt.Errorf("store: sync_space_meta sync_credentials: %w", err)
		}
	}
	if err := s.recordSharedSettingsOpsTx(ctx, tx, prevRaw, *cfg); err != nil {
		return fmt.Errorf("store: record settings sync ops: %w", err)
	}
	rawStr := string(b)
	decoded, decErr := decodeAppSettings(true, rawStr)
	if err := s.commitTxWith(tx, func() {
		if cfg.Sync != nil {
			s.syncMu.Lock()
			s.syncCreds = cfg.Sync.SyncCredentials
			s.syncMu.Unlock()
		}
		s.settingsCacheMu.Lock()
		if decErr == nil {
			s.settingsCached = true
			s.settingsHasRow = true
			s.settingsRaw = rawStr
			s.settingsDecoded = decoded
		} else {
			s.settingsCached = false
			s.settingsHasRow = false
			s.settingsRaw = ""
			s.settingsDecoded = domain.AppSettings{}
		}
		s.settingsCacheMu.Unlock()
	}); err != nil {
		return fmt.Errorf("store: commit save settings: %w", err)
	}
	return nil
}

// UpdateSettings atomically loads, mutates, and persists AppSettings under settingsMu to prevent lost updates.
func (s *Store) UpdateSettings(ctx context.Context, mutate func(*domain.AppSettings) error) (domain.AppSettings, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	cfg, err := s.loadSettingsLocked(ctx)
	if err != nil {
		return cfg, err
	}
	if err := mutate(&cfg); err != nil {
		return cfg, err
	}
	if err := s.saveSettingsLocked(ctx, &cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// SetSyncMemberAlias atomically sets or clears a custom display name for a Sync Space member
// in AppSettings.SyncMemberAliases and records a per-member LWW CRDT op (sync_member_alias:<hostId>).
func (s *Store) SetSyncMemberAlias(ctx context.Context, hostID, customName string) (map[string]string, error) {
	hid := strings.TrimSpace(hostID)
	if hid == "" {
		return nil, errors.New("store: hostID is required")
	}
	alias := normalizeSyncMemberAlias(customName)

	updated, err := s.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
		next := make(map[string]string, len(cfg.SyncMemberAliases)+1)
		for k, v := range cfg.SyncMemberAliases {
			hk := strings.TrimSpace(k)
			if hk == "" || strings.EqualFold(hk, hid) {
				continue
			}
			if hv := normalizeSyncMemberAlias(v); hv != "" {
				next[hk] = hv
			}
		}
		if alias != "" {
			next[hid] = alias
		}
		if len(next) == 0 {
			cfg.SyncMemberAliases = nil
		} else {
			cfg.SyncMemberAliases = next
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return cloneStringMap(updated.SyncMemberAliases), nil
}

func normalizePersistedSyncExecMode(mode string) string {
	trimmed := strings.TrimSpace(mode)
	if trimmed == "" {
		return ""
	}
	return domain.NormalizeSyncExecMode(trimmed)
}

func normalizeSyncExecHostOrder(order []string) []string {
	if len(order) == 0 {
		return nil
	}
	out := make([]string, 0, len(order))
	seen := make(map[string]bool, len(order))
	for _, raw := range order {
		hid := strings.TrimSpace(raw)
		if hid == "" {
			continue
		}
		key := strings.ToLower(hid)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, hid)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SetSyncExecPolicy atomically persists the space-wide multi-mode execution policy
// (SyncExecMode, SyncExecHostOrder, and backwards-compat mirror SyncPreferredExecHostID)
// and records LWW CRDT ops (sync_exec_mode, sync_exec_host_order, sync_preferred_exec_host_id).
func (s *Store) SetSyncExecPolicy(ctx context.Context, mode string, hostOrder []string) (string, []string, error) {
	canonMode := domain.NormalizeSyncExecMode(mode)
	canonOrder := normalizeSyncExecHostOrder(hostOrder)
	updated, err := s.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
		cfg.SyncExecMode = canonMode
		cfg.SyncExecHostOrder = canonOrder
		if canonMode == domain.SyncExecModeOrdered && len(canonOrder) > 0 {
			cfg.SyncPreferredExecHostID = canonOrder[0]
		} else {
			cfg.SyncPreferredExecHostID = ""
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return domain.NormalizeSyncExecMode(updated.SyncExecMode), cloneStringSlice(updated.SyncExecHostOrder), nil
}

// SetSyncPreferredExecHost atomically sets or clears the space-wide preferred execution host
// in AppSettings (aligned with SyncExecMode and SyncExecHostOrder) and records LWW CRDT ops.
func (s *Store) SetSyncPreferredExecHost(ctx context.Context, hostID string) (string, error) {
	hid := strings.TrimSpace(hostID)
	updated, err := s.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
		if hid == "" {
			cfg.SyncExecMode = domain.SyncExecModeAuto
			cfg.SyncPreferredExecHostID = ""
			return nil
		}
		nextOrder := make([]string, 0, len(cfg.SyncExecHostOrder)+1)
		nextOrder = append(nextOrder, hid)
		for _, existing := range cfg.SyncExecHostOrder {
			if !strings.EqualFold(strings.TrimSpace(existing), hid) {
				nextOrder = append(nextOrder, existing)
			}
		}
		cfg.SyncExecMode = domain.SyncExecModeOrdered
		cfg.SyncExecHostOrder = normalizeSyncExecHostOrder(nextOrder)
		cfg.SyncPreferredExecHostID = hid
		return nil
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(updated.SyncPreferredExecHostID), nil
}

// SaveTask upserts a Task record (excluding hydrated slices which live in child tables).
func (s *Store) SaveTask(ctx context.Context, t domain.Task) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	if strings.TrimSpace(t.ExternalID) == "" && strings.TrimSpace(t.ID) != "" {
		t.ExternalID = strings.TrimSpace(t.ID)
	}
	if t.WritebackStatus == "" {
		t.WritebackStatus = domain.WritebackNone
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin save task %s: %w", t.ID, err)
	}
	defer s.rollbackTx(tx)

	origin := WriteOriginFromContext(ctx)
	var existing *domain.Task
	needExisting := origin == OriginRemoteSync
	if !needExisting && origin == OriginLocal {
		_, _, needExisting = s.syncRecorder(ctx)
	}
	if needExisting {
		var prevRaw string
		if qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, t.ID).Scan(&prevRaw); qErr == nil {
			var prev domain.Task
			if json.Unmarshal([]byte(prevRaw), &prev) == nil {
				existing = &prev
			}
		}
	}
	if origin == OriginRemoteSync {
		preserveLocalRuntimeFields(&t, existing)
	}
	_, aliasedTo, aliasHLC, err := s.ensureUniqueTaskSyncKeyTx(ctx, tx, &t)
	if err != nil {
		return fmt.Errorf("store: ensure task sync_key %s: %w", t.ID, err)
	}
	// Strip hydrated child slices and large LiveScreen blob from tasks.payload_json to keep hot task rows lean.
	stored := t
	stored.Steps = nil
	stored.Attachments = nil
	stored.ActiveCheckpoint = nil
	stored.LiveScreen = ""

	b, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("store: marshal task %s: %w", t.ID, err)
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO tasks(id, source, external_id, sync_key, payload_json, status, queue_order, writeback_status, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	source=excluded.source,
	external_id=excluded.external_id,
	sync_key=excluded.sync_key,
	payload_json=excluded.payload_json,
	status=excluded.status,
	queue_order=excluded.queue_order,
	writeback_status=excluded.writeback_status,
	updated_at=excluded.updated_at
`, t.ID, string(t.Source), t.ExternalID, t.SyncKey, string(b), string(t.Status), t.QueueOrder, string(t.WritebackStatus),
		t.CreatedAt.Format(time.RFC3339Nano), t.UpdatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("store: save task %s: %w", t.ID, err)
	}
	if origin == OriginLocal {
		if err := upsertTaskLocalRuntimeTx(ctx, tx, t); err != nil {
			return fmt.Errorf("store: save task local runtime %s: %w", t.ID, err)
		}
		if err := s.recordTaskOpsTx(ctx, tx, existing, t); err != nil {
			return fmt.Errorf("store: record task sync ops %s: %w", t.ID, err)
		}
	}
	if t.LiveScreen != "" {
		t.LiveScreen = capTaskScreenBytes(t.LiveScreen, maxTaskScreenBytes)
		if err := upsertTaskScreenAndSyncFTSTx(ctx, tx, t.ID, t.LiveScreen, t.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if err := s.commitTxWith(tx, func() {
		s.taskCacheMu.Lock()
		s.taskCacheGen.Add(1)
		if s.taskCache.loaded {
			s.cachePutTaskLocked(stored)
			if t.LiveScreen != "" {
				s.cachePutScreenLocked(t.ID, t.LiveScreen)
			}
			if aliasedTo != "" {
				s.cachePutAliasLocked(t.SyncKey, aliasedTo, aliasHLC)
			}
		}
		s.taskCacheMu.Unlock()
	}); err != nil {
		return fmt.Errorf("store: commit save task %s: %w", t.ID, err)
	}
	return nil
}

const maxTaskScreenBytes = 2 * 1024 * 1024 // 2 MiB tail cap to prevent runaway logs bloating SQLite

// capTaskScreenBytes caps a terminal screen buffer to at most maxBytes, preserving the UTF-8 tail cleanly.
func capTaskScreenBytes(screen string, maxBytes int) string {
	if maxBytes <= 0 || len(screen) <= maxBytes {
		return screen
	}
	start := len(screen) - maxBytes
	for start < len(screen) && !utf8.RuneStart(screen[start]) {
		start++
	}
	return screen[start:]
}

// SaveTaskScreen persists a task's terminal screen buffer into the dedicated task_screens table
// without touching or re-marshaling tasks.payload_json. Caps stored text to maxTaskScreenBytes (2 MiB UTF-8 tail).
func (s *Store) SaveTaskScreen(ctx context.Context, taskID, screen string) error {
	if taskID == "" {
		return nil
	}
	screen = capTaskScreenBytes(screen, maxTaskScreenBytes)
	s.taskCacheMu.RLock()
	if s.taskCache.loaded {
		if screen != "" {
			if cur, ok := s.taskCache.screensByTask[taskID]; ok && cur == screen {
				s.taskCacheMu.RUnlock()
				return nil
			}
			if cur, ok := s.taskCache.histScreens.peek(taskID); ok && cur == screen {
				s.taskCacheMu.RUnlock()
				return nil
			}
		} else {
			if t, ok := s.taskCache.byID[taskID]; ok && isActiveScreenCacheStatus(t.Status) {
				_, inActive := s.taskCache.screensByTask[taskID]
				_, unloaded := s.taskCache.unloadedActiveScreens[taskID]
				if !inActive && !unloaded {
					s.taskCacheMu.RUnlock()
					return nil
				}
			} else if cur, ok := s.taskCache.histScreens.peek(taskID); ok && cur == "" {
				s.taskCacheMu.RUnlock()
				return nil
			}
		}
	}
	s.taskCacheMu.RUnlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	if screen == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_screens WHERE task_id = ?`, taskID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO task_screens(task_id, screen, updated_at) VALUES(?, ?, ?)
ON CONFLICT(task_id) DO UPDATE SET screen=excluded.screen, updated_at=excluded.updated_at
`, taskID, screen, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	return s.commitTxWith(tx, func() {
		s.cachePutScreen(taskID, screen)
	})
}

func upsertTaskScreenAndSyncFTSTx(ctx context.Context, tx *sql.Tx, taskID, screen, updatedAt string) error {
	res, err := tx.ExecContext(ctx, `
INSERT INTO task_screens(task_id, screen, updated_at) VALUES(?, ?, ?)
ON CONFLICT(task_id) DO NOTHING
`, taskID, screen, updatedAt)
	if err != nil {
		return fmt.Errorf("store: save task screen %s: %w", taskID, err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: save task screen rows %s: %w", taskID, err)
	}
	if inserted > 0 {
		// Fresh INSERT already fired task_screens_fts_ai which indexed screen and updated task_screens_fts_map.
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE task_screens SET screen = ?, updated_at = ? WHERE task_id = ?
`, screen, updatedAt, taskID); err != nil {
		return fmt.Errorf("store: save task screen %s: %w", taskID, err)
	}
	return syncTaskScreenFTSTx(ctx, tx, taskID, screen)
}

func syncTaskScreenFTSTx(ctx context.Context, tx *sql.Tx, taskID, screen string) error {
	var indexed string
	idxErr := tx.QueryRowContext(ctx, `SELECT screen FROM task_screens_fts WHERE rowid = (SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = ?)`, taskID).Scan(&indexed)
	if idxErr == nil && screen != "" && indexed == screen {
		return nil
	}
	if errors.Is(idxErr, sql.ErrNoRows) && screen == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_screens_fts_map WHERE task_id = ?`, taskID); err != nil {
			return fmt.Errorf("store: index task screen fts map delete %s: %w", taskID, err)
		}
		return nil
	}
	if idxErr != nil && !errors.Is(idxErr, sql.ErrNoRows) {
		return fmt.Errorf("store: index task screen fts read %s: %w", taskID, idxErr)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_screens_fts WHERE rowid = (SELECT fts_rowid FROM task_screens_fts_map WHERE task_id = ?)`, taskID); err != nil {
		return fmt.Errorf("store: index task screen fts delete %s: %w", taskID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_screens_fts_map WHERE task_id = ?`, taskID); err != nil {
		return fmt.Errorf("store: index task screen fts map delete %s: %w", taskID, err)
	}
	if screen != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_screens_fts(task_id, screen) VALUES (?, ?)`, taskID, screen); err != nil {
			return fmt.Errorf("store: index task screen fts insert %s: %w", taskID, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO task_screens_fts_map(task_id, fts_rowid) VALUES (?, last_insert_rowid())`, taskID); err != nil {
			return fmt.Errorf("store: index task screen fts map insert %s: %w", taskID, err)
		}
	}
	return nil
}

// IndexTaskScreenFTS synchronizes a task's persisted task_screens row into task_screens_fts.
// Invoke when a task leaves running (review/done/failed/paused/cancelled) or after screen hydration
// so global FTS5 search stays accurate without live-streaming trigram write amplification.
func (s *Store) IndexTaskScreenFTS(ctx context.Context, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)

	var screen string
	err = tx.QueryRowContext(ctx, `SELECT screen FROM task_screens WHERE task_id = ?`, taskID).Scan(&screen)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: index task screen fts lookup %s: %w", taskID, err)
	}
	if err := syncTaskScreenFTSTx(ctx, tx, taskID, screen); err != nil {
		return err
	}
	return tx.Commit()
}

// GetTaskScreen loads a single task's persisted terminal screen buffer.
// Active tasks are served directly from taskCache.screensByTask; historical tasks use a bounded LRU
// backed by direct SQLite PK lookup so steady-state RAM does not retain all historical screens.
func (s *Store) GetTaskScreen(ctx context.Context, taskID string) (string, error) {
	if taskID == "" {
		return "", nil
	}
	var (
		scr           string
		hit           bool
		histNeedTouch bool
		isActive      bool
		cacheGen      uint64
	)
	if err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		cacheGen = s.taskCacheGen.Load()
		if v, ok := st.screensByTask[taskID]; ok {
			scr = v
			hit = true
			return
		}
		if t, ok := st.byID[taskID]; ok && isActiveScreenCacheStatus(t.Status) {
			isActive = true
			if _, unloaded := st.unloadedActiveScreens[taskID]; !unloaded {
				hit = true
				return
			}
		}
		if v, ok := st.histScreens.peek(taskID); ok {
			scr = v
			hit = true
			histNeedTouch = !st.histScreens.isFront(taskID)
			return
		}
	}); err != nil {
		return "", err
	}
	if hit {
		if histNeedTouch {
			s.taskCacheMu.Lock()
			if s.taskCache.loaded {
				s.taskCache.histScreens.touch(taskID)
			}
			s.taskCacheMu.Unlock()
		}
		return scr, nil
	}

	err := s.rdb().QueryRowContext(ctx, `SELECT screen FROM task_screens WHERE task_id = ?`, taskID).Scan(&scr)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	s.taskCacheMu.Lock()
	if s.taskCache.loaded && s.taskCacheGen.Load() == cacheGen {
		if isActive {
			delete(s.taskCache.unloadedActiveScreens, taskID)
			if scr != "" {
				s.taskCache.screensByTask[taskID] = scr
			}
		} else {
			s.taskCache.histScreens.put(taskID, scr)
		}
	}
	s.taskCacheMu.Unlock()
	return scr, nil
}

// ListTaskIDsWithScreens returns the subset of taskIDs that have a non-empty persisted screen in task_screens.
func (s *Store) ListTaskIDsWithScreens(ctx context.Context, taskIDs []string) (map[string]bool, error) {
	return s.listTaskIDsMatchingChunked(ctx, taskIDs, func(placeholders string) string {
		return `SELECT task_id FROM task_screens WHERE task_id IN (` + placeholders + `) AND TRIM(screen, ' ' || char(9) || char(10) || char(13)) != ''`
	})
}

// ListTaskIDsWithSteps returns the subset of taskIDs that have at least one persisted step in task_steps.
func (s *Store) ListTaskIDsWithSteps(ctx context.Context, taskIDs []string) (map[string]bool, error) {
	return s.listTaskIDsMatchingChunked(ctx, taskIDs, func(placeholders string) string {
		return `SELECT DISTINCT task_id FROM task_steps WHERE task_id IN (` + placeholders + `)`
	})
}

// ListTaskIDsWithLocalRuntime returns the subset of taskIDs that have non-empty machine-local execution
// artifacts (session_id, orca_pane_key, or workspace_path) in task_local_runtime.
func (s *Store) ListTaskIDsWithLocalRuntime(ctx context.Context, taskIDs []string) (map[string]bool, error) {
	return s.listTaskIDsMatchingChunked(ctx, taskIDs, func(placeholders string) string {
		return `SELECT task_id FROM task_local_runtime WHERE task_id IN (` + placeholders + `) AND (TRIM(session_id, ' ' || char(9) || char(10) || char(13)) != '' OR TRIM(orca_pane_key, ' ' || char(9) || char(10) || char(13)) != '' OR TRIM(workspace_path, ' ' || char(9) || char(10) || char(13)) != '')`
	})
}

func (s *Store) listTaskIDsMatchingChunked(ctx context.Context, taskIDs []string, buildQuery func(placeholders string) string) (map[string]bool, error) {
	out := make(map[string]bool)
	if len(taskIDs) == 0 {
		return out, nil
	}
	seen := make(map[string]struct{}, len(taskIDs))
	unique := make([]string, 0, len(taskIDs))
	for _, raw := range taskIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return out, nil
	}
	const maxInChunk = 400
	for start := 0; start < len(unique); start += maxInChunk {
		end := start + maxInChunk
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := s.rdb().QueryContext(ctx, buildQuery(placeholders), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var tid string
			if sErr := rows.Scan(&tid); sErr == nil && tid != "" {
				out[tid] = true
			}
		}
		rErr := rows.Err()
		_ = rows.Close()
		if rErr != nil {
			return nil, rErr
		}
	}
	return out, nil
}

// UpdateTask atomically reads, mutates, and persists a task row inside a single SQLite transaction,
// preventing lost updates between concurrent Syncer, handleAgentEvent, AbortTask, and Dispatch calls.
func (s *Store) UpdateTask(ctx context.Context, id string, mutate func(*domain.Task) (bool, error)) (*domain.Task, error) {
	return s.updateTask(ctx, id, true, mutate)
}

// UpdateTaskQuiet persists task mutations inside a single SQLite transaction WITHOUT automatically
// overwriting UpdatedAt. Callers may still set cur.UpdatedAt explicitly when a real user-visible
// change occurred, while silent backfill / cache hydration / unchanged polling preserves UpdatedAt.
func (s *Store) UpdateTaskQuiet(ctx context.Context, id string, mutate func(*domain.Task) (bool, error)) (*domain.Task, error) {
	return s.updateTask(ctx, id, false, mutate)
}

func (s *Store) updateTask(ctx context.Context, id string, touchUpdatedAt bool, mutate func(*domain.Task) (bool, error)) (*domain.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin tx: %w", err)
	}
	defer s.rollbackTx(tx)

	var raw string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: select task %s: %w", id, err)
	}
	var t domain.Task
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, fmt.Errorf("store: decode task %s: %w", id, err)
	}
	legacyScreen := t.LiveScreen
	save, err := mutate(&t)
	if err != nil {
		return &t, err
	}
	if !save {
		return &t, nil
	}
	if touchUpdatedAt || t.UpdatedAt.IsZero() {
		t.UpdatedAt = time.Now().UTC()
	}
	if t.WritebackStatus == "" {
		t.WritebackStatus = domain.WritebackNone
	}
	origin := WriteOriginFromContext(ctx)
	var oldTask *domain.Task
	needOldTask := origin == OriginRemoteSync
	if !needOldTask && origin == OriginLocal {
		_, _, needOldTask = s.syncRecorder(ctx)
	}
	if needOldTask {
		var prev domain.Task
		if json.Unmarshal([]byte(raw), &prev) == nil {
			oldTask = &prev
		}
	}
	if origin == OriginRemoteSync {
		preserveLocalRuntimeFields(&t, oldTask)
	}
	_, aliasedTo, aliasHLC, err := s.ensureUniqueTaskSyncKeyTx(ctx, tx, &t)
	if err != nil {
		return nil, fmt.Errorf("store: ensure task sync_key %s: %w", t.ID, err)
	}
	stored := t
	stored.Steps = nil
	stored.Attachments = nil
	stored.ActiveCheckpoint = nil
	stored.LiveScreen = ""
	b, err := json.Marshal(stored)
	if err != nil {
		return nil, fmt.Errorf("store: marshal task %s: %w", t.ID, err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE tasks SET source=?, external_id=?, sync_key=?, payload_json=?, status=?, queue_order=?, writeback_status=?, updated_at=? WHERE id=?
`, string(t.Source), t.ExternalID, t.SyncKey, string(b), string(t.Status), t.QueueOrder, string(t.WritebackStatus), t.UpdatedAt.Format(time.RFC3339Nano), t.ID); err != nil {
		return nil, fmt.Errorf("store: update task %s: %w", t.ID, err)
	}
	if origin == OriginLocal {
		if err := upsertTaskLocalRuntimeTx(ctx, tx, t); err != nil {
			return nil, fmt.Errorf("store: update task local runtime %s: %w", t.ID, err)
		}
		if oldTask != nil {
			if err := s.recordTaskOpsTx(ctx, tx, oldTask, t); err != nil {
				return nil, fmt.Errorf("store: record task sync ops %s: %w", t.ID, err)
			}
		}
	}
	// Persist LiveScreen into task_screens only when set by mutate or lazily migrating a legacy payload_json blob.
	screenUpdated := false
	newScreen := ""
	if t.LiveScreen != "" {
		t.LiveScreen = capTaskScreenBytes(t.LiveScreen, maxTaskScreenBytes)
		if err := upsertTaskScreenAndSyncFTSTx(ctx, tx, t.ID, t.LiveScreen, t.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
			return nil, err
		}
		screenUpdated = true
		newScreen = t.LiveScreen
	} else if legacyScreen != "" {
		// Legacy row explicitly cleared LiveScreen during mutate
		_, _ = tx.ExecContext(ctx, `DELETE FROM task_screens WHERE task_id = ?`, t.ID)
		screenUpdated = true
	}
	if err := s.commitTxWith(tx, func() {
		s.taskCacheMu.Lock()
		s.taskCacheGen.Add(1)
		if s.taskCache.loaded {
			s.cachePutTaskLocked(stored)
			if screenUpdated {
				s.cachePutScreenLocked(t.ID, newScreen)
			}
			if aliasedTo != "" {
				s.cachePutAliasLocked(t.SyncKey, aliasedTo, aliasHLC)
			}
		}
		s.taskCacheMu.Unlock()
	}); err != nil {
		return nil, fmt.Errorf("store: commit task %s: %w", t.ID, err)
	}
	return &t, nil
}

// GetTaskMeta loads a task's core metadata in O(1) from the write-through task cache without hydrating steps/attachments/checkpoints.
// Used on latency-sensitive hot paths like SendTerminalInput and allowedLocalRoots.
func (s *Store) GetTaskMeta(ctx context.Context, id string) (*domain.Task, error) {
	if id == "" {
		return nil, nil
	}
	var out *domain.Task
	if err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		if t, ok := st.byID[id]; ok {
			cp := cloneTaskBase(t)
			out = &cp
		}
	}); err != nil {
		return nil, fmt.Errorf("store: get task meta %s: %w", id, err)
	}
	return out, nil
}

// GetTask loads a single task with its hydrated steps, attachments, and active checkpoint.
func (s *Store) GetTask(ctx context.Context, id string) (*domain.Task, error) {
	t, err := s.GetTaskMeta(ctx, id)
	if err != nil || t == nil {
		return t, err
	}
	if err := s.hydrateTask(ctx, t); err != nil {
		return nil, err
	}
	return t, nil
}

// FindByExternalID returns an existing task matching (source, externalId) for idempotent sync (§4.2).
func (s *Store) FindByExternalID(ctx context.Context, src domain.SourceKind, extID string) (*domain.Task, error) {
	if extID == "" {
		return nil, nil
	}
	var out *domain.Task
	if err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		if id, ok := st.byExt[extTaskKey{Source: src, ExternalID: extID}]; ok {
			if t, ok2 := st.byID[id]; ok2 {
				cp := cloneTaskBase(t)
				out = &cp
				return
			}
		}
		// Also check DingTalk-via-Dida when Dida syncer probes by external_id
		if src == domain.SourceDida || src == domain.SourceDingTalkDida {
			alt := domain.SourceDingTalkDida
			if src == domain.SourceDingTalkDida {
				alt = domain.SourceDida
			}
			if id, ok := st.byExt[extTaskKey{Source: alt, ExternalID: extID}]; ok {
				if t, ok2 := st.byID[id]; ok2 {
					cp := cloneTaskBase(t)
					out = &cp
				}
			}
		}
	}); err != nil {
		return nil, fmt.Errorf("store: find external %s/%s: %w", src, extID, err)
	}
	return out, nil
}

// CountTaskBadge returns running, needs_me, and review task counts in O(1) from cache (or indexed SQL aggregate on cold start).
func (s *Store) CountTaskBadge(ctx context.Context) (running, needsMe, review int, err error) {
	s.taskCacheMu.RLock()
	if s.taskCache.loaded {
		running = s.taskCache.runningCount
		needsMe = s.taskCache.needsMeCount
		review = s.taskCache.reviewCount
		s.taskCacheMu.RUnlock()
		return running, needsMe, review, nil
	}
	s.taskCacheMu.RUnlock()

	err = s.rdb().QueryRowContext(ctx, `
SELECT
	COALESCE(SUM(CASE WHEN status = 'running' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN status = 'needs_me' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN status = 'review' THEN 1 ELSE 0 END), 0)
FROM tasks
`).Scan(&running, &needsMe, &review)
	return running, needsMe, review, err
}

// QueueOrderBounds returns the max queue_order across all tasks and min queue_order among queued tasks.
func (s *Store) QueueOrderBounds(ctx context.Context) (maxAll int, minQueued int, hasQueued bool, err error) {
	s.taskCacheMu.RLock()
	if s.taskCache.loaded {
		minQueued = 1
		for _, t := range s.taskCache.byID {
			if t.QueueOrder > maxAll {
				maxAll = t.QueueOrder
			}
			if t.Status == domain.StatusQueued {
				if !hasQueued || t.QueueOrder < minQueued {
					minQueued = t.QueueOrder
				}
				hasQueued = true
			}
		}
		s.taskCacheMu.RUnlock()
		return maxAll, minQueued, hasQueued, nil
	}
	s.taskCacheMu.RUnlock()

	var queuedCnt int
	err = s.rdb().QueryRowContext(ctx, `
SELECT
	COALESCE(MAX(queue_order), 0),
	COALESCE(MIN(CASE WHEN status = 'queued' THEN queue_order END), 1),
	COALESCE(SUM(CASE WHEN status = 'queued' THEN 1 ELSE 0 END), 0)
FROM tasks
`).Scan(&maxAll, &minQueued, &queuedCnt)
	if maxAll < 0 {
		maxAll = 0
	}
	return maxAll, minQueued, queuedCnt > 0, err
}

func scanTaskRows(rows *sql.Rows) ([]domain.Task, error) {
	var out []domain.Task
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var t domain.Task
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			continue
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListTasksLight returns all tasks ordered by queue_order / updated_at desc / id asc WITHOUT child hydration.
func (s *Store) ListTasksLight(ctx context.Context) ([]domain.Task, error) {
	var out []domain.Task
	err := s.withTaskCache(ctx, true, func(st *taskCacheState) {
		out = cloneOrderedTasksBatch(st)
	})
	if err != nil {
		return nil, fmt.Errorf("store: list tasks: %w", err)
	}
	return out, nil
}

// ListTasksByStatuses returns lightweight tasks matching any of the given statuses.
func (s *Store) ListTasksByStatuses(ctx context.Context, statuses ...domain.TaskStatus) ([]domain.Task, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	var out []domain.Task
	err := s.withTaskCache(ctx, true, func(st *taskCacheState) {
		if len(statuses) == 1 {
			want := statuses[0]
			for i := range st.orderedTasks {
				if st.orderedTasks[i].Status == want {
					out = append(out, cloneTaskBase(st.orderedTasks[i]))
				}
			}
			return
		}
		for i := range st.orderedTasks {
			cur := st.orderedTasks[i].Status
			for _, want := range statuses {
				if cur == want {
					out = append(out, cloneTaskBase(st.orderedTasks[i]))
					break
				}
			}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("store: list tasks by statuses: %w", err)
	}
	return out, nil
}

// ListOpenTasksBySource returns lightweight non-terminal tasks belonging to a single source.
func (s *Store) ListOpenTasksBySource(ctx context.Context, source domain.SourceKind) ([]domain.Task, error) {
	var out []domain.Task
	err := s.withTaskCache(ctx, true, func(st *taskCacheState) {
		for i := range st.orderedTasks {
			t := &st.orderedTasks[i]
			if t.Source == source && t.Status != domain.StatusArchived && t.Status != domain.StatusCancelled && t.Status != domain.StatusDone {
				out = append(out, cloneTaskBase(*t))
			}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("store: list open tasks by source: %w", err)
	}
	return out, nil
}

// ListStaleTerminalTasks returns lightweight terminal tasks (done/failed/cancelled) whose terminal completion/end
// timestamp (falling back to updated_at) is strictly before cutoff.
func (s *Store) ListStaleTerminalTasks(ctx context.Context, cutoff time.Time) ([]domain.Task, error) {
	cutoffUTC := cutoff.UTC()
	var out []domain.Task
	err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		for _, t := range st.byID {
			if t.Status != domain.StatusDone && t.Status != domain.StatusFailed && t.Status != domain.StatusCancelled {
				continue
			}
			ref := t.UpdatedAt
			if t.CompletedAt != nil && !t.CompletedAt.IsZero() {
				ref = *t.CompletedAt
			} else if t.EndedAt != nil && !t.EndedAt.IsZero() {
				ref = *t.EndedAt
			}
			if ref.Before(cutoffUTC) {
				out = append(out, cloneTaskBase(t))
			}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("store: list stale terminal tasks: %w", err)
	}
	slices.SortFunc(out, func(a, b domain.Task) int {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.Before(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// ListTasksForWidget returns all open tasks (status NOT IN archived/cancelled/done) plus up to doneLimit most recently updated done tasks.
func (s *Store) ListTasksForWidget(ctx context.Context, doneLimit int) ([]domain.Task, error) {
	var out []domain.Task
	err := s.withTaskCache(ctx, true, func(st *taskCacheState) {
		if doneLimit <= 0 {
			for i := range st.orderedTasks {
				stt := st.orderedTasks[i].Status
				if stt != domain.StatusArchived && stt != domain.StatusCancelled && stt != domain.StatusDone {
					out = append(out, cloneTaskBase(st.orderedTasks[i]))
				}
			}
			return
		}
		// Pick top doneLimit done tasks ordered by updated_at DESC, id ASC.
		var doneIndices []int
		for i := range st.orderedTasks {
			if st.orderedTasks[i].Status == domain.StatusDone {
				doneIndices = append(doneIndices, i)
			}
		}
		var keepDone map[int]bool
		if len(doneIndices) > doneLimit {
			slices.SortFunc(doneIndices, func(i, j int) int {
				a, b := &st.orderedTasks[i], &st.orderedTasks[j]
				if !a.UpdatedAt.Equal(b.UpdatedAt) {
					if a.UpdatedAt.After(b.UpdatedAt) {
						return -1
					}
					return 1
				}
				return strings.Compare(a.ID, b.ID)
			})
			keepDone = make(map[int]bool, doneLimit)
			for _, idx := range doneIndices[:doneLimit] {
				keepDone[idx] = true
			}
		}
		for i := range st.orderedTasks {
			stt := st.orderedTasks[i].Status
			if stt == domain.StatusArchived || stt == domain.StatusCancelled {
				continue
			}
			if stt == domain.StatusDone && keepDone != nil && !keepDone[i] {
				continue
			}
			out = append(out, cloneTaskBase(st.orderedTasks[i]))
		}
	})
	if err != nil {
		return nil, fmt.Errorf("store: list tasks for widget: %w", err)
	}
	return out, nil
}

// ListTasksForMobile returns all non-archived tasks hydrated ONLY with attachments and unresolved checkpoints (no steps, no screens, no archived decode).
func isHandedOffTaskForMobile(t domain.Task) bool {
	if t.ManuallyArchived || strings.TrimSpace(t.ParentBatchID) != "" {
		return false
	}
	if strings.TrimSpace(t.HandedOffTo) != "" {
		return true
	}
	return strings.Contains(t.SourceUpdateMsg, "已转派给「")
}

func (s *Store) ListTasksForMobile(ctx context.Context) ([]domain.Task, error) {
	var out []domain.Task
	err := s.withTaskCache(ctx, true, func(st *taskCacheState) {
		for i := range st.orderedTasks {
			if st.orderedTasks[i].Status == domain.StatusArchived && !st.orderedTasks[i].Starred && !isHandedOffTaskForMobile(st.orderedTasks[i]) {
				continue
			}
			t := cloneTaskBase(st.orderedTasks[i])
			if atts := st.attachmentsByTask[t.ID]; len(atts) > 0 {
				t.Attachments = cloneAttachments(atts)
			}
			if cps := st.unresolvedCPs[t.ID]; len(cps) > 0 {
				t.ActiveCheckpoint = cloneCheckpointPtr(cps[0])
			}
			out = append(out, t)
		}
	})
	if err != nil {
		return nil, fmt.Errorf("store: list tasks for mobile: %w", err)
	}
	return out, nil
}

// ListTasksForSnapshot returns all tasks in standard order, hydrating task_steps, task_attachments,
// and task_screens ONLY for active statuses (running/needs_me/review/paused/queued) plus focusedTaskID,
// serving base tasks, checkpoints, attachments, screens (and hot active steps) directly from memory.
func (s *Store) ListTasksForSnapshot(ctx context.Context, focusedTaskID string) ([]domain.Task, error) {
	focusedTaskID = strings.TrimSpace(focusedTaskID)
	var (
		out                  []domain.Task
		idxByID              map[string]int
		missingIDs           []string
		missingScreenIdxByID map[string]int
		cacheGen             uint64
	)
	err := s.withTaskCache(ctx, true, func(st *taskCacheState) {
		cacheGen = s.taskCacheGen.Load()
		out = cloneOrderedTasksBatch(st)
		if len(out) == 0 {
			return
		}
		hasCP := len(st.unresolvedCPs) > 0
		hasAtt := len(st.attachmentsByTask) > 0
		for i := range out {
			base := &out[i]
			id := base.ID
			if hasCP {
				if cps := st.unresolvedCPs[id]; len(cps) > 0 {
					base.ActiveCheckpoint = cloneCheckpointPtr(cps[0])
				}
			}
			stt := base.Status
			isActive := isActiveScreenCacheStatus(stt)
			isActiveOrFocused := isActive || (focusedTaskID != "" && id == focusedTaskID)
			if isActiveOrFocused {
				if hasAtt {
					if atts := st.attachmentsByTask[id]; len(atts) > 0 {
						base.Attachments = cloneAttachments(atts)
					}
				}
				if scr, ok := st.screensByTask[id]; ok {
					if scr != "" {
						base.LiveScreen = scr
					}
				} else if isActive {
					if _, unloaded := st.unloadedActiveScreens[id]; unloaded {
						if missingScreenIdxByID == nil {
							missingScreenIdxByID = make(map[string]int, 2)
						}
						missingScreenIdxByID[id] = i
					}
				} else if scr, ok := st.histScreens.peek(id); ok {
					if scr != "" {
						base.LiveScreen = scr
					}
				} else {
					if missingScreenIdxByID == nil {
						missingScreenIdxByID = make(map[string]int, 2)
					}
					missingScreenIdxByID[id] = i
				}
				if cachedSteps, ok := st.stepsByTask[id]; ok {
					if len(cachedSteps) > 0 {
						base.Steps = cloneSteps(cachedSteps)
					}
				} else {
					if idxByID == nil {
						idxByID = make(map[string]int, 8)
					}
					idxByID[id] = i
					missingIDs = append(missingIDs, id)
				}
			} else if hasAtt && (stt == domain.StatusInbox || stt == domain.StatusShelved) {
				if atts := st.attachmentsByTask[id]; len(atts) > 0 {
					base.Attachments = cloneAttachments(atts)
				}
			}
		}
	})
	if err != nil || len(out) == 0 {
		return out, err
	}
	for tid, idx := range missingScreenIdxByID {
		if scr, sErr := s.GetTaskScreen(ctx, tid); sErr == nil && scr != "" {
			out[idx].LiveScreen = scr
		}
	}
	if len(missingIDs) == 0 {
		return out, nil
	}

	const maxInChunk = 400
	loadedSteps := make(map[string][]domain.StepEvent, len(missingIDs))
	for _, id := range missingIDs {
		loadedSteps[id] = nil
	}
	for start := 0; start < len(missingIDs); start += maxInChunk {
		end := start + maxInChunk
		if end > len(missingIDs) {
			end = len(missingIDs)
		}
		chunk := missingIDs[start:end]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}

		stRows, qErr := s.rdb().QueryContext(ctx,
			`SELECT id, task_id, run_id, ts, kind,
       SUBSTR(title, 1, 8192),
       SUBSTR(diff, 1, 4096),
       SUBSTR(raw, 1, 2048),
       created_at
FROM (
	SELECT id, task_id, run_id, ts, kind, title, diff, raw, created_at,
	       ROW_NUMBER() OVER (PARTITION BY task_id ORDER BY id DESC) AS rn
	FROM task_steps
	WHERE task_id IN (`+placeholders+`)
) WHERE rn <= 120
ORDER BY task_id ASC, id ASC`, args...)
		if qErr != nil {
			return nil, fmt.Errorf("store: snapshot steps: %w", qErr)
		}
		for stRows.Next() {
			var step domain.StepEvent
			var tsStr string
			if sErr := stRows.Scan(&step.ID, &step.TaskID, &step.RunID, &step.Timestamp, &step.Kind, &step.Title, &step.Diff, &step.Raw, &tsStr); sErr == nil {
				step.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsStr)
				loadedSteps[step.TaskID] = append(loadedSteps[step.TaskID], step)
				if idx, ok := idxByID[step.TaskID]; ok {
					out[idx].Steps = append(out[idx].Steps, step)
				}
			}
		}
		stErr := stRows.Err()
		_ = stRows.Close()
		if stErr != nil {
			return nil, fmt.Errorf("store: scan snapshot steps: %w", stErr)
		}
	}

	cachedCopy := make(map[string][]domain.StepEvent, len(loadedSteps))
	for tid, steps := range loadedSteps {
		if len(steps) > 0 {
			cachedCopy[tid] = cloneSteps(steps)
		} else {
			cachedCopy[tid] = []domain.StepEvent{}
		}
	}
	s.cachePutSnapshotSteps(cacheGen, cachedCopy)
	return out, nil
}

// HasQueuedTasks performs an O(1) existence probe for queued tasks.
func (s *Store) HasQueuedTasks(ctx context.Context) (bool, error) {
	s.taskCacheMu.RLock()
	if s.taskCache.loaded {
		has := s.taskCache.queuedCount > 0
		s.taskCacheMu.RUnlock()
		return has, nil
	}
	s.taskCacheMu.RUnlock()

	var one int
	err := s.rdb().QueryRowContext(ctx, `SELECT 1 FROM tasks WHERE status = 'queued' LIMIT 1`).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// HasAnyTask reports in O(1) whether at least one task exists in the store.
func (s *Store) HasAnyTask(ctx context.Context) (bool, error) {
	s.taskCacheMu.RLock()
	if s.taskCache.loaded {
		has := len(s.taskCache.byID) > 0
		s.taskCacheMu.RUnlock()
		return has, nil
	}
	s.taskCacheMu.RUnlock()

	var one int
	err := s.rdb().QueryRowContext(ctx, `SELECT 1 FROM tasks LIMIT 1`).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ResolveChatSessionIDBySyncKey returns the local chat_sessions.id matching syncKey (or "", nil if absent).
func (s *Store) ResolveChatSessionIDBySyncKey(ctx context.Context, syncKey string) (string, error) {
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" {
		return "", nil
	}
	var id string
	err := s.withChatSessionCache(ctx, func(st *chatSessionCacheState) {
		id = st.bySyncKey[syncKey]
	})
	return id, err
}

// ResolveAutomationIDBySyncKey returns the local automations.id matching syncKey (or "", nil if absent).
func (s *Store) ResolveAutomationIDBySyncKey(ctx context.Context, syncKey string) (string, error) {
	syncKey = strings.TrimSpace(syncKey)
	if syncKey == "" {
		return "", nil
	}
	var id string
	err := s.withAutomationCache(ctx, func(st *automationCacheState) {
		id = st.bySyncKey[syncKey]
	})
	return id, err
}

// ListTasks returns all tasks with batch-hydrated steps, attachments, and active checkpoints.
func (s *Store) ListTasks(ctx context.Context) ([]domain.Task, error) {
	var (
		out     []domain.Task
		idxByID map[string]int
	)
	err := s.withTaskCache(ctx, true, func(st *taskCacheState) {
		n := len(st.orderedTasks)
		if n == 0 {
			return
		}
		out = make([]domain.Task, n)
		idxByID = make(map[string]int, n)
		for i := range st.orderedTasks {
			t := cloneTaskBase(st.orderedTasks[i])
			id := t.ID
			idxByID[id] = i
			if cps := st.unresolvedCPs[id]; len(cps) > 0 {
				t.ActiveCheckpoint = cloneCheckpointPtr(cps[0])
			}
			if t.Status != domain.StatusArchived {
				if atts := st.attachmentsByTask[id]; len(atts) > 0 {
					t.Attachments = cloneAttachments(atts)
				}
				if scr := st.screensByTask[id]; scr != "" {
					if t.Status == domain.StatusRunning || t.Status == domain.StatusNeedsMe ||
						t.Status == domain.StatusReview || t.Status == domain.StatusPaused {
						t.LiveScreen = scr
					} else {
						t.LiveScreen = tailRunes(scr, 4096)
					}
				}
			}
			out[i] = t
		}
	})
	if err != nil || len(out) == 0 {
		return out, err
	}

	// Hydrate screens for non-archived non-active tasks directly from SQLite (not held in active screensByTask).
	if histScrRows, hErr := s.rdb().QueryContext(ctx, `
SELECT s.task_id, s.screen
FROM task_screens s
INNER JOIN tasks t ON t.id = s.task_id
WHERE t.status != 'archived'
  AND t.status NOT IN ('running', 'needs_me', 'review', 'paused', 'queued')`); hErr == nil {
		for histScrRows.Next() {
			var tid, scr string
			if sErr := histScrRows.Scan(&tid, &scr); sErr == nil && scr != "" {
				if idx, ok := idxByID[tid]; ok && out[idx].LiveScreen == "" {
					out[idx].LiveScreen = tailRunes(scr, 4096)
				}
			}
		}
		_ = histScrRows.Close()
	}

	// Batch-load bounded latest steps per non-archived task: up to 120 for active tasks, 15 for historical
	// (done/cancelled/failed/inbox) tasks, with field caps so Snapshot stays compact and fast to serialize.
	stRows, err := s.rdb().QueryContext(ctx, `
SELECT id, task_id, run_id, ts, kind,
       CASE WHEN is_active = 1 THEN SUBSTR(title, 1, 8192) ELSE SUBSTR(title, 1, 2048) END,
       SUBSTR(diff, 1, 4096),
       CASE WHEN is_active = 1 THEN SUBSTR(raw, 1, 2048) ELSE SUBSTR(raw, 1, 1024) END,
       created_at
FROM (
	SELECT s.id, s.task_id, s.run_id, s.ts, s.kind, s.title, s.diff, s.raw, s.created_at,
	       CASE WHEN t.status IN ('running', 'needs_me', 'review', 'paused', 'queued') THEN 1 ELSE 0 END AS is_active,
	       ROW_NUMBER() OVER (PARTITION BY s.task_id ORDER BY s.id DESC) AS rn
	FROM task_steps s
	INNER JOIN tasks t ON t.id = s.task_id
	WHERE t.status != 'archived'
) WHERE (is_active = 1 AND rn <= 120) OR (is_active = 0 AND rn <= 15)
ORDER BY task_id ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list steps: %w", err)
	}
	for stRows.Next() {
		var st domain.StepEvent
		var tsStr string
		if scanErr := stRows.Scan(&st.ID, &st.TaskID, &st.RunID, &st.Timestamp, &st.Kind, &st.Title, &st.Diff, &st.Raw, &tsStr); scanErr == nil {
			st.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsStr)
			if idx, ok := idxByID[st.TaskID]; ok {
				out[idx].Steps = append(out[idx].Steps, st)
			}
		}
	}
	stErr := stRows.Err()
	_ = stRows.Close()
	if stErr != nil {
		return nil, fmt.Errorf("store: scan steps: %w", stErr)
	}
	return out, nil
}

func (s *Store) hydrateTask(ctx context.Context, t *domain.Task) error {
	steps, err := s.ListSteps(ctx, t.ID, 120)
	if err != nil {
		return err
	}
	t.Steps = steps

	atts, err := s.ListAttachments(ctx, t.ID)
	if err != nil {
		return err
	}
	t.Attachments = atts

	cp, err := s.ActiveCheckpoint(ctx, t.ID)
	if err != nil {
		return err
	}
	t.ActiveCheckpoint = cp

	if scr, sErr := s.GetTaskScreen(ctx, t.ID); sErr == nil && scr != "" {
		t.LiveScreen = scr
	}
	return nil
}

// AppendStep writes a structured trace event and returns its generated ID.
func (s *Store) AppendStep(ctx context.Context, step domain.StepEvent) (int64, error) {
	if step.CreatedAt.IsZero() {
		step.CreatedAt = time.Now().UTC()
	}
	if step.Timestamp == "" {
		step.Timestamp = step.CreatedAt.Local().Format("15:04:05")
	}
	if len(step.Raw) > 16384 {
		r := []rune(step.Raw)
		if len(r) > 4096 {
			step.Raw = string(r[:4096]) + "…"
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin append step: %w", err)
	}
	defer s.rollbackTx(tx)
	res, err := tx.ExecContext(ctx, `
INSERT INTO task_steps(task_id, run_id, ts, kind, title, diff, raw, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
`, step.TaskID, step.RunID, step.Timestamp, step.Kind, step.Title, step.Diff, step.Raw, step.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("store: append step: %w", err)
	}
	id, _ := res.LastInsertId()
	step.ID = id
	// Bound per-task step history every 100 inserts so long-running agents never bloat SQLite unboundedly.
	if id > 0 && id%100 == 0 {
		_, _ = tx.ExecContext(ctx, `
DELETE FROM task_steps WHERE task_id = ? AND id NOT IN (
	SELECT id FROM task_steps WHERE task_id = ? ORDER BY id DESC LIMIT 500
)`, step.TaskID, step.TaskID)
	}
	if err := s.commitTxWith(tx, func() {
		s.cacheAppendStep(step)
	}); err != nil {
		return 0, fmt.Errorf("store: commit append step: %w", err)
	}
	return id, nil
}

func resolveAllCheckpointsLocalTx(ctx context.Context, tx *sql.Tx, taskID, resolution string, now time.Time) ([]domain.Checkpoint, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, payload_json FROM task_checkpoints WHERE task_id = ? AND resolved = 0 ORDER BY created_at ASC`, taskID)
	if err != nil {
		return nil, err
	}
	type item struct {
		id  string
		raw string
	}
	var pending []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.raw) == nil {
			pending = append(pending, it)
		}
	}
	_ = rows.Close()
	resolved := make([]domain.Checkpoint, 0, len(pending))
	for _, it := range pending {
		var cp domain.Checkpoint
		if json.Unmarshal([]byte(it.raw), &cp) == nil {
			cp.ResolvedAt = &now
			cp.Resolution = resolution
			if b, mErr := json.Marshal(cp); mErr == nil {
				_, _ = tx.ExecContext(ctx, `UPDATE task_checkpoints SET resolved = 1, payload_json = ? WHERE id = ?`, string(b), it.id)
				resolved = append(resolved, cp)
				continue
			}
		}
		_, _ = tx.ExecContext(ctx, `UPDATE task_checkpoints SET resolved = 1 WHERE id = ?`, it.id)
		resolved = append(resolved, domain.Checkpoint{ID: it.id, TaskID: taskID, ResolvedAt: &now, Resolution: resolution})
	}
	return resolved, nil
}

func (s *Store) resolveAllCheckpointsTx(ctx context.Context, tx *sql.Tx, taskID, resolution string, now time.Time) error {
	resolved, err := resolveAllCheckpointsLocalTx(ctx, tx, taskID, resolution, now)
	if err != nil {
		return err
	}
	if len(resolved) == 0 {
		return nil
	}
	lastCP := resolved[len(resolved)-1]
	return s.recordCheckpointOpTx(ctx, tx, taskID, &lastCP, true, resolution, &now)
}

// ResolveAllCheckpoints marks all unresolved checkpoints for taskID as resolved (used on abort/close/re-dispatch).
func (s *Store) ResolveAllCheckpoints(ctx context.Context, taskID, resolution string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	if err := s.resolveAllCheckpointsTx(ctx, tx, taskID, resolution, time.Now().UTC()); err != nil {
		return err
	}
	return s.commitTxWith(tx, func() {
		s.cacheResolveAllCheckpoints(taskID)
	})
}

// SaveBatchMerge atomically persists a merged batch task and archives its source subtasks in a single transaction,
// re-reading each subtask inside the transaction so concurrent edits are never overwritten.
func (s *Store) SaveBatchMerge(ctx context.Context, batch domain.Task, archivedSubs []domain.Task) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	now := time.Now().UTC()
	type aliasRec struct{ ak, ck, hlc string }
	var addedAliases []aliasRec
	saveOne := func(t *domain.Task) error {
		if t.CreatedAt.IsZero() {
			t.CreatedAt = now
		}
		t.UpdatedAt = now
		if t.WritebackStatus == "" {
			t.WritebackStatus = domain.WritebackNone
		}
		_, aliasedTo, aliasHLC, err := s.ensureUniqueTaskSyncKeyTx(ctx, tx, t)
		if err != nil {
			return err
		}
		if aliasedTo != "" {
			addedAliases = append(addedAliases, aliasRec{ak: t.SyncKey, ck: aliasedTo, hlc: aliasHLC})
		}
		stored := *t
		stored.Steps = nil
		stored.Attachments = nil
		stored.ActiveCheckpoint = nil
		stored.LiveScreen = ""
		raw, mErr := json.Marshal(stored)
		if mErr != nil {
			return mErr
		}
		_, eErr := tx.ExecContext(ctx, `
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
`, t.ID, string(t.Source), t.ExternalID, t.SyncKey, string(raw), string(t.Status), t.QueueOrder, string(t.WritebackStatus), t.CreatedAt.Format(time.RFC3339Nano), t.UpdatedAt.Format(time.RFC3339Nano))
		if eErr != nil {
			return eErr
		}
		if WriteOriginFromContext(ctx) == OriginLocal {
			return upsertTaskLocalRuntimeTx(ctx, tx, *t)
		}
		return nil
	}

	type subPair struct {
		before domain.Task
		after  domain.Task
	}
	pairs := make([]subPair, 0, len(archivedSubs))
	subSyncKeys := make([]string, 0, len(archivedSubs))
	for _, sub := range archivedSubs {
		var raw string
		qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, sub.ID).Scan(&raw)
		if qErr != nil {
			if errors.Is(qErr, sql.ErrNoRows) {
				return fmt.Errorf("子任务 %s 不存在，无法合并派发", sub.ID)
			}
			return qErr
		}
		var fresh domain.Task
		if err := json.Unmarshal([]byte(raw), &fresh); err != nil {
			return err
		}
		if fresh.ParentBatchID != "" {
			return fmt.Errorf("任务「%s」已合并到其他批处理中", fresh.Title)
		}
		if fresh.Status != domain.StatusInbox && fresh.Status != domain.StatusPaused && fresh.Status != domain.StatusFailed && fresh.Status != domain.StatusCancelled {
			return fmt.Errorf("任务「%s」当前状态为 %s，无法合并派发", fresh.Title, fresh.Status)
		}
		before := fresh
		subSyncKeys = append(subSyncKeys, ComputeTaskSyncKey(fresh))
		fresh.ParentBatchID = batch.ID
		fresh.Status = domain.StatusArchived
		fresh.QueueOrder = 0
		pairs = append(pairs, subPair{before: before, after: fresh})
	}

	// Assign deterministic order-independent sync_key for merged batch task.
	if strings.TrimSpace(batch.SyncKey) == "" && len(subSyncKeys) > 0 {
		batch.SyncKey = DeterministicBatchSyncKey(subSyncKeys)
	}
	if err := saveOne(&batch); err != nil {
		return err
	}
	for i := range pairs {
		if err := saveOne(&pairs[i].after); err != nil {
			return err
		}
		if err := s.resolveAllCheckpointsTx(ctx, tx, pairs[i].after.ID, "merged_into_batch", now); err != nil {
			return err
		}
		_, _ = tx.ExecContext(ctx, `DELETE FROM task_screens WHERE task_id = ?`, pairs[i].after.ID)
	}
	// Emit batch task ops BEFORE archived subtasks so remote peers always see the batch task
	// before subtasks reference its sync_key via parent_batch_id.
	if err := s.recordTaskOpsTx(ctx, tx, nil, batch); err != nil {
		return err
	}
	for i := range pairs {
		if err := s.recordTaskOpsTx(ctx, tx, &pairs[i].before, pairs[i].after); err != nil {
			return err
		}
	}
	return s.commitTxWith(tx, func() {
		s.taskCacheMu.Lock()
		s.taskCacheGen.Add(1)
		if s.taskCache.loaded {
			s.cachePutTaskLocked(batch)
			for i := range pairs {
				s.cachePutTaskLocked(pairs[i].after)
				s.cacheResolveAllCheckpointsLocked(pairs[i].after.ID)
				s.cachePutScreenLocked(pairs[i].after.ID, "")
			}
			for _, al := range addedAliases {
				s.cachePutAliasLocked(al.ak, al.ck, al.hlc)
			}
		}
		s.taskCacheMu.Unlock()
	})
}

// AppendSubtasksTx atomically appends pending inbox tasks into an active/queued/paused/review target task,
// archiving the appended child tasks with ParentBatchID = targetID and updating the target task in one transaction.
func (s *Store) AppendSubtasksTx(
	ctx context.Context,
	targetID string,
	addIDs []string,
	mutate func(target *domain.Task, added []domain.Task, existingSubs []domain.Task, now time.Time) error,
) (*domain.Task, []domain.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer s.rollbackTx(tx)
	now := time.Now().UTC()
	origin := WriteOriginFromContext(ctx)
	type aliasRec struct{ ak, ck, hlc string }
	var addedAliases []aliasRec

	readOne := func(id string) (*domain.Task, error) {
		var raw string
		qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, id).Scan(&raw)
		if qErr != nil {
			if errors.Is(qErr, sql.ErrNoRows) {
				return nil, nil
			}
			return nil, qErr
		}
		var t domain.Task
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return nil, err
		}
		return &t, nil
	}
	saveOne := func(t *domain.Task, prev *domain.Task) error {
		if t.CreatedAt.IsZero() {
			t.CreatedAt = now
		}
		t.UpdatedAt = now
		if t.WritebackStatus == "" {
			t.WritebackStatus = domain.WritebackNone
		}
		_, aliasedTo, aliasHLC, err := s.ensureUniqueTaskSyncKeyTx(ctx, tx, t)
		if err != nil {
			return err
		}
		if aliasedTo != "" {
			addedAliases = append(addedAliases, aliasRec{ak: t.SyncKey, ck: aliasedTo, hlc: aliasHLC})
		}
		stored := *t
		stored.Steps = nil
		stored.Attachments = nil
		stored.ActiveCheckpoint = nil
		stored.LiveScreen = ""
		raw, mErr := json.Marshal(stored)
		if mErr != nil {
			return mErr
		}
		_, eErr := tx.ExecContext(ctx, `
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
`, t.ID, string(t.Source), t.ExternalID, t.SyncKey, string(raw), string(t.Status), t.QueueOrder, string(t.WritebackStatus), t.CreatedAt.Format(time.RFC3339Nano), t.UpdatedAt.Format(time.RFC3339Nano))
		if eErr != nil {
			return eErr
		}
		if origin == OriginLocal {
			if err := upsertTaskLocalRuntimeTx(ctx, tx, *t); err != nil {
				return err
			}
			return s.recordTaskOpsTx(ctx, tx, prev, *t)
		}
		return nil
	}

	target, err := readOne(targetID)
	if err != nil {
		return nil, nil, err
	}
	if target == nil {
		return nil, nil, errors.New("目标任务不存在")
	}
	targetBefore := *target
	if strings.TrimSpace(target.ParentBatchID) != "" {
		return nil, nil, errors.New("该任务已归属于其他批处理，请直接操作对应的批处理主卡片")
	}
	switch target.Status {
	case domain.StatusRunning, domain.StatusQueued, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview:
	default:
		return nil, nil, fmt.Errorf("当前任务状态为「%s」，仅支持向执行中、排队中、卡点、已暂停或待验收任务追加待办", target.Status)
	}

	existing := map[string]bool{target.ID: true}
	for _, ref := range target.Subtasks {
		existing[strings.TrimSpace(ref.TaskID)] = true
	}

	added := make([]domain.Task, 0, len(addIDs))
	savedSubs := make([]domain.Task, 0, len(addIDs))
	seenAdd := map[string]bool{}
	for _, rawID := range addIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seenAdd[id] {
			continue
		}
		seenAdd[id] = true
		if id == target.ID {
			return nil, nil, errors.New("不能将任务追加到自身")
		}
		if existing[id] {
			continue
		}
		sub, rErr := readOne(id)
		if rErr != nil {
			return nil, nil, rErr
		}
		if sub == nil {
			return nil, nil, fmt.Errorf("待追加任务 %s 不存在", id)
		}
		if strings.TrimSpace(sub.ParentBatchID) != "" {
			return nil, nil, fmt.Errorf("任务「%s」已合并到其他批处理中", sub.Title)
		}
		if len(sub.Subtasks) > 0 {
			return nil, nil, fmt.Errorf("任务「%s」已是批处理任务，暂不支持嵌套追加", sub.Title)
		}
		if sub.Status != domain.StatusInbox {
			return nil, nil, fmt.Errorf("任务「%s」当前不是待派发状态，无法追加", sub.Title)
		}
		subSnap := *sub
		sub.ParentBatchID = target.ID
		sub.Status = domain.StatusArchived
		sub.QueueOrder = 0
		sub.Pinned = false
		if err := saveOne(sub, &subSnap); err != nil {
			return nil, nil, err
		}
		if err := s.resolveAllCheckpointsTx(ctx, tx, sub.ID, "appended_into_batch", now); err != nil {
			return nil, nil, err
		}
		_, _ = tx.ExecContext(ctx, `DELETE FROM task_screens WHERE task_id = ?`, sub.ID)
		savedSubs = append(savedSubs, *sub)
		added = append(added, subSnap)
		existing[id] = true
	}
	if len(added) == 0 {
		return nil, nil, errors.New("没有可追加的待办任务")
	}

	existingSubs := make([]domain.Task, 0, len(target.Subtasks))
	for _, ref := range target.Subtasks {
		if ref.IsHost || strings.TrimSpace(ref.TaskID) == target.ID {
			continue
		}
		if subTask, gErr := readOne(strings.TrimSpace(ref.TaskID)); gErr == nil && subTask != nil {
			existingSubs = append(existingSubs, *subTask)
		}
	}

	if mutate != nil {
		if err := mutate(target, added, existingSubs, now); err != nil {
			return nil, nil, err
		}
	}
	if err := saveOne(target, &targetBefore); err != nil {
		return nil, nil, err
	}
	if err := s.commitTxWith(tx, func() {
		s.taskCacheMu.Lock()
		s.taskCacheGen.Add(1)
		if s.taskCache.loaded {
			s.cachePutTaskLocked(*target)
			for i := range savedSubs {
				s.cachePutTaskLocked(savedSubs[i])
				s.cacheResolveAllCheckpointsLocked(savedSubs[i].ID)
				s.cachePutScreenLocked(savedSubs[i].ID, "")
			}
			for _, al := range addedAliases {
				s.cachePutAliasLocked(al.ak, al.ck, al.hlc)
			}
		}
		s.taskCacheMu.Unlock()
	}); err != nil {
		return nil, nil, err
	}
	return target, added, nil
}

// RemoveSubtaskTx atomically removes one non-host subtask from an active/queued/paused/review batch task,
// restoring the removed child task cleanly back to StatusInbox and updating the parent task in one transaction.
func (s *Store) RemoveSubtaskTx(
	ctx context.Context,
	targetID string,
	subID string,
	mutate func(target *domain.Task, removed domain.BatchSubtask, remainingSubs []domain.Task, now time.Time) error,
) (*domain.Task, domain.BatchSubtask, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, domain.BatchSubtask{}, err
	}
	defer s.rollbackTx(tx)
	now := time.Now().UTC()
	origin := WriteOriginFromContext(ctx)
	type aliasRec struct{ ak, ck, hlc string }
	var addedAliases []aliasRec

	readOne := func(id string) (*domain.Task, error) {
		var raw string
		qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, id).Scan(&raw)
		if qErr != nil {
			if errors.Is(qErr, sql.ErrNoRows) {
				return nil, nil
			}
			return nil, qErr
		}
		var t domain.Task
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return nil, err
		}
		return &t, nil
	}
	saveOne := func(t *domain.Task, prev *domain.Task) error {
		if t.CreatedAt.IsZero() {
			t.CreatedAt = now
		}
		t.UpdatedAt = now
		if t.WritebackStatus == "" {
			t.WritebackStatus = domain.WritebackNone
		}
		_, aliasedTo, aliasHLC, err := s.ensureUniqueTaskSyncKeyTx(ctx, tx, t)
		if err != nil {
			return err
		}
		if aliasedTo != "" {
			addedAliases = append(addedAliases, aliasRec{ak: t.SyncKey, ck: aliasedTo, hlc: aliasHLC})
		}
		stored := *t
		stored.Steps = nil
		stored.Attachments = nil
		stored.ActiveCheckpoint = nil
		stored.LiveScreen = ""
		raw, mErr := json.Marshal(stored)
		if mErr != nil {
			return mErr
		}
		_, eErr := tx.ExecContext(ctx, `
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
`, t.ID, string(t.Source), t.ExternalID, t.SyncKey, string(raw), string(t.Status), t.QueueOrder, string(t.WritebackStatus), t.CreatedAt.Format(time.RFC3339Nano), t.UpdatedAt.Format(time.RFC3339Nano))
		if eErr != nil {
			return eErr
		}
		if origin == OriginLocal {
			if err := upsertTaskLocalRuntimeTx(ctx, tx, *t); err != nil {
				return err
			}
			return s.recordTaskOpsTx(ctx, tx, prev, *t)
		}
		return nil
	}

	target, err := readOne(targetID)
	if err != nil {
		return nil, domain.BatchSubtask{}, err
	}
	if target == nil {
		return nil, domain.BatchSubtask{}, errors.New("目标任务不存在")
	}
	targetBefore := *target
	switch target.Status {
	case domain.StatusRunning, domain.StatusQueued, domain.StatusNeedsMe, domain.StatusPaused, domain.StatusReview:
	default:
		return nil, domain.BatchSubtask{}, fmt.Errorf("当前任务状态为「%s」，不支持移出子任务", target.Status)
	}
	if len(target.Subtasks) == 0 {
		return nil, domain.BatchSubtask{}, errors.New("当前任务不是多子项任务，没有可移出的子任务")
	}

	subID = strings.TrimSpace(subID)
	foundIdx := -1
	for i, ref := range target.Subtasks {
		if strings.TrimSpace(ref.TaskID) == subID {
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		return nil, domain.BatchSubtask{}, errors.New("该子任务不在当前执行清单中")
	}
	removed := target.Subtasks[foundIdx]
	if removed.IsHost || strings.TrimSpace(removed.TaskID) == target.ID {
		return nil, domain.BatchSubtask{}, errors.New("当前主任务正在承载运行会话，不支持直接移出；如需停止请中止任务")
	}
	if len(target.Subtasks) <= 1 {
		return nil, domain.BatchSubtask{}, errors.New("批处理至少保留 1 个执行子项；如需全部停止请直接中止或撤回任务")
	}

	// Restore removed child subtask cleanly back to StatusInbox if still bound to this parent.
	child, rErr := readOne(subID)
	if rErr != nil {
		return nil, domain.BatchSubtask{}, rErr
	}
	var restoredChild *domain.Task
	if child != nil && child.ParentBatchID == target.ID {
		childBefore := *child
		child.Status = domain.StatusInbox
		child.ParentBatchID = ""
		child.Phase = ""
		child.CompletedAt = nil
		child.QueueOrder = 0
		child.Pinned = false
		child.ManuallyArchived = false
		if err := saveOne(child, &childBefore); err != nil {
			return nil, domain.BatchSubtask{}, err
		}
		restoredChild = child
	}

	remainingRefs := make([]domain.BatchSubtask, 0, len(target.Subtasks)-1)
	remainingSubs := make([]domain.Task, 0, len(target.Subtasks)-1)
	for i, ref := range target.Subtasks {
		if i == foundIdx {
			continue
		}
		remainingRefs = append(remainingRefs, ref)
		if !ref.IsHost && strings.TrimSpace(ref.TaskID) != target.ID {
			if subTask, gErr := readOne(strings.TrimSpace(ref.TaskID)); gErr == nil && subTask != nil {
				remainingSubs = append(remainingSubs, *subTask)
			}
		}
	}
	target.Subtasks = remainingRefs

	if mutate != nil {
		if err := mutate(target, removed, remainingSubs, now); err != nil {
			return nil, domain.BatchSubtask{}, err
		}
	}
	if err := saveOne(target, &targetBefore); err != nil {
		return nil, domain.BatchSubtask{}, err
	}
	if err := s.commitTxWith(tx, func() {
		s.taskCacheMu.Lock()
		s.taskCacheGen.Add(1)
		if s.taskCache.loaded {
			s.cachePutTaskLocked(*target)
			if restoredChild != nil {
				s.cachePutTaskLocked(*restoredChild)
			}
			for _, al := range addedAliases {
				s.cachePutAliasLocked(al.ak, al.ck, al.hlc)
			}
		}
		s.taskCacheMu.Unlock()
	}); err != nil {
		return nil, domain.BatchSubtask{}, err
	}
	return target, removed, nil
}

// ListSteps returns the most recent `limit` steps for a task in chronological order.
func (s *Store) ListSteps(ctx context.Context, taskID string, limit int) ([]domain.StepEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, task_id, run_id, ts, kind, title, diff, raw, created_at FROM (
	SELECT id, task_id, run_id, ts, kind, title, diff, raw, created_at
	FROM task_steps WHERE task_id = ? ORDER BY id DESC LIMIT ?
) ORDER BY id ASC
`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.StepEvent
	for rows.Next() {
		var st domain.StepEvent
		var tsStr string
		if err := rows.Scan(&st.ID, &st.TaskID, &st.RunID, &st.Timestamp, &st.Kind, &st.Title, &st.Diff, &st.Raw, &tsStr); err != nil {
			return nil, err
		}
		st.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsStr)
		out = append(out, st)
	}
	return out, rows.Err()
}

// ClearTaskSteps deletes persisted execution trace steps for a task so a reset-to-inbox task starts fresh.
func (s *Store) ClearTaskSteps(ctx context.Context, taskID string) error {
	if taskID == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_steps WHERE task_id = ?`, taskID); err != nil {
		return err
	}
	return s.commitTxWith(tx, func() {
		s.cacheClearSteps(taskID)
	})
}

// ReplaceTaskStepsFromSync inserts synced execution steps when local task_steps is empty for taskID,
// updating taskCache and mutationSeq cleanly without re-emitting sync ops.
func (s *Store) ReplaceTaskStepsFromSync(ctx context.Context, taskID string, steps []domain.StepEvent) error {
	return s.replaceTaskStepsFromSync(ctx, taskID, steps, false)
}

// ForceReplaceTaskStepsFromSync atomically replaces task_steps (and updates FTS5 via SQLite triggers,
// in-memory taskCache, and MutationSeq) even when existing steps > 0, so synced steps refresh whenever
// StepsBlobSHA256 changes.
func (s *Store) ForceReplaceTaskStepsFromSync(ctx context.Context, taskID string, steps []domain.StepEvent) error {
	return s.replaceTaskStepsFromSync(ctx, taskID, steps, true)
}

func (s *Store) replaceTaskStepsFromSync(ctx context.Context, taskID string, steps []domain.StepEvent, force bool) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || len(steps) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin replace task steps from sync: %w", err)
	}
	defer s.rollbackTx(tx)

	if force {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_steps WHERE task_id = ?`, taskID); err != nil {
			return fmt.Errorf("store: delete existing task steps: %w", err)
		}
	} else {
		var existing int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_steps WHERE task_id = ?`, taskID).Scan(&existing); err != nil {
			return fmt.Errorf("store: count existing task steps: %w", err)
		}
		if existing > 0 {
			return nil
		}
	}

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO task_steps(task_id, run_id, ts, kind, title, diff, raw, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
`)
	if err != nil {
		return fmt.Errorf("store: prepare replace task steps: %w", err)
	}
	defer stmt.Close()

	now := time.Now().UTC()
	inserted := make([]domain.StepEvent, 0, len(steps))
	for _, st := range steps {
		st.TaskID = taskID
		if st.CreatedAt.IsZero() {
			st.CreatedAt = now
		}
		if st.Timestamp == "" {
			st.Timestamp = st.CreatedAt.Local().Format("15:04:05")
		}
		if len(st.Raw) > 16384 {
			r := []rune(st.Raw)
			if len(r) > 4096 {
				st.Raw = string(r[:4096]) + "…"
			}
		}
		res, err := stmt.ExecContext(ctx, st.TaskID, st.RunID, st.Timestamp, st.Kind, st.Title, st.Diff, st.Raw, st.CreatedAt.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return fmt.Errorf("store: insert synced task step: %w", err)
		}
		id, _ := res.LastInsertId()
		st.ID = id
		inserted = append(inserted, st)
	}
	return s.commitTxWith(tx, func() {
		s.cacheReplaceSteps(taskID, inserted)
	})
}

// SaveCheckpoint inserts or updates a human-in-the-loop checkpoint.
func (s *Store) SaveCheckpoint(ctx context.Context, cp domain.Checkpoint) error {
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	b, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	resolved := 0
	if cp.ResolvedAt != nil {
		resolved = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO task_checkpoints(id, task_id, run_id, payload_json, resolved, created_at)
VALUES(?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET payload_json=excluded.payload_json, resolved=excluded.resolved
`, cp.ID, cp.TaskID, cp.RunID, string(b), resolved, cp.CreatedAt.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if err := s.recordCheckpointOpTx(ctx, tx, cp.TaskID, &cp, resolved != 0, cp.Resolution, cp.ResolvedAt); err != nil {
		return err
	}
	return s.commitTxWith(tx, func() {
		s.cachePutCheckpoint(cp)
	})
}

// ActiveCheckpoint returns the oldest unresolved checkpoint for a task (FIFO serial queue per §4.5).
func (s *Store) ActiveCheckpoint(ctx context.Context, taskID string) (*domain.Checkpoint, error) {
	if taskID == "" {
		return nil, nil
	}
	var out *domain.Checkpoint
	if err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		if cps := st.unresolvedCPs[taskID]; len(cps) > 0 {
			out = cloneCheckpointPtr(cps[0])
		}
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// SaveAttachment persists a task attachment record.
func (s *Store) SaveAttachment(ctx context.Context, att domain.Attachment) error {
	if att.CreatedAt.IsZero() {
		att.CreatedAt = time.Now().UTC()
	}
	deliv := 0
	if att.Delivered {
		deliv = 1
	}
	blobSHA := strings.ToLower(strings.TrimSpace(att.BlobSHA256))
	if blobSHA == "" {
		if h, ok := fileContentSHA256(att.StoredPath); ok {
			blobSHA = h
		}
	}
	if blobSHA == "" {
		blobSHA = extractSHA256FromToken(att.StoredPath)
	}
	if blobSHA == "" {
		blobSHA = extractSHA256FromToken(att.ID)
	}
	att.BlobSHA256 = blobSHA

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO task_attachments(id, task_id, name, stored_path, size_bytes, mime_type, delivered, blob_sha256, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	delivered=excluded.delivered,
	stored_path=CASE WHEN excluded.stored_path != '' THEN excluded.stored_path ELSE task_attachments.stored_path END,
	blob_sha256=CASE WHEN excluded.blob_sha256 != '' THEN excluded.blob_sha256 ELSE task_attachments.blob_sha256 END
`, att.ID, att.TaskID, att.Name, att.StoredPath, att.SizeBytes, att.MimeType, deliv, blobSHA, att.CreatedAt.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if err := s.recordAttachmentBlobRefOpTx(ctx, tx, att, blobSHA, "set"); err != nil {
		return err
	}
	return s.commitTxWith(tx, func() {
		s.cachePutAttachment(att)
	})
}

// ListAttachments returns all attachments associated with a task.
func (s *Store) ListAttachments(ctx context.Context, taskID string) ([]domain.Attachment, error) {
	if taskID == "" {
		return nil, nil
	}
	var out []domain.Attachment
	if err := s.withTaskCache(ctx, false, func(st *taskCacheState) {
		if atts := st.attachmentsByTask[taskID]; len(atts) > 0 {
			out = cloneAttachments(atts)
		}
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteAttachment removes an attachment record from SQLite and returns the removed metadata.
func (s *Store) DeleteAttachment(ctx context.Context, taskID, attachmentID string) (domain.Attachment, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Attachment{}, false, err
	}
	defer s.rollbackTx(tx)

	var a domain.Attachment
	var deliv int
	var ts string
	err = tx.QueryRowContext(ctx, `
SELECT id, task_id, name, stored_path, size_bytes, mime_type, delivered, blob_sha256, created_at
FROM task_attachments WHERE task_id = ? AND id = ?
`, taskID, attachmentID).Scan(&a.ID, &a.TaskID, &a.Name, &a.StoredPath, &a.SizeBytes, &a.MimeType, &deliv, &a.BlobSHA256, &ts)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Attachment{}, false, nil
		}
		return domain.Attachment{}, false, err
	}
	a.Delivered = deliv != 0
	a.CreatedAt, _ = time.Parse(time.RFC3339Nano, ts)
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_attachments WHERE task_id = ? AND id = ?`, taskID, attachmentID); err != nil {
		return domain.Attachment{}, false, err
	}
	if err := s.recordAttachmentBlobRefOpTx(ctx, tx, a, a.BlobSHA256, "remove"); err != nil {
		return domain.Attachment{}, false, err
	}
	if err := s.commitTxWith(tx, func() {
		s.cacheDeleteAttachment(taskID, attachmentID)
	}); err != nil {
		return domain.Attachment{}, false, err
	}
	return a, true, nil
}

// UpdateAttachmentStoredPath updates the local stored_path of an attachment after on-demand blob download
// without emitting a sync op (stored_path is strictly machine-local).
func (s *Store) UpdateAttachmentStoredPath(ctx context.Context, attachmentID, storedPath string) error {
	attachmentID = strings.TrimSpace(attachmentID)
	if attachmentID == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	if _, err := tx.ExecContext(ctx, `UPDATE task_attachments SET stored_path = ? WHERE id = ?`, storedPath, attachmentID); err != nil {
		return err
	}
	return s.commitTxWith(tx, func() {
		s.cacheUpdateAttachmentStoredPath(attachmentID, storedPath)
	})
}

// ListUploadableAttachments returns recent non-archived local attachments eligible for encrypted blob upload.
func (s *Store) ListUploadableAttachments(ctx context.Context, maxAgeDays int, maxSizeBytes int64) ([]domain.Attachment, error) {
	if maxAgeDays <= 0 {
		maxAgeDays = domain.DefaultAttachmentAgeDays
	}
	cutoff := time.Now().UTC().Add(-time.Duration(maxAgeDays) * 24 * time.Hour)
	rows, err := s.rdb().QueryContext(ctx, `
SELECT a.id, a.task_id, a.name, a.stored_path, a.size_bytes, a.mime_type, a.delivered, a.blob_sha256, a.created_at
FROM task_attachments a
INNER JOIN tasks t ON t.id = a.task_id
WHERE t.status != 'archived'
  AND a.blob_sha256 != ''
  AND a.stored_path != ''
ORDER BY a.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Attachment
	for rows.Next() {
		var a domain.Attachment
		var deliv int
		var ts string
		if err := rows.Scan(&a.ID, &a.TaskID, &a.Name, &a.StoredPath, &a.SizeBytes, &a.MimeType, &deliv, &a.BlobSHA256, &ts); err != nil {
			continue
		}
		a.Delivered = deliv != 0
		a.CreatedAt, _ = time.Parse(time.RFC3339Nano, ts)
		if !a.CreatedAt.IsZero() && a.CreatedAt.Before(cutoff) {
			continue
		}
		if maxSizeBytes > 0 && a.SizeBytes > maxSizeBytes {
			continue
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// HasWritebackKey checks idempotency ledger before executing a writeback (§4.7 / F4).
func (s *Store) HasWritebackKey(ctx context.Context, key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	var dummy string
	err := s.rdb().QueryRowContext(ctx, `SELECT idempotency_key FROM writeback_ledger WHERE idempotency_key = ?`, key).Scan(&dummy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// HasRecentWritebackKey returns true if key exists in writeback_ledger and was recorded within window.
// If window <= 0, falls back to permanent existence check (HasWritebackKey).
func (s *Store) HasRecentWritebackKey(ctx context.Context, key string, window time.Duration) (bool, error) {
	if key == "" {
		return false, nil
	}
	if window <= 0 {
		return s.HasWritebackKey(ctx, key)
	}
	var createdStr string
	err := s.rdb().QueryRowContext(ctx, `SELECT created_at FROM writeback_ledger WHERE idempotency_key = ?`, key).Scan(&createdStr)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ts, pErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(createdStr))
	if pErr != nil {
		ts, pErr = time.Parse(time.RFC3339, strings.TrimSpace(createdStr))
	}
	if pErr != nil {
		return true, nil
	}
	return time.Since(ts) < window, nil
}

// RecordWritebackSuccess records a completed writeback key to guarantee idempotency.
func (s *Store) RecordWritebackSuccess(ctx context.Context, key, taskID string, src domain.SourceKind, extID, content string) error {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	_, err = tx.ExecContext(ctx, `
INSERT OR REPLACE INTO writeback_ledger(idempotency_key, task_id, source, external_id, content, created_at)
VALUES(?, ?, ?, ?, ?, ?)
`, key, taskID, string(src), extID, content, now.Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if err := s.recordWritebackOpTx(ctx, tx, key, taskID, src, extID, content, now); err != nil {
		return err
	}
	return s.commitTx(tx)
}

// DeleteWritebackKey removes a single idempotency key from writeback_ledger (used when removing a split child so re-splitting is allowed).
func (s *Store) DeleteWritebackKey(ctx context.Context, taskID, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	if _, err := tx.ExecContext(ctx, `DELETE FROM writeback_ledger WHERE idempotency_key = ?`, key); err != nil {
		return err
	}
	if err := s.recordWritebackDeleteOpsTx(ctx, tx, strings.TrimSpace(taskID), []string{key}); err != nil {
		return err
	}
	return s.commitTx(tx)
}

// DeleteWritebackKeysForTask clears recorded writeback idempotency keys for a task (used when resetting to inbox or reopening).
func (s *Store) DeleteWritebackKeysForTask(ctx context.Context, taskID string) error {
	if taskID == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	var deletedKeys []string
	if rows, qErr := tx.QueryContext(ctx, `SELECT idempotency_key FROM writeback_ledger WHERE task_id = ?`, taskID); qErr == nil {
		for rows.Next() {
			var k string
			if rows.Scan(&k) == nil && k != "" {
				deletedKeys = append(deletedKeys, k)
			}
		}
		_ = rows.Close()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM writeback_ledger WHERE task_id = ?`, taskID); err != nil {
		return err
	}
	if err := s.recordWritebackDeleteOpsTx(ctx, tx, taskID, deletedKeys); err != nil {
		return err
	}
	return s.commitTx(tx)
}

// DeleteTask permanently deletes a task and its cascaded child rows (steps, checkpoints, attachments, screens)
// plus writeback ledger entries inside a single SQLite transaction. If guard is non-nil, it is evaluated
// inside the write transaction against the latest task state before deleting (preventing TOCTOU races).
// When recordTombstone is true and the task originated from an external source, it also records a tombstone
// so future sync cycles will not re-import it.
// Returns the deleted task snapshot and any stored attachment file paths for best-effort disk cleanup.
func (s *Store) DeleteTask(ctx context.Context, taskID string, recordTombstone bool, guard func(*domain.Task) error) (*domain.Task, []string, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("store: begin delete task %s: %w", taskID, err)
	}
	defer s.rollbackTx(tx)

	var raw string
	err = tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, taskID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("store: load task for delete %s: %w", taskID, err)
	}
	var task domain.Task
	if uErr := json.Unmarshal([]byte(raw), &task); uErr != nil {
		return nil, nil, fmt.Errorf("store: decode task for delete %s: %w", taskID, uErr)
	}
	if guard != nil {
		if gErr := guard(&task); gErr != nil {
			return nil, nil, gErr
		}
	}

	var attPaths []string
	attRows, aErr := tx.QueryContext(ctx, `SELECT stored_path FROM task_attachments WHERE task_id = ?`, taskID)
	if aErr == nil {
		for attRows.Next() {
			var p string
			if err := attRows.Scan(&p); err == nil && strings.TrimSpace(p) != "" {
				attPaths = append(attPaths, p)
			}
		}
		_ = attRows.Close()
	}

	now := time.Now().UTC()
	if recordTombstone {
		taskSyncKey := ComputeTaskSyncKey(task)
		var otherSameCanonical int
		if strings.TrimSpace(taskSyncKey) != "" {
			_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE sync_key = ? AND id != ?`, taskSyncKey, taskID).Scan(&otherSameCanonical)
		}
		if otherSameCanonical == 0 && strings.TrimSpace(task.DingTalkAnchor) != "" {
			anchorKey := strings.TrimSpace(task.DingTalkAnchor)
			if !strings.HasPrefix(anchorKey, "dingtalk:") {
				anchorKey = "dingtalk:" + anchorKey
			}
			if anchorKey != taskSyncKey {
				_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE sync_key = ? AND id != ?`, anchorKey, taskID).Scan(&otherSameCanonical)
			}
		}
		if task.Source != domain.SourceLocal && strings.TrimSpace(task.ExternalID) != "" {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO deleted_task_tombstones(source, external_id, deleted_at) VALUES(?, ?, ?)
ON CONFLICT(source, external_id) DO UPDATE SET deleted_at = excluded.deleted_at
`, string(task.Source), strings.TrimSpace(task.ExternalID), now.Format(time.RFC3339Nano)); err != nil {
				return nil, nil, fmt.Errorf("store: record deleted tombstone %s: %w", taskID, err)
			}
			s.deletedExtTombstonesPlus1.Store(0)
		}
		// Never emit a global sync tombstone when another surviving task row still owns the exact same sync_key
		// or DingTalkAnchor (e.g. local duplicate cleanup), otherwise peers would delete their canonical surviving copy!
		if otherSameCanonical == 0 {
			if err := s.recordTombstoneAndOpTx(ctx, tx, "task", taskSyncKey, now); err != nil {
				return nil, nil, fmt.Errorf("store: record sync tombstone %s: %w", taskID, err)
			}
		}
	}

	var deletedWBKeys []string
	if wbRows, wErr := tx.QueryContext(ctx, `SELECT idempotency_key FROM writeback_ledger WHERE task_id = ?`, taskID); wErr == nil {
		for wbRows.Next() {
			var k string
			if wbRows.Scan(&k) == nil && k != "" {
				deletedWBKeys = append(deletedWBKeys, k)
			}
		}
		_ = wbRows.Close()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM writeback_ledger WHERE task_id = ?`, taskID); err != nil {
		return nil, nil, fmt.Errorf("store: delete writeback ledger %s: %w", taskID, err)
	}
	if len(deletedWBKeys) > 0 {
		if err := s.recordWritebackDeleteOpsTx(ctx, tx, taskID, deletedWBKeys); err != nil {
			return nil, nil, fmt.Errorf("store: record writeback delete ops %s: %w", taskID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, taskID); err != nil {
		return nil, nil, fmt.Errorf("store: delete task %s: %w", taskID, err)
	}
	if err := s.commitTxWith(tx, func() {
		s.cacheDeleteTask(taskID)
	}); err != nil {
		return nil, nil, fmt.Errorf("store: commit delete task %s: %w", taskID, err)
	}
	return &task, attPaths, nil
}

// RecordLocalExternalDeleteTombstone records a local-only external_id deletion marker (without emitting
// a distributed sync_tombstones op) so dedup cleanup prevents re-importing a losing external ID without
// deleting the surviving canonical task across peers that share the same DingTalk sync_key.
func (s *Store) RecordLocalExternalDeleteTombstone(ctx context.Context, source domain.SourceKind, externalID string) error {
	externalID = strings.TrimSpace(externalID)
	if source == "" || source == domain.SourceLocal || externalID == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO deleted_task_tombstones(source, external_id, deleted_at) VALUES(?, ?, ?)
ON CONFLICT(source, external_id) DO UPDATE SET deleted_at = excluded.deleted_at
`, string(source), externalID, time.Now().UTC().Format(time.RFC3339Nano))
	if err == nil {
		s.deletedExtTombstonesPlus1.Store(0)
		s.bumpMutation()
	}
	return err
}

// IsExternalTaskDeleted reports whether an external (source, external_id) pair was explicitly deleted locally
// so periodic source synchronization will not silently resurrect it. Mirrors FindByExternalID by matching
// across dida365 and dingtalk_dida pairs that share the same Dida task external_id.
func (s *Store) IsExternalTaskDeleted(ctx context.Context, source domain.SourceKind, externalID string) (bool, error) {
	ext := strings.TrimSpace(externalID)
	if source == domain.SourceLocal || ext == "" {
		return false, nil
	}
	if s.deletedExtTombstonesPlus1.Load() == 1 {
		return false, nil
	}
	var cnt int
	var err error
	if source == domain.SourceDida || source == domain.SourceDingTalkDida {
		err = s.rdb().QueryRowContext(ctx, `
SELECT COUNT(*) FROM deleted_task_tombstones WHERE source IN (?, ?) AND external_id = ?
`, string(domain.SourceDida), string(domain.SourceDingTalkDida), ext).Scan(&cnt)
	} else {
		err = s.rdb().QueryRowContext(ctx, `
SELECT COUNT(*) FROM deleted_task_tombstones WHERE source = ? AND external_id = ?
`, string(source), ext).Scan(&cnt)
	}
	return cnt > 0, err
}

// HasPendingOrFailedWritebacks reports whether any completed task has pending/failed writeback (§4.8).
func (s *Store) HasPendingOrFailedWritebacks(ctx context.Context) (bool, error) {
	s.taskCacheMu.RLock()
	if s.taskCache.loaded {
		for _, t := range s.taskCache.byID {
			if t.Status == domain.StatusDone && (t.WritebackStatus == domain.WritebackPending || t.WritebackStatus == domain.WritebackFailed) {
				s.taskCacheMu.RUnlock()
				return true, nil
			}
		}
		s.taskCacheMu.RUnlock()
		return false, nil
	}
	s.taskCacheMu.RUnlock()

	var cnt int
	err := s.rdb().QueryRowContext(ctx, `
SELECT COUNT(*) FROM tasks WHERE status = 'done' AND writeback_status IN ('pending', 'failed')
`).Scan(&cnt)
	return cnt > 0, err
}

// GetKV retrieves a string value by key from kv_settings (returns "", nil if not found).
func (s *Store) GetKV(ctx context.Context, key string) (string, error) {
	if strings.TrimSpace(key) == "" {
		return "", nil
	}
	var val string
	err := s.rdb().QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

// SetKV upserts a string value by key in kv_settings.
func (s *Store) SetKV(ctx context.Context, key, val string) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	if key == "app_settings" {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	var prevVal string
	if qErr := tx.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = ?`, key).Scan(&prevVal); qErr == nil && prevVal == val {
		return nil
	} else if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
		return qErr
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES(?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at
`, key, val, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if err := s.recordSharedKVOpTx(ctx, tx, key, val); err != nil {
		return err
	}
	var postCommit func()
	if key == "app_settings" {
		postCommit = s.invalidateSettingsCache
	}
	if err := s.commitTxWith(tx, postCommit); err != nil {
		return err
	}
	return nil
}

func quoteFTS5TrigramTerm(term string) string {
	term = strings.ReplaceAll(term, "\x00", "")
	return `"` + strings.ReplaceAll(term, `"`, `""`) + `"`
}

func isFTS5QuerySyntaxError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "fts5: syntax error") ||
		strings.Contains(msg, "malformed match expression") ||
		strings.Contains(msg, "unterminated string") ||
		strings.Contains(msg, "fts5: unknown special query")
}

func formatTaskStepSearchSnippet(title, raw, diff string) string {
	var parts []string
	if t := strings.TrimSpace(title); t != "" {
		parts = append(parts, t)
	}
	if r := strings.TrimSpace(raw); r != "" {
		r = truncateUTF8(r, 1200)
		parts = append(parts, r)
	}
	if d := strings.TrimSpace(diff); d != "" && len(parts) < 2 {
		d = truncateUTF8(d, 800)
		parts = append(parts, d)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " | ")
}

// SearchTaskLogs performs a fast, bounded FTS5 trigram search (with LIKE fallback for 1-2 rune queries)
// across task_steps and task_screens (including archived tasks) so GlobalSearch never hydrates full
// step histories for every task.
func (s *Store) SearchTaskLogs(ctx context.Context, term string, limit int) (map[string][]string, error) {
	term = strings.TrimSpace(term)
	if term == "" {
		return nil, nil
	}
	return s.SearchTaskLogsMulti(ctx, []string{term}, limit)
}

// SearchTaskLogsMulti searches task_steps and task_screens for up to 4 distinct terms,
// combining >=3-rune terms into one FTS5 trigram OR query and falling back cleanly to bounded
// LIKE queries for 1-2 rune terms, with per-task SQL caps to prevent LIMIT starvation.
func (s *Store) SearchTaskLogsMulti(ctx context.Context, terms []string, limit int) (map[string][]string, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > 400 {
		limit = 200
	}

	var ftsTerms []string
	var shortTerms []string
	seenNorm := make(map[string]bool, 4)
	for _, raw := range terms {
		t := strings.TrimSpace(strings.ReplaceAll(raw, "\x00", ""))
		if t == "" {
			continue
		}
		norm := strings.ToLower(t)
		if seenNorm[norm] {
			continue
		}
		seenNorm[norm] = true
		if len([]rune(t)) >= 3 {
			ftsTerms = append(ftsTerms, t)
		} else {
			shortTerms = append(shortTerms, t)
		}
		if len(seenNorm) >= 4 {
			break
		}
	}
	if len(ftsTerms) == 0 && len(shortTerms) == 0 {
		return nil, nil
	}

	out := make(map[string][]string)
	stepCounts := make(map[string]int)
	seenSnippets := make(map[string]map[string]bool)
	appendStepSnippet := func(tid, snippet string) {
		if snippet == "" || stepCounts[tid] >= 4 {
			return
		}
		if seenSnippets[tid] == nil {
			seenSnippets[tid] = make(map[string]bool, 4)
		}
		if seenSnippets[tid][snippet] {
			return
		}
		seenSnippets[tid][snippet] = true
		stepCounts[tid]++
		out[tid] = append(out[tid], snippet)
	}
	seenScreen := make(map[string]bool)
	appendScreenSnippet := func(tid, scr string) {
		trimmed := strings.TrimSpace(scr)
		if trimmed == "" || seenScreen[tid] {
			return
		}
		seenScreen[tid] = true
		out[tid] = append(out[tid], truncateUTF8(trimmed, 1200))
	}

	stepLikeTerms := append([]string(nil), shortTerms...)
	scrLikeTerms := append([]string(nil), shortTerms...)

	// 1. FTS5 trigram path for >=3-rune terms (gracefully falls back to bounded LIKE on FTS5 syntax errors)
	if len(ftsTerms) > 0 {
		ftsParts := make([]string, len(ftsTerms))
		for i, t := range ftsTerms {
			ftsParts[i] = quoteFTS5TrigramTerm(t)
		}
		matchExpr := strings.Join(ftsParts, " OR ")

		ftsFallback := false
		rows, err := s.rdb().QueryContext(ctx, `
SELECT task_id, title, raw, diff FROM (
	SELECT s.task_id, s.title, s.raw, s.diff, s.id,
	       ROW_NUMBER() OVER (PARTITION BY s.task_id ORDER BY s.id DESC) AS rn
	FROM task_steps_fts f
	JOIN task_steps s ON s.id = f.rowid
	WHERE task_steps_fts MATCH ?
) WHERE rn <= 4
ORDER BY id DESC LIMIT ?
`, matchExpr, limit)
		if err != nil {
			if isFTS5QuerySyntaxError(err) {
				stepLikeTerms = append(stepLikeTerms, ftsTerms...)
				scrLikeTerms = append(scrLikeTerms, ftsTerms...)
				ftsFallback = true
			} else {
				return nil, fmt.Errorf("store: search task_steps fts5: %w", err)
			}
		} else {
			for rows.Next() {
				var tid, title, raw, diff string
				if err := rows.Scan(&tid, &title, &raw, &diff); err != nil {
					_ = rows.Close()
					return nil, fmt.Errorf("store: scan task_steps fts5: %w", err)
				}
				appendStepSnippet(tid, formatTaskStepSearchSnippet(title, raw, diff))
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("store: iterate task_steps fts5: %w", err)
			}
			_ = rows.Close()
		}

		if !ftsFallback {
			sRows, err := s.rdb().QueryContext(ctx, `
SELECT s.task_id, s.screen
FROM task_screens_fts f
JOIN task_screens s ON s.task_id = f.task_id
WHERE task_screens_fts MATCH ?
LIMIT ?
`, matchExpr, limit)
			if err != nil {
				if isFTS5QuerySyntaxError(err) {
					scrLikeTerms = append(scrLikeTerms, ftsTerms...)
				} else {
					return nil, fmt.Errorf("store: search task_screens fts5: %w", err)
				}
			} else {
				for sRows.Next() {
					var tid, scr string
					if err := sRows.Scan(&tid, &scr); err != nil {
						_ = sRows.Close()
						return nil, fmt.Errorf("store: scan task_screens fts5: %w", err)
					}
					appendScreenSnippet(tid, scr)
				}
				if err := sRows.Err(); err != nil {
					_ = sRows.Close()
					return nil, fmt.Errorf("store: iterate task_screens fts5: %w", err)
				}
				_ = sRows.Close()
			}
		}
	}

	// 2. Bounded LIKE fallback for 1-2 rune terms (and any FTS5 syntax-error fallback terms).
	// Bound to recent steps (title-only for short terms) and top-30 recent screens to prevent
	// full-table scans across 50k+ steps / 135+ multi-MB screens on 2-character Chinese queries.
	escaper := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	if len(stepLikeTerms) > 0 {
		stepConds := make([]string, 0, len(stepLikeTerms))
		stepArgs := make([]any, 0, len(stepLikeTerms)*2+1)
		for _, t := range stepLikeTerms {
			pat := "%" + escaper.Replace(strings.ToLower(t)) + "%"
			stepConds = append(stepConds, `(LOWER(title) LIKE ? ESCAPE '\' OR LOWER(raw) LIKE ? ESCAPE '\')`)
			stepArgs = append(stepArgs, pat, pat)
		}
		stepArgs = append(stepArgs, limit)

		stepSQL := `
SELECT task_id, title, raw, diff FROM (
	SELECT task_id, title, raw, diff, id,
	       ROW_NUMBER() OVER (PARTITION BY task_id ORDER BY id DESC) AS rn
	FROM (
		SELECT task_id, title, raw, diff, id
		FROM task_steps
		ORDER BY id DESC
		LIMIT 8000
	)
	WHERE ` + strings.Join(stepConds, " OR ") + `
) WHERE rn <= 4
ORDER BY id DESC LIMIT ?`
		rows, err := s.rdb().QueryContext(ctx, stepSQL, stepArgs...)
		if err != nil {
			return nil, fmt.Errorf("store: search task_steps like: %w", err)
		}
		for rows.Next() {
			var tid, title, raw, diff string
			if err := rows.Scan(&tid, &title, &raw, &diff); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("store: scan task_steps like: %w", err)
			}
			appendStepSnippet(tid, formatTaskStepSearchSnippet(title, raw, diff))
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: iterate task_steps like: %w", err)
		}
		_ = rows.Close()
	}

	if len(scrLikeTerms) > 0 {
		scrConds := make([]string, 0, len(scrLikeTerms))
		scrArgs := make([]any, 0, len(scrLikeTerms)+1)
		for _, t := range scrLikeTerms {
			pat := "%" + escaper.Replace(strings.ToLower(t)) + "%"
			scrConds = append(scrConds, `LOWER(screen) LIKE ? ESCAPE '\'`)
			scrArgs = append(scrArgs, pat)
		}
		scrArgs = append(scrArgs, limit)

		scrSQL := `
SELECT task_id, screen FROM (
	SELECT task_id, screen, updated_at
	FROM task_screens
	ORDER BY updated_at DESC
	LIMIT 30
) WHERE ` + strings.Join(scrConds, " OR ") + ` LIMIT ?`
		sRows, err := s.rdb().QueryContext(ctx, scrSQL, scrArgs...)
		if err != nil {
			return nil, fmt.Errorf("store: search task_screens like: %w", err)
		}
		for sRows.Next() {
			var tid, scr string
			if err := sRows.Scan(&tid, &scr); err != nil {
				_ = sRows.Close()
				return nil, fmt.Errorf("store: scan task_screens like: %w", err)
			}
			appendScreenSnippet(tid, scr)
		}
		if err := sRows.Err(); err != nil {
			_ = sRows.Close()
			return nil, fmt.Errorf("store: iterate task_screens like: %w", err)
		}
		_ = sRows.Close()
	}

	return out, nil
}

// =========================================================================
// Freeform AI Chat Persistence (chat_sessions / chat_messages)
// =========================================================================

const chatSortTimeLayout = "2006-01-02T15:04:05.000000000Z"

func (s *Store) ListChatSessions(ctx context.Context) ([]domain.ChatSession, error) {
	var out []domain.ChatSession
	err := s.withChatSessionCache(ctx, func(st *chatSessionCacheState) {
		out = make([]domain.ChatSession, len(st.ordered))
		for i := range st.ordered {
			out[i] = cloneChatSession(st.ordered[i])
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) GetChatSession(ctx context.Context, id string) (*domain.ChatSession, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	var out *domain.ChatSession
	err := s.withChatSessionCache(ctx, func(st *chatSessionCacheState) {
		if idx, ok := st.byID[id]; ok {
			cp := cloneChatSession(st.ordered[idx])
			out = &cp
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) SaveChatSession(ctx context.Context, sess domain.ChatSession) error {
	now := time.Now().UTC()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = now
	}
	sess.Running = false
	sess.SyncKey = ComputeChatSessionSyncKey(sess)
	raw, err := json.Marshal(sess)
	if err != nil {
		return err
	}
	pinnedInt := 0
	if sess.Pinned {
		pinnedInt = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	_, err = tx.ExecContext(ctx, `
INSERT INTO chat_sessions(id, pinned, updated_at, sync_key, payload_json)
VALUES(?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	pinned=excluded.pinned,
	updated_at=excluded.updated_at,
	sync_key=excluded.sync_key,
	payload_json=excluded.payload_json
`, sess.ID, pinnedInt, sess.UpdatedAt.UTC().Format(chatSortTimeLayout), sess.SyncKey, string(raw))
	if err != nil {
		return err
	}
	if err := s.recordChatSessionOpTx(ctx, tx, sess); err != nil {
		return err
	}
	return s.commitTxWith(tx, s.invalidateChatSessionsCache)
}

// UpdateChatSessionIfExists updates an existing chat session without ever resurrecting a deleted one.
func (s *Store) UpdateChatSessionIfExists(ctx context.Context, sess domain.ChatSession) (bool, error) {
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = time.Now().UTC()
	}
	sess.Running = false
	sess.SyncKey = ComputeChatSessionSyncKey(sess)
	raw, err := json.Marshal(sess)
	if err != nil {
		return false, err
	}
	pinnedInt := 0
	if sess.Pinned {
		pinnedInt = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer s.rollbackTx(tx)
	res, err := tx.ExecContext(ctx, `
UPDATE chat_sessions
SET pinned=?, updated_at=?, sync_key=?, payload_json=?
WHERE id=?
`, pinnedInt, sess.UpdatedAt.UTC().Format(chatSortTimeLayout), sess.SyncKey, string(raw), sess.ID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		if err := s.recordChatSessionOpTx(ctx, tx, sess); err != nil {
			return false, err
		}
		if err := s.commitTxWith(tx, s.invalidateChatSessionsCache); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := s.commitTx(tx); err != nil {
		return false, err
	}
	return false, nil
}

func (s *Store) DeleteChatSession(ctx context.Context, id string) error {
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
	err = tx.QueryRowContext(ctx, `SELECT sync_key FROM chat_sessions WHERE id=?`, id).Scan(&syncKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(syncKey) == "" {
		syncKey = "chat:" + id
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id=?`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM chat_sessions WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	if err := s.recordTombstoneAndOpTx(ctx, tx, "chat", syncKey, time.Now().UTC()); err != nil {
		return err
	}
	return s.commitTxWith(tx, s.invalidateChatSessionsCache)
}

func (s *Store) ListChatMessages(ctx context.Context, sessionID string, limit int) ([]domain.ChatMessage, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return []domain.ChatMessage{}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.rdb().QueryContext(ctx, `
SELECT payload_json FROM (
	SELECT created_at, payload_json FROM chat_messages
	WHERE session_id=?
	ORDER BY created_at DESC
	LIMIT ?
) ORDER BY created_at ASC
`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.ChatMessage, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		var msg domain.ChatMessage
		if err := json.Unmarshal([]byte(raw), &msg); err == nil && msg.ID != "" {
			out = append(out, msg)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	return out, nil
}

func (s *Store) SaveChatMessage(ctx context.Context, msg domain.ChatMessage) error {
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	blobSHA256s := extractChatMessageBlobSHA256s(msg.Attachments)
	_, err = tx.ExecContext(ctx, `
INSERT INTO chat_messages(id, session_id, created_at, payload_json, blob_sha256s)
VALUES(?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	payload_json=excluded.payload_json,
	blob_sha256s=excluded.blob_sha256s
`, msg.ID, msg.SessionID, msg.CreatedAt.UTC().Format(chatSortTimeLayout), string(raw), blobSHA256s)
	if err != nil {
		return err
	}
	if err := s.recordChatMessageOpTx(ctx, tx, msg); err != nil {
		return err
	}
	return s.commitTx(tx)
}

func (s *Store) ClearChatMessages(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	rows, err := tx.QueryContext(ctx, `SELECT id FROM chat_messages WHERE session_id=?`, sessionID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr == nil && strings.TrimSpace(id) != "" {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id=?`, sessionID); err != nil {
		return err
	}
	if len(ids) > 0 {
		if err := s.recordChatMessageDeleteOpsTx(ctx, tx, sessionID, ids); err != nil {
			return err
		}
	}
	return s.commitTx(tx)
}

func (s *Store) DeleteChatMessagesByIDs(ctx context.Context, sessionID string, ids []string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	stmt, err := tx.PrepareContext(ctx, `DELETE FROM chat_messages WHERE session_id=? AND id=?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, id := range ids {
		if tid := strings.TrimSpace(id); tid != "" {
			if _, err := stmt.ExecContext(ctx, sessionID, tid); err != nil {
				return err
			}
		}
	}
	if err := s.recordChatMessageDeleteOpsTx(ctx, tx, sessionID, ids); err != nil {
		return err
	}
	return s.commitTx(tx)
}
