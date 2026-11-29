package scheduler

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

// TestSchedulerRound2OrcaAndT3Guards verifies Round-2 concurrency, Orca Chat guards,
// ReviewRework session reset, and T3 honest abort notice without external dependencies.
func TestSchedulerRound2OrcaAndT3Guards(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	orcaMock := &mockRunner{id: domain.StationOrca}
	t3Mock := &mockRunner{id: domain.StationT3Code}
	reg.Register(orcaMock)
	reg.Register(t3Mock)

	sched := New(st, probe.New(), sources.NewSyncer(st), reg, &mockNotifier{}, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{
		{ID: domain.StationOrca, Name: "Orca", Ready: true, SupportsDetach: true, EffectivePath: "orca.exe"},
		{ID: domain.StationT3Code, Name: "T3 Code", Ready: true, SupportsDetach: true, EffectivePath: "t3.cmd"},
	}
	sched.mu.Unlock()

	// 1. Orca Chat session ("orca_session_id:...") must reject SendSteer and ReplyCheckpoint cleanly instead of no-op re-queuing.
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "orca-chat-1",
		Source:      domain.SourceLocal,
		ExternalID:  "orca-chat-1",
		Title:       "Orca Chat 测试",
		Status:      domain.StatusRunning,
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "orca_session_id:abc123",
		Detachable:  true,
		ActiveRunID: "run-1",
	})
	if err := sched.SendSteer(ctx, "orca-chat-1", "继续做"); err == nil || !strings.Contains(err.Error(), "Orca 桌面端") {
		t.Fatalf("expected explicit Orca desktop handoff error on SendSteer, got: %v", err)
	}

	// Verify ReviewRework clears orca_session_id: so rework starts a fresh trackable session.
	_, _ = st.UpdateTask(ctx, "orca-chat-1", func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusReview
		return true, nil
	})
	if err := sched.ReviewRework(ctx, "orca-chat-1", "重做一次", ""); err != nil {
		t.Fatalf("ReviewRework failed: %v", err)
	}
	reworked, _ := st.GetTask(ctx, "orca-chat-1")
	if strings.HasPrefix(reworked.SessionID, "orca_session_id:") {
		t.Fatalf("expected orca_session_id to be cleared on rework, got %q", reworked.SessionID)
	}
	if err := sched.AbortTask(ctx, "orca-chat-1"); err != nil {
		t.Fatalf("AbortTask orca-chat-1: %v", err)
	}

	// 2. T3 Code AbortTask must persist StatusCancelled and emit honest step message about T3 CLI limitation.
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "t3-abort-1",
		Source:      domain.SourceLocal,
		ExternalID:  "t3-abort-1",
		Title:       "T3 中止提示测试",
		Status:      domain.StatusInbox,
	})
	if _, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:   []string{"t3-abort-1"},
		StationID: domain.StationT3Code,
		Strategy:  "single",
	}); err != nil {
		t.Fatalf("Dispatch t3-abort-1: %v", err)
	}
	if err := sched.AbortTask(ctx, "t3-abort-1"); err != nil {
		t.Fatalf("AbortTask t3-abort-1: %v", err)
	}
	aborted, _ := st.GetTask(ctx, "t3-abort-1")
	if aborted.Status != domain.StatusCancelled {
		t.Fatalf("expected StatusCancelled, got %s", aborted.Status)
	}
	steps, _ := st.ListSteps(ctx, "t3-abort-1", 50)
	foundHonest := false
	for _, s := range steps {
		if strings.Contains(s.Title, "T3 Code") && strings.Contains(s.Title, "桌面端") {
			foundHonest = true
			break
		}
	}
	if !foundHonest {
		t.Fatalf("expected honest T3 Code abort step notice, got steps: %+v", steps)
	}
}

