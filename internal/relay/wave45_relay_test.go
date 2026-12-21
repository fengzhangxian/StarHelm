package relay

import (
	"fmt"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave45IsBlockedWebhookIP(t *testing.T) {
	tests := []struct {
		name    string
		ip      string
		blocked bool
	}{
		// Blocked: 0.0.0.0/8 ("this network", 0.0.0.1 routes to loopback on Linux)
		{name: "this_network_0_0_0_1", ip: "0.0.0.1", blocked: true},
		{name: "this_network_0_0_0_0", ip: "0.0.0.0", blocked: true},
		{name: "v4_mapped_0_0_0_1", ip: "::ffff:0.0.0.1", blocked: true},
		// Blocked: NAT64 prefixes (RFC 6052 & RFC 8215)
		{name: "nat64_well_known_loopback", ip: "64:ff9b::7f00:1", blocked: true},
		{name: "nat64_well_known_zoned", ip: "64:ff9b::7f00:1%eth0", blocked: true},
		{name: "nat64_local_use", ip: "64:ff9b:1::1", blocked: true},
		// Blocked: IETF protocol assignments, benchmarking / fake-IP, reserved / broadcast
		{name: "ietf_protocol_192_0_0_1", ip: "192.0.0.1", blocked: true},
		{name: "benchmark_198_18_0_1", ip: "198.18.0.1", blocked: true},
		{name: "benchmark_198_19_255_254", ip: "198.19.255.254", blocked: true},
		{name: "reserved_240_0_0_1", ip: "240.0.0.1", blocked: true},
		{name: "broadcast_255_255_255_255", ip: "255.255.255.255", blocked: true},
		// Existing blocked ranges
		{name: "cgnat_100_64_0_1", ip: "100.64.0.1", blocked: true},
		{name: "loopback_v4", ip: "127.0.0.1", blocked: true},
		{name: "loopback_v6", ip: "::1", blocked: true},
		// Allowed public IPs
		{name: "cloudflare_v4", ip: "1.1.1.1", blocked: false},
		{name: "google_v4", ip: "8.8.8.8", blocked: false},
		{name: "cloudflare_v6", ip: "2606:4700:4700::1111", blocked: false},
		{name: "v4_mapped_public", ip: "::ffff:1.1.1.1", blocked: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			addr, err := netip.ParseAddr(tc.ip)
			if err != nil {
				t.Fatalf("ParseAddr(%q): %v", tc.ip, err)
			}
			if got := isBlockedWebhookIP(addr); got != tc.blocked {
				t.Fatalf("isBlockedWebhookIP(%q) = %v, want %v", tc.ip, got, tc.blocked)
			}
		})
	}

	if !isBlockedWebhookIP(netip.Addr{}) {
		t.Fatalf("expected invalid netip.Addr{} to be blocked")
	}
}

