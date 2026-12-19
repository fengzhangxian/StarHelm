package scheduler

import (
	"context"
	"os"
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
)

type multiHostPollMockAdapter struct {
	id            string
	fetchCalls    atomic.Int32
	commentCalls  atomic.Int32
	closeCalls    atomic.Int32
	splitCalls    atomic.Int32
	remoteComms   []domain.TaskComment
	resolvedID    string
	resolvedName  string
}

func (a *multiHostPollMockAdapter) ID() string   { return a.id }
func (a *multiHostPollMockAdapter) Name() string { return a.id }
func (a *multiHostPollMockAdapter) FetchOpen(_ context.Context, _ domain.AppSettings) (sources.FetchResult, error) {
	a.fetchCalls.Add(1)
	return sources.FetchResult{Complete: false}, nil
}
func (a *multiHostPollMockAdapter) Writeback(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string) (string, error) {
	return "", nil
}
func (a *multiHostPollMockAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) (domain.Task, error) {
	return t, nil
}
func (a *multiHostPollMockAdapter) UpdateRemoteTask(_ context.Context, _ domain.AppSettings, _ domain.Task) error {
	return nil
}
func (a *multiHostPollMockAdapter) FetchComments(_ context.Context, _ domain.AppSettings, _ domain.Task) ([]domain.TaskComment, error) {
	a.commentCalls.Add(1)
	return append([]domain.TaskComment(nil), a.remoteComms...), nil
}
func (a *multiHostPollMockAdapter) AddComment(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string) (domain.TaskComment, error) {
	return domain.TaskComment{}, nil
}
func (a *multiHostPollMockAdapter) FetchTaskMeta(_ context.Context, _ domain.AppSettings, _ domain.Task) (domain.TaskRemoteMeta, error) {
	return domain.TaskRemoteMeta{}, nil
}
func (a *multiHostPollMockAdapter) CloseRemoteTask(_ context.Context, _ domain.AppSettings, _ domain.Task, _, targetStatusID, targetStatusName string) (string, string, error) {
	a.closeCalls.Add(1)
	rID := a.resolvedID
	if rID == "" {
		rID = targetStatusID
	}
	rName := a.resolvedName
	if rName == "" {
		rName = targetStatusName
	}
	return rID, rName, nil
}
type multiHostYunxiaoSplitMockAdapter struct {
	*multiHostPollMockAdapter
}

func (a *multiHostYunxiaoSplitMockAdapter) FetchSplitContext(_ context.Context, _ domain.AppSettings, _ domain.Task) sources.YunxiaoSplitContext {
	return sources.YunxiaoSplitContext{}
}
func (a *multiHostYunxiaoSplitMockAdapter) CreateLinkedSubWorkItem(_ context.Context, _ domain.AppSettings, _ domain.Task, _ sources.CreateLinkedWorkItemRequest) (sources.CreateLinkedWorkItemResult, error) {
	return sources.CreateLinkedWorkItemResult{}, nil
}
func (a *multiHostYunxiaoSplitMockAdapter) LinkWorkItemDependency(_ context.Context, _ domain.AppSettings, _, _, _ string) error {
	return nil
}
func (a *multiHostYunxiaoSplitMockAdapter) RefreshSplitChildrenStatuses(_ context.Context, _ domain.AppSettings, _ string, _ []domain.SplitChildRecord) map[string]sources.SplitChildStatusUpdate {
	a.splitCalls.Add(1)
	return nil
}

func newMultiHostTestScheduler(t *testing.T, coord *mockSyncCoord, adapters ...sources.SourceAdapter) (*Scheduler, *store.Store, *mockRunner) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := agents.NewRegistry()
	runner := &mockRunner{id: domain.StationClaude}
	reg.Register(runner)

	sched := New(st, probe.New(), sources.NewSyncer(st, adapters...), reg, &mockNotifier{}, nil)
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

