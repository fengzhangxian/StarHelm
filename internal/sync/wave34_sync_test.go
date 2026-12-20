package sync

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

type wave34CountingMailbox struct {
	*mailbox.MemoryMailbox
	gets    atomic.Int64
	puts    atomic.Int64
	lists   atomic.Int64
	deletes atomic.Int64
}

func (m *wave34CountingMailbox) resetCounts() {
	m.gets.Store(0)
	m.puts.Store(0)
	m.lists.Store(0)
	m.deletes.Store(0)
}

func (m *wave34CountingMailbox) totalCalls() int64 {
	return m.gets.Load() + m.puts.Load() + m.lists.Load() + m.deletes.Load()
}

func (m *wave34CountingMailbox) List(ctx context.Context, prefix string) ([]mailbox.MailboxObject, error) {
	m.lists.Add(1)
	return m.MemoryMailbox.List(ctx, prefix)
}

func (m *wave34CountingMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	m.gets.Add(1)
	return m.MemoryMailbox.Get(ctx, key)
}

func (m *wave34CountingMailbox) GetIfModified(ctx context.Context, key string, expectedETag string) ([]byte, string, bool, error) {
	m.gets.Add(1)
	data, etag, err := m.MemoryMailbox.Get(ctx, key)
	if err != nil {
		return nil, "", false, err
	}
	if expectedETag != "" && etag == strings.Trim(expectedETag, `"`) {
		return nil, etag, true, nil
	}
	return data, etag, false, nil
}

func (m *wave34CountingMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	m.puts.Add(1)
	return m.MemoryMailbox.Put(ctx, key, data)
}

func (m *wave34CountingMailbox) PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (string, error) {
	m.puts.Add(1)
	return m.MemoryMailbox.PutIfMatch(ctx, key, data, expectedETag)
}

func (m *wave34CountingMailbox) Delete(ctx context.Context, key string, expectedETag string) error {
	m.deletes.Add(1)
	return m.MemoryMailbox.Delete(ctx, key, expectedETag)
}

