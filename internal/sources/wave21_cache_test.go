package sources

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestMCPSessionInitStripeDeterministicAndTokenAgnostic(t *testing.T) {
	epBase := "https://mcp.example.com/v1/stream"
	mu1 := mcpSessionInitStripe(epBase)
	mu2 := mcpSessionInitStripe("  HTTPS://MCP.EXAMPLE.COM/v1/stream/  ")
	if mu1 == nil || mu1 != mu2 {
		t.Fatalf("expected identical stripe mutex for normalized endpoint variants, got %p vs %p", mu1, mu2)
	}

	// Verify pointer belongs to fixed mcpSessionInitStripes array (zero heap map/mutex allocation).
	inArray := func(p *sync.Mutex) bool {
		for i := range mcpSessionInitStripes {
			if p == &mcpSessionInitStripes[i] {
				return true
			}
		}
		return false
	}
	if !inArray(mu1) {
		t.Fatalf("expected stripe mutex %p to reside inside fixed mcpSessionInitStripes array", mu1)
	}

	// Simulate 200 bearer token rotations against the same endpoint: mutex pointer stays identical.
	for i := 0; i < 200; i++ {
		c := NewMCPClient(epBase, fmt.Sprintf("rotated-token-%d", i), time.Second)
		if got := mcpSessionInitStripe(c.endpoint); got != mu1 {
			t.Fatalf("rotation %d: expected same stripe mutex %p, got %p", i, mu1, got)
		}
	}

	// Distinct endpoints should distribute across multiple stripes.
	seen := map[*sync.Mutex]bool{}
	for i := 0; i < 64; i++ {
		m := mcpSessionInitStripe(fmt.Sprintf("https://endpoint-%d.example.com/mcp", i))
		if !inArray(m) {
			t.Fatalf("endpoint %d: mutex %p outside mcpSessionInitStripes", i, m)
		}
		seen[m] = true
	}
	if len(seen) < 4 {
		t.Fatalf("expected distinct endpoints to spread across stripes, only hit %d", len(seen))
	}
}

func TestMCPSessionCacheBoundedOnTokenRotation(t *testing.T) {
	mcpSessionCacheMu.Lock()
	prev := mcpSessionCache
	mcpSessionCache = map[string]cachedMCPSession{}
	mcpSessionCacheMu.Unlock()
	t.Cleanup(func() {
		mcpSessionCacheMu.Lock()
		mcpSessionCache = prev
		mcpSessionCacheMu.Unlock()
	})

	// Seed expired entries that should be evicted first.
	mcpSessionCacheMu.Lock()
	for i := 0; i < 10; i++ {
		mcpSessionCache[fmt.Sprintf("expired-%d", i)] = cachedMCPSession{
			id:        fmt.Sprintf("sid-exp-%d", i),
			updatedAt: time.Now().Add(-2 * mcpSessionCacheTTL),
		}
	}
	mcpSessionCacheMu.Unlock()

	for i := 0; i < 110; i++ {
		saveCachedMCPSession("https://mcp.example.com/v1", fmt.Sprintf("tok-%d", i), nil, fmt.Sprintf("sid-%d", i), false)
	}

	mcpSessionCacheMu.Lock()
	n := len(mcpSessionCache)
	_, hasExpired := mcpSessionCache["expired-0"]
	mcpSessionCacheMu.Unlock()

	if n > mcpSessionCacheMaxEntries {
		t.Fatalf("expected mcpSessionCache len <= %d, got %d", mcpSessionCacheMaxEntries, n)
	}
	if hasExpired {
		t.Fatalf("expected expired mcpSessionCache entry to be pruned")
	}
}

