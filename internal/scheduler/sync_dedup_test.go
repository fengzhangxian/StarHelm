package scheduler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/codereview"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

type mockSyncCoord struct {
	mu           sync.Mutex
	enabled      bool
	selfHostID   string
	selfHostName string
	spaceID      string

	// logicalName -> ownerHostID ("" means free)
	leases        map[string]string
	renewErr      error
	acquiredLog   []string
	releasedLog   []string
	publishedRuns []domain.TaskRunProjection
	deltaUploads  []string
	wakeCalls     int
}

func newMockSyncCoord(hostID, hostName string) *mockSyncCoord {
	return &mockSyncCoord{
		enabled:      true,
		selfHostID:   hostID,
		selfHostName: hostName,
		spaceID:      "space-test-1",
		leases:       map[string]string{},
	}
}

func (m *mockSyncCoord) IsEnabled() bool      { return m.enabled }
func (m *mockSyncCoord) SelfHostID() string   { return m.selfHostID }
func (m *mockSyncCoord) SelfHostName() string { return m.selfHostName }
func (m *mockSyncCoord) SpaceID() string      { return m.spaceID }
func (m *mockSyncCoord) Status(_ context.Context) *domain.SyncStatus {
	return &domain.SyncStatus{Enabled: m.enabled, SpaceID: m.spaceID, HostID: m.selfHostID, HostName: m.selfHostName}
}

func (m *mockSyncCoord) HoldRemoteLease(logicalName, ownerHostID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.leases[logicalName] = ownerHostID
}

func (m *mockSyncCoord) ClearLease(logicalName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.leases, logicalName)
}

func (m *mockSyncCoord) AcquireLease(_ context.Context, logicalName, _ string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.enabled {
		return nil, true, nil
	}
	if holder, ok := m.leases[logicalName]; ok && holder != "" && holder != m.selfHostID {
		return &domain.SyncLeaseToken{
			LogicalName: logicalName,
			OwnerHostID: holder,
		}, false, fmt.Errorf("lease held by %s", holder)
	}
	m.leases[logicalName] = m.selfHostID
	m.acquiredLog = append(m.acquiredLog, logicalName)
	return &domain.SyncLeaseToken{
		LogicalName: logicalName,
		OwnerHostID: m.selfHostID,
		ExpiresAtMs: time.Now().Add(ttl).UnixMilli(),
	}, true, nil
}

func (m *mockSyncCoord) RenewLease(_ context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.renewErr != nil {
		return m.renewErr
	}
	if tok == nil {
		return nil
	}
	if holder := m.leases[tok.LogicalName]; holder != "" && holder != m.selfHostID {
		return fmt.Errorf("lease held by %s", holder)
	}
	tok.ExpiresAtMs = time.Now().Add(ttl).UnixMilli()
	return nil
}

func (m *mockSyncCoord) ReleaseLease(_ context.Context, tok *domain.SyncLeaseToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tok == nil {
		return nil
	}
	if m.leases[tok.LogicalName] == m.selfHostID {
		delete(m.leases, tok.LogicalName)
	}
	m.releasedLog = append(m.releasedLog, tok.LogicalName)
	return nil
}

func (m *mockSyncCoord) IsLeaseHeldBySelf(logicalName string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.leases[logicalName] == m.selfHostID
}

func (m *mockSyncCoord) PublishTaskRun(_ context.Context, run domain.TaskRunProjection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.publishedRuns = append(m.publishedRuns, run)
	return nil
}

func (m *mockSyncCoord) UploadWorkspaceDelta(_ context.Context, repoDir string) (string, string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deltaUploads = append(m.deltaUploads, repoDir)
	return "sha256-delta-abc", "deadbeef01", "git:example/repo", nil
}

func (m *mockSyncCoord) HandoffTaskToLocal(_ context.Context, _ string) (string, string, error) {
	return "", "", nil
}

func (m *mockSyncCoord) IngestHotOps(_ context.Context, _ []domain.SyncOp) (int, error) {
	return 0, nil
}

func (m *mockSyncCoord) NotifyLocalWrite() {}

func (m *mockSyncCoord) FlushPendingOps(_ context.Context) error { return nil }

func (m *mockSyncCoord) OnSystemWake(_ context.Context) {
	m.mu.Lock()
	m.wakeCalls++
	m.mu.Unlock()
}

func newTestSchedulerWithSync(t *testing.T, coord *mockSyncCoord) (*Scheduler, *store.Store, *mockRunner) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := agents.NewRegistry()
	runner := &mockRunner{id: domain.StationClaude}
	reg.Register(runner)

	sched := New(st, probe.New(), sources.NewSyncer(st), reg, &mockNotifier{}, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationClaude, Name: "Claude Code", Ready: true, EffectivePath: "claude"},
	}
	sched.mu.Unlock()
	if coord != nil {
		sched.SetSyncCoordinator(coord)
	}
	return sched, st, runner
}

