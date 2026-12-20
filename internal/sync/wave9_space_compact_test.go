package sync

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func TestWave9RetentionTighteningSpaceBreakdownAndManualCompactAndGCNow(t *testing.T) {
	ctx := context.Background()
	if opChunkRetentionAge != 24*time.Hour {
		t.Fatalf("expected opChunkRetentionAge=24h, got %v", opChunkRetentionAge)
	}
	if chunkRetentionAge != 72*time.Hour {
		t.Fatalf("expected chunkRetentionAge=72h, got %v", chunkRetentionAge)
	}
	if orphanBlobGCInterval != 24*time.Hour {
		t.Fatalf("expected orphanBlobGCInterval=24h, got %v", orphanBlobGCInterval)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	mb := mailbox.NewMemoryMailbox(true)
	mb.SetQuota(10 * 1024 * 1024)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return mb, nil
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	eng := NewEngine(EngineOptions{Store: st, MailboxFactory: factory, NowFunc: nowFn})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	// Create a task referencing a live blob (via ScreenBlobSHA256) so GC must preserve it.
	livePayload := []byte(strings.Repeat("LIVE-SCREEN-DATA-", 50))
	liveSHA, err := eng.UploadBlobBytes(ctx, livePayload)
	if err != nil {
		t.Fatalf("UploadBlobBytes live: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:               "t-live-blob",
		SyncKey:          "local:t-live-blob",
		Source:           domain.SourceLocal,
		Title:            "Task With Live Screen Blob",
		Status:           domain.StatusInbox,
		ScreenBlobSHA256: liveSHA,
		CreatedAt:        now,
		UpdatedAt:        now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if err := eng.FlushPendingOps(ctx); err != nil {
		t.Fatalf("FlushPendingOps: %v", err)
	}

	// Plant a superseded old op chunk (>2h old), an old snapshot (>2h old), and an unreferenced orphan blob.
	oldOpKey := fmt.Sprintf("hosts/%s/ops/%016x_0001.enc", eng.SelfHostID(), uint64(now.Add(-3*time.Hour).UnixMilli()))
	if _, err := mb.Put(ctx, oldOpKey, []byte(strings.Repeat("O", 4096))); err != nil {
		t.Fatalf("Put oldOp: %v", err)
	}
	oldSnapKey := fmt.Sprintf("hosts/%s/snapshots/snap_%s.enc", eng.SelfHostID(), HLC{PhysicalMs: now.Add(-4 * time.Hour).UnixMilli(), Counter: 1, HostID: eng.SelfHostID()}.String())
	if _, err := mb.Put(ctx, oldSnapKey, []byte(strings.Repeat("S", 8192))); err != nil {
		t.Fatalf("Put oldSnap: %v", err)
	}
	orphanSHA, err := eng.UploadBlobBytes(ctx, []byte(strings.Repeat("ORPHAN-BLOB-BYTES-", 500)))
	if err != nil {
		t.Fatalf("UploadBlobBytes orphan: %v", err)
	}

	// Advance clock by 2 hours (> 1h manual grace cutoff, but < 72h normal retention!)
	// Note: MemoryMailbox.Put records time.Now() for ModTime, so advance our fake clock far enough
	// past real time.Now() + 2h so ModTime < now - 1h!
	nowMu.Lock()
	now = time.Now().UTC().Add(2 * time.Hour)
	nowMu.Unlock()

	// Also plant a fresh unreferenced blob whose ModTime is within 1h grace (Wait: ModTime is real time.Now(),
	// so advance clock by only 2h makes orphan >1h old; we can't easily make a blob > real time.Now()+1h without
	// wrapping ModTime, so verify live blob retention + orphan deletion + breakdown + reclaimedBytes!).
	breakdownBefore, err := eng.GetSpaceUsageBreakdown(ctx)
	if err != nil {
		t.Fatalf("GetSpaceUsageBreakdown before: %v", err)
	}
	for _, key := range []string{"snapshots", "ops", "blobs", "other", "totalBytes", "usedBytes", "quotaBytes", "snapshotBytes", "opsBytes", "blobBytes", "otherBytes"} {
		if _, ok := breakdownBefore[key]; !ok {
			t.Fatalf("GetSpaceUsageBreakdown missing key %q: %+v", key, breakdownBefore)
		}
	}
	if breakdownBefore["blobCount"].(int) < 2 || breakdownBefore["opsCount"].(int) < 1 || breakdownBefore["snapshotCount"].(int) < 1 {
		t.Fatalf("unexpected pre-compact breakdown counts: %+v", breakdownBefore)
	}
	if breakdownBefore["quotaBytes"].(int64) != 10*1024*1024 {
		t.Fatalf("expected quotaBytes=10MB, got %v", breakdownBefore["quotaBytes"])
	}

	// Execute manual CompactAndGCNow!
	res, err := eng.CompactAndGCNow(ctx)
	if err != nil {
		t.Fatalf("CompactAndGCNow: %v", err)
	}
	for _, key := range []string{"beforeBytes", "afterBytes", "reclaimedBytes", "breakdown", "status"} {
		if _, ok := res[key]; !ok {
			t.Fatalf("CompactAndGCNow missing key %q: %+v", key, res)
		}
	}
	beforeB := res["beforeBytes"].(int64)
	afterB := res["afterBytes"].(int64)
	reclaimedB := res["reclaimedBytes"].(int64)
	if beforeB <= 0 || afterB <= 0 || reclaimedB <= 0 || afterB >= beforeB {
		t.Fatalf("expected positive reclaimedBytes: before=%d after=%d reclaimed=%d", beforeB, afterB, reclaimedB)
	}

	// Orphan blob, old op chunk, and old snapshot must be deleted; live referenced blob MUST remain!
	if _, _, err := mb.Get(ctx, "blobs/"+orphanSHA+".enc"); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected orphan blob deleted by CompactAndGCNow 1h grace GC, err=%v", err)
	}
	if _, _, err := mb.Get(ctx, oldOpKey); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected old op chunk pruned by CompactAndGCNow, err=%v", err)
	}
	if _, _, err := mb.Get(ctx, oldSnapKey); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected old snapshot pruned by CompactAndGCNow, err=%v", err)
	}
	if _, _, err := mb.Get(ctx, "blobs/"+liveSHA+".enc"); err != nil {
		t.Fatalf("CompactAndGCNow must NEVER delete live referenced blob: %v", err)
	}
}