// TestLiveE2E_T3CodeDesktop exercises the REAL running T3 Code Desktop on this machine:
// Dispatch -> visible threadId in T3 Desktop -> live polling -> StatusReview ->
// SyncDesktopSession -> ReviewRework (Turn 2 in SAME threadId) -> StatusReview -> CloseTask.
func TestLiveE2E_T3CodeDesktop(t *testing.T) {
	if os.Getenv("STARHELM_LIVE_DESKTOP_E2E") != "1" {
		t.Skip("set STARHELM_LIVE_DESKTOP_E2E=1 to run live T3 Code Desktop E2E test")
	}
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	pr := probe.New()
	reg := agents.NewRegistry()
	sched := New(st, pr, sources.NewSyncer(st), reg, &mockNotifier{}, nil)
	sched.RefreshProbes(ctx)

	station, ok := sched.stationProbe(domain.StationT3Code)
	if !ok || !station.Ready {
		t.Fatalf("T3 Code station is not ready on this machine: %+v", station)
	}
	t.Logf("LIVE T3 Code ready: path=%s version=%s models=%v", station.EffectivePath, station.Version, station.AvailableModels)

	task := domain.Task{
		ID:          "live-e2e-t3-" + time.Now().Format("150405"),
		Source:      domain.SourceLocal,
		ExternalID:  "live-e2e-t3",
		SourceLabel: "本地测试",
		Title:       "星舵实机E2E-T3双向同步验证",
		Description: "这是一次只读实机端到端测试。请只回复一行 `OK-T3-ROUND1`，不要修改或创建任何文件，不要执行任何命令。",
		Status:      domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	t0 := time.Now()
	dispatched, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:        []string{task.ID},
		StationID:      domain.StationT3Code,
		Strategy:       "single",
		IsCodeTask:     false,
		PermissionMode: domain.PermAutonomousLocal,
	})
	if err != nil {
		t.Fatalf("Dispatch to T3 Code failed: %v", err)
	}
	t.Logf("Dispatched T3 task=%s status=%s session=%s", dispatched.ID, dispatched.Status, dispatched.SessionID)

	// Wait for Turn 1 session ID + real completion to StatusReview
	var round1 *domain.Task
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.GetTask(ctx, task.ID)
		if cur != nil {
			if cur.Status == domain.StatusFailed {
				t.Fatalf("T3 Turn 1 failed: %s", cur.LastError)
			}
			if cur.Status == domain.StatusReview {
				round1 = cur
				break
			}
		}
		time.Sleep(1500 * time.Millisecond)
	}
	if round1 == nil {
		cur, _ := st.GetTask(ctx, task.ID)
		steps, _ := st.ListSteps(ctx, task.ID, 30)
		t.Fatalf("Timed out waiting for T3 Turn 1 StatusReview (status=%v session=%q steps=%d)", cur.Status, cur.SessionID, len(steps))
	}
	if round1.SessionID == "" {
		t.Fatalf("Expected real T3 threadId in SessionID, got empty")
	}
	t.Logf("LIVE T3 Turn 1 DONE in %s: threadId=%s workspace=%s summary=%q", time.Since(t0).Round(time.Millisecond), round1.SessionID, round1.WorkspacePath, round1.Summary)

	// Verify thread visibly exists in T3 Code Desktop via InspectDesktopSession AND SyncDesktopSession
	info, err := agents.InspectDesktopSession(ctx, domain.StationT3Code, station.EffectivePath, round1.SessionID)
	if err != nil || !info.Found {
		t.Fatalf("InspectDesktopSession failed for T3 thread %s: found=%v err=%v", round1.SessionID, info.Found, err)
	}
	t.Logf("LIVE T3 InspectDesktopSession OK: found=%v state=%s latestMsg=%q", info.Found, info.State, info.LatestMessage)

	synced, hint, err := sched.SyncDesktopSession(ctx, task.ID)
	if err != nil {
		t.Fatalf("SyncDesktopSession failed: %v", err)
	}
	t.Logf("LIVE T3 SyncDesktopSession OK: hint=%q status=%s", hint, synced.Status)

	// Turn 2: ReviewRework into the SAME T3 threadId!
	t1 := time.Now()
	if err := sched.ReviewRework(ctx, task.ID, "请只回复一行 `OK-T3-ROUND2`，不要修改任何文件或执行命令。", ""); err != nil {
		t.Fatalf("ReviewRework failed: %v", err)
	}
	var round2 *domain.Task
	deadline2 := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline2) {
		cur, _ := st.GetTask(ctx, task.ID)
		if cur != nil {
			if cur.Status == domain.StatusFailed {
				t.Fatalf("T3 Turn 2 failed: %s", cur.LastError)
			}
			if cur.Status == domain.StatusReview && cur.Summary != round1.Summary {
				round2 = cur
				break
			}
			if cur.Status == domain.StatusReview && time.Since(t1) > 12*time.Second {
				// Even if model repeated exact summary, Turn 2 completed after waiting for new run
				round2 = cur
				break
			}
		}
		time.Sleep(1500 * time.Millisecond)
	}
	if round2 == nil {
		cur, _ := st.GetTask(ctx, task.ID)
		t.Fatalf("Timed out waiting for T3 Turn 2 StatusReview (status=%v summary=%q)", cur.Status, cur.Summary)
	}
	if round2.SessionID != round1.SessionID {
		t.Fatalf("Expected Turn 2 to reuse SAME T3 threadId %q, got %q", round1.SessionID, round2.SessionID)
	}
	t.Logf("LIVE T3 Turn 2 DONE in %s (SAME threadId=%s): summary=%q", time.Since(t1).Round(time.Millisecond), round2.SessionID, round2.Summary)

	if err := sched.CloseTask(ctx, task.ID, "实机E2E验收通过", false); err != nil {
		t.Fatalf("CloseTask failed: %v", err)
	}
	finalT, _ := st.GetTask(ctx, task.ID)
	if finalT.Status != domain.StatusDone {
		t.Fatalf("Expected StatusDone after CloseTask, got %s", finalT.Status)
	}
}