func TestMultiHostPollLeasesPreventDuplicatePollsButAllowManualSync(t *testing.T) {
	ctx := context.Background()
	dida := &multiHostPollMockAdapter{id: "dida365"}
	yx := &multiHostYunxiaoSplitMockAdapter{
		multiHostPollMockAdapter: &multiHostPollMockAdapter{
			id: "yunxiao",
			remoteComms: []domain.TaskComment{
				{ID: "yx-c-1", Author: "张三", Content: "请确认一下"},
			},
		},
	}
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coord, dida, yx)

	cfg := domain.DefaultSettings()
	cfg.Features = &domain.FeatureFlags{Dida365: true, YunxiaoSource: true}
	cfg.YunxiaoToken = "fake-token"
	cfg.YunxiaoOrgID = "org-1"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "yx-open-1",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org-1",
		ExternalID:  "YX-101",
		Title:       "云效测试任务",
		Status:      domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch-1", Title: "子单1", YunxiaoID: "YX-102", YunxiaoOrgID: "org-1"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Another host holds all 4 background worker leases -> background polls must silently skip.
	coord.HoldRemoteLease("worker:dida365_poll", "host-A")
	coord.HoldRemoteLease("worker:yunxiao_poll", "host-A")
	coord.HoldRemoteLease("worker:yunxiao_comments", "host-A")
	coord.HoldRemoteLease("worker:split_refresh", "host-A")

	sched.SyncSourceByID(ctx, "dida365")
	sched.SyncSourceByID(ctx, "yunxiao")
	sched.CheckYunxiaoComments(ctx)
	sched.refreshTrackedSplitParentsBackground(ctx)

	if dida.fetchCalls.Load() != 0 {
		t.Fatalf("expected dida365 background poll skipped while host-A holds lease, got %d", dida.fetchCalls.Load())
	}
	if yx.fetchCalls.Load() != 0 {
		t.Fatalf("expected yunxiao background poll skipped while host-A holds lease, got %d", yx.fetchCalls.Load())
	}
	if yx.commentCalls.Load() != 0 {
		t.Fatalf("expected yunxiao comment poll skipped while host-A holds lease, got %d", yx.commentCalls.Load())
	}
	if yx.splitCalls.Load() != 0 {
		t.Fatalf("expected split refresh skipped while host-A holds lease, got %d", yx.splitCalls.Load())
	}

	// 2. Manual SyncSources ("立即同步") MUST NOT be blocked by background worker leases!
	sched.SyncSources(ctx)
	if dida.fetchCalls.Load() != 1 || yx.fetchCalls.Load() != 1 {
		t.Fatalf("expected manual SyncSources to bypass worker leases (dida=%d, yx=%d)", dida.fetchCalls.Load(), yx.fetchCalls.Load())
	}

	// Wait briefly for the async goroutines launched by SyncSources (comments + split refresh).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (yx.commentCalls.Load() < 1 || yx.splitCalls.Load() < 1) {
		time.Sleep(15 * time.Millisecond)
	}
	if yx.commentCalls.Load() < 1 || yx.splitCalls.Load() < 1 {
		t.Fatalf("expected manual SyncSources to refresh Yunxiao comments & split children even when remote holds worker leases (comm=%d split=%d)", yx.commentCalls.Load(), yx.splitCalls.Load())
	}

	// 3. Once host-A releases leases, host-B acquires them and executes background polls normally.
	coord.ClearLease("worker:dida365_poll")
	coord.ClearLease("worker:yunxiao_poll")
	coord.ClearLease("worker:yunxiao_comments")
	coord.ClearLease("worker:split_refresh")

	prevDida := dida.fetchCalls.Load()
	prevYX := yx.fetchCalls.Load()
	prevComm := yx.commentCalls.Load()
	prevSplit := yx.splitCalls.Load()

	sched.SyncSourceByID(ctx, "dida365")
	sched.SyncSourceByID(ctx, "yunxiao")
	sched.CheckYunxiaoComments(ctx)
	sched.refreshTrackedSplitParentsBackground(ctx)

	if dida.fetchCalls.Load() != prevDida+1 {
		t.Fatalf("expected dida365 poll after lease free, delta=%d", dida.fetchCalls.Load()-prevDida)
	}
	if yx.fetchCalls.Load() != prevYX+1 {
		t.Fatalf("expected yunxiao poll after lease free, delta=%d", yx.fetchCalls.Load()-prevYX)
	}
	if yx.commentCalls.Load() < prevComm+1 {
		t.Fatalf("expected yunxiao comments poll after lease free, delta=%d", yx.commentCalls.Load()-prevComm)
	}
	if yx.splitCalls.Load() < prevSplit+1 {
		t.Fatalf("expected split refresh after lease free, delta=%d", yx.splitCalls.Load()-prevSplit)
	}
	if !coord.IsLeaseHeldBySelf("worker:dida365_poll") || !coord.IsLeaseHeldBySelf("worker:yunxiao_poll") ||
		!coord.IsLeaseHeldBySelf("worker:yunxiao_comments") || !coord.IsLeaseHeldBySelf("worker:split_refresh") {
		t.Fatalf("expected host-B to retain worker leases after winning background polls")
	}
}