func TestWave9ProactiveSpacePressureCompactionInSyncOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	mb := mailbox.NewMemoryMailbox(true)
	// Set small quota (40 KB) so adding a 16 KB orphan blob pushes usage >= 30%.
	mb.SetQuota(40 * 1024)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return mb, nil
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "host-a"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	eng := NewEngine(EngineOptions{Store: st, MailboxFactory: factory, NowFunc: nowFn})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	// Upload a 16 KB orphan blob (>= 30% of 40 KB quota).
	orphanSHA, err := eng.UploadBlobBytes(ctx, []byte(strings.Repeat("P", 16*1024)))
	if err != nil {
		t.Fatalf("UploadBlobBytes: %v", err)
	}

	// Advance clock by 4 days (> 6h compaction gap AND > 72h chunkRetentionAge) so SyncOnce space-pressure
	// triggers BOTH compaction AND orphan blob GC!
	nowMu.Lock()
	now = now.Add(4 * 24 * time.Hour)
	nowMu.Unlock()
	eng.mu.Lock()
	eng.lastCompactionAt = nowFn().Add(-7 * time.Hour)
	eng.lastGCAt = nowFn().Add(-1 * time.Hour) // NOT due by 24h schedule alone; must fire via spacePressure!
	eng.mu.Unlock()

	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("SyncOnce under space pressure: %v", err)
	}
	if _, _, err := mb.Get(ctx, "blobs/"+orphanSHA+".enc"); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected space-pressure SyncOnce to sweep orphan blob >72h old, got err=%v", err)
	}
}

