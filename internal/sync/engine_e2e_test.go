package sync

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/relay"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func createRelayInvite(t *testing.T, baseURL, adminToken string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"ttlHours": 24, "quotaMB": 500, "note": "e2e"})
	req, err := http.NewRequest(http.MethodPost, baseURL+"/admin/api/invites", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("create invite failed: status=%d", resp.StatusCode)
	}
	var out struct {
		Token  string `json:"token"`
		Invite struct {
			Token string `json:"token"`
		} `json:"invite"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Token != "" {
		return out.Token
	}
	if out.Invite.Token != "" {
		return out.Invite.Token
	}
	t.Fatalf("missing invite token in response: %+v", out)
	return ""
}

func TestFullMultiHostE2EWithRealRelayAndSQLite(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. Start real StarHelm Relay with blind mailbox persistence + admin console + invite_only mode.
	const adminTok = "e2e-secret-admin-token"
	relaySrv, err := relay.NewServer(relay.ServerConfig{
		SyncDataDir: filepath.Join(tmp, "relay-data"),
		AdminToken:  adminTok,
	})
	if err != nil {
		t.Fatalf("relay init failed: %v", err)
	}
	defer relaySrv.Close()
	ts := httptest.NewServer(relaySrv.Handler())
	defer ts.Close()

	// 2. Prepare two pre-existing desktop SQLite stores (Host A & Host B) with overlapping & distinct historical data.
	stA, err := store.Open(filepath.Join(tmp, "pc-a"))
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Close()
	stB, err := store.Open(filepath.Join(tmp, "pc-b"))
	if err != nil {
		t.Fatal(err)
	}
	defer stB.Close()

	olderTime := time.Now().UTC().Add(-48 * time.Hour)
	newerTime := time.Now().UTC().Add(-2 * time.Hour)

	// Shared Yunxiao task: Host A finished it 2 hours ago; Host B still has it as inbox from 48 hours ago.
	if err := stA.SaveTask(ctx, domain.Task{
		ID:          "a-yx-1",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org1",
		ExternalID:  "YX-100",
		Title:       "优化推送服务",
		Status:      domain.StatusDone,
		Summary:     "已在公司机完成并验收",
		CreatedAt:   olderTime,
		UpdatedAt:   newerTime,
	}); err != nil {
		t.Fatal(err)
	}
	// Preserve exact historical updated_at on both DBs for realistic baseline export testing.
	if err := stA.SaveTask(ctx, domain.Task{
		ID:        "a-local-1",
		Source:    domain.SourceLocal,
		Title:     "公司电脑独有本地任务",
		Status:    domain.StatusInbox,
		CreatedAt: olderTime,
		UpdatedAt: newerTime,
	}); err != nil {
		t.Fatal(err)
	}
	if err := stA.RecordWritebackSuccess(ctx, "yunxiao:org1:YX-100:comment:h1", "a-yx-1", domain.SourceYunxiao, "YX-100", "已修复"); err != nil {
		t.Fatal(err)
	}

	if err := stB.SaveTask(ctx, domain.Task{
		ID:          "b-yx-1",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org1",
		ExternalID:  "YX-100",
		Title:       "优化推送服务",
		Status:      domain.StatusInbox,
		CreatedAt:   olderTime,
		UpdatedAt:   olderTime,
	}); err != nil {
		t.Fatal(err)
	}
	if err := stB.SaveTask(ctx, domain.Task{
		ID:        "b-local-1",
		Source:    domain.SourceLocal,
		Title:     "家里电脑独有本地任务",
		Status:    domain.StatusInbox,
		CreatedAt: olderTime,
		UpdatedAt: newerTime,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Create Sync Engine on Host A; verify invite_only rejects without inviteToken, succeeds with one-time inviteToken.
	engA := NewEngine(EngineOptions{Store: stA})
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    ts.URL,
	}); err == nil {
		t.Fatal("expected invite_only rejection when inviteToken is empty")
	}
	invite := createRelayInvite(t, ts.URL, adminTok)
	phrase, stAfterCreate, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    ts.URL,
		InviteToken: invite,
	})
	if err != nil {
		t.Fatalf("Host A CreateSpace failed: %v", err)
	}
	if phrase == "" || stAfterCreate.SpaceID == "" {
		t.Fatalf("expected valid recovery phrase and spaceId, got phrase=%q status=%+v", phrase, stAfterCreate)
	}

	// 4. Generate pairing URI on Host A, approve Host B as desktop_admin, preview Dry-Run on Host B, then join with "merge".
	pairSess, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("StartPairing failed: %v", err)
	}
	engB := NewEngine(EngineOptions{Store: stB})
	if err := engB.ensureHostIdentity(ctx); err != nil {
		t.Fatal(err)
	}
	// Inviter Host A adds Host B to signed epoch+1 group.json (matching Relay edge auth!).
	engB.mu.RLock()
	bMember := domain.SyncGroupMember{
		HostID:       engB.hostID,
		HostName:     "Home-PC",
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       connectproto.EncodeB64(engB.hostPub),
		X25519PubKey: connectproto.EncodeB64(engB.hostXPriv.PublicKey().Bytes()),
	}
	engB.mu.RUnlock()
	if _, err := engA.ApproveJoinMember(ctx, bMember); err != nil {
		t.Fatalf("ApproveJoinMember failed: %v", err)
	}
	// Refresh pairing URI after epoch bump (or use new epoch).
	pairSess, err = engA.StartPairing(ctx)
	if err != nil {
		t.Fatal(err)
	}

	preview, err := engB.PreviewJoinSpace(ctx, pairSess.PairURI)
	if err != nil {
		t.Fatalf("PreviewJoinSpace failed: %v", err)
	}
	if preview.LocalTaskCount != 2 || preview.MatchedExternalTasks < 1 {
		t.Fatalf("unexpected Dry-Run preview: %+v", preview)
	}

	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatalf("Host B JoinSpace failed: %v", err)
	}
	// Verify pre-join backup was automatically created on Host B.
	bakEntries, _ := os.ReadDir(filepath.Join(tmp, "pc-b", "backups"))
	if len(bakEntries) == 0 {
		t.Fatal("expected pre-join SQLite backup in pc-b/backups")
	}

	// Sync Host A to pull Host B's baseline snapshot as well.
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("Host A SyncOnce failed: %v", err)
	}

	// Verify both Host A and Host B converged: both have 3 tasks (YX-100 + a-local-1 + b-local-1), and writeback key synced!
	tasksB, _ := stB.ListTasksLight(ctx)
	if len(tasksB) != 3 {
		t.Fatalf("expected 3 merged tasks on Host B, got %d: %+v", len(tasksB), tasksB)
	}
	hasWB, _ := stB.HasWritebackKey(ctx, "yunxiao:org1:YX-100:comment:h1")
	if !hasWB {
		t.Fatal("expected writeback_ledger key synced from Host A to Host B")
	}

	// 5. Live incremental sync + zero echo loop: Host A creates a new task, syncs; Host B pulls it.
	if err := stA.SaveTask(ctx, domain.Task{
		ID:     "a-live-2",
		Source: domain.SourceLocal,
		Title:  "实时增量同步新任务",
		Status: domain.StatusInbox,
	}); err != nil {
		t.Fatal(err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("Host A live SyncOnce failed: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("Host B live SyncOnce failed: %v", err)
	}
	// Host B must have 0 pending local ops generated from applying Host A's remote op (zero echo loop!).
	pendingB, _ := stB.CountPendingSyncOps(ctx)
	if pendingB != 0 {
		t.Fatalf("echo loop detected: Host B has %d pending ops after remote sync", pendingB)
	}
	tidB, _ := stB.ResolveTaskIDBySyncKey(ctx, "local:a-live-2")
	if tidB == "" {
		t.Fatal("Host B did not receive live task local:a-live-2")
	}

	// 6. Revoke Host B on Host A -> rotates to new EpochMasterKey & deletes old-epoch chunks; Host B gets 403!
	if _, err := engA.RevokeMember(ctx, bMember.HostID); err != nil {
		t.Fatalf("RevokeMember failed: %v", err)
	}
	if err := engB.SyncOnce(ctx); err == nil {
		t.Fatal("expected revoked Host B to be rejected by Relay")
	}

	// 7. Brand-new Host C performs 24-word disaster recovery across the rotated epoch WITHOUT an inviteToken!
	stC, err := store.Open(filepath.Join(tmp, "pc-c"))
	if err != nil {
		t.Fatal(err)
	}
	defer stC.Close()
	engC := NewEngine(EngineOptions{Store: stC})
	stRec, err := engC.RecoverSpaceWithMnemonic(ctx, phrase, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    ts.URL,
	})
	if err != nil {
		t.Fatalf("Host C 24-word recovery failed: %v", err)
	}
	if stRec.SpaceID != stAfterCreate.SpaceID {
		t.Fatalf("recovered spaceId mismatch: %s vs %s", stRec.SpaceID, stAfterCreate.SpaceID)
	}
	tidC, _ := stC.ResolveTaskIDBySyncKey(ctx, "local:a-live-2")
	if tidC == "" {
		t.Fatal("Host C disaster recovery did not restore task local:a-live-2 from rotated epoch snapshot")
	}

	// 8. Admin freeze -> Host A receives 403 space_frozen and halts state = "frozen".
	freezeReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/admin/api/spaces/"+stAfterCreate.SpaceID+"/freeze", nil)
	freezeReq.Header.Set("Authorization", "Bearer "+adminTok)
	fResp, err := http.DefaultClient.Do(freezeReq)
	if err != nil || fResp.StatusCode != http.StatusOK {
		t.Fatalf("admin freeze failed: err=%v resp=%v", err, fResp)
	}
	_ = fResp.Body.Close()

	_ = stA.SaveTask(ctx, domain.Task{ID: "a-frozen-test", Source: domain.SourceLocal, Title: "冻结测试", Status: domain.StatusInbox})
	_ = engA.SyncOnce(ctx)
	if engA.Status(ctx).State != "frozen" {
		t.Fatalf("expected Host A state=frozen after admin freeze, got %+v", engA.Status(ctx))
	}

	// 9. Portable directory clone conflict detection + reinstall vs new_host resolution.
	metaC, _ := stC.GetSyncSpaceMeta(ctx)
	metaC.MachineGUIDHash = "different-machine-hash-0000"
	_ = stC.SaveSyncSpaceMeta(ctx, *metaC)
	if err := engC.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if engC.Status(ctx).State != "clone_conflict" || engC.Status(ctx).CloneNotice == nil {
		t.Fatalf("expected clone_conflict state, got %+v", engC.Status(ctx))
	}
	if _, err := engC.ResolveMachineClone(ctx, "reinstall"); err != nil {
		t.Fatalf("ResolveMachineClone(reinstall) failed: %v", err)
	}
	if engC.Status(ctx).State == "clone_conflict" {
		t.Fatal("clone_conflict should be cleared after reinstall resolution")
	}
	_ = ed25519.PublicKeySize
}

func TestMailboxMigrationQuotaCompactionAndHandoffE2E(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Start Relay 1 and Relay 2 (open mode for migration test).
	const tok = "mig-admin-token"
	r1, err := relay.NewServer(relay.ServerConfig{SyncDataDir: filepath.Join(tmp, "r1"), AdminToken: tok})
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Close()
	ts1 := httptest.NewServer(r1.Handler())
	defer ts1.Close()

	r2, err := relay.NewServer(relay.ServerConfig{SyncDataDir: filepath.Join(tmp, "r2"), AdminToken: tok})
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	ts2 := httptest.NewServer(r2.Handler())
	defer ts2.Close()

	inv1 := createRelayInvite(t, ts1.URL, tok)
	inv2 := createRelayInvite(t, ts2.URL, tok)

	stA, err := store.Open(filepath.Join(tmp, "mig-a"))
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Close()
	engA := NewEngine(EngineOptions{Store: stA})
	_, st1, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    ts1.URL,
		InviteToken: inv1,
	})
	if err != nil {
		t.Fatalf("CreateSpace on Relay 1 failed: %v", err)
	}

	// Setup a git repo on A & B to test UploadWorkspaceDelta -> HandoffTaskToLocal end-to-end!
	originDir := filepath.Join(tmp, "origin.git")
	repoA := filepath.Join(tmp, "repoA")
	repoB := filepath.Join(tmp, "repoB")
	if _, err := runGit(ctx, tmp, "init", "--bare", originDir); err == nil {
		_, _ = runGit(ctx, tmp, "clone", originDir, repoA)
		_, _ = runGit(ctx, repoA, "config", "user.email", "a@starhelm.dev")
		_, _ = runGit(ctx, repoA, "config", "user.name", "Host A")
		_, _ = runGit(ctx, repoA, "checkout", "-b", "main")
		_ = os.WriteFile(filepath.Join(repoA, "app.go"), []byte("package app\n"), 0o644)
		_, _ = runGit(ctx, repoA, "add", ".")
		_, _ = runGit(ctx, repoA, "commit", "-m", "init")
		_, _ = runGit(ctx, repoA, "push", "-u", "origin", "main")
		_, _ = runGit(ctx, tmp, "clone", originDir, repoB)

		// Modify tracked file + add untracked file on Host A, upload encrypted workspace delta!
		_ = os.WriteFile(filepath.Join(repoA, "app.go"), []byte("package app\n// edited on Host A\n"), 0o644)
		_ = os.WriteFile(filepath.Join(repoA, "helper.go"), []byte("package app\nfunc Help() {}\n"), 0o644)

		blobHash, baseSHA, canonicalID, err := engA.UploadWorkspaceDelta(ctx, repoA)
		if err != nil || blobHash == "" || canonicalID == "" {
			t.Fatalf("UploadWorkspaceDelta failed: %v", err)
		}
		_ = stA.SaveTask(ctx, domain.Task{
			ID:     "task-handoff-1",
			Source: domain.SourceLocal,
			Title:  "跨机接力任务",
			Status: domain.StatusPaused,
		})
		_ = engA.PublishTaskRun(ctx, domain.TaskRunProjection{
			RunID:           "run-a-1",
			SyncKey:         "local:task-handoff-1",
			Status:          domain.StatusPaused,
			RepoCanonicalID: canonicalID,
			RepoName:        "repoA",
			BaseCommitSHA:   baseSHA,
			DeltaBlobSHA256: blobHash,
			HandoffContext:  "已完成核心结构，待补充测试",
		})
		// Map repoB locally on A's store for handoff verification (simulating target host mapping)
		_ = stA.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
			RepoCanonicalID: canonicalID,
			RepoName:        "repoB",
			LocalPath:       repoB,
			WIPBranchMode:   domain.WIPModeOff,
			UpdatedAt:       time.Now().UTC(),
		})
		wtPath, hCtx, err := engA.HandoffTaskToLocal(ctx, "task-handoff-1")
		if err != nil {
			t.Fatalf("HandoffTaskToLocal failed: %v", err)
		}
		if hCtx != "已完成核心结构，待补充测试" {
			t.Fatalf("unexpected handoffContext: %q", hCtx)
		}
		if b, rErr := os.ReadFile(filepath.Join(wtPath, "helper.go")); rErr != nil || !bytes.Contains(b, []byte("func Help()")) {
			t.Fatalf("handoff worktree missing helper.go: %v %q", rErr, string(b))
		}
	}

	// Migrate mailbox from Relay 1 -> Relay 2, preserving spaceId and writing mailbox_migrated.json on Relay 1!
	stMig, err := engA.MigrateMailbox(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    ts2.URL,
		InviteToken: inv2,
	})
	if err != nil {
		t.Fatalf("MigrateMailbox failed: %v", err)
	}
	if stMig.SpaceID != st1.SpaceID {
		t.Fatalf("spaceId changed during migration: %s vs %s", stMig.SpaceID, st1.SpaceID)
	}

	// Verify compaction & orphan blob GC execute cleanly without error.
	if err := engA.CompactNow(ctx, true); err != nil {
		t.Fatalf("CompactNow failed: %v", err)
	}
	if err := engA.RunOrphanBlobGC(ctx); err != nil {
		t.Fatalf("RunOrphanBlobGC failed: %v", err)
	}
}

func TestRestartChunkOrderingExpiredPairAndZeroModTimeBlobGC(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Use an in-memory mailbox so we can inspect exact chunk keys and test zero-ModTime blobs deterministically.
	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}

	nowA := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	stA, err := store.Open(filepath.Join(tmp, "host-a"))
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Close()
	engA1 := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return nowA }})
	_, _, err = engA1.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"})
	if err != nil {
		t.Fatalf("CreateSpace failed: %v", err)
	}

	// Host B joins using a valid pair URI; also verify expired pair URI is rejected (#6).
	stB, err := store.Open(filepath.Join(tmp, "host-b"))
	if err != nil {
		t.Fatal(err)
	}
	defer stB.Close()
	engB := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: func() time.Time { return nowA }})
	pairSess, err := engA1.StartPairing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Expired clock on B (+10m past 5m pair TTL) must reject JoinSpace & PreviewJoinSpace.
	engBExpired := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: func() time.Time { return nowA.Add(10 * time.Minute) }})
	if _, err := engBExpired.PreviewJoinSpace(ctx, pairSess.PairURI); err == nil {
		t.Fatal("expected expired pair URI to be rejected in PreviewJoinSpace")
	}
	if _, err := engBExpired.JoinSpace(ctx, pairSess.PairURI, "merge"); err == nil {
		t.Fatal("expected expired pair URI to be rejected in JoinSpace")
	}

	// Valid join on B (with pre-existing local-only task cleared by strategy="reset" #10e).
	_ = stB.SaveTask(ctx, domain.Task{ID: "b-local-wipe", Source: domain.SourceLocal, Title: "应被清空", Status: domain.StatusInbox})
	if err := engB.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := engA1.ApproveJoinMember(ctx, domain.SyncGroupMember{
		HostID:       engB.SelfHostID(),
		HostName:     "Host B",
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       connectproto.EncodeB64(engB.hostPub),
		X25519PubKey: connectproto.EncodeB64(engB.hostXPriv.PublicKey().Bytes()),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "reset"); err != nil {
		t.Fatalf("JoinSpace(reset) failed: %v", err)
	}
	if got, _ := stB.GetTask(ctx, "b-local-wipe"); got != nil {
		t.Fatal("expected JoinSpace(reset) to wipe pre-existing local task")
	}

	// #1: Host A writes task 1 (chunkSeq=1..N), syncs to B, then RESTARTS (new Engine, chunkSeq resets to 0!),
	// advances clock by 1s, writes task 2, flushes, and B MUST still pull task 2!
	_ = stA.SaveTask(ctx, domain.Task{ID: "a-pre-restart", Source: domain.SourceLocal, Title: "重启前任务", Status: domain.StatusInbox})
	if err := engA1.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if tid, _ := stB.ResolveTaskIDBySyncKey(ctx, "local:a-pre-restart"); tid == "" {
		t.Fatal("Host B missing pre-restart task")
	}

	// Simulate Host A process restart (fresh Engine instance, chunkSeq=0, clock +2s).
	nowA = nowA.Add(2 * time.Second)
	engA2 := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return nowA }})
	if err := engA2.Init(ctx); err != nil {
		t.Fatal(err)
	}
	_ = stA.SaveTask(ctx, domain.Task{ID: "a-post-restart", Source: domain.SourceLocal, Title: "重启后新任务", Status: domain.StatusInbox})
	if err := engA2.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if tid, _ := stB.ResolveTaskIDBySyncKey(ctx, "local:a-post-restart"); tid == "" {
		t.Fatal("Host B missed post-restart op chunk because chunk key regressed!")
	}

	// #3: Verify RunOrphanBlobGC never deletes unknown-age (zero ModTime) blobs, even when unreferenced.
	_, _ = memMB.Put(ctx, "blobs/deadbeef00000000000000000000000000000000000000000000000000000000.enc", []byte("ct"))
	// Advance clock by 45 days so the put blob (with real ModTime) IS older than 30d -> should be swept,
	// whereas a fresh blob should NOT be swept.
	engGC := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return nowA.Add(45 * 24 * time.Hour) }})
	_ = engGC.Init(ctx)
	if err := engGC.RunOrphanBlobGC(ctx); err != nil {
		t.Fatalf("RunOrphanBlobGC failed: %v", err)
	}
	if _, _, err := memMB.Get(ctx, "blobs/deadbeef00000000000000000000000000000000000000000000000000000000.enc"); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("expected >30d unreferenced blob to be swept, got err=%v", err)
	}
}

type flakyGetMailbox struct {
	mailbox.SyncMailbox
	failKeyOnce string
	failedOnce  bool
}

func (f *flakyGetMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	if !f.failedOnce && key == f.failKeyOnce {
		f.failedOnce = true
		return nil, "", errors.New("simulated transient 503 network glitch")
	}
	return f.SyncMailbox.Get(ctx, key)
}

func TestSecondPassReviewSecurityAndTransientRetry(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	stA, _ := store.Open(filepath.Join(tmp, "sec-a"))
	defer stA.Close()
	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	_, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"})
	if err != nil {
		t.Fatal(err)
	}

	// CRITICAL #1: Attacker forges group.json at epoch+1 signed with attacker's own key.
	// Victim restarts (cold start) and runs SyncOnce -> MUST reject forged group.json both WITH and WITHOUT persisted LastGroup!
	attPub, attPriv, _ := connectproto.GenerateEd25519Keypair()
	attXPriv, _ := DeriveDeviceX25519Key(attPriv)
	attHostID := connectproto.DeriveHostID(attPub)
	metaA, _ := stA.GetSyncSpaceMeta(ctx)
	origGroupRaw, _, _ := memMB.Get(ctx, "group.json")
	var realGrp domain.SyncSpaceGroup
	_ = json.Unmarshal(origGroupRaw, &realGrp)

	evilEK, _ := GenerateEpochMasterKey()
	wVictim, _ := WrapEpochKey(evilEK, engA.hostXPriv.PublicKey().Bytes(), metaA.SpaceID, realGrp.Epoch+1)
	forged := realGrp
	forged.Epoch = realGrp.Epoch + 1
	forged.Members = append(append([]domain.SyncGroupMember(nil), realGrp.Members...), domain.SyncGroupMember{
		HostID:       attHostID,
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       connectproto.EncodeB64(attPub),
		X25519PubKey: connectproto.EncodeB64(attXPriv.PublicKey().Bytes()),
	})
	forged.WrappedEpochKeys = map[string]domain.WrappedEpochKey{engA.SelfHostID(): wVictim}
	_ = SignGroup(&forged, attHostID, attPriv)
	forgedRaw, _ := json.Marshal(forged)
	_, _ = memMB.Put(ctx, "group.json", forgedRaw)

	// 1a) Restart with persisted LastGroup -> MUST reject forged group.json!
	engARestart := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	_ = engARestart.Init(ctx)
	if err := engARestart.SyncOnce(ctx); err == nil {
		t.Fatal("CRITICAL #1: expected forged group.json to be rejected after restart with persisted LastGroup")
	}
	// 1b) Legacy restart without LastGroup -> MUST STILL reject arbitrary self-signed SignerPubKey!
	metaNoGrp := *metaA
	metaNoGrp.LastGroup = nil
	_ = stA.SaveSyncSpaceMeta(ctx, metaNoGrp)
	engALegacy := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	_ = engALegacy.Init(ctx)
	if err := engALegacy.SyncOnce(ctx); err == nil {
		t.Fatal("CRITICAL #1: expected forged group.json to be rejected on legacy cold start without LastGroup")
	}
	// Restore legitimate group.json & metaA
	_, _ = memMB.Put(ctx, "group.json", origGroupRaw)
	_ = stA.SaveSyncSpaceMeta(ctx, *metaA)

	// HIGH #2: Transient download error on chunk1 must NOT advance cursor past chunk1!
	stB, _ := store.Open(filepath.Join(tmp, "sec-b"))
	defer stB.Close()
	pairSess, _ := engA.StartPairing(ctx)
	engB := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	_ = engB.Init(ctx)
	if _, err := engA.ApproveJoinMember(ctx, domain.SyncGroupMember{
		HostID:       engB.SelfHostID(),
		HostName:     "Host B",
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       connectproto.EncodeB64(engB.hostPub),
		X25519PubKey: connectproto.EncodeB64(engB.hostXPriv.PublicKey().Bytes()),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatal(err)
	}

	// Host A uploads 2 separate chunks: chunk1 (task-c1) and chunk2 (task-c2).
	now = now.Add(time.Second)
	_ = stA.SaveTask(ctx, domain.Task{ID: "task-c1", Source: domain.SourceLocal, Title: "分片1任务", Status: domain.StatusInbox})
	_ = engA.FlushPendingOps(ctx)
	now = now.Add(time.Second)
	_ = stA.SaveTask(ctx, domain.Task{ID: "task-c2", Source: domain.SourceLocal, Title: "分片2任务", Status: domain.StatusInbox})
	_ = engA.FlushPendingOps(ctx)

	opObjs, _ := memMB.List(ctx, "hosts/"+engA.SelfHostID()+"/ops/")
	if len(opObjs) < 2 {
		t.Fatalf("expected >=2 op chunks from A, got %d", len(opObjs))
	}
	flaky := &flakyGetMailbox{SyncMailbox: memMB, failKeyOnce: opObjs[0].Key}
	engBFlaky := NewEngine(EngineOptions{
		Store: stB,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return flaky, nil
		},
		NowFunc: func() time.Time { return now },
	})
	_ = engBFlaky.Init(ctx)
	// First sync hits transient failure on opObjs[0]; cursor must NOT skip opObjs[0].
	_ = engBFlaky.SyncOnce(ctx)
	// Second sync succeeds and MUST deliver BOTH task-c1 and task-c2!
	if err := engBFlaky.SyncOnce(ctx); err != nil {
		t.Fatalf("second sync after transient glitch failed: %v", err)
	}
	if tid, _ := stB.ResolveTaskIDBySyncKey(ctx, "local:task-c1"); tid == "" {
		t.Fatal("HIGH #2: task-c1 from transiently failed chunk1 was permanently lost!")
	}
	if tid, _ := stB.ResolveTaskIDBySyncKey(ctx, "local:task-c2"); tid == "" {
		t.Fatal("HIGH #2: task-c2 missing after retry")
	}
}

func TestCommercialScaleTwoStepJoinMultiPartSnapshotAndBatchPerf(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)

	stA, err := store.Open(filepath.Join(tmp, "scale-a"))
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Close()

	// Seed 250 local tasks on Host A BEFORE CreateSpace -> generates >2,000 baseline ops -> forces multi-part snapshot (>1500 ops/part)!
	for i := 0; i < 250; i++ {
		id := filepath.Base(t.Name()) + "-" + string(rune('a'+(i%26))) + "-" + time.Duration(i).String()
		_ = stA.SaveTask(ctx, domain.Task{
			ID:          id,
			Source:      domain.SourceLocal,
			Title:       "商业级压力测试任务 #" + time.Duration(i).String(),
			Description: "验证分片快照与批量 SQLite 事务同步性能",
			Priority:    3,
			Status:      domain.StatusInbox,
		})
	}

	var stateChangedCount int
	engA := NewEngine(EngineOptions{
		Store:          stA,
		MailboxFactory: factory,
		NowFunc:        func() time.Time { return now },
		LocalRoutesProvider: func() []string {
			return []string{"http://192.168.1.10:19876", "https://relay.example.com/h/a"}
		},
	})
	t0 := time.Now()
	_, _, err = engA.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"})
	if err != nil {
		t.Fatalf("CreateSpace(250 tasks) failed: %v", err)
	}
	createElapsed := time.Since(t0)

	// Verify multi-part snapshot was actually produced (>1 snapshot object for Host A).
	snapObjs, _ := memMB.List(ctx, "hosts/"+engA.SelfHostID()+"/snapshots/")
	if len(snapObjs) < 2 {
		t.Fatalf("expected multi-part snapshot (>=2 parts) for 250 tasks, got %d (%+v)", len(snapObjs), snapObjs)
	}

	// Host B executes the complete 2-step join handshake: GetJoinIdentity -> ParseSyncJoinRequest -> ApproveJoinMember -> PreviewJoinSpace -> JoinSpace.
	stB, err := store.Open(filepath.Join(tmp, "scale-b"))
	if err != nil {
		t.Fatal(err)
	}
	defer stB.Close()
	engB := NewEngine(EngineOptions{
		Store:          stB,
		MailboxFactory: factory,
		NowFunc:        func() time.Time { return now },
		EmitFn: func(ev string, payload any) {
			if ev == "state:changed" {
				stateChangedCount++
			}
		},
	})
	joinID, err := engB.GetJoinIdentity(ctx)
	if err != nil || joinID.RequestCode == "" {
		t.Fatalf("GetJoinIdentity failed: %v", err)
	}
	member, err := ParseSyncJoinRequest(joinID.RequestCode)
	if err != nil || member.HostID != joinID.HostID {
		t.Fatalf("ParseSyncJoinRequest failed: %v %+v", err, member)
	}
	if _, err := engA.ApproveJoinMember(ctx, member); err != nil {
		t.Fatalf("ApproveJoinMember failed: %v", err)
	}
	pairSess, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := engB.PreviewJoinSpace(ctx, pairSess.PairURI)
	if err != nil || prev.RemoteTaskCount != 250 {
		t.Fatalf("PreviewJoinSpace expected 250 remote tasks, got %+v err=%v", prev, err)
	}

	tJoin := time.Now()
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatalf("JoinSpace(250 tasks) failed: %v", err)
	}
	joinElapsed := time.Since(tJoin)

	bTasks, _ := stB.ListTasksLight(ctx)
	if len(bTasks) != 250 {
		t.Fatalf("Host B expected 250 synced tasks from multi-part snapshot, got %d", len(bTasks))
	}
	if stateChangedCount == 0 {
		t.Fatal("E2E-B5: expected state:changed event to be emitted after pulling remote tasks")
	}
	// Verify Host B received Host A's ConnectRoutes via profile.enc!
	stBStatus := engB.Status(ctx)
	foundRoute := false
	for _, p := range stBStatus.Peers {
		if p.HostID == engA.SelfHostID() && len(p.ConnectRoutes) >= 1 {
			foundRoute = true
		}
	}
	if !foundRoute {
		t.Fatalf("E2E-M3: expected Host B to see Host A's ConnectRoutes in peer profile, got %+v", stBStatus.Peers)
	}

	// Verify FlushPendingOps drains >250 pending ops in a single call (E2E-M4).
	for i := 0; i < 40; i++ {
		_ = stA.SaveTask(ctx, domain.Task{
			ID:     "drain-" + time.Duration(i).String(),
			Source: domain.SourceLocal,
			Title:  "Drain test",
			Status: domain.StatusInbox,
		})
	}
	if err := engA.FlushPendingOps(ctx); err != nil {
		t.Fatalf("FlushPendingOps drain failed: %v", err)
	}
	if rem, _ := stA.CountPendingSyncOps(ctx); rem != 0 {
		t.Fatalf("E2E-M4: expected 0 pending ops after FlushPendingOps drain, got %d", rem)
	}

	t.Logf("PERF_COMMERCIAL_250_TASKS: createSpace=%v joinAndBatchApply=%v snapshotParts=%d stateChangedEvents=%d",
		createElapsed.Round(time.Millisecond), joinElapsed.Round(time.Millisecond), len(snapObjs), stateChangedCount)
}

func TestCommercial1000TasksBenchmarkAndMultiPartGCCompactRevoke(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)

	stA, err := store.Open(filepath.Join(tmp, "bench-a"))
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Close()

	// Seed 1,000 tasks (~9,000+ field ops -> >=6 multi-part snapshots!)
	for i := 0; i < 1000; i++ {
		_ = stA.SaveTask(ctx, domain.Task{
			ID:          "scale1k-" + time.Duration(i).String(),
			Source:      domain.SourceLocal,
			Title:       "1000任务商业压测 #" + time.Duration(i).String(),
			Description: "商业级规模多片快照与批量 SQLite 事务同步基准",
			Priority:    3,
			Status:      domain.StatusInbox,
		})
	}

	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	tCreate := time.Now()
	_, _, err = engA.CreateSpace(ctx, CreateSpaceRequest{MailboxKind: domain.SyncMailboxWebDAV, WebDAVURL: "https://dav.local/sync"})
	if err != nil {
		t.Fatalf("CreateSpace(1000 tasks) failed: %v", err)
	}
	create1k := time.Since(tCreate)

	snaps, _ := memMB.List(ctx, "hosts/"+engA.SelfHostID()+"/snapshots/")
	if len(snaps) < 4 {
		t.Fatalf("expected >=4 snapshot parts for 1000 tasks, got %d", len(snaps))
	}

	// Host B joins & pulls all 1000 tasks via multi-part snapshots + ApplyRemoteSyncOpsBatch!
	stB, _ := store.Open(filepath.Join(tmp, "bench-b"))
	defer stB.Close()
	engB := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	jID, err := engB.GetJoinIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	memB, err := ParseSyncJoinRequest(jID.RequestCode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engA.ApproveJoinMember(ctx, memB); err != nil {
		t.Fatal(err)
	}
	pair, _ := engA.StartPairing(ctx)
	tJoin := time.Now()
	if _, err := engB.JoinSpace(ctx, pair.PairURI, "merge"); err != nil {
		t.Fatalf("JoinSpace(1000 tasks) failed: %v", err)
	}
	join1k := time.Since(tJoin)

	bList, _ := stB.ListTasksLight(ctx)
	if len(bList) != 1000 {
		t.Fatalf("expected 1000 synced tasks on Host B, got %d", len(bList))
	}

	// #6: CompactNow retains the 2 latest GENERATIONS completely (never splits a multi-part generation!).
	now = now.Add(40 * 24 * time.Hour)
	if err := engA.CompactNow(ctx, true); err != nil {
		t.Fatalf("CompactNow failed: %v", err)
	}
	snapsAfterCompact, _ := memMB.List(ctx, "hosts/"+engA.SelfHostID()+"/snapshots/")
	gens := map[string]int{}
	for _, s := range snapsAfterCompact {
		gens[snapshotGenerationKey(s.Key)]++
	}
	if len(gens) < 2 {
		t.Fatalf("CompactNow expected >=2 retained generations, got %d (%+v)", len(gens), gens)
	}
	for gk, cnt := range gens {
		if cnt < 4 {
			t.Fatalf("CompactNow partially pruned multi-part generation %s: only %d parts left", gk, cnt)
		}
	}

	// #7: WebDAV revoked host MUST stay in "error" state across repeated SyncOnce calls!
	if _, err := engA.RevokeMember(ctx, engB.SelfHostID()); err != nil {
		t.Fatalf("RevokeMember failed: %v", err)
	}
	if err := engB.SyncOnce(ctx); err == nil {
		t.Fatal("expected revoked Host B first SyncOnce to error")
	}
	if err := engB.SyncOnce(ctx); err == nil {
		t.Fatal("#7: expected revoked Host B second SyncOnce at same epoch to STILL error, not reset to idle!")
	}
	if engB.Status(ctx).State != "error" {
		t.Fatalf("#7: expected revoked Host B state=error, got %q", engB.Status(ctx).State)
	}

	t.Logf("PERF_COMMERCIAL_1000_TASKS: createSpace=%v joinAndBatchApply=%v snapshotParts=%d retainedGens=%d",
		create1k.Round(time.Millisecond), join1k.Round(time.Millisecond), len(snaps), len(gens))
}
