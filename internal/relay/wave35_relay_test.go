package relay

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave35SweepExpiredLeasesBeforeLazyIndexLoadNoGhost(t *testing.T) {
	env := newSyncTestEnv(t, "adm-w35-ghost", time.Hour)
	inv := env.createInvite("w35-ghost-lease", 24, 0)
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

	opPath := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/0001.enc", spaceID, desk.hostID)
	resp, raw = env.signedReq(desk, http.MethodPut, opPath, []byte("op-payload-w35"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT op failed: %d %s", resp.StatusCode, raw)
	}

	leaseKey := "leases/worker-1.json"
	leasePath := fmt.Sprintf("/v1/sync/spaces/%s/objects/%s", spaceID, leaseKey)
	leaseBody := []byte(`{"holder":"desk-1","epoch":1}`)
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, leaseBody, map[string]string{
		"X-Lease-TTL-Sec": "15",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT lease failed: %d %s", resp.StatusCode, raw)
	}

	// Cleanly shut down server #1 so _index.json (including the lease) and space metadata
	// (including LeaseExpiries) are flushed to disk before restarting.
	env.ts.Close()
	if err := env.srv.Close(); err != nil {
		t.Fatalf("srv1.Close: %v", err)
	}

	indexPath := filepath.Join(env.dir, "spaces", spaceID, syncSpaceIndexFilename)
	if _, err := os.Stat(indexPath); err != nil {
		t.Fatalf("expected %s on disk before reload: %v", syncSpaceIndexFilename, err)
	}

	// Construct fresh server #2 on the same SyncDataDir (objectsLoaded == false).
	srv2, err := NewServer(ServerConfig{
		SyncDataDir:        env.dir,
		AdminToken:         "adm-w35-ghost",
		LeaseSweepInterval: time.Hour,
		NowFunc:            env.nowFunc,
	})
	if err != nil {
		t.Fatalf("NewServer #2: %v", err)
	}
	defer srv2.Close()
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	env2 := &syncTestEnv{
		t:          t,
		dir:        env.dir,
		srv:        srv2,
		ts:         ts2,
		adminToken: "adm-w35-ghost",
		now:        env.nowFunc(),
	}

	entry2 := srv2.syncStore.getSpace(spaceID)
	if entry2 == nil {
		t.Fatalf("expected space %s loaded into srv2", spaceID)
	}
	entry2.mu.RLock()
	loadedBeforeSweep := entry2.objectsLoaded
	_, hasExpiryBefore := entry2.meta.LeaseExpiries[leaseKey]
	entry2.mu.RUnlock()
	if loadedBeforeSweep {
		t.Fatalf("expected objectsLoaded == false on fresh syncStore before lazy load")
	}
	if !hasExpiryBefore {
		t.Fatalf("expected persisted LeaseExpiries[%q] on fresh syncStore", leaseKey)
	}

	// Advance clock past lease TTL and sweep BEFORE any lazy index load occurs.
	env.advance(30 * time.Second)
	env2.clockMu.Lock()
	env2.now = env.nowFunc()
	env2.clockMu.Unlock()

	if removed := srv2.syncStore.SweepExpiredLeases(); removed != 1 {
		t.Fatalf("expected SweepExpiredLeases() to remove 1 lease, got %d", removed)
	}

	// Verify unloaded space did NOT retain an open WAL file descriptor.
	entry2.mu.RLock()
	walFileOpen := entry2.walFile != nil
	stillLoaded := entry2.objectsLoaded
	entry2.mu.RUnlock()
	if walFileOpen {
		t.Fatalf("expected unloaded space to close WAL FD after sweep")
	}
	if stillLoaded {
		t.Fatalf("expected space to remain unloaded after sweep")
	}

	// Now execute GET /objects (triggers lazy tryLoadSpaceIndexLocked with _index.json + _index.wal).
	resp, raw = env2.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /objects after sweep failed: %d %s", resp.StatusCode, raw)
	}
	var listRes SyncObjectsListResponse
	if err := json.Unmarshal(raw, &listRes); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}

	// Verify zero ghost lease in listing and exact disk size match.
	var expectedDiskBytes int64
	for _, obj := range listRes.Objects {
		if obj.Key == leaseKey || strings.HasPrefix(obj.Key, "leases/") {
			t.Fatalf("ghost lease %q appeared in GET /objects after pre-load sweep", obj.Key)
		}
		fullPath := filepath.Join(env.dir, "spaces", spaceID, filepath.FromSlash(obj.Key))
		fi, statErr := os.Stat(fullPath)
		if statErr != nil {
			t.Fatalf("listed object %q missing on disk: %v", obj.Key, statErr)
		}
		expectedDiskBytes += fi.Size()
	}
	if listRes.UsedBytes != expectedDiskBytes {
		t.Fatalf("usedBytes drift: got %d, disk bytes=%d", listRes.UsedBytes, expectedDiskBytes)
	}

	// Confirm manifest fast path was still used and activeLeaseCount/Bytes are 0.
	if hits := srv2.syncStore.indexManifestHits.Load(); hits != 1 {
		t.Fatalf("expected 1 manifest hit on lazy load, got %d", hits)
	}
	entry2.mu.RLock()
	activeLeases := entry2.activeLeaseCount
	activeLeaseBytes := entry2.activeLeaseBytes
	entry2.mu.RUnlock()
	if activeLeases != 0 || activeLeaseBytes != 0 {
		t.Fatalf("expected activeLeaseCount=0 activeLeaseBytes=0, got %d / %d", activeLeases, activeLeaseBytes)
	}

	// Re-acquiring the same lease key with If-None-Match: * must succeed with 200 OK (no 412 ghost conflict).
	resp, raw = env2.signedReq(desk, http.MethodPut, leasePath, []byte(`{"holder":"desk-2","epoch":2}`), map[string]string{
		"If-None-Match":   "*",
		"X-Lease-TTL-Sec": "60",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on PUT %s with If-None-Match: *, got %d %s", leaseKey, resp.StatusCode, raw)
	}
}

