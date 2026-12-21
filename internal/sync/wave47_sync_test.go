package sync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

type wave47Mailbox struct {
	*mailbox.MemoryMailbox

	mu              sync.Mutex
	fixedModTimes   map[string]time.Time
	listWithOptsFn  func(ctx context.Context, prefix, after, ifNoneMatch string) ([]mailbox.MailboxObject, string, bool, error)
	onGet           func(ctx context.Context, key string)
	deletedKeys     []string
	deleteCount     atomic.Int32
}

var (
	_ mailbox.ExtendedMailbox   = (*wave47Mailbox)(nil)
	_ mailbox.IncrementalLister = (*wave47Mailbox)(nil)
)

func newWave47Mailbox(supportsCAS bool) *wave47Mailbox {
	return &wave47Mailbox{
		MemoryMailbox: mailbox.NewMemoryMailbox(supportsCAS),
		fixedModTimes: make(map[string]time.Time),
	}
}

func (m *wave47Mailbox) setModTime(key string, ts time.Time) {
	m.mu.Lock()
	m.fixedModTimes[key] = ts
	m.mu.Unlock()
}

func (m *wave47Mailbox) List(ctx context.Context, prefix string) ([]mailbox.MailboxObject, error) {
	objs, err := m.MemoryMailbox.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	for i := range objs {
		if ts, ok := m.fixedModTimes[objs[i].Key]; ok {
			objs[i].ModTime = ts
		}
	}
	m.mu.Unlock()
	return objs, nil
}

func (m *wave47Mailbox) ListWithOptions(ctx context.Context, prefix, after, ifNoneMatch string) ([]mailbox.MailboxObject, string, bool, error) {
	m.mu.Lock()
	fn := m.listWithOptsFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, prefix, after, ifNoneMatch)
	}
	objs, err := m.List(ctx, prefix)
	if err != nil {
		return nil, "", false, err
	}
	var filtered []mailbox.MailboxObject
	for _, o := range objs {
		if after != "" && o.Key <= after {
			continue
		}
		filtered = append(filtered, o)
	}
	return filtered, fmt.Sprintf("etag-%s-%d", prefix, len(filtered)), false, nil
}

func (m *wave47Mailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	m.mu.Lock()
	cb := m.onGet
	m.mu.Unlock()
	if cb != nil {
		cb(ctx, key)
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	return m.MemoryMailbox.Get(ctx, key)
}

func (m *wave47Mailbox) Delete(ctx context.Context, key string, expectedETag string) error {
	m.deleteCount.Add(1)
	m.mu.Lock()
	m.deletedKeys = append(m.deletedKeys, key)
	m.mu.Unlock()
	return m.MemoryMailbox.Delete(ctx, key, expectedETag)
}

func newWave47TestEngine(t *testing.T, mb mailbox.SyncMailbox, epochKey []byte, sub *EpochSubkeys, spaceID, hostID, hostName string, nowFn func() time.Time) *Engine {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open(%s): %v", hostID, err)
	}
	t.Cleanup(func() { _ = st.Close() })

	e := NewEngine(EngineOptions{Store: st, NowFunc: nowFn})
	t.Cleanup(func() { e.Close() })
	e.mu.Lock()
	e.enabled = true
	e.hostID = hostID
	e.hostName = hostName
	e.mb = mb
	e.epochKey = epochKey
	e.subkeys = sub
	e.clock = NewClock(hostID, nowFn)
	e.leases = e.newLeaseManager(mb, spaceID, 1, hostID, hostName, sub, e.clock)
	e.meta = &domain.SyncSpaceMeta{SpaceID: spaceID, HostID: hostID, GroupEpoch: 1}
	e.mu.Unlock()
	return e
}

