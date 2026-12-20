package scheduler

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type wave8AliasSyncCoord struct {
	*mockSyncCoord
	aliases map[string]string
	members []domain.SyncGroupMember
}

func (c *wave8AliasSyncCoord) Status(_ context.Context) *domain.SyncStatus {
	return &domain.SyncStatus{
		Enabled:       c.enabled,
		SpaceID:       c.spaceID,
		HostID:        c.selfHostID,
		HostName:      c.selfHostName,
		MemberAliases: c.aliases,
		Members:       c.members,
	}
}

func TestWave8_SyncFocusedTaskSilentSkipsRemoteOwnedAndCachesIdle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	sc.SetSyncCoordinator(newMockSyncCoord("host-A", "Desktop-A"))

	var inspectCalls atomic.Int32
	sc.inspectDesktopFn = func(_ context.Context, _ domain.StationID, _, _ string) (agents.DesktopSessionInfo, error) {
		inspectCalls.Add(1)
		return agents.DesktopSessionInfo{Found: true, State: "done"}, nil
	}

	remoteTask := domain.Task{
		ID:            "remote_orca_1",
		Source:        domain.SourceLocal,
		Title:         "Remote Orca Running Task",
		Status:        domain.StatusRunning,
		StationID:     domain.StationOrca,
		SessionID:     "term_remote_1",
		OwnerHostID:   "host-B",
		OwnerHostName: "Desktop-B",
	}
	if err := st.SaveTask(ctx, remoteTask); err != nil {
		t.Fatalf("SaveTask remote: %v", err)
	}

	// 1. syncFocusedTaskSilent must immediately skip remote-owned tasks with 0 desktop probes.
	sc.syncFocusedTaskSilent(ctx, remoteTask.ID)
	if got := inspectCalls.Load(); got != 0 {
		t.Fatalf("expected 0 desktop inspections for remote-owned focused task, got %d", got)
	}

	// 2. syncDesktopSessionInternal in silentBg mode must also skip remote-owned tasks.
	_, msg, err := sc.syncDesktopSessionInternal(ctx, remoteTask.ID, true, true, true, true)
	if err != nil {
		t.Fatalf("expected nil error on silentBg remote skip, got %v", err)
	}
	if msg == "" || inspectCalls.Load() != 0 {
		t.Fatalf("expected silentBg skip message and 0 inspections, got msg=%q calls=%d", msg, inspectCalls.Load())
	}

	// 3. Remote task is cached in focusSkipSeq for current MutationSeq until store mutates.
	curSeq := st.MutationSeq()
	sc.mu.Lock()
	skipped := sc.shouldSkipFocusSyncLocked(remoteTask.ID, curSeq, "host-A")
	sc.mu.Unlock()
	if !skipped {
		t.Fatalf("expected remote task cached in focusSkipSeq for seq=%d", curSeq)
	}

	// 4. Idle desktop sweep records empty seq and skips redundant sweeps until store mutates.
	sc.reconcileDesktopPass(ctx, true)
	sc.drainIdleQueuedTasks(ctx)
	if !sc.shouldSkipIdleDesktopSweep() {
		t.Fatalf("expected shouldSkipIdleDesktopSweep()=true when only remote tasks exist")
	}

	// 5. Saving a local external-session task bumps MutationSeq -> invalidates idle cache and probes normally.
	localTask := domain.Task{
		ID:          "local_orca_1",
		Source:      domain.SourceLocal,
		Title:       "Local Orca Review Task",
		Status:      domain.StatusReview,
		StationID:   domain.StationOrca,
		SessionID:   "term_local_1",
		OwnerHostID: "host-A",
	}
	if err := st.SaveTask(ctx, localTask); err != nil {
		t.Fatalf("SaveTask local: %v", err)
	}
	if sc.shouldSkipIdleDesktopSweep() {
		t.Fatalf("expected shouldSkipIdleDesktopSweep()=false after store MutationSeq bumped")
	}
	sc.syncFocusedTaskSilent(ctx, localTask.ID)
	if got := inspectCalls.Load(); got != 1 {
		t.Fatalf("expected 1 desktop inspection for local-owned focused Orca task, got %d", got)
	}
}

func initWave8TestGitRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial")
	sha := runGit("rev-parse", "--short=8", "HEAD")
	return dir, sha[:len(sha)-1]
}