func TestSyncDedupConcurrentDispatchBlockedByLease(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, runner := newTestSchedulerWithSync(t, coord)

	task := domain.Task{
		ID:          "t-disp-1",
		SyncKey:     "local:t-disp-1",
		Source:      domain.SourceLocal,
		ExternalID:  "t-disp-1",
		Title:       "实现同步防重",
		Status:      domain.StatusInbox,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// Host A holds the task lease -> Host B dispatch must be blocked immediately without starting runner.
	coord.HoldRemoteLease("task:local:t-disp-1", "host-A")
	_, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{task.ID},
		StationID: domain.StationClaude,
		Strategy:  "single",
	})
	if err == nil {
		t.Fatalf("expected Dispatch to fail when task lease is held by host-A")
	}
	if !strings.Contains(err.Error(), "host-A") {
		t.Fatalf("expected error to identify lease holder host-A, got: %v", err)
	}
	got, _ := st.GetTask(ctx, task.ID)
	if got.Status != domain.StatusInbox {
		t.Fatalf("expected task to remain StatusInbox when blocked, got %s", got.Status)
	}
	runner.mu.Lock()
	startedCount := len(runner.sessions)
	runner.mu.Unlock()
	if startedCount != 0 {
		t.Fatalf("expected 0 runner sessions started, got %d", startedCount)
	}

	// Release host-A lease -> Host B can now dispatch, sets OwnerHostID/TargetHostID, and publishes TaskRunProjection.
	coord.ClearLease("task:local:t-disp-1")
	dispatched, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{task.ID},
		StationID: domain.StationClaude,
		Strategy:  "single",
	})
	if err != nil {
		t.Fatalf("expected Dispatch to succeed after lease released, got: %v", err)
	}
	if dispatched.Status != domain.StatusRunning {
		t.Fatalf("expected StatusRunning, got %s", dispatched.Status)
	}
	if dispatched.OwnerHostID != "host-B" || dispatched.OwnerHostName != "Office-PC" {
		t.Fatalf("expected OwnerHostID=host-B/Office-PC, got %q/%q", dispatched.OwnerHostID, dispatched.OwnerHostName)
	}
	if dispatched.TargetHostID != "host-B" {
		t.Fatalf("expected TargetHostID=host-B, got %q", dispatched.TargetHostID)
	}
	if !coord.IsLeaseHeldBySelf("task:local:t-disp-1") {
		t.Fatalf("expected task:local:t-disp-1 lease to be held by host-B while running")
	}

	// Simulate completion -> lease must be released and review projection published.
	runner.mu.Lock()
	sess := runner.sessions[task.ID]
	runner.mu.Unlock()
	if sess == nil {
		t.Fatalf("expected active mock session")
	}
	sess.emit(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "done"})

	if coord.IsLeaseHeldBySelf("task:local:t-disp-1") {
		t.Fatalf("expected task lease to be released on completion")
	}
	coord.mu.Lock()
	pubCount := len(coord.publishedRuns)
	lastPub := domain.TaskRunProjection{}
	if pubCount > 0 {
		lastPub = coord.publishedRuns[pubCount-1]
	}
	coord.mu.Unlock()
	if pubCount < 2 || lastPub.Status != domain.StatusReview {
		t.Fatalf("expected at least 2 published task runs ending in review, got count=%d last=%+v", pubCount, lastPub)
	}
}

