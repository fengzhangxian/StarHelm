package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"starhelm/internal/domain"
	synclib "starhelm/internal/sync"
)

func TestWave3_RecoverBuildQuitAndPrepareQuitSkipOtherHost(t *testing.T) {
	ctx := context.Background()
	coordB := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coordB)

	now := time.Now().UTC()
	taskA := domain.Task{
		ID:            "tsk_remote_A",
		SyncKey:       "local:remote-A",
		Source:        domain.SourceLocal,
		Title:         "Running on Host A",
		Status:        domain.StatusRunning,
		Phase:         "执行中",
		OwnerHostID:   "host-A",
		OwnerHostName: "Home-PC",
		Detachable:    false,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	taskB := domain.Task{
		ID:            "tsk_local_B",
		SyncKey:       "local:local-B",
		Source:        domain.SourceLocal,
		Title:         "Running on Host B",
		Status:        domain.StatusRunning,
		Phase:         "执行中",
		OwnerHostID:   "host-B",
		OwnerHostName: "Office-PC",
		Detachable:    false,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.SaveTask(ctx, taskA); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}
	if err := st.SaveTask(ctx, taskB); err != nil {
		t.Fatalf("SaveTask B: %v", err)
	}

	// 1. BuildQuitPlan MUST ignore Host A's active task and only count Host B's task.
	plan := sched.BuildQuitPlan(ctx)
	if plan.ActiveCount != 1 || len(plan.BlockingTasks) != 1 || plan.BlockingTasks[0].ID != taskB.ID {
		t.Fatalf("expected BuildQuitPlan to only include host-B task, got %+v", plan)
	}

	// 2. RecoverOnStartup MUST NOT touch Host A's running task while recovering Host B's task.
	sched.RecoverOnStartup(ctx)
	gotA, _ := st.GetTask(ctx, taskA.ID)
	gotB, _ := st.GetTask(ctx, taskB.ID)
	if gotA == nil || gotA.Status != domain.StatusRunning {
		t.Fatalf("RecoverOnStartup clobbered Host A task! got %+v", gotA)
	}
	if gotB == nil || gotB.Status != domain.StatusFailed {
		t.Fatalf("expected Host B non-detachable task to recover as failed, got %+v", gotB)
	}

	// 3. PrepareQuit(keepDetachable=false) MUST NOT cancel Host A's active task.
	_, _ = st.UpdateTask(ctx, taskB.ID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusRunning
		return true, nil
	})
	sched.PrepareQuit(ctx, false)
	gotA2, _ := st.GetTask(ctx, taskA.ID)
	gotB2, _ := st.GetTask(ctx, taskB.ID)
	if gotA2 == nil || gotA2.Status != domain.StatusRunning {
		t.Fatalf("PrepareQuit clobbered Host A task! got %+v", gotA2)
	}
	if gotB2 == nil || gotB2.Status != domain.StatusCancelled {
		t.Fatalf("expected Host B task cancelled on PrepareQuit, got %+v", gotB2)
	}
}

func TestWave3_ScheduledDispatchLeaseAndIdempotencyNoPollution(t *testing.T) {
	ctx := context.Background()
	coordB := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coordB)

	dueAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	task := domain.Task{
		ID:                  "tsk_sched_race",
		SyncKey:             "local:sched-race-1",
		Source:              domain.SourceLocal,
		Title:               "Scheduled Task",
		Status:              domain.StatusInbox,
		Phase:               "已预约开工",
		ScheduledDispatchAt: &dueAt,
		ScheduledDispatch: &domain.DispatchRequest{
			TaskIDs:   []string{"tsk_sched_race"},
			StationID: domain.StationClaude,
			Strategy:  "single",
		},
		CreatedAt: dueAt.Add(-time.Hour),
		UpdatedAt: dueAt.Add(-time.Hour),
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Another host holds the sched_dispatch short lease -> skip silently, zero LastError pollution!
	coordB.HoldRemoteLease("sched_dispatch:local:sched-race-1", "host-A")
	sched.MarkPendingTaskSchedules()
	sched.tickTaskSchedules(ctx, time.Now().UTC())
	afterBusy, _ := st.GetTask(ctx, task.ID)
	if afterBusy == nil || afterBusy.LastError != "" || afterBusy.ScheduledDispatchAt == nil {
		t.Fatalf("expected silent skip while lease held by host-A, got %+v", afterBusy)
	}

	// 2. Lease released, but writeback_ledger already records this scheduledAtUTC -> clear silently without dispatch!
	coordB.ClearLease("sched_dispatch:local:sched-race-1")
	wbKey := "sched_dispatch:local:sched-race-1:" + dueAt.UTC().Format(time.RFC3339)
	if err := st.RecordWritebackSuccess(ctx, wbKey, task.ID, task.Source, task.ExternalID, dueAt.UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("RecordWritebackSuccess: %v", err)
	}
	sched.MarkPendingTaskSchedules()
	sched.tickTaskSchedules(ctx, time.Now().UTC())
	afterLedger, _ := st.GetTask(ctx, task.ID)
	if afterLedger == nil || afterLedger.LastError != "" || afterLedger.ScheduledDispatchAt != nil || afterLedger.Status != domain.StatusInbox {
		t.Fatalf("expected ledger hit to clear schedule silently without failure/dispatch, got %+v", afterLedger)
	}
}