func TestWave34RevokeMemberPullsUnpulledPeerOpsAndBlobs(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}

	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	stA, err := store.Open(filepath.Join(tmp, "host-a"))
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Close()
	stB, err := store.Open(filepath.Join(tmp, "host-b"))
	if err != nil {
		t.Fatal(err)
	}
	defer stB.Close()
	stC, err := store.Open(filepath.Join(tmp, "host-c"))
	if err != nil {
		t.Fatal(err)
	}
	defer stC.Close()

	engA := NewEngine(EngineOptions{Store: stA, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	engB := NewEngine(EngineOptions{Store: stB, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	engC := NewEngine(EngineOptions{Store: stC, MailboxFactory: factory, NowFunc: func() time.Time { return now }})

	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxWebDAV,
		WebDAVURL:   "https://dav.local/sync",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	joinHost := func(eng *Engine) {
		t.Helper()
		jID, err := eng.GetJoinIdentity(ctx)
		if err != nil {
			t.Fatalf("GetJoinIdentity: %v", err)
		}
		mem, err := ParseSyncJoinRequest(jID.RequestCode)
		if err != nil {
			t.Fatalf("ParseSyncJoinRequest: %v", err)
		}
		if _, err := engA.ApproveJoinMember(ctx, mem); err != nil {
			t.Fatalf("ApproveJoinMember: %v", err)
		}
		pair, err := engA.StartPairing(ctx)
		if err != nil {
			t.Fatalf("StartPairing: %v", err)
		}
		if _, err := eng.JoinSpace(ctx, pair.PairURI, "merge"); err != nil {
			t.Fatalf("JoinSpace: %v", err)
		}
	}

	// Host B is surviving peer; Host C will be revoked.
	joinHost(engB)
	joinHost(engC)

	// Host B creates a new task + attachment blob and flushes its ops to mailbox,
	// while Host A does NOT call SyncOnce before revoking Host C.
	now = now.Add(2 * time.Minute)
	blobPlain := []byte("host-b-unpulled-attachment-payload-must-survive-revoke")
	blobSum := sha256.Sum256(blobPlain)
	blobHash := hex.EncodeToString(blobSum[:])

	if err := stB.SaveTask(ctx, domain.Task{
		ID:        "task-b-unpulled",
		Source:    domain.SourceLocal,
		Title:     "Host B Unpulled Task",
		Status:    domain.StatusInbox,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("Host B SaveTask: %v", err)
	}
	if err := stB.SaveAttachment(ctx, domain.Attachment{
		ID:         "att-b-unpulled",
		TaskID:     "task-b-unpulled",
		Name:       "design.txt",
		MimeType:   "text/plain",
		SizeBytes:  int64(len(blobPlain)),
		BlobSHA256: blobHash,
		CreatedAt:  now,
	}); err != nil {
		t.Fatalf("Host B SaveAttachment: %v", err)
	}
	if err := engB.UploadBlob(ctx, blobHash, blobPlain); err != nil {
		t.Fatalf("Host B UploadBlob: %v", err)
	}
	if err := engB.FlushPendingOps(ctx); err != nil {
		t.Fatalf("Host B FlushPendingOps: %v", err)
	}

	// Confirm Host A has NOT pulled Host B's task yet.
	if preTask, err := stA.GetTask(ctx, "task-b-unpulled"); err != nil || preTask != nil {
		t.Fatalf("expected Host A not to have Host B's task before RevokeMember, got task=%+v err=%v", preTask, err)
	}

	// Capture Host C's old BlobKey before revocation.
	engC.mu.RLock()
	oldCBlobKey := append([]byte(nil), engC.subkeys.BlobKey...)
	spaceID := engC.meta.SpaceID
	engC.mu.RUnlock()

	// Host A revokes Host C directly without calling SyncOnce first.
	now = now.Add(time.Minute)
	if _, err := engA.RevokeMember(ctx, engC.SelfHostID()); err != nil {
		t.Fatalf("RevokeMember failed: %v", err)
	}

	// 1. Host A must have merged Host B's unpulled task into local SQLite before re-baselining.
	gotTaskA, err := stA.GetTask(ctx, "task-b-unpulled")
	if err != nil || gotTaskA == nil {
		t.Fatalf("expected Host B's task to be pulled into Host A before revoke: task=%+v err=%v", gotTaskA, err)
	}
	if gotTaskA.Title != "Host B Unpulled Task" {
		t.Fatalf("unexpected task title on Host A: %q", gotTaskA.Title)
	}

	// 2. Host B's old op chunks must have been purged, and Host A's new epoch snapshot must contain Host B's task.
	oldBOps, err := memMB.List(ctx, "hosts/"+engB.SelfHostID()+"/ops/")
	if err != nil {
		t.Fatalf("List Host B old ops: %v", err)
	}
	if len(oldBOps) != 0 {
		t.Fatalf("expected Host B's old-epoch ops to be purged, found %d", len(oldBOps))
	}
	newASnaps, err := memMB.List(ctx, "hosts/"+engA.SelfHostID()+"/snapshots/")
	if err != nil {
		t.Fatalf("List Host A snapshots: %v", err)
	}
	if len(newASnaps) == 0 {
		t.Fatal("expected Host A to have uploaded a new-epoch snapshot")
	}

	// Join a fresh surviving peer Host D to verify Host B's task is present in the new-epoch snapshot itself.
	stD, err := store.Open(filepath.Join(tmp, "host-d"))
	if err != nil {
		t.Fatal(err)
	}
	defer stD.Close()
	engD := NewEngine(EngineOptions{Store: stD, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
	joinHost(engD)
	if err := engD.SyncOnce(ctx); err != nil {
		t.Fatalf("Host D SyncOnce: %v", err)
	}
	gotTaskD, err := stD.GetTask(ctx, "task-b-unpulled")
	if err != nil || gotTaskD == nil {
		t.Fatalf("expected Host B's task to survive in new-epoch snapshot for Host D: task=%+v err=%v", gotTaskD, err)
	}
	if gotTaskD.Title != "Host B Unpulled Task" {
		t.Fatalf("unexpected task title on Host D: %q", gotTaskD.Title)
	}

	// 3. Host B's attachment blob must still exist, be re-encrypted under the new epoch key (NOT readable by revoked Host C),
	// and be readable by surviving peers Host B and Host D.
	reEncCT, _, err := memMB.Get(ctx, "blobs/"+blobHash+".enc")
	if err != nil {
		t.Fatalf("expected Host B's blob to be preserved after RevokeMember, got err=%v", err)
	}
	if _, decErr := decryptRawAESGCM(oldCBlobKey, []byte(spaceID+"|blob|"+blobHash), reEncCT); decErr == nil {
		t.Fatal("revoked Host C's old BlobKey must NOT decrypt re-encrypted blob")
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("surviving Host B SyncOnce after revoke: %v", err)
	}
	gotBlobB, err := engB.DownloadBlob(ctx, blobHash)
	if err != nil {
		t.Fatalf("surviving Host B DownloadBlob failed: %v", err)
	}
	if !bytes.Equal(gotBlobB, blobPlain) {
		t.Fatalf("Host B blob content mismatch: got %q", string(gotBlobB))
	}
	gotBlobD, err := engD.DownloadBlob(ctx, blobHash)
	if err != nil {
		t.Fatalf("surviving Host D DownloadBlob failed: %v", err)
	}
	if !bytes.Equal(gotBlobD, blobPlain) {
		t.Fatalf("Host D blob content mismatch: got %q", string(gotBlobD))
	}
}

func TestWave34SyncNowRecoversFromFrozenAndQuotaExceeded(t *testing.T) {
	t.Run("frozen_recovery", func(t *testing.T) {
		ctx := context.Background()
		tmp := t.TempDir()
		baseMB := mailbox.NewMemoryMailbox(true)
		mb := &wave34CountingMailbox{MemoryMailbox: baseMB}
		factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return mb, nil
		}

		now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
		st, err := store.Open(filepath.Join(tmp, "frozen-host"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		eng := NewEngine(EngineOptions{Store: st, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
		if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{
			MailboxKind: domain.SyncMailboxWebDAV,
			WebDAVURL:   "https://dav.local/sync",
		}); err != nil {
			t.Fatalf("CreateSpace: %v", err)
		}
		if err := eng.SyncOnce(ctx); err != nil {
			t.Fatalf("initial SyncOnce: %v", err)
		}

		// Freeze space and write a local task to hit 403 space_frozen.
		baseMB.SetFrozen(true)
		now = now.Add(time.Minute)
		if err := st.SaveTask(ctx, domain.Task{
			ID: "task-frozen-1", Source: domain.SourceLocal, Title: "Queued While Frozen",
			Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}
		if err := eng.SyncOnce(ctx); !errors.Is(err, mailbox.ErrSpaceFrozen) {
			t.Fatalf("expected ErrSpaceFrozen, got %v", err)
		}
		if got := eng.Status(ctx).State; got != "frozen" {
			t.Fatalf("expected state=frozen, got %q", got)
		}

		// Manual SyncNow while STILL frozen must probe, return ErrSpaceFrozen, and leave background short-circuit intact.
		mb.resetCounts()
		if err := eng.SyncNow(ctx); !errors.Is(err, mailbox.ErrSpaceFrozen) {
			t.Fatalf("expected ErrSpaceFrozen on still-frozen SyncNow, got %v", err)
		}
		if mb.totalCalls() == 0 {
			t.Fatal("expected SyncNow to probe server while frozen")
		}
		if got := eng.Status(ctx).State; got != "frozen" {
			t.Fatalf("expected state to remain frozen, got %q", got)
		}

		// Unfreeze on server: background SyncOnce must STILL short-circuit with zero network calls.
		baseMB.SetFrozen(false)
		mb.resetCounts()
		if err := eng.SyncOnce(ctx); !errors.Is(err, mailbox.ErrSpaceFrozen) {
			t.Fatalf("expected background SyncOnce to short-circuit with ErrSpaceFrozen, got %v", err)
		}
		if calls := mb.totalCalls(); calls != 0 {
			t.Fatalf("expected 0 mailbox calls from halted background SyncOnce, got %d", calls)
		}

		// Drain any prior wake signal so we can verify SyncNow triggers notifyRestartWake on recovery.
		select {
		case <-eng.restartWakeCh:
		default:
		}

		// Manual SyncNow must probe server, clear halted state to idle, upload pending task, and notify restartWakeCh.
		now = now.Add(time.Minute)
		if err := eng.SyncNow(ctx); err != nil {
			t.Fatalf("expected SyncNow to recover after unfreeze, got %v", err)
		}
		stAfter := eng.Status(ctx)
		if stAfter.State != "idle" || stAfter.LastError != "" {
			t.Fatalf("expected healthy idle state with cleared lastError, got state=%q lastError=%q", stAfter.State, stAfter.LastError)
		}
		if stAfter.PendingOps != 0 {
			t.Fatalf("expected queued ops to be flushed after recovery, got pending=%d", stAfter.PendingOps)
		}
		select {
		case <-eng.restartWakeCh:
		default:
			t.Fatal("expected SyncNow recovery from frozen to trigger notifyRestartWake")
		}

		// Background SyncOnce now resumes normal syncing.
		now = now.Add(time.Minute)
		if err := st.SaveTask(ctx, domain.Task{
			ID: "task-after-unfreeze", Source: domain.SourceLocal, Title: "After Unfreeze",
			Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask after unfreeze: %v", err)
		}
		if err := eng.SyncOnce(ctx); err != nil {
			t.Fatalf("SyncOnce after recovery failed: %v", err)
		}
		if got := eng.Status(ctx).PendingOps; got != 0 {
			t.Fatalf("expected 0 pending ops after resumed SyncOnce, got %d", got)
		}
	})

	t.Run("quota_exceeded_recovery", func(t *testing.T) {
		ctx := context.Background()
		tmp := t.TempDir()
		baseMB := mailbox.NewMemoryMailbox(true)
		mb := &wave34CountingMailbox{MemoryMailbox: baseMB}
		factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return mb, nil
		}

		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		st, err := store.Open(filepath.Join(tmp, "quota-host"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		eng := NewEngine(EngineOptions{Store: st, MailboxFactory: factory, NowFunc: func() time.Time { return now }})
		if _, _, err := eng.CreateSpace(ctx, CreateSpaceRequest{
			MailboxKind: domain.SyncMailboxWebDAV,
			WebDAVURL:   "https://dav.local/sync",
		}); err != nil {
			t.Fatalf("CreateSpace: %v", err)
		}
		if err := eng.SyncOnce(ctx); err != nil {
			t.Fatalf("initial SyncOnce: %v", err)
		}

		// Set tiny quota so next op upload hits 507 ErrQuotaExceeded.
		baseMB.SetQuota(1)
		now = now.Add(time.Minute)
		if err := st.SaveTask(ctx, domain.Task{
			ID: "task-quota-1", Source: domain.SourceLocal, Title: "Blocked By Quota",
			Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}
		if err := eng.SyncOnce(ctx); !errors.Is(err, mailbox.ErrQuotaExceeded) {
			t.Fatalf("expected ErrQuotaExceeded, got %v", err)
		}
		if got := eng.Status(ctx).State; got != "quota_exceeded" {
			t.Fatalf("expected state=quota_exceeded, got %q", got)
		}

		// Expand quota on server: background SyncOnce must STILL short-circuit with zero network calls.
		baseMB.SetQuota(10 * 1024 * 1024)
		mb.resetCounts()
		if err := eng.SyncOnce(ctx); !errors.Is(err, mailbox.ErrQuotaExceeded) {
			t.Fatalf("expected background SyncOnce to short-circuit with ErrQuotaExceeded, got %v", err)
		}
		if calls := mb.totalCalls(); calls != 0 {
			t.Fatalf("expected 0 mailbox calls from halted background SyncOnce, got %d", calls)
		}

		select {
		case <-eng.restartWakeCh:
		default:
		}

		// Manual SyncNow must probe server, recover to idle, upload pending ops, and trigger notifyRestartWake.
		now = now.Add(time.Minute)
		if err := eng.SyncNow(ctx); err != nil {
			t.Fatalf("expected SyncNow to recover after quota expansion, got %v", err)
		}
		stAfter := eng.Status(ctx)
		if stAfter.State != "idle" || stAfter.LastError != "" {
			t.Fatalf("expected healthy idle state with cleared lastError, got state=%q lastError=%q", stAfter.State, stAfter.LastError)
		}
		if stAfter.PendingOps != 0 {
			t.Fatalf("expected queued ops to be flushed after quota recovery, got pending=%d", stAfter.PendingOps)
		}
		select {
		case <-eng.restartWakeCh:
		default:
			t.Fatal("expected SyncNow recovery from quota_exceeded to trigger notifyRestartWake")
		}

		// Background SyncOnce resumes cleanly.
		now = now.Add(time.Minute)
		if err := st.SaveTask(ctx, domain.Task{
			ID: "task-after-quota", Source: domain.SourceLocal, Title: "After Quota Expansion",
			Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("SaveTask after quota expansion: %v", err)
		}
		if err := eng.SyncOnce(ctx); err != nil {
			t.Fatalf("SyncOnce after quota recovery failed: %v", err)
		}
		if got := eng.Status(ctx).PendingOps; got != 0 {
			t.Fatalf("expected 0 pending ops after resumed SyncOnce, got %d", got)
		}
	})
}

func TestWave34ExtractOpChunkTimeMsHexAndDecimal(t *testing.T) {
	cases := []struct {
		name   string
		key    string
		wantMs int64
		wantOK bool
	}{
		{
			name:   "desktop_hex_basename",
			key:    "0000019b3d4a5b6c_00000001_00000001.enc",
			wantMs: 0x0000019b3d4a5b6c,
			wantOK: true,
		},
		{
			name:   "desktop_hex_full_path",
			key:    "hosts/host-desktop/ops/0000019b3d4a5b6c_00000001_00000001.enc",
			wantMs: 0x0000019b3d4a5b6c,
			wantOK: true,
		},
		{
			name:   "desktop_hex_all_digits",
			key:    "0000019000000000_00000001_00000001.enc",
			wantMs: 0x0000019000000000,
			wantOK: true,
		},
		{
			name:   "mobile_decimal_16digit_basename",
			key:    "0001766269757000_abcd.enc",
			wantMs: 1766269757000,
			wantOK: true,
		},
		{
			name:   "mobile_decimal_16digit_full_path",
			key:    "hosts/host-mobile/ops/0001766269757000_abcd.enc",
			wantMs: 1766269757000,
			wantOK: true,
		},
		{
			name:   "boundary_min_2000_hex",
			key:    "000000dc6acfac00_0001.enc",
			wantMs: 946684800000,
			wantOK: true,
		},
		{
			name:   "boundary_min_2000_decimal",
			key:    "0000946684800000_0001.enc",
			wantMs: 946684800000,
			wantOK: true,
		},
		{
			name:   "boundary_max_2100_hex",
			key:    "000003bb2cc3d800_0001.enc",
			wantMs: 4102444800000,
			wantOK: true,
		},
		{
			name:   "boundary_max_2100_decimal",
			key:    "0004102444800000_0001.enc",
			wantMs: 4102444800000,
			wantOK: true,
		},
		{
			name:   "out_of_range_zero",
			key:    "0000000000000000_0001.enc",
			wantMs: 0,
			wantOK: false,
		},
		{
			name:   "out_of_range_below_2000_decimal",
			key:    "0000946684799999_0001.enc",
			wantMs: 0,
			wantOK: false,
		},
		{
			name:   "out_of_range_above_2100_decimal",
			key:    "0004102444800001_0001.enc",
			wantMs: 0,
			wantOK: false,
		},
		{
			name:   "out_of_range_max_uint64_hex",
			key:    "ffffffffffffffff_0001.enc",
			wantMs: 0,
			wantOK: false,
		},
		{
			name:   "malformed_empty",
			key:    "",
			wantMs: 0,
			wantOK: false,
		},
		{
			name:   "malformed_prefix_empty",
			key:    "_0001.enc",
			wantMs: 0,
			wantOK: false,
		},
		{
			name:   "malformed_non_numeric",
			key:    "notanumber_0001.enc",
			wantMs: 0,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotMs, gotOK := extractOpChunkTimeMs(tc.key)
			if gotOK != tc.wantOK || gotMs != tc.wantMs {
				t.Fatalf("extractOpChunkTimeMs(%q) = (%d, %v), want (%d, %v)", tc.key, gotMs, gotOK, tc.wantMs, tc.wantOK)
			}
		})
	}
}
