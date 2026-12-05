package scheduler

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func initTestGitRepoForRelease(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "release/prod-test")
	run("config", "user.email", "dev@example.com")
	run("config", "user.name", "Dev")
	if err := os.WriteFile(filepath.Join(dir, "application-prod.yml"), []byte("order.timeout=15s\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "migrations"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "migrations", "001_init.sql"), []byte("CREATE TABLE t(id INT);\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "initial commit")
	return dir
}

func TestReleaseCenterFullLifecycleAndEdgeCases(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sched := New(st, nil, sources.NewSyncer(st), nil, nil, nil)
	repoDir := initTestGitRepoForRelease(t)
	now := time.Now().UTC()

	// 1. Direct-prod heuristic detection
	directTask := domain.Task{
		ID:         "t_direct",
		ExternalID: "ext_direct",
		Title:      "紧急热修复支付回调",
		Source:  domain.SourceLocal,
		Status:  domain.StatusDone,
		Summary: "已定位问题并紧急发布到生产环境，线上已验证生效。",
	}
	if !DetectDirectProdHint(directTask) {
		t.Fatal("expected DetectDirectProdHint to detect direct production release summary")
	}
	testOnlyTask := domain.Task{
		ID:      "t_test_only",
		Title:   "订单超时优化",
		Source:  domain.SourceLocal,
		Status:  domain.StatusDone,
		Summary: "已部署测试环境验收通过，待周五统一发生产。Apollo 新增配置 order.timeout=30s；发布前执行 migrations/001_init.sql；先发 order-service 再发 gateway；回归下单超时取消逻辑。",
	}
	if DetectDirectProdHint(testOnlyTask) {
		t.Fatal("test-only summary should NOT trigger DetectDirectProdHint")
	}

	// 2. Auto-extraction from real Git repo + staging into pending_prod
	t1 := domain.Task{
		ID:         "t_rel_1",
		ExternalID: "ext_rel_1",
		Title:      "订单超时配置优化",
		Source:     domain.SourceLocal,
		Status:     domain.StatusDone,
		IsCodeTask: true,
		RepoPath:   repoDir,
		BranchName: "release/prod-test",
		Summary:    testOnlyTask.Summary,
		Files: []domain.FileChange{
			{Path: "application-prod.yml", Add: "+2", Del: "-1"},
			{Path: "migrations/001_init.sql", Add: "+10", Del: "-0"},
			{Path: "service/order.go", Add: "+25", Del: "-3"},
		},
		CompletedAt: &now,
		CreatedAt:   now.Add(-2 * time.Hour),
		UpdatedAt:   now.Add(-1 * time.Hour),
	}
	if err := st.SaveTask(ctx, t1); err != nil {
		t.Fatal(err)
	}

	rec1, err := sched.StageTaskRelease(ctx, "t_rel_1", domain.ReleaseStagePendingProd, "v1.2.0", "周五窗口发布", false)
	if err != nil {
		t.Fatalf("StageTaskRelease t_rel_1: %v", err)
	}
	if rec1.Stage != domain.ReleaseStagePendingProd || rec1.Batch != "v1.2.0" {
		t.Fatalf("unexpected release record: %+v", rec1)
	}
	if len(rec1.Repos) == 0 || rec1.Repos[0].Branch != "release/prod-test" || rec1.Repos[0].Commit == "" {
		t.Fatalf("expected auto-discovered repo branch & commit SHA, got %+v", rec1.Repos)
	}
	if len(rec1.Configs) == 0 || len(rec1.Migrations) == 0 {
		t.Fatalf("expected auto-extracted configs and migrations, got configs=%v migrations=%v", rec1.Configs, rec1.Migrations)
	}

	// 3. Preserve manual edits on subsequent SaveReleaseManifest & StageTaskRelease refresh
	if _, err := sched.SaveReleaseManifest(ctx, domain.SaveReleaseManifestRequest{
		TaskID:       "t_rel_1",
		Stage:        domain.ReleaseStagePendingProd,
		Batch:        "v1.2.0",
		Configs:      []string{"order.timeout=30s", "order.retry=3"},
		Migrations:   []string{"migrations/001_init.sql"},
		Dependencies: []string{"先发 order-service"},
		VerifyPoints: []string{"回归下单自动取消"},
		Notes:        "手工补充的灰度说明",
	}); err != nil {
		t.Fatalf("SaveReleaseManifest: %v", err)
	}
	rec1Again, err := sched.StageTaskRelease(ctx, "t_rel_1", domain.ReleaseStagePendingProd, "", "", false)
	if err != nil {
		t.Fatalf("re-StageTaskRelease: %v", err)
	}
	if rec1Again.Notes != "手工补充的灰度说明" || len(rec1Again.Configs) < 2 {
		t.Fatalf("expected manual notes & configs preserved on re-stage, got %+v", rec1Again)
	}

	// 4. Add a second newer task modifying the SAME file & config + add a new Git commit to trigger staleness!
	if err := os.WriteFile(filepath.Join(repoDir, "application-prod.yml"), []byte("order.timeout=60s\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmdAdd := exec.Command("git", "add", ".")
	cmdAdd.Dir = repoDir
	if out, err := cmdAdd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, string(out))
	}
	cmdCommit := exec.Command("git", "commit", "-m", "bump timeout to 60s")
	cmdCommit.Dir = repoDir
	if out, err := cmdCommit.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v %s", err, string(out))
	}

	later := now.Add(10 * time.Minute)
	t2 := domain.Task{
		ID:          "t_rel_2",
		ExternalID:  "ext_rel_2",
		Title:       "大促期间调大订单超时到 60s",
		Source:      domain.SourceLocal,
		Status:      domain.StatusDone,
		IsCodeTask:  true,
		RepoPath:    repoDir,
		BranchName:  "release/prod-test",
		Summary:     "更新 Apollo 配置 order.timeout=60s，同步调整 service/order.go 容错逻辑。",
		Files:       []domain.FileChange{{Path: "application-prod.yml"}, {Path: "service/order.go"}},
		CompletedAt: &later,
		CreatedAt:   later,
		UpdatedAt:   later,
	}
	if err := st.SaveTask(ctx, t2); err != nil {
		t.Fatal(err)
	}
	if _, err := sched.StageTaskRelease(ctx, "t_rel_2", domain.ReleaseStagePendingProd, "v1.2.0", "", false); err != nil {
		t.Fatalf("StageTaskRelease t_rel_2: %v", err)
	}

	// Also create a direct-prod archived task (should show in Released, NOT Pending)
	if err := st.SaveTask(ctx, directTask); err != nil {
		t.Fatal(err)
	}
	if _, err := sched.StageTaskRelease(ctx, "t_direct", domain.ReleaseStageReleasedProd, "hotfix", "已直发", true); err != nil {
		t.Fatalf("StageTaskRelease direct: %v", err)
	}

	// Verify ListReleaseCenter(refreshGit=true) detects BOTH cross-task overlap AND live Git staleness (+1 commit on t_rel_1)!
	view, err := sched.ListReleaseCenter(ctx, true)
	if err != nil {
		t.Fatalf("ListReleaseCenter: %v", err)
	}
	if view.PendingCount != 2 || len(view.Released) != 1 {
		t.Fatalf("expected 2 pending and 1 released, got pending=%d released=%d", view.PendingCount, len(view.Released))
	}
	var item1 *domain.ReleaseItemView
	for i := range view.Pending {
		if view.Pending[i].TaskID == "t_rel_1" {
			item1 = &view.Pending[i]
		}
	}
	if item1 == nil {
		t.Fatal("t_rel_1 missing from pending list")
	}
	if item1.StaleCommits < 1 {
		t.Fatalf("expected t_rel_1 to detect >=1 newer commit on branch, got StaleCommits=%d", item1.StaleCommits)
	}
	if len(item1.Overlaps) == 0 || !item1.Overlaps[0].NewerThanSelf {
		t.Fatalf("expected t_rel_1 to detect newer overlapping task t_rel_2, got overlaps=%+v", item1.Overlaps)
	}

	// 5. Auto-archive & ArchiveAllHistory MUST protect pending_prod tasks!
	oldTime := now.Add(-30 * 24 * time.Hour)
	normalOldDone := domain.Task{
		ID: "t_old_normal", ExternalID: "ext_old_normal", Title: "普通已完成旧任务", Source: domain.SourceLocal, Status: domain.StatusDone,
		CompletedAt: &oldTime, CreatedAt: oldTime, UpdatedAt: oldTime,
	}
	if err := st.SaveTask(ctx, normalOldDone); err != nil {
		t.Fatal(err)
	}
	// Backdate t_rel_1 completion to 30 days ago to test AutoArchiveStaleHistory protection
	_, _ = st.UpdateTask(ctx, "t_rel_1", func(cur *domain.Task) (bool, error) {
		cur.CompletedAt = &oldTime
		cur.UpdatedAt = oldTime
		return true, nil
	})
	cfg, _ := st.LoadSettings(ctx)
	cfg.AutoArchiveDays = 7
	_ = st.SaveSettings(ctx, cfg)

	autoArchived := sched.AutoArchiveStaleHistory(ctx, now)
	if autoArchived != 1 {
		t.Fatalf("expected only normalOldDone (1) to be auto-archived, got %d", autoArchived)
	}
	gotRel1, _ := st.GetTask(ctx, "t_rel_1")
	if gotRel1.Status == domain.StatusArchived {
		t.Fatal("pending_prod task t_rel_1 must NEVER be auto-archived!")
	}
	bulkArchived, err := sched.ArchiveAllHistory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Only t_direct (released_prod) may archive; both pending_prod tasks stay protected!
	if bulkArchived != 1 {
		t.Fatalf("expected ArchiveAllHistory to skip pending_prod and archive only t_direct (1), got %d", bulkArchived)
	}
	gotRel2, _ := st.GetTask(ctx, "t_rel_2")
	if gotRel2.Status == domain.StatusArchived {
		t.Fatal("pending_prod task t_rel_2 must NEVER be archived by ArchiveAllHistory!")
	}

	// 6. Selective release analysis warns on unselected coupled task (selecting ONLY t_rel_2 while t_rel_1 shares files/configs!)
	selAnalysis, err := sched.AnalyzeReleasePlan(ctx, []string{"t_rel_2"}, false)
	if err != nil {
		t.Fatalf("AnalyzeReleasePlan selective: %v", err)
	}
	if !strings.Contains(selAnalysis.ScopeLabel, "自选") || len(selAnalysis.UnselectedCoupledIDs) == 0 {
		t.Fatalf("expected selective analysis to warn about unselected coupled t_rel_1, got %+v", selAnalysis)
	}

	// Whole release analysis covers both and produces Tech + Announcement Markdown
	wholeAnalysis, err := sched.AnalyzeReleasePlan(ctx, nil, false)
	if err != nil {
		t.Fatalf("AnalyzeReleasePlan whole: %v", err)
	}
	if !strings.Contains(wholeAnalysis.ScopeLabel, "整体") || len(wholeAnalysis.SelectedTaskIDs) != 2 {
		t.Fatalf("expected whole release with 2 tasks, got %+v", wholeAnalysis)
	}
	if !strings.Contains(wholeAnalysis.TechMarkdown, "订单超时配置优化") || !strings.Contains(wholeAnalysis.AnnouncementMarkdown, "生产发布") {
		t.Fatalf("expected rich TechMarkdown and AnnouncementMarkdown, got tech=%q ann=%q", wholeAnalysis.TechMarkdown, wholeAnalysis.AnnouncementMarkdown)
	}

	// 7. Reopen / ResetTaskToInbox automatically blocks pending_prod item while preserving manual notes
	if err := sched.ResetTaskToInbox(ctx, "t_rel_1"); err != nil {
		t.Fatalf("ResetTaskToInbox: %v", err)
	}
	blockedT1, _ := st.GetTask(ctx, "t_rel_1")
	if blockedT1.Release == nil || !blockedT1.Release.Blocked || blockedT1.Release.Notes != "手工补充的灰度说明" {
		t.Fatalf("expected ResetTaskToInbox to block t_rel_1 and preserve manual notes, got %+v", blockedT1.Release)
	}
	// Whole release now skips blocked t_rel_1 and includes only unblocked t_rel_2
	useAIFalse := false
	deployTask, _, err := sched.CreateReleaseDeployTask(ctx, domain.CreateReleaseDeployTaskRequest{
		Mode:  "deploy",
		Batch: "v1.2.0",
		UseAI: &useAIFalse,
	})
	if err != nil {
		t.Fatalf("CreateReleaseDeployTask: %v", err)
	}
	if deployTask.Release == nil || len(deployTask.Release.SourceTaskIDs) != 1 || deployTask.Release.SourceTaskIDs[0] != "t_rel_2" {
		t.Fatalf("expected deploy task linked only to non-blocked t_rel_2, got %+v", deployTask.Release)
	}

	// 8. Manual release entry + MarkTasksReleased + Revert rollback
	manualTask, err := sched.SaveReleaseManifest(ctx, domain.SaveReleaseManifestRequest{
		Title:   "手工登记：生产 Nginx 限流调整",
		Stage:   domain.ReleaseStagePendingProd,
		Configs: []string{"nginx: limit_req 100r/s"},
	})
	if err != nil || manualTask == nil || !manualTask.Release.ManualEntry {
		t.Fatalf("manual SaveReleaseManifest failed: task=%+v err=%v", manualTask, err)
	}
	marked, err := sched.MarkTasksReleased(ctx, domain.MarkReleasedRequest{
		TaskIDs: []string{"t_rel_2", manualTask.ID},
		Batch:   "v1.2.0",
		Notes:   "已灰度全量发布",
	})
	if err != nil || marked != 2 {
		t.Fatalf("MarkTasksReleased expected 2, got %d err=%v", marked, err)
	}
	// Revert manualTask back to pending_prod (rollback/misclick)
	reverted, err := sched.MarkTasksReleased(ctx, domain.MarkReleasedRequest{
		TaskIDs: []string{manualTask.ID},
		Revert:  true,
	})
	if err != nil || reverted != 1 {
		t.Fatalf("MarkTasksReleased revert expected 1, got %d err=%v", reverted, err)
	}
	gotManual, _ := st.GetTask(ctx, manualTask.ID)
	if gotManual.Release == nil || gotManual.Release.Stage != domain.ReleaseStagePendingProd {
		t.Fatalf("expected manualTask reverted to pending_prod, got %+v", gotManual.Release)
	}
}