func TestWave8_CheckReleaseDriftReportsCheckedAndSkippedRepos(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	repoDir, headSHA := initWave8TestGitRepo(t)
	now := time.Now().UTC()

	// Task 1: 1 mapped local repo + 1 missing/unmapped repo
	t1 := domain.Task{
		ID:     "rel_drift_1",
		Source: domain.SourceLocal,
		Title:  "Mixed repos",
		Status: domain.StatusDone,
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Repos: []domain.ReleaseRepoEntry{
				{Name: "real-svc", Dir: repoDir, Branch: "main", Commit: headSHA},
				{Name: "unmapped-svc", Dir: "/nonexistent/foreign/unmapped-svc", Branch: "main", Commit: "deadbeef"},
			},
			UpdatedAt: now,
		},
	}
	// Task 2: only missing/unmapped repos
	t2 := domain.Task{
		ID:     "rel_drift_2",
		Source: domain.SourceLocal,
		Title:  "Only remote repos",
		Status: domain.StatusDone,
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Repos: []domain.ReleaseRepoEntry{
				{Name: "missing-b", Dir: "/Users/other/missing-b", Branch: "main", Commit: "11112222"},
				{Name: "missing-a", Dir: "/Users/other/missing-a", Branch: "main", Commit: "33334444"},
			},
			UpdatedAt: now,
		},
	}
	if err := st.SaveTask(ctx, t1); err != nil {
		t.Fatalf("SaveTask t1: %v", err)
	}
	if err := st.SaveTask(ctx, t2); err != nil {
		t.Fatalf("SaveTask t2: %v", err)
	}

	res1, err := sc.CheckReleaseDrift(ctx, domain.CheckReleaseDriftRequest{TaskIDs: []string{t1.ID}})
	if err != nil {
		t.Fatalf("CheckReleaseDrift t1: %v", err)
	}
	if res1.HasDrift || res1.CheckedCount != 1 {
		t.Fatalf("expected HasDrift=false CheckedCount=1, got %+v", res1)
	}
	if len(res1.SkippedRepos) != 1 || res1.SkippedRepos[0] != "unmapped-svc" {
		t.Fatalf("expected SkippedRepos=[unmapped-svc], got %+v", res1.SkippedRepos)
	}

	res2, err := sc.CheckReleaseDrift(ctx, domain.CheckReleaseDriftRequest{TaskIDs: []string{t2.ID}})
	if err != nil {
		t.Fatalf("CheckReleaseDrift t2: %v", err)
	}
	if res2.HasDrift || res2.CheckedCount != 0 {
		t.Fatalf("expected HasDrift=false CheckedCount=0 for all-missing repos, got %+v", res2)
	}
	if len(res2.SkippedRepos) != 2 || res2.SkippedRepos[0] != "missing-a" || res2.SkippedRepos[1] != "missing-b" {
		t.Fatalf("expected sorted SkippedRepos=[missing-a missing-b], got %+v", res2.SkippedRepos)
	}
}

