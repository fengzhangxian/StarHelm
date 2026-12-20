package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func gunzipBytesForTest(t *testing.T, gz []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("gunzip ReadAll: %v", err)
	}
	return out
}

func TestBackfillTaskBlobsAndOwnerHostAndGCProtection(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	mb := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return mb, nil
	}

	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer stB.Close()

	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: nowFn})
	if err := engA.Init(ctx); err != nil {
		t.Fatalf("engA.Init: %v", err)
	}
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	engB := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: nowFn})
	if err := engB.Init(ctx); err != nil {
		t.Fatalf("engB.Init: %v", err)
	}
	if err := engB.ensureHostIdentity(ctx); err != nil {
		t.Fatalf("engB.ensureHostIdentity: %v", err)
	}
	engB.mu.RLock()
	bMember := domain.SyncGroupMember{
		HostID:   engB.hostID,
		HostName: "Host-B",
		Role:     domain.SyncRoleDesktopAdmin,
	}
	engB.mu.RUnlock()
	joinIdent, err := engB.GetJoinIdentity(ctx)
	if err != nil {
		t.Fatalf("GetJoinIdentity B: %v", err)
	}
	bMember.PubKey = joinIdent.PubKey
	bMember.X25519PubKey = joinIdent.X25519PubKey
	if _, err := engA.ApproveJoinMember(ctx, bMember); err != nil {
		t.Fatalf("ApproveJoinMember: %v", err)
	}
	pairSess, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("StartPairing: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatalf("JoinSpace: %v", err)
	}

	// Create a local media file on Host A and a pre-existing review task with OwnerHostID == "".
	mediaPath := filepath.Join(t.TempDir(), "diagram.png")
	mediaBytes := []byte("PNG-FAKE-BYTES-FOR-CROSS-DEVICE-SOURCE-MEDIA-0123456789")
	if err := os.WriteFile(mediaPath, mediaBytes, 0o600); err != nil {
		t.Fatalf("WriteFile media: %v", err)
	}
	screenText := "$ go test ./...\nok starhelm/internal/sync 1.23s\n"
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "task-backfill-1",
		SyncKey:    "local:backfill-1",
		Source:     domain.SourceLocal,
		Title:      "Pre-existing Host A Task",
		Status:     domain.StatusReview,
		StationID:  domain.StationCodex,
		SessionID:  "codex-local-session-99",
		LiveScreen: screenText,
		SourceMedia: []domain.SourceMedia{
			{ID: "sm-1", Name: "diagram.png", Kind: "image", LocalPath: mediaPath},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}
	if _, err := stA.AppendStep(ctx, domain.StepEvent{
		TaskID: "task-backfill-1", RunID: "run-1", Kind: "cmd", Title: "Run tests", Raw: "PASS",
	}); err != nil {
		t.Fatalf("AppendStep A: %v", err)
	}

	// Run synchronous backfill on Host A.
	updated := engA.BackfillTaskBlobs(ctx)
	if updated != 1 {
		t.Fatalf("BackfillTaskBlobs updated = %d, want 1", updated)
	}
	taskA, err := stA.GetTask(ctx, "task-backfill-1")
	if err != nil || taskA == nil {
		t.Fatalf("GetTask A: %v", err)
	}
	if taskA.ScreenBlobSHA256 == "" || taskA.StepsBlobSHA256 == "" || len(taskA.SourceMedia) != 1 || taskA.SourceMedia[0].BlobSHA256 == "" {
		t.Fatalf("expected all blob SHAs populated: screen=%q steps=%q media=%+v",
			taskA.ScreenBlobSHA256, taskA.StepsBlobSHA256, taskA.SourceMedia)
	}
	if taskA.OwnerHostID != engA.SelfHostID() || taskA.OwnerHostName == "" {
		t.Fatalf("expected OwnerHostID=%q & OwnerHostName stamped, got %q / %q",
			engA.SelfHostID(), taskA.OwnerHostID, taskA.OwnerHostName)
	}

	// Sync A -> B and verify Host B sees all blob pointers + OwnerHostID and can decrypt every blob!
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce: %v", err)
	}
	bTaskID, err := stB.ResolveTaskIDBySyncKey(ctx, "local:backfill-1")
	if err != nil || bTaskID == "" {
		t.Fatalf("ResolveTaskIDBySyncKey B: %q, %v", bTaskID, err)
	}
	taskB, err := stB.GetTask(ctx, bTaskID)
	if err != nil || taskB == nil {
		t.Fatalf("GetTask B: %v", err)
	}
	if taskB.ScreenBlobSHA256 != taskA.ScreenBlobSHA256 ||
		taskB.StepsBlobSHA256 != taskA.StepsBlobSHA256 ||
		len(taskB.SourceMedia) != 1 || taskB.SourceMedia[0].BlobSHA256 != taskA.SourceMedia[0].BlobSHA256 ||
		taskB.OwnerHostID != engA.SelfHostID() {
		t.Fatalf("Host B did not receive synced metadata: %+v", taskB)
	}

	// Download and decode all 3 blobs on Host B.
	scrGz, err := engB.DownloadBlobBytes(ctx, taskB.ScreenBlobSHA256)
	if err != nil {
		t.Fatalf("DownloadBlobBytes screen on B: %v", err)
	}
	if gotScr := string(gunzipBytesForTest(t, scrGz)); gotScr != screenText {
		t.Fatalf("decoded screen = %q, want %q", gotScr, screenText)
	}
	stepsGz, err := engB.DownloadBlobBytes(ctx, taskB.StepsBlobSHA256)
	if err != nil {
		t.Fatalf("DownloadBlobBytes steps on B: %v", err)
	}
	var decodedSteps []domain.StepEvent
	if err := json.Unmarshal(gunzipBytesForTest(t, stepsGz), &decodedSteps); err != nil || len(decodedSteps) != 1 || decodedSteps[0].Title != "Run tests" {
		t.Fatalf("decoded steps mismatch: %+v, err=%v", decodedSteps, err)
	}
	gotMedia, err := engB.DownloadBlobBytes(ctx, taskB.SourceMedia[0].BlobSHA256)
	if err != nil || !bytes.Equal(gotMedia, mediaBytes) {
		t.Fatalf("decoded media mismatch: len=%d err=%v", len(gotMedia), err)
	}

	// Upload an unreferenced orphan blob, age mailbox objects >40 days, and run RunOrphanBlobGC.
	orphanSHA, err := engA.UploadBlobBytes(ctx, []byte("truly-unreferenced-orphan-payload"))
	if err != nil {
		t.Fatalf("UploadBlobBytes orphan: %v", err)
	}
	nowMu.Lock()
	now = now.Add(45 * 24 * time.Hour)
	nowMu.Unlock()

	if err := engA.RunOrphanBlobGC(ctx); err != nil {
		t.Fatalf("RunOrphanBlobGC: %v", err)
	}
	// Orphan must be deleted; screen, steps, and source media blobs MUST be retained!
	if _, _, err := mb.Get(ctx, "blobs/"+orphanSHA+".enc"); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected orphan blob deleted by GC, got err=%v", err)
	}
	for label, sha := range map[string]string{
		"screen": taskA.ScreenBlobSHA256,
		"steps":  taskA.StepsBlobSHA256,
		"media":  taskA.SourceMedia[0].BlobSHA256,
	} {
		if _, _, err := mb.Get(ctx, "blobs/"+sha+".enc"); err != nil {
			t.Fatalf("GC erroneously deleted referenced %s blob %s: %v", label, sha, err)
		}
	}
}