func TestSyncDedupPromoteQueueSkipsOtherTargetHost(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	now := time.Now().UTC()
	otherQ := domain.Task{
		ID:           "q-other",
		Source:       domain.SourceLocal,
		ExternalID:   "q-other",
		Title:        "Host A Queued Task",
		Status:       domain.StatusQueued,
		StationID:    domain.StationClaude,
		TargetHostID: "host-A",
		QueueOrder:   1,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	selfQ := domain.Task{
		ID:           "q-self",
		Source:       domain.SourceLocal,
		ExternalID:   "q-self",
		Title:        "Host B Queued Task",
		Status:       domain.StatusQueued,
		StationID:    domain.StationClaude,
		TargetHostID: "host-B",
		QueueOrder:   2,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := st.SaveTask(ctx, otherQ); err != nil {
		t.Fatalf("SaveTask otherQ: %v", err)
	}
	if err := st.SaveTask(ctx, selfQ); err != nil {
		t.Fatalf("SaveTask selfQ: %v", err)
	}

	sched.PromoteQueue(ctx)

	gotOther, _ := st.GetTask(ctx, otherQ.ID)
	gotSelf, _ := st.GetTask(ctx, selfQ.ID)
	if gotOther.Status != domain.StatusQueued {
		t.Fatalf("expected task targeted to host-A to remain StatusQueued, got %s", gotOther.Status)
	}
	if gotSelf.Status != domain.StatusRunning {
		t.Fatalf("expected task targeted to host-B to promote to StatusRunning, got %s", gotSelf.Status)
	}
}

func TestSyncDedupWatchdogSkipsRemoteOwnedTask(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	now := time.Now().UTC()
	twoHoursAgo := now.Add(-2 * time.Hour)

	remoteNeedsMe := domain.Task{
		ID:           "wd-remote-nm",
		Source:       domain.SourceLocal,
		ExternalID:   "wd-remote-nm",
		Title:        "Remote NeedsMe",
		Status:       domain.StatusNeedsMe,
		OwnerHostID:  "host-A",
		NeedsMeSince: &twoHoursAgo,
		CreatedAt:    twoHoursAgo,
		UpdatedAt:    twoHoursAgo,
	}
	remoteRunning := domain.Task{
		ID:           "wd-remote-run",
		Source:       domain.SourceLocal,
		ExternalID:   "wd-remote-run",
		Title:        "Remote Running",
		Status:       domain.StatusRunning,
		OwnerHostID:  "host-A",
		LastOutputAt: &twoHoursAgo,
		CreatedAt:    twoHoursAgo,
		UpdatedAt:    twoHoursAgo,
	}
	localNeedsMe := domain.Task{
		ID:           "wd-local-nm",
		Source:       domain.SourceLocal,
		ExternalID:   "wd-local-nm",
		Title:        "Local NeedsMe",
		Status:       domain.StatusNeedsMe,
		OwnerHostID:  "host-B",
		NeedsMeSince: &twoHoursAgo,
		CreatedAt:    twoHoursAgo,
		UpdatedAt:    twoHoursAgo,
	}
	for _, tk := range []domain.Task{remoteNeedsMe, remoteRunning, localNeedsMe} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	sched.watchdogTick(ctx, now)

	gotRemoteNM, _ := st.GetTask(ctx, remoteNeedsMe.ID)
	gotRemoteRun, _ := st.GetTask(ctx, remoteRunning.ID)
	gotLocalNM, _ := st.GetTask(ctx, localNeedsMe.ID)
	if gotRemoteNM.Status != domain.StatusNeedsMe {
		t.Fatalf("expected remote host-A needs_me task NOT to be paused by host-B watchdog, got %s", gotRemoteNM.Status)
	}
	if gotRemoteRun.Stalled {
		t.Fatalf("expected remote host-A running task NOT to be marked stalled by host-B watchdog")
	}
	if gotLocalNM.Status != domain.StatusPaused {
		t.Fatalf("expected local host-B needs_me task to auto-pause, got %s", gotLocalNM.Status)
	}
}

func TestSyncDedupTriggerDependentTasksSkipsRemoteSyncAndRemoteOwner(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	now := time.Now().UTC()
	predLocal := domain.Task{
		ID:          "pred-local",
		Source:      domain.SourceLocal,
		ExternalID:  "pred-local",
		Title:       "Local Pred",
		Status:      domain.StatusDone,
		StationID:   domain.StationClaude,
		OwnerHostID: "host-B",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	depLocal := domain.Task{
		ID:                "dep-local",
		Source:            domain.SourceLocal,
		ExternalID:        "dep-local",
		Title:             "Dep of Local",
		Status:            domain.StatusInbox,
		DependsOnTaskID:   predLocal.ID,
		AutoDispatchOnDep: true,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	predRemote := domain.Task{
		ID:          "pred-remote",
		Source:      domain.SourceLocal,
		ExternalID:  "pred-remote",
		Title:       "Remote Pred",
		Status:      domain.StatusDone,
		StationID:   domain.StationClaude,
		OwnerHostID: "host-A",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	depRemote := domain.Task{
		ID:                "dep-remote",
		Source:            domain.SourceLocal,
		ExternalID:        "dep-remote",
		Title:             "Dep of Remote",
		Status:            domain.StatusInbox,
		DependsOnTaskID:   predRemote.ID,
		AutoDispatchOnDep: true,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	for _, tk := range []domain.Task{predLocal, depLocal, predRemote, depRemote} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	// 1. OriginRemoteSync context must NEVER trigger dependent tasks.
	remoteCtx := store.WithWriteOrigin(ctx, store.OriginRemoteSync)
	sched.TriggerDependentTasks(remoteCtx, predLocal.ID)
	gotDepLocal, _ := st.GetTask(ctx, depLocal.ID)
	if gotDepLocal.Status != domain.StatusInbox {
		t.Fatalf("expected dep-local to stay StatusInbox under OriginRemoteSync, got %s", gotDepLocal.Status)
	}

	// 2. Predecessor owned by host-A must NOT trigger on host-B.
	sched.TriggerDependentTasks(ctx, predRemote.ID)
	gotDepRemote, _ := st.GetTask(ctx, depRemote.ID)
	if gotDepRemote.Status != domain.StatusInbox {
		t.Fatalf("expected dep-remote to stay StatusInbox when pred owned by host-A, got %s", gotDepRemote.Status)
	}

	// 3. Predecessor owned by host-B under OriginLocal DOES trigger.
	sched.TriggerDependentTasks(ctx, predLocal.ID)
	gotDepLocal, _ = st.GetTask(ctx, depLocal.ID)
	if gotDepLocal.Status != domain.StatusRunning {
		t.Fatalf("expected dep-local to auto-dispatch under OriginLocal on owner host-B, got %s", gotDepLocal.Status)
	}
}

func TestSyncDedupTickAutomationsRespectsRunOnHostAndSlotLease(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	now := time.Now().UTC().Truncate(time.Minute)
	dueAt := now.Add(-1 * time.Minute)
	slotKey := dueAt.Truncate(time.Minute).Format(time.RFC3339)

	ruleOther := domain.AutomationRule{
		ID:          "auto-other-host",
		SyncKey:     "auto:auto-other-host",
		Name:        "Only on Host A",
		Enabled:     true,
		RunOnHostID: "host-A",
		StationID:   domain.StationClaude,
		Prompt:      "run check",
		Trigger:     domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 60},
		NextRunAt:   &dueAt,
	}
	ruleHeld := domain.AutomationRule{
		ID:        "auto-slot-held",
		SyncKey:   "auto:auto-slot-held",
		Name:      "Slot Lease Held",
		Enabled:   true,
		StationID: domain.StationClaude,
		Prompt:    "run check",
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 60},
		NextRunAt: &dueAt,
	}
	if err := st.SaveAutomation(ctx, ruleOther); err != nil {
		t.Fatalf("SaveAutomation ruleOther: %v", err)
	}
	if err := st.SaveAutomation(ctx, ruleHeld); err != nil {
		t.Fatalf("SaveAutomation ruleHeld: %v", err)
	}

	coord.HoldRemoteLease("auto:auto:auto-slot-held:"+slotKey, "host-A")

	sched.tickAutomations(ctx, now)
	// Give any erroneously spawned goroutine a moment to settle
	time.Sleep(50 * time.Millisecond)

	runsOther, _ := st.ListAutomationRuns(ctx, ruleOther.ID, 5)
	runsHeld, _ := st.ListAutomationRuns(ctx, ruleHeld.ID, 5)
	if len(runsOther) != 0 {
		t.Fatalf("expected 0 runs for rule bound to host-A, got %d", len(runsOther))
	}
	if len(runsHeld) != 0 {
		t.Fatalf("expected 0 runs for rule whose slot lease is held by host-A, got %d", len(runsHeld))
	}

	// Verify NextRunAt was NOT prematurely overwritten on skipped rules.
	freshOther, _ := st.GetAutomation(ctx, ruleOther.ID)
	if freshOther.NextRunAt == nil || !freshOther.NextRunAt.Equal(dueAt) {
		t.Fatalf("expected skipped ruleOther NextRunAt to stay %v, got %v", dueAt, freshOther.NextRunAt)
	}
}

type mockCRCodeupClient struct {
	mu       sync.Mutex
	reviews  []codereview.CodeupReviewSubmitReq
	comments []codereview.CodeupCommentCreateReq
}

func (m *mockCRCodeupClient) ResolveIdentity(_ context.Context, _ domain.AppSettings) (codereview.CodeupIdentity, error) {
	return codereview.CodeupIdentity{OrgID: "org-1", UserID: "u-1", UserName: "dev"}, nil
}
func (m *mockCRCodeupClient) ListRepositories(_ context.Context, _ domain.AppSettings, _, _ string) ([]codereview.CodeupRepo, error) {
	return nil, nil
}
func (m *mockCRCodeupClient) ListAssignedOpenMRs(_ context.Context, _ domain.AppSettings, _, _ string, _ []string) ([]codereview.CodeupMR, error) {
	return nil, nil
}
func (m *mockCRCodeupClient) GetMRDetail(_ context.Context, _ domain.AppSettings, _, _, _ string) (codereview.CodeupMR, error) {
	return codereview.CodeupMR{}, errors.New("not implemented")
}
func (m *mockCRCodeupClient) ListPatchSets(_ context.Context, _ domain.AppSettings, _, _, _ string) ([]codereview.CodeupPatchSet, error) {
	return nil, nil
}
func (m *mockCRCodeupClient) ListComments(_ context.Context, _ domain.AppSettings, _, _, _ string) ([]codereview.CodeupComment, error) {
	return nil, nil
}
func (m *mockCRCodeupClient) CompareDiff(_ context.Context, _ domain.AppSettings, _, _, _, _ string) ([]codereview.CodeupDiffFile, error) {
	return nil, nil
}
func (m *mockCRCodeupClient) CreateComment(_ context.Context, _ domain.AppSettings, req codereview.CodeupCommentCreateReq) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.comments = append(m.comments, req)
	return fmt.Sprintf("c-%d", len(m.comments)), nil
}
func (m *mockCRCodeupClient) SubmitReview(_ context.Context, _ domain.AppSettings, req codereview.CodeupReviewSubmitReq) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reviews = append(m.reviews, req)
	return nil
}

func TestSyncDedupCodeReviewSubmitToYunxiaoDeduplicatesViaLedger(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	coord := newMockSyncCoord("host-B", "Office-PC")
	cu := &mockCRCodeupClient{}
	mgr := codereview.NewManager(codereview.Options{
		Store:  st,
		Codeup: cu,
	})
	defer mgr.Close()
	mgr.SetSyncCoordinator(coord)

	item := domain.CodeReviewItem{
		ID:            "cr-1",
		OrgID:         "org-1",
		RepoID:        "repo-9",
		RepoName:      "bffoona",
		LocalID:       "108",
		PatchSetBizID: "ps-abc",
		Status:        domain.CRStatusAwaitingConfirm,
		Verdict:       "pass",
		Summary:       "LGTM, clean refactor.",
		UpdatedAt:     time.Now().UTC(),
	}
	if err := st.UpsertCodeReview(ctx, item); err != nil {
		t.Fatalf("UpsertCodeReview: %v", err)
	}

	// If another host holds the submit lease, SubmitToYunxiao must fail without calling Yunxiao.
	coord.HoldRemoteLease("cr_submit:repo-9:108:ps-abc", "host-A")
	if _, err := mgr.SubmitToYunxiao(ctx, domain.SubmitCodeReviewRequest{ID: item.ID, Opinion: "PASS"}); err == nil {
		t.Fatalf("expected SubmitToYunxiao to fail when cr_submit lease held by host-A")
	}
	if len(cu.reviews) != 0 {
		t.Fatalf("expected 0 SubmitReview calls while lease held, got %d", len(cu.reviews))
	}

	// Release lease -> first submission succeeds and records writeback_ledger.
	coord.ClearLease("cr_submit:repo-9:108:ps-abc")
	if _, err := mgr.SubmitToYunxiao(ctx, domain.SubmitCodeReviewRequest{ID: item.ID, Opinion: "PASS"}); err != nil {
		t.Fatalf("first SubmitToYunxiao failed: %v", err)
	}
	if len(cu.reviews) != 1 {
		t.Fatalf("expected 1 SubmitReview call, got %d", len(cu.reviews))
	}

	// Identical second submission -> deduplicated via writeback_ledger (0 extra SubmitReview calls).
	res2, err := mgr.SubmitToYunxiao(ctx, domain.SubmitCodeReviewRequest{ID: item.ID, Opinion: "PASS"})
	if err != nil {
		t.Fatalf("second SubmitToYunxiao returned unexpected error: %v", err)
	}
	if len(cu.reviews) != 1 {
		t.Fatalf("expected duplicate SubmitToYunxiao to be skipped via writeback_ledger, got %d calls", len(cu.reviews))
	}
	if res2 == nil || !strings.Contains(res2.WritebackNote, "去重") {
		t.Fatalf("expected dedup writeback note, got %+v", res2)
	}
}

func TestSyncDedupApplyTaskSplitBlockedByLease(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	parent := domain.Task{
		ID:          "parent-split-1",
		SyncKey:     "yunxiao:org1:YX-100",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org1",
		ExternalID:  "YX-100",
		Title:       "大需求拆单",
		Status:      domain.StatusInbox,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("SaveTask parent: %v", err)
	}

	coord.HoldRemoteLease("split:yunxiao:org1:YX-100", "host-A")
	_, err := sched.ApplyTaskSplitWithMerged(ctx, parent.ID, []domain.SubtaskSplitItem{
		{Title: "子任务1", Role: "backend_self"},
	}, nil)
	if err == nil {
		t.Fatalf("expected ApplyTaskSplitWithMerged to be blocked when split lease is held by host-A")
	}

	// Release lease -> split succeeds cleanly.
	coord.ClearLease("split:yunxiao:org1:YX-100")
	res, err := sched.ApplyTaskSplitWithMerged(ctx, parent.ID, []domain.SubtaskSplitItem{
		{Title: "子任务1", Role: "backend_self"},
	}, nil)
	if err != nil {
		t.Fatalf("expected ApplyTaskSplitWithMerged to succeed after lease released, got: %v", err)
	}
	if len(res.CreatedLocal) != 1 {
		t.Fatalf("expected 1 local split task created, got %d", len(res.CreatedLocal))
	}
}

func TestSyncDedupAdoptReleaseCollabDeduplicatesBySyncKey(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	cand := domain.ReleaseCollabCandidate{
		ID:          "git:bffoona:mr-88",
		Source:      "git",
		RepoName:    "bffoona",
		Branch:      "feat/pay-sync",
		MRID:        "88",
		Title:       "支付回调优化",
		Contributor: "Alice",
	}

	t1, err := sched.AdoptReleaseCollab(ctx, cand, "v2.6.0")
	if err != nil {
		t.Fatalf("AdoptReleaseCollab #1: %v", err)
	}
	if !strings.HasPrefix(t1.SyncKey, "release_collab:") {
		t.Fatalf("expected deterministic release_collab: sync_key, got %q", t1.SyncKey)
	}

	// Clear CollabCandidateID on the stored task to prove dedup works purely via ResolveTaskIDBySyncKey!
	_, _ = st.UpdateTask(ctx, t1.ID, func(cur *domain.Task) (bool, error) {
		if cur.Release != nil {
			cur.Release.CollabCandidateID = ""
		}
		return true, nil
	})

	t2, err := sched.AdoptReleaseCollab(ctx, cand, "v2.6.0")
	if err != nil {
		t.Fatalf("AdoptReleaseCollab #2: %v", err)
	}
	if t2.ID != t1.ID {
		t.Fatalf("expected AdoptReleaseCollab to deduplicate by deterministic sync_key (%s), got new task %s", t1.ID, t2.ID)
	}
}

func TestSyncDedupScheduledDispatchAndBatchMergeAndDingTalkGuards(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	// 1. ScheduleDispatch binds TargetHostID & tickTaskSchedules skips tasks targeted to host-A.
	now := time.Now().UTC()
	schedTask := domain.Task{
		ID:         "sched-1",
		Source:     domain.SourceLocal,
		ExternalID: "sched-1",
		Title:      "定时派发任务",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.SaveTask(ctx, schedTask); err != nil {
		t.Fatalf("SaveTask schedTask: %v", err)
	}
	runAt := now.Add(5 * time.Minute)
	scheduled, err := sched.ScheduleDispatch(ctx, schedTask.ID, runAt, domain.DispatchRequest{
		StationID: domain.StationClaude,
	})
	if err != nil {
		t.Fatalf("ScheduleDispatch: %v", err)
	}
	if scheduled.TargetHostID != "host-B" || scheduled.ScheduledDispatch == nil || scheduled.ScheduledDispatch.TargetHostID != "host-B" {
		t.Fatalf("expected ScheduleDispatch to default TargetHostID=host-B, got task=%q req=%+v", scheduled.TargetHostID, scheduled.ScheduledDispatch)
	}
	// Re-bind to host-A and tick past runAt -> host-B must skip without clearing schedule!
	_, _ = st.UpdateTask(ctx, schedTask.ID, func(cur *domain.Task) (bool, error) {
		cur.TargetHostID = "host-A"
		if cur.ScheduledDispatch != nil {
			cur.ScheduledDispatch.TargetHostID = "host-A"
		}
		return true, nil
	})
	sched.tickTaskSchedules(ctx, runAt.Add(1*time.Minute))
	afterTick, _ := st.GetTask(ctx, schedTask.ID)
	if afterTick.Status != domain.StatusInbox || afterTick.ScheduledDispatchAt == nil {
		t.Fatalf("expected host-B tickTaskSchedules to skip task bound to host-A, got status=%s schedAt=%v", afterTick.Status, afterTick.ScheduledDispatchAt)
	}

	// 2. Batch merge rejects merging subtasks when one subtask's lease is held by host-A.
	s1 := domain.Task{ID: "bm-1", SyncKey: "local:bm-1", Source: domain.SourceLocal, ExternalID: "bm-1", Title: "Sub 1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	s2 := domain.Task{ID: "bm-2", SyncKey: "local:bm-2", Source: domain.SourceLocal, ExternalID: "bm-2", Title: "Sub 2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	_ = st.SaveTask(ctx, s1)
	_ = st.SaveTask(ctx, s2)
	coord.HoldRemoteLease("task:local:bm-2", "host-A")
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{s1.ID, s2.ID},
		StationID: domain.StationClaude,
		Strategy:  "merge",
	}); err == nil {
		t.Fatalf("expected batch merge Dispatch to fail when subtask bm-2 lease is held by host-A")
	}

	// 3. DingTalk fallback poll skips gracefully when worker:dingtalk_intake is held by host-A.
	coord.HoldRemoteLease("worker:dingtalk_intake", "host-A")
	created, err := sched.dtWorker.RunFallbackPoll(ctx, false)
	if err != nil || created != 0 {
		t.Fatalf("expected RunFallbackPoll to skip gracefully when intake lease held by host-A, got created=%d err=%v", created, err)
	}
}

func TestSyncDedupAppendSubtasksRejectsRemoteOwnedOrLeased(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)
	now := time.Now().UTC()

	target := domain.Task{
		ID:            "append-host-1",
		SyncKey:       "local:append-host-1",
		Source:        domain.SourceLocal,
		ExternalID:    "append-host-1",
		Title:         "运行中的主任务",
		Status:        domain.StatusRunning,
		OwnerHostID:   "host-B",
		OwnerHostName: "Office-PC",
		StationID:     domain.StationClaude,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	subRemoteOwned := domain.Task{
		ID:            "append-sub-owned",
		SyncKey:       "local:append-sub-owned",
		Source:        domain.SourceLocal,
		ExternalID:    "append-sub-owned",
		Title:         "远端主机执行中的子任务",
		Status:        domain.StatusRunning,
		OwnerHostID:   "host-A",
		OwnerHostName: "Home-PC",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	subRemoteLeased := domain.Task{
		ID:         "append-sub-leased",
		SyncKey:    "local:append-sub-leased",
		Source:     domain.SourceLocal,
		ExternalID: "append-sub-leased",
		Title:      "远端持有租约的待办",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	for _, tk := range []domain.Task{target, subRemoteOwned, subRemoteLeased} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	// 1. Reject subtask owned & running on another host.
	if _, err := sched.AppendSubtasksToTask(ctx, target.ID, []string{subRemoteOwned.ID}, ""); err == nil || !errors.Is(err, errRemoteLeaseHeld) {
		t.Fatalf("expected AppendSubtasksToTask to reject remote-owned running subtask with errRemoteLeaseHeld, got: %v", err)
	}

	// 2. Reject inbox subtask whose task:<syncKey> lease is held by another host.
	coord.HoldRemoteLease("task:local:append-sub-leased", "host-A")
	if _, err := sched.AppendSubtasksToTask(ctx, target.ID, []string{subRemoteLeased.ID}, ""); err == nil || !errors.Is(err, errRemoteLeaseHeld) {
		t.Fatalf("expected AppendSubtasksToTask to reject remote-leased subtask with errRemoteLeaseHeld, got: %v", err)
	}

	// 3. Once the remote lease is released, AppendSubtasksToTask succeeds and releases its probe lease.
	coord.ClearLease("task:local:append-sub-leased")
	res, err := sched.AppendSubtasksToTask(ctx, target.ID, []string{subRemoteLeased.ID}, "补充说明")
	if err != nil {
		t.Fatalf("expected AppendSubtasksToTask to succeed after lease cleared, got: %v", err)
	}
	if res.Task == nil || len(res.Task.Subtasks) != 2 {
		t.Fatalf("expected target task to have 2 subtasks (host + appended), got: %+v", res.Task)
	}
	if coord.IsLeaseHeldBySelf("task:local:append-sub-leased") {
		t.Fatalf("expected probe lease on appended subtask to be released after AppendSubtasksToTask")
	}
}

func TestSyncDedupPauseTaskForSyncConflict(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, runner := newTestSchedulerWithSync(t, coord)

	var evMu sync.Mutex
	var events []string
	var conflictPayload map[string]any
	sched.onChange = func(event string, payload any) {
		evMu.Lock()
		defer evMu.Unlock()
		events = append(events, event)
		if event == "sync:conflict" {
			if m, ok := payload.(map[string]any); ok {
				conflictPayload = m
			}
		}
	}

	now := time.Now().UTC()
	task := domain.Task{
		ID:         "conflict-task-1",
		SyncKey:    "local:conflict-task-1",
		Source:     domain.SourceLocal,
		ExternalID: "conflict-task-1",
		Title:      "离线双开冲突任务",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{task.ID},
		StationID: domain.StationClaude,
	}); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}

	running, err := st.GetTask(ctx, task.ID)
	if err != nil || running == nil || running.Status != domain.StatusRunning || running.ActiveRunID == "" {
		t.Fatalf("expected task running with ActiveRunID after Dispatch, got: %+v err=%v", running, err)
	}
	if !coord.IsLeaseHeldBySelf("task:local:conflict-task-1") {
		t.Fatalf("expected task lease held by host-B while running")
	}

	runner.mu.Lock()
	sess := runner.sessions[task.ID]
	runner.mu.Unlock()
	if sess == nil {
		t.Fatalf("expected active mockSession for dispatched task")
	}

	// Trigger offline dual-run conflict circuit breaker on losing local run.
	sched.PauseTaskForSyncConflict(ctx, running.ActiveRunID, "Home-PC")

	after, err := st.GetTask(ctx, task.ID)
	if err != nil || after == nil {
		t.Fatalf("GetTask after PauseTaskForSyncConflict: %v", err)
	}
	wantPhase := "离线双开冲突已暂停（主机 Home-PC 优先）"
	if after.Status != domain.StatusPaused || after.Phase != wantPhase {
		t.Fatalf("expected StatusPaused with phase %q, got status=%s phase=%q", wantPhase, after.Status, after.Phase)
	}

	sess.mu.Lock()
	aborted := sess.aborted
	sess.mu.Unlock()
	if !aborted {
		t.Fatalf("expected active agent session to be aborted on sync conflict pause")
	}

	if coord.IsLeaseHeldBySelf("task:local:conflict-task-1") {
		t.Fatalf("expected task lease to be released on PauseTaskForSyncConflict")
	}

	coord.mu.Lock()
	var sawConflictProj bool
	for _, p := range coord.publishedRuns {
		if p.RunID == running.ActiveRunID && p.Status == domain.StatusPaused && p.ConflictPaused {
			sawConflictProj = true
		}
	}
	coord.mu.Unlock()
	if !sawConflictProj {
		t.Fatalf("expected ConflictPaused TaskRunProjection to be published")
	}

	evMu.Lock()
	hasConflictEv := false
	hasStateChanged := false
	for _, ev := range events {
		if ev == "sync:conflict" {
			hasConflictEv = true
		}
		if ev == "state:changed" {
			hasStateChanged = true
		}
	}
	cp := conflictPayload
	evMu.Unlock()
	if !hasConflictEv || !hasStateChanged {
		t.Fatalf("expected both sync:conflict and state:changed events, got %v", events)
	}
	if cp["taskId"] != task.ID || cp["runId"] != running.ActiveRunID || cp["winnerHostName"] != "Home-PC" {
		t.Fatalf("unexpected sync:conflict payload: %+v", cp)
	}

	// Verify writeback is blocked while paused for conflict.
	if _, err := sched.ReviewAccept(ctx, task.ID, true, "attempt writeback"); err == nil {
		t.Fatalf("expected ReviewAccept writeback to be blocked while task is conflict-paused")
	}
}

func TestSyncDedupPauseTaskForSyncConflictDoesNotEmitPausedOp(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	var hlcSeq uint16
	baseMs := time.Now().UTC().UnixMilli()
	st.SetSyncRecorder("host-B", func() string {
		hlcSeq++
		return store.FormatHistoricalHLC(time.UnixMilli(baseMs+int64(hlcSeq)*10), hlcSeq, "host-B")
	})

	now := time.Now().UTC()
	task := domain.Task{
		ID:         "conflict-no-echo-1",
		SyncKey:    "local:conflict-no-echo-1",
		Source:     domain.SourceLocal,
		ExternalID: "conflict-no-echo-1",
		Title:      "禁止败者覆盖胜者状态",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{task.ID},
		StationID: domain.StationClaude,
	}); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	running, err := st.GetTask(ctx, task.ID)
	if err != nil || running == nil || running.ActiveRunID == "" {
		t.Fatalf("expected running task with ActiveRunID, got %+v err=%v", running, err)
	}

	// Mark all pre-conflict ops uploaded so we can assert ZERO new ops are emitted by PauseTaskForSyncConflict!
	preOps, err := st.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps before conflict: %v", err)
	}
	var preIDs []string
	for _, op := range preOps {
		preIDs = append(preIDs, op.OpID)
	}
	if len(preIDs) > 0 {
		if err := st.MarkSyncOpsUploaded(ctx, preIDs); err != nil {
			t.Fatalf("MarkSyncOpsUploaded: %v", err)
		}
	}

	sched.PauseTaskForSyncConflict(ctx, running.ActiveRunID, "Home-PC")

	postOps, err := st.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps after conflict: %v", err)
	}
	if len(postOps) != 0 {
		t.Fatalf("expected 0 local sync_ops emitted by PauseTaskForSyncConflict (must not clobber winner), got %d: %+v", len(postOps), postOps)
	}

	coord.mu.Lock()
	sawScopedConflictProj := false
	for _, p := range coord.publishedRuns {
		if p.RunID == running.ActiveRunID && p.Status == domain.StatusPaused && p.ConflictPaused {
			sawScopedConflictProj = true
		}
	}
	coord.mu.Unlock()
	if !sawScopedConflictProj {
		t.Fatalf("expected ConflictPaused TaskRunProjection scoped to loser runID %q", running.ActiveRunID)
	}
}