func TestWave8_ResumeAndRollbackPreserveRemoteHostAndResolveRepo(t *testing.T) {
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
		ID:            "deploy_remote_1",
		Source:        domain.SourceLocal,
		Title:         "生产发布：v1.5",
		Status:        domain.StatusFailed,
		OwnerHostID:   "host-B",
		OwnerHostName: "MacBook-B",
		RepoPath:      "/Users/mac/foreign-only-repo",
		RepoLabel:     "order-service",
		Release: &domain.ReleaseRecord{
			DeployMode:    "deploy",
			Batch:         "v1.5",
			SourceTaskIDs: []string{"src_1"},
			Repos: []domain.ReleaseRepoEntry{
				{Name: "order-service", Dir: "/Users/mac/foreign-only-repo", RepoCanonicalID: "git/acme/order-service", Branch: "main", Commit: "abc12345"},
			},
			PipelineSteps: []domain.ReleasePipelineStep{
				{ID: "s1", Kind: "preflight", Title: "核对", Status: "done"},
				{ID: "s2", Kind: "service", Title: "发布 order-service", Status: "failed"},
			},
			RollbackPlan: []domain.ReleaseRollbackEntry{
				{Kind: "service", Name: "order-service", PrevCommit: "old111", NewCommit: "abc12345"},
			},
			UpdatedAt: now,
		},
	}
	if err := st.SaveTask(ctx, orig); err != nil {
		t.Fatalf("SaveTask orig: %v", err)
	}

	// Case 1: unmapped locally -> TargetHostID stamped, foreign RepoPath NOT copied, canonical ID & RepoLabel preserved.
	resumed, err := sc.ResumeReleaseDeploy(ctx, domain.ResumeReleaseDeployRequest{DeployTaskID: orig.ID})
	if err != nil {
		t.Fatalf("ResumeReleaseDeploy: %v", err)
	}
	if resumed.TargetHostID != "host-B" {
		t.Fatalf("expected TargetHostID=host-B on resumed task, got %q", resumed.TargetHostID)
	}
	if resumed.RepoPath != "" {
		t.Fatalf("expected empty RepoPath for unmapped foreign path, got %q", resumed.RepoPath)
	}
	if resumed.RepoLabel != "order-service" || len(resumed.Release.Repos) != 1 || resumed.Release.Repos[0].RepoCanonicalID != "git/acme/order-service" || resumed.Release.Repos[0].Dir != "" {
		t.Fatalf("expected RepoLabel & RepoCanonicalID preserved with cleared foreign Dir, got label=%q repos=%+v", resumed.RepoLabel, resumed.Release.Repos)
	}

	rb, err := sc.CreateReleaseRollback(ctx, domain.CreateReleaseRollbackRequest{DeployTaskID: orig.ID, Reason: "regression"})
	if err != nil {
		t.Fatalf("CreateReleaseRollback: %v", err)
	}
	if rb.TargetHostID != "host-B" || rb.RepoPath != "" || rb.RepoLabel != "order-service" {
		t.Fatalf("unexpected rollback task fields: target=%q repo=%q label=%q", rb.TargetHostID, rb.RepoPath, rb.RepoLabel)
	}
	if len(rb.Release.Repos) != 1 || rb.Release.Repos[0].RepoCanonicalID != "git/acme/order-service" {
		t.Fatalf("expected rollback Release.Repos canonical ID preserved, got %+v", rb.Release.Repos)
	}

	// Case 2: once mapped locally via local_repo_mappings, ResumeReleaseDeploy resolves local RepoPath!
	localDir := t.TempDir()
	if err := st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: "git/acme/order-service",
		RepoName:        "order-service",
		LocalPath:       localDir,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}
	resumedMapped, err := sc.ResumeReleaseDeploy(ctx, domain.ResumeReleaseDeployRequest{DeployTaskID: orig.ID})
	if err != nil {
		t.Fatalf("ResumeReleaseDeploy mapped: %v", err)
	}
	if resumedMapped.TargetHostID != "host-B" || filepath.Clean(resumedMapped.RepoPath) != filepath.Clean(localDir) {
		t.Fatalf("expected TargetHostID=host-B and local mapped RepoPath=%q, got target=%q repo=%q", localDir, resumedMapped.TargetHostID, resumedMapped.RepoPath)
	}
}

func TestWave8_ListReleaseCenterRemoteMarkersAndAlias(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	sc.SetSyncCoordinator(&wave8AliasSyncCoord{
		mockSyncCoord: newMockSyncCoord("host-A", "Desktop-A"),
		aliases:       map[string]string{"host-B": "MacBook 工作机"},
	})

	now := time.Now().UTC()
	remoteItem := domain.Task{
		ID:            "rel_remote_host",
		Source:        domain.SourceLocal,
		Title:         "Remote Pending Release",
		Status:        domain.StatusDone,
		OwnerHostID:   "host-B",
		OwnerHostName: "mbp-raw",
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Repos: []domain.ReleaseRepoEntry{
				{Name: "ios-app", Dir: "/Users/mac/ios-app", Branch: "main", Commit: "aaaa1111"},
			},
			UpdatedAt: now,
		},
	}
	localMissing := domain.Task{
		ID:          "rel_local_missing",
		Source:      domain.SourceLocal,
		Title:       "Local Missing Dir Release",
		Status:      domain.StatusDone,
		OwnerHostID: "host-A",
		Release: &domain.ReleaseRecord{
			Stage: domain.ReleaseStagePendingProd,
			Repos: []domain.ReleaseRepoEntry{
				{Name: "deleted-svc", Dir: filepath.Join(t.TempDir(), "does-not-exist"), Branch: "main", Commit: "bbbb2222"},
			},
			UpdatedAt: now,
		},
	}
	_ = st.SaveTask(ctx, remoteItem)
	_ = st.SaveTask(ctx, localMissing)

	view, err := sc.ListReleaseCenter(ctx, true)
	if err != nil {
		t.Fatalf("ListReleaseCenter: %v", err)
	}
	byID := map[string]domain.ReleaseItemView{}
	for _, it := range view.Pending {
		byID[it.TaskID] = it
	}
	rem := byID["rel_remote_host"]
	if rem.OwnerHostID != "host-B" || rem.OwnerHostName != "MacBook 工作机" {
		t.Fatalf("expected OwnerHostID=host-B and aliased OwnerHostName, got id=%q name=%q", rem.OwnerHostID, rem.OwnerHostName)
	}
	if len(rem.Release.Repos) != 1 || !rem.Release.Repos[0].RemoteUnmapped || rem.Release.Repos[0].DriftWarning != "" {
		t.Fatalf("expected remote unmapped repo marked RemoteUnmapped=true with empty DriftWarning, got %+v", rem.Release.Repos)
	}

	loc := byID["rel_local_missing"]
	if len(loc.Release.Repos) != 1 || loc.Release.Repos[0].RemoteUnmapped || loc.Release.Repos[0].DriftWarning == "" {
		t.Fatalf("expected local missing repo to still flag DriftWarning (RemoteUnmapped=false), got %+v", loc.Release.Repos)
	}
}

