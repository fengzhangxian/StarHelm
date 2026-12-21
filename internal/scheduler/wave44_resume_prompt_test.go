package scheduler

import (
	"context"
	"errors"
	"fmt"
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

type wave44CaptureRunner struct {
	id      domain.StationID
	mu      sync.Mutex
	started map[string][]agents.RunSpec
	notify  map[string]chan agents.RunSpec
	count   atomic.Int32
}

func newWave44CaptureRunner(id domain.StationID) *wave44CaptureRunner {
	return &wave44CaptureRunner{
		id:      id,
		started: map[string][]agents.RunSpec{},
		notify:  map[string]chan agents.RunSpec{},
	}
}

func (r *wave44CaptureRunner) StationID() domain.StationID { return r.id }

func (r *wave44CaptureRunner) prepare(taskID string) <-chan agents.RunSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch := make(chan agents.RunSpec, 4)
	r.notify[taskID] = ch
	return ch
}

func (r *wave44CaptureRunner) Start(_ context.Context, spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
	r.count.Add(1)
	sid := spec.ResumeSessionID
	if sid == "" {
		sid = "sess-" + spec.TaskID
	}
	ms := &mockSession{spec: spec, sid: sid, detachable: true, emit: emit}
	emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: sid})

	r.mu.Lock()
	r.started[spec.TaskID] = append(r.started[spec.TaskID], spec)
	ch := r.notify[spec.TaskID]
	r.mu.Unlock()
	if ch != nil {
		select {
		case ch <- spec:
		default:
		}
	}
	return ms, nil
}

func newWave44Harness(t *testing.T, maxConc int) (*store.Store, *Scheduler, *wave44CaptureRunner) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := domain.DefaultSettings()
	cfg.MaxConcurrency = maxConc
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	reg := agents.NewRegistry()
	runner := newWave44CaptureRunner(domain.StationClaude)
	reg.Register(runner)

	sched := New(st, probe.New(), sources.NewSyncer(st), reg, &mockNotifier{}, nil)
	sched.mu.Lock()
	sched.stations = []domain.StationProbe{{
		ID:             domain.StationClaude,
		Name:           "Claude Code",
		Ready:          true,
		SupportsDetach: true,
	}}
	sched.mu.Unlock()
	return st, sched, runner
}

func startPromoteHammer(ctx context.Context, sched *Scheduler, workers int) func() {
	stopCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCtx.Done():
					return
				default:
					sched.PromoteQueue(ctx)
					time.Sleep(100 * time.Microsecond)
				}
			}
		}()
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

func waitForCapturedSpec(t *testing.T, ch <-chan agents.RunSpec, label string) agents.RunSpec {
	t.Helper()
	select {
	case spec := <-ch:
		return spec
	case <-time.After(5 * time.Second):
		t.Fatalf("[%s] timed out waiting for promoted runner.Start", label)
		return agents.RunSpec{}
	}
}

func assertNoPendingResumePrompt(t *testing.T, sched *Scheduler, taskID, label string) {
	t.Helper()
	sched.mu.Lock()
	val, exists := sched.pendingResumePrompt[taskID]
	sched.mu.Unlock()
	if exists || val != "" {
		t.Fatalf("[%s] expected zero stale pendingResumePrompt for %s, got exists=%v val=%q", label, taskID, exists, val)
	}
}

func cleanupPromotedTask(ctx context.Context, st *store.Store, sched *Scheduler, taskID string) {
	sched.mu.Lock()
	delete(sched.sessions, taskID)
	delete(sched.activeRunID, taskID)
	delete(sched.lastStepTouch, taskID)
	sched.mu.Unlock()
	_, _ = st.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusDone
		cur.ActiveRunID = ""
		return true, nil
	})
}