func TestWave3_ReleaseArchiveAndDingTalkVoiceSoftDeleteAndCacheInvalidation(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-A", "Dev-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coord)

	// 1. ReleaseVersionArchive soft delete preserves DeletedAt tombstone in KV and hides from loader.
	if _, err := sched.SaveReleaseVersionArchive(ctx, domain.SaveReleaseVersionArchiveRequest{
		Version:    "v1.5.0",
		Conclusion: "线上发布验证通过",
		Repos:      []string{"order-svc"},
	}); err != nil {
		t.Fatalf("SaveReleaseVersionArchive: %v", err)
	}
	if list := sched.loadReleaseVersionArchives(ctx); len(list) != 1 {
		t.Fatalf("expected 1 active archive, got %d", len(list))
	}
	if err := sched.DeleteReleaseVersionArchive(ctx, "v1.5.0"); err != nil {
		t.Fatalf("DeleteReleaseVersionArchive: %v", err)
	}
	if list := sched.loadReleaseVersionArchives(ctx); len(list) != 0 {
		t.Fatalf("expected soft-deleted archive hidden from loader, got %+v", list)
	}
	rawArch, _ := st.GetKV(ctx, releaseVersionArchivesKVKey)
	var allArch []domain.ReleaseVersionArchive
	if err := json.Unmarshal([]byte(rawArch), &allArch); err != nil || len(allArch) != 1 || allArch[0].DeletedAt == nil {
		t.Fatalf("expected tombstone with DeletedAt != nil persisted in KV, got %+v (err=%v)", allArch, err)
	}

	// 2. DingTalkVoiceSample soft delete in MarkDingTalkVoiceExcluded & ClearDingTalkVoiceProfile + cache invalidation.
	sched.RecordDingTalkVoiceSample(ctx, domain.DingTalkVoiceSample{
		ID: "vs_1", Text: "好的收到，我这边马上排查一下然后同步你结果", ConvType: "group", SentAt: time.Now().UTC(),
	})
	sched.RecordDingTalkVoiceSample(ctx, domain.DingTalkVoiceSample{
		ID: "vs_2", Text: "已经发测试环境了，麻烦帮我看下接口返回是否符合预期", ConvType: "dm", SentAt: time.Now().UTC(),
	})
	if prof := sched.GetDingTalkVoiceProfile(ctx); prof.SampleCount != 2 {
		t.Fatalf("expected 2 active voice samples, got %d", prof.SampleCount)
	}
	sched.MarkDingTalkVoiceExcluded(ctx, "vs_1", "好的收到，我这边马上排查一下然后同步你结果")
	if prof := sched.GetDingTalkVoiceProfile(ctx); prof.SampleCount != 1 {
		t.Fatalf("expected 1 active voice sample after exclude, got %d", prof.SampleCount)
	}
	if _, err := sched.ClearDingTalkVoiceProfile(ctx); err != nil {
		t.Fatalf("ClearDingTalkVoiceProfile: %v", err)
	}
	if prof := sched.GetDingTalkVoiceProfile(ctx); prof.SampleCount != 0 {
		t.Fatalf("expected 0 active voice samples after clear, got %d", prof.SampleCount)
	}
	rawVoice, _ := st.GetKV(ctx, kvDingTalkVoiceSamples)
	var storedSamples []domain.DingTalkVoiceSample
	if err := json.Unmarshal([]byte(rawVoice), &storedSamples); err != nil || len(storedSamples) != 2 {
		t.Fatalf("expected 2 tombstoned samples retained in KV, got %+v (err=%v)", storedSamples, err)
	}
	for _, sm := range storedSamples {
		if sm.DeletedAt == nil {
			t.Fatalf("expected DeletedAt != nil on cleared voice sample %+v", sm)
		}
	}
	// Simulate remote sync writing a new active sample directly to KV, then InvalidateDingTalkVoiceCache().
	storedSamples = append(storedSamples, domain.DingTalkVoiceSample{
		ID: "vs_remote", Text: "已上线验证通过，辛苦同步下业务方确认下页面数据", ConvType: "group", SentAt: time.Now().UTC(),
	})
	b, _ := json.Marshal(storedSamples)
	_ = st.SetKV(ctx, kvDingTalkVoiceSamples, string(b))
	sched.InvalidateDingTalkVoiceCache()
	if snap := sched.getVoiceSamplesSnapshot(ctx); len(snap) != 1 || snap[0].ID != "vs_remote" {
		t.Fatalf("expected InvalidateDingTalkVoiceCache to reload active remote sample and filter tombstones, got %+v", snap)
	}
}

