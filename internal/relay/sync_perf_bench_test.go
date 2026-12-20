package relay

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func TestIndexWALCrashRecovery(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("wal-crash-test", 24, 0)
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

	// Reject direct client access to reserved _index.wal key with 400.
	resp, raw = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+syncSpaceIndexWALFilename, []byte("evil"), nil, nil, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT %s expected 400, got %d %s", syncSpaceIndexWALFilename, resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(desk, http.MethodGet, "/v1/sync/spaces/"+spaceID+"/objects/"+syncSpaceIndexWALFilename, nil, nil, nil, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET %s expected 400, got %d %s", syncSpaceIndexWALFilename, resp.StatusCode, raw)
	}

	// PUT 5 objects, overwrite one, and DELETE one — all below the 256 WAL compaction threshold.
	expectedPayloads := make(map[string][]byte)
	for i := 0; i < 5; i++ {
		key := fmt.Sprintf("hosts/%s/ops/%04d.enc", desk.hostID, i)
		payload := []byte(fmt.Sprintf("wal-op-payload-%d", i))
		resp, raw = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+key, payload, nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %s failed: %d %s", key, resp.StatusCode, raw)
		}
		expectedPayloads[key] = payload
	}
	// Overwrite op 0002.enc with larger body.
	overwriteKey := fmt.Sprintf("hosts/%s/ops/0002.enc", desk.hostID)
	overwriteBody := []byte("wal-op-payload-0002-overwritten-v2-longer")
	resp, raw = env.signedReq(desk, http.MethodPut, "/v1/sync/spaces/"+spaceID+"/objects/"+overwriteKey, overwriteBody, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overwrite PUT failed: %d %s", resp.StatusCode, raw)
	}
	expectedPayloads[overwriteKey] = overwriteBody

	// Delete op 0004.enc.
	deleteKey := fmt.Sprintf("hosts/%s/ops/0004.enc", desk.hostID)
	resp, raw = env.signedReq(desk, http.MethodDelete, "/v1/sync/spaces/"+spaceID+"/objects/"+deleteKey, nil, nil, nil, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE %s failed: %d %s", deleteKey, resp.StatusCode, raw)
	}
	delete(expectedPayloads, deleteKey)

	// Verify _index.wal exists and _index.json has NOT been compacted yet (still only group.json).
	spaceDir := filepath.Join(env.dir, "spaces", spaceID)
	walPath := filepath.Join(spaceDir, syncSpaceIndexWALFilename)
	if _, err := os.Stat(walPath); err != nil {
		t.Fatalf("expected %s to exist before compaction: %v", syncSpaceIndexWALFilename, err)
	}
	idxRaw, err := os.ReadFile(filepath.Join(spaceDir, syncSpaceIndexFilename))
	if err != nil {
		t.Fatalf("read _index.json: %v", err)
	}
	var preIdx syncSpaceIndexFile
	if err := json.Unmarshal(idxRaw, &preIdx); err != nil {
		t.Fatalf("unmarshal pre-compaction _index.json: %v", err)
	}
	if len(preIdx.Objects) != 1 || preIdx.Objects[0].Key != "group.json" {
		t.Fatalf("expected uncompacted _index.json to only have group.json, got %d objects", len(preIdx.Objects))
	}

	groupBytes, err := os.ReadFile(filepath.Join(spaceDir, "group.json"))
	if err != nil {
		t.Fatalf("read group.json: %v", err)
	}
	expectedUsedBytes := int64(len(groupBytes))
	for _, b := range expectedPayloads {
		expectedUsedBytes += int64(len(b))
	}

	// Simulate crash recovery: release open WAL FDs (as the OS kernel does on SIGKILL)
	// WITHOUT calling Close() compaction, then open a brand-new syncStore on the SAME dir.
	env.srv.syncStore.closeWALFilesWithoutCompaction()
	reopened, err := newSyncStore(env.dir, env.nowFunc, time.Minute)
	if err != nil {
		t.Fatalf("reopen syncStore: %v", err)
	}
	defer reopened.Close()

	entry := reopened.getSpace(spaceID)
	if entry == nil {
		t.Fatalf("reopened syncStore missing space %s", spaceID)
	}
	objs, usedBytes, _, _, _, err := reopened.listSpaceObjects(entry, "", "", "", env.nowFunc())
	if err != nil {
		t.Fatalf("listSpaceObjects after crash recovery: %v", err)
	}
	if walks := reopened.diskFullWalkCount.Load(); walks != 0 {
		t.Fatalf("expected diskFullWalkCount == 0 on WAL replay recovery, got %d", walks)
	}
	if hits := reopened.indexManifestHits.Load(); hits != 1 {
		t.Fatalf("expected indexManifestHits == 1 on WAL replay recovery, got %d", hits)
	}
	if usedBytes != expectedUsedBytes {
		t.Fatalf("usedBytes mismatch after WAL replay: got %d, want %d", usedBytes, expectedUsedBytes)
	}
	// group.json + 4 surviving ops = 5 objects.
	if len(objs) != 1+len(expectedPayloads) {
		t.Fatalf("expected %d objects after WAL replay, got %d", 1+len(expectedPayloads), len(objs))
	}
	gotByKey := make(map[string]SyncObjectInfo, len(objs))
	for _, o := range objs {
		if o.Key == syncSpaceIndexFilename || o.Key == syncSpaceIndexWALFilename {
			t.Fatalf("reserved index file leaked into LIST: %s", o.Key)
		}
		gotByKey[o.Key] = o
	}
	if _, deletedStillPresent := gotByKey[deleteKey]; deletedStillPresent {
		t.Fatalf("deleted object %s reappeared after WAL replay", deleteKey)
	}
	for k, payload := range expectedPayloads {
		info, ok := gotByKey[k]
		if !ok {
			t.Fatalf("missing object %s after WAL replay", k)
		}
		if info.Size != int64(len(payload)) || info.ETag != sha256Hex(payload) {
			t.Fatalf("object %s metadata mismatch: got size=%d etag=%s, want size=%d etag=%s",
				k, info.Size, info.ETag, len(payload), sha256Hex(payload))
		}
	}

	// Corrupt WAL with a torn line and verify fallback to full disk walk + clean repair.
	f, err := os.OpenFile(walPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open wal to corrupt: %v", err)
	}
	_, _ = f.WriteString(`{"op":"+","k":"broken-torn-line`)
	_ = f.Close()

	reopened2, err := newSyncStore(env.dir, env.nowFunc, time.Minute)
	if err != nil {
		t.Fatalf("reopen syncStore #2: %v", err)
	}
	defer reopened2.Close()

	entry2 := reopened2.getSpace(spaceID)
	objs2, usedBytes2, _, _, _, err := reopened2.listSpaceObjects(entry2, "", "", "", env.nowFunc())
	if err != nil {
		t.Fatalf("listSpaceObjects after corrupt WAL fallback: %v", err)
	}
	if walks := reopened2.diskFullWalkCount.Load(); walks != 1 {
		t.Fatalf("expected diskFullWalkCount == 1 on corrupt WAL fallback, got %d", walks)
	}
	if len(objs2) != 1+len(expectedPayloads) || usedBytes2 != expectedUsedBytes {
		t.Fatalf("corrupt WAL fallback mismatch: count=%d usedBytes=%d (want count=%d usedBytes=%d)",
			len(objs2), usedBytes2, 1+len(expectedPayloads), expectedUsedBytes)
	}
	if _, err := os.Stat(walPath); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt %s to be removed after fallback repair, stat err=%v", syncSpaceIndexWALFilename, err)
	}
}