func TestWave44ResumePromptConcurrentPromoteQueueAllPaths(t *testing.T) {
	ctx := context.Background()
	st, sched, runner := newWave44Harness(t, 8)
	stopHammer := startPromoteHammer(ctx, sched, 4)
	defer stopHammer()

	const iterations = 12

	t.Run("SendSteer_PausedReviewShelved", func(t *testing.T) {
		statuses := []domain.TaskStatus{domain.StatusPaused, domain.StatusReview, domain.StatusShelved}
		for i := 0; i < iterations; i++ {
			id := fmt.Sprintf("w44_steer_prs_%d", i)
			want := fmt.Sprintf("steer-paused-prompt-%d", i)
			if err := st.SaveTask(ctx, domain.Task{
				ID:         id,
				Source:     domain.SourceLocal,
				ExternalID: id,
				Title:      "Steer PRS " + id,
				Status:     statuses[i%len(statuses)],
				StationID:  domain.StationClaude,
				Detachable: true,
				SessionID:  "sess-" + id,
			}); err != nil {
				t.Fatalf("SaveTask(%s): %v", id, err)
			}
			ch := runner.prepare(id)
			if err := sched.SendSteerWithOpts(ctx, id, want, false); err != nil {
				t.Fatalf("SendSteerWithOpts(%s): %v", id, err)
			}
			spec := waitForCapturedSpec(t, ch, id)
			if spec.ResumePrompt != want {
				t.Fatalf("[%s] ResumePrompt = %q, want %q", id, spec.ResumePrompt, want)
			}
			assertNoPendingResumePrompt(t, sched, id, id)
			cleanupPromotedTask(ctx, st, sched, id)
		}
	})

	t.Run("SendSteer_DetachedActive", func(t *testing.T) {
		for i := 0; i < iterations; i++ {
			id := fmt.Sprintf("w44_steer_detached_%d", i)
			want := fmt.Sprintf("steer-detached-prompt-%d", i)
			if err := st.SaveTask(ctx, domain.Task{
				ID:         id,
				Source:     domain.SourceLocal,
				ExternalID: id,
				Title:      "Steer Detached " + id,
				Status:     domain.StatusRunning,
				StationID:  domain.StationClaude,
				Detachable: true,
				SessionID:  "sess-" + id,
			}); err != nil {
				t.Fatalf("SaveTask(%s): %v", id, err)
			}
			ch := runner.prepare(id)
			if err := sched.SendSteerWithOpts(ctx, id, want, false); err != nil {
				t.Fatalf("SendSteerWithOpts(%s): %v", id, err)
			}
			spec := waitForCapturedSpec(t, ch, id)
			if spec.ResumePrompt != want {
				t.Fatalf("[%s] ResumePrompt = %q, want %q", id, spec.ResumePrompt, want)
			}
			assertNoPendingResumePrompt(t, sched, id, id)
			cleanupPromotedTask(ctx, st, sched, id)
		}
	})

	t.Run("SendSteer_SendErrFallback", func(t *testing.T) {
		for i := 0; i < iterations; i++ {
			id := fmt.Sprintf("w44_steer_senderr_%d", i)
			want := fmt.Sprintf("steer-senderr-prompt-%d", i)
			if err := st.SaveTask(ctx, domain.Task{
				ID:         id,
				Source:     domain.SourceLocal,
				ExternalID: id,
				Title:      "Steer SendErr " + id,
				Status:     domain.StatusRunning,
				StationID:  domain.StationClaude,
				Detachable: true,
				SessionID:  "sess-" + id,
			}); err != nil {
				t.Fatalf("SaveTask(%s): %v", id, err)
			}
			broken := &mockSession{sid: "sess-" + id, detachable: true, sendErr: errors.New("stdin closed")}
			sched.mu.Lock()
			sched.sessions[id] = broken
			sched.activeRunID[id] = "run-" + id
			sched.mu.Unlock()

			ch := runner.prepare(id)
			if err := sched.SendSteerWithOpts(ctx, id, want, false); err != nil {
				t.Fatalf("SendSteerWithOpts(%s): %v", id, err)
			}
			spec := waitForCapturedSpec(t, ch, id)
			if spec.ResumePrompt != want {
				t.Fatalf("[%s] ResumePrompt = %q, want %q", id, spec.ResumePrompt, want)
			}
			assertNoPendingResumePrompt(t, sched, id, id)
			cleanupPromotedTask(ctx, st, sched, id)
		}
	})

	t.Run("ReplyCheckpoint_PausedAndDetached", func(t *testing.T) {
		statuses := []domain.TaskStatus{domain.StatusPaused, domain.StatusNeedsMe}
		for i := 0; i < iterations; i++ {
			id := fmt.Sprintf("w44_cp_paused_%d", i)
			want := fmt.Sprintf("checkpoint-paused-reply-%d", i)
			if err := st.SaveTask(ctx, domain.Task{
				ID:         id,
				Source:     domain.SourceLocal,
				ExternalID: id,
				Title:      "CP Paused " + id,
				Status:     statuses[i%len(statuses)],
				StationID:  domain.StationClaude,
				Detachable: true,
				SessionID:  "sess-" + id,
			}); err != nil {
				t.Fatalf("SaveTask(%s): %v", id, err)
			}
			_ = st.SaveCheckpoint(ctx, domain.Checkpoint{
				ID:     "cp-" + id,
				TaskID: id,
				RunID:  "run-" + id,
				Kind:   "question",
				Prompt: "continue?",
			})
			ch := runner.prepare(id)
			if err := sched.replyCheckpointInternal(ctx, id, nil, want, want); err != nil {
				t.Fatalf("replyCheckpointInternal(%s): %v", id, err)
			}
			spec := waitForCapturedSpec(t, ch, id)
			if spec.ResumePrompt != want {
				t.Fatalf("[%s] ResumePrompt = %q, want %q", id, spec.ResumePrompt, want)
			}
			assertNoPendingResumePrompt(t, sched, id, id)
			cleanupPromotedTask(ctx, st, sched, id)
		}
	})

	t.Run("ReplyCheckpoint_SendErrFallback", func(t *testing.T) {
		for i := 0; i < iterations; i++ {
			id := fmt.Sprintf("w44_cp_senderr_%d", i)
			want := fmt.Sprintf("checkpoint-senderr-reply-%d", i)
			if err := st.SaveTask(ctx, domain.Task{
				ID:         id,
				Source:     domain.SourceLocal,
				ExternalID: id,
				Title:      "CP SendErr " + id,
				Status:     domain.StatusNeedsMe,
				StationID:  domain.StationClaude,
				Detachable: true,
				SessionID:  "sess-" + id,
			}); err != nil {
				t.Fatalf("SaveTask(%s): %v", id, err)
			}
			_ = st.SaveCheckpoint(ctx, domain.Checkpoint{
				ID:     "cp-" + id,
				TaskID: id,
				RunID:  "run-" + id,
				Kind:   "question",
				Prompt: "approve?",
			})
			broken := &mockSession{sid: "sess-" + id, detachable: true, sendErr: errors.New("broken pipe")}
			sched.mu.Lock()
			sched.sessions[id] = broken
			sched.activeRunID[id] = "run-" + id
			sched.mu.Unlock()

			ch := runner.prepare(id)
			if err := sched.replyCheckpointInternal(ctx, id, nil, want, want); err != nil {
				t.Fatalf("replyCheckpointInternal(%s): %v", id, err)
			}
			spec := waitForCapturedSpec(t, ch, id)
			if spec.ResumePrompt != want {
				t.Fatalf("[%s] ResumePrompt = %q, want %q", id, spec.ResumePrompt, want)
			}
			assertNoPendingResumePrompt(t, sched, id, id)
			cleanupPromotedTask(ctx, st, sched, id)
		}
	})

	t.Run("ReviewRework_Resumable", func(t *testing.T) {
		for i := 0; i < iterations; i++ {
			id := fmt.Sprintf("w44_rework_%d", i)
			want := fmt.Sprintf("rework-feedback-%d", i)
			if err := st.SaveTask(ctx, domain.Task{
				ID:         id,
				Source:     domain.SourceLocal,
				ExternalID: id,
				Title:      "Rework " + id,
				Status:     domain.StatusReview,
				StationID:  domain.StationClaude,
				Detachable: true,
				SessionID:  "sess-" + id,
			}); err != nil {
				t.Fatalf("SaveTask(%s): %v", id, err)
			}
			ch := runner.prepare(id)
			if err := sched.ReviewRework(ctx, id, want, ""); err != nil {
				t.Fatalf("ReviewRework(%s): %v", id, err)
			}
			spec := waitForCapturedSpec(t, ch, id)
			if spec.ResumePrompt != want {
				t.Fatalf("[%s] ResumePrompt = %q, want %q", id, spec.ResumePrompt, want)
			}
			assertNoPendingResumePrompt(t, sched, id, id)
			cleanupPromotedTask(ctx, st, sched, id)
		}
	})
}