func TestDTMediaOwnerCacheBoundedEviction(t *testing.T) {
	dtMediaOwnerCacheMu.Lock()
	prev := dtMediaOwnerCache
	dtMediaOwnerCache = map[string]dtConvOwnerCacheEntry{}
	dtMediaOwnerCacheMu.Unlock()
	t.Cleanup(func() {
		dtMediaOwnerCacheMu.Lock()
		dtMediaOwnerCache = prev
		dtMediaOwnerCacheMu.Unlock()
	})

	now := time.Now()
	// Insert 12 expired entries first.
	for i := 0; i < 12; i++ {
		putDTMediaOwnerCache(fmt.Sprintf("cid-expired-%d", i), dtConvOwnerCacheEntry{
			FetchedAt: now.Add(-dtMediaOwnerCacheTTL - time.Minute),
			ByExact:   map[string]dtResourceOwnerHit{},
			ByClean:   map[string]dtResourceOwnerHit{},
		})
	}

	// Insert 120 fresh entries with monotonically increasing timestamps.
	base := now.Add(-2 * time.Minute)
	for i := 0; i < 120; i++ {
		putDTMediaOwnerCache(fmt.Sprintf("cid-fresh-%03d", i), dtConvOwnerCacheEntry{
			FetchedAt: base.Add(time.Duration(i) * time.Millisecond),
			ByExact:   map[string]dtResourceOwnerHit{},
			ByClean:   map[string]dtResourceOwnerHit{},
		})
	}

	dtMediaOwnerCacheMu.Lock()
	n := len(dtMediaOwnerCache)
	_, hasExpired := dtMediaOwnerCache["cid-expired-0"]
	_, hasOldestFresh := dtMediaOwnerCache["cid-fresh-000"]
	_, hasNewestFresh := dtMediaOwnerCache["cid-fresh-119"]
	dtMediaOwnerCacheMu.Unlock()

	if n > dtMediaOwnerCacheMaxEntries {
		t.Fatalf("expected dtMediaOwnerCache len <= %d, got %d", dtMediaOwnerCacheMaxEntries, n)
	}
	if n != dtMediaOwnerCacheMaxEntries {
		t.Fatalf("expected dtMediaOwnerCache len == %d after 120 fresh writes, got %d", dtMediaOwnerCacheMaxEntries, n)
	}
	if hasExpired {
		t.Fatalf("expected expired dtMediaOwnerCache entries to be pruned")
	}
	if hasOldestFresh {
		t.Fatalf("expected oldest fresh entry cid-fresh-000 to be evicted")
	}
	if !hasNewestFresh {
		t.Fatalf("expected newest fresh entry cid-fresh-119 to be retained")
	}
}

