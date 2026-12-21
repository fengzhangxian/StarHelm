package scheduler

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

type wave51CancelOnAcquireCoord struct {
	*wave25LeaseCoord
	cancelFn context.CancelFunc
}

func (c *wave51CancelOnAcquireCoord) AcquireLease(ctx context.Context, name, owner string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	if c.cancelFn != nil {
		c.cancelFn()
	}
	return c.wave25LeaseCoord.AcquireLease(ctx, name, owner, ttl)
}

func TestWave51_PreserveReleaseMetadataAllFields(t *testing.T) {
	staged := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	released := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	cur := &domain.ReleaseRecord{
		Stage:             domain.ReleaseStagePendingProd,
		Batch:             "2026-12-21-A",
		Notes:             "先发配置再发服务",
		DirectProd:        true,
		ManualEntry:       true,
		Collaborative:     true,
		Contributor:       "alice",
		CollabCandidateID: "collab_cand_42",
		DeployMode:        "deploy",
		SourceTaskIDs:     []string{"tsk_1", "tsk_2"},
		Blocked:           true,
		BlockedReason:     "待回归验证",
		BlockOverridden:   true,
		StagedAt:          &staged,
		ReleasedAt:        &released,
		ReleaseTag:        "v2.5.0-prod",
	}

	dst := &domain.ReleaseRecord{
		Configs:      []string{"apollo.timeout=3000"},
		VerifyPoints: []string{"验证支付回调幂等"},
	}

	preserveReleaseMetadata(dst, cur)

	if dst.Stage != cur.Stage ||
		dst.Batch != cur.Batch ||
		dst.Notes != cur.Notes ||
		dst.DirectProd != cur.DirectProd ||
		dst.ManualEntry != cur.ManualEntry ||
		dst.Collaborative != cur.Collaborative ||
		dst.Contributor != cur.Contributor ||
		dst.CollabCandidateID != cur.CollabCandidateID ||
		dst.DeployMode != cur.DeployMode ||
		!reflect.DeepEqual(dst.SourceTaskIDs, cur.SourceTaskIDs) ||
		dst.Blocked != cur.Blocked ||
		dst.BlockedReason != cur.BlockedReason ||
		dst.BlockOverridden != cur.BlockOverridden ||
		dst.StagedAt != cur.StagedAt ||
		dst.ReleasedAt != cur.ReleasedAt ||
		dst.ReleaseTag != cur.ReleaseTag {
		t.Fatalf("preserveReleaseMetadata did not copy all fields:\ngot:  %+v\nwant: %+v", dst, cur)
	}
	if !reflect.DeepEqual(dst.Configs, []string{"apollo.timeout=3000"}) {
		t.Fatalf("preserveReleaseMetadata clobbered extracted Configs: %+v", dst.Configs)
	}
}

