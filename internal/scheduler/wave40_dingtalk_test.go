package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func makeWave40DummyDWSBinary(t *testing.T) string {
	t.Helper()
	name := "dws"
	if runtime.GOOS == "windows" {
		name = "dws.exe"
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("dummy"), 0o755); err != nil {
		t.Fatalf("WriteFile dummy dws: %v", err)
	}
	return p
}

func newWave40DingTalkTestWorker(t *testing.T) (*dingTalkWorker, *store.Store, domain.AppSettings) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	w := sched.dtWorker

	cfg := domain.DefaultSettings()
	cfg.DingTalkMode = "native_dws"
	cfg.DWSPath = makeWave40DummyDWSBinary(t)
	cfg.DingTalkWatchDirect = false
	cfg.DingTalkWatchGroup = false
	if err := st.SaveSettings(context.Background(), cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	return w, st, cfg
}

func TestWave40DingTalkReconcileDrainsPreviousStreamWGBeforeSpawning(t *testing.T) {
	w, _, cfg := newWave40DingTalkTestWorker(t)
	defer w.Stop()

	var genSeq atomic.Int32
	var active atomic.Int32
	var maxConcurrent atomic.Int32
	gen1Started := make(chan struct{}, 1)
	gen1Exited := atomic.Bool{}
	gen2StartedAfterGen1Exit := atomic.Bool{}
	gen2Started := make(chan struct{}, 1)

	w.mu.Lock()
	w.reconcileDrainTimeout = 500 * time.Millisecond
	w.runStreamFn = func(ctx context.Context, kind string, _ []string) {
		g := genSeq.Add(1)
		cur := active.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		if g == 1 {
			select {
			case gen1Started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			// Simulate graceful child shutdown delay.
			time.Sleep(45 * time.Millisecond)
			gen1Exited.Store(true)
			return
		}
		if g == 2 {
			gen2StartedAfterGen1Exit.Store(gen1Exited.Load())
			select {
			case gen2Started <- struct{}{}:
			default:
			}
			<-ctx.Done()
		}
	}
	w.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start generation 1.
	w.Reconcile(ctx, cfg)
	select {
	case <-gen1Started:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for generation 1 stream to start")
	}

	// RestartStreams forces Reconcile to cancel generation 1, await its streamWG, then spawn generation 2.
	w.RestartStreams(ctx)
	select {
	case <-gen2Started:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for generation 2 stream to start")
	}

	if !gen1Exited.Load() {
		t.Fatalf("expected generation 1 to have exited")
	}
	if !gen2StartedAfterGen1Exit.Load() {
		t.Fatalf("expected generation 2 to start ONLY after generation 1 streamWG fully drained")
	}
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("expected zero overlap between generation 1 and generation 2, maxConcurrent=%d", got)
	}
}

func TestWave40DingTalkReconcileBoundedTimeoutOnStalledListener(t *testing.T) {
	w, _, cfg := newWave40DingTalkTestWorker(t)
	unblockGen1 := make(chan struct{})
	defer func() {
		close(unblockGen1)
		w.Stop()
	}()

	var genSeq atomic.Int32
	gen1Started := make(chan struct{}, 1)
	gen2Started := make(chan struct{}, 1)

	w.mu.Lock()
	w.reconcileDrainTimeout = 80 * time.Millisecond
	w.runStreamFn = func(ctx context.Context, _ string, _ []string) {
		g := genSeq.Add(1)
		if g == 1 {
			select {
			case gen1Started <- struct{}{}:
			default:
			}
			// Ignore ctx.Done() to simulate a stalled subprocess.
			<-unblockGen1
			return
		}
		select {
		case gen2Started <- struct{}{}:
		default:
		}
		<-ctx.Done()
	}
	w.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w.Reconcile(ctx, cfg)
	select {
	case <-gen1Started:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for generation 1")
	}

	// Toggle setting to force a replacement generation while gen1 stalls.
	cfg2 := cfg
	cfg2.DingTalkWatchDirect = true

	start := time.Now()
	w.Reconcile(ctx, cfg2)
	elapsed := time.Since(start)

	if elapsed < 55*time.Millisecond {
		t.Fatalf("expected Reconcile to wait up to reconcileDrainTimeout (80ms), returned too early in %v", elapsed)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("expected Reconcile drain to be bounded near 80ms, took %v", elapsed)
	}

	select {
	case <-gen2Started:
	case <-time.After(time.Second):
		t.Fatalf("expected generation 2 to launch after bounded drain timeout")
	}
}

