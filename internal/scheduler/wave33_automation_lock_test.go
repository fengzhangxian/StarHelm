package scheduler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func countAutoRuleLockEntries() int {
	autoRuleLocksMu.Lock()
	defer autoRuleLocksMu.Unlock()
	return len(autoRuleLocks)
}

func TestWave33AutoRuleLockSerializesSameRuleAndRunsDifferentRulesConcurrently(t *testing.T) {
	sched, _ := newWave3TestScheduler(t)
	schedOther, _ := newWave3TestScheduler(t)

	// 1. Concurrent acquisitions on the same rule must serialize strictly (peak concurrency == 1).
	const workers = 8
	const iters = 6
	var inFlight atomic.Int32
	var peak atomic.Int32
	var wg sync.WaitGroup

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				release := sched.acquireAutoRuleLock("auto_w33_serial")
				cur := inFlight.Add(1)
				for {
					prev := peak.Load()
					if cur <= prev || peak.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
				inFlight.Add(-1)
				release()
			}
		}()
	}
	wg.Wait()

	if got := peak.Load(); got != 1 {
		t.Fatalf("expected peak concurrency == 1 for same rule, got %d", got)
	}
	if got := countAutoRuleLockEntries(); got != 0 {
		t.Fatalf("expected 0 retained entries in autoRuleLocks after serialization test, got %d", got)
	}

	// 2. Different rule IDs on the same Scheduler run concurrently without blocking each other.
	relA := sched.acquireAutoRuleLock("auto_w33_rule_a")
	bEntered := make(chan struct{})
	bRelease := make(chan struct{})
	bDone := make(chan struct{})
	go func() {
		defer close(bDone)
		relB := sched.acquireAutoRuleLock("auto_w33_rule_b")
		close(bEntered)
		<-bRelease
		relB()
	}()

	select {
	case <-bEntered:
	case <-time.After(2 * time.Second):
		relA()
		t.Fatalf("different rule IDs blocked each other instead of running concurrently")
	}
	close(bRelease)
	<-bDone
	relA()

	// 3. Same rule ID on two distinct Scheduler instances runs concurrently (zero cross-Scheduler sharing).
	relS1 := sched.acquireAutoRuleLock("auto_w33_same_id")
	s2Entered := make(chan struct{})
	s2Done := make(chan struct{})
	go func() {
		defer close(s2Done)
		relS2 := schedOther.acquireAutoRuleLock("auto_w33_same_id")
		close(s2Entered)
		relS2()
	}()

	select {
	case <-s2Entered:
	case <-time.After(2 * time.Second):
		relS1()
		t.Fatalf("distinct Scheduler instances shared lock for the same rule ID")
	}
	<-s2Done
	relS1()

	if got := countAutoRuleLockEntries(); got != 0 {
		t.Fatalf("expected 0 retained entries in autoRuleLocks after concurrent tests, got %d", got)
	}
}

func TestWave33AutoRuleLockCleanupOnReleaseAndDeleteAutomation(t *testing.T) {
	sched, st := newWave3TestScheduler(t)
	ctx := context.Background()

	rule := domain.AutomationRule{
		ID:      "auto_w33_cleanup_1",
		Name:    "Wave33 Cleanup Rule",
		Prompt:  "check status",
		Enabled: true,
		Trigger: domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 60},
	}
	if err := st.SaveAutomation(ctx, rule); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	// Acquiring populates 1 entry; idempotent double-release reclaims it to 0 without panic or underflow.
	release := sched.acquireAutoRuleLock(rule.ID)
	if got := countAutoRuleLockEntries(); got != 1 {
		release()
		t.Fatalf("expected 1 active entry while lock held, got %d", got)
	}
	release()
	release() // idempotent second release

	if got := countAutoRuleLockEntries(); got != 0 {
		t.Fatalf("expected 0 retained entries after release, got %d", got)
	}

	// Legacy hook + DeleteAutomation also leaves zero entries in both tables.
	_ = getAutoRuleMutex(rule.ID)
	if err := sched.DeleteAutomation(ctx, rule.ID); err != nil {
		t.Fatalf("DeleteAutomation: %v", err)
	}
	if _, exists := autoRuleLaunchMu.Load(rule.ID); exists {
		t.Fatalf("expected legacy autoRuleLaunchMu entry deleted on DeleteAutomation")
	}
	if got := countAutoRuleLockEntries(); got != 0 {
		t.Fatalf("expected 0 retained entries in autoRuleLocks after DeleteAutomation, got %d", got)
	}
}
