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

	// Test-only files (src/test/**, *_test.go, *.spec.ts) must NOT trigger noisy production overlap alerts
	testItems := []domain.ReleaseItemView{
		{
			TaskID: "t_test_only_1", Title: "单测改动1",
			Release: domain.ReleaseRecord{
				Stage: domain.ReleaseStagePendingProd,
				Repos: []domain.ReleaseRepoEntry{{Name: "bffoona", Files: []string{
					"bffoona-infra/src/test/java/com/yingta/bffoona/CohortMapperTest.java",
					"internal/foo_test.go",
				}}},
				UpdatedAt: now,
			},
		},
		{
			TaskID: "t_test_only_2", Title: "单测改动2",
			Release: domain.ReleaseRecord{
				Stage: domain.ReleaseStagePendingProd,
				Repos: []domain.ReleaseRepoEntry{{Name: "bffoona", Files: []string{
					"bffoona-infra/src/test/java/com/yingta/bffoona/CohortMapperTest.java",
					"internal/foo_test.go",
				}}},
				UpdatedAt: later,
			},
		},
	}
	relAnnotateOverlaps(testItems)
	if len(testItems[0].Overlaps) != 0 || len(testItems[1].Overlaps) != 0 {
		t.Fatalf("expected test-only files to be excluded from production overlaps, got %+v / %+v", testItems[0].Overlaps, testItems[1].Overlaps)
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

func TestReleaseExtractionBaselineSummaryOriginsAndCustomChanges(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, nil, sources.NewSyncer(st), nil, nil, nil)
	untouchedDir := initTestGitRepoForRelease(t)
	_, baseHead, _ := relGitBranchAndHead(ctx, untouchedDir)
	now := time.Now().UTC()

	// Reproduce real-world batch_1f41cf86 case:
	// - Started in untouched workspace repo with pre-existing dirty SQL/junk files
	// - Actual delivery happened in another repo (oona-web) via Codeup MR #127 -> main (743299f2)
	// - Summary has Markdown table & "三态联动" (NOT a deploy dependency!) + Kafka/ES changes
	tBatch := domain.Task{
		ID:          "batch_real_1",
		ExternalID:  "batch_real_1",
		Source:      domain.SourceLocal,
		SourceLabel: "批量 2 项",
		Title:       "批处理：素材后台-选择素材时加个全选单页 等 2 项",
		Description: "### 1. [云效 · WTFP-1485] 素材后台-选择素材时加个全选单页\n原任务链接：https://devops.aliyun.com/projex/project/abc/workitem/12345\n\n### 2. [拆分任务] 回归测试与验收\n验证所有分页场景。",
		Status:      domain.StatusDone,
		IsCodeTask:  true,
		RepoPath:    untouchedDir,
		Files: []domain.FileChange{
			{Path: ".claude", Add: "+new", Del: "-0"},
			{Path: "NUL", Add: "+new", Del: "-0"},
			{Path: "db/V20261104__sync_test_schema_for_production.sql", Add: "+new", Del: "-0"},
		},
		Baseline: &domain.WorkspaceBaseline{
			RepoPath: untouchedDir,
			Commit:   baseHead,
			Branch:   "release/prod-test",
			PreExistingDirty: map[string]string{
				".claude/worktrees/agent-1":                       "dir",
				"NUL":                                             "e3b0c442",
				"db/V20261104__sync_test_schema_for_production.sql": "852a4629",
			},
			CapturedAt: now.Add(-10 * time.Minute),
		},
		Subtasks: []domain.BatchSubtask{
			{TaskID: "sub_1", Title: "素材后台-选择素材时加个全选单页", SourceLbl: "云效 · WTFP-1485", Done: true},
			{TaskID: "sub_2", Title: "回归测试与验收", SourceLbl: "拆分任务", Done: true},
		},
		Summary: strings.Join([]string{
			"已完成 **WTFP-1485（素材后台-选择素材时加个全选单页）** 交付。",
			"| 样式与单测 | [formal-catalog.css](file:///D:/work/oona-web/public/legacy/formal-catalog.css) | 回归测试 |",
			"- **三态联动**：单项取消勾选后自动切为半选态。",
			"- 流水线 `iot-web-oona-aliyun-ack-test` 运行 `#124` 状态：`SUCCESS`。",
			"- 云效 MR：已创建 [MR #127](https://codeup.aliyun.com/org/app/oona-web/change/127) 并合入 `main`，合并提交号：`743299f204461dd2644d07951eed163373ac8e09`。",
			"- Kafka 新增 Topic `oona.material.events`（6 分区），Elasticsearch 索引 `oona_materials_v2` 新增 mapping 字段。",
		}, "\n"),
		CompletedAt: &now,
		CreatedAt:   now.Add(-5 * time.Minute),
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, tBatch); err != nil {
		t.Fatal(err)
	}

	rec, err := sched.StageTaskRelease(ctx, "batch_real_1", domain.ReleaseStagePendingProd, "v1.3.0", "", false)
	if err != nil {
		t.Fatalf("StageTaskRelease batch_real_1: %v", err)
	}
	// 1. Untouched baseline workspace & pre-existing SQL/junk must be excluded; real oona-web MR #127 extracted!
	if len(rec.Repos) != 1 || rec.Repos[0].Name != "oona-web" || rec.Repos[0].MRID != "127" || rec.Repos[0].Branch != "main" || rec.Repos[0].Commit != "743299f2" {
		t.Fatalf("expected sole real repo oona-web MR #127 main@743299f2, got %+v", rec.Repos)
	}
	if len(rec.Migrations) != 0 {
		t.Fatalf("pre-existing baseline SQL must NOT leak into Migrations, got %v", rec.Migrations)
	}
	if len(rec.Dependencies) != 0 {
		t.Fatalf("generic UI '三态联动' must NOT leak into Dependencies, got %v", rec.Dependencies)
	}
	for _, vp := range rec.VerifyPoints {
		if strings.Contains(vp, "file:///") || strings.HasPrefix(vp, "|") {
			t.Fatalf("raw Markdown table or file:/// path leaked into VerifyPoints: %q", vp)
		}
	}
	// 2. Kafka & Elasticsearch auto-extracted into flexible CustomChanges!
	hasKafka, hasES := false, false
	for _, cc := range rec.CustomChanges {
		if cc.Category == "Kafka" {
			hasKafka = true
		}
		if cc.Category == "Elasticsearch" {
			hasES = true
		}
	}
	if !hasKafka || !hasES {
		t.Fatalf("expected Kafka & Elasticsearch in CustomChanges, got %+v", rec.CustomChanges)
	}

	// 3. Origins provenance & custom-change overlap detection!
	tOtherKafka := domain.Task{
		ID: "t_kafka_2", ExternalID: "t_kafka_2", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "调整素材事件分区",
		Release: &domain.ReleaseRecord{
			Stage:         domain.ReleaseStagePendingProd,
			CustomChanges: []domain.ReleaseCustomChange{{Category: "Kafka", Detail: "Topic oona.material.events 扩容至 12 分区"}},
			StagedAt:      &now,
			UpdatedAt:     now.Add(time.Minute),
		},
		CreatedAt: now, UpdatedAt: now,
	}
	_ = st.SaveTask(ctx, tOtherKafka)

	view, err := sched.ListReleaseCenter(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	var batchView *domain.ReleaseItemView
	for i := range view.Pending {
		if view.Pending[i].TaskID == "batch_real_1" {
			batchView = &view.Pending[i]
		}
	}
	if batchView == nil {
		t.Fatal("batch_real_1 missing from ReleaseCenterView")
	}
	if len(batchView.Origins) != 2 || batchView.Origins[0].ExternalID != "WTFP-1485" || !strings.Contains(batchView.Origins[0].SourceURL, "devops.aliyun.com") {
		t.Fatalf("expected enriched WTFP-1485 origin with Yunxiao URL, got %+v", batchView.Origins)
	}
	if batchView.Description == "" || batchView.FullSummary == "" {
		t.Fatal("expected full Description and FullSummary context on ReleaseItemView")
	}
	if len(batchView.Overlaps) == 0 {
		t.Fatalf("expected Kafka topic oona.material.events overlap with t_kafka_2, got none")
	}

	// 4. Negation & code-class guard: "无需修改 Apollo 配置 / 无需执行 SQL / 修复 KafkaConsumer 空指针" -> ZERO false positives!
	tNeg := domain.Task{
		ID:          "t_neg_guard",
		ExternalID:  "t_neg_guard",
		Source:      domain.SourceLocal,
		Status:      domain.StatusDone,
		IsCodeTask:  true,
		Title:       "修复消息消费空指针",
		Summary:     "本次无需修改 Apollo 配置，也无需执行 SQL 迁移脚本；仅修复了 KafkaConsumer 和 RedisTemplate 回调中的空指针异常，并合入 main（合并提交号：abcdef12）。",
		CompletedAt: &now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_ = st.SaveTask(ctx, tNeg)
	negRec, err := sched.StageTaskRelease(ctx, "t_neg_guard", domain.ReleaseStagePendingProd, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(negRec.Configs) != 0 || len(negRec.Migrations) != 0 || len(negRec.CustomChanges) != 0 {
		t.Fatalf("negation/code-ref summary must produce zero false changes, got configs=%v migs=%v custom=%v", negRec.Configs, negRec.Migrations, negRec.CustomChanges)
	}
	if len(negRec.ExtractWarnings) == 0 {
		t.Fatalf("expected rule-extracted unverified record to carry ExtractWarnings")
	}

	// 5. AI structured extraction merge preserves local Dir/MRURL + propagates AI uncertainties + 1-click ConfirmOnly clears warnings!
	aiRaw := `{"repos":[{"name":"oona-web","branch":"main","commit":"743299f2"}],"configs":["apollo: material.page.size=60"],"migrations":[],"customChanges":[{"category":"Nacos","detail":"更新灰度开关 gray.ratio=10%"}],"dependencies":[],"verifyPoints":["验证三类素材单页全选"],"uncertainties":["请确认测试环境 Nacos 与生产命名空间一致"]}`
	merged, ok := mergeAIExtractedManifest(tBatch, *rec, aiRaw, "test-ai")
	if !ok || merged.ExtractSource != "ai:test-ai" || len(merged.CustomChanges) != 1 || merged.CustomChanges[0].Category != "Nacos" {
		t.Fatalf("unexpected AI merged manifest: ok=%v rec=%+v", ok, merged)
	}
	if len(merged.Repos) != 1 || merged.Repos[0].MRID != "127" {
		t.Fatalf("expected AI merge to preserve verified MRID #127 from deterministic repo, got %+v", merged.Repos)
	}
	if len(merged.ExtractWarnings) == 0 || !strings.Contains(strings.Join(merged.ExtractWarnings, " "), "Nacos") {
		t.Fatalf("expected AI uncertainty warning to propagate, got %v", merged.ExtractWarnings)
	}
	confirmedTask, err := sched.SaveReleaseManifest(ctx, domain.SaveReleaseManifestRequest{TaskID: "t_neg_guard", ConfirmOnly: true})
	if err != nil || !confirmedTask.Release.VerifiedByUser || len(confirmedTask.Release.ExtractWarnings) != 0 {
		t.Fatalf("expected ConfirmOnly to mark VerifiedByUser and clear warnings, got %+v err=%v", confirmedTask, err)
	}
}

func TestReleaseForceAIAndCollabAutoDiscovery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, nil, sources.NewSyncer(st), nil, nil, nil)
	now := time.Now().UTC()

	// 1. Opaque ID filter & trailing-colon verify subheader filter
	if !relIsOpaqueOrInternalID("10daf15a0e8af40aa05c5838c7") || !relIsOpaqueOrInternalID("tsk_35d9321f") {
		t.Fatal("expected 24-hex Yunxiao UUID and tsk_* internal ID to be flagged opaque/internal")
	}
	if relIsOpaqueOrInternalID("WTFP-1485") {
		t.Fatal("human-readable ticket ID WTFP-1485 must NOT be flagged opaque")
	}
	verLines := relExtractLinesByPattern("单元测试与构建（独立 worktree 基线 origin/main）：\n测试流水线 iot-web-oona #124 已通过", relVerifyLineRe, 5)
	for _, vl := range verLines {
		if strings.HasSuffix(vl, "：") || strings.HasSuffix(vl, ":") {
			t.Fatalf("trailing-colon subheading must not leak into verifyPoints: %q", vl)
		}
	}

	// 2. ForceAI=true fails explicitly when no AI engine is ready (never silently downgrades to rules)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t_force_ai", ExternalID: "WTFP-2001", Source: domain.SourceLocal, Status: domain.StatusDone,
		Title: "测试强制 AI 提炼", Summary: "已修复支付超时回调。", CreatedAt: now, UpdatedAt: now,
	})
	if _, err := sched.SaveReleaseManifest(ctx, domain.SaveReleaseManifestRequest{
		TaskID:      "t_force_ai",
		AutoExtract: true,
		ForceAI:     true,
		AIEngine:    "auto",
	}); err == nil {
		t.Fatal("expected ForceAI=true to return explicit error when no AI engine is configured/ready")
	}

	// 3. ParseReleaseCollabText: ForceAI=true fails when no AI ready; ForceAI=false falls back to rules cleanly
	if _, err := sched.ParseReleaseCollabText(ctx, domain.ParseReleaseCollabTextRequest{
		Text:    "帮我把 WTFP-2002 也发一下，需要执行 db/20261205_add_col.sql，Apollo 加 order.limit=50",
		ForceAI: true,
	}); err == nil {
		t.Fatal("expected ParseReleaseCollabText with ForceAI=true to fail when no AI engine is ready")
	}
	parsedRule, err := sched.ParseReleaseCollabText(ctx, domain.ParseReleaseCollabTextRequest{
		Text:    "帮我把 WTFP-2002 也发一下\nSQL脚本：db/20261205_add_col.sql\nApollo配置：order.limit=50",
		ForceAI: false,
	})
	if err != nil || !parsedRule.Fallback || len(parsedRule.Migrations) == 0 || len(parsedRule.Configs) == 0 {
		t.Fatalf("expected non-forced ParseReleaseCollabText to extract SQL & config by rules, got %+v err=%v", parsedRule, err)
	}

	// 4. Real temporary Git repo: auto-detect colleague's uncaptured commit (zero hardcoded branch names!)
	repoDir := filepath.Join(t.TempDir(), "order-service")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, gErr := cmd.CombinedOutput()
		if gErr != nil {
			t.Fatalf("git %v failed: %v\n%s", args, gErr, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "release-next")
	runGit("config", "user.name", "MeOwner")
	runGit("config", "user.email", "me@example.com")
	_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("init\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "chore: initial baseline")
	baseSHA := runGit("rev-parse", "--short=8", "HEAD")

	// My own feature commit (staged in my pending_prod release manifest)
	_ = os.WriteFile(filepath.Join(repoDir, "my_feature.go"), []byte("package main\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "feat: my own feature WTFP-2010")
	mySHA := runGit("rev-parse", "--short=8", "HEAD")

	// Colleague Alice's commit landed on the SAME custom branch `release-next` with SQL + application.yml!
	_ = os.MkdirAll(filepath.Join(repoDir, "db", "migrations"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, "db", "migrations", "V20261205__colleague_idx.sql"), []byte("CREATE INDEX idx_a ON t(a);\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "application-prod.yml"), []byte("feature.alice: true\n"), 0o644)
	runGit("add", ".")
	runGit("-c", "user.name=ColleagueAlice", "-c", "user.email=alice@example.com", "commit", "-m", "feat: 优惠券并发限流 [WTFP-2099]")

	past := now.Add(-2 * time.Hour)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "rel_prev_prod", ExternalID: "rel_prev_prod", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "上次生产基线",
		Release: &domain.ReleaseRecord{
			Stage:      domain.ReleaseStageReleasedProd,
			Repos:      []domain.ReleaseRepoEntry{{Name: "order-service", Dir: repoDir, Branch: "release-next", Commit: baseSHA}},
			ReleasedAt: &past,
			UpdatedAt:  past,
		},
		CreatedAt: past, UpdatedAt: past,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t_my_pending", ExternalID: "WTFP-2010", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "我的功能",
		RepoPath: repoDir, BranchName: "release-next",
		Release: &domain.ReleaseRecord{
			Stage:     domain.ReleaseStagePendingProd,
			Repos:     []domain.ReleaseRepoEntry{{Name: "order-service", Dir: repoDir, Branch: "release-next", Commit: mySHA}},
			StagedAt:  &now,
			UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})

	// Also add a 2nd commit by ColleagueAlice (with a Chinese SQL path to verify -c core.quotepath=false)
	_ = os.WriteFile(filepath.Join(repoDir, "coupon_extra.go"), []byte("package main\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "db", "migrations", "20261205_新增索引.sql"), []byte("ALTER TABLE t ADD COLUMN c INT;\n"), 0o644)
	runGit("add", ".")
	runGit("-c", "user.name=ColleagueAlice", "-c", "user.email=alice@example.com", "commit", "-m", "test: 补全优惠券限流单测 [WTFP-2099]")

	scan, err := sched.scanReleaseCollabInternal(ctx, false, false, false, nil)
	if err != nil {
		t.Fatalf("ScanReleaseCollab failed: %v", err)
	}
	if len(scan.Candidates) != 1 {
		t.Fatalf("expected exactly 1 grouped colleague candidate on custom branch release-next, got %+v", scan.Candidates)
	}
	cand := scan.Candidates[0]
	if !cand.IsColleague || cand.Contributor != "ColleagueAlice" || cand.ExternalID != "WTFP-2099" || cand.Branch != "release-next" || len(cand.Commits) != 2 {
		t.Fatalf("unexpected candidate metadata: %+v", cand)
	}
	if len(cand.Migrations) == 0 || len(cand.Configs) == 0 {
		t.Fatalf("expected auto-inferred SQL migration & config from colleague files, got migs=%v cfgs=%v", cand.Migrations, cand.Configs)
	}
	if !strings.Contains(strings.Join(cand.Migrations, "\n"), "新增索引.sql") {
		t.Fatalf("expected unquoted UTF-8 Chinese SQL filename in migrations, got %v", cand.Migrations)
	}

	// AnalyzeReleasePlan BEFORE adopting must emit a 协同遗漏预警
	anaBefore, err := sched.AnalyzeReleasePlan(ctx, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	hasCollabAlert := false
	for _, w := range anaBefore.Warnings {
		if strings.Contains(w, "协同遗漏预警") && strings.Contains(w, "ColleagueAlice") {
			hasCollabAlert = true
		}
	}
	if !hasCollabAlert {
		t.Fatalf("expected AnalyzeReleasePlan to warn about uncaptured colleague commit, got %v", anaBefore.Warnings)
	}

	// 1-click AdoptReleaseCollab creates pending_prod task with Collaborative=true & Contributor & ALL commits, and is idempotent!
	adopted, err := sched.AdoptReleaseCollab(ctx, cand, "v2.5.0")
	if err != nil || adopted == nil || adopted.Release == nil || !adopted.Release.Collaborative || adopted.Release.Contributor != "ColleagueAlice" || len(adopted.Release.Repos[0].Commits) != 2 {
		t.Fatalf("unexpected adopted task: %+v err=%v", adopted, err)
	}
	adopted2, err := sched.AdoptReleaseCollab(ctx, cand, "v2.5.0")
	if err != nil || adopted2.ID != adopted.ID {
		t.Fatalf("expected AdoptReleaseCollab to be idempotent, got %v vs %v (err=%v)", adopted2, adopted.ID, err)
	}

	// Editing the adopted manifest via form save (omitting Dir/MRID/Commits/Files) must preserve metadata & extract MRID from MRURL!
	edited, err := sched.SaveReleaseManifest(ctx, domain.SaveReleaseManifestRequest{
		TaskID: adopted.ID,
		Batch:  "v2.5.0",
		Repos: []domain.ReleaseRepoEntry{{
			Name:   "order-service",
			Branch: "release-next",
			Commit: adopted.Release.Repos[0].Commit,
			MRURL:  "https://codeup.aliyun.com/org/app/order-service/change/88",
		}},
		Notes: "人工补充确认",
	})
	if err != nil || edited == nil || edited.Release == nil || len(edited.Release.Repos) != 1 {
		t.Fatalf("SaveReleaseManifest form edit failed: %+v err=%v", edited, err)
	}
	edRepo := edited.Release.Repos[0]
	if edRepo.Dir != repoDir || edRepo.MRID != "88" || len(edRepo.Commits) != 2 || len(edRepo.Files) == 0 {
		t.Fatalf("expected form save to preserve Dir/Commits/Files and extract MRID=88, got %+v", edRepo)
	}

	// Re-scanning after adopting & form-editing multi-commit candidate must still return 0 candidates (no N-1 resurfacing!)
	scanAfter, err := sched.scanReleaseCollabInternal(ctx, false, false, false, nil)
	if err != nil || len(scanAfter.Candidates) != 0 {
		t.Fatalf("expected 0 uncaptured candidates after adopting & editing multi-commit colleague candidate, got %+v err=%v", scanAfter.Candidates, err)
	}

	// Updating MRURL from /change/88 to /change/99 must update MRID to 99 (never stay stuck at 88!)
	edited2, err := sched.SaveReleaseManifest(ctx, domain.SaveReleaseManifestRequest{
		TaskID: adopted.ID,
		Batch:  "v2.5.0",
		Repos: []domain.ReleaseRepoEntry{{
			Name:   "order-service",
			Branch: "release-next",
			Commit: adopted.Release.Repos[0].Commit,
			MRURL:  "https://codeup.aliyun.com/org/app/order-service/change/99",
		}},
		Notes: "更新 MR 链接",
	})
	if err != nil || edited2.Release.Repos[0].MRID != "99" {
		t.Fatalf("expected updated MRURL to update MRID to 99, got %+v err=%v", edited2, err)
	}

	// Tech tokens like UTF-8 / SHA-256 must NOT be treated as issue tickets; adopting >=2 ticketless collab commits must NOT hit SQLite UNIQUE constraint!
	if tks := extractRealTickets("fix UTF-8 and SHA-256 encoding for JDK-17"); len(tks) != 0 {
		t.Fatalf("expected tech tokens to be ignored as tickets, got %v", tks)
	}
	a1, err := sched.AdoptReleaseCollab(ctx, domain.ReleaseCollabCandidate{ID: "git:repo:c1", Source: "git", Title: "无单号提交1", Contributor: "Bob"}, "v2.5.0")
	if err != nil || a1 == nil {
		t.Fatalf("AdoptReleaseCollab #1 without ExternalID failed: %v", err)
	}
	a2, err := sched.AdoptReleaseCollab(ctx, domain.ReleaseCollabCandidate{ID: "git:repo:c2", Source: "git", Title: "无单号提交2", Contributor: "Carol"}, "v2.5.0")
	if err != nil || a2 == nil || a2.ID == a1.ID {
		t.Fatalf("AdoptReleaseCollab #2 without ExternalID must succeed without SQLite UNIQUE collision: a1=%v a2=%v err=%v", a1, a2, err)
	}
}

func TestBatchUpdateReleaseBatchAndVersionArchives(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "rel_ver_arch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, nil, nil, nil, nil, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	_ = st.SaveTask(ctx, domain.Task{
		ID: "rel_v1", ExternalID: "ext_v1", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "需求 A",
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Repos: []domain.ReleaseRepoEntry{{Name: "bffoona", Branch: "main"}},
			StagedAt: &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "rel_v2", ExternalID: "ext_v2", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "需求 B",
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Repos: []domain.ReleaseRepoEntry{{Name: "oona-web", Branch: "main"}},
			StagedAt: &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})

	if n, err := sched.BatchUpdateReleaseBatch(ctx, domain.UpdateReleaseBatchRequest{
		TaskIDs: []string{"rel_v1", "rel_v2"},
		Batch:   "v1.3.0",
	}); err != nil || n != 2 {
		t.Fatalf("BatchUpdateReleaseBatch failed: n=%d err=%v", n, err)
	}
	if n, err := sched.MarkTasksReleased(ctx, domain.MarkReleasedRequest{
		TaskIDs:           []string{"rel_v1"},
		Batch:             "v1.3.0",
		ArchiveToVersion:  true,
		ArchiveConclusion: "第一批 bffoona 发布完成，线上回归通过。",
	}); err != nil || n != 1 {
		t.Fatalf("MarkTasksReleased #1 failed: n=%d err=%v", n, err)
	}
	if n, err := sched.MarkTasksReleased(ctx, domain.MarkReleasedRequest{
		TaskIDs:           []string{"rel_v2"},
		Batch:             "v1.3.0",
		ArchiveToVersion:  true,
		ArchiveConclusion: "第二批 oona-web 发布完成。",
	}); err != nil || n != 1 {
		t.Fatalf("MarkTasksReleased #2 failed: n=%d err=%v", n, err)
	}
	viewAfter, err := sched.ListReleaseCenter(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(viewAfter.VersionArchives) != 1 || viewAfter.VersionArchives[0].Version != "v1.3.0" || viewAfter.VersionArchives[0].TaskCount != 2 {
		t.Fatalf("unexpected VersionArchives: %+v", viewAfter.VersionArchives)
	}
	if !strings.Contains(viewAfter.VersionArchives[0].Conclusion, "第一批") || !strings.Contains(viewAfter.VersionArchives[0].Conclusion, "第二批") {
		t.Fatalf("expected merged conclusion across waves, got: %q", viewAfter.VersionArchives[0].Conclusion)
	}
	if _, err := sched.SaveReleaseVersionArchive(ctx, domain.SaveReleaseVersionArchiveRequest{
		Version:    "v1.3.0",
		Conclusion: "v1.3.0 全量发布验收通过。",
	}); err != nil {
		t.Fatalf("SaveReleaseVersionArchive failed: %v", err)
	}
	if err := sched.DeleteReleaseVersionArchive(ctx, "v1.3.0"); err != nil {
		t.Fatalf("DeleteReleaseVersionArchive failed: %v", err)
	}
	viewFinal, _ := sched.ListReleaseCenter(ctx, false)
	if len(viewFinal.VersionArchives) != 0 {
		t.Fatalf("expected archive deleted, got %+v", viewFinal.VersionArchives)
	}
}

func TestReleaseStaleBlockedAutoHealAndManualUnblock(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "rel_unblock.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, nil, nil, nil, nil, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	// Subtasks: sub_done settled (archived), sub_active still open (inbox)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_done", ExternalID: "WTFP-5001", Source: domain.SourceYunxiao, Status: domain.StatusArchived,
		Title: "已完成子单", SourceStatus: "已完成", CreatedAt: now, UpdatedAt: now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "sub_active", ExternalID: "WTFP-5002", Source: domain.SourceYunxiao, Status: domain.StatusInbox,
		Title: "返工中子单", SourceStatus: "再次打开", CreatedAt: now, UpdatedAt: now,
	})

	// 1. Stale blocked parent batch (all subtasks settled) -> must auto-heal & persist!
	_ = st.SaveTask(ctx, domain.Task{
		ID: "batch_stale", ExternalID: "batch_stale", Source: domain.SourceLocal, Status: domain.StatusDone,
		Title:    "批处理：旧阻塞应自愈",
		Subtasks: []domain.BatchSubtask{{TaskID: "sub_done", Title: "已完成子单", Done: true}},
		Release: &domain.ReleaseRecord{
			Stage:         domain.ReleaseStagePendingProd,
			Blocked:       true,
			BlockedReason: "批处理子项「已完成子单」远端已重新打开（再次打开）",
			StagedAt:      &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})

	// 2. Actively blocked parent batch (sub_active is inbox) -> must stay blocked!
	_ = st.SaveTask(ctx, domain.Task{
		ID: "batch_active_block", ExternalID: "batch_active_block", Source: domain.SourceLocal, Status: domain.StatusDone,
		Title:    "批处理：仍在返工子单",
		Subtasks: []domain.BatchSubtask{{TaskID: "sub_active", Title: "返工中子单", Done: true}},
		Release: &domain.ReleaseRecord{
			Stage:         domain.ReleaseStagePendingProd,
			Blocked:       true,
			BlockedReason: "批处理子项「返工中子单」远端已重新打开（再次打开）",
			StagedAt:      &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})

	// 3. Stale blocked archived single task -> must auto-heal & persist!
	_ = st.SaveTask(ctx, domain.Task{
		ID: "single_stale", ExternalID: "WTFP-5003", Source: domain.SourceYunxiao, Status: domain.StatusArchived,
		Title: "远端已修复归档单", SourceStatus: "已修复",
		Release: &domain.ReleaseRecord{
			Stage:         domain.ReleaseStagePendingProd,
			Blocked:       true,
			BlockedReason: "远端已重新打开（待确认）",
			StagedAt:      &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})

	view, err := sched.ListReleaseCenter(ctx, false)
	if err != nil {
		t.Fatalf("ListReleaseCenter: %v", err)
	}
	byID := map[string]domain.ReleaseItemView{}
	for _, it := range view.Pending {
		byID[it.TaskID] = it
	}
	if byID["batch_stale"].Release.Blocked {
		t.Fatalf("expected batch_stale to auto-heal blocked=false, got %+v", byID["batch_stale"].Release)
	}
	if byID["single_stale"].Release.Blocked {
		t.Fatalf("expected single_stale to auto-heal blocked=false, got %+v", byID["single_stale"].Release)
	}
	if !byID["batch_active_block"].Release.Blocked {
		t.Fatalf("expected batch_active_block to remain blocked=true while sub_active is inbox")
	}

	// Confirm auto-heal persisted to SQLite
	persistedBatch, _ := st.GetTask(ctx, "batch_stale")
	if persistedBatch == nil || persistedBatch.Release == nil || persistedBatch.Release.Blocked {
		t.Fatalf("expected batch_stale unblocked in SQLite store, got %+v", persistedBatch)
	}

	// Manual UnblockTaskRelease clears blocked flag explicitly and keeps it unblocked across ListReleaseCenter reloads even while sub_active is inbox
	unblocked, err := sched.UnblockTaskRelease(ctx, "batch_active_block")
	if err != nil || unblocked == nil || unblocked.Release == nil || unblocked.Release.Blocked || !unblocked.Release.BlockOverridden {
		t.Fatalf("UnblockTaskRelease failed: got=%+v err=%v", unblocked, err)
	}
	viewAfterManual, err := sched.ListReleaseCenter(ctx, false)
	if err != nil {
		t.Fatalf("ListReleaseCenter after manual unblock: %v", err)
	}
	for _, it := range viewAfterManual.Pending {
		if it.TaskID == "batch_active_block" && it.Release.Blocked {
			t.Fatalf("expected manual UnblockTaskRelease to remain unblocked across ListReleaseCenter reload, got %+v", it.Release)
		}
	}

	// Markdown collab text with YAML frontmatter + heading + version token
	mdDoc := "---\ntitle: ignored-fm\n---\n# 订单支付回调幂等优化\n版本：v1.4.0\n仓库：bffoona\n分支：main\nApollo配置：pay.callback.idempotent=true\nSQL：db/20261210_pay_idempotent.sql\n"
	parsed, err := sched.ParseReleaseCollabText(ctx, domain.ParseReleaseCollabTextRequest{
		Text:     mdDoc,
		FileName: "pay-idempotent-release.md",
		ForceAI:  false,
	})
	if err != nil {
		t.Fatalf("ParseReleaseCollabText md: %v", err)
	}
	if parsed.Title != "订单支付回调幂等优化" || parsed.Batch != "v1.4.0" || parsed.FileName != "pay-idempotent-release.md" {
		t.Fatalf("unexpected parsed md draft: %+v", parsed)
	}
	if len(parsed.Configs) == 0 || len(parsed.Migrations) == 0 {
		t.Fatalf("expected configs & migrations parsed from md, got %+v", parsed)
	}
}

func TestReleaseVerifyToDeployPipelineLoop(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "rel_pipe.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, nil, nil, nil, nil, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	// Create a real temp git repo so RefreshGitSnapshots updates stale commit & placeholder branch!
	repoDir := filepath.Join(t.TempDir(), "bffoona")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, gErr := cmd.CombinedOutput()
		if gErr != nil {
			t.Fatalf("git %v failed: %v\n%s", args, gErr, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")
	_ = os.WriteFile(filepath.Join(repoDir, "app.go"), []byte("package main\n// v1\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "feat: initial")
	sha1 := runGit("rev-parse", "--short=8", "HEAD")

	_ = st.SaveTask(ctx, domain.Task{
		ID: "p_item_1", ExternalID: "WTFP-6001", Source: domain.SourceLocal, Status: domain.StatusDone,
		Title: "优化 bffoona 开关与白名单", RepoPath: repoDir,
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Batch: "v1.3.0",
			Repos: []domain.ReleaseRepoEntry{{
				Name:   "bffoona",
				Dir:    repoDir,
				Branch: "worktree 分支（分支名未提供，需人工确认）",
				Commit: sha1,
			}},
			Configs:         []string{"bffoona.whitelist=true"},
			ExtractWarnings: []string{"分支名未提供，需人工确认"},
			StagedAt:        &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})

	useAIFalse := false
	// 1. Round 1 Verify task
	v1, _, err := sched.CreateReleaseDeployTask(ctx, domain.CreateReleaseDeployTaskRequest{
		TaskIDs: []string{"p_item_1"}, Mode: "verify", Batch: "v1.3.0", UseAI: &useAIFalse,
	})
	if err != nil || v1 == nil || v1.Release == nil || v1.Release.DeployMode != "verify" || v1.Release.VerifyRound != 1 {
		t.Fatalf("Round 1 verify create failed: v1=%+v err=%v", v1, err)
	}
	// Simulate agent finding an issue in Round 1 and entering review
	_, _ = st.UpdateTask(ctx, v1.ID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusReview
		cur.Summary = "发现 1 个问题：bffoona 缺少边界校验提交，分支名占位符需确认"
		return true, nil
	})

	// 2. User fixes the issue in repo (new commit sha2) and clicks「再核一轮」
	_ = os.WriteFile(filepath.Join(repoDir, "app.go"), []byte("package main\n// v2 fixed\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "fix: boundary validation")
	sha2 := runGit("rev-parse", "--short=8", "HEAD")

	reverifyRes, err := sched.SyncReleaseVerifyResult(ctx, domain.SyncReleaseVerifyRequest{
		VerifyTaskID:       v1.ID,
		Outcome:            "issues",
		CreateReverifyTask: true,
		UseAI:              &useAIFalse,
	})
	if err != nil || reverifyRes.NextTask == nil {
		t.Fatalf("SyncReleaseVerifyResult(reverify) failed: %+v err=%v", reverifyRes, err)
	}
	v2 := reverifyRes.NextTask
	if v2.Release == nil || v2.Release.DeployMode != "verify" || v2.Release.VerifyRound != 2 || v2.Release.VerifyTaskID != v1.ID {
		t.Fatalf("expected round 2 verify linked to v1, got %+v", v2.Release)
	}
	if !strings.Contains(v2.Description, "上一轮核对（第 1 轮）") || !strings.Contains(v2.Description, "边界校验提交") {
		t.Fatalf("expected round 2 prompt to inherit round 1 findings, got:\n%s", v2.Description)
	}
	v1AfterReverify, _ := st.GetTask(ctx, v1.ID)
	if v1AfterReverify.Status != domain.StatusDone || v1AfterReverify.Release.VerifyStatus != "issues" {
		t.Fatalf("expected v1 closed with issues status, got st=%s vs=%s", v1AfterReverify.Status, v1AfterReverify.Release.VerifyStatus)
	}

	// 3. Round 2 Verify passes -> user clicks「同步并派发生产发布」
	_, _ = st.UpdateTask(ctx, v2.ID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusReview
		cur.Summary = "核对通过（可发布）：bffoona main 最新提交已核验无误，Apollo 配置已确认。"
		return true, nil
	})
	promoteRes, err := sched.SyncReleaseVerifyResult(ctx, domain.SyncReleaseVerifyRequest{
		VerifyTaskID:     v2.ID,
		Outcome:          "passed",
		CreateDeployTask: true,
		UseAI:            &useAIFalse,
	})
	if err != nil || promoteRes.NextTask == nil {
		t.Fatalf("SyncReleaseVerifyResult(deploy) failed: %+v err=%v", promoteRes, err)
	}
	if promoteRes.SyncedCount != 1 || promoteRes.RefreshedRepoCount != 1 {
		t.Fatalf("expected 1 synced item and 1 refreshed repo, got synced=%d repos=%d", promoteRes.SyncedCount, promoteRes.RefreshedRepoCount)
	}

	// Verify source item now has VerifiedByUser=true, ExtractWarnings cleared, branch fixed to main, commit updated to sha2!
	srcAfter, _ := st.GetTask(ctx, "p_item_1")
	if srcAfter == nil || srcAfter.Release == nil || !srcAfter.Release.VerifiedByUser || len(srcAfter.Release.ExtractWarnings) != 0 {
		t.Fatalf("expected source item verified & warnings cleared, got %+v", srcAfter.Release)
	}
	if srcAfter.Release.Repos[0].Branch != "main" || srcAfter.Release.Repos[0].Commit != sha2 {
		t.Fatalf("expected repo synced to main@%s, got %+v", sha2, srcAfter.Release.Repos[0])
	}

	// Verify spawned deploy task inherits Round 2 conclusion AND updated sha2 in TechMarkdown!
	dep := promoteRes.NextTask
	if dep.Release == nil || dep.Release.DeployMode != "deploy" || dep.Release.VerifyTaskID != v2.ID || dep.Release.VerifyRound != 2 {
		t.Fatalf("unexpected deploy task release metadata: %+v", dep.Release)
	}
	if !strings.Contains(dep.Description, "核对通过（可发布）") || !strings.Contains(dep.Description, sha2) {
		t.Fatalf("expected deploy task description to carry verified conclusion AND updated sha2=%s, got:\n%s", sha2, dep.Description)
	}

	// Verify v2 is linked forward to dep & marked promoted, and ReleaseCenterView.Pipelines exposes it!
	v2After, _ := st.GetTask(ctx, v2.ID)
	if v2After.Status != domain.StatusDone || v2After.Release.DeployTaskID != dep.ID || v2After.Release.VerifyStatus != "promoted" {
		t.Fatalf("expected v2 promoted & linked to dep, got st=%s rel=%+v", v2After.Status, v2After.Release)
	}
	view, err := sched.ListReleaseCenter(ctx, false)
	if err != nil || len(view.Pipelines) == 0 {
		t.Fatalf("expected active pipelines in ReleaseCenterView, got %+v err=%v", view.Pipelines, err)
	}
	if view.Pipelines[0].TaskID != dep.ID || view.Pipelines[0].DeployMode != "deploy" || view.Pipelines[0].VerifyTaskID != v2.ID {
		t.Fatalf("expected newest pipeline run to be linked deploy task, got %+v", view.Pipelines[0])
	}
}

func TestReleaseVisualPipelineDriftGateResumeRollbackAndLiveScreenBackfill(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "rel_visual_pipe.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sched := New(st, nil, nil, nil, nil, nil)
	ctx := context.Background()
	now := time.Now().UTC()

	// Create real git repo with baseline prod commit (shaPrev) + pending commit (shaStage)
	repoDir := filepath.Join(t.TempDir(), "bffoona")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		out, gErr := cmd.CombinedOutput()
		if gErr != nil {
			t.Fatalf("git %v failed: %v\n%s", args, gErr, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")
	_ = os.WriteFile(filepath.Join(repoDir, "srv.go"), []byte("package main\n// prod v1\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "chore: prod baseline")
	shaPrev := runGit("rev-parse", "--short=8", "HEAD")

	_ = os.WriteFile(filepath.Join(repoDir, "srv.go"), []byte("package main\n// release v2\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "feat: new api")
	shaStage := runGit("rev-parse", "--short=8", "HEAD")

	past := now.Add(-24 * time.Hour)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "prev_prod_1", ExternalID: "prev_prod_1", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "上次生产版本",
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStageReleasedProd, Batch: "v1.2.0",
			Repos: []domain.ReleaseRepoEntry{{Name: "bffoona", Dir: repoDir, Branch: "main", Commit: shaPrev}},
			ReleasedAt: &past, UpdatedAt: past,
		},
		CreatedAt: past, UpdatedAt: past,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "pend_vis_1", ExternalID: "WTFP-7001", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "订单核心接口重构", RepoPath: repoDir,
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd, Batch: "v1.3.0",
			Repos:        []domain.ReleaseRepoEntry{{Name: "bffoona", Dir: repoDir, Branch: "main", Commit: shaStage}},
			Configs:      []string{"Apollo: order.v2.enabled=true"},
			Migrations:   []string{"db/20261210_order_v2.sql"},
			VerifyPoints: []string{"验证下单接口返回 200", "核查订单列表耗时 < 200ms"},
			StagedAt:     &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})

	// A) Seamless retroactive backfill for an ALREADY-RUNNING deploy task started on v0.1.93!
	started := now.Add(-9 * time.Minute)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "loc_live_legacy", ExternalID: "loc_live_legacy", Source: domain.SourceLocal, Status: domain.StatusRunning,
		Title: "生产发布：自选发布（运行中老任务）", StartedAt: &started,
		Release: &domain.ReleaseRecord{
			DeployMode: "deploy", SourceTaskIDs: []string{"pend_vis_1"}, Batch: "v1.3.0", UpdatedAt: started,
		},
		CreatedAt: started, UpdatedAt: started,
	})
	liveScreenSample := `
● Called 3 MCP tools (magpie/dbx__dbx_execute_batch ×3)
● Explored 2 files (starhelm-prompt.md, dev-workflow.md)
⣿ 1/7 steps · Running SQL migration batch... 1s
  └ ✓ 核对远端主干、MR、库与配置基线
    ● 执行前置 22 个生产 SQL 迁移
    ○ 发布生产 Apollo 配置并核对
    ○ 按序合并 MR 并跟踪 6 条流水线部署
    ○ 执行上线后 4 个 appmng 权限 SQL
    ○ 执行索引迁移与历史数据补数
    ○ 生产健康检查与核心业务验收
`
	if err := st.SaveTaskScreen(ctx, "loc_live_legacy", liveScreenSample); err != nil {
		t.Fatalf("SaveTaskScreen: %v", err)
	}
	viewLive, err := sched.ListReleaseCenter(ctx, false)
	if err != nil {
		t.Fatalf("ListReleaseCenter: %v", err)
	}
	var legacyPipe *domain.ReleasePipelineRunView
	for i := range viewLive.Pipelines {
		if viewLive.Pipelines[i].TaskID == "loc_live_legacy" {
			legacyPipe = &viewLive.Pipelines[i]
			break
		}
	}
	if legacyPipe == nil {
		t.Fatalf("expected loc_live_legacy in Pipelines, got %+v", viewLive.Pipelines)
	}
	if legacyPipe.TaskStatus != domain.StatusRunning {
		t.Fatalf("must never disrupt running legacy task status, got %s", legacyPipe.TaskStatus)
	}
	if len(legacyPipe.PipelineSteps) != 7 || legacyPipe.PipelineSteps[0].Status != "done" || legacyPipe.PipelineSteps[1].Status != "running" || legacyPipe.PipelineSteps[2].Status != "pending" {
		t.Fatalf("expected 7 parsed live steps without tool bullets, got %+v", legacyPipe.PipelineSteps)
	}
	if legacyPipe.EstRemainingSec <= 0 || len(legacyPipe.VerifyChecklist) != 2 || len(legacyPipe.RollbackPlan) == 0 {
		t.Fatalf("expected backfilled ETA/VerifyChecklist/RollbackPlan, got rem=%d checks=%d rb=%d", legacyPipe.EstRemainingSec, len(legacyPipe.VerifyChecklist), len(legacyPipe.RollbackPlan))
	}

	// B) Pre-flight drift detection catches late unverified commit!
	_ = os.WriteFile(filepath.Join(repoDir, "late.go"), []byte("package main\n// late commit\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "fix: late unverified hotfix")
	drift, err := sched.CheckReleaseDrift(ctx, domain.CheckReleaseDriftRequest{TaskIDs: []string{"pend_vis_1"}, FetchRemote: false})
	if err != nil || !drift.HasDrift || len(drift.Items) != 1 || drift.Items[0].AheadCount != 1 || !strings.Contains(strings.Join(drift.Items[0].NewCommits, "\n"), "late unverified hotfix") {
		t.Fatalf("expected pre-flight drift detection to catch late commit, got %+v err=%v", drift, err)
	}

	// C) New deploy task with High-Risk Gate + live markers + Gate Approval + Resume-from-Failure + Rollback
	useAIFalse := false
	gateTrue := true
	dep, _, err := sched.CreateReleaseDeployTask(ctx, domain.CreateReleaseDeployTaskRequest{
		TaskIDs: []string{"pend_vis_1"}, Mode: "deploy", Batch: "v1.3.0", UseAI: &useAIFalse, GateHighRisk: &gateTrue,
	})
	if err != nil || dep == nil || dep.Release == nil || len(dep.Release.PipelineSteps) < 4 {
		t.Fatalf("CreateReleaseDeployTask with gates failed: dep=%+v err=%v", dep, err)
	}
	if !dep.Release.GateHighRisk || len(dep.Release.VerifyChecklist) != 2 || len(dep.Release.RollbackPlan) == 0 {
		t.Fatalf("expected GateHighRisk + VerifyChecklist + RollbackPlan populated, got %+v", dep.Release)
	}
	if dep.Release.RollbackPlan[0].Name != "bffoona" || dep.Release.RollbackPlan[0].PrevCommit != shaPrev {
		t.Fatalf("expected RollbackPlan baseline commit=%s, got %+v", shaPrev, dep.Release.RollbackPlan[0])
	}

	// Ingest markers: preflight done -> migration waiting_gate -> checklist chk_1 done
	sched.tryIngestReleasePipelineMarkers(ctx, dep.ID, "[REL_STEP:start:preflight]\n[REL_STEP:done:preflight|分支基线一致]\n[REL_STEP:gate:migration|待执行 1 条 SQL]\n[REL_CHECK:done:chk_1|接口返回200]\n")
	afterMark, _ := st.GetTask(ctx, dep.ID)
	if afterMark.Release.PipelineSteps[0].Status != "done" || afterMark.Release.PipelineSteps[1].Status != "waiting_gate" || !afterMark.Release.VerifyChecklist[0].Checked {
		t.Fatalf("unexpected marker ingestion result: steps=%+v checks=%+v", afterMark.Release.PipelineSteps, afterMark.Release.VerifyChecklist)
	}

	// Approve high-risk gate (notifyAgent=false in unit test)
	notifyFalse := false
	afterGate, err := sched.UpdateReleaseStep(ctx, domain.UpdateReleaseStepRequest{
		TaskID: dep.ID, StepID: "migration", ApproveGate: true, NotifyAgent: &notifyFalse,
	})
	if err != nil || !afterGate.Release.PipelineSteps[1].GateApproved || afterGate.Release.PipelineSteps[1].Status != "running" {
		t.Fatalf("gate approval failed: got %+v err=%v", afterGate, err)
	}

	// Simulate migration failure -> ResumeReleaseDeploy skips completed preflight and starts from migration
	_, err = sched.UpdateReleaseStep(ctx, domain.UpdateReleaseStepRequest{
		TaskID: dep.ID, StepID: "migration", Status: "failed", Message: "SQL 锁超时",
	})
	if err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	resumed, err := sched.ResumeReleaseDeploy(ctx, domain.ResumeReleaseDeployRequest{
		DeployTaskID: dep.ID, Notes: "已解决锁竞争，继续执行",
	})
	if err != nil || resumed == nil || resumed.Release == nil || resumed.Release.ResumeFromStepID != "migration" {
		t.Fatalf("ResumeReleaseDeploy failed: got %+v err=%v", resumed, err)
	}
	if resumed.Release.PipelineSteps[0].Status != "done" || resumed.Release.PipelineSteps[1].Status != "pending" {
		t.Fatalf("expected resumed task to keep preflight=done and reset migration=pending, got %+v", resumed.Release.PipelineSteps)
	}

	// Create reverse-order rollback task
	rbTask, err := sched.CreateReleaseRollback(ctx, domain.CreateReleaseRollbackRequest{
		DeployTaskID: dep.ID, Reason: "线上回归异常",
	})
	if err != nil || rbTask == nil || rbTask.Release == nil || rbTask.Release.DeployMode != "rollback" || rbTask.Release.RollbackOfTaskID != dep.ID {
		t.Fatalf("CreateReleaseRollback failed: got %+v err=%v", rbTask, err)
	}
	if !strings.Contains(rbTask.Description, shaPrev) || len(rbTask.Release.PipelineSteps) < 2 {
		t.Fatalf("expected rollback task to target prev prod commit %s with rollback steps, got desc=%s steps=%+v", shaPrev, rbTask.Description, rbTask.Release.PipelineSteps)
	}

	// D) Regression: recording actualSec >= 5 on step completion MUST NOT deadlock SQLite UpdateTask+SetKV, and must persist median duration!
	if rbTask.Release.PipelineSteps[0].ID != "rb_preflight" || !rbTask.Release.PipelineSteps[0].RequiresGate {
		t.Fatalf("expected rollback task to start with gated rb_preflight step, got %+v", rbTask.Release.PipelineSteps[0])
	}
	startedEarlier := time.Now().UTC().Add(-15 * time.Second)
	_, _ = st.UpdateTask(ctx, rbTask.ID, func(cur *domain.Task) (bool, error) {
		cur.Release.PipelineSteps[1].Status = "running"
		cur.Release.PipelineSteps[1].StartedAt = &startedEarlier
		return true, nil
	})
	doneCtx, doneCancel := context.WithTimeout(ctx, 5*time.Second)
	defer doneCancel()
	if _, err := sched.UpdateReleaseStep(doneCtx, domain.UpdateReleaseStepRequest{
		TaskID: rbTask.ID, StepID: rbTask.Release.PipelineSteps[1].ID, Status: "done",
	}); err != nil {
		t.Fatalf("UpdateReleaseStep(done with actualSec>=15s) failed/deadlocked: %v", err)
	}
	durStats := sched.loadReleaseStepDurations(ctx)
	if stStat, ok := durStats["kind:rollback"]; !ok || stStat.MedianSec < 10 {
		t.Fatalf("expected persisted median duration for kind:rollback >= 10s, got %+v", durStats)
	}

	// E) Regression: multi-task same-repo CheckReleaseDrift must NOT false-alarm when another task in scope is already at live HEAD!
	shaLate := runGit("rev-parse", "--short=8", "HEAD")
	_ = st.SaveTask(ctx, domain.Task{
		ID: "pend_vis_2", ExternalID: "WTFP-7002", Source: domain.SourceLocal, Status: domain.StatusDone, Title: "最新主干提交项", RepoPath: repoDir,
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd, Batch: "v1.3.0",
			Repos:    []domain.ReleaseRepoEntry{{Name: "bffoona", Dir: repoDir, Branch: "main", Commit: shaLate}},
			StagedAt: &now, UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})
	noDrift, err := sched.CheckReleaseDrift(ctx, domain.CheckReleaseDriftRequest{
		TaskIDs: []string{"pend_vis_1", "pend_vis_2"}, FetchRemote: false,
	})
	if err != nil || noDrift.HasDrift {
		t.Fatalf("expected zero false drift when newest task in scope matches live HEAD %s, got %+v err=%v", shaLate, noDrift, err)
	}

	// F) Regression: placeholder/non-service repo names ("文档", "worktree") must be filtered out from deploy steps & rollback plan.
	noisePlan := domain.ReleaseAnalysisResult{
		RepoPlans: []domain.ReleaseRepoPlan{
			{Repo: "文档", LatestCommit: "11111111"},
			{Repo: "worktree", LatestCommit: "22222222"},
			{Repo: "bffoona", LatestCommit: shaLate},
		},
	}
	noiseSteps := buildDeployPipelineSteps(nil, noisePlan, false)
	for _, stp := range noiseSteps {
		if stp.Repo == "文档" || strings.EqualFold(stp.Repo, "worktree") {
			t.Fatalf("expected non-service repo filtered out from deploy steps, got %+v", noiseSteps)
		}
	}
	noiseRb := buildRollbackPlanEntries(nil, noisePlan)
	if len(noiseRb) != 1 || noiseRb[0].Name != "bffoona" {
		t.Fatalf("expected only real service repo in rollback plan, got %+v", noiseRb)
	}

	// G) Regression: already-finished legacy StatusReview deploy task with stale "running" step 0 and noise repos
	// must auto-reconcile on ListReleaseCenter (strip noise repos, finalize plan steps, clear OverdueStepID & ETA=0).
	staleStart := now.Add(-5 * time.Minute)
	_ = st.SaveTask(ctx, domain.Task{
		ID: "loc_stale_review", ExternalID: "loc_stale_review", Source: domain.SourceLocal, Status: domain.StatusReview,
		Title: "生产发布：自选发布（旧任务已发完待验收）", StartedAt: &staleStart,
		Release: &domain.ReleaseRecord{
			DeployMode: "deploy", SourceTaskIDs: []string{"pend_vis_1"}, Batch: "v1.3.0",
			PipelineSteps: []domain.ReleasePipelineStep{
				{ID: "preflight", Kind: "preflight", Title: "发前复检与主干核验", Status: "running", StartedAt: &staleStart, EstDurationSec: 60, Source: "plan"},
				{ID: "svc_bffoona", Kind: "service", Title: "bffoona", Repo: "bffoona", Status: "pending", EstDurationSec: 180, Source: "plan"},
				{ID: "svc_doc", Kind: "service", Title: "文档", Repo: "文档", Status: "pending", EstDurationSec: 180, Source: "plan"},
				{ID: "svc_wt", Kind: "service", Title: "worktree", Repo: "worktree", Status: "pending", EstDurationSec: 180, Source: "plan"},
			},
			RollbackPlan: []domain.ReleaseRollbackEntry{
				{Kind: "service", Name: "文档"},
				{Kind: "service", Name: "bffoona", PrevCommit: shaPrev},
			},
			OverdueStepID: "preflight", EstRemainingSec: 600, UpdatedAt: staleStart,
		},
		CreatedAt: staleStart, UpdatedAt: staleStart,
	})
	if _, err := sched.ListReleaseCenter(ctx, false); err != nil {
		t.Fatalf("ListReleaseCenter reconcile: %v", err)
	}
	reconciled, _ := st.GetTask(ctx, "loc_stale_review")
	if reconciled == nil || reconciled.Release == nil {
		t.Fatalf("expected loc_stale_review persisted")
	}
	if len(reconciled.Release.PipelineSteps) != 2 || len(reconciled.Release.RollbackPlan) != 1 {
		t.Fatalf("expected noise repos stripped (2 steps, 1 rollback), got steps=%+v rb=%+v", reconciled.Release.PipelineSteps, reconciled.Release.RollbackPlan)
	}
	for _, stp := range reconciled.Release.PipelineSteps {
		if stp.Status != "done" {
			t.Fatalf("expected finished uninstrumented review task steps reconciled to done, got %+v", reconciled.Release.PipelineSteps)
		}
	}
	if reconciled.Release.OverdueStepID != "" || reconciled.Release.EstRemainingSec != 0 {
		t.Fatalf("expected OverdueStepID='' and EstRemainingSec=0 after reconcile, got ov=%q rem=%d", reconciled.Release.OverdueStepID, reconciled.Release.EstRemainingSec)
	}

	// H) Checklist denoising + auto_readonly vs manual_write classification + live [REL_BASELINE] snapshot + RunReleaseAutoRegression mirroring!
	noisyChk := buildVerifyChecklistItems(domain.ReleaseAnalysisResult{
		VerifyChecklist: []string{
			"测试流水线 iot-web-oona-aliyun-ack-test #124",
			"单元测试与构建（独立 worktree 基线 origin/main）：",
			"node --test tests/legacy/*.test.mjs: 269/269 全部通过",
			"本地真实浏览器交互验收：驱动本地 mock 宿主实测",
			"管理后台社区-标签核验模块：点击翻页后列表内容确实刷新切换",
			"素材后台可正常新增和删除分类，删除后列表与前台一致",
		},
	})
	if len(noisyChk) != 2 || noisyChk[0].Category != "auto_readonly" || noisyChk[1].Category != "manual_write" {
		t.Fatalf("expected 2 clean classified checks (1 auto_readonly, 1 manual_write), got %+v", noisyChk)
	}

	// Live [REL_BASELINE] capture onto deploy task -> rollback prompt carries live image & pipeline & Apollo version!
	sched.tryIngestReleasePipelineMarkers(ctx, dep.ID, "[REL_BASELINE:service:bffoona|image=registry.cn/bffoona:prod-20261209 pipeline=#22 commit="+shaPrev+"]\n[REL_BASELINE:config:bffoona|apollo_release=#371]\n")
	depWithBase, _ := st.GetTask(ctx, dep.ID)
	if depWithBase.Release.RollbackPlan[0].BaselineSource != "live_snapshot" || depWithBase.Release.RollbackPlan[0].PrevImage != "registry.cn/bffoona:prod-20261209" || depWithBase.Release.RollbackPlan[0].PrevPipelineRun != "#22" {
		t.Fatalf("expected live rollback baseline captured, got %+v", depWithBase.Release.RollbackPlan)
	}
	rbLive, err := sched.CreateReleaseRollback(ctx, domain.CreateReleaseRollbackRequest{DeployTaskID: dep.ID, Reason: "验证实机基线回滚"})
	if err != nil || !strings.Contains(rbLive.Description, "registry.cn/bffoona:prod-20261209") || !strings.Contains(rbLive.Description, "#22") || !strings.Contains(rbLive.Description, "bffoona:#371") {
		t.Fatalf("expected rollback prompt to embed captured live baseline, err=%v desc=%s", err, rbLive.Description)
	}

	// RunReleaseAutoRegression targets only unchecked auto_readonly item & skips manual_write, and mirrors [REL_CHECK] back to parent deploy task!
	_, _ = st.UpdateTask(ctx, dep.ID, func(cur *domain.Task) (bool, error) {
		cur.Release.VerifyChecklist = noisyChk
		return true, nil
	})
	autoRes, err := sched.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{DeployTaskID: dep.ID})
	if err != nil || autoRes == nil || autoRes.Mode != "created" || autoRes.TargetCount != 1 || autoRes.ManualSkipped != 1 || autoRes.Task == nil {
		t.Fatalf("RunReleaseAutoRegression failed: res=%+v err=%v", autoRes, err)
	}
	sched.tryIngestReleasePipelineMarkers(ctx, autoRes.TaskID, "[REL_CHECK:done:chk_1|生产分页实测 200 无报错]\n")
	depAfterMirror, _ := st.GetTask(ctx, dep.ID)
	if !depAfterMirror.Release.VerifyChecklist[0].Checked || depAfterMirror.Release.VerifyChecklist[0].Status != "passed" || !strings.Contains(depAfterMirror.Release.VerifyChecklist[0].Evidence, "200") {
		t.Fatalf("expected standalone regression [REL_CHECK:done] mirrored to parent deploy task, got %+v", depAfterMirror.Release.VerifyChecklist)
	}
}
