package scheduler

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func runGitTestCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestDiffsBlobUploadAndCrossDeviceHydration(t *testing.T) {
	ctx := context.Background()
	schedA, stA := newWave4CTestScheduler(t)
	schedB, stB := newWave4CTestScheduler(t)

	repoDir := t.TempDir()
	runGitTestCmd(t, repoDir, "init", "-b", "main")
	runGitTestCmd(t, repoDir, "config", "user.email", "test@example.com")
	runGitTestCmd(t, repoDir, "config", "user.name", "Tester")

	filePath := filepath.Join(repoDir, "pkg", "hello.go")
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filePath, []byte("package pkg\n\nfunc Hello() string { return \"old\" }\n"), 0o644); err != nil {
		t.Fatalf("write init file: %v", err)
	}
	runGitTestCmd(t, repoDir, "add", ".")
	runGitTestCmd(t, repoDir, "commit", "-m", "initial")

	if err := os.WriteFile(filePath, []byte("package pkg\n\nfunc Hello() string { return \"new\" }\n"), 0o644); err != nil {
		t.Fatalf("write modified file: %v", err)
	}

	var mu sync.Mutex
	blobs := map[string][]byte{}
	var downloadCalls atomic.Int32
	uploadFn := func(_ context.Context, sha string, plain []byte) error {
		mu.Lock()
		blobs[sha] = append([]byte(nil), plain...)
		mu.Unlock()
		return nil
	}
	downloadFn := func(_ context.Context, sha string) ([]byte, error) {
		downloadCalls.Add(1)
		mu.Lock()
		b, ok := blobs[sha]
		mu.Unlock()
		if !ok {
			return nil, errors.New("not found")
		}
		return append([]byte(nil), b...), nil
	}
	schedA.SetBlobTransfer(uploadFn, downloadFn)
	schedB.SetBlobTransfer(uploadFn, downloadFn)

	now := time.Now().UTC()
	taskA := domain.Task{
		ID:            "tsk_diff_a",
		Source:        domain.SourceLocal,
		Title:         "Diff sync test",
		Status:        domain.StatusReview,
		WorkspacePath: repoDir,
		RepoPath:      repoDir,
		Files:         []domain.FileChange{{Path: "pkg/hello.go", Add: "+1", Del: "-1"}},
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := stA.SaveTask(ctx, taskA); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}

	schedA.uploadTaskScreenAndStepsNow(ctx, taskA.ID)

	updatedA, err := stA.GetTaskMeta(ctx, taskA.ID)
	if err != nil || updatedA == nil {
		t.Fatalf("GetTaskMeta A: %v", err)
	}
	if updatedA.DiffsBlobSHA256 == "" {
		t.Fatalf("expected DiffsBlobSHA256 to be uploaded and persisted")
	}

	// Host B has NO local WorkspacePath or RepoPath, only the synced DiffsBlobSHA256.
	taskB := domain.Task{
		ID:              "tsk_diff_b",
		Source:          domain.SourceLocal,
		Title:           "Diff sync test",
		Status:          domain.StatusReview,
		Files:           taskA.Files,
		DiffsBlobSHA256: updatedA.DiffsBlobSHA256,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := stB.SaveTask(ctx, taskB); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}

	diff1, ok := schedB.GetTaskFileDiffFromBlob(ctx, taskB.ID, "pkg/hello.go")
	if !ok {
		t.Fatalf("expected GetTaskFileDiffFromBlob to hydrate diff on host B")
	}
	if diff1.TaskID != taskB.ID || !strings.Contains(diff1.Diff, "return \"new\"") {
		t.Fatalf("unexpected hydrated diff: %+v", diff1)
	}

	// Second call must hit in-memory SHA cache (0 extra downloads).
	diff2, ok2 := schedB.GetTaskFileDiffFromBlob(ctx, taskB.ID, "pkg/hello.go")
	if !ok2 || diff2.Diff != diff1.Diff {
		t.Fatalf("expected cached diff on second lookup")
	}
	if got := downloadCalls.Load(); got != 1 {
		t.Fatalf("expected 1 blob download call (cached thereafter), got %d", got)
	}
}

