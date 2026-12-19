package sync

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func setupTwoEnginesWithSharedMemoryMailbox(t *testing.T, optsB func(*EngineOptions)) (*store.Store, *Engine, *store.Store, *Engine, *mailbox.MemoryMailbox) {
	t.Helper()
	ctx := context.Background()
	mb := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return mb, nil
	}

	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	t.Cleanup(func() { _ = stA.Close() })
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	t.Cleanup(func() { _ = stB.Close() })

	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory})
	if err := engA.Init(ctx); err != nil {
		t.Fatalf("engA.Init: %v", err)
	}
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	bOpts := EngineOptions{Store: stB, MailboxFactory: factory}
	if optsB != nil {
		optsB(&bOpts)
	}
	engB := NewEngine(bOpts)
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
		t.Fatalf("ApproveJoinMember: %v", err)
	}
	pairSess, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("StartPairing: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatalf("JoinSpace: %v", err)
	}
	return stA, engA, stB, engB, mb
}

func TestUploadDownloadBlobAndEnsureAttachmentLocalE2E(t *testing.T) {
	ctx := context.Background()
	stA, engA, stB, engB, mb := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	// 1. Direct UploadBlob / DownloadBlob AES-256-GCM encryption & integrity round-trip.
	payload := []byte("confidential attachment bytes for E2EE blob test 0123456789")
	sum := sha256.Sum256(payload)
	hashHex := hex.EncodeToString(sum[:])

	// Mismatched hash must fail.
	badHash := "0000000000000000000000000000000000000000000000000000000000000000"
	if err := engA.UploadBlob(ctx, badHash, payload); err == nil {
		t.Fatalf("expected UploadBlob to reject mismatched sha256")
	}
	if err := engA.UploadBlob(ctx, hashHex, payload); err != nil {
		t.Fatalf("UploadBlob: %v", err)
	}

	// Stored ciphertext in mailbox MUST NOT contain plaintext.
	rawCT, _, err := mb.Get(ctx, "blobs/"+hashHex+".enc")
	if err != nil {
		t.Fatalf("mailbox Get blob: %v", err)
	}
	if bytes.Contains(rawCT, []byte("confidential attachment")) {
		t.Fatalf("blob ciphertext leaked plaintext in blind mailbox!")
	}

	// Host B decrypts cleanly.
	gotPlain, err := engB.DownloadBlob(ctx, hashHex)
	if err != nil {
		t.Fatalf("DownloadBlob on B: %v", err)
	}
	if !bytes.Equal(gotPlain, payload) {
		t.Fatalf("decrypted blob mismatch: got %q want %q", gotPlain, payload)
	}

	// Tampering with ciphertext must fail GCM authentication.
	tampered := append([]byte(nil), rawCT...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := mb.Put(ctx, "blobs/"+hashHex+".enc", tampered); err != nil {
		t.Fatalf("Put tampered: %v", err)
	}
	if _, err := engB.DownloadBlob(ctx, hashHex); err == nil {
		t.Fatalf("expected DownloadBlob to reject tampered ciphertext")
	}

	// 2. Full task attachment sync + async upload during SyncOnce + EnsureAttachmentLocal on Host B.
	now := time.Now().UTC()
	if err := stA.SaveTask(ctx, domain.Task{
		ID: "a-att-task", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-BLOB-E2E",
		Title: "Task with attachment", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask A: %v", err)
	}
	attData := []byte("real-user-uploaded-design-doc-contents")
	attSum := sha256.Sum256(attData)
	attHash := hex.EncodeToString(attSum[:])
	srcFile := filepath.Join(t.TempDir(), "design.md")
	if err := os.WriteFile(srcFile, attData, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := stA.SaveAttachment(ctx, domain.Attachment{
		ID: "att-e2e-1", TaskID: "a-att-task", Name: "design.md", StoredPath: srcFile,
		SizeBytes: int64(len(attData)), MimeType: "text/markdown", CreatedAt: now,
	}); err != nil {
		t.Fatalf("SaveAttachment A: %v", err)
	}

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce: %v", err)
	}
	// Wait briefly for lightweight async blob upload goroutine to upload blobs/<attHash>.enc.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, gErr := mb.Get(ctx, "blobs/"+attHash+".enc"); gErr == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, _, gErr := mb.Get(ctx, "blobs/"+attHash+".enc"); gErr != nil {
		t.Fatalf("expected SyncOnce async uploader to upload blobs/%s.enc: %v", attHash, gErr)
	}

	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce: %v", err)
	}
	taskB, err := stB.FindByExternalID(ctx, domain.SourceYunxiao, "YX-BLOB-E2E")
	if err != nil || taskB == nil {
		t.Fatalf("expected Host B to sync task YX-BLOB-E2E: err=%v task=%+v", err, taskB)
	}
	attsB, err := stB.ListAttachments(ctx, taskB.ID)
	if err != nil || len(attsB) != 1 {
		t.Fatalf("expected 1 attachment on Host B, got err=%v atts=%+v", err, attsB)
	}
	if attsB[0].BlobSHA256 != attHash || attsB[0].StoredPath != "" {
		t.Fatalf("unexpected Host B attachment before EnsureAttachmentLocal: %+v", attsB[0])
	}

	destPath := filepath.Join(t.TempDir(), "downloads", "design.md")
	localPath, err := engB.EnsureAttachmentLocal(ctx, attsB[0], destPath)
	if err != nil {
		t.Fatalf("EnsureAttachmentLocal: %v", err)
	}
	if localPath != destPath {
		t.Fatalf("expected localPath=%s, got %s", destPath, localPath)
	}
	gotDisk, err := os.ReadFile(localPath)
	if err != nil || !bytes.Equal(gotDisk, attData) {
		t.Fatalf("downloaded disk file mismatch: err=%v content=%q", err, gotDisk)
	}

	// Verify SQLite task_attachments.stored_path was updated on Host B.
	attsBAfter, _ := stB.ListAttachments(ctx, taskB.ID)
	if len(attsBAfter) != 1 || attsBAfter[0].StoredPath != destPath {
		t.Fatalf("expected task_attachments.stored_path updated to %s, got %+v", destPath, attsBAfter)
	}
}

