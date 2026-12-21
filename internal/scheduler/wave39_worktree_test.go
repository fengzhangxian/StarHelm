package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave39WorktreeCleanupProtectsUnmergedDetachedAndMain(t *testing.T) {
	ctx := context.Background()
	sched, st, _, _ := gitDepsTestNewScheduler(t)
	repo := gitDepsTestInitRepo(t)

	// 1. Worktree branch with NO @{u} and 1 local commit ahead of main.
	aheadWT := filepath.Join(st.RootDir(), "tasks", "w39-ahead", "worktree")
	if err := os.MkdirAll(filepath.Dir(aheadWT), 0o755); err != nil {
		t.Fatalf("mkdir aheadWT: %v", err)
	}
	gitDepsTestRunGit(t, repo, "worktree", "add", "-b", "starhelm/w39-ahead", aheadWT)
	if err := os.WriteFile(filepath.Join(aheadWT, "local_work.txt"), []byte("unmerged commit\n"), 0o644); err != nil {
		t.Fatalf("write local_work.txt: %v", err)
	}
	gitDepsTestRunGit(t, aheadWT, "add", "local_work.txt")
	gitDepsTestRunGit(t, aheadWT, "commit", "-m", "local work ahead of main")

	// 2. Detached-HEAD worktree with 1 local commit.
	detachedWT := filepath.Join(st.RootDir(), "tasks", "w39-detached", "worktree")
	if err := os.MkdirAll(filepath.Dir(detachedWT), 0o755); err != nil {
		t.Fatalf("mkdir detachedWT: %v", err)
	}
	gitDepsTestRunGit(t, repo, "worktree", "add", "--detach", detachedWT)
	if err := os.WriteFile(filepath.Join(detachedWT, "detached_work.txt"), []byte("detached commit\n"), 0o644); err != nil {
		t.Fatalf("write detached_work.txt: %v", err)
	}
	gitDepsTestRunGit(t, detachedWT, "add", "detached_work.txt")
	gitDepsTestRunGit(t, detachedWT, "commit", "-m", "detached commit ahead of main")

	// 3. Clean worktree branch at main HEAD with NO @{u} (0 unique commits).
	cleanWT := filepath.Join(st.RootDir(), "tasks", "w39-clean", "worktree")
	if err := os.MkdirAll(filepath.Dir(cleanWT), 0o755); err != nil {
		t.Fatalf("mkdir cleanWT: %v", err)
	}
	gitDepsTestRunGit(t, repo, "worktree", "add", "-b", "starhelm/w39-clean", cleanWT)

	// 4. Ahead worktree with empty RepoPath (verifies porcelain main-worktree HEAD fallback).
	aheadNoRepoWT := filepath.Join(st.RootDir(), "tasks", "w39-ahead-norepo", "worktree")
	if err := os.MkdirAll(filepath.Dir(aheadNoRepoWT), 0o755); err != nil {
		t.Fatalf("mkdir aheadNoRepoWT: %v", err)
	}
	gitDepsTestRunGit(t, repo, "worktree", "add", "-b", "starhelm/w39-ahead-norepo", aheadNoRepoWT)
	if err := os.WriteFile(filepath.Join(aheadNoRepoWT, "local_norepo.txt"), []byte("unmerged without repoPath\n"), 0o644); err != nil {
		t.Fatalf("write local_norepo.txt: %v", err)
	}
	gitDepsTestRunGit(t, aheadNoRepoWT, "add", "local_norepo.txt")
	gitDepsTestRunGit(t, aheadNoRepoWT, "commit", "-m", "commit without repoPath")

	oldTime := time.Now().UTC().Add(-7 * 24 * time.Hour)
	tasks := []domain.Task{
		{
			ID: "w39-ahead", Source: domain.SourceLocal, ExternalID: "w39-ahead",
			Title: "未合并分支工作树", Status: domain.StatusDone,
			RepoPath: repo, WorkspacePath: aheadWT, BranchName: "starhelm/w39-ahead",
			IsCodeTask: true, CompletedAt: &oldTime,
		},
		{
			ID: "w39-detached", Source: domain.SourceLocal, ExternalID: "w39-detached",
			Title: "分离头指针本地提交工作树", Status: domain.StatusDone,
			RepoPath: repo, WorkspacePath: detachedWT,
			IsCodeTask: true, CompletedAt: &oldTime,
		},
		{
			ID: "w39-clean", Source: domain.SourceLocal, ExternalID: "w39-clean",
			Title: "干净工作树无上游", Status: domain.StatusDone,
			RepoPath: repo, WorkspacePath: cleanWT, BranchName: "starhelm/w39-clean",
			IsCodeTask: true, CompletedAt: &oldTime,
		},
		{
			ID: "w39-main-empty-repopath", Source: domain.SourceLocal, ExternalID: "w39-main-empty-repopath",
			Title: "主仓库目录且 RepoPath 为空", Status: domain.StatusDone,
			RepoPath: "", WorkspacePath: repo,
			IsCodeTask: true, CompletedAt: &oldTime,
		},
		{
			ID: "w39-ahead-norepo", Source: domain.SourceLocal, ExternalID: "w39-ahead-norepo",
			Title: "无 RepoPath 但有未合并提交", Status: domain.StatusDone,
			RepoPath: "", WorkspacePath: aheadNoRepoWT, BranchName: "starhelm/w39-ahead-norepo",
			IsCodeTask: true, CompletedAt: &oldTime,
		},
	}
	for _, tk := range tasks {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	cands, err := sched.ScanWorktreeCleanup(ctx, 0)
	if err != nil {
		t.Fatalf("ScanWorktreeCleanup: %v", err)
	}
	candByID := make(map[string]domain.WorktreeCleanupCandidate, len(cands))
	for _, c := range cands {
		candByID[c.TaskID] = c
	}

	// Case 1: unmerged branch with no @{u} -> unsafe.
	if c, ok := candByID["w39-ahead"]; !ok || c.SafeToClean || !strings.Contains(c.UnsafeReason, "未合并/未推送提交") {
		t.Fatalf("expected w39-ahead unsafe with unmerged commit reason, got ok=%v cand=%+v", ok, c)
	}
	// Case 2: detached HEAD with 1 local commit -> unsafe.
	if c, ok := candByID["w39-detached"]; !ok || c.SafeToClean || !strings.Contains(c.UnsafeReason, "未合并/未推送提交") {
		t.Fatalf("expected w39-detached unsafe with unmerged commit reason, got ok=%v cand=%+v", ok, c)
	}
	// Case 3: clean branch at main HEAD with no @{u} -> safe.
	if c, ok := candByID["w39-clean"]; !ok || !c.SafeToClean || c.UnsafeReason != "" {
		t.Fatalf("expected w39-clean safe, got ok=%v cand=%+v", ok, c)
	}
	// Case 4: main repo directory with empty RepoPath -> unsafe.
	if c, ok := candByID["w39-main-empty-repopath"]; !ok || c.SafeToClean || c.UnsafeReason != "主仓库目录不可作为 worktree 清理" {
		t.Fatalf("expected w39-main-empty-repopath unsafe as main repo checkout, got ok=%v cand=%+v", ok, c)
	}
	// Case 5: ahead worktree with empty RepoPath -> unsafe via worktree list fallback.
	if c, ok := candByID["w39-ahead-norepo"]; !ok || c.SafeToClean || !strings.Contains(c.UnsafeReason, "未合并/未推送提交") {
		t.Fatalf("expected w39-ahead-norepo unsafe via main worktree fallback, got ok=%v cand=%+v", ok, c)
	}

	// Clean all candidates: ONLY w39-clean may be removed; all protected directories must stay intact.
	res, err := sched.CleanWorktreeCandidates(ctx, []string{
		"w39-ahead", "w39-detached", "w39-clean", "w39-main-empty-repopath", "w39-ahead-norepo",
	})
	if err != nil {
		t.Fatalf("CleanWorktreeCandidates: %v", err)
	}
	if len(res.CleanedPaths) != 1 {
		t.Fatalf("expected exactly 1 cleaned path (w39-clean), got %+v", res)
	}
	if len(res.SkippedPaths) != 4 {
		t.Fatalf("expected 4 skipped protected paths, got %+v", res)
	}
	if _, err := os.Stat(cleanWT); !os.IsNotExist(err) {
		t.Fatalf("expected cleanWT removed, stat err=%v", err)
	}
	for _, protected := range []string{aheadWT, detachedWT, aheadNoRepoWT, repo} {
		if _, err := os.Stat(protected); err != nil {
			t.Fatalf("protected path %q MUST remain intact, stat err=%v", protected, err)
		}
	}
}

func TestWave39WorktreeCleanupWithRemotePushedNoUpstream(t *testing.T) {
	ctx := context.Background()
	sched, st, _, _ := gitDepsTestNewScheduler(t)
	repo := gitDepsTestInitRepo(t)

	bare := t.TempDir()
	gitDepsTestRunGit(t, bare, "init", "--bare")
	gitDepsTestRunGit(t, repo, "remote", "add", "origin", bare)
	gitDepsTestRunGit(t, repo, "push", "origin", "HEAD:refs/heads/main")
	gitDepsTestRunGit(t, repo, "fetch", "origin")

	pushedWT := filepath.Join(st.RootDir(), "tasks", "w39-pushed", "worktree")
	if err := os.MkdirAll(filepath.Dir(pushedWT), 0o755); err != nil {
		t.Fatalf("mkdir pushedWT: %v", err)
	}
	gitDepsTestRunGit(t, repo, "worktree", "add", "-b", "starhelm/w39-pushed", pushedWT)
	if err := os.WriteFile(filepath.Join(pushedWT, "pushed.txt"), []byte("pushed commit\n"), 0o644); err != nil {
		t.Fatalf("write pushed.txt: %v", err)
	}
	gitDepsTestRunGit(t, pushedWT, "add", "pushed.txt")
	gitDepsTestRunGit(t, pushedWT, "commit", "-m", "pushed without upstream tracking")
	// Push to remote WITHOUT setting @{u}, then fetch so refs/remotes/origin/starhelm/w39-pushed exists.
	gitDepsTestRunGit(t, pushedWT, "push", "origin", "HEAD:refs/heads/starhelm/w39-pushed")
	gitDepsTestRunGit(t, repo, "fetch", "origin")

	oldTime := time.Now().UTC().Add(-5 * 24 * time.Hour)
	if err := st.SaveTask(ctx, domain.Task{
		ID: "w39-pushed", Source: domain.SourceLocal, ExternalID: "w39-pushed",
		Title: "已推送到远端但无上游追踪", Status: domain.StatusDone,
		RepoPath: repo, WorkspacePath: pushedWT, BranchName: "starhelm/w39-pushed",
		IsCodeTask: true, CompletedAt: &oldTime,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	cands, err := sched.ScanWorktreeCleanup(ctx, 0)
	if err != nil {
		t.Fatalf("ScanWorktreeCleanup: %v", err)
	}
	if len(cands) != 1 || !cands[0].SafeToClean {
		t.Fatalf("expected pushed commit reachable from remote to be SafeToClean=true, got %+v", cands)
	}
}