func TestWave45LeaseTTLClampPreventsInt64OverflowAndSweeps(t *testing.T) {
	env := newSyncTestEnv(t, "adm-w45-ttl", time.Hour)
	inv := env.createInvite("w45-ttl-clamp", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}

	nowMs := env.nowFunc().UTC().UnixMilli()
	maxExpectedExpMs := nowMs + MaxLeaseTTLSec*1000

	cases := []struct {
		key string
		ttl string
	}{
		{key: "leases/maxint64.json", ttl: "9223372036854775807"},
		{key: "leases/huge.json", ttl: "999999999"},
		{key: "leases/overflow-parse.json", ttl: "99999999999999999999"},
	}

	for _, tc := range cases {
		leasePath := fmt.Sprintf("/v1/sync/spaces/%s/objects/%s", spaceID, tc.key)
		resp, raw = env.signedReq(desk, http.MethodPut, leasePath, []byte(`{"holder":"desk"}`), map[string]string{
			"X-Lease-TTL-Sec": tc.ttl,
		}, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %s (ttl=%s) failed: %d %s", tc.key, tc.ttl, resp.StatusCode, raw)
		}
	}

	entry := env.srv.syncStore.getSpace(spaceID)
	entry.mu.RLock()
	for _, tc := range cases {
		expMs, ok := entry.meta.LeaseExpiries[tc.key]
		if !ok {
			entry.mu.RUnlock()
			t.Fatalf("expected LeaseExpiries[%q] to be recorded", tc.key)
		}
		if expMs <= 0 {
			entry.mu.RUnlock()
			t.Fatalf("expected positive LeaseExpiries[%q], got %d (int64 overflow)", tc.key, expMs)
		}
		if expMs > maxExpectedExpMs {
			entry.mu.RUnlock()
			t.Fatalf("expected LeaseExpiries[%q] <= %d, got %d", tc.key, maxExpectedExpMs, expMs)
		}
	}
	entry.mu.RUnlock()

	// Not expired yet before MaxLeaseTTLSec elapses.
	env.advance(time.Duration(MaxLeaseTTLSec-10) * time.Second)
	if removed := env.srv.syncStore.SweepExpiredLeases(); removed != 0 {
		t.Fatalf("expected 0 leases swept before MaxLeaseTTLSec, got %d", removed)
	}

	// Advances past MaxLeaseTTLSec: all clamped leases must sweep cleanly.
	env.advance(15 * time.Second)
	if removed := env.srv.syncStore.SweepExpiredLeases(); removed != len(cases) {
		t.Fatalf("expected %d leases swept after MaxLeaseTTLSec, got %d", len(cases), removed)
	}

	entry.mu.RLock()
	for _, tc := range cases {
		if _, hasExp := entry.meta.LeaseExpiries[tc.key]; hasExp {
			entry.mu.RUnlock()
			t.Fatalf("expected LeaseExpiries[%q] deleted after sweep", tc.key)
		}
		if _, hasObj := entry.objects[tc.key]; hasObj {
			entry.mu.RUnlock()
			t.Fatalf("expected objects[%q] deleted after sweep", tc.key)
		}
	}
	entry.mu.RUnlock()
}

func TestWave45SweepCorruptedNonPositiveLeaseExpiry(t *testing.T) {
	env := newSyncTestEnv(t, "adm-w45-corrupt", time.Hour)
	inv := env.createInvite("w45-corrupt-lease", 24, 0)
	root := newTestIdentity(t)
	desk := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}

	negKey := "leases/corrupt-neg.json"
	zeroKey := "leases/corrupt-zero.json"
	permKey := "leases/no-ttl.json"

	for _, k := range []string{negKey, zeroKey} {
		p := fmt.Sprintf("/v1/sync/spaces/%s/objects/%s", spaceID, k)
		resp, raw = env.signedReq(desk, http.MethodPut, p, []byte(`{"holder":"desk"}`), map[string]string{
			"X-Lease-TTL-Sec": "60",
		}, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %s failed: %d %s", k, resp.StatusCode, raw)
		}
	}
	// Permanent lease (no X-Lease-TTL-Sec, absent from LeaseExpiries) must NOT be swept.
	resp, raw = env.signedReq(desk, http.MethodPut, fmt.Sprintf("/v1/sync/spaces/%s/objects/%s", spaceID, permKey), []byte(`{"holder":"perm"}`), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT %s failed: %d %s", permKey, resp.StatusCode, raw)
	}

	entry := env.srv.syncStore.getSpace(spaceID)
	entry.mu.Lock()
	entry.meta.LeaseExpiries[negKey] = -9223372036854775000
	entry.meta.LeaseExpiries[zeroKey] = 0
	hasExp := hasExpiredLeasesRLocked(entry, env.nowFunc().UTC().UnixMilli())
	entry.mu.Unlock()

	if !hasExp {
		t.Fatalf("expected hasExpiredLeasesRLocked to treat expMs <= 0 as expired")
	}

	if removed := env.srv.syncStore.SweepExpiredLeases(); removed != 2 {
		t.Fatalf("expected 2 corrupted leases swept, got %d", removed)
	}

	entry.mu.RLock()
	_, negInExp := entry.meta.LeaseExpiries[negKey]
	_, zeroInExp := entry.meta.LeaseExpiries[zeroKey]
	_, negInObj := entry.objects[negKey]
	_, zeroInObj := entry.objects[zeroKey]
	_, permInObj := entry.objects[permKey]
	entry.mu.RUnlock()

	if negInExp || zeroInExp || negInObj || zeroInObj {
		t.Fatalf("expected corrupted leases swept cleanly: negInExp=%v zeroInExp=%v negInObj=%v zeroInObj=%v",
			negInExp, zeroInExp, negInObj, zeroInObj)
	}
	if !permInObj {
		t.Fatalf("expected lease without TTL entry (%s) to remain intact", permKey)
	}
}