func TestReleaseCenterHardenedEdgeCases(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, nil, sources.NewSyncer(st), nil, nil, nil)
	now := time.Now().UTC()

	// 1. Unrelated single-repo services touching same relative path src/main.go must NOT falsely overlap!
	_ = st.SaveTask(ctx, domain.Task{
		ID: "svc_a_1", ExternalID: "ext_a_1", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "服务A调整入口",
		Release: &domain.ReleaseRecord{
			Stage:     domain.ReleaseStagePendingProd,
			Repos:     []domain.ReleaseRepoEntry{{Name: "service-a", Files: []string{"src/main.go"}}},
			Files:     []string{"src/main.go"},
			Configs:   []string{"timeout: 30s"},
			StagedAt:  &now,
			UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})
	later := now.Add(time.Minute)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "svc_b_1", ExternalID: "ext_b_1", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "服务B调整入口",
		Release: &domain.ReleaseRecord{
			Stage:     domain.ReleaseStagePendingProd,
			Repos:     []domain.ReleaseRepoEntry{{Name: "service-b", Files: []string{"src/main.go"}}},
			Files:     []string{"src/main.go"},
			Configs:   []string{"max_conn: 100"},
			StagedAt:  &later,
			UpdatedAt: later,
		},
		CreatedAt: later, UpdatedAt: later,
	})
	// 2. Newer released_prod hotfix overlapping service-a's YAML config key `timeout: 60s`
	evenLater := now.Add(2 * time.Minute)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "hotfix_a", ExternalID: "ext_hf_a", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "线上热修超时配置",
		Release: &domain.ReleaseRecord{
			Stage:      domain.ReleaseStageReleasedProd,
			DirectProd: true,
			Repos:      []domain.ReleaseRepoEntry{{Name: "service-a", Files: []string{"src/main.go"}}},
			Configs:    []string{"timeout: 60s"},
			StagedAt:   &evenLater,
			ReleasedAt: &evenLater,
			UpdatedAt:  evenLater,
		},
		CreatedAt: evenLater, UpdatedAt: evenLater,
	})

	tasks, _ := st.ListTasksLight(ctx)
	offlineView := BuildReleaseCenterViewFromTasks(tasks)
	if offlineView.PendingCount != 2 || offlineView.ReleasedCount != 1 || offlineView.CheckedAt.IsZero() {
		t.Fatalf("unexpected offline view counts: %+v", offlineView)
	}
	for _, it := range offlineView.Pending {
		if it.TaskID == "svc_b_1" && len(it.Overlaps) != 0 {
			t.Fatalf("unrelated repo service-b must NOT overlap service-a src/main.go, got %+v", it.Overlaps)
		}
		if it.TaskID == "svc_a_1" && (len(it.Overlaps) != 1 || it.Overlaps[0].OtherTaskID != "hotfix_a") {
			t.Fatalf("expected svc_a_1 to detect newer released_prod hotfix_a overlap, got %+v", it.Overlaps)
		}
	}
	ana, err := sched.AnalyzeReleasePlan(ctx, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	foundHotfixWarn := false
	for _, w := range ana.Warnings {
		if strings.Contains(w, "线上热修叠加风险") {
			foundHotfixWarn = true
		}
	}
	if !foundHotfixWarn {
		t.Fatalf("expected released_prod hotfix overlap warning, got warnings=%v", ana.Warnings)
	}

	// 3. Verify task DeployMode isolation & cannot self-stage
	useAIFalse := false
	verifyTask, _, err := sched.CreateReleaseDeployTask(ctx, domain.CreateReleaseDeployTaskRequest{Mode: "verify", UseAI: &useAIFalse})
	if err != nil || verifyTask.Release == nil || verifyTask.Release.DeployMode != "verify" {
		t.Fatalf("expected DeployMode=verify, got %+v err=%v", verifyTask, err)
	}
	if _, stageErr := sched.StageTaskRelease(ctx, verifyTask.ID, domain.ReleaseStagePendingProd, "", "", false); stageErr == nil {
		t.Fatal("expected StageTaskRelease to reject self-staging a verify/deploy task")
	}

	// 4. Empty TaskIDs in MarkTasksReleased marks all non-blocked pending_prod tasks (whole release)
	markedAll, err := sched.MarkTasksReleased(ctx, domain.MarkReleasedRequest{Batch: "v2.0"})
	if err != nil || markedAll != 2 {
		t.Fatalf("expected empty TaskIDs MarkTasksReleased to mark 2 pending tasks, got %d err=%v", markedAll, err)
	}
}
