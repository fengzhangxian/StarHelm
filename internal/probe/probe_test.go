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

func TestPopulateOrcaAgentModels(t *testing.T) {
	pr := New()
	orcaProbe := domain.StationProbe{
		ID: domain.StationOrca,
		SubAgents: []domain.SubAgentOption{
			{ID: "claude", Name: "Claude", Default: false},
			{ID: "antigravity", Name: "Antigravity", Default: true},
			{ID: "cursor", Name: "Cursor", Default: false},
		},
	}
	stations := []domain.StationProbe{
		{ID: domain.StationClaude, Ready: true, AvailableModels: []string{"sonnet", "opus"}},
		{ID: domain.StationAgy, Ready: true, AvailableModels: []string{"gemini-4-neon-high", "claude-opus-5-5-high"}},
		{ID: domain.StationCursor, Ready: true, AvailableModels: []string{"auto", "claude-4-sonnet"}},
	}
	pr.populateOrcaAgentModels(&orcaProbe, stations, nil)
	if len(orcaProbe.SubAgents) != 3 {
		t.Fatalf("expected 3 orca sub-agents, got %+v", orcaProbe.SubAgents)
	}
	if len(orcaProbe.SubAgents[0].AvailableModels) != 2 || orcaProbe.SubAgents[0].AvailableModels[0] != "sonnet" {
		t.Fatalf("claude agent models mismatch: %+v", orcaProbe.SubAgents[0].AvailableModels)
	}
	if len(orcaProbe.SubAgents[1].AvailableModels) != 2 || orcaProbe.SubAgents[1].AvailableModels[0] != "gemini-4-neon-high" {
		t.Fatalf("antigravity agent models mismatch: %+v", orcaProbe.SubAgents[1].AvailableModels)
	}
	// Default agent is antigravity so station AvailableModels should match antigravity models
	if len(orcaProbe.AvailableModels) != 2 || orcaProbe.AvailableModels[0] != "gemini-4-neon-high" {
		t.Fatalf("expected station AvailableModels to follow default agent antigravity, got %+v", orcaProbe.AvailableModels)
	}
	// Override DefaultSubAgent should update station AvailableModels to claude
	pr.populateOrcaAgentModels(&orcaProbe, stations, &domain.StationOverride{DefaultSubAgent: "claude"})
	if len(orcaProbe.AvailableModels) != 2 || orcaProbe.AvailableModels[0] != "sonnet" {
		t.Fatalf("expected station AvailableModels to follow override claude, got %+v", orcaProbe.AvailableModels)
	}
	// Offline fallback populates from ready stations when SubAgents is empty
	offlineOrca := domain.StationProbe{ID: domain.StationOrca}
	pr.populateOrcaAgentModels(&offlineOrca, stations, nil)
	if len(offlineOrca.SubAgents) != 3 {
		t.Fatalf("expected offline fallback to build 3 ready agents, got %+v", offlineOrca.SubAgents)
	}
}

func TestPopulateT3SubAgentsFromDir(t *testing.T) {
	dir := t.TempDir()
	settingsJSON := `{
		"defaultModelSelection": {"instanceId": "magpie", "model": "group/group[1m]"},
		"providerInstances": {
			"magpie": {"driver": "claudeAgent", "displayName": "magpie", "enabled": true, "config": {"customModels": [{"slug": "group/group[1m]"}, {"slug": "group/group-2[1m]"}]}},
			"antigravity": {"driver": "antigravity", "displayName": "Antigravity", "enabled": true},
			"disabled-codex": {"driver": "codex", "displayName": "Disabled Codex", "enabled": false}
		}
	}`
	manifestJSON := `{
		"manifest": {
			"currentModels": {
				"claudeAgent": ["claude-opus-5-5", "claude-sonnet-5-5"],
				"antigravity": ["gemini-4-carbon", "gemini-3.8-flash-high"]
			},
			"providers": {
				"claudeAgent": {"defaults": {"chat": "claude-opus-5-5"}},
				"antigravity": {"defaults": {"chat": "gemini-3.8-flash-high"}}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settingsJSON), 0o644); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model-manifest.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatalf("write model-manifest.json: %v", err)
	}

	pr := New()
	t3 := domain.StationProbe{ID: domain.StationT3Code}
	pr.populateT3SubAgentsFromDir(context.Background(), &t3, dir, nil, nil)
	if len(t3.SubAgents) < 3 {
		t.Fatalf("expected at least 3 T3 sub-agents, got %+v", t3.SubAgents)
	}
	if t3.SubAgents[0].ID != "magpie" || !t3.SubAgents[0].Default || t3.SubAgents[0].DefaultModel != "group/group[1m]" {
		t.Fatalf("expected default T3 sub-agent magpie first, got %+v", t3.SubAgents[0])
	}
	for _, sa := range t3.SubAgents {
		if sa.ID == "disabled-codex" {
			t.Fatalf("explicitly disabled provider instance must not be listed by default: %+v", t3.SubAgents)
		}
	}
	// Override DefaultSubAgent to antigravity updates AvailableModels accordingly
	pr.populateT3SubAgentsFromDir(context.Background(), &t3, dir, nil, &domain.StationOverride{DefaultSubAgent: "antigravity"})
	if len(t3.AvailableModels) == 0 || t3.AvailableModels[0] != "gemini-3.8-flash-high" {
		t.Fatalf("expected T3 AvailableModels to switch to antigravity default model, got %+v", t3.AvailableModels)
	}
}

func TestProbeStationsLiveDiagnostics(t *testing.T) {
	stations := New().ProbeStations(context.Background(), nil)
	for _, s := range stations {
		t.Logf("%-8s ready=%-5v ver=%-12s models=%d subAgents=%d path=%q reason=%q", s.ID, s.Ready, s.Version, len(s.AvailableModels), len(s.SubAgents), s.EffectivePath, s.Reason)
		if s.ID == domain.StationOrca && s.EffectivePath != "" && !s.Ready {
			t.Fatalf("orca executable found at %q but probe failed: %s", s.EffectivePath, s.Reason)
		}
		if (s.ID == domain.StationOrca || s.ID == domain.StationT3Code) && s.Ready {
			t.Logf("%s sub-agents detail: %+v", s.ID, s.SubAgents)
			if len(s.SubAgents) == 0 {
				t.Fatalf("expected ready %s station to expose selectable SubAgents", s.ID)
			}
		}
	}
}