type failingPartMailbox struct {
	*mailbox.MemoryMailbox
	failSubstring string
}

func (f *failingPartMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	if f.failSubstring != "" && strings.Contains(key, f.failSubstring) {
		return "", errors.New("simulated mid-upload network drop")
	}
	return f.MemoryMailbox.Put(ctx, key, data)
}

func (f *failingPartMailbox) PutWithOptions(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool, opts mailbox.PutOptions) (string, error) {
	if f.failSubstring != "" && strings.Contains(key, f.failSubstring) {
		return "", errors.New("simulated mid-upload network drop")
	}
	return f.MemoryMailbox.PutWithOptions(ctx, key, data, expectedETag, checkCAS, opts)
}

func TestMultiPartSnapshotAtomicityAndGC(t *testing.T) {
	ctx := context.Background()

	// 1. Unit test selectLatestCompleteSnapshotGen for complete, incomplete, and legacy keys.
	gen, parts, latest := selectLatestCompleteSnapshotGen([]string{
		"hosts/h1/snapshots/snap_0000000001000-0001-h1_p000of002.enc",
		"hosts/h1/snapshots/snap_0000000001000-0001-h1_p001of002.enc",
		// Newer generation is INCOMPLETE (missing p002of003)!
		"hosts/h1/snapshots/snap_0000000002000-0001-h1_p000of003.enc",
		"hosts/h1/snapshots/snap_0000000002000-0001-h1_p001of003.enc",
	})
	if gen != "hosts/h1/snapshots/snap_0000000001000-0001-h1" || len(parts) != 2 || !strings.HasSuffix(latest, "_p001of002.enc") {
		t.Fatalf("selectLatestCompleteSnapshotGen picked wrong gen=%q parts=%v latest=%q", gen, parts, latest)
	}
	// Legacy single-part and legacy _p000 without ofNNN remain supported.
	legGen, legParts, _ := selectLatestCompleteSnapshotGen([]string{
		"hosts/h1/snapshots/snap_0000000001000-0001-h1.enc",
		"hosts/h1/snapshots/snap_0000000002000-0001-h1_p000.enc",
		"hosts/h1/snapshots/snap_0000000002000-0001-h1_p001.enc",
	})
	if legGen != "hosts/h1/snapshots/snap_0000000002000-0001-h1" || len(legParts) != 2 {
		t.Fatalf("legacy snapshot fallback broken: gen=%q parts=%v", legGen, legParts)
	}

	// 2. uploadSnapshot cleans up partial parts when a mid-upload failure occurs.
	baseMB := mailbox.NewMemoryMailbox(true)
	failMB := &failingPartMailbox{MemoryMailbox: baseMB, failSubstring: "_p002of003.enc"}
	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	engA := NewEngine(EngineOptions{
		Store: stA,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return failMB, nil
		},
	})
	if err := engA.Init(ctx); err != nil {
		t.Fatalf("Init A: %v", err)
	}
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	// Build 3*maxOpsPerSnapshotPart - 100 ops so uploadSnapshot creates 3 parts (_p000of003.._p002of003).
	bulkOps := make([]domain.SyncOp, maxOpsPerSnapshotPart*2+10)
	for i := range bulkOps {
		bulkOps[i] = domain.SyncOp{
			OpID: fmt.Sprintf("bulk-%d", i), HLC: fmt.Sprintf("%013d-%04d-h1", 1700000000000+int64(i), 1),
			HostID: engA.SelfHostID(), EntityType: "task", EntityKey: "local:bulk", Field: "title", OpKind: "set",
			ValueJSON: `"x"`, CreatedAt: time.Now().UTC(),
		}
	}
	if err := engA.uploadSnapshot(ctx, bulkOps, true); err == nil {
		t.Fatalf("expected uploadSnapshot to fail when part 2 fails")
	}
	remSnaps, _ := baseMB.List(ctx, fmt.Sprintf("hosts/%s/snapshots/", engA.SelfHostID()))
	for _, o := range remSnaps {
		if strings.Contains(o.Key, "of003.enc") {
			t.Fatalf("expected failed multi-part snapshot parts to be cleaned up, leftover: %s", o.Key)
		}
	}

	// 3. End-to-end: incomplete newer multi-part snapshot is ignored by BOTH applyPeerHostChunks AND RunOrphanBlobGC!
	now := time.Now().UTC()
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	sharedMB := mailbox.NewMemoryMailbox(true)
	sharedFactory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return sharedMB, nil
	}
	st1, _ := store.Open(t.TempDir())
	defer st1.Close()
	st2, _ := store.Open(t.TempDir())
	defer st2.Close()

	e1 := NewEngine(EngineOptions{Store: st1, MailboxFactory: sharedFactory, NowFunc: nowFn})
	_ = e1.Init(ctx)
	_, _, _ = e1.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxRelay, RelayURL: "http://mem.local"})
	e2 := NewEngine(EngineOptions{Store: st2, MailboxFactory: sharedFactory, NowFunc: nowFn})
	_ = e2.Init(ctx)
	ji2, _ := e2.GetJoinIdentity(ctx)
	_, _ = e1.ApproveJoinMember(ctx, domain.SyncGroupMember{
		HostID: ji2.HostID, HostName: "Host-2", Role: domain.SyncRoleDesktopAdmin,
		PubKey: ji2.PubKey, X25519PubKey: ji2.X25519PubKey,
	})
	ps, _ := e1.StartPairing(ctx)
	_, _ = e2.JoinSpace(ctx, ps.PairURI, "merge")

	// Upload a blob referenced ONLY by host 1's complete snapshot (not in host 2's local DB yet).
	keptSHA, err := e1.UploadBlobBytes(ctx, []byte("blob-protected-by-complete-snapshot"))
	if err != nil {
		t.Fatalf("UploadBlobBytes: %v", err)
	}
	completeHLC := e1.clock.Next()
	completeKey := fmt.Sprintf("hosts/%s/snapshots/snap_%s.enc", e1.SelfHostID(), completeHLC)
	completeOps := []domain.SyncOp{
		{
			OpID: "op-snap-complete-title", HLC: completeHLC, HostID: e1.SelfHostID(),
			EntityType: "task", EntityKey: "local:snap-atomic-task", Field: "title", OpKind: "set",
			ValueJSON: `"From Complete Snapshot"`, CreatedAt: now,
		},
		{
			OpID: "op-snap-complete-scr", HLC: completeHLC, HostID: e1.SelfHostID(),
			EntityType: "task", EntityKey: "local:snap-atomic-task", Field: "screen_blob_sha256", OpKind: "set",
			ValueJSON: fmt.Sprintf("%q", keptSHA), CreatedAt: now,
		},
	}
	e1.mu.RLock()
	meta1, sub1 := *e1.meta, e1.subkeys
	e1.mu.RUnlock()
	ctComplete, err := e1.encryptChunkWithAEAD(sub1.OpsAEAD, sub1.OpsKey, meta1.SpaceID, meta1.GroupEpoch, e1.SelfHostID(), completeKey, OpChunkEnvelope{
		ProtocolMajor: domain.SyncProtocolMajor, ProtocolMinor: domain.SyncProtocolMinor,
		Kind: "snapshot", SpaceID: meta1.SpaceID, Epoch: meta1.GroupEpoch, HostID: e1.SelfHostID(),
		CreatedAt: now, PartIndex: 0, TotalParts: 1, Ops: completeOps,
	})
	if err != nil {
		t.Fatalf("encrypt complete snap: %v", err)
	}
	_, _ = sharedMB.Put(ctx, completeKey, ctComplete)

	// Now plant a NEWER INCOMPLETE multi-part snapshot (_p000of002 only, missing _p001of002) with a poisoned title
	// and WITHOUT the blob ref — neither applyPeerHostChunks nor RunOrphanBlobGC may pick it!
	brokenHLC := e1.clock.Next()
	brokenKey0 := fmt.Sprintf("hosts/%s/snapshots/snap_%s_p000of002.enc", e1.SelfHostID(), brokenHLC)
	brokenOps := []domain.SyncOp{
		{
			OpID: "op-snap-broken-title", HLC: brokenHLC, HostID: e1.SelfHostID(),
			EntityType: "task", EntityKey: "local:snap-atomic-task", Field: "title", OpKind: "set",
			ValueJSON: `"From Incomplete Broken Snapshot"`, CreatedAt: now,
		},
	}
	ctBroken, err := e1.encryptChunkWithAEAD(sub1.OpsAEAD, sub1.OpsKey, meta1.SpaceID, meta1.GroupEpoch, e1.SelfHostID(), brokenKey0, OpChunkEnvelope{
		ProtocolMajor: domain.SyncProtocolMajor, ProtocolMinor: domain.SyncProtocolMinor,
		Kind: "snapshot", SpaceID: meta1.SpaceID, Epoch: meta1.GroupEpoch, HostID: e1.SelfHostID(),
		CreatedAt: now, PartIndex: 0, TotalParts: 2, Ops: brokenOps,
	})
	if err != nil {
		t.Fatalf("encrypt broken snap: %v", err)
	}
	_, _ = sharedMB.Put(ctx, brokenKey0, ctBroken)

	// RunOrphanBlobGC on Host 2 (before Host 2 pulls Host 1's snapshot!) aged 45 days must STILL retain keptSHA
	// by falling back from the incomplete newer snapshot to the complete snapshot!
	nowMu.Lock()
	now = now.Add(45 * 24 * time.Hour)
	nowMu.Unlock()
	if err := e2.RunOrphanBlobGC(ctx); err != nil {
		t.Fatalf("e2.RunOrphanBlobGC: %v", err)
	}
	if _, _, err := sharedMB.Get(ctx, "blobs/"+keptSHA+".enc"); err != nil {
		t.Fatalf("RunOrphanBlobGC deleted blob from complete snapshot because it looked at incomplete newer snapshot: %v", err)
	}

	// Host 2 pulls Host 1's chunks: must apply completeKey, NOT brokenKey0!
	cur := &domain.SyncCursor{HostID: e1.SelfHostID()}
	_, snapOK, _, err := e2.applyPeerHostChunks(ctx, sharedMB, meta1.SpaceID, meta1.GroupEpoch, e1.SelfHostID(), sub1.OpsKey, cur, []string{completeKey, brokenKey0}, nil)
	if err != nil || !snapOK {
		t.Fatalf("applyPeerHostChunks: snapOK=%v err=%v", snapOK, err)
	}
	if cur.LastSnapshot != completeKey {
		t.Fatalf("cursor.LastSnapshot = %q, want complete snapshot %q", cur.LastSnapshot, completeKey)
	}
	tid2, _ := st2.ResolveTaskIDBySyncKey(ctx, "local:snap-atomic-task")
	gotTask2, _ := st2.GetTask(ctx, tid2)
	if gotTask2 == nil || gotTask2.Title != "From Complete Snapshot" {
		t.Fatalf("expected task from complete snapshot, got %+v", gotTask2)
	}
}

