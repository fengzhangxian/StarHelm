package sync

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"starhelm/internal/sync/mailbox"
)

func newWave51KeyAndSubkeys(t *testing.T, spaceID string, epoch int) ([]byte, *EpochSubkeys) {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	sub, err := DeriveEpochSubkeys(key, spaceID, epoch)
	if err != nil {
		t.Fatalf("DeriveEpochSubkeys(epoch=%d): %v", epoch, err)
	}
	return key, sub
}

func TestWave51NonCASRenewDoesNotResurrectDeletedLease(t *testing.T) {
	ctx := context.Background()
	const spaceID = "space_wave51_noncas_del"
	_, sub := newWave51KeyAndSubkeys(t, spaceID, 1)

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }
	mb := mailbox.NewMemoryMailbox(false)

	lm := NewLeaseManager(mb, spaceID, 1, "host_a", "Host-A", sub, NewClock("host_a", nowFn))
	lm.SetNowFunc(nowFn)
	lm.SetNonCASQuietWindow(0)

	h, err := lm.Acquire(ctx, "worker:noncas_del", "run-1", 2*time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	// Simulate lease being deleted externally (e.g. expired GC or forced release).
	if err := mb.Delete(ctx, h.ObjectKey, ""); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	rErr := lm.Renew(ctx, h, 2*time.Minute)
	var held *LeaseHeldError
	if !errors.As(rErr, &held) {
		t.Fatalf("expected *LeaseHeldError when renewing deleted non-CAS lease, got %v", rErr)
	}

	// Ensure the deleted lease object was NEVER resurrected.
	if _, _, gErr := mb.Get(ctx, h.ObjectKey); !errors.Is(gErr, mailbox.ErrNotFound) {
		t.Fatalf("expected deleted lease to stay ErrNotFound, got %v", gErr)
	}
}

func TestWave51NonCASRenewDoesNotOverwriteNewerEpochLease(t *testing.T) {
	ctx := context.Background()
	const spaceID = "space_wave51_noncas_epoch"
	_, sub1 := newWave51KeyAndSubkeys(t, spaceID, 1)
	_, sub2 := newWave51KeyAndSubkeys(t, spaceID, 2)

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }
	mb := mailbox.NewMemoryMailbox(false)

	lm1 := NewLeaseManager(mb, spaceID, 1, "host_a", "Host-A", sub1, NewClock("host_a", nowFn))
	lm1.SetNowFunc(nowFn)
	lm1.SetNonCASQuietWindow(0)

	h1, err := lm1.Acquire(ctx, "worker:epoch_test", "run-1", 2*time.Minute)
	if err != nil {
		t.Fatalf("Acquire epoch 1: %v", err)
	}

	// Overwrite the exact same object key with epoch-2 ciphertext (unreadable by epoch 1).
	lm2 := NewLeaseManager(mb, spaceID, 2, "host_b", "Host-B", sub2, NewClock("host_b", nowFn))
	lm2.SetNowFunc(nowFn)
	epoch2CT, err := lm2.encryptLease(h1.ObjectKey, LeasePayload{
		OwnerHostID:   "host_b",
		OwnerHostName: "Host-B",
		ClaimID:       "epoch2-claim",
		HLC:           lm2.clock.Next(),
		AcquiredAtMs:  now.UnixMilli(),
		ExpiresAtMs:   now.Add(5 * time.Minute).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encryptLease epoch 2: %v", err)
	}
	if _, err := mb.Put(ctx, h1.ObjectKey, epoch2CT); err != nil {
		t.Fatalf("Put epoch 2 lease: %v", err)
	}

	rErr := lm1.Renew(ctx, h1, 2*time.Minute)
	var held *LeaseHeldError
	if !errors.As(rErr, &held) {
		t.Fatalf("expected *LeaseHeldError when renewing over newer-epoch lease, got %v", rErr)
	}

	// Verify epoch-2 ciphertext remained untouched.
	gotRaw, _, err := mb.Get(ctx, h1.ObjectKey)
	if err != nil {
		t.Fatalf("Get after failed renew: %v", err)
	}
	if !bytes.Equal(gotRaw, epoch2CT) {
		t.Fatal("epoch-1 Renew overwrote newer-epoch lease ciphertext!")
	}
}

