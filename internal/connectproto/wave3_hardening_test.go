package connectproto

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"testing"
)

func TestReplayGuardValidateClockAndEvictionNoLockout(t *testing.T) {
	g := NewReplayGuard(60_000)
	nowMs := int64(1_700_000_000_000)

	// 1) ValidateClock is stateless and never inserts into g.seen.
	if err := g.ValidateClock(nowMs, nowMs); err != nil {
		t.Fatalf("ValidateClock within window failed: %v", err)
	}
	if err := g.ValidateClock(nowMs, nowMs+120_000); err != ErrClockSkew {
		t.Fatalf("ValidateClock outside window expected ErrClockSkew, got %v", err)
	}
	g.mu.Lock()
	seenCount := len(g.seen)
	g.mu.Unlock()
	if seenCount != 0 {
		t.Fatalf("ValidateClock mutated replay table: len(seen)=%d", seenCount)
	}

	// 2) Fill g.seen to maxReplayGuardEntries with active (non-expired) timestamps.
	// Next CheckAt must evict oldest ~10% instead of globally locking out legitimate callers!
	g.mu.Lock()
	for i := 0; i < maxReplayGuardEntries; i++ {
		g.seen[fmt.Sprintf("nonce-%06d", i)] = nowMs - 30_000 + int64(i%30_000)
	}
	g.lastGC = nowMs
	g.mu.Unlock()

	if err := g.CheckAt(nowMs, nowMs, "legit-fresh-nonce-001"); err != nil {
		t.Fatalf("ReplayGuard globally locked out caller when table full: %v", err)
	}
	// Replay of the freshly accepted nonce must still be rejected.
	if err := g.CheckAt(nowMs, nowMs, "legit-fresh-nonce-001"); err != ErrReplayDetected {
		t.Fatalf("expected ErrReplayDetected on duplicate fresh nonce, got %v", err)
	}
	g.mu.Lock()
	afterCount := len(g.seen)
	g.mu.Unlock()
	if afterCount >= maxReplayGuardEntries {
		t.Fatalf("expected oldest ~10%% eviction to shrink table below %d, got %d", maxReplayGuardEntries, afterCount)
	}
}

func TestPrebuiltAESGCMAEADRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	aead, err := NewAESGCMAEAD(key)
	if err != nil {
		t.Fatalf("NewAESGCMAEAD: %v", err)
	}
	nonce := CounterNonce(DirServerToClient, 42)
	aad := []byte("session-1|42")
	pt := []byte("hello starhelm wave 3")

	ct, err := EncryptWithAEAD(aead, nonce, pt, aad)
	if err != nil {
		t.Fatalf("EncryptWithAEAD: %v", err)
	}
	got, err := DecryptWithAEAD(aead, nonce, ct, aad)
	if err != nil {
		t.Fatalf("DecryptWithAEAD: %v", err)
	}
	if !bytes.Equal(got, pt) {
		t.Fatalf("plaintext mismatch: got %q want %q", got, pt)
	}
	if _, err := DecryptWithAEAD(aead, nonce, ct, []byte("wrong-aad")); err != ErrDecryptFailed {
		t.Fatalf("expected ErrDecryptFailed for tampered AAD, got %v", err)
	}
}