func TestWave10CompletedAtArchivalBlobRetentionAndReclaim(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	oldCompleted := now.Add(-30 * 24 * time.Hour)
	recentCompleted := now.Add(-2 * 24 * time.Hour)
	zeroTime := time.Time{}

	// 1. Direct unit checks on isTaskBlobRetentionActive.
	// Months-old CompletedAt with recently bumped UpdatedAt (e.g. CRDT backfill) MUST NOT retain blobs!
	if isTaskBlobRetentionActive(domain.Task{
		Status:      domain.StatusDone,
		CompletedAt: &oldCompleted,
		UpdatedAt:   now.Add(-5 * time.Minute),
		CreatedAt:   now.Add(-45 * 24 * time.Hour),
	}, now) {
		t.Fatalf("expected StatusDone task with CompletedAt 30d ago and fresh UpdatedAt to NOT retain blobs")
	}

	// Task completed 2 days ago (< 7d) MUST still retain blobs.
	if !isTaskBlobRetentionActive(domain.Task{
		Status:      domain.StatusDone,
		CompletedAt: &recentCompleted,
		UpdatedAt:   now.Add(-1 * time.Minute),
		CreatedAt:   now.Add(-20 * 24 * time.Hour),
	}, now) {
		t.Fatalf("expected StatusDone task with CompletedAt 2d ago to retain blobs")
	}

	// Fallback when CompletedAt is nil: use UpdatedAt.
	if isTaskBlobRetentionActive(domain.Task{
		Status:      domain.StatusDone,
		CompletedAt: nil,
		UpdatedAt:   now.Add(-10 * 24 * time.Hour),
		CreatedAt:   now.Add(-20 * 24 * time.Hour),
	}, now) {
		t.Fatalf("expected StatusDone task with nil CompletedAt and UpdatedAt 10d ago to NOT retain blobs")
	}
	if !isTaskBlobRetentionActive(domain.Task{
		Status:      domain.StatusDone,
		CompletedAt: nil,
		UpdatedAt:   now.Add(-2 * 24 * time.Hour),
		CreatedAt:   now.Add(-20 * 24 * time.Hour),
	}, now) {
		t.Fatalf("expected StatusDone task with nil CompletedAt and UpdatedAt 2d ago to retain blobs")
	}

	// Fallback when CompletedAt is zero and UpdatedAt is zero: use CreatedAt.
	if isTaskBlobRetentionActive(domain.Task{
		Status:      domain.StatusDone,
		CompletedAt: &zeroTime,
		CreatedAt:   now.Add(-10 * 24 * time.Hour),
	}, now) {
		t.Fatalf("expected StatusDone task with zero CompletedAt/UpdatedAt and CreatedAt 10d ago to NOT retain blobs")
	}

	// 2. Integration check with Engine.reclaimArchivedTaskBlobs on store tasks.
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	eng := NewEngine(EngineOptions{
		Store:   st,
		NowFunc: func() time.Time { return now },
	})

	if err := st.SaveTask(ctx, domain.Task{
		ID:               "t-old-done-bumped",
		SyncKey:          "local:t-old-done-bumped",
		Source:           domain.SourceLocal,
		Title:            "Old Done Task With Bumped UpdatedAt",
		Status:           domain.StatusDone,
		CompletedAt:      &oldCompleted,
		CreatedAt:        now.Add(-40 * 24 * time.Hour),
		UpdatedAt:        now.Add(-1 * time.Minute),
		ScreenBlobSHA256: "sha-old-screen",
		StepsBlobSHA256:  "sha-old-steps",
		SourceMedia: []domain.SourceMedia{
			{ID: "m1", Name: "img.png", Kind: "image", LocalPath: "/tmp/img.png", BlobSHA256: "sha-old-media"},
		},
	}); err != nil {
		t.Fatalf("SaveTask old done: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:               "t-recent-done",
		SyncKey:          "local:t-recent-done",
		Source:           domain.SourceLocal,
		Title:            "Recent Done Task",
		Status:           domain.StatusDone,
		CompletedAt:      &recentCompleted,
		CreatedAt:        now.Add(-10 * 24 * time.Hour),
		UpdatedAt:        now.Add(-1 * time.Minute),
		ScreenBlobSHA256: "sha-recent-screen",
		SourceMedia: []domain.SourceMedia{
			{ID: "m2", Name: "img2.png", Kind: "image", LocalPath: "/tmp/img2.png", BlobSHA256: "sha-recent-media"},
		},
	}); err != nil {
		t.Fatalf("SaveTask recent done: %v", err)
	}

	reclaimed := eng.reclaimArchivedTaskBlobs(ctx)
	if reclaimed != 1 {
		t.Fatalf("expected exactly 1 old done task reclaimed, got %d", reclaimed)
	}

	oldAfter, err := st.GetTask(ctx, "t-old-done-bumped")
	if err != nil {
		t.Fatalf("GetTask old: %v", err)
	}
	if oldAfter.ScreenBlobSHA256 != "" || oldAfter.StepsBlobSHA256 != "" || oldAfter.SourceMedia[0].BlobSHA256 != "" {
		t.Fatalf("expected all blob refs cleared on old done task, got screen=%q steps=%q media=%q",
			oldAfter.ScreenBlobSHA256, oldAfter.StepsBlobSHA256, oldAfter.SourceMedia[0].BlobSHA256)
	}
	if oldAfter.SourceMedia[0].LocalPath != "/tmp/img.png" {
		t.Fatalf("expected LocalPath preserved, got %q", oldAfter.SourceMedia[0].LocalPath)
	}

	recentAfter, err := st.GetTask(ctx, "t-recent-done")
	if err != nil {
		t.Fatalf("GetTask recent: %v", err)
	}
	if recentAfter.ScreenBlobSHA256 != "sha-recent-screen" || recentAfter.SourceMedia[0].BlobSHA256 != "sha-recent-media" {
		t.Fatalf("expected recent done task blobs preserved, got screen=%q media=%q",
			recentAfter.ScreenBlobSHA256, recentAfter.SourceMedia[0].BlobSHA256)
	}
}

