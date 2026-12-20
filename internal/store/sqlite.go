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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"starhelm/internal/domain"

	_ "modernc.org/sqlite"
)

// Store provides transactional SQLite persistence for StarHelm tasks, steps, checkpoints, attachments & settings.
type Store struct {
	db              *sql.DB
	readDB          *sql.DB
	rootDir         string
	settingsMu      sync.Mutex
	settingsCacheMu sync.RWMutex
	settingsCached  bool
	settingsHasRow  bool
	settingsRaw     string
	syncMu          sync.RWMutex
	syncHostID      string
	syncNextHLC     func() string
	syncWriteNotify func()
	syncSeq         atomic.Uint64
	syncCreds       bool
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
	q.Add("_pragma", "wal_autocheckpoint(2000)")
	q.Add("_pragma", "journal_size_limit(33554432)")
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
	rq.Add("_pragma", "cache_size(-16000)")
	ru.RawQuery = rq.Encode()
	readDB, rErr := sql.Open("sqlite", ru.String())
	if rErr == nil {
		readDB.SetMaxOpenConns(6)
		readDB.SetMaxIdleConns(6)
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
		errW = s.db.Close()
	}
	return errors.Join(errR, errW)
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
	payload_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chat_messages_session ON chat_messages(session_id, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_connect_devices_upd ON connect_paired_devices(updated_at DESC);
`
	_, err := s.db.ExecContext(ctx, ddl)
	if err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	if err := s.migrateSyncSchema(ctx); err != nil {
		return err
	}
	s.migrateDingTalkFastDefaults(ctx)
	s.migrateRichPushDefault(ctx)
	return nil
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

// LoadSettings returns persisted AppSettings merged with defaults (using in-memory raw JSON cache).
func (s *Store) LoadSettings(ctx context.Context) (domain.AppSettings, error) {
	s.settingsCacheMu.RLock()
	cached := s.settingsCached
	hasRow := s.settingsHasRow
	raw := s.settingsRaw
	s.settingsCacheMu.RUnlock()
	if cached {
		return decodeAppSettings(hasRow, raw)
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.loadSettingsLocked(ctx)
}

func (s *Store) loadSettingsLocked(ctx context.Context) (domain.AppSettings, error) {
	s.settingsCacheMu.RLock()
	cached := s.settingsCached
	hasRow := s.settingsHasRow
	raw := s.settingsRaw
	s.settingsCacheMu.RUnlock()
	if !cached {
		err := s.rdb().QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			s.settingsCacheMu.Lock()
			s.settingsCached = true
			s.settingsHasRow = false
			s.settingsRaw = ""
			s.settingsCacheMu.Unlock()
			return domain.DefaultSettings(), nil
		}
		if err != nil {
			return domain.DefaultSettings(), fmt.Errorf("store: load settings: %w", err)
		}
		s.settingsCacheMu.Lock()
		s.settingsCached = true
		s.settingsHasRow = true
		s.settingsRaw = raw
		s.settingsCacheMu.Unlock()
		hasRow = true
	}
	return decodeAppSettings(hasRow, raw)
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
	b, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("store: encode settings: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin save settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var prevRaw string
	_ = tx.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = 'app_settings'`).Scan(&prevRaw)
	_, err = tx.ExecContext(ctx, `
INSERT INTO kv_settings(key, value_json, updated_at) VALUES('app_settings', ?, ?)
ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at
`, string(b), now)
	if err != nil {
		return fmt.Errorf("store: save settings: %w", err)
	}
	if err := s.recordSharedSettingsOpsTx(ctx, tx, prevRaw, *cfg); err != nil {
		return fmt.Errorf("store: record settings sync ops: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit save settings: %w", err)
	}
	s.settingsCacheMu.Lock()
	s.settingsCached = true
	s.settingsHasRow = true
	s.settingsRaw = string(b)
	s.settingsCacheMu.Unlock()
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
	defer func() { _ = tx.Rollback() }()

	var existing *domain.Task
	var prevRaw string
	if qErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, t.ID).Scan(&prevRaw); qErr == nil {
		var prev domain.Task
		if json.Unmarshal([]byte(prevRaw), &prev) == nil {
			existing = &prev
		}
	}
	if WriteOriginFromContext(ctx) == OriginRemoteSync {
		preserveLocalRuntimeFields(&t, existing)
	}
	if _, err := ensureUniqueTaskSyncKeyTx(ctx, tx, &t); err != nil {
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
	if WriteOriginFromContext(ctx) == OriginLocal {
		if err := upsertTaskLocalRuntimeTx(ctx, tx, t); err != nil {
			return fmt.Errorf("store: save task local runtime %s: %w", t.ID, err)
		}
		if err := s.recordTaskOpsTx(ctx, tx, existing, t); err != nil {
			return fmt.Errorf("store: record task sync ops %s: %w", t.ID, err)
		}
	}
	if t.LiveScreen != "" {
		if _, err = tx.ExecContext(ctx, `
INSERT INTO task_screens(task_id, screen, updated_at) VALUES(?, ?, ?)
ON CONFLICT(task_id) DO UPDATE SET screen=excluded.screen, updated_at=excluded.updated_at
`, t.ID, t.LiveScreen, t.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
			return fmt.Errorf("store: save task screen %s: %w", t.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit save task %s: %w", t.ID, err)
	}
	return nil
}

// SaveTaskScreen persists a task's terminal screen buffer into the dedicated task_screens table
// without touching or re-marshaling tasks.payload_json.
func (s *Store) SaveTaskScreen(ctx context.Context, taskID, screen string) error {
	if taskID == "" {
		return nil
	}
	if screen == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM task_screens WHERE task_id = ?`, taskID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO task_screens(task_id, screen, updated_at) VALUES(?, ?, ?)
ON CONFLICT(task_id) DO UPDATE SET screen=excluded.screen, updated_at=excluded.updated_at
`, taskID, screen, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// GetTaskScreen loads a single task's persisted terminal screen buffer.
func (s *Store) GetTaskScreen(ctx context.Context, taskID string) (string, error) {
	var scr string
	err := s.rdb().QueryRowContext(ctx, `SELECT screen FROM task_screens WHERE task_id = ?`, taskID).Scan(&scr)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return scr, err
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
	defer func() { _ = tx.Rollback() }()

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
	var oldTask domain.Task
	_ = json.Unmarshal([]byte(raw), &oldTask)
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
	if WriteOriginFromContext(ctx) == OriginRemoteSync {
		preserveLocalRuntimeFields(&t, &oldTask)
	}
	if _, err := ensureUniqueTaskSyncKeyTx(ctx, tx, &t); err != nil {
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
	if WriteOriginFromContext(ctx) == OriginLocal {
		if err := upsertTaskLocalRuntimeTx(ctx, tx, t); err != nil {
			return nil, fmt.Errorf("store: update task local runtime %s: %w", t.ID, err)
		}
		if err := s.recordTaskOpsTx(ctx, tx, &oldTask, t); err != nil {
			return nil, fmt.Errorf("store: record task sync ops %s: %w", t.ID, err)
		}
	}
	// Persist LiveScreen into task_screens only when set by mutate or lazily migrating a legacy payload_json blob.
	if t.LiveScreen != "" {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO task_screens(task_id, screen, updated_at) VALUES(?, ?, ?)
ON CONFLICT(task_id) DO UPDATE SET screen=excluded.screen, updated_at=excluded.updated_at
`, t.ID, t.LiveScreen, t.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
			return nil, fmt.Errorf("store: save task screen %s: %w", t.ID, err)
		}
	} else if legacyScreen != "" {
		// Legacy row explicitly cleared LiveScreen during mutate
		_, _ = tx.ExecContext(ctx, `DELETE FROM task_screens WHERE task_id = ?`, t.ID)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit task %s: %w", t.ID, err)
	}
	return &t, nil
}

// GetTaskMeta loads a task's core metadata in a single SQLite query without hydrating steps/attachments/checkpoints.
// Used on latency-sensitive hot paths like SendTerminalInput and allowedLocalRoots.
func (s *Store) GetTaskMeta(ctx context.Context, id string) (*domain.Task, error) {
	var raw string
	err := s.rdb().QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: get task meta %s: %w", id, err)
	}
	var t domain.Task
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, fmt.Errorf("store: decode task %s: %w", id, err)
	}
	return &t, nil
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
	var raw string
	err := s.rdb().QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE source = ? AND external_id = ?`, string(src), extID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		// Also check DingTalk-via-Dida when Dida syncer probes by external_id
		if src == domain.SourceDida || src == domain.SourceDingTalkDida {
			alt := domain.SourceDingTalkDida
			if src == domain.SourceDingTalkDida {
				alt = domain.SourceDida
			}
			err = s.rdb().QueryRowContext(ctx, `SELECT payload_json FROM tasks WHERE source = ? AND external_id = ?`, string(alt), extID).Scan(&raw)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
		} else {
			return nil, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("store: find external %s/%s: %w", src, extID, err)
	}
	var t domain.Task
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// CountTaskBadge returns running, needs_me, and review task counts in a single indexed SQL aggregate (zero JSON decode).
func (s *Store) CountTaskBadge(ctx context.Context) (running, needsMe, review int, err error) {
	err = s.rdb().QueryRowContext(ctx, `
SELECT
	COALESCE(SUM(CASE WHEN status = 'running' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN status = 'needs_me' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN status = 'review' THEN 1 ELSE 0 END), 0)
FROM tasks
`).Scan(&running, &needsMe, &review)
	return running, needsMe, review, err
}

// QueueOrderBounds returns the max queue_order across all tasks and min queue_order among queued tasks in O(1) SQL.
func (s *Store) QueueOrderBounds(ctx context.Context) (maxAll int, minQueued int, hasQueued bool, err error) {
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

// ListTasksLight returns all tasks ordered by queue_order / updated_at desc / id asc WITHOUT child hydration (1 query).
func (s *Store) ListTasksLight(ctx context.Context) ([]domain.Task, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT payload_json FROM tasks ORDER BY queue_order ASC, updated_at DESC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list tasks: %w", err)
	}
	defer rows.Close()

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

// ListTasks returns all tasks with batch-hydrated steps, attachments, and active checkpoints (4 queries total, zero N+1).
func (s *Store) ListTasks(ctx context.Context) ([]domain.Task, error) {
	out, err := s.ListTasksLight(ctx)
	if err != nil || len(out) == 0 {
		return out, err
	}
	idxByID := make(map[string]int, len(out))
	for i := range out {
		idxByID[out[i].ID] = i
	}

	// 1. Batch-load attachments for non-archived tasks only
	attRows, err := s.rdb().QueryContext(ctx, `
SELECT a.id, a.task_id, a.name, a.stored_path, a.size_bytes, a.mime_type, a.delivered, a.blob_sha256, a.created_at
FROM task_attachments a
INNER JOIN tasks t ON t.id = a.task_id
WHERE t.status != 'archived'
ORDER BY a.created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list attachments: %w", err)
	}
	for attRows.Next() {
		var a domain.Attachment
		var deliv int
		var tsStr string
		if scanErr := attRows.Scan(&a.ID, &a.TaskID, &a.Name, &a.StoredPath, &a.SizeBytes, &a.MimeType, &deliv, &a.BlobSHA256, &tsStr); scanErr == nil {
			a.Delivered = deliv != 0
			a.CreatedAt, _ = time.Parse(time.RFC3339Nano, tsStr)
			if idx, ok := idxByID[a.TaskID]; ok {
				out[idx].Attachments = append(out[idx].Attachments, a)
			}
		}
	}
	attErr := attRows.Err()
	_ = attRows.Close()
	if attErr != nil {
		return nil, fmt.Errorf("store: scan attachments: %w", attErr)
	}

	// 2. Batch-load oldest unresolved checkpoint per task (FIFO)
	cpRows, err := s.rdb().QueryContext(ctx, `
SELECT task_id, payload_json FROM task_checkpoints WHERE resolved = 0 ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list checkpoints: %w", err)
	}
	for cpRows.Next() {
		var tid, raw string
		if scanErr := cpRows.Scan(&tid, &raw); scanErr == nil {
			if idx, ok := idxByID[tid]; ok && out[idx].ActiveCheckpoint == nil {
				var cp domain.Checkpoint
				if json.Unmarshal([]byte(raw), &cp) == nil {
					out[idx].ActiveCheckpoint = &cp
				}
			}
		}
	}
	cpErr := cpRows.Err()
	_ = cpRows.Close()
	if cpErr != nil {
		return nil, fmt.Errorf("store: scan checkpoints: %w", cpErr)
	}

	// 3. Batch-load bounded latest steps per non-archived task: up to 120 for active tasks, 15 for historical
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
	// 4. Batch-load persisted terminal screens: full blob for interactive tasks, bounded 4KB tail preview for completed/failed/cancelled tasks!
	scrRows, err := s.rdb().QueryContext(ctx, `
SELECT sc.task_id,
       CASE WHEN t.status IN ('running', 'needs_me', 'review', 'paused')
            THEN sc.screen
            ELSE SUBSTR(sc.screen, -4096)
       END AS scr
FROM task_screens sc
INNER JOIN tasks t ON t.id = sc.task_id
WHERE t.status != 'archived'`)
	if err == nil {
		for scrRows.Next() {
			var tid, scr string
			if scanErr := scrRows.Scan(&tid, &scr); scanErr == nil && scr != "" {
				if idx, ok := idxByID[tid]; ok {
					out[idx].LiveScreen = scr
				}
			}
		}
		_ = scrRows.Close()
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
	res, err := s.db.ExecContext(ctx, `
INSERT INTO task_steps(task_id, run_id, ts, kind, title, diff, raw, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
`, step.TaskID, step.RunID, step.Timestamp, step.Kind, step.Title, step.Diff, step.Raw, step.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("store: append step: %w", err)
	}
	id, _ := res.LastInsertId()
	// Bound per-task step history every 100 inserts so long-running agents never bloat SQLite unboundedly.
	if id > 0 && id%100 == 0 {
		_, _ = s.db.ExecContext(ctx, `
DELETE FROM task_steps WHERE task_id = ? AND id NOT IN (
	SELECT id FROM task_steps WHERE task_id = ? ORDER BY id DESC LIMIT 500
)`, step.TaskID, step.TaskID)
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
	defer func() { _ = tx.Rollback() }()
	if err := s.resolveAllCheckpointsTx(ctx, tx, taskID, resolution, time.Now().UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

// SaveBatchMerge atomically persists a merged batch task and archives its source subtasks in a single transaction,
// re-reading each subtask inside the transaction so concurrent edits are never overwritten.
func (s *Store) SaveBatchMerge(ctx context.Context, batch domain.Task, archivedSubs []domain.Task) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	saveOne := func(t *domain.Task) error {
		if t.CreatedAt.IsZero() {
			t.CreatedAt = now
		}
		t.UpdatedAt = now
		if t.WritebackStatus == "" {
			t.WritebackStatus = domain.WritebackNone
		}
		if _, err := ensureUniqueTaskSyncKeyTx(ctx, tx, t); err != nil {
			return err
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
		if err := s.recordTaskOpsTx(ctx, tx, &pairs[i].before, pairs[i].after); err != nil {
			return err
		}
	}
	if err := s.recordTaskOpsTx(ctx, tx, nil, batch); err != nil {
		return err
	}
	return tx.Commit()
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
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()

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
	saveOne := func(t domain.Task, prev *domain.Task) error {
		if t.CreatedAt.IsZero() {
			t.CreatedAt = now
		}
		t.UpdatedAt = now
		if _, err := ensureUniqueTaskSyncKeyTx(ctx, tx, &t); err != nil {
			return err
		}
		stored := t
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
		return s.recordTaskOpsTx(ctx, tx, prev, t)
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
		if err := saveOne(*sub, &subSnap); err != nil {
			return nil, nil, err
		}
		if err := s.resolveAllCheckpointsTx(ctx, tx, sub.ID, "appended_into_batch", now); err != nil {
			return nil, nil, err
		}
		_, _ = tx.ExecContext(ctx, `DELETE FROM task_screens WHERE task_id = ?`, sub.ID)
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
	if err := saveOne(*target, &targetBefore); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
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
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()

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
	saveOne := func(t domain.Task, prev *domain.Task) error {
		if t.CreatedAt.IsZero() {
			t.CreatedAt = now
		}
		t.UpdatedAt = now
		if _, err := ensureUniqueTaskSyncKeyTx(ctx, tx, &t); err != nil {
			return err
		}
		stored := t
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
		return s.recordTaskOpsTx(ctx, tx, prev, t)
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
	if child != nil && child.ParentBatchID == target.ID {
		childBefore := *child
		child.Status = domain.StatusInbox
		child.ParentBatchID = ""
		child.Phase = ""
		child.CompletedAt = nil
		child.QueueOrder = 0
		child.Pinned = false
		child.ManuallyArchived = false
		if err := saveOne(*child, &childBefore); err != nil {
			return nil, domain.BatchSubtask{}, err
		}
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
	if err := saveOne(*target, &targetBefore); err != nil {
		return nil, domain.BatchSubtask{}, err
	}
	if err := tx.Commit(); err != nil {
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
	_, err := s.db.ExecContext(ctx, `DELETE FROM task_steps WHERE task_id = ?`, taskID)
	return err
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
	defer func() { _ = tx.Rollback() }()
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
	return tx.Commit()
}

// ActiveCheckpoint returns the oldest unresolved checkpoint for a task (FIFO serial queue per §4.5).
func (s *Store) ActiveCheckpoint(ctx context.Context, taskID string) (*domain.Checkpoint, error) {
	var raw string
	err := s.rdb().QueryRowContext(ctx, `
SELECT payload_json FROM task_checkpoints WHERE task_id = ? AND resolved = 0 ORDER BY created_at ASC LIMIT 1
`, taskID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cp domain.Checkpoint
	if err := json.Unmarshal([]byte(raw), &cp); err != nil {
		return nil, err
	}
	return &cp, nil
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
	defer func() { _ = tx.Rollback() }()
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
	return tx.Commit()
}

// ListAttachments returns all attachments associated with a task.
func (s *Store) ListAttachments(ctx context.Context, taskID string) ([]domain.Attachment, error) {
	rows, err := s.rdb().QueryContext(ctx, `
SELECT id, task_id, name, stored_path, size_bytes, mime_type, delivered, blob_sha256, created_at
FROM task_attachments WHERE task_id = ? ORDER BY created_at ASC
`, taskID)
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
			return nil, err
		}
		a.Delivered = deliv != 0
		a.CreatedAt, _ = time.Parse(time.RFC3339Nano, ts)
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteAttachment removes an attachment record from SQLite and returns the removed metadata.
func (s *Store) DeleteAttachment(ctx context.Context, taskID, attachmentID string) (domain.Attachment, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Attachment{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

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
	if err := tx.Commit(); err != nil {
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
	_, err := s.db.ExecContext(ctx, `UPDATE task_attachments SET stored_path = ? WHERE id = ?`, storedPath, attachmentID)
	return err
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
	defer func() { _ = tx.Rollback() }()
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
	return tx.Commit()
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
	defer func() { _ = tx.Rollback() }()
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
	return tx.Commit()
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
	defer func() { _ = tx.Rollback() }()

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
			_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id != ? AND json_extract(payload_json, '$.dingTalkAnchor') = ?`, taskID, strings.TrimSpace(task.DingTalkAnchor)).Scan(&otherSameCanonical)
		}
		if task.Source != domain.SourceLocal && strings.TrimSpace(task.ExternalID) != "" {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO deleted_task_tombstones(source, external_id, deleted_at) VALUES(?, ?, ?)
ON CONFLICT(source, external_id) DO UPDATE SET deleted_at = excluded.deleted_at
`, string(task.Source), strings.TrimSpace(task.ExternalID), now.Format(time.RFC3339Nano)); err != nil {
				return nil, nil, fmt.Errorf("store: record deleted tombstone %s: %w", taskID, err)
			}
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
	if err := tx.Commit(); err != nil {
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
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
	return tx.Commit()
}

// SearchTaskLogs performs a fast, bounded SQLite LIKE pre-filter across task_steps and task_screens
// (including archived tasks) so GlobalSearch never hydrates full step histories for every task.
func (s *Store) SearchTaskLogs(ctx context.Context, term string, limit int) (map[string][]string, error) {
	term = strings.TrimSpace(term)
	if term == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 400 {
		limit = 200
	}
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(term))
	pat := "%" + esc + "%"
	out := make(map[string][]string)

	// 1. Search task_steps (title, raw, diff) newest first, bounded
	rows, err := s.rdb().QueryContext(ctx, `
SELECT task_id, title, raw, diff FROM task_steps
WHERE LOWER(title) LIKE ? ESCAPE '\' OR LOWER(raw) LIKE ? ESCAPE '\' OR LOWER(diff) LIKE ? ESCAPE '\'
ORDER BY id DESC LIMIT ?
`, pat, pat, pat, limit)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var tid, title, raw, diff string
			if err := rows.Scan(&tid, &title, &raw, &diff); err != nil {
				continue
			}
			if len(out[tid]) >= 4 {
				continue
			}
			var parts []string
			if t := strings.TrimSpace(title); t != "" {
				parts = append(parts, t)
			}
			if r := strings.TrimSpace(raw); r != "" {
				if len(r) > 1200 {
					r = r[:1200]
				}
				parts = append(parts, r)
			}
			if d := strings.TrimSpace(diff); d != "" && len(parts) < 2 {
				if len(d) > 800 {
					d = d[:800]
				}
				parts = append(parts, d)
			}
			if len(parts) > 0 {
				out[tid] = append(out[tid], strings.Join(parts, " | "))
			}
		}
	}

	// 2. Search persisted task_screens (bounded)
	sRows, sErr := s.rdb().QueryContext(ctx, `
SELECT task_id, screen FROM task_screens
WHERE LOWER(screen) LIKE ? ESCAPE '\'
LIMIT ?
`, pat, limit)
	if sErr == nil {
		defer sRows.Close()
		for sRows.Next() {
			var tid, scr string
			if err := sRows.Scan(&tid, &scr); err != nil {
				continue
			}
			if strings.TrimSpace(scr) != "" {
				out[tid] = append(out[tid], scr)
			}
		}
	}
	return out, nil
}

// =========================================================================
// Freeform AI Chat Persistence (chat_sessions / chat_messages)
// =========================================================================

const chatSortTimeLayout = "2006-01-02T15:04:05.000000000Z"

func (s *Store) ListChatSessions(ctx context.Context) ([]domain.ChatSession, error) {
	rows, err := s.rdb().QueryContext(ctx, `SELECT payload_json FROM chat_sessions ORDER BY pinned DESC, updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.ChatSession, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		var sess domain.ChatSession
		if err := json.Unmarshal([]byte(raw), &sess); err == nil && sess.ID != "" {
			sess.Running = false
			out = append(out, sess)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	return out, nil
}

func (s *Store) GetChatSession(ctx context.Context, id string) (*domain.ChatSession, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	var raw string
	err := s.rdb().QueryRowContext(ctx, `SELECT payload_json FROM chat_sessions WHERE id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sess domain.ChatSession
	if err := json.Unmarshal([]byte(raw), &sess); err != nil {
		return nil, err
	}
	sess.Running = false
	return &sess, nil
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
	defer func() { _ = tx.Rollback() }()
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
	return tx.Commit()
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
	defer func() { _ = tx.Rollback() }()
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
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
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
	defer func() { _ = tx.Rollback() }()
	var syncKey string
	_ = tx.QueryRowContext(ctx, `SELECT sync_key FROM chat_sessions WHERE id=?`, id).Scan(&syncKey)
	if strings.TrimSpace(syncKey) == "" {
		syncKey = "chat:" + id
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE session_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_sessions WHERE id=?`, id); err != nil {
		return err
	}
	if err := s.recordTombstoneAndOpTx(ctx, tx, "chat", syncKey, time.Now().UTC()); err != nil {
		return err
	}
	return tx.Commit()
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
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `
INSERT INTO chat_messages(id, session_id, created_at, payload_json)
VALUES(?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	payload_json=excluded.payload_json
`, msg.ID, msg.SessionID, msg.CreatedAt.UTC().Format(chatSortTimeLayout), string(raw))
	if err != nil {
		return err
	}
	if err := s.recordChatMessageOpTx(ctx, tx, msg); err != nil {
		return err
	}
	return tx.Commit()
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
	defer tx.Rollback()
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
	return tx.Commit()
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
	defer tx.Rollback()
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
	return tx.Commit()
}