func TestMultiHostCloseRemoteTaskLeaseAndIdempotency(t *testing.T) {
	ctx := context.Background()
	yx := &multiHostPollMockAdapter{
		id:           "yunxiao",
		resolvedID:   "100014",
		resolvedName: "已完成",
	}
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coord, yx)

	now := time.Now().UTC()
	task := domain.Task{
		ID:          "yx-close-1",
		SyncKey:     "yunxiao:org-1:YX-777",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org-1",
		ExternalID:  "YX-777",
		Title:       "双机并发关单保护",
		Status:      domain.StatusReview,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. While host-A holds wb_close:<syncKey>, host-B's concurrent CloseTaskWithStatus is blocked.
	leaseName := "wb_close:" + task.SyncKey
	coord.HoldRemoteLease(leaseName, "host-A")
	if err := sched.CloseTaskWithStatus(ctx, task.ID, "已修复", true, "100014", "已完成"); err == nil {
		t.Fatalf("expected CloseTaskWithStatus to fail while host-A holds %s", leaseName)
	}
	if yx.closeCalls.Load() != 0 {
		t.Fatalf("expected 0 remote close calls when blocked by lease, got %d", yx.closeCalls.Load())
	}

	// 2. Once lease is free, host-B acquires it, closes remote once, writes ledger, and releases the short lease.
	coord.ClearLease(leaseName)
	if err := sched.CloseTaskWithStatus(ctx, task.ID, "已修复", true, "100014", "已完成"); err != nil {
		t.Fatalf("CloseTaskWithStatus: %v", err)
	}
	if yx.closeCalls.Load() != 1 {
		t.Fatalf("expected 1 remote close call, got %d", yx.closeCalls.Load())
	}
	if coord.IsLeaseHeldBySelf(leaseName) {
		t.Fatalf("expected short lease %s to be released immediately after CloseRemoteTask", leaseName)
	}

	// 3. Re-closing with identical status & note hits writeback_ledger and does NOT invoke remote adapter again.
	if err := sched.CloseTaskWithStatus(ctx, task.ID, "已修复", true, "100014", "已完成"); err != nil {
		t.Fatalf("idempotent re-close: %v", err)
	}
	if yx.closeCalls.Load() != 1 {
		t.Fatalf("expected idempotent re-close to skip remote call (still 1), got %d", yx.closeCalls.Load())
	}
}