func TestYunxiaoAdapterCacheEvictionAndStripedMutex(t *testing.T) {
	y := &YunxiaoAdapter{
		memberCache:      map[string]yxMemberCacheEntry{},
		splitTypeCache:   map[string]yxSplitTypeCacheEntry{},
		splitMetaCache:   map[string]yxSplitMetaCacheEntry{},
		projListCache:    map[string]yxProjectListCacheEntry{},
		fieldConfigCache: map[string]yxFieldConfigCacheEntry{},
		fetchProjCache:   map[string]yxFetchProjCacheEntry{},
	}

	// Verify striped memberFetchMu is deterministic and resides in the fixed 32-element array.
	inStripes := func(p *sync.Mutex) bool {
		for i := range y.memberFetchMu {
			if p == &y.memberFetchMu[i] {
				return true
			}
		}
		return false
	}
	mA := y.memberFetchStripe("org-1", "proj-1")
	mB := y.memberFetchStripe(" org-1 ", " proj-1 ")
	if mA == nil || mA != mB || !inStripes(mA) {
		t.Fatalf("expected deterministic in-array stripe mutex, got %p vs %p", mA, mB)
	}
	seenStripes := map[*sync.Mutex]bool{}
	for i := 0; i < 64; i++ {
		s := y.memberFetchStripe("org-1", fmt.Sprintf("proj-%d", i))
		if !inStripes(s) {
			t.Fatalf("stripe %d outside fixed array", i)
		}
		seenStripes[s] = true
	}
	if len(seenStripes) < 4 {
		t.Fatalf("expected striped memberFetchMu to distribute keys, hit only %d stripes", len(seenStripes))
	}

	now := time.Now()
	base := now.Add(-2 * time.Minute)
	const total = 180

	// Populate expired + fresh entries across all 6 YunxiaoAdapter cache maps and verify TTL + cap eviction.
	for i := 0; i < 10; i++ {
		k := fmt.Sprintf("exp-%d", i)
		old := now.Add(-30 * time.Minute)
		y.memberCache[k] = yxMemberCacheEntry{members: []domain.TaskMemberOption{{ID: k}}, fetchedAt: old}
		y.splitTypeCache[k] = yxSplitTypeCacheEntry{fetchedAt: old}
		y.splitMetaCache[k] = yxSplitMetaCacheEntry{fetchedAt: old}
		y.projListCache[k] = yxProjectListCacheEntry{fetchedAt: old}
		y.fieldConfigCache[k] = yxFieldConfigCacheEntry{fetchedAt: old}
		y.fetchProjCache[k] = yxFetchProjCacheEntry{fetchedAt: old}
	}
	for i := 0; i < total; i++ {
		k := fmt.Sprintf("k-%03d", i)
		at := base.Add(time.Duration(i) * time.Millisecond)
		y.memberCache[k] = yxMemberCacheEntry{members: []domain.TaskMemberOption{{ID: k}}, fetchedAt: at}
		y.splitTypeCache[k] = yxSplitTypeCacheEntry{fetchedAt: at}
		y.splitMetaCache[k] = yxSplitMetaCacheEntry{fetchedAt: at}
		y.projListCache[k] = yxProjectListCacheEntry{fetchedAt: at}
		y.fieldConfigCache[k] = yxFieldConfigCacheEntry{fetchedAt: at}
		y.fetchProjCache[k] = yxFetchProjCacheEntry{fetchedAt: at}
	}

	pruneYXCacheMap(y.memberCache, func(v yxMemberCacheEntry) time.Time { return v.fetchedAt }, 10*time.Minute, now)
	pruneYXCacheMap(y.splitTypeCache, func(v yxSplitTypeCacheEntry) time.Time { return v.fetchedAt }, 15*time.Minute, now)
	pruneYXCacheMap(y.splitMetaCache, func(v yxSplitMetaCacheEntry) time.Time { return v.fetchedAt }, 10*time.Minute, now)
	pruneYXCacheMap(y.projListCache, func(v yxProjectListCacheEntry) time.Time { return v.fetchedAt }, 15*time.Minute, now)
	pruneYXCacheMap(y.fieldConfigCache, func(v yxFieldConfigCacheEntry) time.Time { return v.fetchedAt }, 10*time.Minute, now)
	pruneYXCacheMap(y.fetchProjCache, func(v yxFetchProjCacheEntry) time.Time { return v.fetchedAt }, 5*time.Minute, now)

	check := func(name string, size int, hasExp, hasOldest, hasNewest bool) {
		t.Helper()
		if size != yxCacheMaxEntries {
			t.Fatalf("%s: expected len == %d, got %d", name, yxCacheMaxEntries, size)
		}
		if hasExp {
			t.Fatalf("%s: expected expired entry to be pruned", name)
		}
		if hasOldest {
			t.Fatalf("%s: expected oldest fresh entry k-000 to be evicted", name)
		}
		if !hasNewest {
			t.Fatalf("%s: expected newest fresh entry k-179 to be retained", name)
		}
	}

	_, mExp := y.memberCache["exp-0"]
	_, mOld := y.memberCache["k-000"]
	_, mNew := y.memberCache["k-179"]
	check("memberCache", len(y.memberCache), mExp, mOld, mNew)

	_, stExp := y.splitTypeCache["exp-0"]
	_, stOld := y.splitTypeCache["k-000"]
	_, stNew := y.splitTypeCache["k-179"]
	check("splitTypeCache", len(y.splitTypeCache), stExp, stOld, stNew)

	_, smExp := y.splitMetaCache["exp-0"]
	_, smOld := y.splitMetaCache["k-000"]
	_, smNew := y.splitMetaCache["k-179"]
	check("splitMetaCache", len(y.splitMetaCache), smExp, smOld, smNew)

	_, plExp := y.projListCache["exp-0"]
	_, plOld := y.projListCache["k-000"]
	_, plNew := y.projListCache["k-179"]
	check("projListCache", len(y.projListCache), plExp, plOld, plNew)

	_, fcExp := y.fieldConfigCache["exp-0"]
	_, fcOld := y.fieldConfigCache["k-000"]
	_, fcNew := y.fieldConfigCache["k-179"]
	check("fieldConfigCache", len(y.fieldConfigCache), fcExp, fcOld, fcNew)

	_, fpExp := y.fetchProjCache["exp-0"]
	_, fpOld := y.fetchProjCache["k-000"]
	_, fpNew := y.fetchProjCache["k-179"]
	check("fetchProjCache", len(y.fetchProjCache), fpExp, fpOld, fpNew)
}
