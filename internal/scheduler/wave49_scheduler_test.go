package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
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
	synclib "starhelm/internal/sync"
	"starhelm/internal/sync/mailbox"
)

// wave49SyncCoord provides fine-grained lease hooks for testing renewal, unlock-during-I/O,
// and terminal lease-loss behaviors across DingTalk, Chat, and Release Auto-Regression.
type wave49SyncCoord struct {
	*mockSyncCoord

	hookMu       sync.Mutex
	acquireTTL   time.Duration
	renewCount   int
	renewByKey   map[string]int
	releaseByKey map[string]int
	onRenew      func(ctx context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error
}

func newWave49SyncCoord(hostID, hostName string) *wave49SyncCoord {
	return &wave49SyncCoord{
		mockSyncCoord: newMockSyncCoord(hostID, hostName),
		renewByKey:    map[string]int{},
		releaseByKey:  map[string]int{},
	}
}

func (c *wave49SyncCoord) AcquireLease(ctx context.Context, logicalName, runID string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	c.hookMu.Lock()
	overrideTTL := c.acquireTTL
	c.hookMu.Unlock()
	if overrideTTL > 0 {
		ttl = overrideTTL
	}
	tok, won, err := c.mockSyncCoord.AcquireLease(ctx, logicalName, runID, ttl)
	if won && tok != nil {
		tok.ClaimID = fmt.Sprintf("claim-%s-%d", logicalName, time.Now().UnixNano())
		tok.ETag = "etag-init"
	}
	return tok, won, err
}

func (c *wave49SyncCoord) RenewLease(ctx context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	c.hookMu.Lock()
	c.renewCount++
	if tok != nil {
		c.renewByKey[tok.LogicalName]++
	}
	fn := c.onRenew
	c.hookMu.Unlock()
	if fn != nil {
		return fn(ctx, tok, ttl)
	}
	if err := c.mockSyncCoord.RenewLease(ctx, tok, ttl); err != nil {
		return err
	}
	if tok != nil {
		tok.ETag = fmt.Sprintf("etag-renew-%d", time.Now().UnixNano())
	}
	return nil
}

func (c *wave49SyncCoord) ReleaseLease(ctx context.Context, tok *domain.SyncLeaseToken) error {
	c.hookMu.Lock()
	if tok != nil {
		c.releaseByKey[tok.LogicalName]++
	}
	c.hookMu.Unlock()
	return c.mockSyncCoord.ReleaseLease(ctx, tok)
}

func (c *wave49SyncCoord) getRenewCount(logicalName string) int {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	return c.renewByKey[logicalName]
}

func (c *wave49SyncCoord) getReleaseCount(logicalName string) int {
	c.hookMu.Lock()
	defer c.hookMu.Unlock()
	return c.releaseByKey[logicalName]
}

// =========================================================================
// Finding 2.1: DingTalk worker lease watcher on fast-path + unlock during I/O
// =========================================================================

func TestWave49_DingTalkIntakeLeaseWatcherAndUnlock(t *testing.T) {
	t.Run("FastPathStartsLeaseWatcherWhenSyncEnabledAfterStartup", func(t *testing.T) {
		w, _, cfg := newWave40DingTalkTestWorker(t)
		defer w.Stop()

		streamStarted := make(chan struct{}, 2)
		streamCanceled := make(chan struct{}, 2)

		w.mu.Lock()
		w.intakeLeaseRenewInterval = 20 * time.Millisecond
		w.intakeYieldDelay = 5 * time.Millisecond
		w.runStreamFn = func(ctx context.Context, _ string, _ []string) {
			select {
			case streamStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case streamCanceled <- struct{}{}:
			default:
			}
		}
		w.mu.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// 1. Start worker with Sync Space disabled -> stream runs, no lease watcher.
		w.Reconcile(ctx, cfg)
		select {
		case <-streamStarted:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for dingtalk stream to start")
		}
		w.mu.Lock()
		running1 := w.running
		watcher1 := w.leaseWatcherActive
		w.mu.Unlock()
		if !running1 || watcher1 {
			t.Fatalf("expected running=true and leaseWatcherActive=false before sync enabled, got running=%v watcher=%v", running1, watcher1)
		}

		// 2. Enable Sync Space after startup, then call Reconcile with identical cfg (hits fast path!).
		coord := newWave49SyncCoord("host-A", "Desktop-A")
		coord.hookMu.Lock()
		// Keep initial expiry < 45s so the 20ms watcher actively invokes RenewLease.
		coord.acquireTTL = 10 * time.Second
		coord.onRenew = func(_ context.Context, tok *domain.SyncLeaseToken, _ time.Duration) error {
			// Renew with < 45s remaining so subsequent ticks also call RenewLease.
			if tok != nil {
				tok.ExpiresAtMs = time.Now().Add(10 * time.Second).UnixMilli()
				tok.ETag = "etag-renewed"
			}
			return nil
		}
		coord.hookMu.Unlock()
		w.sched.SetSyncCoordinator(coord)

		w.Reconcile(ctx, cfg)

		w.mu.Lock()
		watcher2 := w.leaseWatcherActive
		w.mu.Unlock()
		if !watcher2 {
			t.Fatalf("expected Reconcile fast path to start lease watcher when Sync Space is enabled after startup")
		}

		// Wait for at least 2 renewals from the fast-path-started lease watcher.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if coord.getRenewCount("worker:dingtalk_intake") >= 2 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if got := coord.getRenewCount("worker:dingtalk_intake"); got < 2 {
			t.Fatalf("expected lease watcher started on fast path to renew worker:dingtalk_intake >=2 times, got %d", got)
		}

		// 3. Simulate remote host taking over the lease -> watcher must stop stream and clear leaseWatcherActive.
		coord.HoldRemoteLease("worker:dingtalk_intake", "host-B")
		coord.hookMu.Lock()
		coord.onRenew = func(_ context.Context, _ *domain.SyncLeaseToken, _ time.Duration) error {
			return &synclib.LeaseHeldError{LogicalName: "worker:dingtalk_intake"}
		}
		coord.hookMu.Unlock()

		select {
		case <-streamCanceled:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected lease loss detected by watcher to cancel active stream")
		}

		deadline = time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			w.mu.Lock()
			r, wa := w.running, w.leaseWatcherActive
			w.mu.Unlock()
			if !r && !wa {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		w.mu.Lock()
		runningFinal := w.running
		watcherFinal := w.leaseWatcherActive
		w.mu.Unlock()
		if runningFinal || watcherFinal {
			t.Fatalf("expected running=false and leaseWatcherActive=false after lease loss, got running=%v watcher=%v", runningFinal, watcherFinal)
		}
	})

	t.Run("AcquireOrRenewUnlocksMutexDuringRenewNetworkIO", func(t *testing.T) {
		w, _, _ := newWave40DingTalkTestWorker(t)
		defer w.Stop()

		renewEntered := make(chan struct{})
		allowRenewExit := make(chan struct{})

		coord := newWave49SyncCoord("host-A", "Desktop-A")
		coord.hookMu.Lock()
		coord.onRenew = func(_ context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
			close(renewEntered)
			<-allowRenewExit
			tok.ExpiresAtMs = time.Now().Add(ttl).UnixMilli()
			tok.ETag = "etag-after-renew"
			return nil
		}
		coord.hookMu.Unlock()
		w.sched.SetSyncCoordinator(coord)

		origTok := &domain.SyncLeaseToken{
			LogicalName: "worker:dingtalk_intake",
			OwnerHostID: "host-A",
			ClaimID:     "claim-1",
			ETag:        "etag-1",
			ExpiresAtMs: time.Now().Add(10 * time.Second).UnixMilli(),
		}
		w.intakeLeaseMu.Lock()
		w.intakeLeaseTok = origTok
		w.intakeLeaseMu.Unlock()

		renewCtx, renewCancel := context.WithCancel(context.Background())
		done := make(chan bool, 1)
		go func() {
			done <- w.acquireOrRenewIntakeLease(renewCtx)
		}()

		select {
		case <-renewEntered:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for RenewLease to start")
		}

		// While RenewLease is blocked on network I/O, releaseIntakeLease must NOT block on w.intakeLeaseMu.
		released := make(chan struct{})
		go func() {
			w.releaseIntakeLease(context.Background())
			close(released)
		}()

		select {
		case <-released:
		case <-time.After(500 * time.Millisecond):
			close(allowRenewExit)
			t.Fatalf("releaseIntakeLease blocked while RenewLease was in-flight; intakeLeaseMu must be unlocked before network I/O")
		}

		// Cancel renewCtx before allowing RenewLease to return so stale token identity is NOT restored.
		renewCancel()
		close(allowRenewExit)

		select {
		case ok := <-done:
			if ok {
				t.Fatalf("expected acquireOrRenewIntakeLease to return false after token was released and ctx canceled")
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for acquireOrRenewIntakeLease to exit")
		}

		w.intakeLeaseMu.Lock()
		tokAfter := w.intakeLeaseTok
		w.intakeLeaseMu.Unlock()
		if tokAfter != nil {
			t.Fatalf("expected w.intakeLeaseTok to remain nil after concurrent releaseIntakeLease, got %+v", tokAfter)
		}
	})

	t.Run("AcquireOrRenewUpdatesTokenWhenIdentityMatches", func(t *testing.T) {
		w, _, _ := newWave40DingTalkTestWorker(t)
		defer w.Stop()

		coord := newWave49SyncCoord("host-A", "Desktop-A")
		coord.hookMu.Lock()
		coord.onRenew = func(_ context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
			tok.ETag = "etag-v2"
			tok.ExpiresAtMs = time.Now().Add(ttl).UnixMilli()
			return nil
		}
		coord.hookMu.Unlock()
		w.sched.SetSyncCoordinator(coord)

		origTok := &domain.SyncLeaseToken{
			LogicalName: "worker:dingtalk_intake",
			OwnerHostID: "host-A",
			ClaimID:     "claim-match",
			ETag:        "etag-v1",
			ExpiresAtMs: time.Now().Add(10 * time.Second).UnixMilli(),
		}
		w.intakeLeaseMu.Lock()
		w.intakeLeaseTok = origTok
		w.intakeLeaseMu.Unlock()

		if !w.acquireOrRenewIntakeLease(context.Background()) {
			t.Fatalf("expected acquireOrRenewIntakeLease to succeed")
		}

		w.intakeLeaseMu.Lock()
		updated := w.intakeLeaseTok
		w.intakeLeaseMu.Unlock()
		if updated == nil || updated.ETag != "etag-v2" {
			t.Fatalf("expected refreshed token with ETag=etag-v2, got %+v", updated)
		}
		if origTok.ETag != "etag-v1" {
			t.Fatalf("expected original token snapshot not to be mutated in-place, got %q", origTok.ETag)
		}
	})
}

// =========================================================================
// Finding 2.2: Renewable chat sync lease, terminal loss cancel, drain handoff
// =========================================================================

func newWave49ChatTestEnv(t *testing.T, handler http.HandlerFunc) (*Scheduler, *store.Store, *wave49SyncCoord, domain.ChatSession) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	ctx := context.Background()
	cfg, _ := st.LoadSettings(ctx)
	cfg.CloudAIProtocol = "openai"
	cfg.CloudAIBaseURL = srv.URL + "/v1"
	cfg.CloudAIAPIKey = "sk-wave49-test"
	cfg.CloudAIModel = "gpt-4o-mini"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	coord := newWave49SyncCoord("host-A", "Desktop-A")
	sched.SetSyncCoordinator(coord)

	sess, err := sched.CreateChatSession(ctx, "wave49-chat", string(domain.StationCloudAI), "", nil)
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}
	return sched, st, coord, sess
}

