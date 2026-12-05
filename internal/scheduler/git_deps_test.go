package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	"starhelm/internal/sysutil"
)

func gitDepsTestRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", full...)
	sysutil.HideCmdWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func gitDepsTestInitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	gitDepsTestRunGit(t, repo, "init")
	gitDepsTestRunGit(t, repo, "config", "user.name", "StarHelm Test")
	gitDepsTestRunGit(t, repo, "config", "user.email", "test@starhelm.local")
	gitDepsTestRunGit(t, repo, "config", "core.autocrlf", "false")

	files := map[string]string{
		"user_dirty.txt": "original user content\n",
		"agent_mod.txt":  "line1\nline2\nline3\n",
		"keep.txt":       "unchanged\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	gitDepsTestRunGit(t, repo, "add", ".")
	gitDepsTestRunGit(t, repo, "commit", "-m", "initial commit")
	return repo
}

func gitDepsTestNewScheduler(t *testing.T) (*Scheduler, *store.Store, *mockRunner, *atomic.Int32) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := agents.NewRegistry()
	claudeMock := &mockRunner{id: domain.StationClaude}
	reg.Register(claudeMock)

	var stateEvents atomic.Int32
	sched := New(st, probe.New(), sources.NewSyncer(st), reg, &mockNotifier{}, func(ev string, _ any) {
		if ev == "state:changed" {
			stateEvents.Add(1)
		}
	})
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: true, SupportsDetach: true},
	}
	sched.mu.Unlock()
	return sched, st, claudeMock, &stateEvents
}

