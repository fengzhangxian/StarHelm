package relay

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"starhelm/internal/domain"
)

func TestClientIPRightToLeftAndSpoofRejection(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		xff        []string
		xRealIP    string
		want       string
	}{
		{
			name:       "public peer ignores XFF and X-Real-IP",
			remoteAddr: "203.0.113.5:5555",
			xff:        []string{"1.2.3.4"},
			xRealIP:    "5.6.7.8",
			want:       "203.0.113.5",
		},
		{
			name:       "right-to-left skips private and loopback proxies ignoring attacker leftmost spoof",
			remoteAddr: "127.0.0.1:44321",
			xff:        []string{"1.1.1.1, 198.51.100.9, 10.0.0.2, 127.0.0.1"},
			want:       "198.51.100.9",
		},
		{
			name:       "right-to-left picks real public client over spoofed leftmost IP",
			remoteAddr: "10.0.0.1:8080",
			xff:        []string{"8.8.8.8, 203.0.113.7"},
			want:       "203.0.113.7",
		},
		{
			name:       "multiple X-Forwarded-For headers parsed right-to-left",
			remoteAddr: "127.0.0.1:8080",
			xff:        []string{"1.1.1.1", "203.0.113.8"},
			want:       "203.0.113.8",
		},
		{
			name:       "malformed spoofed XFF falls back to validated X-Real-IP",
			remoteAddr: "127.0.0.1:8080",
			xff:        []string{"not-an-ip-spoof"},
			xRealIP:    "198.51.100.42",
			want:       "198.51.100.42",
		},
		{
			name:       "malformed XFF and malformed X-Real-IP fall back to direct peer host",
			remoteAddr: "127.0.0.1:8080",
			xff:        []string{"spoofed-garbage"},
			xRealIP:    "also-garbage",
			want:       "127.0.0.1",
		},
		{
			name:       "all-private XFF uses rightmost private hop when no X-Real-IP",
			remoteAddr: "127.0.0.1:8080",
			xff:        []string{"10.0.0.99, 10.0.0.2"},
			want:       "10.0.0.2",
		},
		{
			name:       "all-private XFF with X-Real-IP prefers validated X-Real-IP",
			remoteAddr: "127.0.0.1:8080",
			xff:        []string{"10.0.0.99, 10.0.0.2"},
			xRealIP:    "198.51.100.77",
			want:       "198.51.100.77",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, "http://relay/healthz", nil)
			req.RemoteAddr = tc.remoteAddr
			for _, v := range tc.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			if tc.xRealIP != "" {
				req.Header.Set("X-Real-IP", tc.xRealIP)
			}
			if got := clientIP(req); got != tc.want {
				t.Fatalf("clientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRateLimiterHardCapAndEviction(t *testing.T) {
	rl := newRateLimiter(10, time.Minute)
	if rl.maxBuckets != 65536 {
		t.Fatalf("default maxBuckets = %d, want 65536", rl.maxBuckets)
	}

	// Verify hard cap at 65536 keys under active flood (all within same window).
	baseMs := int64(1_700_000_000_000)
	for i := 0; i < 66000; i++ {
		key := fmt.Sprintf("ip-%06d", i)
		rl.Record(key, baseMs+int64(i))
		if len(rl.buckets) > rateLimiterMaxBuckets {
			t.Fatalf("rateLimiter exceeded hard cap %d at insert %d: len=%d", rateLimiterMaxBuckets, i, len(rl.buckets))
		}
	}
	if _, ok := rl.buckets["ip-065999"]; !ok {
		t.Fatalf("expected newest inserted key to be preserved after eviction")
	}
	if _, ok := rl.buckets["ip-000000"]; ok {
		t.Fatalf("expected oldest key to be evicted when cap exceeded")
	}

	// Verify immediate sweep of expired entries when cap is exceeded even inside normal sweep interval.
	small := &rateLimiter{
		limit:      5,
		window:     time.Second,
		maxBuckets: 8,
		buckets:    make(map[string][]int64),
	}
	for i := 0; i < 8; i++ {
		small.Allow(fmt.Sprintf("old-%d", i), 1000)
	}
	small.lastSweepMs = 5000 // pretend a sweep just ran
	// At t=5500 (window=1000ms), all old-* keys are expired, and adding 9th key exceeds maxBuckets=8.
	if !small.Allow("fresh", 5500) {
		t.Fatalf("expected Allow(fresh) = true")
	}
	if len(small.buckets) != 1 {
		t.Fatalf("expected forced expired sweep leaving only 'fresh', got len=%d", len(small.buckets))
	}
}

func TestTryLoadSpaceIndexLockedVerifiesWALDeleteAbsenceOnDisk(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("wal-del", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("initSpace: %d %s", resp.StatusCode, raw)
	}

	keyKeep := fmt.Sprintf("hosts/%s/ops/keep.enc", desk.hostID)
	keyGhost := fmt.Sprintf("hosts/%s/ops/ghost.enc", desk.hostID)
	for _, k := range []string{keyKeep, keyGhost} {
		resp, raw = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+k, []byte("payload-"+k), nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", k, resp.StatusCode, raw)
		}
	}

	// 1. Real DELETE writes "-" WAL and removes keyKeep on disk -> reopen loads cleanly via index+WAL (0 full walks).
	resp, raw = env.signedReq(desk, http.MethodDelete, "/v1/sync/spaces/"+spaceID+"/objects/"+keyKeep, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE %s: %d %s", keyKeep, resp.StatusCode, raw)
	}
	env.srv.syncStore.closeWALFilesWithoutCompaction()

	reopened1, err := newSyncStore(env.dir, env.nowFunc, time.Minute)
	if err != nil {
		t.Fatalf("reopen 1: %v", err)
	}
	entry1 := reopened1.getSpace(spaceID)
	objs1, _, _, _, _, err := reopened1.listSpaceObjects(entry1, "hosts/", "", "", env.nowFunc())
	if err != nil {
		t.Fatalf("listSpaceObjects 1: %v", err)
	}
	if reopened1.diskFullWalkCount.Load() != 0 {
		t.Fatalf("expected clean WAL delete load with 0 full walks, got %d", reopened1.diskFullWalkCount.Load())
	}
	if len(objs1) != 1 || objs1[0].Key != keyGhost {
		t.Fatalf("expected only %s remaining, got %+v", keyGhost, objs1)
	}
	_ = reopened1.Close()

	// 2. Simulate SIGKILL between pre-remove "-" WAL append and os.Remove for keyGhost (file STILL exists on disk!).
	walPath := env.srv.syncStore.spaceIndexWALPath(spaceID)
	f, err := os.OpenFile(walPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open wal: %v", err)
	}
	delEntry, _ := json.Marshal(syncIndexWALEntry{Op: "-", Key: keyGhost})
	_, _ = f.Write(append(delEntry, '\n'))
	_ = f.Close()

	reopened2, err := newSyncStore(env.dir, env.nowFunc, time.Minute)
	if err != nil {
		t.Fatalf("reopen 2: %v", err)
	}
	defer reopened2.Close()

	entry2 := reopened2.getSpace(spaceID)
	objs2, _, _, _, _, err := reopened2.listSpaceObjects(entry2, "hosts/", "", "", env.nowFunc())
	if err != nil {
		t.Fatalf("listSpaceObjects 2: %v", err)
	}
	if reopened2.diskFullWalkCount.Load() != 1 {
		t.Fatalf("expected full disk walk when WAL-deleted file still exists on disk, got diskFullWalkCount=%d", reopened2.diskFullWalkCount.Load())
	}
	if len(objs2) != 1 || objs2[0].Key != keyGhost {
		t.Fatalf("expected %s recovered from disk after full walk, got %+v", keyGhost, objs2)
	}
}

func TestAdminAuditWALReplayDeduplicatesByID(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	st, err := newAdminAuthStore(dir, "admin", "StrongPass!123", func() time.Time { return now })
	if err != nil {
		t.Fatalf("newAdminAuthStore: %v", err)
	}
	st.AppendAudit("admin", RoleSuperAdmin, "user.create", "u1", "127.0.0.1", "ok", "first")
	st.AppendAudit("admin", RoleSuperAdmin, "user.update", "u1", "127.0.0.1", "ok", "second")

	// Read WAL bytes before Close(), then Close() compacts audit.json and removes audit.wal.
	walBytes, err := os.ReadFile(st.auditWALPath())
	if err != nil || len(walBytes) == 0 {
		t.Fatalf("read audit.wal: len=%d err=%v", len(walBytes), err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("st.Close: %v", err)
	}

	// Simulate SIGKILL right after audit.json was written but BEFORE audit.wal was removed,
	// plus one extra unique entry in audit.wal.
	extraLine, _ := json.Marshal(AdminAuditEntry{
		ID:        "aud_extra_unique",
		Timestamp: now.Format(time.RFC3339),
		Actor:     "admin",
		ActorRole: RoleSuperAdmin,
		Action:    "role.update",
		Target:    "r1",
		Result:    "ok",
	})
	combinedWAL := append(append([]byte(nil), walBytes...), append(extraLine, '\n')...)
	if err := os.WriteFile(st.auditWALPath(), combinedWAL, 0o600); err != nil {
		t.Fatalf("restore audit.wal: %v", err)
	}

	reopened, err := newAdminAuthStore(dir, "admin", "StrongPass!123", func() time.Time { return now })
	if err != nil {
		t.Fatalf("reopen adminAuthStore: %v", err)
	}
	defer reopened.Close()

	if got := reopened.AuditCount(); got != 3 {
		t.Fatalf("expected 3 deduplicated audit entries (2 existing + 1 unique WAL), got %d", got)
	}
	entries := reopened.ListAudit("", "", "", 10)
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if seen[e.ID] {
			t.Fatalf("duplicate audit entry ID %q after WAL replay", e.ID)
		}
		seen[e.ID] = true
	}
	if !seen["aud_extra_unique"] {
		t.Fatalf("expected unique WAL entry aud_extra_unique replayed")
	}
}

func TestServerCloseClosesActiveYamuxSessionsAndUnregisterHostRaceFree(t *testing.T) {
	srv, err := NewServer(ServerConfig{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	c1, s1 := net.Pipe()
	defer c1.Close()
	defer s1.Close()
	yClient, err := yamux.Client(c1, yamux.DefaultConfig())
	if err != nil {
		t.Fatalf("yamux.Client: %v", err)
	}
	defer yClient.Close()
	yServer, err := yamux.Server(s1, yamux.DefaultConfig())
	if err != nil {
		t.Fatalf("yamux.Server: %v", err)
	}

	pub, _, _ := ed25519.GenerateKey(nil)
	hs1 := srv.newHostSession("host-close-1", pub, "Desktop-1", yServer)
	srv.registerHost(hs1)
	if srv.HostsOnline() != 1 {
		t.Fatalf("HostsOnline() = %d, want 1", srv.HostsOnline())
	}

	// Verify Server.Close() snapshots & clears s.hosts and closes active yamux sessions.
	if err := srv.Close(); err != nil {
		t.Fatalf("srv.Close(): %v", err)
	}
	if srv.HostsOnline() != 0 {
		t.Fatalf("HostsOnline() after Close() = %d, want 0", srv.HostsOnline())
	}
	if !yServer.IsClosed() {
		t.Fatalf("expected active host yamux session closed by Server.Close()")
	}

	// Verify unregisterHost reads hostName via snapshotState without racing concurrent hostName updates.
	c2, s2 := net.Pipe()
	defer c2.Close()
	defer s2.Close()
	yClient2, _ := yamux.Client(c2, yamux.DefaultConfig())
	defer yClient2.Close()
	yServer2, _ := yamux.Server(s2, yamux.DefaultConfig())
	hs2 := srv.newHostSession("host-race-2", pub, "Desktop-2", yServer2)
	srv.registerHost(hs2)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			hs2.mu.Lock()
			hs2.hostName = fmt.Sprintf("Desktop-2-v%d", i)
			hs2.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		srv.unregisterHost(hs2)
	}()
	wg.Wait()
}