func TestWave44PendingResumePromptRollbackOnUpdateFailure(t *testing.T) {
	ctx := context.Background()
	st, sched, runner := newWave44Harness(t, 4)

	t.Run("ReviewRework_StatusRejected_RollsBackEmptyAndPrev", func(t *testing.T) {
		idEmpty := "w44_rb_rework_empty"
		if err := st.SaveTask(ctx, domain.Task{
			ID: idEmpty, Source: domain.SourceLocal, ExternalID: idEmpty,
			Title: "Running task", Status: domain.StatusRunning, StationID: domain.StationClaude,
			Detachable: true, SessionID: "sess-" + idEmpty,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}
		if err := sched.ReviewRework(ctx, idEmpty, "should rollback", ""); err == nil {
			t.Fatalf("expected ReviewRework to fail for StatusRunning")
		}
		assertNoPendingResumePrompt(t, sched, idEmpty, idEmpty)

		idPrev := "w44_rb_rework_prev"
		if err := st.SaveTask(ctx, domain.Task{
			ID: idPrev, Source: domain.SourceLocal, ExternalID: idPrev,
			Title: "Running task with prev", Status: domain.StatusRunning, StationID: domain.StationClaude,
			Detachable: true, SessionID: "sess-" + idPrev,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}
		sched.mu.Lock()
		sched.pendingResumePrompt[idPrev] = "keep-existing"
		sched.mu.Unlock()
		if err := sched.ReviewRework(ctx, idPrev, "should rollback", ""); err == nil {
			t.Fatalf("expected ReviewRework to fail for StatusRunning")
		}
		sched.mu.Lock()
		got, ok := sched.pendingResumePrompt[idPrev]
		sched.mu.Unlock()
		if !ok || got != "keep-existing" {
			t.Fatalf("expected prev pendingResumePrompt restored to %q, got ok=%v val=%q", "keep-existing", ok, got)
		}
	})

	// Hold promoteMu across a concurrent status mutation to StatusDone so UpdateTask returns !queuedOK
	// and verify both promoteMu serialization and exact rollback of pendingResumePrompt across all 5 other paths.
	cases := []struct {
		name         string
		initialState domain.TaskStatus
		withBroken   bool
		withCP       bool
		seedPrev     string
		invoke       func(taskID string) error
	}{
		{
			name:         "SendSteer_Paused_EmptyRollback",
			initialState: domain.StatusPaused,
			invoke:       func(id string) error { return sched.SendSteerWithOpts(ctx, id, "lost-steer", false) },
		},
		{
			name:         "SendSteer_Paused_PrevRollback",
			initialState: domain.StatusPaused,
			seedPrev:     "keep-steer-prev",
			invoke:       func(id string) error { return sched.SendSteerWithOpts(ctx, id, "lost-steer", false) },
		},
		{
			name:         "SendSteer_DetachedActive_EmptyRollback",
			initialState: domain.StatusRunning,
			invoke:       func(id string) error { return sched.SendSteerWithOpts(ctx, id, "lost-detached", false) },
		},
		{
			name:         "SendSteer_SendErrFallback_PrevRollback",
			initialState: domain.StatusRunning,
			withBroken:   true,
			seedPrev:     "keep-senderr-prev",
			invoke:       func(id string) error { return sched.SendSteerWithOpts(ctx, id, "lost-senderr", false) },
		},
		{
			name:         "ReplyCheckpoint_Paused_EmptyRollback",
			initialState: domain.StatusPaused,
			withCP:       true,
			invoke:       func(id string) error { return sched.replyCheckpointInternal(ctx, id, nil, "lost-cp", "lost-cp") },
		},
		{
			name:         "ReplyCheckpoint_SendErrFallback_EmptyRollback",
			initialState: domain.StatusNeedsMe,
			withBroken:   true,
			withCP:       true,
			invoke:       func(id string) error { return sched.replyCheckpointInternal(ctx, id, nil, "lost-cp-se", "lost-cp-se") },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "w44_rb_" + tc.name
			if err := st.SaveTask(ctx, domain.Task{
				ID: id, Source: domain.SourceLocal, ExternalID: id,
				Title: tc.name, Status: tc.initialState, StationID: domain.StationClaude,
				Detachable: true, SessionID: "sess-" + id,
			}); err != nil {
				t.Fatalf("SaveTask: %v", err)
			}
			if tc.withCP {
				_ = st.SaveCheckpoint(ctx, domain.Checkpoint{
					ID: "cp-" + id, TaskID: id, RunID: "run-" + id, Kind: "question", Prompt: "ok?",
				})
			}
			if tc.withBroken {
				sched.mu.Lock()
				sched.sessions[id] = &mockSession{sid: "sess-" + id, detachable: true, sendErr: errors.New("broken")}
				sched.activeRunID[id] = "run-" + id
				sched.mu.Unlock()
			}

			// Acquire promoteMu BEFORE invoking, wait briefly so the goroutine reaches promoteMu.Lock(),
			// then mutate status to StatusDone so UpdateTask cannot transition into StatusQueued.
			sched.promoteMu.Lock()
			if tc.seedPrev != "" {
				sched.mu.Lock()
				sched.pendingResumePrompt[id] = tc.seedPrev
				sched.mu.Unlock()
			}
			doneCh := make(chan error, 1)
			go func() {
				doneCh <- tc.invoke(id)
			}()

			// Wait until the goroutine has passed GetTask/SendInput and is waiting on promoteMu.
			time.Sleep(40 * time.Millisecond)
			if _, err := st.UpdateTask(ctx, id, func(cur *domain.Task) (bool, error) {
				cur.Status = domain.StatusDone
				return true, nil
			}); err != nil {
				sched.promoteMu.Unlock()
				t.Fatalf("mutate to StatusDone: %v", err)
			}
			// Re-seed prev right before unlock if replyCheckpointInternal popped earlier buffered text.
			if tc.seedPrev != "" {
				sched.mu.Lock()
				sched.pendingResumePrompt[id] = tc.seedPrev
				sched.mu.Unlock()
			}
			sched.promoteMu.Unlock()

			select {
			case err := <-doneCh:
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for %s", tc.name)
			}

			sched.mu.Lock()
			got, exists := sched.pendingResumePrompt[id]
			sched.mu.Unlock()
			if tc.seedPrev == "" {
				if exists || got != "" {
					t.Fatalf("expected pendingResumePrompt deleted on rollback, got exists=%v val=%q", exists, got)
				}
			} else {
				if !exists || got != tc.seedPrev {
					t.Fatalf("expected pendingResumePrompt restored to %q, got exists=%v val=%q", tc.seedPrev, exists, got)
				}
			}
			if runner.count.Load() != 0 {
				t.Fatalf("expected runner not to start on failed queue transition, got %d starts", runner.count.Load())
			}
		})
	}
}