func TestSyncOnceAndIngestHotOpsRemoteChangesCallbackAndEvents(t *testing.T) {
	ctx := context.Background()

	var mu sync.Mutex
	var events []string
	var summaries []store.RemoteSyncChangeSummary

	stA, engA, stB, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, func(opts *EngineOptions) {
		opts.EmitFn = func(ev string, _ any) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
		opts.OnRemoteChanges = func(_ context.Context, s store.RemoteSyncChangeSummary) {
			mu.Lock()
			summaries = append(summaries, s)
			mu.Unlock()
		}
	})

	// Reset anything recorded during JoinSpace baseline sync.
	mu.Lock()
	events = nil
	summaries = nil
	mu.Unlock()

	now := time.Now().UTC()
	schedAt := now.Add(time.Hour)
	_ = stA.SaveTask(ctx, domain.Task{
		ID: "a-cb-task", Source: domain.SourceLocal, Title: "Scheduled Task",
		Status: domain.StatusInbox, ScheduledDispatchAt: &schedAt, CreatedAt: now, UpdatedAt: now,
	})
	_ = stA.SaveAutomation(ctx, domain.AutomationRule{
		ID: "auto-cb-1", Name: "Auto 1", Enabled: true, Prompt: "hi", StationID: "claude", CreatedAt: now, UpdatedAt: now,
	})
	_ = stA.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID: "cr-cb-1", OrgID: "org1", RepoID: "repo1", RepoName: "svc", LocalID: "7",
		Title: "MR 7", DisplayTitle: "MR 7", Status: domain.CRStatusPassed, CreatedAt: now, UpdatedAt: now,
	})
	_ = stA.SaveChatSession(ctx, domain.ChatSession{
		ID: "chat-cb-1", Title: "Session 1", CreatedAt: now, UpdatedAt: now,
	})

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce: %v", err)
	}

	mu.Lock()
	evCopy := append([]string(nil), events...)
	sumCopy := append([]store.RemoteSyncChangeSummary(nil), summaries...)
	events = nil
	summaries = nil
	mu.Unlock()

	if len(sumCopy) != 1 {
		t.Fatalf("expected 1 OnRemoteChanges callback on SyncOnce, got %d (%+v)", len(sumCopy), sumCopy)
	}
	s := sumCopy[0]
	if !s.TasksChanged || !s.AutomationsChanged || !s.CodeReviewsChanged || !s.ChatsChanged || !s.HasPendingScheduleOrShelve {
		t.Fatalf("unexpected SyncOnce summary: %+v", s)
	}
	evSet := map[string]bool{}
	for _, ev := range evCopy {
		evSet[ev] = true
	}
	for _, want := range []string{"state:changed", "automation:changed", "codereview:changed", "chat:changed"} {
		if !evSet[want] {
			t.Fatalf("expected event %q after SyncOnce, got %v", want, evCopy)
		}
	}

	// 2. Test IngestHotOps triggers OnRemoteChanges + exact scoped events + TerminatedTaskIDs.
	_ = stB.SaveTask(ctx, domain.Task{
		ID: "hot-run-1", Source: domain.SourceLocal, ExternalID: "hot-run-1",
		Title: "Running on B", Status: domain.StatusRunning, CreatedAt: now, UpdatedAt: now,
	})
	// Advance engA's HLC past engB's local SaveTask write (simulating normal causal observation).
	_, _ = engA.clock.Receive(engB.clock.Next())
	hotHLC1 := engA.clock.Next()
	hotHLC2 := engA.clock.Next()
	hotOps := []domain.SyncOp{
		{
			OpID: "hot-cancel-1", HLC: hotHLC1, HostID: engA.SelfHostID(),
			EntityType: "task", EntityKey: "local:hot-run-1", Field: "lifecycle_bundle", OpKind: "set",
			ValueJSON: `{"status":"cancelled"}`,
		},
		{
			OpID: "hot-chat-1", HLC: hotHLC2, HostID: engA.SelfHostID(),
			EntityType: "chat", EntityKey: "chat:hot-s1", Field: "session", OpKind: "set",
			ValueJSON: `{"id":"hot-s1","title":"Hot Chat"}`,
		},
	}
	n, err := engB.IngestHotOps(ctx, hotOps)
	if err != nil || n != 2 {
		t.Fatalf("IngestHotOps: n=%d err=%v", n, err)
	}

	mu.Lock()
	hotEvs := append([]string(nil), events...)
	hotSums := append([]store.RemoteSyncChangeSummary(nil), summaries...)
	mu.Unlock()

	if len(hotSums) != 1 {
		t.Fatalf("expected 1 OnRemoteChanges callback on IngestHotOps, got %d", len(hotSums))
	}
	hs := hotSums[0]
	if !hs.TasksChanged || !hs.ChatsChanged || hs.AutomationsChanged || hs.CodeReviewsChanged {
		t.Fatalf("unexpected IngestHotOps summary flags: %+v", hs)
	}
	if len(hs.TerminatedTaskIDs) != 1 || hs.TerminatedTaskIDs[0] != "hot-run-1" {
		t.Fatalf("expected TerminatedTaskIDs=[hot-run-1], got %+v", hs.TerminatedTaskIDs)
	}
	hotEvSet := map[string]bool{}
	for _, ev := range hotEvs {
		hotEvSet[ev] = true
	}
	if !hotEvSet["state:changed"] || !hotEvSet["chat:changed"] {
		t.Fatalf("expected state:changed and chat:changed on IngestHotOps, got %v", hotEvs)
	}
	if hotEvSet["automation:changed"] || hotEvSet["codereview:changed"] {
		t.Fatalf("unexpected extra events on IngestHotOps: %v", hotEvs)
	}
}