func TestWave35SweepExpiredLeasesPreservesEntryOnRemoveError(t *testing.T) {
	env := newSyncTestEnv(t, "adm-w35-rmerr", time.Hour)
	inv := env.createInvite("w35-rmerr", 24, 0)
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

	leaseKey := "leases/blocked.json"
	leasePath := fmt.Sprintf("/v1/sync/spaces/%s/objects/%s", spaceID, leaseKey)
	resp, raw = env.signedReq(desk, http.MethodPut, leasePath, []byte(`{"holder":"desk"}`), map[string]string{
		"X-Lease-TTL-Sec": "10",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT lease failed: %d %s", resp.StatusCode, raw)
	}

	// Replace the lease file with a non-empty directory so os.Remove(full) fails with a
	// non-ErrNotExist error deterministically on both Windows and Unix.
	fullLeasePath := filepath.Join(env.dir, "spaces", spaceID, filepath.FromSlash(leaseKey))
	if err := os.Remove(fullLeasePath); err != nil {
		t.Fatalf("remove original lease file: %v", err)
	}
	if err := os.MkdirAll(fullLeasePath, 0o700); err != nil {
		t.Fatalf("mkdir blocker dir: %v", err)
	}
	blockerChild := filepath.Join(fullLeasePath, "lock-child")
	if err := os.WriteFile(blockerChild, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker child: %v", err)
	}

	entry := env.srv.syncStore.getSpace(spaceID)
	entry.mu.RLock()
	origUsedBytes := entry.usedBytes
	origLeaseCount := entry.activeLeaseCount
	origExpiry := entry.meta.LeaseExpiries[leaseKey]
	entry.mu.RUnlock()

	env.advance(30 * time.Second)

	// Part 1: Loaded space — os.Remove fails, so entry, LeaseExpiries, usedBytes, and activeLeaseCount must be preserved.
	if removed := env.srv.syncStore.SweepExpiredLeases(); removed != 0 {
		t.Fatalf("expected 0 removed when os.Remove fails, got %d", removed)
	}

	entry.mu.RLock()
	gotExpiry, hasExpiry := entry.meta.LeaseExpiries[leaseKey]
	_, hasObj := entry.objects[leaseKey]
	gotUsedBytes := entry.usedBytes
	gotLeaseCount := entry.activeLeaseCount
	entry.mu.RUnlock()

	if !hasExpiry || gotExpiry != origExpiry {
		t.Fatalf("expected LeaseExpiries[%q] preserved (%d), got present=%v val=%d", leaseKey, origExpiry, hasExpiry, gotExpiry)
	}
	if !hasObj {
		t.Fatalf("expected in-memory objects[%q] preserved on remove error", leaseKey)
	}
	if gotUsedBytes != origUsedBytes || gotLeaseCount != origLeaseCount {
		t.Fatalf("expected usedBytes=%d activeLeaseCount=%d preserved, got %d / %d", origUsedBytes, origLeaseCount, gotUsedBytes, gotLeaseCount)
	}
	if _, err := os.Stat(env.srv.syncStore.spaceIndexWALPath(spaceID)); !os.IsNotExist(err) {
		t.Fatalf("expected WAL compacted away after pre-logged remove failure, stat err=%v", err)
	}

	// Ensure GET /objects does not livelock in acquireSpaceRLockReady while remove keeps failing.
	resp, raw = env.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects", nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /objects while lease remove blocked failed: %d %s", resp.StatusCode, raw)
	}

	// Part 2: Clear the blocker (replace with a normal file) and verify next sweep succeeds cleanly.
	if err := os.RemoveAll(fullLeasePath); err != nil {
		t.Fatalf("remove blocker dir: %v", err)
	}
	if err := os.WriteFile(fullLeasePath, []byte(`{"holder":"desk"}`), 0o600); err != nil {
		t.Fatalf("restore lease file: %v", err)
	}
	if removed := env.srv.syncStore.SweepExpiredLeases(); removed != 1 {
		t.Fatalf("expected retry SweepExpiredLeases() to remove 1 lease, got %d", removed)
	}

	entry.mu.RLock()
	_, hasExpiryAfter := entry.meta.LeaseExpiries[leaseKey]
	_, hasObjAfter := entry.objects[leaseKey]
	leaseCountAfter := entry.activeLeaseCount
	entry.mu.RUnlock()
	if hasExpiryAfter || hasObjAfter || leaseCountAfter != 0 {
		t.Fatalf("expected lease fully cleaned on retry, hasExpiry=%v hasObj=%v activeLeaseCount=%d",
			hasExpiryAfter, hasObjAfter, leaseCountAfter)
	}
	if _, err := os.Stat(fullLeasePath); !os.IsNotExist(err) {
		t.Fatalf("expected lease file removed on retry, stat err=%v", err)
	}
}