func TestWave3_ResetTaskToInboxClearsOwnershipAndAutoArchiveRespectsLease(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coord)

	oldTime := time.Now().UTC().Add(-40 * 24 * time.Hour)
	_ = st.SaveTask(ctx, domain.Task{
		ID:            "tsk_reset_owner",
		Source:        domain.SourceLocal,
		Title:         "Owned Task",
		Status:        domain.StatusReview,
		OwnerHostID:   "host-A",
		OwnerHostName: "Home-PC",
		TargetHostID:  "host-A",
		CreatedAt:     oldTime,
		UpdatedAt:     oldTime,
	})
	if err := sched.ResetTaskToInbox(ctx, "tsk_reset_owner"); err != nil {
		t.Fatalf("ResetTaskToInbox: %v", err)
	}
	resetTk, _ := st.GetTask(ctx, "tsk_reset_owner")
	if resetTk == nil || resetTk.Status != domain.StatusInbox || resetTk.OwnerHostID != "" || resetTk.OwnerHostName != "" || resetTk.TargetHostID != "" {
		t.Fatalf("expected ResetTaskToInbox to clear ownership fields, got %+v", resetTk)
	}

	// AutoArchiveStaleHistory respects worker:auto_archive lease.
	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		s.AutoArchiveDays = 7
		return nil
	})
	doneAt := oldTime
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "tsk_stale_done",
		Source:      domain.SourceLocal,
		Title:       "Old Done Task",
		Status:      domain.StatusDone,
		CompletedAt: &doneAt,
		CreatedAt:   oldTime,
		UpdatedAt:   oldTime,
	})
	coord.HoldRemoteLease("worker:auto_archive", "host-A")
	if archived := sched.AutoArchiveStaleHistory(ctx, time.Now().UTC()); archived != 0 {
		t.Fatalf("expected 0 archived while worker:auto_archive held by host-A, got %d", archived)
	}
	coord.ClearLease("worker:auto_archive")
	if archived := sched.AutoArchiveStaleHistory(ctx, time.Now().UTC()); archived != 1 {
		t.Fatalf("expected 1 archived after lease freed, got %d", archived)
	}
}

