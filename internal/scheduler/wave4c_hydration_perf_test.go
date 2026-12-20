package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func newWave4CTestScheduler(t *testing.T) (*Scheduler, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	return sched, st
}

func TestEnsureSourceMediaLocalHydratesFromBlobOffline(t *testing.T) {
	sched, st := newWave4CTestScheduler(t)
	ctx := context.Background()

	// Disable Dida365 feature & provide no DingTalk/Yunxiao credentials to prove offline blob hydration works standalone.
	cfg, _ := st.LoadSettings(ctx)
	cfg.Features = &domain.FeatureFlags{Dida365: false}
	_ = st.SaveSettings(ctx, cfg)

	imgBytes := []byte("\x89PNG\r\n\x1a\nfake-png-bytes-for-offline-hydration")
	imgSHA := sha256HexBytes(imgBytes)

	var mu sync.Mutex
	blobs := map[string][]byte{imgSHA: imgBytes}
	var downloadCalls atomic.Int32
	var uploadCalls atomic.Int32
	sched.SetBlobTransfer(
		func(_ context.Context, sha string, plain []byte) error {
			uploadCalls.Add(1)
			mu.Lock()
			blobs[sha] = append([]byte(nil), plain...)
			mu.Unlock()
			return nil
		},
		func(_ context.Context, sha string) ([]byte, error) {
			downloadCalls.Add(1)
			mu.Lock()
			b, ok := blobs[sha]
			mu.Unlock()
			if !ok {
				return nil, errors.New("blob not found")
			}
			return append([]byte(nil), b...), nil
		},
	)

	now := time.Now().UTC()
	task := domain.Task{
		ID:          "tsk_media_blob_1",
		Source:      domain.SourceDingTalkDida,
		ExternalID:  "dt_ext_media_1",
		Title:       "Cross-device screenshot task",
		Status:      domain.StatusInbox,
		SourceMedia: []domain.SourceMedia{{
			ID:         "dt_m_1",
			Name:       "issue.png",
			Kind:       "image",
			MimeType:   "image/png",
			Source:     "dingtalk",
			RemoteID:   "$media_offline_1",
			RemoteURL:  "dingtalk-media://$media_offline_1",
			LocalPath:  `Z:\nonexistent-pc-b-path\issue.png`,
			BlobSHA256: imgSHA,
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("upsert task: %v", err)
	}

	got, err := sched.EnsureSourceMediaLocal(ctx, task.ID, "dt_m_1")
	if err != nil {
		t.Fatalf("EnsureSourceMediaLocal failed: %v", err)
	}
	if downloadCalls.Load() != 1 {
		t.Fatalf("expected 1 blob download call, got %d", downloadCalls.Load())
	}
	diskBytes, err := os.ReadFile(got.LocalPath)
	if err != nil {
		t.Fatalf("read hydrated file %s: %v", got.LocalPath, err)
	}
	if !bytes.Equal(diskBytes, imgBytes) {
		t.Fatalf("hydrated bytes mismatch: got %q want %q", diskBytes, imgBytes)
	}
	// Second call must hit local disk without re-downloading.
	got2, err := sched.EnsureSourceMediaLocal(ctx, task.ID, "dt_m_1")
	if err != nil || got2.LocalPath != got.LocalPath {
		t.Fatalf("second EnsureSourceMediaLocal failed: err=%v path=%q", err, got2.LocalPath)
	}
	if downloadCalls.Load() != 1 {
		t.Fatalf("expected second call to reuse local cache (1 download total), got %d", downloadCalls.Load())
	}

	// Test SaveCachedSourceMediaBytes persists legacy peer bytes + triggers async blob upload.
	peerBytes := []byte("legacy-peer-image-payload-12345")
	peerSHA := sha256HexBytes(peerBytes)
	_, err = st.UpdateTaskQuiet(ctx, task.ID, func(cur *domain.Task) (bool, error) {
		cur.SourceMedia = append(cur.SourceMedia, domain.SourceMedia{
			ID:       "dt_m_legacy",
			Name:     "legacy.png",
			Kind:     "image",
			MimeType: "image/png",
			Source:   "dingtalk",
		})
		return true, nil
	})
	if err != nil {
		t.Fatalf("append legacy media: %v", err)
	}
	savedPath, err := sched.SaveCachedSourceMediaBytes(ctx, task.ID, "dt_m_legacy", "legacy.png", "image/png", peerBytes)
	if err != nil {
		t.Fatalf("SaveCachedSourceMediaBytes failed: %v", err)
	}
	gotPeerBytes, err := os.ReadFile(savedPath)
	if err != nil || !bytes.Equal(gotPeerBytes, peerBytes) {
		t.Fatalf("saved peer bytes mismatch: err=%v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tk, _ := st.GetTaskMeta(ctx, task.ID)
		if tk != nil && len(tk.SourceMedia) == 2 && tk.SourceMedia[1].BlobSHA256 == peerSHA {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	tk, _ := st.GetTaskMeta(ctx, task.ID)
	if tk == nil || len(tk.SourceMedia) != 2 || tk.SourceMedia[1].BlobSHA256 != peerSHA {
		t.Fatalf("expected async blob upload to persist BlobSHA256=%s, got %+v", peerSHA, tk)
	}
	if uploadCalls.Load() == 0 {
		t.Fatalf("expected blobUploadFn invoked for legacy cached bytes")
	}
}

func TestHydrateTaskScreenAndStepsFromBlobRoundTrip(t *testing.T) {
	sched, st := newWave4CTestScheduler(t)
	ctx := context.Background()

	var mu sync.Mutex
	blobs := map[string][]byte{}
	var downloadCalls atomic.Int32
	sched.SetBlobTransfer(
		func(_ context.Context, sha string, plain []byte) error {
			mu.Lock()
			blobs[sha] = append([]byte(nil), plain...)
			mu.Unlock()
			return nil
		},
		func(_ context.Context, sha string) ([]byte, error) {
			downloadCalls.Add(1)
			mu.Lock()
			b, ok := blobs[sha]
			mu.Unlock()
			if !ok {
				return nil, errors.New("not found")
			}
			return append([]byte(nil), b...), nil
		},
	)

	now := time.Now().UTC()
	srcTask := domain.Task{
		ID:        "tsk_host_a",
		Source:    domain.SourceLocal,
		Title:     "Host A task",
		Status:    domain.StatusReview,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveTask(ctx, srcTask); err != nil {
		t.Fatalf("upsert srcTask: %v", err)
	}
	wantScreen := "line 1: running tests...\nline 2: PASS all 42 tests\n"
	if err := st.SaveTaskScreen(ctx, srcTask.ID, wantScreen); err != nil {
		t.Fatalf("save screen: %v", err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := st.AppendStep(ctx, domain.StepEvent{
			TaskID:    srcTask.ID,
			RunID:     "run_a",
			Timestamp: fmt.Sprintf("10:00:0%d", i),
			Kind:      "CMD",
			Title:     fmt.Sprintf("step %d", i),
			CreatedAt: now.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("append step %d: %v", i, err)
		}
	}

	// Upload from Host A synchronously.
	sched.uploadTaskScreenAndStepsNow(ctx, srcTask.ID)

	updatedSrc, err := st.GetTaskMeta(ctx, srcTask.ID)
	if err != nil || updatedSrc == nil {
		t.Fatalf("get updatedSrc: %v", err)
	}
	if updatedSrc.ScreenBlobSHA256 == "" || updatedSrc.StepsBlobSHA256 == "" {
		t.Fatalf("expected both ScreenBlobSHA256 and StepsBlobSHA256 populated, got screen=%q steps=%q", updatedSrc.ScreenBlobSHA256, updatedSrc.StepsBlobSHA256)
	}

	// Simulate Host B receiving synced task metadata with empty local task_screens and task_steps.
	dstTask := domain.Task{
		ID:               "tsk_host_b",
		Source:           domain.SourceLocal,
		Title:            "Host B synced copy",
		Status:           domain.StatusReview,
		ScreenBlobSHA256: updatedSrc.ScreenBlobSHA256,
		StepsBlobSHA256:  updatedSrc.StepsBlobSHA256,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := st.SaveTask(ctx, dstTask); err != nil {
		t.Fatalf("upsert dstTask: %v", err)
	}

	// GetLiveOrStoredScreenReadOnly should hydrate screen on demand.
	gotScr, _ := sched.GetLiveOrStoredScreenReadOnly(ctx, dstTask.ID)
	if gotScr != wantScreen {
		t.Fatalf("hydrated screen mismatch: got %q want %q", gotScr, wantScreen)
	}

	// TaskDetail should hydrate steps on demand and reuse already-hydrated screen without re-downloading.
	detail, err := sched.TaskDetail(ctx, dstTask.ID)
	if err != nil || detail == nil {
		t.Fatalf("TaskDetail failed: %v", err)
	}
	if len(detail.Steps) != 3 {
		t.Fatalf("expected 3 hydrated steps, got %d", len(detail.Steps))
	}
	if detail.Steps[0].TaskID != dstTask.ID || detail.Steps[2].Title != "step 3" {
		t.Fatalf("unexpected hydrated steps: %+v", detail.Steps)
	}
	if downloadCalls.Load() != 2 {
		t.Fatalf("expected exactly 2 blob downloads (1 screen + 1 steps), got %d", downloadCalls.Load())
	}

	// Second TaskDetail must read purely from local SQLite with 0 extra blob downloads.
	detail2, err := sched.TaskDetail(ctx, dstTask.ID)
	if err != nil || detail2 == nil || len(detail2.Steps) != 3 {
		t.Fatalf("second TaskDetail failed: err=%v len=%d", err, len(detail2.Steps))
	}
	if downloadCalls.Load() != 2 {
		t.Fatalf("expected 0 extra blob downloads on cached second read, got %d total", downloadCalls.Load())
	}
}

func TestDingTalkWorkerCancelledDebounceClearsInFlightAndCachesPersistedIDs(t *testing.T) {
	sched, st := newWave4CTestScheduler(t)
	ctx := context.Background()
	w := newDingTalkWorker(sched)

	// 1. Cancelled debounce timer / flushPendingCID must clean up pending AND inFlightMsg!
	cid := "cid_cancel_test"
	msgID := "msg_cancel_99"
	w.seenMu.Lock()
	w.inFlightMsg[msgID] = true
	w.seenMu.Unlock()
	w.batchMu.Lock()
	w.pending[cid] = []dingTalkQueuedEvent{{
		kind: "direct",
		prio: 2,
		meta: sources.DingTalkEventMeta{CID: cid, MsgID: msgID},
	}}
	w.batchMu.Unlock()

	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	w.flushPendingCID(cancelCtx, cid, nil)

	if w.isInFlight(msgID) {
		t.Fatalf("expected inFlightMsg[%q] cleared after cancelled flushPendingCID", msgID)
	}
	w.batchMu.Lock()
	_, stillPending := w.pending[cid]
	w.batchMu.Unlock()
	if stillPending {
		t.Fatalf("expected pending[%q] cleared after cancelled flushPendingCID", cid)
	}

	// 2. Cached persistedProcessedMsgIDs: 0 extra JSON decodes while store MutationSeq is unchanged,
	//    and automatic refresh when MutationSeq changes!
	payload, _ := json.Marshal(dtPersistedProcessedState{
		Order: []string{"m_cached_1"},
		Prios: map[string]int{"m_cached_1": 3},
	})
	if err := st.SetKV(ctx, dtProcessedMsgIDsKVKey, string(payload)); err != nil {
		t.Fatalf("SetKV: %v", err)
	}
	for i := 0; i < 15; i++ {
		if !w.alreadyProcessedForKind(ctx, "cid_x", "m_cached_1", "at-me") {
			t.Fatalf("iter %d: expected m_cached_1 already processed", i)
		}
	}
	w.persistMu.Lock()
	decodesBefore := w.cachedProcessedDecodes
	w.persistMu.Unlock()
	if decodesBefore != 1 {
		t.Fatalf("expected exactly 1 KV JSON decode across 15 lookups, got %d", decodesBefore)
	}

	// Simulate external sync updating KV (bumps MutationSeq) -> must refresh cache cleanly.
	payload2, _ := json.Marshal(dtPersistedProcessedState{
		Order: []string{"m_cached_1", "m_cached_2"},
		Prios: map[string]int{"m_cached_1": 3, "m_cached_2": 2},
	})
	if err := st.SetKV(ctx, dtProcessedMsgIDsKVKey, string(payload2)); err != nil {
		t.Fatalf("SetKV 2: %v", err)
	}
	if !w.alreadyProcessedForKind(ctx, "cid_x", "m_cached_2", "direct") {
		t.Fatalf("expected m_cached_2 recognized after MutationSeq bump")
	}
	w.persistMu.Lock()
	decodesAfter := w.cachedProcessedDecodes
	w.persistMu.Unlock()
	if decodesAfter != 2 {
		t.Fatalf("expected 2 KV JSON decodes after MutationSeq bump, got %d", decodesAfter)
	}

	// 3. Verify cidNames / cidTypes cap at 512 entries & striped cidLockFor works.
	for i := 0; i < dtCIDCacheMaxEntries+50; i++ {
		c := fmt.Sprintf("cid_%04d", i)
		w.rememberCIDName(c, fmt.Sprintf("群聊 %d", i))
		w.rememberCIDType(c, "group")
	}
	w.cacheMu.Lock()
	nNames := len(w.cidNames)
	nTypes := len(w.cidTypes)
	w.cacheMu.Unlock()
	if nNames > dtCIDCacheMaxEntries || nTypes > dtCIDCacheMaxEntries {
		t.Fatalf("expected cidNames/cidTypes capped at %d, got %d/%d", dtCIDCacheMaxEntries, nNames, nTypes)
	}
	unlock := w.lockCID("cid_stripe_test")
	unlock()
}

func TestSplitQueueRekeyPreservesActiveProposalAndCancelApplying(t *testing.T) {
	sched, st := newWave4CTestScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC()

	oldTask := domain.Task{
		ID:        "tsk_split_old",
		SyncKey:   "sync_split_shared_key",
		Source:    domain.SourceLocal,
		Title:     "Parent Task For Split",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveTask(ctx, oldTask); err != nil {
		t.Fatalf("save oldTask: %v", err)
	}

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	sched.splitQueue.proposalFn = func(_ context.Context, _ string, _ domain.SplitProposalOptions, _ func(domain.SplitJobStatus, string)) (domain.SubtaskSplitProposal, error) {
		close(startedCh)
		<-releaseCh
		return domain.SubtaskSplitProposal{
			TaskID: "tsk_split_old",
			Items: []domain.SubtaskSplitItem{
				{Title: "Backend API", Description: "Implement API", Role: "backend_self"},
			},
		}, nil
	}

	if _, err := sched.StartSplitJob(ctx, oldTask.ID, domain.SplitProposalOptions{UseAI: false}); err != nil {
		t.Fatalf("StartSplitJob: %v", err)
	}
	<-startedCh

	// Simulate cross-device sync replacing oldTask with newTask under the same SyncKey while worker is STILL running!
	if _, _, err := st.DeleteTask(ctx, oldTask.ID, false, nil); err != nil {
		t.Fatalf("delete oldTask: %v", err)
	}
	newTask := domain.Task{
		ID:        "tsk_split_new",
		SyncKey:   "sync_split_shared_key",
		Source:    domain.SourceLocal,
		Title:     "Parent Task For Split",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.SaveTask(ctx, newTask); err != nil {
		t.Fatalf("save newTask: %v", err)
	}

	// Persist a synced KV entry referencing newTask.ID with the same TaskSyncKey and call ReloadFromStore
	// while the worker is STILL running, triggering m.jobs[oldTask.ID] -> m.jobs[newTask.ID] re-key!
	syncedJobs, _ := json.Marshal([]domain.SplitJob{{
		TaskID:      newTask.ID,
		TaskSyncKey: "sync_split_shared_key",
		Status:      domain.SplitJobQueued,
		UpdatedAt:   now.Add(time.Minute),
	}})
	if err := st.SetKV(ctx, splitJobsPersistKey, string(syncedJobs)); err != nil {
		t.Fatalf("SetKV split jobs: %v", err)
	}
	sched.splitQueue.ReloadFromStore(ctx)

	// Now let the worker finish; it must land the ready proposal under newTask.ID!
	close(releaseCh)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := sched.GetSplitJob(newTask.ID); ok && j.Status == domain.SplitJobReady {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	rekeyed, ok := sched.GetSplitJob(newTask.ID)
	if !ok || rekeyed.Status != domain.SplitJobReady || len(rekeyed.DraftItems) != 1 {
		t.Fatalf("expected re-keyed job %s to finish Ready with 1 item, got ok=%v job=%+v", newTask.ID, ok, rekeyed)
	}

	// Test cancellable ApplySplitJobAsyncWithMerged via CancelSplitJob!
	applyStarted := make(chan struct{})
	applyCancelled := make(chan struct{})
	sched.splitQueue.applyFn = func(applyCtx context.Context, _ string, _ []domain.SubtaskSplitItem) (domain.ApplyTaskSplitResult, error) {
		close(applyStarted)
		<-applyCtx.Done()
		close(applyCancelled)
		return domain.ApplyTaskSplitResult{}, applyCtx.Err()
	}
	if _, err := sched.ApplySplitJobAsyncWithMerged(ctx, newTask.ID, rekeyed.DraftItems, nil, false); err != nil {
		t.Fatalf("ApplySplitJobAsyncWithMerged: %v", err)
	}
	<-applyStarted

	cancelledJob, cancelledOK := sched.CancelSplitJob(newTask.ID)
	if !cancelledOK {
		t.Fatalf("expected CancelSplitJob to cancel SplitJobApplying cleanly")
	}
	if cancelledJob.Status != domain.SplitJobReady || !strings.Contains(cancelledJob.Stage, "已取消建单") {
		t.Fatalf("expected cancelled applying job restored to Ready, got status=%s stage=%q", cancelledJob.Status, cancelledJob.Stage)
	}
	select {
	case <-applyCancelled:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected applyCtx cancelled promptly when CancelSplitJob was called")
	}

	// Test pruning deletes >14d terminal jobs from m.jobs in memory.
	sched.splitQueue.mu.Lock()
	oldTs := time.Now().UTC().Add(-20 * 24 * time.Hour)
	sched.splitQueue.jobs["tsk_old_terminal"] = &splitJobEntry{
		job: domain.SplitJob{
			TaskID:    "tsk_old_terminal",
			Status:    domain.SplitJobDone,
			UpdatedAt: oldTs,
		},
	}
	_, _ = sched.splitQueue.snapshotForPersistLocked()
	_, stillInMem := sched.splitQueue.jobs["tsk_old_terminal"]
	sched.splitQueue.mu.Unlock()
	if stillInMem {
		t.Fatalf("expected >14d terminal job pruned from m.jobs in memory")
	}
}

func TestReleaseOverlapInvertedIndexAndGitHeadCache(t *testing.T) {
	now := time.Now().UTC()
	items := []domain.ReleaseItemView{
		{
			TaskID: "t1",
			Title:  "Task 1",
			Release: domain.ReleaseRecord{
				Stage:     domain.ReleaseStagePendingProd,
				UpdatedAt: now,
				Repos:     []domain.ReleaseRepoEntry{{Name: "srv-a", Files: []string{"api/user.go", "svc/auth.go"}}},
				Configs:   []string{"feature.login.enabled=true"},
			},
		},
		{
			TaskID: "t2",
			Title:  "Task 2",
			Release: domain.ReleaseRecord{
				Stage:     domain.ReleaseStagePendingProd,
				UpdatedAt: now.Add(time.Minute),
				Repos:     []domain.ReleaseRepoEntry{{Name: "srv-a", Files: []string{"api/user.go"}}},
			},
		},
		{
			TaskID: "t3",
			Title:  "Task 3 Released Newer",
			Release: domain.ReleaseRecord{
				Stage:     domain.ReleaseStageReleasedProd,
				UpdatedAt: now.Add(2 * time.Minute),
				Configs:   []string{"feature.login.enabled=false"},
			},
		},
		{
			TaskID: "t4",
			Title:  "Task 4 Released Older",
			Release: domain.ReleaseRecord{
				Stage:     domain.ReleaseStageReleasedProd,
				UpdatedAt: now.Add(-time.Hour),
				Repos:     []domain.ReleaseRepoEntry{{Name: "srv-a", Files: []string{"api/user.go"}}},
			},
		},
	}

	relAnnotateOverlaps(items)
	if len(items[0].Overlaps) != 2 {
		t.Fatalf("expected 2 overlaps for t1 (t2 + newer released t3, excluding older released t4), got %+v", items[0].Overlaps)
	}
	if items[0].Overlaps[0].OtherTaskID != "t2" || len(items[0].Overlaps[0].SharedFiles) != 1 || !strings.HasSuffix(items[0].Overlaps[0].SharedFiles[0], "api/user.go") {
		t.Fatalf("unexpected first overlap: %+v", items[0].Overlaps[0])
	}
	if items[0].Overlaps[1].OtherTaskID != "t3" || len(items[0].Overlaps[1].SharedConfigs) != 1 {
		t.Fatalf("unexpected second overlap: %+v", items[0].Overlaps[1])
	}
	if len(items[1].Overlaps) != 1 || items[1].Overlaps[0].OtherTaskID != "t1" {
		t.Fatalf("unexpected t2 overlaps: %+v", items[1].Overlaps)
	}

	// Verify single-call relGitBranchAndHead + 8s TTL cache against the StarHelm repo itself.
	relInvalidateGitHeadCache()
	repoRoot := `D:\mywork\StarHelm`
	if _, err := os.Stat(repoRoot); err == nil {
		br, hd, ok := relGitBranchAndHead(context.Background(), repoRoot)
		if !ok || br == "" || len(hd) < 7 {
			t.Fatalf("expected valid branch & short head for %s, got br=%q hd=%q ok=%v", repoRoot, br, hd, ok)
		}
		br2, hd2, ok2 := relGitBranchAndHead(context.Background(), repoRoot)
		if !ok2 || br2 != br || hd2 != hd {
			t.Fatalf("cached relGitBranchAndHead mismatch: got (%q,%q,%v) want (%q,%q,%v)", br2, hd2, ok2, br, hd, ok)
		}
	}
}

func TestTrackF3_ShelveBlobUploadDynamicRehydrationNegativeCacheAndCancelTarget(t *testing.T) {
	sched, st := newWave4CTestScheduler(t)
	ctx := context.Background()
	sched.SetSyncCoordinator(&stubRestartSyncCoord{enabled: true, selfHostID: "host_self"})

	var mu sync.Mutex
	blobs := map[string][]byte{}
	var uploadCalls atomic.Int32
	var downloadCalls atomic.Int32
	sched.SetBlobTransfer(
		func(_ context.Context, sha string, plain []byte) error {
			uploadCalls.Add(1)
			mu.Lock()
			blobs[sha] = append([]byte(nil), plain...)
			mu.Unlock()
			return nil
		},
		func(_ context.Context, sha string) ([]byte, error) {
			downloadCalls.Add(1)
			mu.Lock()
			b, ok := blobs[sha]
			mu.Unlock()
			if !ok {
				return nil, errors.New("blob missing")
			}
			return append([]byte(nil), b...), nil
		},
	)

	now := time.Now().UTC()

	// 1. Live Bug C: ShelveTaskUntil clears OwnerHostID and uploads screen & steps blobs even when liveScreens is empty!
	shelveTask := domain.Task{
		ID:            "tsk_shelve_upload_1",
		Source:        domain.SourceLocal,
		Title:         "Task To Shelve",
		Status:        domain.StatusPaused,
		OwnerHostID:   "host_self",
		OwnerHostName: "Self-host_self",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.SaveTask(ctx, shelveTask); err != nil {
		t.Fatalf("SaveTask shelveTask: %v", err)
	}
	if err := st.SaveTaskScreen(ctx, shelveTask.ID, "persisted screen before shelve"); err != nil {
		t.Fatalf("SaveTaskScreen: %v", err)
	}
	if _, err := st.AppendStep(ctx, domain.StepEvent{
		TaskID: shelveTask.ID, RunID: "r1", Kind: "CMD", Title: "step before shelve", CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendStep: %v", err)
	}
	shelved, err := sched.ShelveTaskUntil(ctx, shelveTask.ID, nil)
	if err != nil {
		t.Fatalf("ShelveTaskUntil: %v", err)
	}
	if shelved.Status != domain.StatusShelved || shelved.OwnerHostID != "" || shelved.OwnerHostName != "" {
		t.Fatalf("expected shelved task to clear OwnerHostID/OwnerHostName, got %+v", shelved)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tk, _ := st.GetTaskMeta(ctx, shelveTask.ID)
		if tk != nil && tk.ScreenBlobSHA256 != "" && tk.StepsBlobSHA256 != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	shelvedAfter, _ := st.GetTaskMeta(ctx, shelveTask.ID)
	if shelvedAfter == nil || shelvedAfter.ScreenBlobSHA256 == "" || shelvedAfter.StepsBlobSHA256 == "" {
		t.Fatalf("expected ShelveTaskUntil to upload screen & steps blobs, got screen=%q steps=%q uploads=%d",
			shelvedAfter.ScreenBlobSHA256, shelvedAfter.StepsBlobSHA256, uploadCalls.Load())
	}

	// 2. Dynamic screen & steps blob re-hydration for remote-owned task when SHA advances!
	putBlob := func(plain []byte) string {
		gz, err := gzipDeterministic(plain)
		if err != nil {
			t.Fatalf("gzip: %v", err)
		}
		sha := sha256HexBytes(gz)
		mu.Lock()
		blobs[sha] = gz
		mu.Unlock()
		return sha
	}
	scrV1SHA := putBlob([]byte("screen v1"))
	scrV2SHA := putBlob([]byte("screen v2 updated"))
	stepsV1Bytes, _ := json.Marshal([]domain.StepEvent{{TaskID: "remote_dyn_1", RunID: "r1", Kind: "CMD", Title: "v1 step", CreatedAt: now}})
	stepsV2Bytes, _ := json.Marshal([]domain.StepEvent{
		{TaskID: "remote_dyn_1", RunID: "r1", Kind: "CMD", Title: "v1 step", CreatedAt: now},
		{TaskID: "remote_dyn_1", RunID: "r2", Kind: "CMD", Title: "v2 step", CreatedAt: now.Add(time.Second)},
	})
	stepsV1SHA := putBlob(stepsV1Bytes)
	stepsV2SHA := putBlob(stepsV2Bytes)

	remoteDyn := domain.Task{
		ID:               "remote_dyn_1",
		Source:           domain.SourceLocal,
		Title:            "Remote Dynamic Task",
		Status:           domain.StatusRunning,
		OwnerHostID:      "host_other",
		OwnerHostName:    "Remote-PC",
		ScreenBlobSHA256: scrV1SHA,
		StepsBlobSHA256:  stepsV1SHA,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := st.SaveTask(ctx, remoteDyn); err != nil {
		t.Fatalf("SaveTask remoteDyn: %v", err)
	}
	det1, err := sched.TaskDetail(ctx, remoteDyn.ID)
	if err != nil || det1.LiveScreen != "screen v1" || len(det1.Steps) != 1 {
		t.Fatalf("initial hydration mismatch: err=%v scr=%q steps=%+v", err, det1.LiveScreen, det1.Steps)
	}
	dlAfterV1 := downloadCalls.Load()
	// Repeated poll with unchanged SHA must NOT re-download!
	if _, err := sched.TaskDetail(ctx, remoteDyn.ID); err != nil {
		t.Fatalf("repeat TaskDetail: %v", err)
	}
	if downloadCalls.Load() != dlAfterV1 {
		t.Fatalf("expected unchanged SHA to skip download, calls=%d -> %d", dlAfterV1, downloadCalls.Load())
	}

	// Advance both SHAs on the remote-owned task -> must dynamically re-hydrate!
	_, err = st.UpdateTaskQuiet(ctx, remoteDyn.ID, func(cur *domain.Task) (bool, error) {
		cur.ScreenBlobSHA256 = scrV2SHA
		cur.StepsBlobSHA256 = stepsV2SHA
		return true, nil
	})
	if err != nil {
		t.Fatalf("UpdateTaskQuiet v2 SHAs: %v", err)
	}
	det2, err := sched.TaskDetail(ctx, remoteDyn.ID)
	if err != nil || det2.LiveScreen != "screen v2 updated" || len(det2.Steps) != 2 || det2.Steps[1].Title != "v2 step" {
		t.Fatalf("dynamic re-hydration mismatch: err=%v scr=%q steps=%+v", err, det2.LiveScreen, det2.Steps)
	}

	// 3. Negative blob failure cooldown prevents repeated download calls for missing blobs!
	missingSHA := sha256HexBytes([]byte("definitely-not-in-blob-store"))
	if err := st.SaveTask(ctx, domain.Task{
		ID:               "remote_missing_blob",
		Source:           domain.SourceLocal,
		Title:            "Missing Blob Task",
		Status:           domain.StatusReview,
		OwnerHostID:      "host_other",
		ScreenBlobSHA256: missingSHA,
		CreatedAt:        now,
		UpdatedAt:        now,
	}); err != nil {
		t.Fatalf("SaveTask missing: %v", err)
	}
	dlBeforeMissing := downloadCalls.Load()
	_, ok1 := sched.HydrateTaskScreenFromBlob(ctx, "remote_missing_blob")
	_, ok2 := sched.HydrateTaskScreenFromBlob(ctx, "remote_missing_blob")
	if ok1 || ok2 {
		t.Fatalf("expected missing blob hydration to return false")
	}
	if got := downloadCalls.Load() - dlBeforeMissing; got != 1 {
		t.Fatalf("expected negative cooldown to allow exactly 1 download attempt, got %d", got)
	}

	// 4. CancelScheduledDispatch clears TargetHostID!
	futureAt := now.Add(2 * time.Hour)
	if err := st.SaveTask(ctx, domain.Task{
		ID:                  "tsk_sched_cancel_1",
		Source:              domain.SourceLocal,
		Title:               "Scheduled Remote Task",
		Status:              domain.StatusInbox,
		Phase:               "已预约开工",
		TargetHostID:        "host_other",
		ScheduledDispatchAt: &futureAt,
		ScheduledDispatch:   &domain.DispatchRequest{StationID: domain.StationClaude, TargetHostID: "host_other"},
		CreatedAt:           now,
		UpdatedAt:           now,
	}); err != nil {
		t.Fatalf("SaveTask sched: %v", err)
	}
	cancelled, err := sched.CancelScheduledDispatch(ctx, "tsk_sched_cancel_1")
	if err != nil {
		t.Fatalf("CancelScheduledDispatch: %v", err)
	}
	if cancelled.TargetHostID != "" || cancelled.ScheduledDispatchAt != nil || cancelled.ScheduledDispatch != nil {
		t.Fatalf("expected CancelScheduledDispatch to clear TargetHostID and schedule, got %+v", cancelled)
	}
}