func TestSyncDedupLeaseLossTriggersConflictPause(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, runner := newTestSchedulerWithSync(t, coord)
	sched.taskLeaseRenewInterval = 25 * time.Millisecond

	conflictCh := make(chan map[string]any, 2)
	sched.onChange = func(event string, payload any) {
		if event == "sync:conflict" {
			if m, ok := payload.(map[string]any); ok {
				select {
				case conflictCh <- m:
				default:
				}
			}
		}
	}

	now := time.Now().UTC()
	task := domain.Task{
		ID:         "lease-loss-task-1",
		SyncKey:    "local:lease-loss-task-1",
		Source:     domain.SourceLocal,
		ExternalID: "lease-loss-task-1",
		Title:      "租约丢失自动暂停",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{task.ID},
		StationID: domain.StationClaude,
	}); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}

	running, err := st.GetTask(ctx, task.ID)
	if err != nil || running == nil || running.Status != domain.StatusRunning {
		t.Fatalf("expected running task, got %+v err=%v", running, err)
	}
	runner.mu.Lock()
	sess := runner.sessions[task.ID]
	runner.mu.Unlock()

	// Simulate lease loss via mailbox.ErrPreconditionFailed on RenewLease!
	coord.mu.Lock()
	coord.renewErr = fmt.Errorf("renew failed: %w", mailbox.ErrPreconditionFailed)
	coord.mu.Unlock()

	select {
	case cp := <-conflictCh:
		if cp["taskId"] != task.ID || cp["runId"] != running.ActiveRunID {
			t.Fatalf("unexpected conflict payload: %+v", cp)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for lease loss to trigger PauseTaskForSyncConflict")
	}

	after, err := st.GetTask(ctx, task.ID)
	if err != nil || after == nil || after.Status != domain.StatusPaused {
		t.Fatalf("expected task paused after lease loss, got %+v err=%v", after, err)
	}
	if sess != nil {
		sess.mu.Lock()
		aborted := sess.aborted
		sess.mu.Unlock()
		if !aborted {
			t.Fatalf("expected live session aborted on lease loss")
		}
	}
}