func TestWave35UpdateSpaceAdminQuotaChangeInvalidatesETag(t *testing.T) {
	env := newSyncTestEnv(t, "adm-w35-quota", time.Hour)
	inv := env.createInvite("w35-quota-etag", 24, 0)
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

	opPath := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/0001.enc", spaceID, desk.hostID)
	resp, raw = env.signedReq(desk, http.MethodPut, opPath, []byte("quota-etag-payload"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT op failed: %d %s", resp.StatusCode, raw)
	}

	unfilteredPath := "/v1/sync/spaces/" + spaceID + "/objects"
	hostsPrefixPath := "/v1/sync/spaces/" + spaceID + "/objects?prefix=hosts/"
	hostOpsPrefixPath := fmt.Sprintf("/v1/sync/spaces/%s/objects?prefix=hosts/%s/ops/", spaceID, desk.hostID)

	type listProbe struct {
		name string
		path string
		etag string
	}
	probes := []listProbe{
		{name: "unfiltered", path: unfilteredPath},
		{name: "prefix=hosts/", path: hostsPrefixPath},
		{name: "prefix=hosts/<id>/ops/", path: hostOpsPrefixPath},
	}

	var initialQuota int64
	for i := range probes {
		resp, raw = env.signedReq(desk, http.MethodGet, probes[i].path, nil, nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("initial GET %s failed: %d %s", probes[i].name, resp.StatusCode, raw)
		}
		etag := resp.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("initial GET %s missing ETag", probes[i].name)
		}
		var listRes SyncObjectsListResponse
		if err := json.Unmarshal(raw, &listRes); err != nil {
			t.Fatalf("unmarshal initial %s: %v", probes[i].name, err)
		}
		if i == 0 {
			initialQuota = listRes.QuotaBytes
		}
		probes[i].etag = etag

		// Baseline sanity check: before quota change, matching If-None-Match yields 304.
		resp304, _ := env.signedReq(desk, http.MethodGet, probes[i].path, nil, map[string]string{
			"If-None-Match": etag,
		}, nil, "")
		if resp304.StatusCode != http.StatusNotModified {
			t.Fatalf("expected 304 before quota change for %s, got %d", probes[i].name, resp304.StatusCode)
		}
	}

	newQuota := initialQuota + 64*1024*1024
	summary, err := env.srv.syncStore.UpdateSpaceAdmin(spaceID, nil, &newQuota, nil)
	if err != nil {
		t.Fatalf("UpdateSpaceAdmin(quota) failed: %v", err)
	}
	if summary.QuotaBytes != newQuota {
		t.Fatalf("expected summary.QuotaBytes=%d, got %d", newQuota, summary.QuotaBytes)
	}

	for _, p := range probes {
		resp, raw = env.signedReq(desk, http.MethodGet, p.path, nil, map[string]string{
			"If-None-Match": p.etag,
		}, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 OK after quota change for %s with old ETag %s, got %d %s", p.name, p.etag, resp.StatusCode, raw)
		}
		newETag := resp.Header.Get("ETag")
		if newETag == "" || newETag == p.etag {
			t.Fatalf("expected distinct ETag after quota change for %s, old=%q new=%q", p.name, p.etag, newETag)
		}
		var listRes SyncObjectsListResponse
		if err := json.Unmarshal(raw, &listRes); err != nil {
			t.Fatalf("unmarshal updated %s: %v", p.name, err)
		}
		if listRes.QuotaBytes != newQuota {
			t.Fatalf("expected updated quotaBytes=%d for %s, got %d", newQuota, p.name, listRes.QuotaBytes)
		}

		// Re-sending with the new ETag must now return 304 Not Modified.
		resp304, _ := env.signedReq(desk, http.MethodGet, p.path, nil, map[string]string{
			"If-None-Match": newETag,
		}, nil, "")
		if resp304.StatusCode != http.StatusNotModified {
			t.Fatalf("expected 304 with fresh ETag %s for %s, got %d", newETag, p.name, resp304.StatusCode)
		}
	}
}
