package scheduler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	synclib "starhelm/internal/sync"
)

func TestCrossHostScheduleDispatchAllowsRemoteStationAndClearsLocalRepoPath(t *testing.T) {
	ctx := context.Background()
	coordA := newMockSyncCoord("host-A", "PC-A")
	schedA, stA, _ := newMultiHostTestScheduler(t, coordA)
	// Host A only has StationClaude locally (NOT StationCodex).
	schedA.mu.Lock()
	schedA.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true}}
	schedA.mu.Unlock()

	repoDirA := filepath.Join(t.TempDir(), "order-svc-a")
	const originURL = "https://codeup.example.com/team/order-svc.git"
	initWave2TestGitRepo(t, repoDirA, originURL)
	expectedCID := synclib.CanonicalRepoID(originURL)

	tk, err := schedA.CreateTask(ctx, "local", "跨端预约代码任务", "在 PC B 上跑 codex", "", "", 3, true)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	runAt := time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)

	// 1. Remote TargetHostID with a station PC A does NOT have (StationCodex) + PC A's local RepoPath:
	//    Must NOT fail stationProbe, must extract RepoCanonicalID, and must CLEAR local RepoPath.
	scheduled, err := schedA.ScheduleDispatch(ctx, tk.ID, runAt, domain.DispatchRequest{
		StationID:    domain.StationCodex,
		RepoPath:     repoDirA,
		IsCodeTask:   true,
		TargetHostID: "host-B",
	})
	if err != nil {
		t.Fatalf("remote ScheduleDispatch with local RepoPath failed: %v", err)
	}
	if scheduled.TargetHostID != "host-B" || scheduled.ScheduledDispatch == nil {
		t.Fatalf("expected TargetHostID=host-B and ScheduledDispatch set, got %+v", scheduled)
	}
	if scheduled.ScheduledDispatch.StationID != domain.StationCodex {
		t.Fatalf("expected remote StationID=codex preserved, got %q", scheduled.ScheduledDispatch.StationID)
	}
	if scheduled.ScheduledDispatch.RepoCanonicalID != expectedCID {
		t.Fatalf("expected RepoCanonicalID=%q extracted from local repo, got %q", expectedCID, scheduled.ScheduledDispatch.RepoCanonicalID)
	}
	if scheduled.ScheduledDispatch.RepoPath != "" {
		t.Fatalf("expected PC A local RepoPath cleared for remote host, got %q", scheduled.ScheduledDispatch.RepoPath)
	}

	// 2. Remote TargetHostID with non-existent remote RepoPath and empty RepoPath + RepoCanonicalID:
	//    Must NOT fail os.Stat on PC A.
	tk2, err := schedA.CreateTask(ctx, "local", "跨端预约远端路径任务", "远端已有仓库", "", "", 2, true)
	if err != nil {
		t.Fatalf("CreateTask #2: %v", err)
	}
	sched2, err := schedA.ScheduleDispatch(ctx, tk2.ID, runAt, domain.DispatchRequest{
		StationID:       domain.StationCodex,
		RepoPath:        "/Users/bob/nonexistent-on-pc-a/order-svc",
		RepoCanonicalID: expectedCID,
		IsCodeTask:      true,
		TargetHostID:    "host-B",
	})
	if err != nil {
		t.Fatalf("remote ScheduleDispatch with non-existent remote path failed: %v", err)
	}
	if sched2.ScheduledDispatch.RepoCanonicalID != expectedCID {
		t.Fatalf("expected RepoCanonicalID preserved, got %q", sched2.ScheduledDispatch.RepoCanonicalID)
	}

	tk3, err := schedA.CreateTask(ctx, "local", "跨端预约空路径任务", "仅传 canonicalId", "", "", 2, true)
	if err != nil {
		t.Fatalf("CreateTask #3: %v", err)
	}
	sched3, err := schedA.ScheduleDispatch(ctx, tk3.ID, runAt, domain.DispatchRequest{
		StationID:       domain.StationCodex,
		RepoPath:        "",
		RepoCanonicalID: expectedCID,
		IsCodeTask:      true,
		TargetHostID:    "host-B",
	})
	if err != nil {
		t.Fatalf("remote ScheduleDispatch with empty RepoPath + RepoCanonicalID failed: %v", err)
	}
	if sched3.ScheduledDispatch.RepoCanonicalID != expectedCID || sched3.ScheduledDispatch.RepoPath != "" {
		t.Fatalf("unexpected sched3: %+v", sched3.ScheduledDispatch)
	}

	// 3. Simulate synced task arriving on Host B and firing at due time via tickTaskSchedules.
	coordB := newMockSyncCoord("host-B", "PC-B")
	schedB, stB, _ := newMultiHostTestScheduler(t, coordB)
	schedB.registry.Register(&schedTestRunner{id: domain.StationCodex})
	schedB.mu.Lock()
	schedB.stations = []domain.StationProbe{{ID: domain.StationCodex, Name: "Codex", Ready: true}}
	schedB.mu.Unlock()

	repoDirB := filepath.Join(t.TempDir(), "order-svc-b")
	initWave2TestGitRepo(t, repoDirB, originURL)
	if err := stB.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: expectedCID,
		RepoName:        "order-svc",
		LocalPath:       repoDirB,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping on B: %v", err)
	}

	persistedA, err := stA.GetTask(ctx, tk.ID)
	if err != nil || persistedA == nil {
		t.Fatalf("GetTask on A: %v", err)
	}
	if err := stB.SaveTask(ctx, *persistedA); err != nil {
		t.Fatalf("SaveTask on B: %v", err)
	}
	schedB.hasPendingTaskSchedules.Store(true)
	schedB.nextScheduleUnix.Store(0)
	schedB.tickTaskSchedules(ctx, runAt.Add(5*time.Second))

	dispatchedB, err := stB.GetTask(ctx, tk.ID)
	if err != nil || dispatchedB == nil {
		t.Fatalf("GetTask on B after fire: %v", err)
	}
	if dispatchedB.Status != domain.StatusQueued && dispatchedB.Status != domain.StatusRunning {
		t.Fatalf("expected task dispatched on Host B, got status=%s err=%q", dispatchedB.Status, dispatchedB.LastError)
	}
	if filepath.Clean(dispatchedB.RepoPath) != filepath.Clean(repoDirB) {
		t.Fatalf("expected Host B resolved RepoPath=%q, got %q", repoDirB, dispatchedB.RepoPath)
	}
}