func TestWave51_PopulateAndRefinePreserveMetadataAndDetachedSaveCtx(t *testing.T) {
	t.Run("PopulatePreservesMetadataEvenWhenCtxCanceledBeforeUpdateTask", func(t *testing.T) {
		sched, st, _ := wave36NewThreadSafeScheduler(t)
		ctx := context.Background()

		aiSrv, _ := wave36CountingMockAIServer(t, `{"verifyPoints":["should not run"]}`)
		if _, err := st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			cur.PolishBaseURL = aiSrv.URL
			cur.PolishAPIKey = "test-key"
			cur.PolishModel = "mock-gpt"
			return nil
		}); err != nil {
			t.Fatalf("UpdateSettings: %v", err)
		}

		opCtx, opCancel := context.WithCancel(ctx)
		defer opCancel()
		baseCoord := newWave25LeaseCoord("host-w51")
		baseCoord.acquireWon = false
		sched.SetSyncCoordinator(&wave51CancelOnAcquireCoord{
			wave25LeaseCoord: baseCoord,
			cancelFn:         opCancel,
		})

		stagedAt := time.Now().UTC().Add(-time.Minute)
		taskID := "task_w51_detached_save"
		if err := st.SaveTask(ctx, domain.Task{
			ID:         taskID,
			ExternalID: taskID,
			Title:      "Wave51 detached saveCtx test",
			Source:     domain.SourceLocal,
			Status:     domain.StatusDone,
			Summary:    "新增配置 order.timeout=30s，执行 SQL migrations/001_order.sql，已完成单测验证。",
			Release: &domain.ReleaseRecord{
				Stage:             domain.ReleaseStagePendingProd,
				Batch:             "batch-w51",
				Notes:             "保留备注",
				DirectProd:        true,
				Collaborative:     true,
				Contributor:       "bob",
				CollabCandidateID: "cand_w51",
				DeployMode:        "deploy",
				SourceTaskIDs:     []string{"src_1"},
				Blocked:           true,
				BlockedReason:     "存在阻塞项",
				BlockOverridden:   true,
				StagedAt:          &stagedAt,
				ReleaseTag:        "rel-2026-12-21",
				Refining:          true,
				UpdatedAt:         stagedAt,
			},
			CreatedAt: stagedAt,
			UpdatedAt: stagedAt,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}

		sched.populateAndRefineReleaseManifestWithCtx(opCtx, taskID)

		if opCtx.Err() == nil {
			t.Fatalf("expected opCtx to have been canceled during AcquireLease")
		}

		got, err := st.GetTask(ctx, taskID)
		if err != nil || got == nil || got.Release == nil {
			t.Fatalf("GetTask: err=%v task=%+v", err, got)
		}
		if got.Release.Refining {
			t.Fatalf("expected Refining=false persisted via detached saveCtx")
		}
		if !got.Release.BlockOverridden || !got.Release.Collaborative || got.Release.Contributor != "bob" ||
			got.Release.CollabCandidateID != "cand_w51" || got.Release.DeployMode != "deploy" ||
			!reflect.DeepEqual(got.Release.SourceTaskIDs, []string{"src_1"}) ||
			got.Release.ReleaseTag != "rel-2026-12-21" || got.Release.Batch != "batch-w51" ||
			got.Release.Notes != "保留备注" || !got.Release.DirectProd || !got.Release.Blocked {
			t.Fatalf("populateAndRefineReleaseManifestWithCtx dropped release metadata: %+v", got.Release)
		}
	})

	t.Run("RefineReleaseManifestAsyncPreservesBlockOverridden", func(t *testing.T) {
		sched, st, _ := wave36NewThreadSafeScheduler(t)
		ctx := context.Background()

		aiSrv, _ := wave36CountingMockAIServer(t, `{"verifyPoints":["验证核心接口返回 200"]}`)
		if _, err := st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
			cur.PolishBaseURL = aiSrv.URL
			cur.PolishAPIKey = "test-key"
			cur.PolishModel = "mock-gpt"
			return nil
		}); err != nil {
			t.Fatalf("UpdateSettings: %v", err)
		}

		now := time.Now().UTC()
		taskID := "task_w51_refine_override"
		if err := st.SaveTask(ctx, domain.Task{
			ID:         taskID,
			ExternalID: taskID,
			Title:      "Wave51 refine preserves BlockOverridden",
			Source:     domain.SourceLocal,
			Status:     domain.StatusDone,
			Summary:    "已修复超时逻辑并提交测试环境验收。",
			Release: &domain.ReleaseRecord{
				Stage:           domain.ReleaseStagePendingProd,
				Blocked:         true,
				BlockedReason:   "原阻塞原因",
				BlockOverridden: true,
				ReleaseTag:      "v1.9.0",
				Refining:        true,
				UpdatedAt:       now,
			},
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}

		sched.refineReleaseManifestAsync(taskID)

		got, err := st.GetTask(ctx, taskID)
		if err != nil || got == nil || got.Release == nil {
			t.Fatalf("GetTask: err=%v task=%+v", err, got)
		}
		if got.Release.Refining {
			t.Fatalf("expected Refining=false after refineReleaseManifestAsync")
		}
		if !got.Release.BlockOverridden {
			t.Fatalf("expected BlockOverridden=true preserved after refineReleaseManifestAsync")
		}
		if got.Release.ReleaseTag != "v1.9.0" {
			t.Fatalf("expected ReleaseTag=v1.9.0 preserved, got %q", got.Release.ReleaseTag)
		}
	})
}

func runGitCmdForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestWave51_GitWorktreeAndPackedRefsCacheInvalidation(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	root := t.TempDir()
	mainRepo := filepath.Join(root, "main-repo")
	wtDir := filepath.Join(root, "wt-feat")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatalf("mkdir mainRepo: %v", err)
	}

	runGitCmdForTest(t, mainRepo, "init", "-b", "main")
	runGitCmdForTest(t, mainRepo, "config", "user.email", "wave51@example.com")
	runGitCmdForTest(t, mainRepo, "config", "user.name", "Wave51 Tester")
	if err := os.WriteFile(filepath.Join(mainRepo, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	runGitCmdForTest(t, mainRepo, "add", "a.txt")
	runGitCmdForTest(t, mainRepo, "commit", "-m", "init commit")

	// Create a linked Git worktree on branch feat-wt.
	runGitCmdForTest(t, mainRepo, "worktree", "add", "-b", "feat-wt", wtDir, "HEAD")

	ctx := context.Background()
	relInvalidateGitHeadCache(wtDir)

	// Verify relResolveGitHeadAndRefPaths resolves commondir ref path under main repo's .git.
	wtHeadPath := runGitCmdForTest(t, wtDir, "rev-parse", "--git-path", "HEAD")
	_, brResolved, absRef, absPacked, ok := relResolveGitHeadAndRefPaths(wtDir, wtHeadPath)
	if !ok || brResolved != "feat-wt" {
		t.Fatalf("relResolveGitHeadAndRefPaths failed: branch=%q ok=%v", brResolved, ok)
	}
	wantRef := filepath.Clean(filepath.Join(mainRepo, ".git", "refs", "heads", "feat-wt"))
	wantPacked := filepath.Clean(filepath.Join(mainRepo, ".git", "packed-refs"))
	if !strings.EqualFold(filepath.Clean(absRef), wantRef) {
		t.Fatalf("worktree ref path mismatch: got %q, want %q", absRef, wantRef)
	}
	if !strings.EqualFold(filepath.Clean(absPacked), wantPacked) {
		t.Fatalf("worktree packed-refs path mismatch: got %q, want %q", absPacked, wantPacked)
	}

	// Step 1: Prime cache with commit 1 in worktree.
	br1, sha1, ok1 := relGitBranchAndHead(ctx, wtDir)
	if !ok1 || br1 != "feat-wt" || sha1 == "" {
		t.Fatalf("initial relGitBranchAndHead failed: (%q, %q, %v)", br1, sha1, ok1)
	}

	// Step 2: Make commit 2 in worktree (updates loose ref under commondir); cache must invalidate immediately.
	if err := os.WriteFile(filepath.Join(wtDir, "a.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("write v2: %v", err)
	}
	runGitCmdForTest(t, wtDir, "add", "a.txt")
	runGitCmdForTest(t, wtDir, "commit", "-m", "worktree commit 2")
	wantSha2 := runGitCmdForTest(t, wtDir, "rev-parse", "--short=8", "HEAD")

	br2, sha2, ok2 := relGitBranchAndHead(ctx, wtDir)
	if !ok2 || br2 != "feat-wt" || sha2 != wantSha2 || sha2 == sha1 {
		t.Fatalf("relGitBranchAndHead did not see worktree loose-ref commit immediately: got (%q, %q, %v), want (%q, %q, true)", br2, sha2, ok2, "feat-wt", wantSha2)
	}

	// Step 3: Pack all refs so loose ref disappears into packed-refs, then prime cache again.
	runGitCmdForTest(t, wtDir, "pack-refs", "--all")
	if _, err := os.Stat(wantRef); !os.IsNotExist(err) {
		t.Fatalf("expected loose ref %s to be packed away, stat err=%v", wantRef, err)
	}
	brPacked, shaPacked, okPacked := relGitBranchAndHead(ctx, wtDir)
	if !okPacked || brPacked != "feat-wt" || shaPacked != wantSha2 {
		t.Fatalf("relGitBranchAndHead after pack-refs failed: got (%q, %q, %v), want %q", brPacked, shaPacked, okPacked, wantSha2)
	}

	// Step 4: Make commit 3 while ref was packed -> loose ref appears; cache must invalidate immediately!
	if err := os.WriteFile(filepath.Join(wtDir, "a.txt"), []byte("v3\n"), 0o644); err != nil {
		t.Fatalf("write v3: %v", err)
	}
	runGitCmdForTest(t, wtDir, "add", "a.txt")
	runGitCmdForTest(t, wtDir, "commit", "-m", "worktree commit 3 after pack-refs")
	wantSha3 := runGitCmdForTest(t, wtDir, "rev-parse", "--short=8", "HEAD")

	br3, sha3, ok3 := relGitBranchAndHead(ctx, wtDir)
	if !ok3 || br3 != "feat-wt" || sha3 != wantSha3 || sha3 == sha2 {
		t.Fatalf("relGitBranchAndHead did not invalidate when loose ref re-appeared after pack-refs: got (%q, %q, %v), want (%q, %q, true)", br3, sha3, ok3, "feat-wt", wantSha3)
	}
}