func TestLinkedWorktreeCommitAndDiffDiscovery(t *testing.T) {
	ctx := context.Background()
	sched, st := newWave4CTestScheduler(t)

	wsRoot := t.TempDir()
	mainRepo := filepath.Join(wsRoot, "bffoona")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatalf("mkdir mainRepo: %v", err)
	}
	runGitTestCmd(t, mainRepo, "init", "-b", "main")
	runGitTestCmd(t, mainRepo, "config", "user.email", "test@example.com")
	runGitTestCmd(t, mainRepo, "config", "user.name", "Tester")

	baseFile := filepath.Join(mainRepo, "policy.txt")
	if err := os.WriteFile(baseFile, []byte("allow=all\n"), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}
	runGitTestCmd(t, mainRepo, "add", ".")
	runGitTestCmd(t, mainRepo, "commit", "-m", "init main")

	// Create linked worktree for WTFP-1987 with two commits (second follow-up commit omits ticket ID).
	wtDir := filepath.Join(wsRoot, "_worktrees", "bffoona-wtfp-1987-age-v3")
	if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
		t.Fatalf("mkdir wt parent: %v", err)
	}
	runGitTestCmd(t, mainRepo, "worktree", "add", "-b", "feat/wtfp-1987-age-v3", wtDir)
	if err := os.WriteFile(filepath.Join(wtDir, "policy.txt"), []byte("allow=v3\n"), 0o644); err != nil {
		t.Fatalf("write wt1: %v", err)
	}
	runGitTestCmd(t, wtDir, "add", ".")
	runGitTestCmd(t, wtDir, "commit", "-m", "feat(onboarding): initial v3 (WTFP-1987)")

	if err := os.WriteFile(filepath.Join(wtDir, "policy.txt"), []byte("allow=fail-closed\n"), 0o644); err != nil {
		t.Fatalf("write wt2: %v", err)
	}
	runGitTestCmd(t, wtDir, "add", ".")
	runGitTestCmd(t, wtDir, "commit", "-m", "fix(onboarding): default fail-closed under-14 policy")

	// Switch main repo onto a completely unrelated branch.
	runGitTestCmd(t, mainRepo, "checkout", "-b", "refactor/unrelated-branch")

	now := time.Now().UTC()
	task := domain.Task{
		ID:            "tsk_wt_1987",
		Source:        domain.SourceYunxiao,
		ExternalID:    "WTFP-1987",
		Title:         "【服务端】Onboarding 问卷 v3",
		Status:        domain.StatusReview,
		WorkspacePath: wsRoot,
		RepoPath:      wsRoot,
		BranchName:    "release/daily",
		DevOps:        &domain.DevOpsStatus{RepoName: "bffoona", Branch: "release/daily"},
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	repos := gitOpsDiscoverTaskRepos(ctx, &task)
	if len(repos) != 1 || filepath.Clean(repos[0].Dir) != filepath.Clean(wtDir) {
		t.Fatalf("expected linked worktree %s, got %+v", wtDir, repos)
	}

	commits := gitOpsFindTaskCommits(ctx, repos[0].Dir, &task)
	if len(commits) < 2 {
		t.Fatalf("expected both WTFP-1987 commits (initial + follow-up fix), got %v", commits)
	}

	files := sched.CollectTaskGitChanges(ctx, &task)
	if len(files) != 1 || files[0].Path != "bffoona/policy.txt" {
		t.Fatalf("expected bffoona/policy.txt from linked worktree, got %+v", files)
	}

	diffRes, err := sched.GetTaskFileDiff(ctx, task.ID, "bffoona/policy.txt")
	if err != nil {
		t.Fatalf("GetTaskFileDiff failed: %v", err)
	}
	if !strings.Contains(diffRes.Diff, "allow=fail-closed") {
		t.Fatalf("expected diff from follow-up fix commit in linked worktree, got:\n%s", diffRes.Diff)
	}
}