func TestWave8_GetChatSessionRemoteRunningState(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	sc.SetSyncCoordinator(newMockSyncCoord("host-A", "Desktop-A"))

	now := time.Now().UTC()
	sess := domain.ChatSession{
		ID:           "chat_remote_1",
		Title:        "Remote Chat",
		ActiveHostID: "host-B",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := st.SaveChatSession(ctx, sess); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}

	det, err := sc.GetChatSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetChatSession: %v", err)
	}
	if !det.Running || !det.RemoteRunning || det.ActiveHostID != "host-B" || !det.Session.Running || !det.Session.RemoteRunning {
		t.Fatalf("expected remote running state exposed cleanly, got det=%+v sess=%+v", det, det.Session)
	}

	list, err := sc.ListChatSessions(ctx)
	if err != nil || len(list) != 1 || !list[0].Running || !list[0].RemoteRunning {
		t.Fatalf("expected ListChatSessions to expose Running+RemoteRunning, got list=%+v err=%v", list, err)
	}

	// Clearing ActiveHostID clears both Running and RemoteRunning.
	sess.ActiveHostID = ""
	_ = st.SaveChatSession(ctx, sess)
	det2, err := sc.GetChatSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetChatSession after clear: %v", err)
	}
	if det2.Running || det2.RemoteRunning || det2.ActiveHostID != "" {
		t.Fatalf("expected idle state after clearing ActiveHostID, got %+v", det2)
	}
}

func TestWave8_SplitJobStampsOwnerHostID(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	sc.SetSyncCoordinator(newMockSyncCoord("host-A", "Desktop-A"))
	sc.splitQueue.proposalFn = func(_ context.Context, _ string, _ domain.SplitProposalOptions, _ func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		return domain.SubtaskSplitProposal{Mode: "steps", Items: []domain.SubtaskSplitItem{{Title: "Step 1"}}}, nil
	}

	task := domain.Task{ID: "split_t1", Source: domain.SourceLocal, Title: "Split me", Status: domain.StatusInbox}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	job, err := sc.StartSplitJob(ctx, task.ID, domain.SplitProposalOptions{Mode: "steps"})
	if err != nil {
		t.Fatalf("StartSplitJob: %v", err)
	}
	if job.OwnerHostID != "host-A" {
		t.Fatalf("expected SplitJob.OwnerHostID=host-A, got %q", job.OwnerHostID)
	}
	sums := sc.ListSplitJobSummaries()
	if len(sums) != 1 || sums[0].OwnerHostID != "host-A" {
		t.Fatalf("expected SplitJobSummary.OwnerHostID=host-A, got %+v", sums)
	}
}

