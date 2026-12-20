package probe

import (
	"testing"
	"time"
)

func TestHasNpmCacheAndInvalidate(t *testing.T) {
	InvalidateHasNpmCache()
	first := getHasNpmCached(false)

	hasNpmMu.RLock()
	ts1 := hasNpmCheckedAt
	hasNpmMu.RUnlock()
	if ts1.IsZero() {
		t.Fatalf("expected hasNpmCheckedAt populated")
	}

	// Cached read within TTL must NOT refresh timestamp.
	second := getHasNpmCached(false)
	if second != first {
		t.Fatalf("expected cached result %v, got %v", first, second)
	}
	hasNpmMu.RLock()
	ts2 := hasNpmCheckedAt
	hasNpmMu.RUnlock()
	if !ts2.Equal(ts1) {
		t.Fatalf("expected cached timestamp unchanged")
	}

	// Explicit invalidation clears timestamp.
	InvalidateHasNpmCache()
	hasNpmMu.RLock()
	ts3 := hasNpmCheckedAt
	hasNpmMu.RUnlock()
	if !ts3.IsZero() {
		t.Fatalf("expected InvalidateHasNpmCache to clear timestamp, got %v", ts3)
	}

	// Expired entry refreshes cleanly.
	hasNpmMu.Lock()
	hasNpmCheckedAt = time.Now().Add(-2 * hasNpmCacheTTL)
	hasNpmMu.Unlock()
	_ = getHasNpmCached(false)
	hasNpmMu.RLock()
	refreshed := time.Since(hasNpmCheckedAt) < 5*time.Second
	hasNpmMu.RUnlock()
	if !refreshed {
		t.Fatalf("expected expired hasNpm cache to refresh")
	}
}
