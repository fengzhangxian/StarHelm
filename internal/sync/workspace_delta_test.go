package sync

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestResolveBaseCommitSHAFallsBackToOriginMainAndPreservesBinaryDiff(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	originDir := filepath.Join(tmp, "origin.git")
	peerB := filepath.Join(tmp, "peerB")
	hostA := filepath.Join(tmp, "hostA")

	if _, err := runGit(ctx, tmp, "init", "--bare", originDir); err != nil {
		t.Skipf("git not available: %v", err)
	}
	if _, err := runGit(ctx, tmp, "clone", originDir, peerB); err != nil {
		t.Fatalf("clone peerB: %v", err)
	}
	_, _ = runGit(ctx, peerB, "config", "user.email", "peerb@starhelm.dev")
	_, _ = runGit(ctx, peerB, "config", "user.name", "Peer B")
	if _, err := runGit(ctx, peerB, "checkout", "-b", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}

	initialBin := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01, 0x02, 0x03}
	if err := os.WriteFile(filepath.Join(peerB, "README.md"), []byte("# Base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peerB, "asset.bin"), initialBin, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, peerB, "add", "."); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if _, err := runGit(ctx, peerB, "commit", "-m", "initial"); err != nil {
		t.Fatalf("git commit: %v", err)
	}
	if _, err := runGit(ctx, peerB, "push", "-u", "origin", "main"); err != nil {
		t.Fatalf("git push: %v", err)
	}
	baseMainSHA, err := runGit(ctx, peerB, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse main: %v", err)
	}
	baseMainSHA = strings.TrimSpace(baseMainSHA)

	// Clone Host A from origin BEFORE Peer B creates unpushed commits on a branch without @{upstream}.
	if _, err := runGit(ctx, tmp, "clone", originDir, hostA); err != nil {
		t.Fatalf("clone hostA: %v", err)
	}

	// Simulate a StarHelm worktree branch (starhelm/<id>) with NO upstream tracking branch.
	if _, err := runGit(ctx, peerB, "checkout", "-b", "starhelm/task-unpushed"); err != nil {
		t.Fatalf("checkout starhelm branch: %v", err)
	}
	// Make an unpushed local commit on Peer B.
	if err := os.WriteFile(filepath.Join(peerB, "README.md"), []byte("# Base\n\nCommitted locally on Peer B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, peerB, "add", "README.md"); err != nil {
		t.Fatalf("add README: %v", err)
	}
	if _, err := runGit(ctx, peerB, "commit", "-m", "unpushed local commit"); err != nil {
		t.Fatalf("commit local: %v", err)
	}
	peerBHeadSHA, err := runGit(ctx, peerB, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse peerB HEAD: %v", err)
	}
	peerBHeadSHA = strings.TrimSpace(peerBHeadSHA)
	if peerBHeadSHA == baseMainSHA {
		t.Fatalf("expected unpushed local commit to advance HEAD")
	}

	// Also make an unstaged edit to a tracked binary file AND an unstaged edit to README.md.
	updatedBin := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0xfe, 0xed, 0xfa, 0xce, 0x00, 0x42}
	if err := os.WriteFile(filepath.Join(peerB, "asset.bin"), updatedBin, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peerB, "README.md"), []byte("# Base\n\nCommitted locally on Peer B\nUnstaged edit too\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. ResolveBaseCommitSHA must resolve origin/main (NOT peerB's unpushed HEAD).
	resolvedBase, err := ResolveBaseCommitSHA(ctx, peerB)
	if err != nil {
		t.Fatalf("ResolveBaseCommitSHA: %v", err)
	}
	if resolvedBase != baseMainSHA {
		t.Fatalf("ResolveBaseCommitSHA = %q, want origin/main %q (not unpushed HEAD %q)", resolvedBase, baseMainSHA, peerBHeadSHA)
	}

	// 2. BuildWorkspaceDelta must capture unpushed commit AND --binary tracked diff.
	bundle, err := BuildWorkspaceDelta(ctx, peerB)
	if err != nil {
		t.Fatalf("BuildWorkspaceDelta: %v", err)
	}
	if bundle.BaseCommitSHA != baseMainSHA {
		t.Fatalf("bundle.BaseCommitSHA = %q, want %q", bundle.BaseCommitSHA, baseMainSHA)
	}
	if !strings.Contains(bundle.TrackedDiff, "GIT binary patch") {
		t.Fatalf("expected --binary GIT binary patch in TrackedDiff, got:\n%s", bundle.TrackedDiff)
	}

	// 3. Host A (which does NOT have peerBHeadSHA!) must cleanly apply both the unpushed commit & binary edit.
	wtDir := filepath.Join(tmp, "handoff-wt")
	if err := ApplyWorkspaceDeltaInWorktree(ctx, hostA, wtDir, bundle); err != nil {
		t.Fatalf("ApplyWorkspaceDeltaInWorktree: %v", err)
	}

	gotReadme, err := os.ReadFile(filepath.Join(wtDir, "README.md"))
	if err != nil {
		t.Fatalf("read restored README.md: %v", err)
	}
	if !strings.Contains(string(gotReadme), "Committed locally on Peer B") || !strings.Contains(string(gotReadme), "Unstaged edit too") {
		t.Fatalf("unexpected restored README.md: %q", string(gotReadme))
	}

	gotBin, err := os.ReadFile(filepath.Join(wtDir, "asset.bin"))
	if err != nil {
		t.Fatalf("read restored asset.bin: %v", err)
	}
	if !bytes.Equal(gotBin, updatedBin) {
		t.Fatalf("restored binary asset mismatch: got %x, want %x", gotBin, updatedBin)
	}
}

func TestApplyWorkspaceDeltaInWorktreeRollsBackOnPatchFailure(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "init"); err != nil {
		t.Skipf("git not available: %v", err)
	}
	_, _ = runGit(ctx, repo, "config", "user.email", "test@starhelm.dev")
	_, _ = runGit(ctx, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, repo, "add", "."); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if _, err := runGit(ctx, repo, "commit", "-m", "init"); err != nil {
		t.Fatalf("git commit: %v", err)
	}
	baseSHA, err := runGit(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	baseSHA = strings.TrimSpace(baseSHA)

	wtDir := filepath.Join(tmp, "tasks", "broken-task", "worktree")
	badBundle := &domain.WorkspaceDeltaBundle{
		Version:       1,
		BaseCommitSHA: baseSHA,
		TrackedDiff:   "diff --git a/nonexistent.txt b/nonexistent.txt\n--- a/nonexistent.txt\n+++ b/nonexistent.txt\n@@ -1,2 +1,2 @@\n-missing line\n+corrupt patch\n",
	}

	err = ApplyWorkspaceDeltaInWorktree(ctx, repo, wtDir, badBundle)
	if err == nil {
		t.Fatalf("expected ApplyWorkspaceDeltaInWorktree to fail on invalid patch")
	}

	if _, statErr := os.Stat(wtDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected failed worktree directory %q to be rolled back and removed, statErr=%v", wtDir, statErr)
	}

	wtList, listErr := runGit(ctx, repo, "worktree", "list", "--porcelain")
	if listErr != nil {
		t.Fatalf("git worktree list: %v", listErr)
	}
	if strings.Contains(filepath.ToSlash(strings.ToLower(wtList)), filepath.ToSlash(strings.ToLower(wtDir))) {
		t.Fatalf("expected rolled-back worktree %q to be absent from git worktree list:\n%s", wtDir, wtList)
	}
}