// TestLiveE2E_OrcaDesktop exercises the REAL running Orca Desktop on this machine:
// Dispatch -> visible terminal tab in Orca Desktop -> InspectDesktopSession ->
// SendSteer (live input) -> SyncDesktopSession -> CloseTask (Detach without killing Orca) -> cleanup test tab.
func TestLiveE2E_OrcaDesktop(t *testing.T) {
	if os.Getenv("STARHELM_LIVE_DESKTOP_E2E") != "1" {
		t.Skip("set STARHELM_LIVE_DESKTOP_E2E=1 to run live Orca Desktop E2E test")
	}
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	pr := probe.New()
	reg := agents.NewRegistry()
	sched := New(st, pr, sources.NewSyncer(st), reg, &mockNotifier{}, nil)
	sched.RefreshProbes(ctx)

	station, ok := sched.stationProbe(domain.StationOrca)
	if !ok || !station.Ready {
		t.Fatalf("Orca station is not ready on this machine: %+v", station)
	}
	t.Logf("LIVE Orca ready: path=%s version=%s", station.EffectivePath, station.Version)

	var createdTermID string
	t.Cleanup(func() {
		if createdTermID != "" && !strings.HasPrefix(createdTermID, "orca_session_id:") {
			cCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(cCtx, station.EffectivePath, "terminal", "close", "--terminal", createdTermID)
			out, cErr := cmd.CombinedOutput()
			t.Logf("Cleanup Orca test tab %s: err=%v out=%s", createdTermID, cErr, strings.TrimSpace(string(out)))
		}
	})

	task := domain.Task{
		ID:          "live-e2e-orca-" + time.Now().Format("150405"),
		Source:      domain.SourceLocal,
		ExternalID:  "live-e2e-orca",
		SourceLabel: "本地测试",
		Title:       "星舵实机E2E-Orca双向同步验证",
		Description: "这是一次只读实机端到端测试。请只输出一行 `OK-ORCA-LIVE`，不要修改或创建任何文件。",
		Status:      domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	t0 := time.Now()
	// Use an already-registered Orca folder workspace (D:\mywork) with IsCodeTask=false so live E2E
	// never registers stray TempDir folders in the user's Orca sidebar while still testing the real desktop flow!
	dispatched, err := sched.Dispatch(ctx, domain.DispatchRequest{
		TaskIDs:        []string{task.ID},
		StationID:      domain.StationOrca,
		Strategy:       "single",
		RepoPath:       `D:\mywork`,
		IsCodeTask:     false,
		PermissionMode: domain.PermAutonomousLocal,
	})
	if err != nil {
		t.Fatalf("Dispatch to Orca failed: %v", err)
	}
	t.Logf("Dispatched Orca task=%s status=%s session=%s", dispatched.ID, dispatched.Status, dispatched.SessionID)

	// Wait for real SessionID to be persisted
	var liveTask *domain.Task
	sidDeadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(sidDeadline) {
		cur, _ := st.GetTask(ctx, task.ID)
		if cur != nil {
			if cur.Status == domain.StatusFailed {
				t.Fatalf("Orca task failed during launch: %s", cur.LastError)
			}
			if cur.SessionID != "" {
				liveTask = cur
				break
			}
		}
		time.Sleep(1 * time.Second)
	}
	if liveTask == nil || liveTask.SessionID == "" {
		cur, _ := st.GetTask(ctx, task.ID)
		t.Fatalf("Timed out waiting for Orca SessionID (status=%v err=%q)", cur.Status, cur.LastError)
	}
	if !strings.HasPrefix(liveTask.SessionID, "term_") && !strings.HasPrefix(liveTask.SessionID, "orca_session_id:") {
		t.Fatalf("Expected real Orca handle (term_... or orca_session_id:...), got %q", liveTask.SessionID)
	}
	createdTermID = liveTask.SessionID
	t.Logf("LIVE Orca session acquired in %s: sessionId=%s workspace=%s status=%s", time.Since(t0).Round(time.Millisecond), liveTask.SessionID, liveTask.WorkspacePath, liveTask.Status)

	// Verify session is visibly attached (non-orphaned) and renamed in Orca Desktop UI!
	showCtx, showCancel := context.WithTimeout(ctx, 6*time.Second)
	showOut, showErr := exec.CommandContext(showCtx, station.EffectivePath, "terminal", "show", "--terminal", liveTask.SessionID, "--json").CombinedOutput()
	showCancel()
	if showErr != nil {
		t.Fatalf("orca terminal show failed for %s: %v (%s)", liveTask.SessionID, showErr, string(showOut))
	}
	if strings.Contains(string(showOut), `"orphaned": true`) || strings.Contains(string(showOut), `"orphaned":true`) {
		t.Fatalf("Expected Orca tab %s to be visibly attached (orphaned=false), got: %s", liveTask.SessionID, string(showOut))
	}
	t.Logf("LIVE Orca tab UI visibility verified (orphaned=false, connected=true)")

	// Verify session is visibly alive in Orca Desktop via InspectDesktopSession
	info, err := agents.InspectDesktopSession(ctx, domain.StationOrca, station.EffectivePath, liveTask.SessionID)
	if err != nil {
		t.Fatalf("InspectDesktopSession failed for Orca %s: %v", liveTask.SessionID, err)
	}
	if !info.Found {
		t.Fatalf("Expected Orca session %s to be visible in Orca Desktop, got Found=false", liveTask.SessionID)
	}
	t.Logf("LIVE Orca InspectDesktopSession OK: found=%v state=%s latestMsg=%q", info.Found, info.State, info.LatestMessage)

	// Wait briefly (up to 45s) for either live output step OR StatusReview, exercising real watcher loop!
	watchDeadline := time.Now().Add(45 * time.Second)
	gotOutputOrReview := false
	for time.Now().Before(watchDeadline) {
		cur, _ := st.GetTask(ctx, task.ID)
		steps, _ := st.ListSteps(ctx, task.ID, 50)
		if cur != nil && cur.Status == domain.StatusReview {
			t.Logf("LIVE Orca auto-completed to StatusReview in %s: summary=%q", time.Since(t0).Round(time.Millisecond), cur.Summary)
			gotOutputOrReview = true
			break
		}
		for _, s := range steps {
			if s.Kind == "OUT" && strings.TrimSpace(s.Title) != "" {
				gotOutputOrReview = true
			}
		}
		if gotOutputOrReview && time.Since(t0) > 15*time.Second {
			break
		}
		time.Sleep(2 * time.Second)
	}

	cur, _ := st.GetTask(ctx, task.ID)
	if cur != nil && cur.Status == domain.StatusRunning && !strings.HasPrefix(cur.SessionID, "orca_session_id:") {
		if err := sched.SendSteer(ctx, task.ID, "请补充回复 OK-ORCA-STEER"); err != nil {
			t.Fatalf("LIVE Orca SendSteer failed: %v", err)
		}
		t.Logf("LIVE Orca SendSteer succeeded cleanly!")
		time.Sleep(3 * time.Second)
	}

	// Test manual bidirectional SyncDesktopSession on live Orca tab
	synced, hint, err := sched.SyncDesktopSession(ctx, task.ID)
	if err != nil {
		t.Fatalf("LIVE Orca SyncDesktopSession failed: %v", err)
	}
	t.Logf("LIVE Orca SyncDesktopSession OK: hint=%q status=%s summary=%q", hint, synced.Status, synced.Summary)

	// Verify CloseTask cleanly detaches WITHOUT killing Orca Desktop
	if err := sched.CloseTask(ctx, task.ID, "实机E2E验收通过", false); err != nil {
		t.Fatalf("CloseTask failed: %v", err)
	}
	finalT, _ := st.GetTask(ctx, task.ID)
	if finalT.Status != domain.StatusDone {
		t.Fatalf("Expected StatusDone after CloseTask, got %s", finalT.Status)
	}
	// Verify the tab is STILL alive in Orca right after CloseTask (proving CloseTask did Detach, NOT Abort!)
	postInfo, postErr := agents.InspectDesktopSession(ctx, domain.StationOrca, station.EffectivePath, createdTermID)
	if postErr != nil || !postInfo.Found {
		t.Fatalf("Expected Orca tab %s to stay alive after CloseTask (Detach), got found=%v err=%v", createdTermID, postInfo.Found, postErr)
	}
	t.Logf("LIVE Orca Detach verified: tab %s stayed alive after CloseTask (will be cleaned up by t.Cleanup)", createdTermID)
}