func emitWave49SSEChunk(w http.ResponseWriter, txt string) {
	payload, _ := json.Marshal(map[string]any{
		"choices": []map[string]any{{"delta": map[string]any{"content": txt}}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func waitWave49ChatIdle(t *testing.T, sched *Scheduler, sessID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, ok := sched.chatActive.Load(sessID); !ok {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for chat session %s to become idle", sessID)
}

func TestWave49_ChatRenewableLeaseAndDrainHandoff(t *testing.T) {
	prevInterval := chatLeaseRenewIntervalOverride.Swap(int64(20 * time.Millisecond))
	t.Cleanup(func() { chatLeaseRenewIntervalOverride.Store(prevInterval) })

	t.Run("LongTurnRenewsLeaseAndReleasesOnFinish", func(t *testing.T) {
		turnStarted := make(chan struct{}, 1)
		releaseTurn := make(chan struct{})
		var releaseOnce sync.Once
		closeReleaseTurn := func() { releaseOnce.Do(func() { close(releaseTurn) }) }
		defer closeReleaseTurn()

		sched, _, coord, sess := newWave49ChatTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			emitWave49SSEChunk(w, "long-turn-reply")
			select {
			case turnStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseTurn:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		})

		ctx := context.Background()
		if _, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
			SessionID: sess.ID,
			Content:   "长对话测试",
			StationID: domain.StationCloudAI,
		}); err != nil {
			t.Fatalf("SendChatMessage: %v", err)
		}

		select {
		case <-turnStarted:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for chat turn to start")
		}

		leaseKey := "chat:" + sess.SyncKey
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if coord.getRenewCount(leaseKey) >= 2 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if got := coord.getRenewCount(leaseKey); got < 2 {
			t.Fatalf("expected >=2 RenewLease calls during active turn, got %d", got)
		}

		closeReleaseTurn()
		waitWave49ChatIdle(t, sched, sess.ID, 3*time.Second)

		if got := coord.getReleaseCount(leaseKey); got != 1 {
			t.Fatalf("expected ReleaseLease called once after turn completion, got %d", got)
		}
		renewsAtEnd := coord.getRenewCount(leaseKey)
		time.Sleep(70 * time.Millisecond)
		if got := coord.getRenewCount(leaseKey); got != renewsAtEnd {
			t.Fatalf("expected renewal goroutine to stop after release, renew count grew from %d to %d", renewsAtEnd, got)
		}
	})

	t.Run("TerminalLeaseLossCancelsActiveTurnWithoutInterleaving", func(t *testing.T) {
		cases := []struct {
			name string
			err  error
		}{
			{"ErrPreconditionFailed", fmt.Errorf("etag conflict: %w", mailbox.ErrPreconditionFailed)},
			{"ErrNotFound", fmt.Errorf("deleted remotely: %w", mailbox.ErrNotFound)},
			{"LeaseHeldError", &synclib.LeaseHeldError{LogicalName: "chat:test"}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				turnStarted := make(chan struct{}, 1)
				turnCanceled := make(chan struct{}, 1)

				sched, st, coord, sess := newWave49ChatTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					emitWave49SSEChunk(w, "partial-before-lease-loss")
					select {
					case turnStarted <- struct{}{}:
					default:
					}
					<-r.Context().Done()
					select {
					case turnCanceled <- struct{}{}:
					default:
					}
				})

				// First tick returns a transient error (must NOT cancel!), second tick returns terminal lease-loss error.
				var tick atomic.Int32
				coord.hookMu.Lock()
				coord.onRenew = func(_ context.Context, _ *domain.SyncLeaseToken, _ time.Duration) error {
					if tick.Add(1) == 1 {
						return errors.New("temporary network blip")
					}
					return tc.err
				}
				coord.hookMu.Unlock()

				ctx := context.Background()
				if _, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
					SessionID: sess.ID,
					Content:   "租约丢失中断测试",
					StationID: domain.StationCloudAI,
				}); err != nil {
					t.Fatalf("SendChatMessage: %v", err)
				}

				select {
				case <-turnStarted:
				case <-time.After(3 * time.Second):
					t.Fatalf("timed out waiting for turn to start")
				}
				select {
				case <-turnCanceled:
				case <-time.After(3 * time.Second):
					t.Fatalf("expected terminal lease-loss error %s to cancel active turn", tc.name)
				}

				waitWave49ChatIdle(t, sched, sess.ID, 3*time.Second)

				msgs, err := st.ListChatMessages(ctx, sess.ID, 20)
				if err != nil {
					t.Fatalf("ListChatMessages: %v", err)
				}
				for _, m := range msgs {
					if m.Role == "assistant" {
						t.Fatalf("expected zero interleaved assistant messages after terminal lease loss, got %+v", m)
					}
				}
				if got := coord.getReleaseCount("chat:" + sess.SyncKey); got != 0 {
					t.Fatalf("expected ReleaseLease skipped after terminal lease loss, got %d", got)
				}
			})
		}
	})

	t.Run("QueuedDrainKeepsRenewalAliveAndRetargetsCancel", func(t *testing.T) {
		var reqNum atomic.Int32
		turn1Started := make(chan struct{}, 1)
		releaseTurn1 := make(chan struct{})
		turn2Started := make(chan struct{}, 1)
		turn2Canceled := make(chan struct{}, 1)

		sched, _, coord, sess := newWave49ChatTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
			n := reqNum.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				emitWave49SSEChunk(w, "turn1-reply")
				select {
				case turn1Started <- struct{}{}:
				default:
				}
				select {
				case <-releaseTurn1:
				case <-r.Context().Done():
					return
				}
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				return
			}
			emitWave49SSEChunk(w, "turn2-streaming")
			select {
			case turn2Started <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case turn2Canceled <- struct{}{}:
			default:
			}
		})

		ctx := context.Background()
		if _, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
			SessionID: sess.ID,
			Content:   "第一轮消息",
			StationID: domain.StationCloudAI,
		}); err != nil {
			t.Fatalf("SendChatMessage turn 1: %v", err)
		}
		select {
		case <-turn1Started:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for turn 1")
		}

		// Queue turn 2 while turn 1 is active.
		qRes, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
			SessionID: sess.ID,
			Content:   "第二轮排队消息",
			StationID: domain.StationCloudAI,
			QueueMode: "queue",
		})
		if err != nil {
			t.Fatalf("SendChatMessage queue turn 2: %v", err)
		}
		if queued, _ := qRes["queued"].(bool); !queued {
			t.Fatalf("expected turn 2 to be queued, got %+v", qRes)
		}

		// Finish turn 1 -> executeChatTurn drains turn 2 while transferring lease renewal handle.
		close(releaseTurn1)
		select {
		case <-turn2Started:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for drained turn 2 to start")
		}

		leaseKey := "chat:" + sess.SyncKey
		if got := coord.getReleaseCount(leaseKey); got != 0 {
			t.Fatalf("lease must NOT be released between turn 1 and drained turn 2, got %d releases", got)
		}

		// Verify renewal ticker is still alive during turn 2.
		renewsBefore := coord.getRenewCount(leaseKey)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if coord.getRenewCount(leaseKey) >= renewsBefore+2 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if got := coord.getRenewCount(leaseKey); got < renewsBefore+2 {
			t.Fatalf("expected renewal goroutine to stay alive during drained turn 2, before=%d after=%d", renewsBefore, got)
		}

		// Now trigger terminal lease loss during turn 2 -> cancel must fire on turn 2's context!
		coord.hookMu.Lock()
		coord.onRenew = func(_ context.Context, _ *domain.SyncLeaseToken, _ time.Duration) error {
			return &synclib.LeaseHeldError{LogicalName: leaseKey}
		}
		coord.hookMu.Unlock()

		select {
		case <-turn2Canceled:
		case <-time.After(3 * time.Second):
			t.Fatalf("expected lease loss during drained turn 2 to cancel turn 2's active context")
		}
		waitWave49ChatIdle(t, sched, sess.ID, 3*time.Second)
	})

	t.Run("RegenerateEditAndQueuedNowAcquireRenewableLease", func(t *testing.T) {
		var holdTurn atomic.Bool
		holdCh := make(chan struct{})
		enteredCh := make(chan struct{}, 8)

		sched, st, coord, sess := newWave49ChatTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			emitWave49SSEChunk(w, "ok-reply")
			select {
			case enteredCh <- struct{}{}:
			default:
			}
			if holdTurn.Load() {
				select {
				case <-holdCh:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		})

		ctx := context.Background()
		leaseKey := "chat:" + sess.SyncKey

		// Seed initial turn and let it finish.
		if _, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
			SessionID: sess.ID,
			Content:   "初始提问",
			StationID: domain.StationCloudAI,
		}); err != nil {
			t.Fatalf("initial SendChatMessage: %v", err)
		}
		waitWave49ChatIdle(t, sched, sess.ID, 3*time.Second)
		<-enteredCh

		checkOpRenewsAndReleases := func(name string, trigger func() error) {
			t.Helper()
			holdCh = make(chan struct{})
			holdTurn.Store(true)
			renewsBefore := coord.getRenewCount(leaseKey)
			releasesBefore := coord.getReleaseCount(leaseKey)

			if err := trigger(); err != nil {
				t.Fatalf("%s failed: %v", name, err)
			}
			select {
			case <-enteredCh:
			case <-time.After(3 * time.Second):
				t.Fatalf("%s: timed out waiting for AI turn", name)
			}

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if coord.getRenewCount(leaseKey) > renewsBefore {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if coord.getRenewCount(leaseKey) <= renewsBefore {
				close(holdCh)
				t.Fatalf("%s: expected renewable lease to tick RenewLease during turn", name)
			}
			close(holdCh)
			waitWave49ChatIdle(t, sched, sess.ID, 3*time.Second)
			if coord.getReleaseCount(leaseKey) != releasesBefore+1 {
				t.Fatalf("%s: expected ReleaseLease after completion, before=%d after=%d",
					name, releasesBefore, coord.getReleaseCount(leaseKey))
			}
		}

		// 1. RegenerateChatMessage
		msgs, err := st.ListChatMessages(ctx, sess.ID, 20)
		if err != nil || len(msgs) < 2 {
			t.Fatalf("expected >=2 messages before regenerate, got len=%d err=%v", len(msgs), err)
		}
		checkOpRenewsAndReleases("RegenerateChatMessage", func() error {
			_, err := sched.RegenerateChatMessage(ctx, sess.ID, msgs[len(msgs)-1].ID)
			return err
		})

		// 2. EditAndResendChatMessage
		msgs, _ = st.ListChatMessages(ctx, sess.ID, 20)
		checkOpRenewsAndReleases("EditAndResendChatMessage", func() error {
			_, err := sched.EditAndResendChatMessage(ctx, sess.ID, msgs[0].ID, "编辑后的提问")
			return err
		})

		// 3. SendChatQueuedMessageNow
		curSess, err := st.GetChatSession(ctx, sess.ID)
		if err != nil || curSess == nil {
			t.Fatalf("GetChatSession: %v", err)
		}
		curSess.QueuedMessages = append(curSess.QueuedMessages, domain.ChatQueuedMessage{
			ID:        "cqm_wave49_now",
			Content:   "立即发送排队消息",
			CreatedAt: time.Now().UTC(),
		})
		if err := st.SaveChatSession(ctx, *curSess); err != nil {
			t.Fatalf("SaveChatSession queued: %v", err)
		}
		checkOpRenewsAndReleases("SendChatQueuedMessageNow", func() error {
			_, err := sched.SendChatQueuedMessageNow(ctx, sess.ID, "cqm_wave49_now")
			return err
		})
	})
}

