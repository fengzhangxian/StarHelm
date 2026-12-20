package sync

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func newWave22TestEngine(t *testing.T, mb mailbox.SyncMailbox) (*store.Store, *Engine) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	eng := NewEngine(EngineOptions{
		Store: st,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return mb, nil
		},
	})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("eng.Init: %v", err)
	}
	if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	return st, eng
}

func TestWave22ReleaseLeaseOwnershipVerification(t *testing.T) {
	ctx := context.Background()
	mb := mailbox.NewMemoryMailbox(true)
	_, eng := newWave22TestEngine(t, mb)

	const logicalName = "task:wave22_lease_owner"

	// 1. Acquire initial lease and confirm ClaimID + ETag are populated.
	tok1, ok, err := eng.AcquireLease(ctx, logicalName, "run-1", 60*time.Second)
	if err != nil || !ok || tok1 == nil {
		t.Fatalf("AcquireLease #1 failed: tok=%v ok=%v err=%v", tok1, ok, err)
	}
	if tok1.ClaimID == "" || tok1.ETag == "" {
		t.Fatalf("expected non-empty ClaimID and ETag on tok1, got %+v", tok1)
	}

	// 2. Re-acquire the same logical lease on this host (simulating a newer run taking over).
	tok2, ok, err := eng.AcquireLease(ctx, logicalName, "run-2", 60*time.Second)
	if err != nil || !ok || tok2 == nil {
		t.Fatalf("AcquireLease #2 failed: tok=%v ok=%v err=%v", tok2, ok, err)
	}
	if tok2.ClaimID == "" || tok2.ClaimID == tok1.ClaimID {
		t.Fatalf("expected distinct ClaimID for tok2, got tok1=%q tok2=%q", tok1.ClaimID, tok2.ClaimID)
	}

	// 3. Releasing with stale tok1 (mismatched ClaimID) MUST be a no-op locally and remotely.
	if err := eng.ReleaseLease(ctx, tok1); err != nil {
		t.Fatalf("ReleaseLease(stale ClaimID) returned error: %v", err)
	}
	eng.mu.RLock()
	held := eng.heldLeases[logicalName]
	lm := eng.leases
	eng.mu.RUnlock()
	if held == nil || held.Payload.ClaimID != tok2.ClaimID {
		t.Fatalf("stale ClaimID release dropped newer held lease: held=%+v want ClaimID=%q", held, tok2.ClaimID)
	}
	payload, _, exists, err := lm.Inspect(ctx, logicalName)
	if err != nil || !exists || payload.ClaimID != tok2.ClaimID {
		t.Fatalf("stale ClaimID release dropped remote mailbox lease: exists=%v payload=%+v err=%v", exists, payload, err)
	}

	// 4. Releasing with empty ClaimID and mismatched ETag MUST also be a no-op.
	staleETagTok := &domain.SyncLeaseToken{
		LogicalName: logicalName,
		ETag:        "mismatched-etag",
	}
	if err := eng.ReleaseLease(ctx, staleETagTok); err != nil {
		t.Fatalf("ReleaseLease(stale ETag) returned error: %v", err)
	}
	eng.mu.RLock()
	held = eng.heldLeases[logicalName]
	eng.mu.RUnlock()
	if held == nil || held.Payload.ClaimID != tok2.ClaimID {
		t.Fatalf("stale ETag release dropped newer held lease: held=%+v", held)
	}
	payload, _, exists, err = lm.Inspect(ctx, logicalName)
	if err != nil || !exists || payload.ClaimID != tok2.ClaimID {
		t.Fatalf("stale ETag release dropped remote mailbox lease: exists=%v payload=%+v err=%v", exists, payload, err)
	}

	// 5. Releasing with matching ClaimID succeeds (even if ETag differs due to a renewal).
	matchingClaimTok := &domain.SyncLeaseToken{
		LogicalName: logicalName,
		ClaimID:     tok2.ClaimID,
		ETag:        "outdated-etag-after-renew",
	}
	if err := eng.ReleaseLease(ctx, matchingClaimTok); err != nil {
		t.Fatalf("ReleaseLease(matching ClaimID) returned error: %v", err)
	}
	eng.mu.RLock()
	held = eng.heldLeases[logicalName]
	eng.mu.RUnlock()
	if held != nil {
		t.Fatalf("expected heldLeases entry deleted after matching ClaimID release, got %+v", held)
	}
	if _, _, exists, err := lm.Inspect(ctx, logicalName); err != nil || exists {
		t.Fatalf("expected remote lease deleted after matching ClaimID release: exists=%v err=%v", exists, err)
	}

	// 6. Releasing with empty ClaimID and matching ETag succeeds.
	tok3, ok, err := eng.AcquireLease(ctx, logicalName, "run-3", 60*time.Second)
	if err != nil || !ok || tok3 == nil {
		t.Fatalf("AcquireLease #3 failed: tok=%v ok=%v err=%v", tok3, ok, err)
	}
	if err := eng.ReleaseLease(ctx, &domain.SyncLeaseToken{
		LogicalName: logicalName,
		ETag:        tok3.ETag,
	}); err != nil {
		t.Fatalf("ReleaseLease(matching ETag) returned error: %v", err)
	}
	if eng.IsLeaseHeldBySelf(logicalName) {
		t.Fatalf("expected lease not held locally after matching ETag release")
	}
	if _, _, exists, err := lm.Inspect(ctx, logicalName); err != nil || exists {
		t.Fatalf("expected remote lease deleted after matching ETag release: exists=%v err=%v", exists, err)
	}

	// 7. Releasing with a synthetic LogicalName-only token (both ClaimID and ETag empty) remains compatible.
	tok4, ok, err := eng.AcquireLease(ctx, logicalName, "run-4", 60*time.Second)
	if err != nil || !ok || tok4 == nil {
		t.Fatalf("AcquireLease #4 failed: tok=%v ok=%v err=%v", tok4, ok, err)
	}
	if err := eng.ReleaseLease(ctx, &domain.SyncLeaseToken{LogicalName: logicalName}); err != nil {
		t.Fatalf("ReleaseLease(LogicalName-only) returned error: %v", err)
	}
	if eng.IsLeaseHeldBySelf(logicalName) {
		t.Fatalf("expected lease not held locally after LogicalName-only release")
	}
	if _, _, exists, err := lm.Inspect(ctx, logicalName); err != nil || exists {
		t.Fatalf("expected remote lease deleted after LogicalName-only release: exists=%v err=%v", exists, err)
	}
}