func TestDispatchResolvesRepoCanonicalIDFromMappingsCfgReposAndFallback(t *testing.T) {
	ctx := context.Background()
	coordB := newMockSyncCoord("host-B", "PC-B")
	schedB, stB, _ := newMultiHostTestScheduler(t, coordB)

	// 1. Resolve via local_repo_mappings (case-insensitive) when RepoPath is empty.
	repoDirMap := filepath.Join(t.TempDir(), "mapped-repo")
	const originMap = "https://codeup.example.com/team/billing-svc.git"
	initWave2TestGitRepo(t, repoDirMap, originMap)
	cidMap := synclib.CanonicalRepoID(originMap)
	if err := stB.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: cidMap,
		RepoName:        "billing-svc",
		LocalPath:       repoDirMap,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}

	tk1, err := schedB.CreateTask(ctx, "local", "按 mapping 解析仓库", "billing", "", "", 3, true)
	if err != nil {
		t.Fatal(err)
	}
	res1, err := schedB.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:         []string{tk1.ID},
		StationID:       domain.StationClaude,
		Strategy:        "single",
		RepoPath:        "",
		RepoCanonicalID: strings.ToUpper(cidMap),
		IsCodeTask:      true,
		TargetHostID:    "host-B",
	})
	if err != nil {
		t.Fatalf("Dispatch with local_repo_mappings failed: %v", err)
	}
	if filepath.Clean(res1.RepoPath) != filepath.Clean(repoDirMap) {
		t.Fatalf("expected RepoPath=%q, got %q", repoDirMap, res1.RepoPath)
	}

	// 2. Resolve via cfg.Repos when RepoPath points to a non-existent remote path and no local_repo_mappings entry exists.
	repoDirCfg := filepath.Join(t.TempDir(), "cfg-repo")
	const originCfg = "https://codeup.example.com/team/gateway-svc.git"
	initWave2TestGitRepo(t, repoDirCfg, originCfg)
	cidCfg := synclib.CanonicalRepoID(originCfg)

	cfg, err := stB.LoadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Repos = append(cfg.Repos, domain.RepoEntry{
		Name:  "gateway-svc",
		Path:  repoDirCfg,
		IsGit: true,
	})
	fallbackDir := filepath.Join(t.TempDir(), "default-ws")
	initWave2TestGitRepo(t, fallbackDir, "https://codeup.example.com/team/fallback.git")
	cfg.DefaultWorkspace = fallbackDir
	if err := stB.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	tk2, err := schedB.CreateTask(ctx, "local", "按 cfg.Repos 解析仓库", "gateway", "", "", 3, true)
	if err != nil {
		t.Fatal(err)
	}
	res2, err := schedB.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:         []string{tk2.ID},
		StationID:       domain.StationClaude,
		Strategy:        "single",
		RepoPath:        "/nonexistent/host-a/gateway-svc",
		RepoCanonicalID: cidCfg,
		IsCodeTask:      true,
		TargetHostID:    "host-B",
	})
	if err != nil {
		t.Fatalf("Dispatch with cfg.Repos fallback failed: %v", err)
	}
	if filepath.Clean(res2.RepoPath) != filepath.Clean(repoDirCfg) {
		t.Fatalf("expected RepoPath=%q via cfg.Repos, got %q", repoDirCfg, res2.RepoPath)
	}

	// 3. When RepoPath is empty and RepoCanonicalID is unmapped, falls back to cfg.DefaultWorkspace.
	tk3, err := schedB.CreateTask(ctx, "local", "未命中映射回退默认工作区", "fallback", "", "", 3, true)
	if err != nil {
		t.Fatal(err)
	}
	res3, err := schedB.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:         []string{tk3.ID},
		StationID:       domain.StationClaude,
		Strategy:        "single",
		RepoPath:        "",
		RepoCanonicalID: "github.com/acme/unknown-repo",
		IsCodeTask:      true,
		TargetHostID:    "host-B",
	})
	if err != nil {
		t.Fatalf("Dispatch with DefaultWorkspace fallback failed: %v", err)
	}
	if filepath.Clean(res3.RepoPath) != filepath.Clean(fallbackDir) {
		t.Fatalf("expected DefaultWorkspace=%q, got %q", fallbackDir, res3.RepoPath)
	}
}