type zeroModTimeMailbox struct {
	*mailbox.MemoryMailbox
}

func (z *zeroModTimeMailbox) List(ctx context.Context, prefix string) ([]mailbox.MailboxObject, error) {
	objs, err := z.MemoryMailbox.List(ctx, prefix)
	for i := range objs {
		objs[i].ModTime = time.Time{} // Simulate WebDAV/Relay servers omitting ModTime
	}
	return objs, err
}

func TestCompactZeroModTimeFallbackAndBoundedUploadedBlobs(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	baseMB := mailbox.NewMemoryMailbox(true)
	zeroMB := &zeroModTimeMailbox{MemoryMailbox: baseMB}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	eng := NewEngine(EngineOptions{
		Store: st,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return zeroMB, nil
		},
		NowFunc: func() time.Time { return now },
	})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxRelay, RelayURL: "http://mem.local"}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	// Plant an old (>10d) op chunk and 3 old (>40d) snapshots with zero ModTime.
	oldOpMs := now.Add(-10 * 24 * time.Hour).UnixMilli()
	oldOpKey := fmt.Sprintf("hosts/%s/ops/%016x_0001.enc", eng.SelfHostID(), uint64(oldOpMs))
	_, _ = baseMB.Put(ctx, oldOpKey, []byte("old-op"))

	oldSnap1Ms := now.Add(-45 * 24 * time.Hour).UnixMilli()
	oldSnap2Ms := now.Add(-40 * 24 * time.Hour).UnixMilli()
	oldSnap1Key := fmt.Sprintf("hosts/%s/snapshots/snap_%s.enc", eng.SelfHostID(), HLC{PhysicalMs: oldSnap1Ms, Counter: 1, HostID: eng.SelfHostID()}.String())
	oldSnap2Key := fmt.Sprintf("hosts/%s/snapshots/snap_%s.enc", eng.SelfHostID(), HLC{PhysicalMs: oldSnap2Ms, Counter: 1, HostID: eng.SelfHostID()}.String())
	_, _ = baseMB.Put(ctx, oldSnap1Key, []byte("old-snap-1"))
	_, _ = baseMB.Put(ctx, oldSnap2Key, []byte("old-snap-2"))

	// Non-emergency compactWithPolicy must prune oldOpKey AND oldSnap1Key using key timestamps!
	if err := eng.compactWithPolicy(ctx, true, false); err != nil {
		t.Fatalf("compactWithPolicy: %v", err)
	}
	if _, _, err := baseMB.Get(ctx, oldOpKey); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected old op chunk pruned via key timestamp fallback, err=%v", err)
	}
	if _, _, err := baseMB.Get(ctx, oldSnap1Key); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected old snapshot 1 pruned via HLC timestamp fallback, err=%v", err)
	}

	// Verify uploadedBlobs map stays bounded at <= maxUploadedBlobsCache.
	eng.mu.Lock()
	for i := 0; i < maxUploadedBlobsCache+500; i++ {
		eng.markBlobUploadedLocked(fmt.Sprintf("%064x", i))
	}
	cacheLen := len(eng.uploadedBlobs)
	eng.mu.Unlock()
	if cacheLen > maxUploadedBlobsCache {
		t.Fatalf("uploadedBlobs exceeded cap: len=%d cap=%d", cacheLen, maxUploadedBlobsCache)
	}
}