func TestWave22DownloadWorkspaceDeltaKeyValidationAndSHA256(t *testing.T) {
	ctx := context.Background()
	mb := mailbox.NewMemoryMailbox(true)
	_, eng := newWave22TestEngine(t, mb)

	// 1. Reject invalid / path-traversal blobSHA256 values before touching mailbox.
	invalidHashes := []string{
		"",
		"../evil",
		"../../meta",
		"not-a-hex-hash",
		strings.Repeat("z", 64),
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
	}
	for _, bad := range invalidHashes {
		if _, err := eng.DownloadWorkspaceDelta(ctx, bad); err == nil {
			t.Fatalf("expected DownloadWorkspaceDelta(%q) to fail, got nil error", bad)
		}
	}

	// 2. Prepare a valid encrypted workspace delta blob.
	wantBundle := &domain.WorkspaceDeltaBundle{
		Version:         1,
		RepoCanonicalID: "repo-wave22",
		BranchName:      "main",
		BaseCommitSHA:   strings.Repeat("1", 40),
		TrackedDiff:     "diff --git a/a.txt b/a.txt\n",
	}
	encoded, err := EncodeWorkspaceDelta(wantBundle)
	if err != nil {
		t.Fatalf("EncodeWorkspaceDelta: %v", err)
	}
	sum := sha256.Sum256(encoded)
	validHash := hex.EncodeToString(sum[:])

	eng.mu.RLock()
	meta := *eng.meta
	sub := eng.subkeys
	eng.mu.RUnlock()

	putEncryptedBlob := func(hashHex string, plaintext []byte) {
		t.Helper()
		objKey := "blobs/" + hashHex + ".enc"
		ct, encErr := EncryptObject(sub.BlobKey, meta.SpaceID, meta.GroupEpoch, "blob", objKey, plaintext)
		if encErr != nil {
			t.Fatalf("EncryptObject(%s): %v", objKey, encErr)
		}
		if _, putErr := mb.Put(ctx, objKey, ct); putErr != nil {
			t.Fatalf("mb.Put(%s): %v", objKey, putErr)
		}
	}
	putEncryptedBlob(validHash, encoded)

	// 3. Uppercase valid SHA-256 (with surrounding whitespace) must normalize and succeed.
	gotBundle, err := eng.DownloadWorkspaceDelta(ctx, "  "+strings.ToUpper(validHash)+"  ")
	if err != nil {
		t.Fatalf("DownloadWorkspaceDelta(uppercase valid hash) failed: %v", err)
	}
	if gotBundle.RepoCanonicalID != wantBundle.RepoCanonicalID || gotBundle.TrackedDiff != wantBundle.TrackedDiff {
		t.Fatalf("downloaded bundle mismatch: got=%+v want=%+v", gotBundle, wantBundle)
	}

	// 4. Validly encrypted payload under a mismatched blobSHA256 must fail post-decrypt SHA-256 verification.
	wrongHash := strings.Repeat("b", 64)
	if wrongHash == validHash {
		wrongHash = strings.Repeat("c", 64)
	}
	putEncryptedBlob(wrongHash, encoded)

	if _, err := eng.DownloadWorkspaceDelta(ctx, wrongHash); err == nil {
		t.Fatalf("expected DownloadWorkspaceDelta to reject decrypted SHA-256 mismatch")
	} else if !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got: %v", err)
	}
}