func TestMultiHostSendDingTalkReplyLeaseDedupAndCrossHostComment(t *testing.T) {
	ctx := context.Background()
	yx := &multiHostPollMockAdapter{
		id: "yunxiao",
		remoteComms: []domain.TaskComment{
			{ID: "yx-remote-1", Author: "测试同学", Content: "帮忙看一下"},
		},
	}
	coord := newMockSyncCoord("host-A", "MacBook-Pro")
	sched, st, _ := newMultiHostTestScheduler(t, coord, yx)

	cfg := domain.DefaultSettings()
	cfg.YunxiaoToken = "fake-token"
	cfg.YunxiaoOrgID = "org-1"
	_ = st.SaveSettings(ctx, cfg)

	var sendCalls atomic.Int32
	sched.sendDingTalkReplyFn = func(_ context.Context, _ domain.AppSettings, req domain.DingTalkReplyRequest, _ func(string) error) (domain.DingTalkReplyResult, error) {
		sendCalls.Add(1)
		return domain.DingTalkReplyResult{
			Sent:      true,
			Method:    "dws_group_reply",
			Target:    req.Target,
			Message:   "已发送",
			MessageID: "msg-out-99",
		}, nil
	}

	now := time.Now().UTC()
	task := domain.Task{
		ID:          "dt-task-1",
		SyncKey:     "yunxiao:org-1:YX-321",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org-1",
		ExternalID:  "YX-321",
		Title:       "钉钉回复去重测试",
		Status:      domain.StatusReview,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	req := domain.DingTalkReplyRequest{
		TaskID:     task.ID,
		TargetMode: "group",
		Target:     "研发群",
		RefMsgID:   "msg-in-123",
		Content:    "已修复，请测试环境验证",
	}

	// 1. Blocked while another host holds dt_reply:<taskSyncKey>.
	leaseKey := "dt_reply:" + task.SyncKey
	coord.HoldRemoteLease(leaseKey, "host-B")
	if _, err := sched.SendDingTalkReply(ctx, req, nil); err == nil {
		t.Fatalf("expected SendDingTalkReply blocked while host-B holds %s", leaseKey)
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("expected 0 sends while lease held by host-B, got %d", sendCalls.Load())
	}

	// 2. Lease free -> sends once, releases lease, records writeback_ledger, and appends cross-host synced Task.Comments.
	coord.ClearLease(leaseKey)
	res1, err := sched.SendDingTalkReply(ctx, req, nil)
	if err != nil {
		t.Fatalf("first SendDingTalkReply: %v", err)
	}
	if !res1.Sent || sendCalls.Load() != 1 {
		t.Fatalf("expected 1 successful send, got sent=%v calls=%d", res1.Sent, sendCalls.Load())
	}
	if coord.IsLeaseHeldBySelf(leaseKey) {
		t.Fatalf("expected %s short lease to be released after send", leaseKey)
	}

	// 3. Duplicate send (same taskSyncKey, refMsgId, content) is idempotently skipped!
	res2, err := sched.SendDingTalkReply(ctx, req, nil)
	if err != nil {
		t.Fatalf("second SendDingTalkReply: %v", err)
	}
	if !res2.Sent || res2.Method != "idempotent_skip" || sendCalls.Load() != 1 {
		t.Fatalf("expected idempotent_skip on duplicate reply, got res=%+v calls=%d", res2, sendCalls.Load())
	}

	// 4. Cross-host synced comment is present on Task.Comments with host name.
	gotTask, err := st.GetTask(ctx, task.ID)
	if err != nil || gotTask == nil {
		t.Fatalf("GetTask: %v", err)
	}
	foundDTReplyComment := false
	for _, c := range gotTask.Comments {
		if c.Source == "dingtalk_reply" && strings.Contains(c.Content, "MacBook-Pro") && strings.Contains(c.Content, "已修复") {
			foundDTReplyComment = true
			break
		}
	}
	if !foundDTReplyComment {
		t.Fatalf("expected cross-host synced dingtalk_reply comment on Task.Comments, got %+v", gotTask.Comments)
	}

	// 5. Subsequent CheckYunxiaoComments must preserve the dingtalk_reply comment alongside remote comments.
	sched.CheckYunxiaoComments(ctx)
	gotTask, _ = st.GetTask(ctx, task.ID)
	hasDT, hasRemote := false, false
	for _, c := range gotTask.Comments {
		if c.Source == "dingtalk_reply" {
			hasDT = true
		}
		if c.ID == "yx-remote-1" {
			hasRemote = true
		}
	}
	if !hasDT || !hasRemote {
		t.Fatalf("expected CheckYunxiaoComments to preserve dingtalk_reply comment and merge remote comments, got %+v", gotTask.Comments)
	}
}

func TestMultiHostDevOpsDoesNotClearRemoteOwnerFiles(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coord)

	remoteFiles := []domain.FileChange{
		{Path: "internal/sync/engine.go", Add: "+42", Del: "-7"},
		{Path: "internal/scheduler/scheduler.go", Add: "+15", Del: "-2"},
	}
	now := time.Now().UTC()

	// Case 1: Task owned by host-A whose WorkspacePath does not exist on host-B.
	nonExistentWS := filepath.Join(t.TempDir(), "missing-remote-worktree")
	tMissing := domain.Task{
		ID:            "remote-files-1",
		Source:        domain.SourceLocal,
		ExternalID:    "remote-files-1",
		Title:         "A机改动文件清单保护（无目录）",
		Status:        domain.StatusReview,
		OwnerHostID:   "host-A",
		OwnerHostName: "Home-PC",
		WorkspacePath: nonExistentWS,
		Files:         remoteFiles,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.SaveTask(ctx, tMissing); err != nil {
		t.Fatalf("SaveTask tMissing: %v", err)
	}

	files1, _, err := sched.RefreshTaskGitChanges(ctx, tMissing.ID, true)
	if err != nil {
		t.Fatalf("RefreshTaskGitChanges(force=true): %v", err)
	}
	if len(files1) != 2 {
		t.Fatalf("expected returned files preserved (2), got %d", len(files1))
	}
	got1, _ := st.GetTask(ctx, tMissing.ID)
	if len(got1.Files) != 2 || got1.Files[0].Path != remoteFiles[0].Path {
		t.Fatalf("expected persisted remote Files preserved after RefreshTaskGitChanges, got %+v", got1.Files)
	}

	if _, err := sched.GetTaskDevOpsStatus(ctx, tMissing.ID, true); err != nil {
		t.Fatalf("GetTaskDevOpsStatus(force=true): %v", err)
	}
	got1, _ = st.GetTask(ctx, tMissing.ID)
	if len(got1.Files) != 2 {
		t.Fatalf("expected persisted remote Files preserved after GetTaskDevOpsStatus, got %+v", got1.Files)
	}

	// Case 2: Task owned by host-A where host-B happens to have an existing clean directory at the same path.
	existingCleanDir := filepath.Join(t.TempDir(), "clean-dir")
	if err := os.MkdirAll(existingCleanDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	tClean := domain.Task{
		ID:            "remote-files-2",
		Source:        domain.SourceLocal,
		ExternalID:    "remote-files-2",
		Title:         "A机改动文件清单保护（同名空目录）",
		Status:        domain.StatusReview,
		OwnerHostID:   "host-A",
		OwnerHostName: "Home-PC",
		WorkspacePath: existingCleanDir,
		Files:         remoteFiles,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.SaveTask(ctx, tClean); err != nil {
		t.Fatalf("SaveTask tClean: %v", err)
	}
	if _, _, err := sched.RefreshTaskGitChanges(ctx, tClean.ID, true); err != nil {
		t.Fatalf("RefreshTaskGitChanges clean dir: %v", err)
	}
	got2, _ := st.GetTask(ctx, tClean.ID)
	if len(got2.Files) != 2 {
		t.Fatalf("expected remote owner Files NOT cleared even when clean local dir exists, got %+v", got2.Files)
	}
}

func TestMultiHostAbortLocalRunIfActivePreservesRemoteTerminalState(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-A", "Home-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coord)

	terminalStates := []domain.TaskStatus{
		domain.StatusDone,
		domain.StatusCancelled,
		domain.StatusArchived,
		domain.StatusShelved,
	}

	for _, termStatus := range terminalStates {
		t.Run(string(termStatus), func(t *testing.T) {
			taskID := "abort-local-" + string(termStatus)
			syncKey := "local:" + taskID
			now := time.Now().UTC()
			if err := st.SaveTask(ctx, domain.Task{
				ID:          taskID,
				SyncKey:     syncKey,
				Source:      domain.SourceLocal,
				ExternalID:  taskID,
				Title:       "远端终态测试 " + string(termStatus),
				Status:      termStatus,
				Phase:       "远端已更新为 " + string(termStatus),
				OwnerHostID: "host-B",
				CreatedAt:   now,
				UpdatedAt:   now,
			}); err != nil {
				t.Fatalf("SaveTask: %v", err)
			}

			// Simulate stale local running session, PTY, and held task:<syncKey> lease on host-A.
			sess := &mockSession{sid: "sess-" + taskID}
			ptyH := &mockNativePTYHandle{sid: "pty-" + taskID, alive: true, plain: "running output"}
			leaseName := "task:" + syncKey
			tok, won, err := coord.AcquireLease(ctx, leaseName, "run-"+taskID, 90*time.Second)
			if err != nil || !won || tok == nil {
				t.Fatalf("AcquireLease: won=%v err=%v", won, err)
			}

			sched.mu.Lock()
			sched.sessions[taskID] = sess
			sched.activeRunID[taskID] = "run-" + taskID
			sched.livePTYs[taskID] = ptyH
			sched.taskLeases[taskID] = tok
			sched.mu.Unlock()

			sched.AbortLocalRunIfActive(ctx, taskID)

			// 1. Session aborted & PTY gracefully closed.
			sess.mu.Lock()
			wasAborted := sess.aborted
			sess.mu.Unlock()
			if !wasAborted {
				t.Fatalf("expected local session handle to be aborted")
			}
			ptyH.mu.Lock()
			ptyClosed := ptyH.gracefulQuit
			ptyH.mu.Unlock()
			if ptyClosed != 1 {
				t.Fatalf("expected managed PTY GracefulQuit called once, got %d", ptyClosed)
			}

			// 2. In-memory run maps cleared & distributed task lease released.
			sched.mu.Lock()
			_, hasSess := sched.sessions[taskID]
			_, hasRun := sched.activeRunID[taskID]
			_, hasPTY := sched.livePTYs[taskID]
			sched.mu.Unlock()
			if hasSess || hasRun || hasPTY {
				t.Fatalf("expected local run maps cleared (sess=%v run=%v pty=%v)", hasSess, hasRun, hasPTY)
			}
			if coord.IsLeaseHeldBySelf(leaseName) {
				t.Fatalf("expected lease %s to be released", leaseName)
			}

			// 3. Remote terminal status & phase in SQLite MUST remain untouched!
			got, err := st.GetTask(ctx, taskID)
			if err != nil || got == nil {
				t.Fatalf("GetTask: %v", err)
			}
			if got.Status != termStatus {
				t.Fatalf("expected remote terminal status %s preserved, got %s", termStatus, got.Status)
			}
			if got.Phase != "远端已更新为 "+string(termStatus) {
				t.Fatalf("expected remote phase preserved, got %q", got.Phase)
			}
		})
	}

	// Safe no-op when task is not active locally (including deleted task IDs).
	sched.AbortLocalRunIfActive(ctx, "non-existent-task-id")
}

func TestMultiHostCrossHostDependencyTriggerLeaseAndOwnership(t *testing.T) {
	ctx := context.Background()
	coord := newMockSyncCoord("host-B", "Office-PC")
	sched, st, _ := newMultiHostTestScheduler(t, coord)

	now := time.Now().UTC()
	// Predecessor ran on host-A, then user closes it from host-B.
	pred := domain.Task{
		ID:          "pred-on-A",
		SyncKey:     "local:pred-on-A",
		Source:      domain.SourceLocal,
		ExternalID:  "pred-on-A",
		Title:       "A机上游任务",
		Status:      domain.StatusDone,
		StationID:   domain.StationClaude,
		OwnerHostID: "host-A",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	depUnassigned := domain.Task{
		ID:                "dep-unassigned",
		SyncKey:           "local:dep-unassigned",
		Source:            domain.SourceLocal,
		ExternalID:        "dep-unassigned",
		Title:             "未分配归属的下游",
		Status:            domain.StatusInbox,
		DependsOnTaskID:   pred.ID,
		AutoDispatchOnDep: true,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	depOwnedByB := domain.Task{
		ID:                "dep-owned-B",
		SyncKey:           "local:dep-owned-B",
		Source:            domain.SourceLocal,
		ExternalID:        "dep-owned-B",
		Title:             "归属B机的下游",
		Status:            domain.StatusInbox,
		OwnerHostID:       "host-B",
		DependsOnTaskID:   pred.ID,
		AutoDispatchOnDep: true,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	depOwnedByC := domain.Task{
		ID:                "dep-owned-C",
		SyncKey:           "local:dep-owned-C",
		Source:            domain.SourceLocal,
		ExternalID:        "dep-owned-C",
		Title:             "归属C机的下游",
		Status:            domain.StatusInbox,
		OwnerHostID:       "host-C",
		DependsOnTaskID:   pred.ID,
		AutoDispatchOnDep: true,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	for _, tk := range []domain.Task{pred, depUnassigned, depOwnedByB, depOwnedByC} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	// 1. If host-A holds dep_trigger:<syncKey> for dep-owned-B, host-B skips triggering it.
	coord.HoldRemoteLease("dep_trigger:"+depOwnedByB.SyncKey, "host-A")
	sched.TriggerDependentTasks(ctx, pred.ID)
	gotB, _ := st.GetTask(ctx, depOwnedByB.ID)
	if gotB.Status != domain.StatusInbox {
		t.Fatalf("expected dep-owned-B skipped while host-A holds dep_trigger lease, got %s", gotB.Status)
	}

	// 2. Once lease is free, even without explicit close context, dep-owned-B (owned by host-B) IS triggered
	// even though predecessor was owned by host-A!
	coord.ClearLease("dep_trigger:" + depOwnedByB.SyncKey)
	sched.TriggerDependentTasks(ctx, pred.ID)
	gotB, _ = st.GetTask(ctx, depOwnedByB.ID)
	if gotB.Status != domain.StatusRunning {
		t.Fatalf("expected dep-owned-B to auto-dispatch on host-B despite pred owned by host-A, got %s", gotB.Status)
	}
	if coord.IsLeaseHeldBySelf("dep_trigger:" + depOwnedByB.SyncKey) {
		t.Fatalf("expected dep_trigger short lease to be released after dispatch")
	}

	// 3. When user explicitly closes pred on host-B, unassigned dep-unassigned IS triggered,
	// while dep-owned-C (owned by another host) is NOT stolen.
	sched.TriggerDependentTasks(withExplicitLocalDepTrigger(ctx), pred.ID)
	gotUnassigned, _ := st.GetTask(ctx, depUnassigned.ID)
	if gotUnassigned.Status != domain.StatusRunning {
		t.Fatalf("expected dep-unassigned to auto-dispatch when user explicitly closes pred on host-B, got %s", gotUnassigned.Status)
	}
	gotC, _ := st.GetTask(ctx, depOwnedByC.ID)
	if gotC.Status != domain.StatusInbox {
		t.Fatalf("expected dep-owned-C (owned by host-C) NOT stolen by host-B, got %s", gotC.Status)
	}

	// Verify dep_trigger lease was actually requested & released.
	coord.mu.Lock()
	sawDepLease := false
	for _, k := range coord.acquiredLog {
		if k == "dep_trigger:"+depUnassigned.SyncKey {
			sawDepLease = true
			break
		}
	}
	coord.mu.Unlock()
	if !sawDepLease {
		t.Fatalf("expected dep_trigger:%s lease to be acquired during TriggerDependentTasks", depUnassigned.SyncKey)
	}
}