func TestSyncDedupPreferIntakeHostYield(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newTestSchedulerWithSync(t, coord)

	// Configure a short yield delay to verify interruptible yield behavior deterministically.
	sched.dtWorker.intakeYieldDelay = 80 * time.Millisecond

	// 1. Default PreferIntakeHost=false yields before acquiring and respects ctx cancellation.
	cancelCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if won := sched.dtWorker.acquireOrRenewIntakeLease(cancelCtx); won {
		t.Fatalf("expected non-preferred host to abort during interruptible yield when ctx expires")
	}

	// 2. When PreferIntakeHost=true, acquisition proceeds immediately without yielding.
	_, err := st.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
		sc := cfg.EffectiveSyncConfig()
		sc.Enabled = true
		sc.PreferIntakeHost = true
		cfg.Sync = &sc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	fastCtx, fastCancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer fastCancel()
	start := time.Now()
	if won := sched.dtWorker.acquireOrRenewIntakeLease(fastCtx); !won {
		t.Fatalf("expected PreferIntakeHost=true to acquire intake lease immediately without yielding")
	}
	if elapsed := time.Since(start); elapsed >= 60*time.Millisecond {
		t.Fatalf("expected immediate acquisition for PreferIntakeHost=true, took %v", elapsed)
	}
}
