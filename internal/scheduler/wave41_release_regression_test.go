package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave41_RunReleaseAutoRegressionPreservesRemoteHostAndResolvesRepo(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	sc.SetSyncCoordinator(newMockSyncCoord("host-A", "Desktop-A"))

	now := time.Now().UTC()
	orig := domain.Task{
		ID:            "deploy_w41_remote_1",
		Source:        domain.SourceLocal,
		Title:         "生产发布：v1.9",
		Status:        domain.StatusDone,
		OwnerHostID:   "host-B",
		OwnerHostName: "MacBook-B",
		RepoPath:      "/Users/mac/foreign-only-order-repo",
		RepoLabel:     "order-service",
		Release: &domain.ReleaseRecord{
			DeployMode:    "deploy",
			Batch:         "v1.9",
			SourceTaskIDs: []string{"src_w41_1"},
			Repos: []domain.ReleaseRepoEntry{
				{
					Name:            "order-service",
					Dir:             "/Users/mac/foreign-only-order-repo",
					RepoCanonicalID: "git/acme/order-service",
					Branch:          "main",
					Commit:          "abc12345",
				},
			},
			VerifyChecklist: []domain.ReleaseVerifyCheckItem{
				{ID: "chk_ro_1", Text: "检查线上订单查询接口返回 200 且日志无报错", Category: "auto_readonly"},
				{ID: "chk_ro_2", Text: "核对订单详情页数据展示正确", Category: "auto_readonly"},
				{ID: "chk_mw_1", Text: "使用测试账号新增一笔订单确认落库", Category: "manual_write"},
			},
			UpdatedAt: now,
		},
	}
	if err := st.SaveTask(ctx, orig); err != nil {
		t.Fatalf("SaveTask orig: %v", err)
	}

	// Case 1: unmapped foreign-OS repo path -> TargetHostID + RepoLabel + Release.Repos preserved, nonexistent foreign RepoPath & Dir cleared.
	res, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
		DeployTaskID: orig.ID,
		CheckIDs:     []string{"chk_ro_1"},
	})
	if err != nil {
		t.Fatalf("RunReleaseAutoRegression (unmapped): %v", err)
	}
	if res == nil || res.Mode != "created" || res.Task == nil {
		t.Fatalf("expected created regression task, got %+v", res)
	}
	reg := res.Task
	if reg.TargetHostID != "host-B" {
		t.Fatalf("expected TargetHostID=host-B, got %q", reg.TargetHostID)
	}
	if reg.RepoPath != "" {
		t.Fatalf("expected nonexistent foreign RepoPath cleared to empty, got %q", reg.RepoPath)
	}
	if reg.RepoLabel != "order-service" {
		t.Fatalf("expected RepoLabel=order-service, got %q", reg.RepoLabel)
	}
	if reg.Release == nil || len(reg.Release.Repos) != 1 {
		t.Fatalf("expected inherited Release.Repos with 1 entry, got %+v", reg.Release)
	}
	if reg.Release.Repos[0].RepoCanonicalID != "git/acme/order-service" || reg.Release.Repos[0].Name != "order-service" || reg.Release.Repos[0].Dir != "" {
		t.Fatalf("expected Release.Repos canonical metadata preserved with cleared foreign Dir, got %+v", reg.Release.Repos[0])
	}

	// Confirm persisted record matches returned task.
	persisted, err := st.GetTask(ctx, reg.ID)
	if err != nil || persisted == nil {
		t.Fatalf("GetTask persisted regression: %v", err)
	}
	if persisted.TargetHostID != "host-B" || persisted.RepoPath != "" || persisted.RepoLabel != "order-service" || len(persisted.Release.Repos) != 1 {
		t.Fatalf("unexpected persisted regression task: target=%q repo=%q label=%q repos=%+v",
			persisted.TargetHostID, persisted.RepoPath, persisted.RepoLabel, persisted.Release.Repos)
	}

	// Case 2: once mapped locally via local_repo_mappings, regression task resolves local RepoPath & Repo Dir while keeping TargetHostID.
	localDir := t.TempDir()
	if err := st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: "git/acme/order-service",
		RepoName:        "order-service",
		LocalPath:       localDir,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}
	resMapped, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
		DeployTaskID: orig.ID,
		CheckIDs:     []string{"chk_ro_2"},
	})
	if err != nil {
		t.Fatalf("RunReleaseAutoRegression (mapped): %v", err)
	}
	if resMapped == nil || resMapped.Mode != "created" || resMapped.Task == nil {
		t.Fatalf("expected created mapped regression task, got %+v", resMapped)
	}
	if resMapped.Task.TargetHostID != "host-B" || filepath.Clean(resMapped.Task.RepoPath) != filepath.Clean(localDir) {
		t.Fatalf("expected TargetHostID=host-B and mapped RepoPath=%q, got target=%q repo=%q",
			localDir, resMapped.Task.TargetHostID, resMapped.Task.RepoPath)
	}
	if len(resMapped.Task.Release.Repos) != 1 || filepath.Clean(resMapped.Task.Release.Repos[0].Dir) != filepath.Clean(localDir) {
		t.Fatalf("expected Release.Repos[0].Dir=%q, got %+v", localDir, resMapped.Task.Release.Repos)
	}
}