func TestWave12ResolveMachineCloneNewHostDisablesSyncSetting(t *testing.T) {
	ctx := context.Background()
	mb := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return mb, nil
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	eng := NewEngine(EngineOptions{Store: st, MailboxFactory: factory})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	oldHostID := eng.SelfHostID()

	if _, err := eng.ResolveMachineClone(ctx, "new_host"); err != nil {
		t.Fatalf("ResolveMachineClone(new_host): %v", err)
	}

	cfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if cfg.EffectiveSyncConfig().Enabled {
		t.Fatalf("expected Sync.Enabled == false persisted in AppSettings after ResolveMachineClone(new_host)")
	}
	meta, err := st.GetSyncSpaceMeta(ctx)
	if err != nil {
		t.Fatalf("GetSyncSpaceMeta: %v", err)
	}
	if meta != nil {
		t.Fatalf("expected sync_space_meta cleared after ResolveMachineClone(new_host), got %+v", meta)
	}
	ident, err := st.GetConnectHostIdentity(ctx)
	if err != nil || ident == nil {
		t.Fatalf("GetConnectHostIdentity: err=%v ident=%v", err, ident)
	}
	if ident.HostID == "" || ident.HostID == oldHostID {
		t.Fatalf("expected newly minted HostID distinct from %s, got %s", oldHostID, ident.HostID)
	}
}

