package sync

import (
	"context"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func TestWave44MigrateMailboxHeldLeasesAndStateConsistency(t *testing.T) {
	ctx := context.Background()
	mb1 := mailbox.NewMemoryMailbox(true)
	mb2 := mailbox.NewMemoryMailbox(true)

	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		if cfg.MailboxKind == domain.SyncMailboxWebDAV {
			return mb2, nil
		}
		return mb1, nil
	}

	fixedNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return fixedNow }

	// Host A creates space on mb1 (Relay).
	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open A: %v", err)
	}
	t.Cleanup(func() { _ = stA.Close() })

	engA := NewEngine(EngineOptions{
		Store:          stA,
		MailboxFactory: factory,
		NowFunc:        nowFn,
	})
	if err := engA.Init(ctx); err != nil {
		t.Fatalf("engA.Init: %v", err)
	}
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mb1-relay.local",
	}); err != nil {
		t.Fatalf("engA.CreateSpace: %v", err)
	}

	// Host B joins the same space on mb1.
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open B: %v", err)
	}
	t.Cleanup(func() { _ = stB.Close() })

	engB := NewEngine(EngineOptions{
		Store:          stB,
		MailboxFactory: factory,
		NowFunc:        nowFn,
	})
	if err := engB.Init(ctx); err != nil {
		t.Fatalf("engB.Init: %v", err)
	}
	if err := engB.ensureHostIdentity(ctx); err != nil {
		t.Fatalf("engB.ensureHostIdentity: %v", err)
	}
	engB.mu.RLock()
	bMember := domain.SyncGroupMember{
		HostID:       engB.hostID,
		HostName:     "Host-B",
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       connectproto.EncodeB64(engB.hostPub),
		X25519PubKey: connectproto.EncodeB64(engB.hostXPriv.PublicKey().Bytes()),
	}
	engB.mu.RUnlock()
	if _, err := engA.ApproveJoinMember(ctx, bMember); err != nil {
		t.Fatalf("engA.ApproveJoinMember: %v", err)
	}
	pairSess, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("engA.StartPairing: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatalf("engB.JoinSpace: %v", err)
	}

	// Simulate a stale migration pointer before migrating so we verify it gets cleared.
	engA.mu.Lock()
	engA.migratedToURL = "http://stale-migration-target.local"
	engA.mu.Unlock()

	// Host A acquires both an active task lease and an active worker lease on mb1.
	const taskLeaseName = "task:wave44_migrate_task"
	const workerLeaseName = "worker:dingtalk_intake"

	taskTok, ok, err := engA.AcquireLease(ctx, taskLeaseName, "run-task-1", 2*time.Minute)
	if err != nil || !ok || taskTok == nil {
		t.Fatalf("AcquireLease(task) failed: tok=%v ok=%v err=%v", taskTok, ok, err)
	}
	workerTok, ok, err := engA.AcquireLease(ctx, workerLeaseName, "run-worker-1", 2*time.Minute)
	if err != nil || !ok || workerTok == nil {
		t.Fatalf("AcquireLease(worker) failed: tok=%v ok=%v err=%v", workerTok, ok, err)
	}

	// Confirm leases exist on mb1 prior to migration.
	if _, _, err := mb1.Get(ctx, taskTok.ObjectKey); err != nil {
		t.Fatalf("expected task lease on mb1 before migration: %v", err)
	}
	if _, _, err := mb1.Get(ctx, workerTok.ObjectKey); err != nil {
		t.Fatalf("expected worker lease on mb1 before migration: %v", err)
	}

	// Migrate Host A from mb1 (Relay) -> mb2 (WebDAV).
	fixedNow = fixedNow.Add(5 * time.Second)
	stMig, err := engA.MigrateMailbox(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxWebDAV,
		WebDAVURL:   "http://mb2-webdav.local/dav",
	})
	if err != nil {
		t.Fatalf("engA.MigrateMailbox: %v", err)
	}

	// (3) Verify e.meta.MailboxKind, Status(ctx), migratedToURL, and groupETag match mb2.
	_, mb2GroupETag, err := mb2.Get(ctx, "group.json")
	if err != nil || mb2GroupETag == "" {
		t.Fatalf("mb2.Get(group.json) failed: etag=%q err=%v", mb2GroupETag, err)
	}
	engA.mu.RLock()
	metaKind := engA.meta.MailboxKind
	metaUpdatedAt := engA.meta.UpdatedAt
	gotGroupETag := engA.groupETag
	gotMigratedToURL := engA.migratedToURL
	hostAID := engA.hostID
	engA.mu.RUnlock()

	if metaKind != domain.SyncMailboxWebDAV {
		t.Fatalf("e.meta.MailboxKind = %q, want %q", metaKind, domain.SyncMailboxWebDAV)
	}
	if !metaUpdatedAt.Equal(fixedNow) {
		t.Fatalf("e.meta.UpdatedAt = %v, want %v", metaUpdatedAt, fixedNow)
	}
	if gotMigratedToURL != "" {
		t.Fatalf("e.migratedToURL = %q, want empty", gotMigratedToURL)
	}
	if gotGroupETag != mb2GroupETag {
		t.Fatalf("e.groupETag = %q, want mb2 group.json ETag %q", gotGroupETag, mb2GroupETag)
	}
	if stMig.MailboxKind != domain.SyncMailboxWebDAV || stMig.MailboxMigratedTo != "" {
		t.Fatalf("MigrateMailbox returned status mismatch: kind=%q migratedTo=%q", stMig.MailboxKind, stMig.MailboxMigratedTo)
	}
	stLive := engA.Status(ctx)
	if stLive.MailboxKind != domain.SyncMailboxWebDAV || stLive.MailboxMigratedTo != "" {
		t.Fatalf("Status(ctx) mismatch: kind=%q migratedTo=%q", stLive.MailboxKind, stLive.MailboxMigratedTo)
	}
	persistedMeta, err := stA.GetSyncSpaceMeta(ctx)
	if err != nil || persistedMeta == nil || persistedMeta.MailboxKind != domain.SyncMailboxWebDAV || !persistedMeta.UpdatedAt.Equal(metaUpdatedAt) {
		t.Fatalf("persisted space meta mismatch: meta=%+v err=%v wantUpdatedAt=%v", persistedMeta, err, metaUpdatedAt)
	}

	// Confirm old leases were best-effort cleaned from mb1.
	if _, _, err := mb1.Get(ctx, taskTok.ObjectKey); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected task lease cleaned from mb1, got err=%v", err)
	}
	if _, _, err := mb1.Get(ctx, workerTok.ObjectKey); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected worker lease cleaned from mb1, got err=%v", err)
	}

	// (1) Point Host B at mb2 and assert Host B sees LeaseHeldError for both task & worker leases.
	engB.mu.Lock()
	engB.mb = mb2
	engB.leases = engB.newLeaseManager(mb2, engB.meta.SpaceID, engB.meta.GroupEpoch, engB.hostID, engB.hostName, engB.subkeys, engB.clock)
	engB.mu.Unlock()

	for _, name := range []string{taskLeaseName, workerLeaseName} {
		tokB, okB, errB := engB.AcquireLease(ctx, name, "run-b", time.Minute)
		var held *LeaseHeldError
		if okB || tokB != nil || !errors.As(errB, &held) {
			t.Fatalf("Host B AcquireLease(%q) on mb2: expected LeaseHeldError, got tok=%v ok=%v err=%v", name, tokB, okB, errB)
		}
		if held.Holder.OwnerHostID != hostAID {
			t.Fatalf("LeaseHeldError(%q) holder=%q, want Host A %q", name, held.Holder.OwnerHostID, hostAID)
		}
	}

	// (2) RenewLease on Host A succeeds on mb2 for both task & worker leases.
	fixedNow = fixedNow.Add(20 * time.Second)
	if err := engA.RenewLease(ctx, taskTok, 3*time.Minute); err != nil {
		t.Fatalf("RenewLease(task) on mb2 failed: %v", err)
	}
	if err := engA.RenewLease(ctx, workerTok, 3*time.Minute); err != nil {
		t.Fatalf("RenewLease(worker) on mb2 failed: %v", err)
	}

	engA.mu.RLock()
	lmA := engA.leases
	engA.mu.RUnlock()
	for _, name := range []string{taskLeaseName, workerLeaseName} {
		p, etag, exists, iErr := lmA.Inspect(ctx, name)
		if iErr != nil || !exists || etag == "" {
			t.Fatalf("Inspect(%q) on mb2 after renew failed: exists=%v etag=%q err=%v", name, exists, etag, iErr)
		}
		if p.OwnerHostID != hostAID {
			t.Fatalf("Inspect(%q) owner=%q, want %q", name, p.OwnerHostID, hostAID)
		}
		if p.ExpiresAtMs < fixedNow.Add(2*time.Minute).UnixMilli() {
			t.Fatalf("Inspect(%q) expiry not extended on mb2: got %d", name, p.ExpiresAtMs)
		}
	}
}
