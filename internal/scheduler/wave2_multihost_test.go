package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	synclib "starhelm/internal/sync"
)

func initWave2TestGitRepo(t *testing.T, dir, remoteURL string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir git repo: %v", err)
	}
	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Wave2Test",
			"GIT_AUTHOR_EMAIL=wave2@example.com",
			"GIT_COMMITTER_NAME=Wave2Test",
			"GIT_COMMITTER_EMAIL=wave2@example.com",
			"GIT_TERMINAL_PROMPT=0",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Wave2Test")
	runGit("config", "user.email", "wave2@example.com")
	if remoteURL != "" {
		runGit("remote", "add", "origin", remoteURL)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial commit")
	return runGit("rev-parse", "--short=8", "HEAD")
}

func TestWave2_AutomationHostIDReconcileAndSlotEventDedup(t *testing.T) {
	ctx := context.Background()
	coordB := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coordB)

	// 1. RepoCanonicalID auto-detect on SaveAutomation & local_repo_mappings resolution on RunAutomationNow.
	repoDirA := filepath.Join(t.TempDir(), "svc-a")
	const originURL = "https://codeup.example.com/team/order-svc.git"
	initWave2TestGitRepo(t, repoDirA, originURL)
	expectedCID := synclib.CanonicalRepoID(originURL)

	savedRule, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:       "每日巡检",
		Enabled:    true,
		Prompt:     "检查 {{repo}} ({{repo_path}})",
		StationID:  domain.StationClaude,
		RepoPath:   repoDirA,
		IsCodeTask: true,
		Trigger:    domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 60},
	})
	if err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}
	if savedRule.RepoCanonicalID != expectedCID {
		t.Fatalf("expected RepoCanonicalID=%q, got %q", expectedCID, savedRule.RepoCanonicalID)
	}

	// Simulate Host B receiving the synced rule where RepoPath points to nonexistent Host A path,
	// while Host B's local_repo_mappings maps expectedCID -> repoDirB.
	repoDirB := filepath.Join(t.TempDir(), "hostB-order-svc")
	initWave2TestGitRepo(t, repoDirB, originURL)
	if err := st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: expectedCID,
		RepoName:        "order-svc",
		LocalPath:       repoDirB,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}
	savedRule.RepoPath = filepath.Join(t.TempDir(), "does-not-exist-on-host-b")
	if err := st.SaveAutomation(ctx, savedRule); err != nil {
		t.Fatalf("SaveAutomation remote path: %v", err)
	}

	run, err := sched.RunAutomationNow(ctx, savedRule.ID, "manual", "")
	if err != nil {
		t.Fatalf("RunAutomationNow: %v", err)
	}
	if run.HostID != "host-B" {
		t.Fatalf("expected AutomationRun.HostID=host-B, got %q", run.HostID)
	}
	autoTask, err := st.GetTask(ctx, run.TaskID)
	if err != nil || autoTask == nil {
		t.Fatalf("GetTask(%s): %v", run.TaskID, err)
	}
	if filepath.Clean(autoTask.RepoPath) != filepath.Clean(repoDirB) {
		t.Fatalf("expected automation task RepoPath mapped to %q, got %q", repoDirB, autoTask.RepoPath)
	}
	if !strings.Contains(autoTask.Description, repoDirB) {
		t.Fatalf("expected prompt {{repo_path}} expanded with mapped local dir %q, got %q", repoDirB, autoTask.Description)
	}

	// 2. reconcileOrphanedAutomationRuns must NOT kill remote host runs or runs whose task hasn't synced yet.
	now := time.Now().UTC()
	remoteRunMissingTask := domain.AutomationRun{
		ID:             "arun_remote_1",
		AutomationID:   savedRule.ID,
		AutomationName: savedRule.Name,
		HostID:         "host-A",
		TriggerReason:  "interval",
		TaskID:         "auto_tsk_not_synced_yet",
		Status:         "running",
		StartedAt:      now.Add(-2 * time.Minute),
	}
	_ = st.SaveAutomationRun(ctx, remoteRunMissingTask)

	remoteOwnedPausedTask := domain.Task{
		ID:          "auto_tsk_remote_paused",
		ExternalID:  "auto_tsk_remote_paused",
		Source:      domain.SourceLocal,
		Title:       "[自动] 远端任务",
		Status:      domain.StatusPaused,
		OwnerHostID: "host-A",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_ = st.SaveTask(ctx, remoteOwnedPausedTask)
	remoteRunPausedTask := domain.AutomationRun{
		ID:             "arun_remote_2",
		AutomationID:   savedRule.ID,
		AutomationName: savedRule.Name,
		HostID:         "",
		TriggerReason:  "interval",
		TaskID:         remoteOwnedPausedTask.ID,
		Status:         "running",
		StartedAt:      now.Add(-2 * time.Minute),
	}
	_ = st.SaveAutomationRun(ctx, remoteRunPausedTask)

	localPausedTask := domain.Task{
		ID:          "auto_tsk_local_paused",
		ExternalID:  "auto_tsk_local_paused",
		Source:      domain.SourceLocal,
		Title:       "[自动] 本机中断任务",
		Status:      domain.StatusPaused,
		OwnerHostID: "host-B",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_ = st.SaveTask(ctx, localPausedTask)
	localOrphanRun := domain.AutomationRun{
		ID:             "arun_local_orphan",
		AutomationID:   savedRule.ID,
		AutomationName: savedRule.Name,
		HostID:         "host-B",
		TriggerReason:  "interval",
		TaskID:         localPausedTask.ID,
		Status:         "running",
		StartedAt:      now.Add(-2 * time.Minute),
	}
	_ = st.SaveAutomationRun(ctx, localOrphanRun)

	sched.reconcileOrphanedAutomationRuns(ctx)

	runsAfter, _ := st.ListAutomationRuns(ctx, savedRule.ID, 20)
	byRunID := map[string]domain.AutomationRun{}
	for _, r := range runsAfter {
		byRunID[r.ID] = r
	}
	if byRunID["arun_remote_1"].Status != "running" {
		t.Fatalf("remote host run with missing task must stay running, got %q", byRunID["arun_remote_1"].Status)
	}
	if byRunID["arun_remote_2"].Status != "running" {
		t.Fatalf("run whose task is owned by host-A must stay running, got %q", byRunID["arun_remote_2"].Status)
	}
	if byRunID["arun_local_orphan"].Status != "failed" {
		t.Fatalf("local orphaned run on host-B should be reconciled to failed, got %q", byRunID["arun_local_orphan"].Status)
	}

	// 3. tickAutomations writeback_ledger slot dedup (sleep/wakeup > 2min after lease expiry).
	slotTime := now.Add(-10 * time.Minute).Truncate(time.Minute)
	slotRule, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "定时防重规则",
		Enabled:   true,
		Prompt:    "定时执行",
		StationID: domain.StationClaude,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
	})
	if err != nil {
		t.Fatalf("SaveAutomation slotRule: %v", err)
	}
	slotRule.NextRunAt = &slotTime
	_ = st.SaveAutomation(ctx, slotRule)

	slotKey := slotTime.UTC().Truncate(time.Minute).Format(time.RFC3339)
	slotWBKey := "auto_slot:" + store.ComputeAutomationSyncKey(slotRule) + ":" + slotKey
	// Pre-record writeback ledger key as if Host A ran this slot 10 minutes ago (lease already expired).
	if err := st.RecordWritebackSuccess(ctx, slotWBKey, slotRule.ID, domain.SourceLocal, slotRule.ID, slotKey); err != nil {
		t.Fatalf("RecordWritebackSuccess slot: %v", err)
	}
	sched.tickAutomations(ctx, now)
	time.Sleep(80 * time.Millisecond)

	slotRuns, _ := st.ListAutomationRuns(ctx, slotRule.ID, 10)
	if len(slotRuns) != 0 {
		t.Fatalf("expected 0 runs when auto_slot writeback key already exists, got %d", len(slotRuns))
	}
	refreshedSlotRule, _ := st.GetAutomation(ctx, slotRule.ID)
	if refreshedSlotRule == nil || refreshedSlotRule.NextRunAt == nil || !refreshedSlotRule.NextRunAt.After(now) {
		t.Fatalf("expected NextRunAt advanced past now after skipping deduped slot, got %+v", refreshedSlotRule.NextRunAt)
	}

	// Now schedule a fresh due slot without writeback key: tickAutomations must record auto_slot immediately.
	freshSlotTime := now.Add(-1 * time.Minute).Truncate(time.Minute)
	refreshedSlotRule.NextRunAt = &freshSlotTime
	_ = st.SaveAutomation(ctx, *refreshedSlotRule)
	freshSlotKey := freshSlotTime.UTC().Truncate(time.Minute).Format(time.RFC3339)
	freshSlotWBKey := "auto_slot:" + store.ComputeAutomationSyncKey(*refreshedSlotRule) + ":" + freshSlotKey

	sched.tickAutomations(ctx, now)
	if has, _ := st.HasWritebackKey(ctx, freshSlotWBKey); !has {
		t.Fatalf("expected tickAutomations to record %q in writeback_ledger", freshSlotWBKey)
	}

	// 4. Event-triggered automation dedup via auto_event:<ruleSyncKey>:<taskSyncKey>:<eventKind>.
	evRule, err := sched.SaveAutomation(ctx, domain.AutomationRule{
		Name:      "完成后自动回归",
		Enabled:   true,
		Prompt:    "回归验证",
		StationID: domain.StationClaude,
		Trigger:   domain.AutomationTrigger{Kind: "event", EventKind: "task_completed"},
	})
	if err != nil {
		t.Fatalf("SaveAutomation evRule: %v", err)
	}
	srcTask := domain.Task{
		ID:          "tsk_ev_1",
		ExternalID:  "REQ-777",
		SyncKey:     "yunxiao:org1:REQ-777",
		Source:      domain.SourceYunxiao,
		Title:       "支付回调优化",
		Status:      domain.StatusDone,
		OwnerHostID: "host-B",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_ = st.SaveTask(ctx, srcTask)

	evWBKey := "auto_event:" + store.ComputeAutomationSyncKey(evRule) + ":" + srcTask.SyncKey + ":task_completed"
	// First trigger should fire once and record evWBKey.
	sched.onTaskTerminalForAutomation(ctx, srcTask.ID, "completed", "done", "")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if has, _ := st.HasWritebackKey(ctx, evWBKey); has {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if has, _ := st.HasWritebackKey(ctx, evWBKey); !has {
		t.Fatalf("expected event automation to record %q in writeback_ledger", evWBKey)
	}
	evRuns1, _ := st.ListAutomationRuns(ctx, evRule.ID, 10)
	if len(evRuns1) != 1 {
		t.Fatalf("expected 1 event automation run, got %d", len(evRuns1))
	}

	// Second trigger for same (ruleSyncKey, taskSyncKey, eventKind) must be deduped.
	sched.onTaskTerminalForAutomation(ctx, srcTask.ID, "completed", "done again", "")
	time.Sleep(150 * time.Millisecond)
	evRuns2, _ := st.ListAutomationRuns(ctx, evRule.ID, 10)
	if len(evRuns2) != 1 {
		t.Fatalf("expected duplicate event trigger to be skipped, got %d runs", len(evRuns2))
	}
}

func TestWave2_SplitJobsSyncKeyMappingSoftDeleteAndRuntimeReload(t *testing.T) {
	ctx := context.Background()
	var (
		evMu          sync.Mutex
		splitChangedN int
	)
	sched, st, _ := newMultiHostTestScheduler(t, newMockSyncCoord("host-B", "Laptop"))
	sched.onChange = func(event string, _ any) {
		if event == "split:changed" {
			evMu.Lock()
			splitChangedN++
			evMu.Unlock()
		}
	}

	// Host B has a local task whose local ID differs from Host A's local ID, sharing the same SyncKey.
	now := time.Now().UTC()
	localTaskB := domain.Task{
		ID:         "local_task_B",
		ExternalID: "REQ-888",
		SyncKey:    "yunxiao:org1:REQ-888",
		Source:     domain.SourceYunxiao,
		Title:      "跨端需求拆单",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.SaveTask(ctx, localTaskB); err != nil {
		t.Fatalf("SaveTask localTaskB: %v", err)
	}

	runningTask := domain.Task{
		ID:         "local_running_task",
		ExternalID: "REQ-889",
		SyncKey:    "yunxiao:org1:REQ-889",
		Source:     domain.SourceYunxiao,
		Title:      "正在运行拆单",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	_ = st.SaveTask(ctx, runningTask)

	// Put a locally running job in memory to ensure ReloadSplitJobsFromStore never clobbers it.
	sched.splitQueue.mu.Lock()
	sched.splitQueue.jobs[runningTask.ID] = &splitJobEntry{
		job: domain.SplitJob{
			TaskID:      runningTask.ID,
			TaskSyncKey: runningTask.SyncKey,
			TaskTitle:   runningTask.Title,
			Status:      domain.SplitJobAnalyzing,
			Stage:       "本机分析中",
			CreatedAt:   now,
			UpdatedAt:   now,
		},
	}
	sched.splitQueue.mu.Unlock()

	// Simulate remote Host A syncing split_jobs_v1 into Host B's KV with Host A's local TaskID!
	remoteSyncedJobs := []domain.SplitJob{
		{
			TaskID:      "hostA_different_id",
			TaskSyncKey: "yunxiao:org1:REQ-888",
			TaskTitle:   "跨端需求拆单",
			Status:      domain.SplitJobReady,
			Stage:       "方案已就绪（1 条子任务）",
			DraftItems: []domain.SubtaskSplitItem{
				{Title: "后端接口开发", Role: "backend", DependsOnIndex: -1},
			},
			CreatedAt: now,
			UpdatedAt: now.Add(time.Second),
		},
		{
			TaskID:      "hostA_running_override",
			TaskSyncKey: "yunxiao:org1:REQ-889",
			TaskTitle:   "正在运行拆单",
			Status:      domain.SplitJobFailed,
			Stage:       "远端旧失败",
			CreatedAt:   now,
			UpdatedAt:   now.Add(5 * time.Second),
		},
	}
	rawKV, _ := json.Marshal(remoteSyncedJobs)
	if err := st.SetKV(ctx, splitJobsPersistKey, string(rawKV)); err != nil {
		t.Fatalf("SetKV split_jobs_v1: %v", err)
	}

	sched.ReloadSplitJobsFromStore(ctx)

	evMu.Lock()
	gotEmit := splitChangedN
	evMu.Unlock()
	if gotEmit == 0 {
		t.Fatalf("expected ReloadSplitJobsFromStore to emit split:changed")
	}

	// Mapped cleanly to Host B's local TaskID via TaskSyncKey!
	mappedJob, ok := sched.GetSplitJob("local_task_B")
	if !ok {
		t.Fatalf("expected split job mapped to local_task_B via TaskSyncKey")
	}
	if mappedJob.TaskID != "local_task_B" || mappedJob.TaskSyncKey != "yunxiao:org1:REQ-888" || len(mappedJob.DraftItems) != 1 {
		t.Fatalf("unexpected mapped split job: %+v", mappedJob)
	}

	// Locally running job MUST remain untouched!
	stillRunning, ok := sched.GetSplitJob(runningTask.ID)
	if !ok || stillRunning.Status != domain.SplitJobAnalyzing || stillRunning.Stage != "本机分析中" {
		t.Fatalf("expected locally running split job preserved, got ok=%v job=%+v", ok, stillRunning)
	}

	// Soft-delete via DismissSplitJob must hide from active lists AND persist tombstone in KV.
	if !sched.DismissSplitJob("local_task_B") {
		t.Fatalf("expected DismissSplitJob to return true")
	}
	if _, ok := sched.GetSplitJob("local_task_B"); ok {
		t.Fatalf("dismissed split job must not be returned by GetSplitJob")
	}
	for _, j := range sched.ListSplitJobs() {
		if j.TaskID == "local_task_B" {
			t.Fatalf("dismissed split job must not appear in ListSplitJobs")
		}
	}

	persistedRaw, _ := st.GetKV(ctx, splitJobsPersistKey)
	var persisted []domain.SplitJob
	if err := json.Unmarshal([]byte(persistedRaw), &persisted); err != nil {
		t.Fatalf("unmarshal persisted split jobs: %v", err)
	}
	foundTombstone := false
	for _, p := range persisted {
		if p.TaskSyncKey == "yunxiao:org1:REQ-888" && p.DeletedAt != nil {
			foundTombstone = true
			break
		}
	}
	if !foundTombstone {
		t.Fatalf("expected soft-delete tombstone persisted in KV, got %+v", persisted)
	}

	// Restarting splitJobManager from KV must keep the dismissed job hidden (no resurrection).
	restarted := newSplitJobManager(sched)
	sched.splitQueue = restarted
	if _, ok := sched.GetSplitJob("local_task_B"); ok {
		t.Fatalf("dismissed split job must not resurrect after restart")
	}

	// Tombstones older than 30 days are naturally cleaned on persist.
	oldDel := now.Add(-31 * 24 * time.Hour)
	sched.splitQueue.mu.Lock()
	sched.splitQueue.jobs["old_tombstone"] = &splitJobEntry{
		job: domain.SplitJob{
			TaskID:      "old_tombstone",
			TaskSyncKey: "local:old_tombstone",
			DeletedAt:   &oldDel,
			UpdatedAt:   oldDel,
		},
	}
	_, snap := sched.splitQueue.snapshotForPersistLocked()
	sched.splitQueue.mu.Unlock()
	for _, j := range snap {
		if j.TaskID == "old_tombstone" {
			t.Fatalf("expected tombstone >30 days to be pruned on persist")
		}
	}
}

func TestWave2_ReleaseCenterRepoCanonicalMapping(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := newMultiHostTestScheduler(t, newMockSyncCoord("host-B", "MacBook"))

	const originURL = "git@codeup.example.com:group/payment-api.git"
	expectedCID := synclib.CanonicalRepoID(originURL)

	repoDirA := filepath.Join(t.TempDir(), "hostA-payment-api")
	initWave2TestGitRepo(t, repoDirA, originURL)

	// 1. SaveReleaseManifest auto-fills RepoCanonicalID when Dir != "".
	savedTask, err := sched.SaveReleaseManifest(ctx, domain.SaveReleaseManifestRequest{
		Title: "支付接口上线",
		Stage: domain.ReleaseStagePendingProd,
		Batch: "2026-12-20",
		Repos: []domain.ReleaseRepoEntry{
			{Name: "payment-api", Dir: repoDirA, Branch: "master"},
		},
	})
	if err != nil || savedTask == nil || savedTask.Release == nil {
		t.Fatalf("SaveReleaseManifest: %v", err)
	}
	if len(savedTask.Release.Repos) != 1 || savedTask.Release.Repos[0].RepoCanonicalID != expectedCID {
		t.Fatalf("expected RepoCanonicalID=%q auto-filled, got %+v", expectedCID, savedTask.Release.Repos)
	}

	// 2. AdoptReleaseCollab also auto-fills RepoCanonicalID.
	adopted, err := sched.AdoptReleaseCollab(ctx, domain.ReleaseCollabCandidate{
		ID:       "collab_1",
		Title:    "同事修复支付超时",
		RepoName: "payment-api",
		RepoDir:  repoDirA,
		Branch:   "master",
	}, "2026-12-20")
	if err != nil || adopted == nil || adopted.Release == nil || len(adopted.Release.Repos) != 1 {
		t.Fatalf("AdoptReleaseCollab: %v", err)
	}
	if adopted.Release.Repos[0].RepoCanonicalID != expectedCID {
		t.Fatalf("expected adopted RepoCanonicalID=%q, got %q", expectedCID, adopted.Release.Repos[0].RepoCanonicalID)
	}

	// 3. On Host B, simulate synced entry where Dir does not exist on Host B,
	// while local_repo_mappings maps expectedCID -> repoDirB.
	repoDirB := filepath.Join(t.TempDir(), "hostB-payment-api")
	headB := initWave2TestGitRepo(t, repoDirB, originURL)
	if err := st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: expectedCID,
		RepoName:        "payment-api",
		LocalPath:       repoDirB,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}

	missingDir := filepath.Join(t.TempDir(), "nonexistent-on-host-b")
	_, err = st.UpdateTask(ctx, savedTask.ID, func(cur *domain.Task) (bool, error) {
		cur.Release.Repos[0].Dir = missingDir
		cur.Release.Repos[0].RepoCanonicalID = expectedCID
		cur.Release.Repos[0].Commit = headB
		return true, nil
	})
	if err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}

	center, err := sched.ListReleaseCenter(ctx, true)
	if err != nil {
		t.Fatalf("ListReleaseCenter: %v", err)
	}
	var found *domain.ReleaseItemView
	for i := range center.Pending {
		if center.Pending[i].TaskID == savedTask.ID {
			found = &center.Pending[i]
			break
		}
	}
	if found == nil || len(found.Release.Repos) != 1 {
		t.Fatalf("expected task %s in ReleaseCenter pending list", savedTask.ID)
	}
	gotRepo := found.Release.Repos[0]
	if filepath.Clean(gotRepo.Dir) != filepath.Clean(repoDirB) {
		t.Fatalf("expected ListReleaseCenter to map Dir to %q, got %q", repoDirB, gotRepo.Dir)
	}
	if gotRepo.CurrentHead == "" {
		t.Fatalf("expected live git HEAD probed from mapped repo %q, got empty", repoDirB)
	}
	if strings.Contains(gotRepo.DriftWarning, "不存在") {
		t.Fatalf("unexpected missing-dir DriftWarning when canonical repo mapped: %q", gotRepo.DriftWarning)
	}

	// 4. resolveCollabRepoDir prioritizes canonical mapping before repo-name fallback.
	resolvedDir, _ := resolveCollabRepoDir(
		domain.ReleaseRepoEntry{Name: "other-name", Dir: missingDir, RepoCanonicalID: expectedCID},
		"",
		nil,
		map[string]string{strings.ToLower(expectedCID): repoDirB},
	)
	if filepath.Clean(resolvedDir) != filepath.Clean(repoDirB) {
		t.Fatalf("resolveCollabRepoDir canonical mapping failed: got %q want %q", resolvedDir, repoDirB)
	}
}

func TestWave2_QualityLessonsSoftDeletePreventsResurrection(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := newMultiHostTestScheduler(t, newMockSyncCoord("host-A", "PC-A"))

	l1, err := sched.SaveQualityLesson(ctx, domain.QualityLesson{
		Project: "订单中心",
		Title:   "禁止跳过幂等校验",
		Rule:    "所有支付回调必须校验幂等键",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("SaveQualityLesson l1: %v", err)
	}
	l2, err := sched.SaveQualityLesson(ctx, domain.QualityLesson{
		Project: "订单中心",
		Title:   "补充边界单测",
		Rule:    "空指针与超时场景必须写单元测试",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("SaveQualityLesson l2: %v", err)
	}

	if err := sched.DeleteQualityLesson(ctx, l1.ID); err != nil {
		t.Fatalf("DeleteQualityLesson: %v", err)
	}

	active, err := sched.ListQualityLessons(ctx)
	if err != nil {
		t.Fatalf("ListQualityLessons: %v", err)
	}
	if len(active) != 1 || active[0].ID != l2.ID {
		t.Fatalf("expected only l2 active after soft delete, got %+v", active)
	}

	// Prompt injection matching must filter out soft-deleted lesson.
	matched := sched.MatchingLessonsForTask(ctx, domain.Task{
		SourceProject: "订单中心",
		Title:         "支付回调幂等优化",
	})
	for _, m := range matched {
		if m.ID == l1.ID {
			t.Fatalf("soft-deleted lesson %s leaked into MatchingLessonsForTask", l1.ID)
		}
	}

	// QualityRadar stats must also exclude soft-deleted lesson.
	radar, err := sched.GetQualityRadar(ctx, 30)
	if err != nil {
		t.Fatalf("GetQualityRadar: %v", err)
	}
	if len(radar.Lessons) != 1 || radar.Lessons[0].ID != l2.ID {
		t.Fatalf("expected QualityRadar to exclude soft-deleted lesson, got %+v", radar.Lessons)
	}

	// Raw KV must retain l1 as a soft-delete tombstone (DeletedAt != nil), even after saving another lesson.
	if _, err := sched.SaveQualityLesson(ctx, domain.QualityLesson{
		Project: "订单中心",
		Title:   "第三条经验",
		Rule:    "日志脱敏",
		Enabled: true,
	}); err != nil {
		t.Fatalf("SaveQualityLesson l3: %v", err)
	}
	raw, _ := st.GetKV(ctx, qrLessonsKVKey)
	var rawList []domain.QualityLesson
	if err := json.Unmarshal([]byte(raw), &rawList); err != nil {
		t.Fatalf("unmarshal quality_lessons_v1: %v", err)
	}
	foundDeleted := false
	for _, l := range rawList {
		if l.ID == l1.ID && l.DeletedAt != nil {
			foundDeleted = true
		}
	}
	if !foundDeleted {
		t.Fatalf("expected soft-delete tombstone for %s preserved in KV, got %+v", l1.ID, rawList)
	}
}

func TestWave2_TaskSchedulesWakeLeaseMarkPendingAndRepoMapping(t *testing.T) {
	ctx := context.Background()
	coordB := newMockSyncCoord("host-B", "Laptop-B")
	sched, st, _ := newMultiHostTestScheduler(t, coordB)
	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.DNDEnabled = false
		return nil
	})
	notif := sched.notifier.(*mockNotifier)

	// 1. MarkPendingTaskSchedules wakes up idle fast-path flag.
	sched.hasPendingTaskSchedules.Store(false)
	sched.MarkPendingTaskSchedules()
	if !sched.hasPendingTaskSchedules.Load() {
		t.Fatalf("expected MarkPendingTaskSchedules to set hasPendingTaskSchedules=true")
	}

	// 2. ShelvedUntil auto-wake acquires wake-scoped wake:<taskSyncKey>:<wakeUnix> lease and lets it expire naturally (no immediate release).
	now := time.Now().UTC()
	pastWake := now.Add(-1 * time.Minute)
	shelvedTask := domain.Task{
		ID:           "tsk_wake_1",
		ExternalID:   "REQ-501",
		SyncKey:      "yunxiao:org1:REQ-501",
		Source:       domain.SourceYunxiao,
		Title:        "定时唤醒任务",
		Status:       domain.StatusShelved,
		ShelvedFrom:  domain.StatusInbox,
		ShelvedUntil: &pastWake,
		CreatedAt:    now.Add(-time.Hour),
		UpdatedAt:    now.Add(-time.Hour),
	}
	if err := st.SaveTask(ctx, shelvedTask); err != nil {
		t.Fatalf("SaveTask shelvedTask: %v", err)
	}

	wakeLeaseKey := fmt.Sprintf("wake:%s:%d", shelvedTask.SyncKey, pastWake.UTC().Unix())
	coordB.HoldRemoteLease(wakeLeaseKey, "host-A")
	sched.MarkPendingTaskSchedules()
	sched.tickTaskSchedules(ctx, now)

	stillShelved, _ := st.GetTask(ctx, shelvedTask.ID)
	if stillShelved == nil || stillShelved.Status != domain.StatusShelved {
		t.Fatalf("task must remain shelved when remote host holds %s, got %+v", wakeLeaseKey, stillShelved)
	}

	// Release remote lease -> Host B wins wake-scoped lease, unshelves task, and retains lease until natural TTL expiry.
	coordB.ClearLease(wakeLeaseKey)
	sched.MarkPendingTaskSchedules()
	sched.tickTaskSchedules(ctx, now)

	woken, _ := st.GetTask(ctx, shelvedTask.ID)
	if woken == nil || woken.Status != domain.StatusInbox {
		t.Fatalf("expected shelved task woken to inbox, got %+v", woken)
	}
	coordB.mu.Lock()
	acquiredWake := false
	releasedWake := false
	for _, k := range coordB.acquiredLog {
		if k == wakeLeaseKey {
			acquiredWake = true
		}
	}
	for _, k := range coordB.releasedLog {
		if k == wakeLeaseKey {
			releasedWake = true
		}
	}
	coordB.mu.Unlock()
	if !acquiredWake || releasedWake {
		t.Fatalf("expected %s acquired=true and released=false (natural TTL expiry), got acquired=%v released=%v", wakeLeaseKey, acquiredWake, releasedWake)
	}
	notif.mu.Lock()
	wakeNotifs := len(notif.notifs)
	notif.mu.Unlock()
	if wakeNotifs == 0 {
		t.Fatalf("expected wake notification after winning wake lease")
	}

	// 3. ScheduleDispatch populates RepoCanonicalID, and tickTaskSchedules maps it back via local_repo_mappings.
	const originURL = "https://codeup.example.com/team/billing-svc.git"
	expectedCID := synclib.CanonicalRepoID(originURL)
	repoA := filepath.Join(t.TempDir(), "hostA-billing")
	initWave2TestGitRepo(t, repoA, originURL)
	repoB := filepath.Join(t.TempDir(), "hostB-billing")
	initWave2TestGitRepo(t, repoB, originURL)

	schedTask := domain.Task{
		ID:         "tsk_sched_repo",
		ExternalID: "tsk_sched_repo",
		Source:     domain.SourceLocal,
		Title:      "预约开工跨机映射",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	_ = st.SaveTask(ctx, schedTask)

	futureRun := now.Add(5 * time.Minute)
	updated, err := sched.ScheduleDispatch(ctx, schedTask.ID, futureRun, domain.DispatchRequest{
		StationID:  domain.StationClaude,
		RepoPath:   repoA,
		IsCodeTask: true,
	})
	if err != nil || updated == nil || updated.ScheduledDispatch == nil {
		t.Fatalf("ScheduleDispatch: %v", err)
	}
	if updated.ScheduledDispatch.RepoCanonicalID != expectedCID {
		t.Fatalf("expected ScheduledDispatch.RepoCanonicalID=%q, got %q", expectedCID, updated.ScheduledDispatch.RepoCanonicalID)
	}

	// Simulate Host B receiving the scheduled dispatch with Host A's nonexistent path + RepoCanonicalID.
	if err := st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: expectedCID,
		RepoName:        "billing-svc",
		LocalPath:       repoB,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}
	dueTime := now.Add(-10 * time.Second)
	_, err = st.UpdateTask(ctx, schedTask.ID, func(cur *domain.Task) (bool, error) {
		cur.ScheduledDispatchAt = &dueTime
		cur.ScheduledDispatch.RepoPath = filepath.Join(t.TempDir(), "missing-hostA-billing")
		cur.ScheduledDispatch.TargetHostID = "host-B"
		cur.TargetHostID = "host-B"
		return true, nil
	})
	if err != nil {
		t.Fatalf("UpdateTask due schedule: %v", err)
	}

	sched.MarkPendingTaskSchedules()
	sched.tickTaskSchedules(ctx, now)

	fired, _ := st.GetTask(ctx, schedTask.ID)
	if fired == nil {
		t.Fatalf("GetTask after scheduled dispatch returned nil")
	}
	if fired.LastError != "" {
		t.Fatalf("expected scheduled dispatch to succeed via local_repo_mappings, got LastError=%q", fired.LastError)
	}
	if filepath.Clean(fired.RepoPath) != filepath.Clean(repoB) {
		t.Fatalf("expected fired task RepoPath mapped to %q, got %q", repoB, fired.RepoPath)
	}
}

func TestWave2_AttachmentHydrationAndChatBlobLeaseRepoMapping(t *testing.T) {
	ctx := context.Background()
	coordB := newMockSyncCoord("host-B", "Laptop-B")
	sched, st, _ := newMultiHostTestScheduler(t, coordB)

	// 1. Task Attachment on-demand hydration via SetAttachmentHydrator + EnsureAttachmentAvailable + PrepareWorkspace.
	attPlain := []byte("spec document content from host A")
	attSum := sha256.Sum256(attPlain)
	attSHA := hex.EncodeToString(attSum[:])

	var hydratorCalls atomic.Int32
	sched.SetAttachmentHydrator(func(_ context.Context, att domain.Attachment, destPath string) (string, error) {
		hydratorCalls.Add(1)
		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(destPath, attPlain, 0o444); err != nil {
			return "", err
		}
		return destPath, nil
	})

	now := time.Now().UTC()
	task1 := domain.Task{
		ID:         "tsk_att_1",
		ExternalID: "tsk_att_1",
		Source:     domain.SourceLocal,
		Title:      "附件按需拉取测试",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	_ = st.SaveTask(ctx, task1)
	remoteAtt := domain.Attachment{
		ID:         "att_remote_1",
		TaskID:     task1.ID,
		Name:       "design.txt",
		StoredPath: "", // Missing on Host B until hydrated
		SizeBytes:  int64(len(attPlain)),
		MimeType:   "text/plain",
		BlobSHA256: attSHA,
		CreatedAt:  now,
	}
	if err := st.SaveAttachment(ctx, remoteAtt); err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}

	localPath, err := sched.EnsureAttachmentAvailable(ctx, remoteAtt)
	if err != nil {
		t.Fatalf("EnsureAttachmentAvailable: %v", err)
	}
	gotBytes, err := os.ReadFile(localPath)
	if err != nil || string(gotBytes) != string(attPlain) {
		t.Fatalf("hydrated file mismatch: err=%v got=%q", err, string(gotBytes))
	}
	if !strings.HasPrefix(filepath.Clean(localPath), filepath.Clean(sched.workspace.AttachDir(task1.ID))) {
		t.Fatalf("expected hydrated attachment under AttachDir, got %q", localPath)
	}
	attsAfter, _ := st.ListAttachments(ctx, task1.ID)
	if len(attsAfter) != 1 || filepath.Clean(attsAfter[0].StoredPath) != filepath.Clean(localPath) {
		t.Fatalf("expected SQLite stored_path updated after hydration, got %+v", attsAfter)
	}

	// Verify PrepareWorkspace automatically hydrates remote attachments into AttachDir.
	task2 := domain.Task{
		ID:         "tsk_att_ws",
		ExternalID: "tsk_att_ws",
		Source:     domain.SourceLocal,
		Title:      "工作区自动拉取附件",
		Status:     domain.StatusQueued,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	_ = st.SaveTask(ctx, task2)
	remoteAtt2 := domain.Attachment{
		ID:         "att_remote_2",
		TaskID:     task2.ID,
		Name:       "prd.txt",
		StoredPath: filepath.Join(t.TempDir(), "nonexistent-hostA-prd.txt"),
		SizeBytes:  int64(len(attPlain)),
		MimeType:   "text/plain",
		BlobSHA256: attSHA,
		CreatedAt:  now,
	}
	_ = st.SaveAttachment(ctx, remoteAtt2)

	if _, _, err := sched.workspace.PrepareWorkspace(ctx, task2.ID, "", false); err != nil {
		t.Fatalf("PrepareWorkspace: %v", err)
	}
	wsAtts, _ := st.ListAttachments(ctx, task2.ID)
	if len(wsAtts) != 1 || wsAtts[0].StoredPath == "" {
		t.Fatalf("expected PrepareWorkspace to hydrate attachment, got %+v", wsAtts)
	}
	if b, rErr := os.ReadFile(wsAtts[0].StoredPath); rErr != nil || string(b) != string(attPlain) {
		t.Fatalf("expected hydrated workspace attachment readable, err=%v", rErr)
	}
	if hydratorCalls.Load() < 2 {
		t.Fatalf("expected hydrator invoked for both attachments, got %d", hydratorCalls.Load())
	}

	// 2. ChatSession RepoCanonicalID fill & local_repo_mappings resolution.
	const chatOrigin = "https://codeup.example.com/team/chat-repo.git"
	chatCID := synclib.CanonicalRepoID(chatOrigin)
	chatRepoA := filepath.Join(t.TempDir(), "chat-repo-A")
	initWave2TestGitRepo(t, chatRepoA, chatOrigin)
	chatRepoB := filepath.Join(t.TempDir(), "chat-repo-B")
	initWave2TestGitRepo(t, chatRepoB, chatOrigin)

	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		cur.Repos = append(cur.Repos, domain.RepoEntry{Name: "chat-repo", Path: chatRepoA})
		return nil
	})

	sess, err := sched.CreateChatSession(ctx, "多端聊天测试", chatRepoA, domain.StationCloudAI, nil)
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}
	if sess.RepoCanonicalID != chatCID {
		t.Fatalf("expected ChatSession.RepoCanonicalID=%q, got %q", chatCID, sess.RepoCanonicalID)
	}

	// Simulate synced session on Host B with missing Host A path + RepoCanonicalID.
	if err := st.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
		RepoCanonicalID: chatCID,
		RepoName:        "chat-repo",
		LocalPath:       chatRepoB,
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping chat: %v", err)
	}
	sess.RepoPath = filepath.Join(t.TempDir(), "missing-hostA-chat-repo")
	_ = st.SaveChatSession(ctx, sess)

	detail, err := sched.GetChatSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetChatSession: %v", err)
	}
	if filepath.Clean(detail.Session.RepoPath) != filepath.Clean(chatRepoB) {
		t.Fatalf("expected GetChatSession RepoPath mapped to %q, got %q", chatRepoB, detail.Session.RepoPath)
	}

	// 3. Chat attachment BlobSHA256 upload & on-demand download hydration via SetBlobTransfer.
	var (
		blobMu     sync.Mutex
		blobs      = map[string][]byte{}
		uploadDone = make(chan string, 4)
		dlCount    atomic.Int32
	)
	sched.SetBlobTransfer(
		func(_ context.Context, sha256Hex string, plain []byte) error {
			blobMu.Lock()
			blobs[sha256Hex] = append([]byte(nil), plain...)
			blobMu.Unlock()
			select {
			case uploadDone <- sha256Hex:
			default:
			}
			return nil
		},
		func(_ context.Context, sha256Hex string) ([]byte, error) {
			dlCount.Add(1)
			blobMu.Lock()
			b := append([]byte(nil), blobs[sha256Hex]...)
			blobMu.Unlock()
			return b, nil
		},
	)

	// 4. Concurrent chat lease chat:<sessionSyncKey> blocks Host B when Host A holds lease.
	chatLeaseKey := "chat:" + store.ComputeChatSessionSyncKey(sess)
	coordB.HoldRemoteLease(chatLeaseKey, "host-A")
	if _, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID,
		Content:   "并发冲突消息",
	}); err == nil {
		t.Fatalf("expected SendChatMessage rejected while host-A holds %s", chatLeaseKey)
	}
	if msgs, _ := st.ListChatMessages(ctx, sess.ID, 10); len(msgs) != 0 {
		t.Fatalf("expected zero messages persisted when lease rejected, got %d", len(msgs))
	}

	// Clear remote lease -> Host B sends message with image attachment.
	coordB.ClearLease(chatLeaseKey)
	imgBytes := []byte("\x89PNG\r\n\x1a\nfake-png-bytes-for-wave2")
	imgSum := sha256.Sum256(imgBytes)
	imgSHA := hex.EncodeToString(imgSum[:])

	sendRes, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID,
		Content:   "帮我看看这张图",
		Attachments: []domain.AttachmentInput{
			{
				Name:       "shot.png",
				MimeType:   "image/png",
				DataBase64: base64.StdEncoding.EncodeToString(imgBytes),
			},
		},
	})
	if err != nil {
		t.Fatalf("SendChatMessage: %v", err)
	}
	returnedSess := sendRes["session"].(domain.ChatSession)
	if returnedSess.ActiveHostID != "host-B" {
		t.Fatalf("expected ActiveHostID=host-B during active turn, got %q", returnedSess.ActiveHostID)
	}
	userMsg := sendRes["userMessage"].(domain.ChatMessage)
	if len(userMsg.Attachments) != 1 || userMsg.Attachments[0].BlobSHA256 != imgSHA {
		t.Fatalf("expected chat attachment BlobSHA256=%q, got %+v", imgSHA, userMsg.Attachments)
	}

	// Wait for async blob upload.
	select {
	case gotSHA := <-uploadDone:
		if gotSHA != imgSHA {
			t.Fatalf("uploaded sha mismatch: got %q want %q", gotSHA, imgSHA)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for async chat attachment blob upload")
	}

	// Stop/wait for chat turn to finish and verify lease release + ActiveHostID cleared.
	sched.StopChatTurn(sess.ID)
	deadline := time.Now().Add(3 * time.Second)
	leaseReleased := false
	for time.Now().Before(deadline) {
		coordB.mu.Lock()
		for _, k := range coordB.releasedLog {
			if k == chatLeaseKey {
				leaseReleased = true
			}
		}
		coordB.mu.Unlock()
		freshS, _ := st.GetChatSession(ctx, sess.ID)
		if leaseReleased && freshS != nil && freshS.ActiveHostID == "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !leaseReleased {
		t.Fatalf("expected %s lease released after chat turn finished/stopped", chatLeaseKey)
	}
	if freshS, _ := st.GetChatSession(ctx, sess.ID); freshS == nil || freshS.ActiveHostID != "" {
		t.Fatalf("expected ActiveHostID cleared after turn end, got %+v", freshS)
	}

	// Delete local chat attachment file to simulate another device viewing/re-sending the synced message.
	origAttPath := userMsg.Attachments[0].Path
	if err := os.Remove(origAttPath); err != nil {
		t.Fatalf("remove local chat attachment: %v", err)
	}
	if _, err := os.Stat(origAttPath); !os.IsNotExist(err) {
		t.Fatalf("expected local chat attachment deleted")
	}

	// GetChatSession must hydrate the missing attachment on-demand via blobDownloadFn!
	detailAfter, err := sched.GetChatSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetChatSession after delete: %v", err)
	}
	var hydratedPath string
	for _, m := range detailAfter.Messages {
		if m.ID == userMsg.ID && len(m.Attachments) == 1 {
			hydratedPath = m.Attachments[0].Path
			break
		}
	}
	if hydratedPath == "" {
		t.Fatalf("expected GetChatSession to hydrate missing chat attachment path")
	}
	restoredBytes, err := os.ReadFile(hydratedPath)
	if err != nil || string(restoredBytes) != string(imgBytes) {
		t.Fatalf("hydrated chat attachment content mismatch: err=%v", err)
	}
	if dlCount.Load() == 0 {
		t.Fatalf("expected blobDownloadFn invoked for missing chat attachment")
	}

	// Delete hydrated file again and verify buildChatTurnPrompt hydrates on re-send too!
	_ = os.Remove(hydratedPath)
	prevDL := dlCount.Load()
	_, imgPaths, _ := sched.buildChatTurnPrompt(ctx, detailAfter.Session, detailAfter.Messages, domain.ChatMessage{
		ID:        "cmsg_resend",
		SessionID: sess.ID,
		Role:      "user",
		Content:   "再次分析",
		Attachments: []domain.ChatAttachment{
			{
				ID:         userMsg.Attachments[0].ID,
				Name:       "shot.png",
				MimeType:   "image/png",
				Path:       "",
				IsImage:    true,
				BlobSHA256: imgSHA,
			},
		},
	})
	if len(imgPaths) != 1 || dlCount.Load() <= prevDL {
		t.Fatalf("expected buildChatTurnPrompt to hydrate missing attachment, imgPaths=%v dlCount=%d", imgPaths, dlCount.Load())
	}
}
