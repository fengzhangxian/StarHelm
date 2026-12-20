//go:build windows

package desktop

import (
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestCheckDesktopPrivilegeNoticeCacheAndInvalidate(t *testing.T) {
	invalidatePrivilegeNoticeCache()
	t.Cleanup(func() {
		relaunchDidNotElevate.Store(false)
		invalidatePrivilegeNoticeCache()
	})

	// Seed a synthetic cached notice to verify deep-copy isolation and invalidation.
	privilegeNoticeCache.Store(&privilegeNoticeCacheEntry{
		checkedAt: time.Now(),
		notice: &domain.DesktopPrivilegeNotice{
			Code:        "uipi_lower_than_desktop",
			Title:       "权限不一致",
			CanRelaunch: true,
		},
	})

	n1 := CheckDesktopPrivilegeNotice()
	if n1 == nil || n1.Code != "uipi_lower_than_desktop" {
		t.Fatalf("expected cached notice, got %+v", n1)
	}
	// Mutating returned pointer must NOT corrupt cached entry.
	n1.Code = "mutated"
	n2 := CheckDesktopPrivilegeNotice()
	if n2 == nil || n2.Code != "uipi_lower_than_desktop" {
		t.Fatalf("expected deep-copied notice unaffected by caller mutation, got %+v", n2)
	}

	// MarkRelaunchDidNotElevate must immediately invalidate the cache.
	MarkRelaunchDidNotElevate()
	if privilegeNoticeCache.Load() != nil {
		t.Fatalf("expected MarkRelaunchDidNotElevate to invalidate privilegeNoticeCache immediately")
	}

	// Subsequent call recomputes and populates cache cleanly.
	_ = CheckDesktopPrivilegeNotice()
	if privilegeNoticeCache.Load() == nil {
		t.Fatalf("expected CheckDesktopPrivilegeNotice to repopulate cache")
	}
}

func BenchmarkCheckDesktopPrivilegeNoticeCached(b *testing.B) {
	// Warm the cache once so benchmark measures steady-state Snapshot() cache-hit cost.
	_ = CheckDesktopPrivilegeNotice()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = CheckDesktopPrivilegeNotice()
	}
}