func TestWave8_SnapshotTerminalCompactionAndFullHydration(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	baseTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	releasedAt := baseTime.Add(2 * time.Hour)

	// Create 35 done tasks so we test top-30 Files retention vs older done stripping.
	for i := 0; i < 35; i++ {
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		relStage := domain.ReleaseStageReleasedProd
		if i == 34 {
			relStage = domain.ReleaseStagePendingProd
		}
		tk := domain.Task{
			ID:               fmt.Sprintf("done_%02d", i),
			Source:           domain.SourceLocal,
			Title:            fmt.Sprintf("Done %02d", i),
			Status:           domain.StatusDone,
			Description:      "long description",
			Summary:          "long summary",
			ExtraNotes:       "done extra notes",
			WritebackDraft:   "long writeback draft",
			VerifyResult:     "all green",
			Caveats:          "some caveats",
			ArtifactRef:      "/tmp/artifact.md",
			LatestProgress:   "step 9",
			LastError:        "old err",
			WritebackError:   "wb err",
			WritebackKey:     "wb_key",
			HandoffContext:   "handoff body",
			OrcaResumeCmd:    "orca resume cmd",
			DingTalkAnchor:   "dt_anchor",
			ScreenBlobSHA256: "sha_screen",
			StepsBlobSHA256:  "sha_steps",
			Baseline:         &domain.WorkspaceBaseline{Commit: "abc"},
			ReviewFindings:   []domain.ReviewFinding{{Title: "nit", Severity: "low"}},
			ReworkHistory:    []domain.ReworkRecord{{ID: "rw1", Reason: "fix"}},
			DevOps:           &domain.DevOpsStatus{RepoName: "svc-a", MRStatus: "merged"},
			QueuedMessages:   []domain.QueuedMessage{{ID: "q1", Text: "queued"}},
			Files:            []domain.FileChange{{Path: "a.go", Add: "+1"}, {Path: "b.go", Add: "+2"}},
			Subtasks:         []domain.BatchSubtask{{TaskID: "sub1", Title: "Sub 1", Done: true, Writeback: "heavy subtask wb"}},
			Release: &domain.ReleaseRecord{
				Stage:      relStage,
				Batch:      "v1.4",
				DirectProd: true,
				Notes:      "detailed release notes",
				Repos:      []domain.ReleaseRepoEntry{{Name: "svc-a", Branch: "main", Commit: "1234abcd"}},
				ReleasedAt: &releasedAt,
			},
			SplitChildren: []domain.SplitChildRecord{
				{
					ID:                 "sc1",
					Title:              "Child 1",
					Role:               "backend_self",
					RoleLabel:          "后端",
					Description:        "heavy child description",
					Acceptance:         "heavy acceptance",
					YunxiaoDescription: "huge yunxiao markdown body",
					Rationale:          "long rationale",
					AssigneeReason:     "long assignee reason",
					YunxiaoID:          "yx_child_1",
					YunxiaoSerial:      "WT-101",
					YunxiaoStatus:      "已完成",
					LocalTaskID:        "loc_child_1",
					Attachments:        []domain.SplitRefFile{{Name: "spec.pdf", StoredPath: "/tmp/spec.pdf"}},
				},
			},
			CompletedAt: &ts,
			CreatedAt:   ts,
			UpdatedAt:   ts,
		}
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	archTs := baseTime.Add(-time.Hour)
	archTask := domain.Task{
		ID:         "arch_1",
		Source:     domain.SourceLocal,
		Title:      "Archived Task",
		Status:     domain.StatusArchived,
		ExtraNotes: "archived notes",
		Files:      []domain.FileChange{{Path: "x.go", Add: "+9"}},
		Release: &domain.ReleaseRecord{
			Stage:      domain.ReleaseStageReleasedProd,
			Batch:      "v1.3",
			Notes:      "archived release notes",
			Repos:      []domain.ReleaseRepoEntry{{Name: "svc-old", Branch: "main", Commit: "9999"}},
			ReleasedAt: &releasedAt,
		},
		CreatedAt: archTs,
		UpdatedAt: archTs,
	}
	cancelTask := domain.Task{
		ID:         "cancel_1",
		Source:     domain.SourceLocal,
		Title:      "Cancelled Task",
		Status:     domain.StatusCancelled,
		ExtraNotes: "keep cancelled notes",
		Files:      []domain.FileChange{{Path: "y.go", Add: "+4"}, {Path: "z.go", Add: "+5"}, {Path: "w.go", Add: "+1"}},
		CreatedAt:  archTs,
		UpdatedAt:  archTs,
	}
	_ = st.SaveTask(ctx, archTask)
	_ = st.SaveTask(ctx, cancelTask)

	snap, err := sc.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	byID := map[string]domain.Task{}
	for _, tk := range snap.Tasks {
		byID[tk.ID] = tk
	}

	// Oldest done task (done_00): outside top 30 -> Files stripped, FileCount=2, heavy fields stripped, released_prod Release compacted.
	oldDone := byID["done_00"]
	if oldDone.FileCount != 2 || len(oldDone.Files) != 0 {
		t.Fatalf("expected done_00 FileCount=2 and Files stripped, got count=%d files=%v", oldDone.FileCount, oldDone.Files)
	}
	if oldDone.ExtraNotes != "" || oldDone.WritebackDraft != "" || oldDone.VerifyResult != "" || oldDone.Caveats != "" ||
		oldDone.ArtifactRef != "" || oldDone.LatestProgress != "" || oldDone.LastError != "" || oldDone.WritebackError != "" ||
		oldDone.WritebackKey != "" || oldDone.Baseline != nil || oldDone.HandoffContext != "" || len(oldDone.ReviewFindings) != 0 ||
		len(oldDone.ReworkHistory) != 0 || oldDone.DevOps != nil || len(oldDone.QueuedMessages) != 0 ||
		oldDone.OrcaResumeCmd != "" || oldDone.DingTalkAnchor != "" || oldDone.ScreenBlobSHA256 != "" || oldDone.StepsBlobSHA256 != "" {
		t.Fatalf("expected all heavy body fields stripped on done_00, got %+v", oldDone)
	}
	if len(oldDone.Subtasks) != 1 || oldDone.Subtasks[0].Title != "Sub 1" || oldDone.Subtasks[0].Writeback != "" {
		t.Fatalf("expected Subtasks kept with Writeback stripped, got %+v", oldDone.Subtasks)
	}
	if oldDone.Release == nil || oldDone.Release.Stage != domain.ReleaseStageReleasedProd || oldDone.Release.Batch != "v1.4" ||
		!oldDone.Release.DirectProd || oldDone.Release.ReleasedAt == nil || oldDone.Release.Notes != "" || len(oldDone.Release.Repos) != 0 {
		t.Fatalf("expected compact Release stub on released_prod done_00, got %+v", oldDone.Release)
	}
	if len(oldDone.SplitChildren) != 1 || oldDone.SplitChildren[0].YunxiaoID != "yx_child_1" ||
		oldDone.SplitChildren[0].Description != "" || oldDone.SplitChildren[0].YunxiaoDescription != "" || len(oldDone.SplitChildren[0].Attachments) != 0 {
		t.Fatalf("expected compacted SplitChildren on done_00 keeping metadata and stripping heavy prose, got %+v", oldDone.SplitChildren)
	}

	// Most recent done task (done_34, pending_prod): inside top 30 -> Files kept + FileCount=2, pending_prod Release kept FULL!
	newestDone := byID["done_34"]
	if newestDone.FileCount != 2 || len(newestDone.Files) != 2 {
		t.Fatalf("expected newest done_34 to retain top-30 Files + FileCount=2, got count=%d files=%v", newestDone.FileCount, newestDone.Files)
	}
	if newestDone.Release == nil || newestDone.Release.Stage != domain.ReleaseStagePendingProd || len(newestDone.Release.Repos) != 1 || newestDone.Release.Notes != "detailed release notes" {
		t.Fatalf("expected pending_prod done_34 to retain FULL Release, got %+v", newestDone.Release)
	}

	// Archived task: ExtraNotes stripped, FileCount=1, Files=nil, Release compacted.
	arch := byID["arch_1"]
	if arch.ExtraNotes != "" || arch.FileCount != 1 || len(arch.Files) != 0 {
		t.Fatalf("expected arch_1 ExtraNotes/Files stripped with FileCount=1, got %+v", arch)
	}
	if arch.Release == nil || arch.Release.Batch != "v1.3" || arch.Release.Notes != "" || len(arch.Release.Repos) != 0 {
		t.Fatalf("expected arch_1 Release compacted, got %+v", arch.Release)
	}

	// Cancelled task: ExtraNotes preserved, FileCount=3, Files=nil.
	canc := byID["cancel_1"]
	if canc.ExtraNotes != "keep cancelled notes" || canc.FileCount != 3 || len(canc.Files) != 0 {
		t.Fatalf("expected cancel_1 ExtraNotes kept and FileCount=3 with Files stripped, got %+v", canc)
	}

	// Full hydration via TaskDetail must still return EVERY heavy field untouched!
	full, err := sc.TaskDetail(ctx, "done_00")
	if err != nil || full == nil {
		t.Fatalf("TaskDetail done_00: %v", err)
	}
	if full.WritebackDraft != "long writeback draft" || full.ExtraNotes != "done extra notes" || len(full.Files) != 2 ||
		len(full.Subtasks) != 1 || full.Subtasks[0].Writeback != "heavy subtask wb" ||
		full.Release == nil || len(full.Release.Repos) != 1 || full.Release.Notes != "detailed release notes" ||
		len(full.SplitChildren) != 1 || full.SplitChildren[0].YunxiaoDescription != "huge yunxiao markdown body" {
		t.Fatalf("expected TaskDetail to return fully hydrated record, got %+v", full)
	}
}
