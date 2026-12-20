package sync

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func TestLeaseObjectKeyEpochIndependentAndRotatesOnNewKey(t *testing.T) {
	ek1, err := GenerateEpochMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	ek2, err := GenerateEpochMasterKey()
	if err != nil {
		t.Fatal(err)
	}

	sub1, err := DeriveEpochSubkeys(ek1, "space-lease-p05", 1)
	if err != nil {
		t.Fatal(err)
	}
	sub2, err := DeriveEpochSubkeys(ek1, "space-lease-p05", 2)
	if err != nil {
		t.Fatal(err)
	}
	sub3, err := DeriveEpochSubkeys(ek1, "space-lease-p05", 3)
	if err != nil {
		t.Fatal(err)
	}
	subRot, err := DeriveEpochSubkeys(ek2, "space-lease-p05", 4)
	if err != nil {
		t.Fatal(err)
	}

	k1 := LeaseObjectKey(sub1.LeasePathKey, "task:yunxiao:org1:TASK-42")
	k2 := LeaseObjectKey(sub2.LeasePathKey, "task:yunxiao:org1:TASK-42")
	k3 := LeaseObjectKey(sub3.LeasePathKey, "task:yunxiao:org1:TASK-42")
	if k1 != k2 || k2 != k3 {
		t.Fatalf("P0-5: same-key epoch bump changed LeaseObjectKey: ep1=%s ep2=%s ep3=%s", k1, k2, k3)
	}
	if !bytes.Equal(sub1.MetaKey, sub1.LeasePathKey) || LeaseObjectKey(sub2.MetaKey, "task:yunxiao:org1:TASK-42") != k1 {
		t.Fatalf("P0-5: MetaKey must match epoch-independent LeasePathKey for LeaseManager compatibility")
	}
	kRot := LeaseObjectKey(subRot.LeasePathKey, "task:yunxiao:org1:TASK-42")
	if kRot == k1 {
		t.Fatalf("P0-5: expected LeaseObjectKey to rotate on new EpochMasterKey, still got %s", kRot)
	}

	// End-to-end: Host A holds a lease across ApproveJoinMember (same-key epoch bump);
	// Host B joins at epoch 2 and MUST see the lease as held by A (no split-brain).
	ctx := context.Background()
	tmp := t.TempDir()
	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	stA, err := store.Open(filepath.Join(tmp, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Close()
	stB, err := store.Open(filepath.Join(tmp, "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer stB.Close()

	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	engB := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"}); err != nil {
		t.Fatal(err)
	}
	tok, ok, err := engA.AcquireLease(ctx, "task:shared-work-1", "run-a", 90*time.Second)
	if err != nil || !ok || tok == nil {
		t.Fatalf("Host A AcquireLease failed: ok=%v err=%v", ok, err)
	}

	joinID, err := engB.GetJoinIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	memB, err := ParseSyncJoinRequest(joinID.RequestCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engA.ApproveJoinMember(ctx, memB); err != nil {
		t.Fatalf("ApproveJoinMember failed: %v", err)
	}
	if !engA.IsLeaseHeldBySelf("task:shared-work-1") {
		t.Fatal("Host A lost active lease in memory after ApproveJoinMember")
	}
	pair, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engB.JoinSpace(ctx, pair.PairURI, "merge"); err != nil {
		t.Fatalf("JoinSpace failed: %v", err)
	}
	_, bWon, bErr := engB.AcquireLease(ctx, "task:shared-work-1", "run-b", 90*time.Second)
	if bWon || bErr == nil {
		t.Fatalf("P0-5 split-brain! Host B acquired lease already held by Host A across same-key epoch bump (won=%v err=%v)", bWon, bErr)
	}
}

type failingGCMailbox struct {
	mailbox.SyncMailbox
	failListHosts bool
	failGetPrefix string
	deletes       atomic.Int32
}

func (f *failingGCMailbox) List(ctx context.Context, prefix string) ([]mailbox.MailboxObject, error) {
	if f.failListHosts && strings.HasPrefix(prefix, "hosts/") {
		return nil, errors.New("simulated hosts/ list outage")
	}
	return f.SyncMailbox.List(ctx, prefix)
}

func (f *failingGCMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	if f.failGetPrefix != "" && strings.HasPrefix(key, f.failGetPrefix) {
		return nil, "", errors.New("simulated snapshot get outage")
	}
	return f.SyncMailbox.Get(ctx, key)
}

func (f *failingGCMailbox) Delete(ctx context.Context, key, expectedETag string) error {
	if strings.HasPrefix(key, "blobs/") {
		f.deletes.Add(1)
	}
	return f.SyncMailbox.Delete(ctx, key, expectedETag)
}

func TestRunOrphanBlobGCFailsClosedOnErrors(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	baseMB := mailbox.NewMemoryMailbox(true)
	wrapMB := &failingGCMailbox{SyncMailbox: baseMB}
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return wrapMB, nil
	}

	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	st, err := store.Open(filepath.Join(tmp, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_ = st.SaveTask(ctx, domain.Task{ID: "t-gc-1", Source: domain.SourceLocal, Title: "GC Snap Task", Status: domain.StatusInbox})

	eng := NewEngine(EngineOptions{Store: st, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"}); err != nil {
		t.Fatal(err)
	}

	// Put an old (>45d) blob that WOULD be deleted if GC were not fail-closed.
	orphanHash := strings.Repeat("a", 64)
	if _, err := baseMB.Put(ctx, "blobs/"+orphanHash+".enc", []byte("ct")); err != nil {
		t.Fatal(err)
	}
	// Advance clock 45 days.
	now = now.Add(45 * 24 * time.Hour)

	// Case 1: List("hosts/") fails -> MUST fail closed and delete ZERO blobs.
	wrapMB.failListHosts = true
	if err := eng.RunOrphanBlobGC(ctx); err == nil {
		t.Fatal("P0-6: expected RunOrphanBlobGC to return error when List(hosts/) fails")
	}
	if wrapMB.deletes.Load() != 0 {
		t.Fatalf("P0-6: deleted %d blobs despite List(hosts/) error", wrapMB.deletes.Load())
	}

	// Case 2: Snapshot Get fails -> MUST fail closed and delete ZERO blobs.
	wrapMB.failListHosts = false
	wrapMB.failGetPrefix = "hosts/" + eng.SelfHostID() + "/snapshots/"
	if err := eng.RunOrphanBlobGC(ctx); err == nil {
		t.Fatal("P0-6: expected RunOrphanBlobGC to return error when snapshot Get fails")
	}
	if wrapMB.deletes.Load() != 0 {
		t.Fatalf("P0-6: deleted %d blobs despite snapshot Get error", wrapMB.deletes.Load())
	}

	// Case 3: Healthy mailbox -> sweeps the unreferenced >30d blob cleanly.
	wrapMB.failGetPrefix = ""
	if err := eng.RunOrphanBlobGC(ctx); err != nil {
		t.Fatalf("RunOrphanBlobGC healthy run failed: %v", err)
	}
	if wrapMB.deletes.Load() != 1 {
		t.Fatalf("expected 1 orphan blob deleted on healthy run, got %d", wrapMB.deletes.Load())
	}
}

func TestRevokeMemberReencryptsLiveBlobsAndPublishesProfile(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}

	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	stA, _ := store.Open(filepath.Join(tmp, "a"))
	defer stA.Close()
	stB, _ := store.Open(filepath.Join(tmp, "b"))
	defer stB.Close()
	stC, _ := store.Open(filepath.Join(tmp, "c"))
	defer stC.Close()

	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	engB := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	engC := NewEngine(EngineOptions{Store: stC, MailboxFactory: factory, NowFunc: func() time.Time { return now }})

	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"}); err != nil {
		t.Fatal(err)
	}

	// Join Host B (to be revoked) and Host C (surviving member).
	joinHost := func(eng *Engine) {
		jID, err := eng.GetJoinIdentity(ctx)
		if err != nil {
			t.Fatal(err)
		}
		mem, err := ParseSyncJoinRequest(jID.RequestCode)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := engA.ApproveJoinMember(ctx, mem); err != nil {
			t.Fatal(err)
		}
		pair, err := engA.StartPairing(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.JoinSpace(ctx, pair.PairURI, "merge"); err != nil {
			t.Fatal(err)
		}
	}
	joinHost(engB)
	joinHost(engC)

	// Upload a live referenced attachment blob and an orphaned unreferenced blob.
	livePlain := []byte("super-secret-attachment-content-after-revocation")
	liveSum := sha256.Sum256(livePlain)
	liveHash := hex.EncodeToString(liveSum[:])
	_ = stA.SaveTask(ctx, domain.Task{
		ID: "t-att-1", Source: domain.SourceLocal, Title: "Attachment Task", Status: domain.StatusInbox,
		CreatedAt: now, UpdatedAt: now,
	})
	if err := stA.SaveAttachment(ctx, domain.Attachment{
		ID: "att-1", TaskID: "t-att-1", Name: "secret.txt", MimeType: "text/plain",
		SizeBytes: int64(len(livePlain)), BlobSHA256: liveHash, CreatedAt: now,
	}); err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	if err := engA.UploadBlob(ctx, liveHash, livePlain); err != nil {
		t.Fatalf("UploadBlob live: %v", err)
	}
	orphanPlain := []byte("orphaned-blob-must-be-deleted")
	orphanSum := sha256.Sum256(orphanPlain)
	orphanHash := hex.EncodeToString(orphanSum[:])
	if err := engA.UploadBlob(ctx, orphanHash, orphanPlain); err != nil {
		t.Fatalf("UploadBlob orphan: %v", err)
	}

	// Snapshot Host B's old keys BEFORE revocation.
	engB.mu.RLock()
	oldBlobKey := append([]byte(nil), engB.subkeys.BlobKey...)
	spaceID := engB.meta.SpaceID
	engB.mu.RUnlock()

	// Host A revokes Host B.
	if _, err := engA.RevokeMember(ctx, engB.SelfHostID()); err != nil {
		t.Fatalf("RevokeMember failed: %v", err)
	}

	// 1) Orphan blob MUST be physically deleted from mailbox.
	if _, _, err := memMB.Get(ctx, "blobs/"+orphanHash+".enc"); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("P0-4: expected orphaned blob to be deleted on RevokeMember, got err=%v", err)
	}

	// 2) Live blob MUST be re-encrypted under new key so old key CANNOT decrypt it.
	reEncCT, _, err := memMB.Get(ctx, "blobs/"+liveHash+".enc")
	if err != nil {
		t.Fatalf("P0-4: live blob missing after RevokeMember: %v", err)
	}
	if _, decErr := decryptRawAESGCM(oldBlobKey, []byte(spaceID+"|blob|"+liveHash), reEncCT); decErr == nil {
		t.Fatal("P0-4: revoked member's old BlobKey still decrypted live blob after RevokeMember!")
	}

	// 3) Surviving Host C syncs, unwraps new epoch key, and cleanly decrypts live blob + Host A's profile.enc!
	if err := engC.SyncOnce(ctx); err != nil {
		t.Fatalf("surviving Host C SyncOnce failed: %v", err)
	}
	gotPlain, err := engC.DownloadBlob(ctx, liveHash)
	if err != nil {
		t.Fatalf("P0-4: surviving Host C failed to decrypt re-encrypted live blob: %v", err)
	}
	if !bytes.Equal(gotPlain, livePlain) {
		t.Fatalf("P0-4: decrypted live blob content mismatch: got %q", string(gotPlain))
	}
	engC.mu.RLock()
	_, hasAProfile := engC.peers[engA.SelfHostID()]
	engC.mu.RUnlock()
	if !hasAProfile {
		t.Fatal("P0-4: surviving Host C could not read Host A's re-published profile.enc after RevokeMember")
	}
}

func TestApplyFetchedGroupRefusesEpochAdvanceOnUnwrapFailure(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}

	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	stA, _ := store.Open(filepath.Join(tmp, "a"))
	defer stA.Close()
	stB, _ := store.Open(filepath.Join(tmp, "b"))
	defer stB.Close()

	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	engB := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"}); err != nil {
		t.Fatal(err)
	}
	jID, _ := engB.GetJoinIdentity(ctx)
	memB, _ := ParseSyncJoinRequest(jID.RequestCode)
	if _, err := engA.ApproveJoinMember(ctx, memB); err != nil {
		t.Fatal(err)
	}
	pair, _ := engA.StartPairing(ctx)
	if _, err := engB.JoinSpace(ctx, pair.PairURI, "merge"); err != nil {
		t.Fatal(err)
	}

	// Capture Host B's current epoch & key before corrupt group transition.
	engB.mu.RLock()
	origEpoch := engB.meta.GroupEpoch
	origKey := append([]byte(nil), engB.epochKey...)
	engB.mu.RUnlock()

	// Host A signs a valid epoch+1 group.json where Host B is still a member,
	// BUT Host B's wrapped epoch key is intentionally corrupted.
	curGrp, curETag, err := engA.fetchGroupFrom(ctx, memMB)
	if err != nil {
		t.Fatal(err)
	}
	badNext := *curGrp
	badNext.Epoch = curGrp.Epoch + 1
	badNext.WrappedEpochKeys = map[string]domain.WrappedEpochKey{
		engA.SelfHostID(): curGrp.WrappedEpochKeys[engA.SelfHostID()],
		engB.SelfHostID(): {
			EphemeralXPub: curGrp.WrappedEpochKeys[engB.SelfHostID()].EphemeralXPub,
			Nonce:         curGrp.WrappedEpochKeys[engB.SelfHostID()].Nonce,
			Ciphertext:    connectproto.EncodeB64([]byte("corrupted-ciphertext-bytes-1234567890")),
		},
	}
	if err := SignGroup(&badNext, engA.SelfHostID(), engA.hostPriv); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(badNext)
	if _, err := memMB.PutIfMatch(ctx, "group.json", raw, curETag); err != nil {
		t.Fatal(err)
	}

	// Host B refreshGroup MUST fail and MUST NOT advance e.group or e.meta!
	if err := engB.refreshGroup(ctx); err == nil {
		t.Fatal("P1-7: expected refreshGroup to fail when UnwrapEpochKey fails on epoch advance")
	}
	engB.mu.RLock()
	afterGroupEpoch := engB.group.Epoch
	afterMetaEpoch := engB.meta.GroupEpoch
	afterKey := append([]byte(nil), engB.epochKey...)
	engB.mu.RUnlock()
	if afterGroupEpoch != origEpoch || afterMetaEpoch != origEpoch || !bytes.Equal(afterKey, origKey) {
		t.Fatalf("P1-7: applyFetchedGroup mutated state on unwrap failure: origEpoch=%d groupEpoch=%d metaEpoch=%d", origEpoch, afterGroupEpoch, afterMetaEpoch)
	}
}

func TestNotifyRemoteChangesGatesStateChanged(t *testing.T) {
	var mu sync.Mutex
	var events []string
	eng := NewEngine(EngineOptions{
		EmitFn: func(ev string, _ any) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})

	// CodeReview-only change must NOT trigger full state:changed reload.
	eng.notifyRemoteChanges(context.Background(), store.RemoteSyncChangeSummary{
		Applied:            1,
		CodeReviewsChanged: true,
	})
	mu.Lock()
	got1 := append([]string(nil), events...)
	events = nil
	mu.Unlock()
	if len(got1) != 1 || got1[0] != "codereview:changed" {
		t.Fatalf("P1-14: expected only [codereview:changed], got %v", got1)
	}

	// Task change MUST emit state:changed.
	eng.notifyRemoteChanges(context.Background(), store.RemoteSyncChangeSummary{
		Applied:      1,
		TasksChanged: true,
	})
	mu.Lock()
	got2 := append([]string(nil), events...)
	mu.Unlock()
	if len(got2) != 1 || got2[0] != "state:changed" {
		t.Fatalf("P1-14: expected [state:changed], got %v", got2)
	}
}

func TestWebDAVPrefixBoundaryAndDepthInfinityCache(t *testing.T) {
	var infinityCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Depth") == "infinity" {
			infinityCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>/dav/spaces/sp1/hosts/h1.enc</d:href>
    <d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:getcontentlength>10</d:getcontentlength><d:getetag>"e1"</d:getetag></d:prop></d:propstat>
  </d:response>
  <d:response>
    <d:href>/dav/spaces/sp1/hosts_extra/leak.enc</d:href>
    <d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:getcontentlength>10</d:getcontentlength><d:getetag>"e2"</d:getetag></d:prop></d:propstat>
  </d:response>
</d:multistatus>`))
	}))
	defer srv.Close()

	wd := mailbox.NewWebDAVMailbox(srv.URL+"/dav", "sp1", "", "")
	objs1, err := wd.List(context.Background(), "hosts")
	if err != nil {
		t.Fatalf("WebDAV List #1: %v", err)
	}
	if len(objs1) != 1 || objs1[0].Key != "hosts/h1.enc" {
		t.Fatalf("P1-17: prefix boundary leak! expected only [hosts/h1.enc], got %+v", objs1)
	}
	_, err = wd.List(context.Background(), "hosts")
	if err != nil {
		t.Fatalf("WebDAV List #2: %v", err)
	}
	if infinityCalls.Load() != 1 {
		t.Fatalf("P1-17: expected Depth: infinity to be probed only once and cached, got %d calls", infinityCalls.Load())
	}
}

func TestSevenDayCompactionInitializesAndRunsAfterRestart(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}

	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	st, err := store.Open(filepath.Join(tmp, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	eng1 := NewEngine(EngineOptions{Store: st, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	if _, _, err := eng1.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"}); err != nil {
		t.Fatal(err)
	}
	meta1, err := st.GetSyncSpaceMeta(ctx)
	if err != nil || meta1 == nil || meta1.LastCompactionAt == nil || meta1.LastCompactionAt.IsZero() {
		t.Fatalf("P0-6: expected CreateSpace to initialize meta.LastCompactionAt, got %+v", meta1)
	}

	// Write a single low-volume task and flush it, then simulate restart 8 days later.
	_ = st.SaveTask(ctx, domain.Task{ID: "low-vol-1", Source: domain.SourceLocal, Title: "Low Volume", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now})
	if err := eng1.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	snapsBefore, _ := memMB.List(ctx, "hosts/"+eng1.SelfHostID()+"/snapshots/")

	now = now.Add(8 * 24 * time.Hour)
	eng2 := NewEngine(EngineOptions{Store: st, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	if err := eng2.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := eng2.SyncOnce(ctx); err != nil {
		t.Fatalf("SyncOnce after 8 days failed: %v", err)
	}
	snapsAfter, _ := memMB.List(ctx, "hosts/"+eng2.SelfHostID()+"/snapshots/")
	if len(snapsAfter) <= len(snapsBefore) {
		t.Fatalf("P0-6: expected 7-day compaction to upload a new snapshot after 8 days (before=%d after=%d)", len(snapsBefore), len(snapsAfter))
	}
}