func TestWave47IsLeaseLostError(t *testing.T) {
	if isLeaseLostError(nil) {
		t.Fatal("nil error must not be treated as lease-lost")
	}
	if isLeaseLostError(errors.New("transient timeout")) {
		t.Fatal("transient error must not be treated as lease-lost")
	}
	cases := []struct {
		name string
		err  error
	}{
		{"precondition", mailbox.ErrPreconditionFailed},
		{"wrapped_precondition", fmt.Errorf("renew failed: %w", mailbox.ErrPreconditionFailed)},
		{"not_found", mailbox.ErrNotFound},
		{"wrapped_not_found", fmt.Errorf("renew failed: %w", mailbox.ErrNotFound)},
		{"lease_held", &LeaseHeldError{LogicalName: "worker:blob_gc"}},
		{"wrapped_lease_held", fmt.Errorf("conflict: %w", &LeaseHeldError{LogicalName: "worker:blob_gc"})},
	}
	for _, tc := range cases {
		if !isLeaseLostError(tc.err) {
			t.Errorf("isLeaseLostError(%s) = false, want true", tc.name)
		}
	}
}

func TestWave47LeaseEvictionOnRenewAndAcquireLoss(t *testing.T) {
	ctx := context.Background()
	const spaceID = "space_wave47_lease_evict"
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, 1)
	if err != nil {
		t.Fatalf("DeriveEpochSubkeys: %v", err)
	}

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	t.Run("CASRenewPreconditionFailedEvictsHeldLease", func(t *testing.T) {
		mb := newWave47Mailbox(true)
		engA := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_a", "Host-A", nowFn)
		engB := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_b", "Host-B", nowFn)

		const leaseName = "worker:yunxiao_poll"
		tokA, ok, err := engA.AcquireLease(ctx, leaseName, "run-a", 2*time.Minute)
		if err != nil || !ok || tokA == nil {
			t.Fatalf("engA AcquireLease: tok=%v ok=%v err=%v", tokA, ok, err)
		}
		if !engA.IsLeaseHeldBySelf(leaseName) {
			t.Fatal("expected engA to hold lease before takeover")
		}

		// Simulate lease expiry & takeover by Host B, while Host A still has stale local cache.
		advance(3 * time.Minute)
		tokB, okB, errB := engB.AcquireLease(ctx, leaseName, "run-b", 5*time.Minute)
		if errB != nil || !okB || tokB == nil {
			t.Fatalf("engB AcquireLease takeover: tok=%v ok=%v err=%v", tokB, okB, errB)
		}

		// Force Host A's cached expiry into the future to simulate clock skew / split-brain.
		engA.mu.Lock()
		engA.heldLeases[leaseName].Payload.ExpiresAtMs = nowFn().Add(2 * time.Minute).UnixMilli()
		engA.mu.Unlock()

		// RenewLease fails with ErrPreconditionFailed and MUST delete stale heldLeases entry.
		rErr := engA.RenewLease(ctx, tokA, 2*time.Minute)
		if !errors.Is(rErr, mailbox.ErrPreconditionFailed) {
			t.Fatalf("expected ErrPreconditionFailed from engA RenewLease, got %v", rErr)
		}
		if engA.IsLeaseHeldBySelf(leaseName) {
			t.Fatal("expected engA heldLeases to be evicted after ErrPreconditionFailed")
		}
		engA.mu.RLock()
		_, stillPresent := engA.heldLeases[leaseName]
		engA.mu.RUnlock()
		if stillPresent {
			t.Fatal("expected engA.heldLeases[leaseName] to be deleted")
		}
	})

	t.Run("NonCASRenewLeaseHeldUpdatesRemoteHolderAndEvictsSelf", func(t *testing.T) {
		mb := newWave47Mailbox(false)
		engA := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_a", "Host-A", nowFn)
		engB := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_b", "Host-B", nowFn)
		engA.leases.nonCASQuietWindow = 0
		engB.leases.nonCASQuietWindow = 0

		const leaseName = "worker:dingtalk_intake"
		tokA, ok, err := engA.AcquireLease(ctx, leaseName, "run-a", 2*time.Minute)
		if err != nil || !ok || tokA == nil {
			t.Fatalf("engA AcquireLease: tok=%v ok=%v err=%v", tokA, ok, err)
		}

		advance(3 * time.Minute)
		tokB, okB, errB := engB.AcquireLease(ctx, leaseName, "run-b", 3*time.Minute)
		if errB != nil || !okB || tokB == nil {
			t.Fatalf("engB AcquireLease takeover: tok=%v ok=%v err=%v", tokB, okB, errB)
		}

		// Simulate stale local lease on Host A.
		engA.mu.Lock()
		engA.heldLeases[leaseName].Payload.ExpiresAtMs = nowFn().Add(2 * time.Minute).UnixMilli()
		engA.mu.Unlock()

		rErr := engA.RenewLease(ctx, tokA, 2*time.Minute)
		var held *LeaseHeldError
		if !errors.As(rErr, &held) {
			t.Fatalf("expected LeaseHeldError from non-CAS RenewLease, got %v", rErr)
		}
		if engA.IsLeaseHeldBySelf(leaseName) {
			t.Fatal("expected engA heldLeases to be evicted on LeaseHeldError")
		}
		engA.mu.RLock()
		cached, hasCached := engA.remoteLeaseHolders[leaseName]
		engA.mu.RUnlock()
		if !hasCached || cached.holder.OwnerHostID != "host_b" {
			t.Fatalf("expected engA.remoteLeaseHolders[%q] updated to host_b, got has=%v holder=%+v", leaseName, hasCached, cached.holder)
		}
	})

	t.Run("AcquireLeaseHeldErrorEvictsStaleHeldLease", func(t *testing.T) {
		mb := newWave47Mailbox(true)
		engA := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_a", "Host-A", nowFn)
		engB := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_b", "Host-B", nowFn)

		const taskLease = "task:t-wave47"
		tokA, ok, err := engA.AcquireLease(ctx, taskLease, "run-a", 2*time.Minute)
		if err != nil || !ok || tokA == nil {
			t.Fatalf("engA AcquireLease(task): tok=%v ok=%v err=%v", tokA, ok, err)
		}

		advance(3 * time.Minute)
		tokB, okB, errB := engB.AcquireLease(ctx, taskLease, "run-b", 3*time.Minute)
		if errB != nil || !okB || tokB == nil {
			t.Fatalf("engB AcquireLease(task) takeover: tok=%v ok=%v err=%v", tokB, okB, errB)
		}

		// Keep stale local entry in engA.heldLeases (as if ExpiresAtMs hadn't been evicted yet).
		engA.mu.Lock()
		engA.heldLeases[taskLease].Payload.ExpiresAtMs = nowFn().Add(time.Minute).UnixMilli()
		engA.mu.Unlock()

		_, okA2, errA2 := engA.AcquireLease(ctx, taskLease, "run-a2", 2*time.Minute)
		var held *LeaseHeldError
		if okA2 || !errors.As(errA2, &held) {
			t.Fatalf("expected LeaseHeldError on engA re-acquire, got ok=%v err=%v", okA2, errA2)
		}
		engA.mu.RLock()
		_, stillPresent := engA.heldLeases[taskLease]
		engA.mu.RUnlock()
		if stillPresent {
			t.Fatal("expected engA.heldLeases[taskLease] to be deleted on LeaseHeldError")
		}
	})
}