func TestWave51CASRenewEmptyETagFailsClosedWithoutResurrection(t *testing.T) {
	ctx := context.Background()
	const spaceID = "space_wave51_cas_empty_etag"
	_, sub := newWave51KeyAndSubkeys(t, spaceID, 1)

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }
	mb := mailbox.NewMemoryMailbox(true)

	lm := NewLeaseManager(mb, spaceID, 1, "host_a", "Host-A", sub, NewClock("host_a", nowFn))
	lm.SetNowFunc(nowFn)

	h, err := lm.Acquire(ctx, "worker:cas_empty_etag", "run-1", 2*time.Minute)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	// Delete the object and clear ETag to simulate a handle missing CAS ETag.
	if err := mb.Delete(ctx, h.ObjectKey, h.ETag); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, badETag := range []string{"", "   "} {
		hCopy := *h
		hCopy.ETag = badETag
		rErr := lm.Renew(ctx, &hCopy, 2*time.Minute)
		var held *LeaseHeldError
		if !errors.As(rErr, &held) {
			t.Fatalf("etag=%q: expected *LeaseHeldError, got %v", badETag, rErr)
		}
		if _, _, gErr := mb.Get(ctx, h.ObjectKey); !errors.Is(gErr, mailbox.ErrNotFound) {
			t.Fatalf("etag=%q: deleted lease was resurrected, Get err=%v", badETag, gErr)
		}
	}
}

func TestWave51CASRenewPreconditionFailedReturnsLeaseHeldWithHolderAndUnwrap(t *testing.T) {
	ctx := context.Background()
	const spaceID = "space_wave51_cas_conflict"
	epochKey, sub := newWave51KeyAndSubkeys(t, spaceID, 1)

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }
	mb := mailbox.NewMemoryMailbox(true)

	lmA := NewLeaseManager(mb, spaceID, 1, "host_a", "Host-A", sub, NewClock("host_a", nowFn))
	lmA.SetNowFunc(nowFn)
	lmB := NewLeaseManager(mb, spaceID, 1, "host_b", "Host-B", sub, NewClock("host_b", nowFn))
	lmB.SetNowFunc(nowFn)

	const leaseName = "worker:cas_conflict"
	hA, err := lmA.Acquire(ctx, leaseName, "run-a", 2*time.Minute)
	if err != nil {
		t.Fatalf("lmA Acquire: %v", err)
	}

	// Host B takes over after expiry.
	now = now.Add(3 * time.Minute)
	if _, err := lmB.Acquire(ctx, leaseName, "run-b", 5*time.Minute); err != nil {
		t.Fatalf("lmB Acquire takeover: %v", err)
	}

	rErr := lmA.Renew(ctx, hA, 2*time.Minute)
	var held *LeaseHeldError
	if !errors.As(rErr, &held) {
		t.Fatalf("expected *LeaseHeldError on CAS Renew conflict, got %v", rErr)
	}
	if !errors.Is(rErr, mailbox.ErrPreconditionFailed) {
		t.Fatalf("expected errors.Is(rErr, ErrPreconditionFailed)=true, got false (err=%v)", rErr)
	}
	if held.Holder.OwnerHostID != "host_b" {
		t.Fatalf("expected LeaseHeldError holder=host_b, got %+v", held.Holder)
	}

	// Also verify Engine.RenewLease caches remoteLeaseHolders on CAS conflict.
	mb2 := newWave47Mailbox(true)
	engA := newWave47TestEngine(t, mb2, epochKey, sub, spaceID, "host_a", "Host-A", nowFn)
	engB := newWave47TestEngine(t, mb2, epochKey, sub, spaceID, "host_b", "Host-B", nowFn)

	tokA, okA, errA := engA.AcquireLease(ctx, leaseName, "run-a", 2*time.Minute)
	if errA != nil || !okA || tokA == nil {
		t.Fatalf("engA AcquireLease: ok=%v err=%v", okA, errA)
	}
	now = now.Add(3 * time.Minute)
	if _, okB, errB := engB.AcquireLease(ctx, leaseName, "run-b", 5*time.Minute); errB != nil || !okB {
		t.Fatalf("engB AcquireLease: ok=%v err=%v", okB, errB)
	}
	engA.mu.Lock()
	engA.heldLeases[leaseName].Payload.ExpiresAtMs = now.Add(2 * time.Minute).UnixMilli()
	engA.mu.Unlock()

	engErr := engA.RenewLease(ctx, tokA, 2*time.Minute)
	if !errors.Is(engErr, mailbox.ErrPreconditionFailed) {
		t.Fatalf("expected ErrPreconditionFailed from Engine.RenewLease, got %v", engErr)
	}
	var engHeld *LeaseHeldError
	if !errors.As(engErr, &engHeld) || engHeld.Holder.OwnerHostID != "host_b" {
		t.Fatalf("expected LeaseHeldError(host_b) from Engine.RenewLease, got %v", engErr)
	}
	engA.mu.RLock()
	cached, hasCached := engA.remoteLeaseHolders[leaseName]
	engA.mu.RUnlock()
	if !hasCached || cached.holder.OwnerHostID != "host_b" {
		t.Fatalf("expected engA.remoteLeaseHolders[%q] cached as host_b, got has=%v holder=%+v", leaseName, hasCached, cached.holder)
	}
}