func TestCrossHostAutomationSaveAndRunResolvesCanonicalRepo(t *testing.T) {
	ctx := context.Background()
	coordA := newMockSyncCoord("host-A", "PC-A")
	schedA, _, _ := newMultiHostTestScheduler(t, coordA)

	repoDirA := filepath.Join(t.TempDir(), "auto-repo-a")
	const originURL = "https://codeup.example.com/team/audit-svc.git"
	initWave2TestGitRepo(t, repoDirA, originURL)
	expectedCID := synclib.CanonicalRepoID(originURL)

	// Host A saves an automation targeted to Host B with a station not on Host A and a local RepoPath on Host A.
	saved, err := schedA.SaveAutomation(ctx, domain.AutomationRule{
		Name:        "远端主机定时巡检",
		Enabled:     true,
		RunOnHostID: "host-B",
		Prompt:      "检查 {{repo}} ({{repo_path}})",
		StationID:   domain.StationCodex,
		RepoPath:    repoDirA,
		IsCodeTask:  true,
		Trigger:     domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 60},
	})
	if err != nil {
		t.Fatalf("SaveAutomation remote host: %v", err)
	}
	if saved.RepoCanonicalID != expectedCID {
		t.Fatalf("expected RepoCanonicalID=%q, got %q", expectedCID, saved.RepoCanonicalID)
	}
	if saved.RepoPath != "" {
		t.Fatalf("expected Host A local RepoPath cleared for remote RunOnHostID, got %q", saved.RepoPath)
	}

	// Host B receives the rule and resolves RepoCanonicalID via cfg.Repos when running.
	coordB := newMockSyncCoord("host-B", "PC-B")
	schedB, stB, _ := newMultiHostTestScheduler(t, coordB)
	schedB.registry.Register(&schedTestRunner{id: domain.StationCodex})
	schedB.mu.Lock()
	schedB.stations = []domain.StationProbe{{ID: domain.StationCodex, Name: "Codex", Ready: true}}
	schedB.mu.Unlock()

	repoDirB := filepath.Join(t.TempDir(), "auto-repo-b")
	initWave2TestGitRepo(t, repoDirB, originURL)
	cfgB, err := stB.LoadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfgB.Repos = append(cfgB.Repos, domain.RepoEntry{
		Name:  "audit-svc",
		Path:  repoDirB,
		IsGit: true,
	})
	if err := stB.SaveSettings(ctx, cfgB); err != nil {
		t.Fatal(err)
	}
	if err := stB.SaveAutomation(ctx, saved); err != nil {
		t.Fatal(err)
	}

	run, err := schedB.RunAutomationNow(ctx, saved.ID, "manual", "")
	if err != nil {
		t.Fatalf("RunAutomationNow on Host B: %v", err)
	}
	autoTk, err := stB.GetTask(ctx, run.TaskID)
	if err != nil || autoTk == nil {
		t.Fatalf("GetTask(%s): %v", run.TaskID, err)
	}
	if filepath.Clean(autoTk.RepoPath) != filepath.Clean(repoDirB) {
		t.Fatalf("expected automation task RepoPath=%q via cfg.Repos, got %q", repoDirB, autoTk.RepoPath)
	}
}
