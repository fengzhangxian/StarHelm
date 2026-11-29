package probe

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"starhelm/internal/domain"

	_ "modernc.org/sqlite"
)

func TestReadT3DingTalkHealthAndDiscoverRepos(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "statev2.sqlite")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatalf("open temp sqlite: %v", err)
	}
	_, err = db.Exec(`
CREATE TABLE scheduled_tasks (
	task_id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	enabled INTEGER NOT NULL,
	last_run_at TEXT,
	last_run_status TEXT,
	last_run_error TEXT,
	run_count INTEGER,
	updated_at TEXT
);
INSERT INTO scheduled_tasks VALUES
	('job-1', '钉钉实时事件 · 建单与跟进闭环器', 1, '2026-11-28T05:00:00Z', 'ok', '', 917, '2026-11-28T05:00:00Z'),
	('job-2', '钉钉待办 · 每30分钟兜底与白名单校准', 1, '2026-11-28T04:30:00Z', 'ok', '', 302, '2026-11-28T04:30:00Z');
`)
	if err != nil {
		t.Fatalf("seed scheduled_tasks: %v", err)
	}
	_ = db.Close()

	jobs, err := ReadT3DingTalkHealth(dbPath)
	if err != nil {
		t.Fatalf("ReadT3DingTalkHealth: %v", err)
	}
	if len(jobs) != 2 || jobs[0].RunCount != 917 || !jobs[0].Enabled {
		t.Fatalf("unexpected jobs: %+v", jobs)
	}

	// DiscoverRepos should detect depth-1 git repos and ignore non-git dirs
	wsRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(wsRoot, "repo-alpha", ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(wsRoot, "plain-folder"), 0o755)
	repos := DiscoverRepos([]string{wsRoot})
	if len(repos) != 1 || repos[0].Name != "repo-alpha" || !repos[0].IsGit {
		t.Fatalf("expected 1 git repo repo-alpha, got %+v", repos)
	}
}

func TestStationOverridePrecedence(t *testing.T) {
	pr := New()
	fakePath := filepath.Join(t.TempDir(), "nonexistent-claude.exe")
	stations := pr.ProbeStations(context.Background(), map[domain.StationID]domain.StationOverride{
		domain.StationClaude: {
			StationID:  domain.StationClaude,
			CustomPath: fakePath,
			Enabled:    true,
		},
	})
	var claude domain.StationProbe
	for _, s := range stations {
		if s.ID == domain.StationClaude {
			claude = s
		}
	}
	if !claude.Overridden || claude.EffectivePath != fakePath || claude.Ready {
		t.Fatalf("expected manual override to take precedence and report unready for missing path, got %+v", claude)
	}
}

func TestProbeStationsLiveDiagnostics(t *testing.T) {
	stations := New().ProbeStations(context.Background(), nil)
	for _, s := range stations {
		t.Logf("%-8s ready=%-5v ver=%-12s models=%d path=%q reason=%q", s.ID, s.Ready, s.Version, len(s.AvailableModels), s.EffectivePath, s.Reason)
		if s.ID == domain.StationOrca && s.EffectivePath != "" && !s.Ready {
			t.Fatalf("orca executable found at %q but probe failed: %s", s.EffectivePath, s.Reason)
		}
	}
}