func TestWave40DingTalkReconcileAbortsCleanlyOnParentCancelAndConcurrentStop(t *testing.T) {
	t.Run("ParentCtxCanceledDuringDrain", func(t *testing.T) {
		w, _, cfg := newWave40DingTalkTestWorker(t)
		unblockGen1 := make(chan struct{})
		defer func() {
			close(unblockGen1)
			w.Stop()
		}()

		var genSeq atomic.Int32
		gen1Started := make(chan struct{}, 1)

		w.mu.Lock()
		w.reconcileDrainTimeout = 2 * time.Second
		w.runStreamFn = func(_ context.Context, _ string, _ []string) {
			g := genSeq.Add(1)
			if g == 1 {
				select {
				case gen1Started <- struct{}{}:
				default:
				}
				<-unblockGen1
			}
		}
		w.mu.Unlock()

		parentCtx, parentCancel := context.WithCancel(context.Background())
		defer parentCancel()

		w.Reconcile(parentCtx, cfg)
		select {
		case <-gen1Started:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for generation 1")
		}

		cfg2 := cfg
		cfg2.DingTalkWatchDirect = true

		done := make(chan time.Duration, 1)
		go func() {
			t0 := time.Now()
			w.Reconcile(parentCtx, cfg2)
			done <- time.Since(t0)
		}()

		time.Sleep(40 * time.Millisecond)
		parentCancel()

		select {
		case elapsed := <-done:
			if elapsed > 600*time.Millisecond {
				t.Fatalf("expected Reconcile to abort promptly on parentCtx cancel, took %v", elapsed)
			}
		case <-time.After(time.Second):
			t.Fatalf("Reconcile did not return after parentCtx cancellation during drain")
		}

		time.Sleep(30 * time.Millisecond)
		if got := genSeq.Load(); got != 1 {
			t.Fatalf("expected no replacement generation after parentCtx cancel during drain, got %d generations", got)
		}
		w.mu.Lock()
		running := w.running
		w.mu.Unlock()
		if running {
			t.Fatalf("expected worker running=false after aborting drain on parentCtx cancel")
		}
	})

	t.Run("ConcurrentStopDuringDrain", func(t *testing.T) {
		w, _, cfg := newWave40DingTalkTestWorker(t)
		unblockGen1 := make(chan struct{})
		defer w.Stop()

		var genSeq atomic.Int32
		gen1Started := make(chan struct{}, 1)
		gen1Canceled := make(chan struct{}, 1)

		w.mu.Lock()
		w.reconcileDrainTimeout = 2 * time.Second
		w.runStreamFn = func(ctx context.Context, _ string, _ []string) {
			g := genSeq.Add(1)
			if g == 1 {
				select {
				case gen1Started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				select {
				case gen1Canceled <- struct{}{}:
				default:
				}
				<-unblockGen1
			}
		}
		w.mu.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		w.Reconcile(ctx, cfg)
		select {
		case <-gen1Started:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for generation 1")
		}

		cfg2 := cfg
		cfg2.DingTalkWatchGroup = true

		reconcileDone := make(chan struct{})
		go func() {
			defer close(reconcileDone)
			w.Reconcile(ctx, cfg2)
		}()

		select {
		case <-gen1Canceled:
		case <-time.After(time.Second):
			t.Fatalf("expected Reconcile to cancel generation 1")
		}

		// Concurrent Stop() while Reconcile is draining oldWG.
		w.Stop()
		close(unblockGen1)

		select {
		case <-reconcileDone:
		case <-time.After(time.Second):
			t.Fatalf("Reconcile did not return after oldWG unblocked")
		}

		time.Sleep(30 * time.Millisecond)
		if got := genSeq.Load(); got != 1 {
			t.Fatalf("expected concurrent Stop() during drain to prevent spawning generation 2, got %d generations", got)
		}
		w.mu.Lock()
		running := w.running
		w.mu.Unlock()
		if running {
			t.Fatalf("expected worker running=false after concurrent Stop() during drain")
		}
	})
}