func TestBaselineAndRollbackSurgical(t *testing.T) {
	ctx := context.Background()
	sched, st, _, stateEvents := gitDepsTestNewScheduler(t)
	repo := gitDepsTestInitRepo(t)

	// Non-git directory must return (nil, nil) gracefully.
	nonGit := t.TempDir()
	if b, err := CaptureWorkspaceBaseline(ctx, nonGit); err != nil || b != nil {
		t.Fatalf("expected (nil, nil) for non-git dir, got (%+v, %v)", b, err)
	}

	// Simulate pre-existing user local edits BEFORE agent dispatch.
	userDirtyContent := "user local edit MUST survive rollback\n"
	userUntrackedContent := "user draft file MUST survive rollback\n"
	if err := os.WriteFile(filepath.Join(repo, "user_dirty.txt"), []byte(userDirtyContent), 0o644); err != nil {
		t.Fatalf("write user_dirty: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "user_untracked.txt"), []byte(userUntrackedContent), 0o644); err != nil {
		t.Fatalf("write user_untracked: %v", err)
	}

	baseline, err := sched.CaptureWorkspaceBaseline(ctx, repo)
	if err != nil {
		t.Fatalf("CaptureWorkspaceBaseline: %v", err)
	}
	if baseline == nil || baseline.Commit == "" || baseline.Branch == "" {
		t.Fatalf("expected valid commit/branch in baseline, got %+v", baseline)
	}
	wantDirtyHash := sha256.Sum256([]byte(userDirtyContent))
	if got := baseline.PreExistingDirty["user_dirty.txt"]; got != hex.EncodeToString(wantDirtyHash[:]) {
		t.Fatalf("unexpected user_dirty.txt hash: got %q, want %q", got, hex.EncodeToString(wantDirtyHash[:]))
	}
	wantUntrackedHash := sha256.Sum256([]byte(userUntrackedContent))
	if got := baseline.PreExistingDirty["user_untracked.txt"]; got != hex.EncodeToString(wantUntrackedHash[:]) {
		t.Fatalf("unexpected user_untracked.txt hash: got %q, want %q", got, hex.EncodeToString(wantUntrackedHash[:]))
	}

	// Save task with baseline.
	task := domain.Task{
		ID:            "task-rollback-1",
		Source:        domain.SourceLocal,
		ExternalID:    "rb-1",
		Title:         "测试外科手术回滚",
		Status:        domain.StatusReview,
		RepoPath:      repo,
		WorkspacePath: repo,
		IsCodeTask:    true,
		Baseline:      baseline,
		Files: []domain.FileChange{
			{Path: "agent_mod.txt", Add: "+1", Del: "-1"},
			{Path: "agent_new.txt", Add: "+2", Del: "-0"},
		},
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// Simulate agent modifications AFTER dispatch.
	if err := os.WriteFile(filepath.Join(repo, "agent_mod.txt"), []byte("line1\nagent changed line2\nline3\n"), 0o644); err != nil {
		t.Fatalf("modify agent_mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "agent_new.txt"), []byte("brand new agent file\n"), 0o644); err != nil {
		t.Fatalf("create agent_new: %v", err)
	}

	// Preview rollback.
	preview, err := sched.PreviewAgentRollback(ctx, task.ID)
	if err != nil {
		t.Fatalf("PreviewAgentRollback: %v", err)
	}
	if len(preview.ToRevert) != 1 || preview.ToRevert[0] != "agent_mod.txt" {
		t.Fatalf("unexpected ToRevert: %+v", preview.ToRevert)
	}
	if len(preview.ToDelete) != 1 || preview.ToDelete[0] != "agent_new.txt" {
		t.Fatalf("unexpected ToDelete: %+v", preview.ToDelete)
	}
	if len(preview.ProtectedUserFiles) != 2 {
		t.Fatalf("expected 2 protected user files, got %+v", preview.ProtectedUserFiles)
	}

	// Execute surgical rollback.
	beforeEvents := stateEvents.Load()
	res, err := sched.RollbackAgentChanges(ctx, task.ID)
	if err != nil {
		t.Fatalf("RollbackAgentChanges: %v", err)
	}
	if len(res.RevertedFiles) != 1 || res.RevertedFiles[0] != "agent_mod.txt" {
		t.Fatalf("unexpected RevertedFiles: %+v", res.RevertedFiles)
	}
	if len(res.DeletedFiles) != 1 || res.DeletedFiles[0] != "agent_new.txt" {
		t.Fatalf("unexpected DeletedFiles: %+v", res.DeletedFiles)
	}
	if len(res.ProtectedUserFiles) != 2 {
		t.Fatalf("unexpected ProtectedUserFiles: %+v", res.ProtectedUserFiles)
	}
	if stateEvents.Load() <= beforeEvents {
		t.Fatalf("expected state:changed event to be emitted on rollback")
	}

	// Verify on-disk state: pre-existing user files 100% preserved, agent changes completely undone.
	gotUserDirty, err := os.ReadFile(filepath.Join(repo, "user_dirty.txt"))
	if err != nil || string(gotUserDirty) != userDirtyContent {
		t.Fatalf("user_dirty.txt was NOT preserved! got=%q err=%v", string(gotUserDirty), err)
	}
	gotUserUntracked, err := os.ReadFile(filepath.Join(repo, "user_untracked.txt"))
	if err != nil || string(gotUserUntracked) != userUntrackedContent {
		t.Fatalf("user_untracked.txt was NOT preserved! got=%q err=%v", string(gotUserUntracked), err)
	}
	gotAgentMod, err := os.ReadFile(filepath.Join(repo, "agent_mod.txt"))
	if err != nil || string(gotAgentMod) != "line1\nline2\nline3\n" {
		t.Fatalf("agent_mod.txt was NOT reverted! got=%q err=%v", string(gotAgentMod), err)
	}
	if _, err := os.Stat(filepath.Join(repo, "agent_new.txt")); !os.IsNotExist(err) {
		t.Fatalf("agent_new.txt should have been deleted, stat err=%v", err)
	}

	// Verify task.Files cleared and step recorded.
	updated, err := st.GetTask(ctx, task.ID)
	if err != nil || updated == nil {
		t.Fatalf("GetTask after rollback: %v", err)
	}
	if len(updated.Files) != 0 {
		t.Fatalf("expected task.Files cleared, got %+v", updated.Files)
	}
	if len(updated.Steps) == 0 || !strings.Contains(updated.Steps[len(updated.Steps)-1].Title, "外科手术回滚") {
		t.Fatalf("expected rollback step note, got %+v", updated.Steps)
	}

	// Fallback test when task.Baseline == nil: only task.Files should be candidate, user files still protected.
	if err := os.WriteFile(filepath.Join(repo, "agent_mod.txt"), []byte("fallback edit\n"), 0o644); err != nil {
		t.Fatalf("write fallback edit: %v", err)
	}
	noBaseTask := domain.Task{
		ID:            "task-no-baseline",
		Source:        domain.SourceLocal,
		ExternalID:    "rb-2",
		Title:         "无基线回退保护测试",
		Status:        domain.StatusReview,
		RepoPath:      repo,
		WorkspacePath: repo,
		Files:         []domain.FileChange{{Path: "agent_mod.txt"}},
	}
	if err := st.SaveTask(ctx, noBaseTask); err != nil {
		t.Fatalf("SaveTask noBaseTask: %v", err)
	}
	prevNoBase, err := sched.PreviewAgentRollback(ctx, noBaseTask.ID)
	if err != nil {
		t.Fatalf("PreviewAgentRollback (nil baseline): %v", err)
	}
	if len(prevNoBase.ToRevert) != 1 || prevNoBase.ToRevert[0] != "agent_mod.txt" {
		t.Fatalf("unexpected fallback ToRevert: %+v", prevNoBase.ToRevert)
	}
	if len(prevNoBase.ProtectedUserFiles) != 2 {
		t.Fatalf("expected user files protected without baseline, got %+v", prevNoBase.ProtectedUserFiles)
	}
}

func TestFileDiffChecklistAndLineFeedback(t *testing.T) {
	ctx := context.Background()
	sched, st, claudeMock, _ := gitDepsTestNewScheduler(t)
	repo := gitDepsTestInitRepo(t)

	// Modify tracked file + create untracked new file + create binary file.
	if err := os.WriteFile(filepath.Join(repo, "agent_mod.txt"), []byte("line1\nupdated-line2\nadded-line4\nline3\n"), 0o644); err != nil {
		t.Fatalf("modify tracked: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new_feature.go"), []byte("package demo\n\nfunc Hello() string {\n\treturn \"ok\"\n}\n"), 0o644); err != nil {
		t.Fatalf("write new_feature.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "blob.bin"), []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01, 0x02}, 0o644); err != nil {
		t.Fatalf("write blob.bin: %v", err)
	}

	task := domain.Task{
		ID:            "task-diff-1",
		Source:        domain.SourceLocal,
		ExternalID:    "diff-1",
		Title:         "实现新功能并更新 agent_mod 配置",
		Description:   "1. 更新 agent_mod.txt 逻辑\n2. 新增 new_feature.go 实现 Hello 接口",
		Fields:        []domain.TaskField{{Key: "验收标准", Value: "单元测试通过且 diff 可预览"}},
		Status:        domain.StatusReview,
		RepoPath:      repo,
		WorkspacePath: repo,
		IsCodeTask:    true,
		Summary:       "已完成 agent_mod.txt 调整并新增 new_feature.go。",
		VerifyResult:  "go test ./... PASS (exit 0)",
		Files: []domain.FileChange{
			{Path: "agent_mod.txt", Add: "+2", Del: "-1"},
			{Path: "new_feature.go", Add: "+5", Del: "-0"},
		},
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Tracked modified file diff
	modDiff, err := sched.GetTaskFileDiff(ctx, task.ID, "agent_mod.txt")
	if err != nil {
		t.Fatalf("GetTaskFileDiff tracked: %v", err)
	}
	if modDiff.IsNew || modDiff.IsBinary {
		t.Fatalf("expected tracked text diff, got %+v", modDiff)
	}
	if modDiff.Additions != 2 || modDiff.Deletions != 1 {
		t.Fatalf("expected +2/-1 on agent_mod.txt, got +%d/-%d\n%s", modDiff.Additions, modDiff.Deletions, modDiff.Diff)
	}
	if !strings.Contains(modDiff.Diff, "+updated-line2") {
		t.Fatalf("expected updated line in diff, got:\n%s", modDiff.Diff)
	}

	// 2. Untracked new file synthetic diff
	newDiff, err := sched.GetTaskFileDiff(ctx, task.ID, "new_feature.go")
	if err != nil {
		t.Fatalf("GetTaskFileDiff untracked: %v", err)
	}
	if !newDiff.IsNew || newDiff.IsBinary {
		t.Fatalf("expected IsNew=true text diff, got %+v", newDiff)
	}
	if newDiff.Additions != 5 || !strings.Contains(newDiff.Diff, "+func Hello() string {") {
		t.Fatalf("unexpected synthetic diff: +%d/-%d\n%s", newDiff.Additions, newDiff.Deletions, newDiff.Diff)
	}

	// 3. Binary file detection
	binDiff, err := sched.GetTaskFileDiff(ctx, task.ID, "blob.bin")
	if err != nil {
		t.Fatalf("GetTaskFileDiff binary: %v", err)
	}
	if !binDiff.IsBinary {
		t.Fatalf("expected IsBinary=true for NUL-containing file, got %+v", binDiff)
	}

	// 4. Path traversal rejection
	for _, badPath := range []string{"../outside.txt", "sub/../../outside.txt", filepath.Join(filepath.Dir(repo), "escape.txt"), ".git/config"} {
		if _, pErr := sched.GetTaskFileDiff(ctx, task.ID, badPath); pErr == nil {
			t.Fatalf("expected path traversal error for %q, got nil", badPath)
		}
	}

	// 5. Review checklist generation (deterministic mode)
	checklist, err := sched.GenerateReviewChecklist(ctx, task.ID, false)
	if err != nil {
		t.Fatalf("GenerateReviewChecklist: %v", err)
	}
	if len(checklist.Items) < 2 {
		t.Fatalf("expected >= 2 checklist items, got %+v", checklist.Items)
	}
	for _, it := range checklist.Items {
		if it.Status != "verified" && it.Status != "partial" && it.Status != "unverified" {
			t.Fatalf("invalid checklist item status: %+v", it)
		}
	}
	if checklist.Items[0].Status != "verified" {
		t.Fatalf("expected first checklist item verified when VerifyResult PASS + files matched, got %+v", checklist.Items[0])
	}

	// 6. SendLineReviewFeedback delivers formatted steer into active running session
	runningTask := domain.Task{
		ID:         "task-steer-1",
		Source:     domain.SourceLocal,
		ExternalID: "st-1",
		Title:      "逐行打回测试任务",
		Status:     domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, runningTask); err != nil {
		t.Fatalf("SaveTask runningTask: %v", err)
	}
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:    []string{runningTask.ID},
		StationID:  domain.StationClaude,
		Strategy:   "single",
		IsCodeTask: false,
	}); err != nil {
		t.Fatalf("Dispatch runningTask: %v", err)
	}

	if err := sched.SendLineReviewFeedback(ctx, runningTask.ID, "new_feature.go", 42, "请处理空值边界"); err != nil {
		t.Fatalf("SendLineReviewFeedback: %v", err)
	}
	claudeMock.mu.Lock()
	ms := claudeMock.sessions[runningTask.ID]
	claudeMock.mu.Unlock()
	if ms == nil {
		t.Fatalf("expected mock session for %s", runningTask.ID)
	}
	ms.mu.Lock()
	inputs := append([]string(nil), ms.inputs...)
	ms.mu.Unlock()
	wantMsg := "【验收逐行打回】请修改 `new_feature.go:42`：\n请处理空值边界\n修改完成后请重新自检并反馈结果。"
	if len(inputs) == 0 || inputs[len(inputs)-1] != wantMsg {
		t.Fatalf("unexpected steer message: got %q, want %q", inputs, wantMsg)
	}
}

func TestWorktreeCleanupScanAndClean(t *testing.T) {
	ctx := context.Background()
	sched, st, _, _ := gitDepsTestNewScheduler(t)
	repo := gitDepsTestInitRepo(t)

	// Create two isolated worktrees inside StarHelm's data root.
	cleanWT := filepath.Join(st.RootDir(), "tasks", "wt-clean", "worktree")
	dirtyWT := filepath.Join(st.RootDir(), "tasks", "wt-dirty", "worktree")
	if err := os.MkdirAll(filepath.Dir(cleanWT), 0o755); err != nil {
		t.Fatalf("mkdir cleanWT parent: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(dirtyWT), 0o755); err != nil {
		t.Fatalf("mkdir dirtyWT parent: %v", err)
	}

	gitDepsTestRunGit(t, repo, "worktree", "add", "-b", "starhelm/clean-branch", cleanWT)
	gitDepsTestRunGit(t, repo, "worktree", "add", "-b", "starhelm/dirty-branch", dirtyWT)

	// Dirty worktree gets an uncommitted file -> MUST be protected!
	if err := os.WriteFile(filepath.Join(dirtyWT, "uncommitted.txt"), []byte("do not delete me\n"), 0o644); err != nil {
		t.Fatalf("write uncommitted.txt: %v", err)
	}

	fiveDaysAgo := time.Now().UTC().Add(-5 * 24 * time.Hour)
	now := time.Now().UTC()

	tasks := []domain.Task{
		{
			ID: "wt-clean", Source: domain.SourceLocal, ExternalID: "wt-clean",
			Title: "已完成干净工作树", Status: domain.StatusDone,
			RepoPath: repo, WorkspacePath: cleanWT, BranchName: "starhelm/clean-branch",
			IsCodeTask: true, CompletedAt: &fiveDaysAgo,
		},
		{
			ID: "wt-dirty", Source: domain.SourceLocal, ExternalID: "wt-dirty",
			Title: "已完成脏工作树", Status: domain.StatusDone,
			RepoPath: repo, WorkspacePath: dirtyWT, BranchName: "starhelm/dirty-branch",
			IsCodeTask: true, CompletedAt: &fiveDaysAgo,
		},
		{
			ID: "wt-main-repo", Source: domain.SourceLocal, ExternalID: "wt-main",
			Title: "主仓库任务不应被扫描", Status: domain.StatusDone,
			RepoPath: repo, WorkspacePath: repo,
			IsCodeTask: true, CompletedAt: &fiveDaysAgo,
		},
		{
			ID: "wt-recent", Source: domain.SourceLocal, ExternalID: "wt-recent",
			Title: "刚刚完成的任务", Status: domain.StatusDone,
			RepoPath: repo, WorkspacePath: cleanWT, // shares path only for age filter check below; use separate dir
			IsCodeTask: true, CompletedAt: &now,
		},
	}
	// Give wt-recent its own isolated worktree to test olderThanDays filter cleanly.
	recentWT := filepath.Join(st.RootDir(), "tasks", "wt-recent", "worktree")
	if err := os.MkdirAll(filepath.Dir(recentWT), 0o755); err != nil {
		t.Fatalf("mkdir recentWT parent: %v", err)
	}
	gitDepsTestRunGit(t, repo, "worktree", "add", "-b", "starhelm/recent-branch", recentWT)
	tasks[3].WorkspacePath = recentWT
	tasks[3].BranchName = "starhelm/recent-branch"

	for _, tk := range tasks {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	// Scan with olderThanDays = 3 -> should return wt-clean (safe) and wt-dirty (unsafe), excluding wt-main-repo and wt-recent.
	cands, err := sched.ScanWorktreeCleanup(ctx, 3)
	if err != nil {
		t.Fatalf("ScanWorktreeCleanup: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("expected 2 candidates older than 3 days, got %d: %+v", len(cands), cands)
	}
	candMap := map[string]domain.WorktreeCleanupCandidate{}
	for _, c := range cands {
		candMap[c.TaskID] = c
	}
	if !candMap["wt-clean"].SafeToClean || candMap["wt-clean"].SizeBytes <= 0 || candMap["wt-clean"].AgeDays < 4 {
		t.Fatalf("expected wt-clean safe with size & age, got %+v", candMap["wt-clean"])
	}
	if candMap["wt-dirty"].SafeToClean || candMap["wt-dirty"].UnsafeReason == "" {
		t.Fatalf("expected wt-dirty unsafe with reason, got %+v", candMap["wt-dirty"])
	}

	// Attempt to clean all three (clean, dirty, main-repo).
	cleanRes, err := sched.CleanWorktreeCandidates(ctx, []string{"wt-clean", "wt-dirty", "wt-main-repo"})
	if err != nil {
		t.Fatalf("CleanWorktreeCandidates: %v", err)
	}
	if len(cleanRes.CleanedPaths) != 1 || cleanRes.FreedBytes <= 0 {
		t.Fatalf("expected exactly 1 cleaned path with FreedBytes > 0, got %+v", cleanRes)
	}
	if len(cleanRes.SkippedPaths) != 2 {
		t.Fatalf("expected 2 skipped paths (dirty + main-repo), got %+v", cleanRes.SkippedPaths)
	}

	// Verify filesystem & branches.
	if _, err := os.Stat(cleanWT); !os.IsNotExist(err) {
		t.Fatalf("cleanWT should be removed, stat err=%v", err)
	}
	if _, err := os.Stat(dirtyWT); err != nil {
		t.Fatalf("dirtyWT MUST remain intact, stat err=%v", err)
	}
	if _, err := os.Stat(repo); err != nil {
		t.Fatalf("main repo MUST remain intact, stat err=%v", err)
	}
	branches := gitDepsTestRunGit(t, repo, "branch", "--list", "starhelm/clean-branch")
	if strings.TrimSpace(branches) != "" {
		t.Fatalf("expected merged branch starhelm/clean-branch to be deleted with -d, got %q", branches)
	}
}

func TestDependenciesCycleAndTriggerAutoDispatch(t *testing.T) {
	ctx := context.Background()
	sched, st, claudeMock, _ := gitDepsTestNewScheduler(t)

	for _, id := range []string{"dep-A", "dep-B", "dep-C"} {
		if err := st.SaveTask(ctx, domain.Task{
			ID:         id,
			Source:     domain.SourceLocal,
			ExternalID: id,
			Title:      "任务 " + id,
			Status:     domain.StatusInbox,
		}); err != nil {
			t.Fatalf("SaveTask %s: %v", id, err)
		}
	}

	// Self-dependency must be rejected.
	if _, err := sched.SetTaskDependency(ctx, "dep-A", "dep-A", true); err == nil {
		t.Fatalf("expected error on self-dependency")
	}

	// Chain: dep-B -> dep-A, dep-C -> dep-B.
	if _, err := sched.SetTaskDependency(ctx, "dep-B", "dep-A", true); err != nil {
		t.Fatalf("SetTaskDependency B->A: %v", err)
	}
	if _, err := sched.SetTaskDependency(ctx, "dep-C", "dep-B", true); err != nil {
		t.Fatalf("SetTaskDependency C->B: %v", err)
	}

	// Cycle: dep-A -> dep-C must be rejected!
	if _, err := sched.SetTaskDependency(ctx, "dep-A", "dep-C", true); err == nil {
		t.Fatalf("expected cycle detection error for A->C->B->A")
	}

	// Mark dep-A completed with rich handoff metadata.
	_, err := st.UpdateTask(ctx, "dep-A", func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusDone
		cur.StationID = domain.StationClaude
		cur.BranchName = "starhelm/dep-a"
		cur.WorkspacePath = "/tmp/ws-dep-a"
		cur.IsCodeTask = false
		cur.PermissionMode = domain.PermAutonomousLocal
		cur.Model = "claude-sonnet"
		cur.Summary = "已完成接口协议定义与基础模型"
		cur.Files = []domain.FileChange{
			{Path: "internal/domain/models.go", Add: "+20", Del: "-0"},
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("UpdateTask dep-A: %v", err)
	}

	// Trigger dependent tasks for dep-A -> should inject handoff context & auto-dispatch dep-B (not dep-C).
	sched.TriggerDependentTasks(ctx, "dep-A")

	taskB, err := st.GetTask(ctx, "dep-B")
	if err != nil || taskB == nil {
		t.Fatalf("GetTask dep-B: %v", err)
	}
	if taskB.Status != domain.StatusRunning && taskB.Status != domain.StatusQueued {
		t.Fatalf("expected dep-B auto-dispatched (running/queued), got %s", taskB.Status)
	}
	if !strings.Contains(taskB.HandoffContext, "starhelm/dep-a") ||
		!strings.Contains(taskB.HandoffContext, "已完成接口协议定义与基础模型") ||
		!strings.Contains(taskB.HandoffContext, "internal/domain/models.go") {
		t.Fatalf("unexpected HandoffContext on dep-B: %q", taskB.HandoffContext)
	}
	if !strings.Contains(taskB.ExtraNotes, "已完成接口协议定义与基础模型") {
		t.Fatalf("expected handoff context merged into dep-B.ExtraNotes, got %q", taskB.ExtraNotes)
	}
	if taskB.StationID != domain.StationClaude || taskB.Model != "claude-sonnet" {
		t.Fatalf("expected dep-B to inherit station/model from dep-A, got station=%s model=%s", taskB.StationID, taskB.Model)
	}

	claudeMock.mu.Lock()
	lastPrompt := claudeMock.lastPrompt
	claudeMock.mu.Unlock()
	if !strings.Contains(lastPrompt, "已完成接口协议定义与基础模型") {
		t.Fatalf("expected handoff context propagated into dispatched prompt, got %q", lastPrompt)
	}

	// dep-C depends on dep-B (not dep-A), so it must still be in StatusInbox.
	taskC, err := st.GetTask(ctx, "dep-C")
	if err != nil || taskC == nil {
		t.Fatalf("GetTask dep-C: %v", err)
	}
	if taskC.Status != domain.StatusInbox {
		t.Fatalf("expected dep-C to remain StatusInbox, got %s", taskC.Status)
	}
}

func TestBatchCloseTasks(t *testing.T) {
	ctx := context.Background()
	sched, st, _, _ := gitDepsTestNewScheduler(t)

	seed := []domain.Task{
		{ID: "bc-1", Source: domain.SourceLocal, ExternalID: "bc-1", Title: "验收任务 1", Status: domain.StatusReview},
		{ID: "bc-2", Source: domain.SourceLocal, ExternalID: "bc-2", Title: "验收任务 2", Status: domain.StatusReview},
		{ID: "bc-3", Source: domain.SourceLocal, ExternalID: "bc-3", Title: "待归档已完成任务", Status: domain.StatusDone},
	}
	for _, tk := range seed {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	res, err := sched.BatchCloseTasks(ctx, domain.BatchCloseRequest{
		Items: []domain.BatchCloseItemRequest{
			{TaskID: "bc-1", Note: "验收通过 1", SyncRemote: false, Action: "close"},
			{TaskID: "bc-2", Note: "验收通过 2", SyncRemote: false, TargetStatus: "已修复"},
			{TaskID: "bc-3", Action: "archive"},
			{TaskID: "bc-not-found", Note: "不存在"},
		},
	})
	if err != nil {
		t.Fatalf("BatchCloseTasks: %v", err)
	}
	if res.Succeeded != 3 || res.Failed != 1 || len(res.Results) != 4 {
		t.Fatalf("unexpected BatchCloseResult: %+v", res)
	}
	if !res.Results[0].OK || !res.Results[1].OK || !res.Results[2].OK || res.Results[3].OK {
		t.Fatalf("unexpected per-item results: %+v", res.Results)
	}

	t1, _ := st.GetTask(ctx, "bc-1")
	t2, _ := st.GetTask(ctx, "bc-2")
	t3, _ := st.GetTask(ctx, "bc-3")
	if t1.Status != domain.StatusDone || t1.WritebackDraft != "验收通过 1" {
		t.Fatalf("unexpected bc-1 after close: status=%s wb=%q", t1.Status, t1.WritebackDraft)
	}
	if t2.Status != domain.StatusDone || t2.SourceStatus != "已修复" {
		t.Fatalf("unexpected bc-2 after close: status=%s sourceStatus=%q", t2.Status, t2.SourceStatus)
	}
	if t3.Status != domain.StatusArchived {
		t.Fatalf("expected bc-3 archived, got %s", t3.Status)
	}
}

func TestMultiRepoCommittedDiffAndChecklist(t *testing.T) {
	ctx := context.Background()
	sched, st, _, _ := gitDepsTestNewScheduler(t)

	// Parent workspace is NOT a git repo; it contains two sibling git repos: child-web and child-api.
	parentDir := t.TempDir()
	webRepo := filepath.Join(parentDir, "child-web")
	apiRepo := filepath.Join(parentDir, "child-api")
	for _, dir := range []string{webRepo, apiRepo} {
		if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		gitDepsTestRunGit(t, dir, "init", "-b", "main")
		gitDepsTestRunGit(t, dir, "config", "user.name", "StarHelm Test")
		gitDepsTestRunGit(t, dir, "config", "user.email", "test@starhelm.local")
		gitDepsTestRunGit(t, dir, "config", "core.autocrlf", "false")
	}

	// Seed child-web main
	uploadPath := filepath.Join(webRepo, "src", "upload.js")
	if err := os.WriteFile(uploadPath, []byte("export function upload(items) {\n  return items;\n}\n"), 0o644); err != nil {
		t.Fatalf("write upload.js: %v", err)
	}
	gitDepsTestRunGit(t, webRepo, "add", ".")
	gitDepsTestRunGit(t, webRepo, "commit", "-m", "chore: initial web")

	// Feature branch in child-web -> commit -> no-ff merge back to main -> delete feature branch (clean tree!)
	gitDepsTestRunGit(t, webRepo, "checkout", "-b", "fix/demo-42-batch-upload")
	if err := os.WriteFile(uploadPath, []byte("export function upload(items, batchSize = 10) {\n  const out = [];\n  for (let i = 0; i < items.length; i += batchSize) {\n    out.push(items.slice(i, i + batchSize));\n  }\n  return out;\n}\n"), 0o644); err != nil {
		t.Fatalf("update upload.js: %v", err)
	}
	gitDepsTestRunGit(t, webRepo, "add", ".")
	gitDepsTestRunGit(t, webRepo, "commit", "-m", "fix(DEMO-42): chunk batch uploads by 10")
	featSHA := gitDepsTestRunGit(t, webRepo, "rev-parse", "HEAD")

	gitDepsTestRunGit(t, webRepo, "checkout", "main")
	gitDepsTestRunGit(t, webRepo, "merge", "--no-ff", "fix/demo-42-batch-upload", "-m", "Merge branch 'fix/demo-42-batch-upload' into main")
	mergeSHA := gitDepsTestRunGit(t, webRepo, "rev-parse", "HEAD")
	gitDepsTestRunGit(t, webRepo, "branch", "-d", "fix/demo-42-batch-upload")

	// Seed child-api with unrelated uncommitted WIP on main (must NOT pollute task files!)
	apiFile := filepath.Join(apiRepo, "src", "server.go")
	if err := os.WriteFile(apiFile, []byte("package api\n"), 0o644); err != nil {
		t.Fatalf("write server.go: %v", err)
	}
	gitDepsTestRunGit(t, apiRepo, "add", ".")
	gitDepsTestRunGit(t, apiRepo, "commit", "-m", "chore: initial api")
	if err := os.WriteFile(filepath.Join(apiRepo, "src", "unrelated_wip.go"), []byte("package api\n// wip\n"), 0o644); err != nil {
		t.Fatalf("write unrelated_wip.go: %v", err)
	}

	task := domain.Task{
		ID:            "task-multirepo-1",
		Source:        domain.SourceYunxiao,
		ExternalID:    "yx-100",
		Title:         "批量上传分批处理",
		Description:   "1. 在 upload.js 支持每批 10 张分批上传",
		Status:        domain.StatusReview,
		RepoPath:      parentDir,
		WorkspacePath: parentDir,
		IsCodeTask:    false, // real Yunxiao tasks may have isCodeTask=false
		Summary: "已修复 `app/child-web` 分批上传（DEMO-42）：\n" +
			"- 提交 " + featSHA[:10] + "，合并提交 " + mergeSHA[:10] + "\n" +
			"- 备注：顺便排查了 child-api 侧参数限制，未做改动。",
		VerifyResult: "test PASS",
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. CollectTaskGitChanges discovers child-web/src/upload.js without double-counting or child-api pollution
	files := sched.CollectTaskGitChanges(ctx, &task)
	if len(files) != 1 {
		t.Fatalf("expected exactly 1 changed file, got %+v", files)
	}
	if files[0].Path != "child-web/src/upload.js" {
		t.Fatalf("expected child-web/src/upload.js, got %+v", files[0])
	}
	if files[0].Add != "+6" || files[0].Del != "-2" {
		t.Fatalf("expected +6/-2 (no merge double count), got %+v", files[0])
	}

	// 2. GetTaskFileDiff resolves child-web committed diff even on clean working tree
	diffRes, err := sched.GetTaskFileDiff(ctx, task.ID, "child-web/src/upload.js")
	if err != nil {
		t.Fatalf("GetTaskFileDiff multi-repo committed: %v", err)
	}
	if diffRes.Additions != 6 || diffRes.Deletions != 2 || !strings.Contains(diffRes.Diff, "+export function upload(items, batchSize = 10)") {
		t.Fatalf("unexpected committed diff: +%d/-%d\n%s", diffRes.Additions, diffRes.Deletions, diffRes.Diff)
	}

	// 3. Reject child repo .git internal access
	if _, gErr := sched.GetTaskFileDiff(ctx, task.ID, "child-web/.git/config"); gErr == nil {
		t.Fatalf("expected error for child-web/.git/config, got nil")
	}

	// 4. GenerateReviewChecklist discovers & persists files automatically
	cl, err := sched.GenerateReviewChecklist(ctx, task.ID, false)
	if err != nil {
		t.Fatalf("GenerateReviewChecklist: %v", err)
	}
	if len(cl.Items) == 0 {
		t.Fatalf("expected checklist items, got empty")
	}
	saved, _ := st.GetTask(ctx, task.ID)
	if saved == nil || len(saved.Files) != 1 || saved.Files[0].Path != "child-web/src/upload.js" {
		t.Fatalf("expected GenerateReviewChecklist to persist discovered files, got %+v", saved.Files)
	}

	// 5. Fallback via git log serial matching when summary has NO commit SHAs
	taskNoSHA := task
	taskNoSHA.ID = "task-multirepo-nosha"
	taskNoSHA.Files = nil
	taskNoSHA.Summary = "已修复 `app/child-web` 分批上传（DEMO-42），已合入 main。"
	filesByLog := sched.CollectTaskGitChanges(ctx, &taskNoSHA)
	if len(filesByLog) != 1 || filesByLog[0].Path != "child-web/src/upload.js" {
		t.Fatalf("expected git log serial fallback to find child-web/src/upload.js, got %+v", filesByLog)
	}

	// 6. Cross-review on clean committed multi-repo workspace must still inspect committed diff
	if _, _, crErr := sched.RunCrossReview(ctx, task.ID, false); crErr != nil {
		t.Fatalf("RunCrossReview committed multi-repo: %v", crErr)
	}
	afterCR, _ := st.GetTask(ctx, task.ID)
	if afterCR == nil || afterCR.CrossReviewStatus == "running" || afterCR.CrossReviewStatus == "" {
		t.Fatalf("expected finalized crossReviewStatus, got %+v", afterCR)
	}
}

func TestReviewWorkbenchStagedUnicodeRenameAndMultiRepoRollback(t *testing.T) {
	ctx := context.Background()
	parentDir := t.TempDir()
	svcDir := filepath.Join(parentDir, "svc-core")
	if err := os.MkdirAll(filepath.Join(svcDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitDepsTestRunGit(t, svcDir, "init")
	gitDepsTestRunGit(t, svcDir, "config", "user.email", "test@starhelm.local")
	gitDepsTestRunGit(t, svcDir, "config", "user.name", "StarHelm Test")

	_ = os.WriteFile(filepath.Join(svcDir, "main.go"), []byte("package main\nfunc v() int { return 1 }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(svcDir, "old_mod.go"), []byte("package main\nfunc old() {}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(svcDir, "src", "中文 路径.go"), []byte("package src\nfunc Zh() string { return \"a\" }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(svcDir, "user_keep.go"), []byte("package main\n// base\n"), 0o644)
	gitDepsTestRunGit(t, svcDir, "add", ".")
	gitDepsTestRunGit(t, svcDir, "commit", "-m", "init")

	// User pre-existing edit
	_ = os.WriteFile(filepath.Join(svcDir, "user_keep.go"), []byte("package main\n// user wip\n"), 0o644)

	// Agent edits: staged + unstaged on main.go, rename old_mod -> new_mod, modify Chinese+space file
	_ = os.WriteFile(filepath.Join(svcDir, "main.go"), []byte("package main\nfunc v() int { return 2 }\n"), 0o644)
	gitDepsTestRunGit(t, svcDir, "add", "main.go")
	_ = os.WriteFile(filepath.Join(svcDir, "main.go"), []byte("package main\nfunc v() int { return 2 }\n// unstaged extra\n"), 0o644)
	gitDepsTestRunGit(t, svcDir, "mv", "old_mod.go", "new_mod.go")
	_ = os.WriteFile(filepath.Join(svcDir, "src", "中文 路径.go"), []byte("package src\nfunc Zh() string { return \"b\" }\n"), 0o644)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sched := New(st, nil, nil, nil, nil, nil)
	task := domain.Task{
		ID:            "tsk-wb-edge",
		Source:        domain.SourceLocal,
		Title:         "svc-core 改动验证",
		Status:        domain.StatusReview,
		WorkspacePath: parentDir,
		RepoPath:      parentDir,
		Summary:       "修改了 svc-core/main.go、svc-core/new_mod.go 和 svc-core/src/中文 路径.go",
		Baseline: &domain.WorkspaceBaseline{
			RepoPath: parentDir,
			PreExistingDirty: map[string]string{
				"svc-core/user_keep.go": "hash",
			},
		},
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}

	// 1. CollectGitChanges must handle staged+unstaged, UTF-8 Chinese+space paths, and renames cleanly
	files := sched.CollectTaskGitChanges(ctx, &task)
	pathSet := map[string]domain.FileChange{}
	for _, f := range files {
		pathSet[f.Path] = f
	}
	if _, ok := pathSet["svc-core/src/中文 路径.go"]; !ok {
		t.Fatalf("expected unquoted UTF-8 path svc-core/src/中文 路径.go, got %+v", files)
	}
	if _, ok := pathSet["svc-core/new_mod.go"]; !ok {
		t.Fatalf("expected renamed path svc-core/new_mod.go, got %+v", files)
	}
	if fc, ok := pathSet["svc-core/main.go"]; !ok || fc.Add == "+new" {
		t.Fatalf("expected real numstat for staged+unstaged main.go, got %+v", fc)
	}

	// 2. GetTaskFileDiff must include BOTH staged and unstaged edits for main.go
	dMain, err := sched.GetTaskFileDiff(ctx, task.ID, "svc-core/main.go")
	if err != nil {
		t.Fatalf("GetTaskFileDiff main.go: %v", err)
	}
	if !strings.Contains(dMain.Diff, "return 2") || !strings.Contains(dMain.Diff, "unstaged extra") {
		t.Fatalf("expected combined staged+unstaged diff for main.go, got:\n%s", dMain.Diff)
	}

	// 3. GetTaskFileDiff on Chinese+space filename
	dZh, err := sched.GetTaskFileDiff(ctx, task.ID, "svc-core/src/中文 路径.go")
	if err != nil || !strings.Contains(dZh.Diff, `return "b"`) {
		t.Fatalf("GetTaskFileDiff Chinese path failed: err=%v diff=%s", err, dZh.Diff)
	}

	// 4. GetTaskDevOpsStatus(forceRefresh: true) rescans newly added files without attaching bogus Yunxiao error
	_ = os.WriteFile(filepath.Join(svcDir, "extra_untracked.go"), []byte("package main\n"), 0o644)
	if _, err := sched.GetTaskDevOpsStatus(ctx, task.ID, true); err != nil {
		t.Fatalf("GetTaskDevOpsStatus: %v", err)
	}
	afterRef, _ := st.GetTask(ctx, task.ID)
	if afterRef.DevOps != nil {
		t.Fatalf("expected nil DevOps on pure local task without Yunxiao configured, got %+v", afterRef.DevOps)
	}
	foundExtra := false
	for _, f := range afterRef.Files {
		if f.Path == "svc-core/extra_untracked.go" {
			foundExtra = true
		}
	}
	if !foundExtra {
		t.Fatalf("expected forceRefresh to discover extra_untracked.go, got %+v", afterRef.Files)
	}

	// 5. Multi-repo surgical rollback reverts agent edits & deletes untracked file while protecting user_keep.go
	prev, err := sched.PreviewAgentRollback(ctx, task.ID)
	if err != nil {
		t.Fatalf("PreviewAgentRollback multi-repo: %v", err)
	}
	if len(prev.ProtectedUserFiles) != 1 || prev.ProtectedUserFiles[0] != "svc-core/user_keep.go" {
		t.Fatalf("expected svc-core/user_keep.go protected, got %+v", prev)
	}
	if _, err := sched.RollbackAgentChanges(ctx, task.ID); err != nil {
		t.Fatalf("RollbackAgentChanges multi-repo: %v", err)
	}
	keepBytes, _ := os.ReadFile(filepath.Join(svcDir, "user_keep.go"))
	if !strings.Contains(string(keepBytes), "user wip") {
		t.Fatalf("protected user_keep.go was damaged: %q", string(keepBytes))
	}
	mainBytes, _ := os.ReadFile(filepath.Join(svcDir, "main.go"))
	if !strings.Contains(string(mainBytes), "return 1") {
		t.Fatalf("main.go was not reverted to HEAD: %q", string(mainBytes))
	}
	if _, stErr := os.Stat(filepath.Join(svcDir, "extra_untracked.go")); !os.IsNotExist(stErr) {
		t.Fatalf("extra_untracked.go should have been deleted by rollback")
	}

	// 6. CaptureWorkspaceBaseline on multi-repo parent dir auto-captures pre-existing dirty user_keep.go
	multiBase, err := CaptureWorkspaceBaseline(ctx, parentDir)
	if err != nil || multiBase == nil {
		t.Fatalf("expected multi-repo baseline, got base=%+v err=%v", multiBase, err)
	}
	if _, ok := multiBase.PreExistingDirty["svc-core/user_keep.go"]; !ok {
		t.Fatalf("expected multi-repo baseline to record svc-core/user_keep.go, got %+v", multiBase.PreExistingDirty)
	}

	// 7. SendLineReviewFeedback rejects StatusDone cleanly, and falls back to ReviewRework on non-detachable StatusReview
	doneTask := domain.Task{ID: "tsk-done-ro", Source: domain.SourceLocal, ExternalID: "done-ro-1", Title: "已完结", Status: domain.StatusDone}
	if err := st.SaveTask(ctx, doneTask); err != nil {
		t.Fatalf("SaveTask doneTask: %v", err)
	}
	if err := sched.SendLineReviewFeedback(ctx, doneTask.ID, "main.go", 1, "修改"); err == nil {
		t.Fatalf("expected error when sending line feedback to StatusDone task")
	}

	nonDetTask := domain.Task{
		ID:          "tsk-nondet-rev",
		Source:      domain.SourceLocal,
		ExternalID:  "nondet-rev-1",
		Title:       "非续接待验收任务",
		Status:      domain.StatusReview,
		StationID:   domain.StationClaude,
		StationName: "Claude Code",
		Detachable:  false,
	}
	if err := st.SaveTask(ctx, nonDetTask); err != nil {
		t.Fatalf("SaveTask nonDetTask: %v", err)
	}
	if err := sched.SendLineReviewFeedback(ctx, nonDetTask.ID, "svc-core/main.go", 2, "请补空指针检查"); err != nil {
		t.Fatalf("SendLineReviewFeedback non-detachable review: %v", err)
	}
	afterRework, _ := st.GetTask(ctx, nonDetTask.ID)
	if afterRework == nil || afterRework.Status == domain.StatusReview || !strings.Contains(afterRework.ExtraNotes, "验收退回意见") {
		t.Fatalf("expected non-detachable review line feedback to trigger ReviewRework, got %+v", afterRework)
	}
}