// =========================================================================
// Finding 2.3: Release auto-regression cooldown + CheckReleaseDrift safety
// =========================================================================

func runWave49Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestWave49_ReleaseAutoRegressionCooldownAndDriftValidation(t *testing.T) {
	t.Run("AutoRegressionReusesActiveTaskAndAllowsRetryAfterCompletion", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()

		sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
		sc.SetSyncCoordinator(newWave49SyncCoord("host-A", "Desktop-A"))

		orig := domain.Task{
			ID:     "deploy_w49_reg_1",
			Source: domain.SourceLocal,
			Title:  "生产发布：v2.4",
			Status: domain.StatusDone,
			Release: &domain.ReleaseRecord{
				DeployMode: "deploy",
				Batch:      "v2.4",
				VerifyChecklist: []domain.ReleaseVerifyCheckItem{
					{ID: "chk_health", Text: "检查线上健康接口返回 200", Category: "auto_readonly"},
				},
				UpdatedAt: time.Now().UTC(),
			},
		}
		if err := st.SaveTask(ctx, orig); err != nil {
			t.Fatalf("SaveTask orig: %v", err)
		}

		// 1st click -> creates active regression task T1.
		res1, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
			DeployTaskID: orig.ID,
			CheckIDs:     []string{"chk_health"},
		})
		if err != nil || res1 == nil || res1.Mode != "created" {
			t.Fatalf("1st RunReleaseAutoRegression: expected mode=created, got res=%+v err=%v", res1, err)
		}

		// 2nd click while T1 is active (inbox) -> reuses T1 with mode=existing.
		res2, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
			DeployTaskID: orig.ID,
			CheckIDs:     []string{"chk_health"},
		})
		if err != nil || res2 == nil || res2.Mode != "existing" || res2.TaskID != res1.TaskID {
			t.Fatalf("2nd RunReleaseAutoRegression (active inbox): expected existing %s, got res=%+v err=%v", res1.TaskID, res2, err)
		}

		// Mark T1 done (simulating failed verification finished; operator fixed prod) -> 3rd click MUST allow retry!
		t1, err := st.GetTask(ctx, res1.TaskID)
		if err != nil || t1 == nil {
			t.Fatalf("GetTask T1: %v", err)
		}
		t1.Status = domain.StatusDone
		if err := st.SaveTask(ctx, *t1); err != nil {
			t.Fatalf("SaveTask T1 done: %v", err)
		}

		res3, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
			DeployTaskID: orig.ID,
			CheckIDs:     []string{"chk_health"},
		})
		if err != nil || res3 == nil || res3.Mode != "created" || res3.TaskID == res1.TaskID {
			t.Fatalf("3rd RunReleaseAutoRegression (after T1 done): expected new created retry task, got res=%+v err=%v", res3, err)
		}

		// 4th click while retry task T2 is active -> reuses T2 with mode=existing.
		res4, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
			DeployTaskID: orig.ID,
			CheckIDs:     []string{"chk_health"},
		})
		if err != nil || res4 == nil || res4.Mode != "existing" || res4.TaskID != res3.TaskID {
			t.Fatalf("4th RunReleaseAutoRegression (active retry T2): expected existing %s, got res=%+v err=%v", res3.TaskID, res4, err)
		}
	})

	t.Run("AutoRegressionLiveSteerUsesShortCooldownNotPermanentLockout", func(t *testing.T) {
		prevCD := releaseAutoRegressionCooldownOverride.Swap(int64(80 * time.Millisecond))
		t.Cleanup(func() { releaseAutoRegressionCooldownOverride.Store(prevCD) })

		ctx := context.Background()
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()

		sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
		sc.SetSyncCoordinator(newWave49SyncCoord("host-A", "Desktop-A"))

		orig := domain.Task{
			ID:        "deploy_w49_live_1",
			Source:    domain.SourceLocal,
			Title:     "生产发布：v2.5",
			Status:    domain.StatusRunning,
			SessionID: "sess_w49_live_1",
			Release: &domain.ReleaseRecord{
				DeployMode: "deploy",
				Batch:      "v2.5",
				VerifyChecklist: []domain.ReleaseVerifyCheckItem{
					{ID: "chk_live_1", Text: "检查线上登录只读健康探活", Category: "auto_readonly"},
				},
				UpdatedAt: time.Now().UTC(),
			},
		}
		if err := st.SaveTask(ctx, orig); err != nil {
			t.Fatalf("SaveTask orig: %v", err)
		}

		ptyH := &mockNativePTYHandle{sid: orig.SessionID, alive: true}
		sc.mu.Lock()
		sc.sessions[orig.ID] = ptyH
		sc.mu.Unlock()

		// 1st click -> steers live session (mode=sent).
		res1, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
			DeployTaskID: orig.ID,
			CheckIDs:     []string{"chk_live_1"},
		})
		if err != nil || res1 == nil || res1.Mode != "sent" {
			t.Fatalf("1st live-steer RunReleaseAutoRegression: expected mode=sent, got res=%+v err=%v", res1, err)
		}

		// Immediate 2nd click inside 80ms cooldown -> rejected with short cooldown message.
		if res2, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
			DeployTaskID: orig.ID,
			CheckIDs:     []string{"chk_live_1"},
		}); err == nil {
			t.Fatalf("2nd live-steer within cooldown: expected cooldown rejection, got res=%+v", res2)
		} else if strings.Contains(err.Error(), "已自动去重跳过") {
			t.Fatalf("expected short cooldown error, not permanent lockout: %v", err)
		}

		// After cooldown expires, 3rd click cleanly triggers retry!
		time.Sleep(110 * time.Millisecond)
		res3, err := sc.RunReleaseAutoRegression(ctx, domain.RunReleaseAutoRegressionRequest{
			DeployTaskID: orig.ID,
			CheckIDs:     []string{"chk_live_1"},
		})
		if err != nil || res3 == nil || res3.Mode != "sent" {
			t.Fatalf("3rd live-steer after cooldown: expected retry mode=sent, got res=%+v err=%v", res3, err)
		}
		ptyH.mu.Lock()
		sentCount := len(ptyH.normalTexts)
		ptyH.mu.Unlock()
		if sentCount != 2 {
			t.Fatalf("expected 2 live-steer inputs delivered (initial + post-cooldown retry), got %d", sentCount)
		}
	})

	t.Run("CheckReleaseDriftSHAPrefixAndUnsafeRefGuard", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()

		repoDir := filepath.Join(t.TempDir(), "svc-drift")
		if err := exec.Command("git", "init", repoDir).Run(); err != nil {
			t.Skipf("git init unavailable: %v", err)
		}
		runWave49Git(t, repoDir, "config", "user.email", "test@example.com")
		runWave49Git(t, repoDir, "config", "user.name", "Test User")
		runWave49Git(t, repoDir, "commit", "--allow-empty", "-m", "initial commit")

		fullSHA := runWave49Git(t, repoDir, "rev-parse", "HEAD")
		short7 := fullSHA[:7]
		short8 := fullSHA[:8]

		sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

		saveTaskWithCommit := func(id, commit string) {
			t.Helper()
			task := domain.Task{
				ID:       id,
				Source:   domain.SourceLocal,
				Title:    "drift-test-" + id,
				Status:   domain.StatusReview,
				RepoPath: repoDir,
				Release: &domain.ReleaseRecord{
					Stage: domain.ReleaseStagePendingProd,
					Repos: []domain.ReleaseRepoEntry{
						{Name: "svc-drift", Dir: repoDir, Branch: "main", Commit: commit},
					},
					UpdatedAt: time.Now().UTC(),
				},
			}
			if err := st.SaveTask(ctx, task); err != nil {
				t.Fatalf("SaveTask %s: %v", id, err)
			}
		}

		// 1. 40-char full SHA vs 8-char live HEAD -> zero drift!
		saveTaskWithCommit("t_full_sha", fullSHA)
		resFull, err := sc.CheckReleaseDrift(ctx, domain.CheckReleaseDriftRequest{TaskIDs: []string{"t_full_sha"}})
		if err != nil {
			t.Fatalf("CheckReleaseDrift full SHA: %v", err)
		}
		if resFull.HasDrift || len(resFull.Items) != 0 {
			t.Fatalf("expected zero drift when full 40-char SHA matches 8-char live HEAD (%s vs %s), got %+v", fullSHA, short8, resFull)
		}

		// 2. 7-char short SHA vs 8-char live HEAD -> zero drift!
		saveTaskWithCommit("t_short7_sha", short7)
		resShort7, err := sc.CheckReleaseDrift(ctx, domain.CheckReleaseDriftRequest{TaskIDs: []string{"t_short7_sha"}})
		if err != nil {
			t.Fatalf("CheckReleaseDrift 7-char SHA: %v", err)
		}
		if resShort7.HasDrift || len(resShort7.Items) != 0 {
			t.Fatalf("expected zero drift when 7-char SHA matches 8-char live HEAD (%s vs %s), got %+v", short7, short8, resShort7)
		}

		// 3. Unsafe / flag-injection ref tokens -> rejected before git log / rev-list, zero false drift!
		for idx, badCommit := range []string{"--all", "-n", "HEAD..main", "HEAD --format=evil"} {
			tid := fmt.Sprintf("t_unsafe_%d", idx)
			saveTaskWithCommit(tid, badCommit)
			resBad, err := sc.CheckReleaseDrift(ctx, domain.CheckReleaseDriftRequest{TaskIDs: []string{tid}})
			if err != nil {
				t.Fatalf("CheckReleaseDrift unsafe %q: %v", badCommit, err)
			}
			if resBad.HasDrift || len(resBad.Items) != 0 {
				t.Fatalf("expected unsafe ref token %q to be skipped cleanly, got %+v", badCommit, resBad)
			}
		}

		// 4. Add a genuine new commit -> drift must still be detected cleanly with `--` separator!
		runWave49Git(t, repoDir, "commit", "--allow-empty", "-m", "late unverified fix")
		resDrift, err := sc.CheckReleaseDrift(ctx, domain.CheckReleaseDriftRequest{TaskIDs: []string{"t_full_sha"}})
		if err != nil {
			t.Fatalf("CheckReleaseDrift genuine drift: %v", err)
		}
		if !resDrift.HasDrift || len(resDrift.Items) != 1 || resDrift.Items[0].AheadCount != 1 {
			t.Fatalf("expected genuine 1-commit drift to be detected, got %+v", resDrift)
		}
	})
}