func TestWave47OrphanBlobGCAbortsOnLeaseLoss(t *testing.T) {
	ctx := context.Background()
	const spaceID = "space_wave47_blob_gc"
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, 1)
	if err != nil {
		t.Fatalf("DeriveEpochSubkeys: %v", err)
	}

	makeOrphanBlobKey := func(seed string) string {
		sum := sha256.Sum256([]byte(seed))
		return "blobs/" + hex.EncodeToString(sum[:]) + ".enc"
	}

	t.Run("AbortsWithoutDeletingBlobsWhenLeaseLostMidGC", func(t *testing.T) {
		var clockMu sync.Mutex
		curNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curNow
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			curNow = curNow.Add(d)
			clockMu.Unlock()
		}

		mb := newWave47Mailbox(true)
		engA := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_a", "Host-A", nowFn)
		engB := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_b", "Host-B", nowFn)

		// Seed an old orphan blob that would normally be deleted.
		orphanKey := makeOrphanBlobKey("orphan-blob-1")
		if _, err := mb.Put(ctx, orphanKey, []byte("encrypted-orphan")); err != nil {
			t.Fatalf("seed orphan blob: %v", err)
		}
		mb.setModTime(orphanKey, curNow.Add(-48*time.Hour))

		// Seed a valid encrypted op chunk so GC enters the fetch loop and calls mb.Get.
		chunkKey := fmt.Sprintf("hosts/host_peer/ops/%016d_0001.enc", curNow.UnixMilli())
		env := OpChunkEnvelope{
			ProtocolMajor: domain.SyncProtocolMajor,
			ProtocolMinor: domain.SyncProtocolMinor,
			Kind:          "ops",
			SpaceID:       spaceID,
			Epoch:         1,
			HostID:        "host_peer",
			CreatedAt:     curNow.UTC(),
			Ops:           nil,
		}
		ct, err := engA.encryptChunk(sub.OpsKey, spaceID, 1, "host_peer", chunkKey, env)
		if err != nil {
			t.Fatalf("encryptChunk: %v", err)
		}
		if _, err := mb.Put(ctx, chunkKey, ct); err != nil {
			t.Fatalf("seed op chunk: %v", err)
		}

		// When GC fetches the op chunk, advance clock > 60s and let Host B steal worker:blob_gc!
		var stolen atomic.Bool
		mb.mu.Lock()
		mb.onGet = func(getCtx context.Context, key string) {
			if key == chunkKey && stolen.CompareAndSwap(false, true) {
				advance(3 * time.Minute)
				if _, okB, errB := engB.AcquireLease(context.Background(), "worker:blob_gc", "gc-b", 2*time.Minute); errB != nil || !okB {
					t.Errorf("Host B takeover of worker:blob_gc failed: ok=%v err=%v", okB, errB)
				}
			}
		}
		mb.mu.Unlock()

		ran, err := engA.runOrphanBlobGCWithCutoff(ctx, 1*time.Hour, true)
		if err != nil {
			t.Fatalf("expected nil error on graceful lease-loss abort, got %v", err)
		}
		if ran {
			t.Fatal("expected runOrphanBlobGCWithCutoff to return ran=false when lease is lost")
		}
		if !stolen.Load() {
			t.Fatal("test setup error: lease takeover hook never fired")
		}
		if _, _, getErr := mb.MemoryMailbox.Get(ctx, orphanKey); getErr != nil {
			t.Fatalf("orphan blob MUST NOT be deleted after lease loss; Get err=%v", getErr)
		}
		if mb.deleteCount.Load() != 0 {
			t.Fatalf("expected 0 mailbox deletes after lease loss, got %d (%v)", mb.deleteCount.Load(), mb.deletedKeys)
		}
		if engA.IsLeaseHeldBySelf("worker:blob_gc") {
			t.Fatal("expected engA to have cleared local worker:blob_gc lease after lease loss")
		}
	})

	t.Run("DeletesOrphanBlobWhenLeaseStillHeld", func(t *testing.T) {
		curNow := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
		nowFn := func() time.Time { return curNow }

		mb := newWave47Mailbox(true)
		engA := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_a", "Host-A", nowFn)

		orphanKey := makeOrphanBlobKey("orphan-blob-delete-ok")
		if _, err := mb.Put(ctx, orphanKey, []byte("encrypted-orphan")); err != nil {
			t.Fatalf("seed orphan blob: %v", err)
		}
		mb.setModTime(orphanKey, curNow.Add(-48*time.Hour))

		ran, err := engA.runOrphanBlobGCWithCutoff(ctx, 1*time.Hour, true)
		if err != nil || !ran {
			t.Fatalf("expected GC to succeed when lease held: ran=%v err=%v", ran, err)
		}
		if _, _, getErr := mb.MemoryMailbox.Get(ctx, orphanKey); !errors.Is(getErr, mailbox.ErrNotFound) {
			t.Fatalf("expected orphan blob to be deleted when lease held, got err=%v", getErr)
		}
	})
}