type cancelOnBlobGetMailbox struct {
	*mailbox.MemoryMailbox
	cancel func()
}

func (m *cancelOnBlobGetMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, "blobs/") {
		if m.cancel != nil {
			m.cancel()
		}
		return nil, "", context.Canceled
	}
	return m.MemoryMailbox.Get(ctx, key)
}

func (m *cancelOnBlobGetMailbox) Delete(ctx context.Context, key, ifMatch string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.MemoryMailbox.Delete(ctx, key, ifMatch)
}

func TestWave22HandoffTaskToLocalReleasesLeaseWithDetachedContext(t *testing.T) {
	baseMB := mailbox.NewMemoryMailbox(true)
	handoffCtx, cancelHandoff := context.WithCancel(context.Background())
	defer cancelHandoff()

	wrappedMB := &cancelOnBlobGetMailbox{
		MemoryMailbox: baseMB,
		cancel:        cancelHandoff,
	}
	st, eng := newWave22TestEngine(t, wrappedMB)
	setupCtx := context.Background()

	now := time.Now().UTC()
	task := domain.Task{
		ID:          "task-wave22-handoff",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org1",
		ExternalID:  "YX-WAVE22-HANDOFF",
		Title:       "Handoff detached release test",
		Status:      domain.StatusNeedsMe,
		OwnerHostID: "remote-host-other",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(setupCtx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	syncKey := TaskSyncKey(task)
	const repoID = "repo-wave22-handoff"
	if err := st.UpsertLocalRepoMapping(setupCtx, domain.LocalRepoMapping{
		RepoCanonicalID: repoID,
		RepoName:        "starhelm",
		LocalPath:       t.TempDir(),
	}); err != nil {
		t.Fatalf("UpsertLocalRepoMapping: %v", err)
	}
	if err := st.UpsertTaskRun(setupCtx, domain.TaskRunProjection{
		RunID:           "run-remote-1",
		SyncKey:         syncKey,
		OwnerHostID:     "remote-host-other",
		Status:          domain.StatusNeedsMe,
		RepoCanonicalID: repoID,
		RepoName:        "starhelm",
		DeltaBlobSHA256: strings.Repeat("a", 64),
		HeartbeatAt:     now,
		UpdatedAt:       now,
	}); err != nil {
		t.Fatalf("UpsertTaskRun: %v", err)
	}

	_, _, err := eng.HandoffTaskToLocal(handoffCtx, task.ID)
	if err == nil {
		t.Fatalf("expected HandoffTaskToLocal to fail when blob download cancels context")
	}
	if handoffCtx.Err() == nil {
		t.Fatalf("expected handoffCtx to be canceled during blob download")
	}

	logicalName := "task:" + TaskSyncKey(task)
	if eng.IsLeaseHeldBySelf(logicalName) {
		t.Fatalf("expected local lease %q to be released even after handoffCtx cancellation", logicalName)
	}
	eng.mu.RLock()
	lm := eng.leases
	eng.mu.RUnlock()
	if _, _, exists, inspectErr := lm.Inspect(setupCtx, logicalName); inspectErr != nil || exists {
		t.Fatalf("expected remote lease %q to be released via detached context: exists=%v err=%v", logicalName, exists, inspectErr)
	}
}