func TestWave12CompactSnapshotOnlyAndCompactAndGCNowLeaseSkip(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	mb := mailbox.NewMemoryMailbox(true)
	mb.SetQuota(10 * 1024 * 1024)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return mb, nil
	}

	stA, err := store.Open(filepath.Join(t.TempDir(), "host-a"))
	if err != nil {
		t.Fatalf("Open stA: %v", err)
	}
	defer stA.Close()

	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: nowFn})
	if err := engA.Init(ctx); err != nil {
		t.Fatalf("Init A: %v", err)
	}
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	// Create an old archived task referencing a blob AND plant an unreferenced orphan blob.
	oldCompleted := now.Add(-30 * 24 * time.Hour)
	archivedSHA, err := engA.UploadBlobBytes(ctx, []byte(strings.Repeat("ARCHIVED-TASK-BLOB-", 100)))
	if err != nil {
		t.Fatalf("UploadBlobBytes archived: %v", err)
	}
	orphanSHA, err := engA.UploadBlobBytes(ctx, []byte(strings.Repeat("ORPHAN-SNAP-ONLY-", 100)))
	if err != nil {
		t.Fatalf("UploadBlobBytes orphan: %v", err)
	}
	if err := stA.SaveTask(ctx, domain.Task{
		ID:               "t-old-archived",
		SyncKey:          "local:t-old-archived",
		Source:           domain.SourceLocal,
		Title:            "Old Archived Task",
		Status:           domain.StatusDone,
		CompletedAt:      &oldCompleted,
		CreatedAt:        now.Add(-40 * 24 * time.Hour),
		UpdatedAt:        now.Add(-5 * time.Minute),
		ScreenBlobSHA256: archivedSHA,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// Advance clock by 2 hours so orphan blob is past 1h GC cutoff.
	nowMu.Lock()
	now = time.Now().UTC().Add(2 * time.Hour)
	nowMu.Unlock()

	// 1. CompactSnapshotOnly reclaims archived task blobs, flushes ops, compacts snapshot,
	//    returns {"ok": true, "reclaimedTasks": 1}, and does NOT run OrphanBlobGC!
	snapRes, err := engA.CompactSnapshotOnly(ctx)
	if err != nil {
		t.Fatalf("CompactSnapshotOnly: %v", err)
	}
	if snapRes["ok"] != true || snapRes["reclaimedTasks"] != 1 {
		t.Fatalf("unexpected CompactSnapshotOnly result: %+v", snapRes)
	}
	if pending, err := stA.CountPendingSyncOps(ctx); err != nil || pending != 0 {
		t.Fatalf("expected pending sync ops flushed by CompactSnapshotOnly, pending=%d err=%v", pending, err)
	}
	// Orphan blob MUST still exist because CompactSnapshotOnly does NOT run OrphanBlobGC.
	if _, _, err := mb.Get(ctx, "blobs/"+orphanSHA+".enc"); err != nil {
		t.Fatalf("expected orphan blob preserved by CompactSnapshotOnly (no GC), got err=%v", err)
	}

	// 2. Simulate another host holding the worker:blob_gc lease.
	engA.mu.RLock()
	otherLM := NewLeaseManager(mb, engA.meta.SpaceID, engA.meta.GroupEpoch, "other-host-id", "Other-PC", engA.subkeys, NewClock("other-host-id", nowFn))
	engA.mu.RUnlock()
	otherLM.SetNowFunc(nowFn)
	leaseHandle, err := otherLM.Acquire(ctx, "worker:blob_gc", "other-holder", 5*time.Minute)
	if err != nil || leaseHandle == nil {
		t.Fatalf("Acquire worker:blob_gc by other host failed: handle=%v err=%v", leaseHandle, err)
	}
	defer func() { _ = otherLM.Release(ctx, leaseHandle) }()

	// Plant another old done task so CompactAndGCNow also exercises reclaimArchivedTaskBlobs -> FlushPendingOps.
	if err := stA.SaveTask(ctx, domain.Task{
		ID:               "t-old-archived-2",
		SyncKey:          "local:t-old-archived-2",
		Source:           domain.SourceLocal,
		Title:            "Old Archived Task 2",
		Status:           domain.StatusDone,
		CompletedAt:      &oldCompleted,
		CreatedAt:        now.Add(-40 * 24 * time.Hour),
		UpdatedAt:        now.Add(-5 * time.Minute),
		ScreenBlobSHA256: archivedSHA,
	}); err != nil {
		t.Fatalf("SaveTask 2: %v", err)
	}

	res, err := engA.CompactAndGCNow(ctx)
	if err != nil {
		t.Fatalf("CompactAndGCNow while lease held by peer: %v", err)
	}
	if pending, err := stA.CountPendingSyncOps(ctx); err != nil || pending != 0 {
		t.Fatalf("expected pending sync ops flushed by CompactAndGCNow, pending=%d err=%v", pending, err)
	}
	if res["gcSkipped"] != true {
		t.Fatalf("expected gcSkipped=true when worker:blob_gc lease is held by another host, got %+v", res)
	}
	wantMsg := "其他设备正在执行孤立附件清理，已先完成快照压缩，请稍后再试"
	if res["message"] != wantMsg {
		t.Fatalf("expected message=%q, got %q", wantMsg, res["message"])
	}
	// Because GC was skipped, orphan blob must still be untouched.
	if _, _, err := mb.Get(ctx, "blobs/"+orphanSHA+".enc"); err != nil {
		t.Fatalf("expected orphan blob untouched when GC lease skipped, got err=%v", err)
	}
}