func TestWave3_RemoteConflictDetectionAndSplitJobPathSanitization(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coord)

	// 1. DetectWorkspaceConflicts matches remote running task with RepoPath == "" via RepoLabel / BranchName / Files.
	now := time.Now().UTC()
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "tsk_remote_run",
		Source:      domain.SourceLocal,
		Title:       "Remote Order Fix",
		Status:      domain.StatusRunning,
		OwnerHostID: "host-A",
		RepoPath:    "",
		RepoLabel:   "order-svc",
		BranchName:  "feat/order-pay",
		Files:       []domain.FileChange{{Path: "internal/order/pay.go"}},
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID:         "tsk_local_target",
		Source:     domain.SourceLocal,
		Title:      "Local Order Task",
		Status:     domain.StatusInbox,
		RepoPath:   filepath.Join(t.TempDir(), "order-svc"),
		RepoLabel:  "order-svc",
		BranchName: "feat/order-pay",
		Files:      []domain.FileChange{{Path: "internal/order/pay.go"}},
		CreatedAt:  now,
		UpdatedAt:  now,
	})
	warnings, err := sched.DetectWorkspaceConflicts(ctx, "tsk_local_target", "", "")
	if err != nil {
		t.Fatalf("DetectWorkspaceConflicts: %v", err)
	}
	if len(warnings) == 0 || warnings[0].OtherTaskID != "tsk_remote_run" || warnings[0].Severity != "high" {
		t.Fatalf("expected high-severity conflict warning against remote task with empty RepoPath, got %+v", warnings)
	}

	// 2. splitJobManager.ReloadFromStore strips non-existent foreign paths while keeping valid local paths.
	localRepoDir := t.TempDir()
	localFile := filepath.Join(localRepoDir, "spec.md")
	if err := os.WriteFile(localFile, []byte("# spec"), 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	foreignDir := filepath.Join(t.TempDir(), "nonexistent-host-a-repo")
	foreignFile := filepath.Join(foreignDir, "foreign.png")
	_ = st.SaveTask(ctx, domain.Task{
		ID: "tsk_split_clean", SyncKey: "local:split-clean-1", Source: domain.SourceLocal,
		Title: "Split Clean", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	})
	jobsPayload, _ := json.Marshal([]domain.SplitJob{{
		TaskID:      "tsk_split_clean",
		TaskSyncKey: "local:split-clean-1",
		TaskTitle:   "Split Clean",
		Status:      domain.SplitJobReady,
		Options: domain.SplitProposalOptions{
			RepoPath:  foreignDir,
			RepoPaths: []string{foreignDir, localRepoDir},
			FilePaths: []string{foreignFile, localFile},
		},
		Files: []domain.SplitRefFile{
			{ID: "f1", Name: "foreign.png", StoredPath: foreignFile},
			{ID: "f2", Name: "spec.md", StoredPath: localFile},
		},
		UpdatedAt: now,
	}})
	_ = st.SetKV(ctx, splitJobsPersistKey, string(jobsPayload))
	sched.ReloadSplitJobsFromStore(ctx)
	reloaded, foundJob := sched.GetSplitJob("tsk_split_clean")
	if !foundJob {
		t.Fatalf("expected reloaded split job")
	}
	if reloaded.Options.RepoPath != "" {
		t.Fatalf("expected foreign RepoPath cleared, got %q", reloaded.Options.RepoPath)
	}
	if len(reloaded.Options.RepoPaths) != 1 || reloaded.Options.RepoPaths[0] != localRepoDir {
		t.Fatalf("expected only existing local RepoPaths retained, got %+v", reloaded.Options.RepoPaths)
	}
	if len(reloaded.Options.FilePaths) != 1 || reloaded.Options.FilePaths[0] != localFile {
		t.Fatalf("expected only existing local FilePaths retained, got %+v", reloaded.Options.FilePaths)
	}
	if reloaded.Files[0].StoredPath != "" || reloaded.Files[1].StoredPath != localFile {
		t.Fatalf("expected foreign StoredPath cleared and local preserved, got %+v", reloaded.Files)
	}

	// 3. resolveReleaseRepoDir maps foreign repo.Dir via local_repo_mappings and cfg.Repos fallback.
	mappedDir := filepath.Join(t.TempDir(), "order-svc")
	initWave2TestGitRepo(t, mappedDir, "https://codeup.example.com/team/order-svc.git")
	cid := synclib.CanonicalRepoID("https://codeup.example.com/team/order-svc.git")
	gotDir, ok := resolveReleaseRepoDir(
		domain.ReleaseRepoEntry{Name: "order-svc", Dir: foreignDir, RepoCanonicalID: cid},
		"",
		map[string]string{cid: mappedDir},
		nil,
	)
	if !ok || filepath.Clean(gotDir) != filepath.Clean(mappedDir) {
		t.Fatalf("expected canonical mapping %q, got %q (ok=%v)", mappedDir, gotDir, ok)
	}
	gotByName, okName := resolveReleaseRepoDir(
		domain.ReleaseRepoEntry{Name: "order-svc", Dir: foreignDir},
		"",
		nil,
		[]domain.RepoEntry{{Name: "order-svc", Path: mappedDir}},
	)
	if !okName || filepath.Clean(gotByName) != filepath.Clean(mappedDir) {
		t.Fatalf("expected cfg.Repos name fallback %q, got %q (ok=%v)", mappedDir, gotByName, okName)
	}
}