func TestWave47TargetedWakePullRequeuesIncompletePeers(t *testing.T) {
	ctx := context.Background()
	const spaceID = "space_wave47_wake_requeue"
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, 1)
	if err != nil {
		t.Fatalf("DeriveEpochSubkeys: %v", err)
	}
	curNow := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return curNow }

	setupTargetedEngine := func(t *testing.T, mb *wave47Mailbox) *Engine {
		t.Helper()
		eng := newWave47TestEngine(t, mb, epochKey, sub, spaceID, "host_self", "Self-PC", nowFn)
		eng.mu.Lock()
		eng.lastFullHostDiscover = curNow.Add(-10 * time.Second)
		eng.groupJustChanged = false
		eng.wsConnected = true
		eng.mu.Unlock()
		return eng
	}

	t.Run("EarlyReturnOnSecondPeerErrorRequeuesOnlyIncompletePeerAndSnapFlag", func(t *testing.T) {
		mb := newWave47Mailbox(true)
		mb.listWithOptsFn = func(lCtx context.Context, prefix, after, ifNoneMatch string) ([]mailbox.MailboxObject, string, bool, error) {
			if strings.HasPrefix(prefix, "hosts/peer-a/") {
				return nil, "etag-a", true, nil // 304 clean completion
			}
			if strings.HasPrefix(prefix, "hosts/peer-b/") {
				return nil, "", false, errors.New("simulated 503 on peer-b")
			}
			return nil, "", true, nil
		}
		eng := setupTargetedEngine(t, mb)
		eng.mu.Lock()
		eng.pendingWakeHosts = map[string]bool{"peer-a": true, "peer-b": true}
		eng.pendingWakeSnapshots = map[string]bool{"peer-b": true}
		eng.mu.Unlock()

		_, pullErr := eng.pullRemoteHosts(ctx)
		if pullErr == nil {
			t.Fatal("expected error from pullRemoteHosts when peer-b listing fails")
		}
		eng.mu.RLock()
		gotHosts := make(map[string]bool, len(eng.pendingWakeHosts))
		for k, v := range eng.pendingWakeHosts {
			gotHosts[k] = v
		}
		gotSnaps := make(map[string]bool, len(eng.pendingWakeSnapshots))
		for k, v := range eng.pendingWakeSnapshots {
			gotSnaps[k] = v
		}
		eng.mu.RUnlock()

		if gotHosts["peer-a"] {
			t.Fatalf("peer-a completed cleanly and should not be requeued, got %v", gotHosts)
		}
		if !gotHosts["peer-b"] {
			t.Fatalf("peer-b failed and MUST be requeued in pendingWakeHosts, got %v", gotHosts)
		}
		if !gotSnaps["peer-b"] {
			t.Fatalf("peer-b snapshot wake flag MUST be preserved in pendingWakeSnapshots, got %v", gotSnaps)
		}
	})

	t.Run("EarlyReturnOnFirstPeerErrorRequeuesAllUnprocessedPeers", func(t *testing.T) {
		mb := newWave47Mailbox(true)
		mb.listWithOptsFn = func(lCtx context.Context, prefix, after, ifNoneMatch string) ([]mailbox.MailboxObject, string, bool, error) {
			if strings.HasPrefix(prefix, "hosts/peer-a/") {
				return nil, "", false, errors.New("simulated failure on peer-a")
			}
			return nil, "etag-b", true, nil
		}
		eng := setupTargetedEngine(t, mb)
		eng.mu.Lock()
		eng.pendingWakeHosts = map[string]bool{"peer-a": true, "peer-b": true}
		eng.pendingWakeSnapshots = map[string]bool{"peer-a": true, "peer-b": true}
		eng.mu.Unlock()

		_, pullErr := eng.pullRemoteHosts(ctx)
		if pullErr == nil {
			t.Fatal("expected error when peer-a fails")
		}
		eng.mu.RLock()
		hasA := eng.pendingWakeHosts["peer-a"]
		hasB := eng.pendingWakeHosts["peer-b"]
		snapA := eng.pendingWakeSnapshots["peer-a"]
		snapB := eng.pendingWakeSnapshots["peer-b"]
		eng.mu.RUnlock()

		// Because peer-a errored at index 0 before peer-b was applied, BOTH must be requeued.
		if !hasA || !hasB || !snapA || !snapB {
			t.Fatalf("expected both peer-a and peer-b (and snapshot flags) requeued; got hosts=(a=%v,b=%v) snaps=(a=%v,b=%v)", hasA, hasB, snapA, snapB)
		}
	})

	t.Run("PartialChunkFailureRequeuesFailedPeerOnly", func(t *testing.T) {
		mb := newWave47Mailbox(true)
		badOpKey := fmt.Sprintf("hosts/peer-a/ops/%016d_0001.enc", curNow.UnixMilli())
		// Put undecryptable bytes so applyPeerHostChunks records opsOK=false without fatalErr.
		if _, err := mb.Put(ctx, badOpKey, []byte("corrupted-ciphertext")); err != nil {
			t.Fatalf("seed corrupted chunk: %v", err)
		}
		mb.listWithOptsFn = func(lCtx context.Context, prefix, after, ifNoneMatch string) ([]mailbox.MailboxObject, string, bool, error) {
			if prefix == "hosts/peer-a/ops/" {
				return []mailbox.MailboxObject{{Key: badOpKey, ETag: "e1", Size: 20, ModTime: curNow}}, "ops-etag-a", false, nil
			}
			if prefix == "hosts/peer-a/snapshots/" {
				return nil, "snap-etag-a", true, nil
			}
			return nil, "etag-ok", true, nil
		}

		eng := setupTargetedEngine(t, mb)
		eng.mu.Lock()
		eng.pendingWakeHosts = map[string]bool{"peer-a": true, "peer-b": true}
		eng.pendingWakeSnapshots = map[string]bool{"peer-a": true}
		eng.mu.Unlock()

		_, pullErr := eng.pullRemoteHosts(ctx)
		if pullErr != nil {
			t.Fatalf("expected nil fatal error on partial chunk failure, got %v", pullErr)
		}
		eng.mu.RLock()
		hasA := eng.pendingWakeHosts["peer-a"]
		hasB := eng.pendingWakeHosts["peer-b"]
		snapA := eng.pendingWakeSnapshots["peer-a"]
		eng.mu.RUnlock()

		if !hasA || !snapA {
			t.Fatalf("expected peer-a (and snap flag) requeued on partial chunk failure; got hasA=%v snapA=%v", hasA, snapA)
		}
		if hasB {
			t.Fatal("peer-b succeeded cleanly and should NOT be requeued")
		}
	})

	t.Run("AllPeersCleanLeavesPendingWakeEmpty", func(t *testing.T) {
		mb := newWave47Mailbox(true)
		mb.listWithOptsFn = func(lCtx context.Context, prefix, after, ifNoneMatch string) ([]mailbox.MailboxObject, string, bool, error) {
			return nil, "etag-304", true, nil
		}
		eng := setupTargetedEngine(t, mb)
		eng.mu.Lock()
		eng.pendingWakeHosts = map[string]bool{"peer-a": true, "peer-b": true}
		eng.pendingWakeSnapshots = map[string]bool{"peer-a": true}
		eng.mu.Unlock()

		if _, pullErr := eng.pullRemoteHosts(ctx); pullErr != nil {
			t.Fatalf("pullRemoteHosts unexpected error: %v", pullErr)
		}
		eng.mu.RLock()
		nHosts := len(eng.pendingWakeHosts)
		nSnaps := len(eng.pendingWakeSnapshots)
		eng.mu.RUnlock()
		if nHosts != 0 || nSnaps != 0 {
			t.Fatalf("expected empty pending wake maps after clean pull, got hosts=%d snaps=%d", nHosts, nSnaps)
		}
	})
}