func TestPerPrefixETagIsolation(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("etag-isolation", 24, 0)
	root := newTestIdentity(t)
	hostA := newTestIdentity(t)
	hostB := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: hostA.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: hostA.pubB64, AddedAt: env.nowFunc()},
		{HostID: hostB.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: hostB.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}

	// Seed one op on hostB so hostB/ops/ has initial content.
	opB1 := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/0001.enc", spaceID, hostB.hostID)
	resp, raw = env.signedReq(hostB, http.MethodPut, opB1, []byte("b-op-1"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT hostB op1 failed: %d %s", resp.StatusCode, raw)
	}

	listHostBOps := fmt.Sprintf("/v1/sync/spaces/%s/objects?prefix=%s", spaceID, url.QueryEscape("hosts/"+hostB.hostID+"/ops/"))
	resp, raw = env.signedReq(hostA, http.MethodGet, listHostBOps, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("LIST hostB ops failed: %d %s", resp.StatusCode, raw)
	}
	etagBOps := resp.Header.Get("ETag")
	if etagBOps == "" {
		t.Fatalf("missing ETag on LIST hostB ops")
	}

	// 1) PUT leases/x.lease.enc must NOT invalidate hosts/<hostB>/ops/ ETag.
	leasePath := fmt.Sprintf("/v1/sync/spaces/%s/objects/leases/x.lease.enc", spaceID)
	resp, raw = env.signedReq(hostA, http.MethodPut, leasePath, []byte("lease-heartbeat"), map[string]string{
		"X-Lease-TTL-Sec": "60",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT lease failed: %d %s", resp.StatusCode, raw)
	}
	resp, _ = env.signedReq(hostA, http.MethodGet, listHostBOps, nil, map[string]string{
		"If-None-Match": etagBOps,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 for hostB/ops after lease PUT, got %d (new ETag=%q, old=%q)", resp.StatusCode, resp.Header.Get("ETag"), etagBOps)
	}

	// 2) PUT hosts/<hostA>/ops/1.enc must NOT invalidate hosts/<hostB>/ops/ ETag.
	opA1 := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/1.enc", spaceID, hostA.hostID)
	resp, raw = env.signedReq(hostA, http.MethodPut, opA1, []byte("a-op-1"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT hostA op1 failed: %d %s", resp.StatusCode, raw)
	}
	resp, _ = env.signedReq(hostA, http.MethodGet, listHostBOps, nil, map[string]string{
		"If-None-Match": etagBOps,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 for hostB/ops after hostA/ops PUT, got %d (new ETag=%q, old=%q)", resp.StatusCode, resp.Header.Get("ETag"), etagBOps)
	}

	// 3) PUT hosts/<hostB>/snapshots/s1.enc and blobs/b1 must NOT invalidate hosts/<hostB>/ops/ ETag.
	snapB1 := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/snapshots/s1.enc", spaceID, hostB.hostID)
	resp, raw = env.signedReq(hostB, http.MethodPut, snapB1, []byte("b-snap-1"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT hostB snap failed: %d %s", resp.StatusCode, raw)
	}
	blobPath := fmt.Sprintf("/v1/sync/spaces/%s/objects/blobs/b1.enc", spaceID)
	resp, raw = env.signedReq(hostA, http.MethodPut, blobPath, []byte("blob-1"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT blob failed: %d %s", resp.StatusCode, raw)
	}
	resp, _ = env.signedReq(hostA, http.MethodGet, listHostBOps, nil, map[string]string{
		"If-None-Match": etagBOps,
	}, nil, "")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 for hostB/ops after snapshot/blob PUT, got %d", resp.StatusCode)
	}

	// 4) PUT hosts/<hostB>/ops/0002.enc MUST invalidate hosts/<hostB>/ops/ ETag -> 200 OK.
	opB2 := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/0002.enc", spaceID, hostB.hostID)
	resp, raw = env.signedReq(hostB, http.MethodPut, opB2, []byte("b-op-2"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT hostB op2 failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(hostA, http.MethodGet, listHostBOps, nil, map[string]string{
		"If-None-Match": etagBOps,
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for hostB/ops after hostB/ops PUT, got %d", resp.StatusCode)
	}
	if resp.Header.Get("ETag") == etagBOps {
		t.Fatalf("expected ETag to change after hostB/ops PUT, stayed %q", etagBOps)
	}
	var listRes SyncObjectsListResponse
	if err := json.Unmarshal(raw, &listRes); err != nil {
		t.Fatalf("unmarshal hostB ops list: %v", err)
	}
	if len(listRes.Objects) != 2 {
		t.Fatalf("expected 2 hostB ops, got %d", len(listRes.Objects))
	}
}

func TestListGzipAndSortedAfterCursor(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	inv := env.createInvite("gzip-sorted", 24, 0)
	root := newTestIdentity(t)
	h1 := newTestIdentity(t)
	spaceID := DeriveSpaceID(root.pub)
	g := makeSignedGroup(t, root, root, "root", 1, []domain.SyncGroupMember{
		{HostID: h1.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: h1.pubB64, AddedAt: env.nowFunc()},
	}, env.nowFunc())

	resp, raw := env.initSpace(spaceID, g, inv.Token, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("init failed: %d %s", resp.StatusCode, raw)
	}

	// Insert 30 ops in reverse order so sorting is genuinely verified, plus unrelated keys.
	for i := 30; i >= 1; i-- {
		p := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/%04d.enc", spaceID, h1.hostID, i)
		resp, raw = env.signedReq(h1, http.MethodPut, p, []byte(fmt.Sprintf("op-body-%04d", i)), nil, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT op %d failed: %d %s", i, resp.StatusCode, raw)
		}
	}
	resp, raw = env.signedReq(h1, http.MethodPut, fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/snapshots/0001.enc", spaceID, h1.hostID), []byte("snap"), nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT snap failed: %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.signedReq(h1, http.MethodPut, fmt.Sprintf("/v1/sync/spaces/%s/objects/leases/l1.enc", spaceID), []byte("lease"), map[string]string{"X-Lease-TTL-Sec": "60"}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT lease failed: %d %s", resp.StatusCode, raw)
	}

	prefix := "hosts/" + h1.hostID + "/ops/"
	after := prefix + "0005.enc"
	listURI := fmt.Sprintf("/v1/sync/spaces/%s/objects?prefix=%s&after=%s", spaceID, url.QueryEscape(prefix), url.QueryEscape(after))

	// Explicitly request Accept-Encoding: gzip so http.Transport returns raw gzipped bytes & headers.
	resp, raw = env.signedReq(h1, http.MethodGet, listURI, nil, map[string]string{
		"Accept-Encoding": "gzip",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("gzip LIST failed: %d %s", resp.StatusCode, raw)
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip, got %q", ce)
	}
	if vary := resp.Header.Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Fatalf("expected Vary to include Accept-Encoding, got %q", vary)
	}

	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	unzipped, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("read gzipped payload: %v", err)
	}
	if len(unzipped) <= 1024 {
		t.Fatalf("expected unzipped payload > 1024 bytes, got %d", len(unzipped))
	}
	if len(raw) >= len(unzipped) {
		t.Fatalf("expected gzipped bytes (%d) < unzipped bytes (%d)", len(raw), len(unzipped))
	}

	var listRes SyncObjectsListResponse
	if err := json.Unmarshal(unzipped, &listRes); err != nil {
		t.Fatalf("unmarshal gzipped LIST JSON: %v", err)
	}
	if len(listRes.Objects) != 25 {
		t.Fatalf("expected 25 objects after 0005.enc, got %d", len(listRes.Objects))
	}
	for idx, obj := range listRes.Objects {
		wantKey := fmt.Sprintf("%s%04d.enc", prefix, idx+6)
		if obj.Key != wantKey {
			t.Fatalf("sorted object[%d] = %q, want %q", idx, obj.Key, wantKey)
		}
	}

	// Small response (<= 1024 bytes) should NOT be gzip-compressed even with Accept-Encoding: gzip.
	smallURI := fmt.Sprintf("/v1/sync/spaces/%s/objects?prefix=%s&after=%s", spaceID, url.QueryEscape(prefix), url.QueryEscape(prefix+"0029.enc"))
	resp, raw = env.signedReq(h1, http.MethodGet, smallURI, nil, map[string]string{
		"Accept-Encoding": "gzip",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("small LIST failed: %d", resp.StatusCode)
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected small LIST (<=1024B) not gzipped, got Content-Encoding=%q", ce)
	}
	var smallRes SyncObjectsListResponse
	if err := json.Unmarshal(raw, &smallRes); err != nil {
		t.Fatalf("unmarshal small LIST: %v", err)
	}
	if len(smallRes.Objects) != 1 || smallRes.Objects[0].Key != prefix+"0030.enc" {
		t.Fatalf("unexpected small LIST objects: %+v", smallRes.Objects)
	}
}

func TestPutFastPathRejectsBeforeDiskWrite(t *testing.T) {
	env := newSyncTestEnv(t, "adm", time.Minute)
	// Give space a tight quota (16KB) to also test quota fast-path reject.
	inv := env.createInvite("fast-reject", 24, 16*1024)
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

	blobPath := fmt.Sprintf("/v1/sync/spaces/%s/objects/blobs/deadbeef.bin", spaceID)
	originalData := []byte("immutable-blob-content-v1")
	resp, raw = env.signedReq(desk, http.MethodPut, blobPath, originalData, map[string]string{
		"If-None-Match": "*",
	}, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initial blob PUT failed: %d %s", resp.StatusCode, raw)
	}
	origETag := resp.Header.Get("ETag")

	// Repeat PUT with If-None-Match: * -> must reject with 412 via RLock fast path before disk temp write.
	beforeRejects := env.srv.syncStore.putFastPathRejectCount.Load()
	resp, raw = env.signedReq(desk, http.MethodPut, blobPath, []byte("attempted-overwrite-corrupt"), map[string]string{
		"If-None-Match": "*",
	}, nil, "")
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("expected 412 for existing blob with If-None-Match: *, got %d %s", resp.StatusCode, raw)
	}
	if after := env.srv.syncStore.putFastPathRejectCount.Load(); after != beforeRejects+1 {
		t.Fatalf("expected putFastPathRejectCount to increment by 1 (from %d to %d), got %d", beforeRejects, beforeRejects+1, after)
	}

	// Verify existing blob on disk is completely intact and uncorrupted.
	resp, raw = env.signedReq(desk, http.MethodGet, blobPath, nil, nil, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET existing blob failed: %d", resp.StatusCode)
	}
	if !bytes.Equal(raw, originalData) || resp.Header.Get("ETag") != origETag {
		t.Fatalf("existing blob corrupted: got %q (etag %s), want %q (etag %s)", raw, resp.Header.Get("ETag"), originalData, origETag)
	}

	// Also verify obvious quota overflow rejects with 507 on fast path with zero disk temp write.
	beforeRejects = env.srv.syncStore.putFastPathRejectCount.Load()
	hugeBody := bytes.Repeat([]byte("X"), 32*1024)
	resp, raw = env.signedReq(desk, http.MethodPut, fmt.Sprintf("/v1/sync/spaces/%s/objects/blobs/too-big.bin", spaceID), hugeBody, nil, nil, "")
	if resp.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("expected 507 for quota overflow, got %d %s", resp.StatusCode, raw)
	}
	if after := env.srv.syncStore.putFastPathRejectCount.Load(); after != beforeRejects+1 {
		t.Fatalf("expected quota overflow to hit RLock fast-path (got %d, want %d)", after, beforeRejects+1)
	}
}

func setupBenchRelaySpace2000(b testing.TB) (*Server, string, testIdentity, []string) {
	b.Helper()
	dir := b.TempDir()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	srv, err := NewServer(ServerConfig{
		SyncDataDir:        dir,
		LeaseSweepInterval: time.Hour,
		NowFunc:            nowFn,
	})
	if err != nil {
		b.Fatalf("NewServer: %v", err)
	}
	b.Cleanup(func() { _ = srv.Close() })

	srv.syncStore.mu.Lock()
	srv.syncStore.registrationMode = RegistrationModeOpen
	srv.syncStore.mu.Unlock()

	pubRoot, privRoot, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		b.Fatalf("GenerateEd25519Keypair root: %v", err)
	}
	root := testIdentity{pub: pubRoot, priv: privRoot, pubB64: connectproto.EncodeB64(pubRoot), hostID: connectproto.DeriveHostID(pubRoot)}
	pubDesk, privDesk, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		b.Fatalf("GenerateEd25519Keypair desk: %v", err)
	}
	desk := testIdentity{pub: pubDesk, priv: privDesk, pubB64: connectproto.EncodeB64(pubDesk), hostID: connectproto.DeriveHostID(pubDesk)}

	spaceID := DeriveSpaceID(root.pub)
	g := domain.SyncSpaceGroup{
		ProtocolMajor: domain.SyncProtocolMajor,
		ProtocolMinor: domain.SyncProtocolMinor,
		SpaceID:       spaceID,
		SpacePubKey:   root.pubB64,
		RecoveryXPub:  "recovery-xpub-bench",
		Epoch:         1,
		Members: []domain.SyncGroupMember{
			{HostID: desk.hostID, Role: domain.SyncRoleDesktopAdmin, PubKey: desk.pubB64, AddedAt: now},
		},
		WrappedEpochKeys: map[string]domain.WrappedEpochKey{
			"recovery": {EphemeralXPub: "e", Nonce: "n", Ciphertext: "c"},
		},
		SignerHostID: "root",
		SignerPubKey: root.pubB64,
		SignedAt:     now,
	}
	signPayload, err := CanonicalGroupSignPayload(g)
	if err != nil {
		b.Fatalf("CanonicalGroupSignPayload: %v", err)
	}
	g.Signature = connectproto.EncodeB64(ed25519.Sign(root.priv, signPayload))

	if _, err := srv.syncStore.InitSpace(spaceID, SyncSpaceInitRequest{Group: g}); err != nil {
		b.Fatalf("InitSpace: %v", err)
	}

	// Pre-populate 2,000 objects directly into space dir & index (4 hosts x 500 ops).
	entry := srv.syncStore.getSpace(spaceID)
	hosts := []string{desk.hostID, "bench-host-2", "bench-host-3", "bench-host-4"}
	sampleBody := []byte(`{"op":"bench-encrypted-envelope-payload-0123456789abcdef"}`)
	sampleETag := sha256Hex(sampleBody)

	entry.mu.Lock()
	for _, hid := range hosts {
		opsDir := filepath.Join(srv.syncStore.spaceDir(spaceID), "hosts", hid, "ops")
		if err := os.MkdirAll(opsDir, 0o755); err != nil {
			entry.mu.Unlock()
			b.Fatalf("MkdirAll: %v", err)
		}
		for i := 1; i <= 500; i++ {
			key := fmt.Sprintf("hosts/%s/ops/%06d.enc", hid, i)
			entry.indexPutLocked(syncObjectMeta{
				Key:     key,
				Size:    int64(len(sampleBody)),
				ETag:    sampleETag,
				ModTime: now,
			})
		}
	}
	if err := srv.syncStore.compactSpaceIndexLocked(entry); err != nil {
		entry.mu.Unlock()
		b.Fatalf("compactSpaceIndexLocked: %v", err)
	}
	entry.rebuildSortedKeysLocked()
	entry.mu.Unlock()

	return srv, spaceID, desk, hosts
}

var benchNonceSeq atomic.Int64

func BenchmarkRelayPutObject2000Objects(b *testing.B) {
	srv, spaceID, desk, _ := setupBenchRelaySpace2000(b)
	handler := srv.Handler()
	payload := []byte(`{"op":"benchmark-put-encrypted-envelope-payload-128bytes-0123456789abcdef0123456789abcdef0123456789abcdef"}`)
	nowMs := srv.nowMs()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		uri := fmt.Sprintf("/v1/sync/spaces/%s/objects/hosts/%s/ops/%06d.enc", spaceID, desk.hostID, (i%500)+1)
		nonce := "bench-put-" + strconv.FormatInt(benchNonceSeq.Add(1), 10)
		sig := SignSyncRequest(desk.priv, http.MethodPut, uri, payload, nowMs, nonce)

		req := httptest.NewRequest(http.MethodPut, uri, bytes.NewReader(payload))
		req.Header.Set("X-StarHelm-Pub", desk.pubB64)
		req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-StarHelm-Nonce", nonce)
		req.Header.Set("X-StarHelm-Sig", sig)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("PUT failed at iter %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
}

func BenchmarkRelayListPrefixAfter2000Objects(b *testing.B) {
	srv, spaceID, desk, _ := setupBenchRelaySpace2000(b)
	entry := srv.syncStore.getSpace(spaceID)
	now := srv.nowFn().UTC()
	prefix := fmt.Sprintf("hosts/%s/ops/", desk.hostID)
	after := fmt.Sprintf("hosts/%s/ops/%06d.enc", desk.hostID, 490)

	// Warm initial ETag.
	objs, _, _, etag, notMod, err := srv.syncStore.listSpaceObjects(entry, prefix, after, "", now)
	if err != nil || notMod || len(objs) != 10 {
		b.Fatalf("warmup listSpaceObjects unexpected: len=%d notMod=%v err=%v", len(objs), notMod, err)
	}

	b.Run("Store_200_PrefixAfter10of2000", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			got, _, _, _, nm, err := srv.syncStore.listSpaceObjects(entry, prefix, after, "", now)
			if err != nil || nm || len(got) != 10 {
				b.Fatalf("unexpected list result: len=%d nm=%v err=%v", len(got), nm, err)
			}
		}
	})

	b.Run("Store_304_NotModified", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, _, _, _, nm, err := srv.syncStore.listSpaceObjects(entry, prefix, after, etag, now)
			if err != nil || !nm {
				b.Fatalf("expected 304, got nm=%v err=%v", nm, err)
			}
		}
	})

	handler := srv.Handler()
	nowMs := srv.nowMs()
	listURI := fmt.Sprintf("/v1/sync/spaces/%s/objects?prefix=%s&after=%s", spaceID, url.QueryEscape(prefix), url.QueryEscape(after))

	b.Run("HTTP_200_PrefixAfter10of2000", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			nonce := "bench-list200-" + strconv.FormatInt(benchNonceSeq.Add(1), 10)
			sig := SignSyncRequest(desk.priv, http.MethodGet, listURI, nil, nowMs, nonce)
			req := httptest.NewRequest(http.MethodGet, listURI, nil)
			req.Header.Set("X-StarHelm-Pub", desk.pubB64)
			req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
			req.Header.Set("X-StarHelm-Nonce", nonce)
			req.Header.Set("X-StarHelm-Sig", sig)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("HTTP LIST 200 failed: %d %s", rec.Code, rec.Body.String())
			}
		}
	})

	b.Run("HTTP_304_NotModified", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			nonce := "bench-list304-" + strconv.FormatInt(benchNonceSeq.Add(1), 10)
			sig := SignSyncRequest(desk.priv, http.MethodGet, listURI, nil, nowMs, nonce)
			req := httptest.NewRequest(http.MethodGet, listURI, nil)
			req.Header.Set("X-StarHelm-Pub", desk.pubB64)
			req.Header.Set("X-StarHelm-Ts", strconv.FormatInt(nowMs, 10))
			req.Header.Set("X-StarHelm-Nonce", nonce)
			req.Header.Set("X-StarHelm-Sig", sig)
			req.Header.Set("If-None-Match", etag)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotModified {
				b.Fatalf("HTTP LIST 304 failed: %d %s", rec.Code, rec.Body.String())
			}
		}
	})
}
