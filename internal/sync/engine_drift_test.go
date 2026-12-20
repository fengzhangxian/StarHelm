package sync

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func TestPullRemoteHostsDoesNotAdvanceCursorOnForwardClockDrift(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}

	baseTime := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	nowA := baseTime
	nowB := baseTime

	stA, err := store.Open(filepath.Join(tmp, "pc-a"))
	if err != nil {
		t.Fatalf("Open stA: %v", err)
	}
	defer stA.Close()

	stB, err := store.Open(filepath.Join(tmp, "pc-b"))
	if err != nil {
		t.Fatalf("Open stB: %v", err)
	}
	defer stB.Close()

	engA := NewEngine(EngineOptions{
		Store:          stA,
		MailboxFactory: factory,
		NowFunc:        func() time.Time { return nowA },
	})
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxWebDAV,
		WebDAVURL:   "https://dav.local/drift-test",
	}); err != nil {
		t.Fatalf("CreateSpace A: %v", err)
	}

	engB := NewEngine(EngineOptions{
		Store:          stB,
		MailboxFactory: factory,
		NowFunc:        func() time.Time { return nowB },
	})
	jID, err := engB.GetJoinIdentity(ctx)
	if err != nil {
		t.Fatalf("GetJoinIdentity B: %v", err)
	}
	memB, err := ParseSyncJoinRequest(jID.RequestCode)
	if err != nil {
		t.Fatalf("ParseSyncJoinRequest B: %v", err)
	}
	if _, err := engA.ApproveJoinMember(ctx, memB); err != nil {
		t.Fatalf("ApproveJoinMember B: %v", err)
	}
	pair, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("StartPairing A: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pair.PairURI, "merge"); err != nil {
		t.Fatalf("JoinSpace B: %v", err)
	}

	hostA := engA.SelfHostID()

	// 1. Host A writes a normal (non-drifted) task at baseTime + 1m and syncs.
	nowA = baseTime.Add(1 * time.Minute)
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "tsk_normal_1",
		Source:     domain.SourceDida,
		ExternalID: "drift-normal-1",
		Title:      "Normal Task",
		Status:     domain.StatusInbox,
		CreatedAt:  nowA,
		UpdatedAt:  nowA,
	}); err != nil {
		t.Fatalf("stA.SaveTask normal: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce normal: %v", err)
	}

	// Host B pulls normal chunk cleanly and advances cursor.LastChunk.
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce normal: %v", err)
	}
	cursorAfterNormal, err := stB.GetSyncCursor(ctx, hostA)
	if err != nil || cursorAfterNormal == nil || cursorAfterNormal.LastChunk == "" {
		t.Fatalf("expected Host B cursor.LastChunk after normal sync, got %+v err=%v", cursorAfterNormal, err)
	}

	// 2. Host A writes a valid (2m ahead) task and then its clock jumps +10m ahead of Host B
	// (>5m MaxForwardClockDriftMs) before syncing, so one chunk contains both valid and drifted ops.
	nowA = baseTime.Add(2 * time.Minute)
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "tsk_mixed_valid",
		Source:     domain.SourceDida,
		ExternalID: "drift-mixed-valid",
		Title:      "Mixed Chunk Valid Task",
		Status:     domain.StatusInbox,
		CreatedAt:  nowA,
		UpdatedAt:  nowA,
	}); err != nil {
		t.Fatalf("stA.SaveTask mixed valid: %v", err)
	}
	nowA = baseTime.Add(10 * time.Minute)
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "tsk_drifted_2",
		Source:     domain.SourceDida,
		ExternalID: "drift-future-2",
		Title:      "Drifted Future Task",
		Status:     domain.StatusDone,
		DueAt:      "2026-12-20 23:59",
		CreatedAt:  nowA,
		UpdatedAt:  nowA,
	}); err != nil {
		t.Fatalf("stA.SaveTask drifted: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce drifted: %v", err)
	}

	// Confirm mailbox has a newer chunk from Host A.
	opsObjs, err := memMB.List(ctx, "hosts/"+hostA+"/ops/")
	if err != nil || len(opsObjs) < 2 {
		t.Fatalf("expected >=2 op chunks from Host A, got %d err=%v", len(opsObjs), err)
	}

	// 3. Host B syncs while still at baseTime (10m behind Host A).
	// Non-drifted ops in the chunk must still be applied, while drifted ops prevent cursor.LastChunk from advancing!
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce during drift: %v", err)
	}
	cursorDuringDrift, err := stB.GetSyncCursor(ctx, hostA)
	if err != nil || cursorDuringDrift == nil {
		t.Fatalf("GetSyncCursor during drift: %+v err=%v", cursorDuringDrift, err)
	}
	if cursorDuringDrift.LastChunk != cursorAfterNormal.LastChunk {
		t.Fatalf("cursor.LastChunk advanced past drifted chunk! before=%q after=%q",
			cursorAfterNormal.LastChunk, cursorDuringDrift.LastChunk)
	}
	tasksDuringDrift, err := stB.ListTasksLight(ctx)
	if err != nil {
		t.Fatalf("ListTasksLight during drift: %v", err)
	}
	var sawMixedValidDuringDrift, sawDriftedDuringDrift bool
	for _, tk := range tasksDuringDrift {
		if tk.ExternalID == "drift-mixed-valid" {
			sawMixedValidDuringDrift = true
		}
		if tk.ExternalID == "drift-future-2" {
			sawDriftedDuringDrift = true
		}
	}
	if !sawMixedValidDuringDrift {
		t.Fatalf("expected non-drifted op in mixed chunk to apply immediately, tasks=%+v", tasksDuringDrift)
	}
	if sawDriftedDuringDrift {
		t.Fatalf("expected drifted task to remain unapplied while clock is 10m behind, tasks=%+v", tasksDuringDrift)
	}

	// 4. Host B's clock catches up to baseTime + 8m (within 2m of Host A's 10m ops).
	// Next SyncOnce must re-read the previously drifted chunk, apply the ops, and advance cursor.LastChunk!
	nowB = baseTime.Add(8 * time.Minute)
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce after clock catchup: %v", err)
	}
	cursorAfterCatchup, err := stB.GetSyncCursor(ctx, hostA)
	if err != nil || cursorAfterCatchup == nil {
		t.Fatalf("GetSyncCursor after catchup: %+v err=%v", cursorAfterCatchup, err)
	}
	if cursorAfterCatchup.LastChunk <= cursorAfterNormal.LastChunk {
		t.Fatalf("expected cursor.LastChunk to advance after clock catchup, before=%q after=%q",
			cursorAfterNormal.LastChunk, cursorAfterCatchup.LastChunk)
	}

	tasksAfterCatchup, err := stB.ListTasksLight(ctx)
	if err != nil {
		t.Fatalf("ListTasksLight after catchup: %v", err)
	}
	var foundDrifted *domain.Task
	for i := range tasksAfterCatchup {
		if tasksAfterCatchup[i].ExternalID == "drift-future-2" {
			foundDrifted = &tasksAfterCatchup[i]
			break
		}
	}
	if foundDrifted == nil {
		t.Fatalf("expected drifted task drift-future-2 to be applied after clock catchup, tasks=%+v", tasksAfterCatchup)
	}
	if foundDrifted.Status != domain.StatusDone || foundDrifted.DueAt != "2026-12-20 23:59" || foundDrifted.Title != "Drifted Future Task" {
		t.Fatalf("unexpected drifted task state after catchup: %+v", foundDrifted)
	}
}

func TestFlushPendingOpsMonotonicChunkKeysAcrossBackwardClockStep(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}

	baseTime := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	nowA := baseTime
	nowB := baseTime

	stA, err := store.Open(filepath.Join(tmp, "pc-a"))
	if err != nil {
		t.Fatalf("Open stA: %v", err)
	}
	defer stA.Close()

	stB, err := store.Open(filepath.Join(tmp, "pc-b"))
	if err != nil {
		t.Fatalf("Open stB: %v", err)
	}
	defer stB.Close()

	engA := NewEngine(EngineOptions{
		Store:          stA,
		MailboxFactory: factory,
		NowFunc:        func() time.Time { return nowA },
	})
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxWebDAV,
		WebDAVURL:   "https://dav.local/monotonic-test",
	}); err != nil {
		t.Fatalf("CreateSpace A: %v", err)
	}

	engB := NewEngine(EngineOptions{
		Store:          stB,
		MailboxFactory: factory,
		NowFunc:        func() time.Time { return nowB },
	})
	jID, err := engB.GetJoinIdentity(ctx)
	if err != nil {
		t.Fatalf("GetJoinIdentity B: %v", err)
	}
	memB, err := ParseSyncJoinRequest(jID.RequestCode)
	if err != nil {
		t.Fatalf("ParseSyncJoinRequest B: %v", err)
	}
	if _, err := engA.ApproveJoinMember(ctx, memB); err != nil {
		t.Fatalf("ApproveJoinMember B: %v", err)
	}
	pair, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("StartPairing A: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pair.PairURI, "merge"); err != nil {
		t.Fatalf("JoinSpace B: %v", err)
	}

	hostA := engA.SelfHostID()

	// 1. Host A writes and flushes first chunk at baseTime.
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "tsk_mono_1",
		Source:     domain.SourceDida,
		ExternalID: "mono-1",
		Title:      "Before Backward Clock Step",
		Status:     domain.StatusInbox,
		CreatedAt:  nowA,
		UpdatedAt:  nowA,
	}); err != nil {
		t.Fatalf("stA.SaveTask 1: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce 1: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce 1: %v", err)
	}
	cursor1, err := stB.GetSyncCursor(ctx, hostA)
	if err != nil || cursor1 == nil || cursor1.LastChunk == "" {
		t.Fatalf("expected Host B cursor after chunk 1, got %+v err=%v", cursor1, err)
	}

	// 2. Host A's wall clock jumps backward by 1 hour; Host A writes and flushes second chunk.
	nowA = baseTime.Add(-1 * time.Hour)
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "tsk_mono_2",
		Source:     domain.SourceDida,
		ExternalID: "mono-2",
		Title:      "After Backward Clock Step",
		Status:     domain.StatusInbox,
		CreatedAt:  nowA,
		UpdatedAt:  nowA,
	}); err != nil {
		t.Fatalf("stA.SaveTask 2: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce 2: %v", err)
	}

	opsObjs, err := memMB.List(ctx, "hosts/"+hostA+"/ops/")
	if err != nil || len(opsObjs) != 2 {
		t.Fatalf("expected 2 op chunks from Host A, got %d err=%v", len(opsObjs), err)
	}
	keys := []string{opsObjs[0].Key, opsObjs[1].Key}
	sort.Strings(keys)
	if keys[0] != cursor1.LastChunk || keys[1] <= cursor1.LastChunk {
		t.Fatalf("expected second chunk key strictly > first chunk key %q after backward wall-clock jump, got %v", cursor1.LastChunk, keys)
	}

	// 3. Host B pulls and MUST receive task 2 (not skipped by cursor.LastChunk).
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce 2: %v", err)
	}
	tasksB, err := stB.ListTasksLight(ctx)
	if err != nil {
		t.Fatalf("stB.ListTasksLight: %v", err)
	}
	var sawMono2 bool
	for _, tk := range tasksB {
		if tk.ExternalID == "mono-2" {
			sawMono2 = true
			break
		}
	}
	if !sawMono2 {
		t.Fatalf("Host B missed mono-2 after Host A backward wall-clock jump; tasks=%+v", tasksB)
	}
}

func TestPullRemoteHostsNonTransientErrorPreservesCursorAndQuarantinesCorruptClock(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	memMB := mailbox.NewMemoryMailbox(true)
	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return memMB, nil
	}

	baseTime := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	nowA := baseTime
	nowB := baseTime

	stA, err := store.Open(filepath.Join(tmp, "pc-a"))
	if err != nil {
		t.Fatalf("Open stA: %v", err)
	}
	defer stA.Close()

	stB, err := store.Open(filepath.Join(tmp, "pc-b"))
	if err != nil {
		t.Fatalf("Open stB: %v", err)
	}
	defer stB.Close()

	engA := NewEngine(EngineOptions{
		Store:          stA,
		MailboxFactory: factory,
		NowFunc:        func() time.Time { return nowA },
	})
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxWebDAV,
		WebDAVURL:   "https://dav.local/p18-test",
	}); err != nil {
		t.Fatalf("CreateSpace A: %v", err)
	}

	engB := NewEngine(EngineOptions{
		Store:          stB,
		MailboxFactory: factory,
		NowFunc:        func() time.Time { return nowB },
	})
	jID, err := engB.GetJoinIdentity(ctx)
	if err != nil {
		t.Fatalf("GetJoinIdentity B: %v", err)
	}
	memB, err := ParseSyncJoinRequest(jID.RequestCode)
	if err != nil {
		t.Fatalf("ParseSyncJoinRequest B: %v", err)
	}
	if _, err := engA.ApproveJoinMember(ctx, memB); err != nil {
		t.Fatalf("ApproveJoinMember B: %v", err)
	}
	pair, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("StartPairing A: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pair.PairURI, "merge"); err != nil {
		t.Fatalf("JoinSpace B: %v", err)
	}

	hostA := engA.SelfHostID()

	// Step 1: Normal chunk 1 synced to Host B.
	nowA = baseTime.Add(1 * time.Minute)
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "tsk_p18_1",
		Source:     domain.SourceDida,
		ExternalID: "p18-1",
		Title:      "Task 1",
		Status:     domain.StatusInbox,
		CreatedAt:  nowA,
		UpdatedAt:  nowA,
	}); err != nil {
		t.Fatalf("SaveTask 1: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce 1: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce 1: %v", err)
	}
	cursor1, err := stB.GetSyncCursor(ctx, hostA)
	if err != nil || cursor1 == nil || cursor1.LastChunk == "" {
		t.Fatalf("expected cursor1, got %+v err=%v", cursor1, err)
	}

	// Step 2: Host A uploads chunk 2 and chunk 3. Simulate a temporary decrypt failure on chunk 2.
	nowA = baseTime.Add(2 * time.Minute)
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "tsk_p18_2",
		Source:     domain.SourceDida,
		ExternalID: "p18-2",
		Title:      "Task 2",
		Status:     domain.StatusInbox,
		CreatedAt:  nowA,
		UpdatedAt:  nowA,
	}); err != nil {
		t.Fatalf("SaveTask 2: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce 2: %v", err)
	}
	nowA = baseTime.Add(3 * time.Minute)
	if err := stA.SaveTask(ctx, domain.Task{
		ID:         "tsk_p18_3",
		Source:     domain.SourceDida,
		ExternalID: "p18-3",
		Title:      "Task 3",
		Status:     domain.StatusInbox,
		CreatedAt:  nowA,
		UpdatedAt:  nowA,
	}); err != nil {
		t.Fatalf("SaveTask 3: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA.SyncOnce 3: %v", err)
	}

	opsObjs, err := memMB.List(ctx, "hosts/"+hostA+"/ops/")
	if err != nil || len(opsObjs) != 3 {
		t.Fatalf("expected 3 chunks, got %d err=%v", len(opsObjs), err)
	}
	keys := []string{opsObjs[0].Key, opsObjs[1].Key, opsObjs[2].Key}
	sort.Strings(keys)
	chunk2Key, chunk3Key := keys[1], keys[2]

	origChunk2, _, err := memMB.Get(ctx, chunk2Key)
	if err != nil {
		t.Fatalf("Get chunk2: %v", err)
	}
	// Overwrite chunk2 with undecryptable bytes (non-transient, non-ErrNotFound error).
	if _, err := memMB.Put(ctx, chunk2Key, []byte("corrupt-or-future-epoch-ciphertext")); err != nil {
		t.Fatalf("Put bad chunk2: %v", err)
	}

	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce during bad chunk2: %v", err)
	}
	cursorDuringErr, err := stB.GetSyncCursor(ctx, hostA)
	if err != nil || cursorDuringErr == nil {
		t.Fatalf("GetSyncCursor during bad chunk2: %+v err=%v", cursorDuringErr, err)
	}
	if cursorDuringErr.LastChunk != cursor1.LastChunk {
		t.Fatalf("cursor.LastChunk advanced past unread non-transient chunk error! want=%q got=%q",
			cursor1.LastChunk, cursorDuringErr.LastChunk)
	}

	// Restore valid chunk2 (e.g., equivalent to epoch key becoming available) and sync again.
	if _, err := memMB.Put(ctx, chunk2Key, origChunk2); err != nil {
		t.Fatalf("restore chunk2: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce after restore: %v", err)
	}
	cursorAfterRestore, err := stB.GetSyncCursor(ctx, hostA)
	if err != nil || cursorAfterRestore == nil || cursorAfterRestore.LastChunk != chunk3Key {
		t.Fatalf("expected cursor to catch up to chunk3=%q after restore, got %+v err=%v", chunk3Key, cursorAfterRestore, err)
	}
	hasExt := func(ext string) bool {
		list, lErr := stB.ListTasksLight(ctx)
		if lErr != nil {
			t.Fatalf("ListTasksLight: %v", lErr)
		}
		for _, tk := range list {
			if tk.ExternalID == ext {
				return true
			}
		}
		return false
	}
	if !hasExt("p18-2") || !hasExt("p18-3") {
		t.Fatalf("expected p18-2 and p18-3 to both apply after chunk2 recovered")
	}

	// Step 3: Inject a chunk with a corrupt >24h far-future op alongside a valid op, plus a later chunk.
	// The >24h op must be quarantined/skipped without permanently head-of-line blocking cursor advancement!
	engA.mu.RLock()
	metaA := *engA.meta
	subA := engA.subkeys
	engA.mu.RUnlock()

	farFuture := baseTime.Add(48 * time.Hour)
	corruptKey := fmt.Sprintf("hosts/%s/ops/%016x_%08d_%08d.enc", hostA, uint64(baseTime.Add(4*time.Minute).UnixMilli()), 9001, 9002)
	corruptEnv := OpChunkEnvelope{
		ProtocolMajor: domain.SyncProtocolMajor,
		ProtocolMinor: domain.SyncProtocolMinor,
		Kind:          "ops",
		SpaceID:       metaA.SpaceID,
		Epoch:         metaA.GroupEpoch,
		HostID:        hostA,
		CreatedAt:     baseTime.Add(4 * time.Minute),
		Ops: []domain.SyncOp{
			{
				OpID:       "op-corrupt-48h",
				HLC:        store.FormatHistoricalHLC(farFuture, 1, hostA),
				HostID:     hostA,
				EntityType: "task",
				EntityKey:  "dida365:p18-corrupt-48h",
				Field:      "title",
				OpKind:     "set",
				ValueJSON:  `"Corrupt 48h Future Task"`,
				CreatedAt:  farFuture,
			},
			{
				OpID:       "op-valid-with-corrupt",
				HLC:        store.FormatHistoricalHLC(baseTime.Add(4*time.Minute), 2, hostA),
				HostID:     hostA,
				EntityType: "task",
				EntityKey:  "dida365:p18-valid-alongside",
				Field:      "title",
				OpKind:     "set",
				ValueJSON:  `"Valid Alongside Corrupt"`,
				CreatedAt:  baseTime.Add(4 * time.Minute),
			},
		},
	}
	corruptCT, err := engA.encryptChunk(subA.OpsKey, metaA.SpaceID, metaA.GroupEpoch, hostA, corruptKey, corruptEnv)
	if err != nil {
		t.Fatalf("encrypt corrupt chunk: %v", err)
	}
	if _, err := memMB.Put(ctx, corruptKey, corruptCT); err != nil {
		t.Fatalf("Put corrupt chunk: %v", err)
	}

	afterKey := fmt.Sprintf("hosts/%s/ops/%016x_%08d_%08d.enc", hostA, uint64(baseTime.Add(5*time.Minute).UnixMilli()), 9003, 9003)
	afterEnv := OpChunkEnvelope{
		ProtocolMajor: domain.SyncProtocolMajor,
		ProtocolMinor: domain.SyncProtocolMinor,
		Kind:          "ops",
		SpaceID:       metaA.SpaceID,
		Epoch:         metaA.GroupEpoch,
		HostID:        hostA,
		CreatedAt:     baseTime.Add(5 * time.Minute),
		Ops: []domain.SyncOp{
			{
				OpID:       "op-after-corrupt",
				HLC:        store.FormatHistoricalHLC(baseTime.Add(5*time.Minute), 1, hostA),
				HostID:     hostA,
				EntityType: "task",
				EntityKey:  "dida365:p18-after-corrupt",
				Field:      "title",
				OpKind:     "set",
				ValueJSON:  `"After Corrupt Chunk"`,
				CreatedAt:  baseTime.Add(5 * time.Minute),
			},
		},
	}
	afterCT, err := engA.encryptChunk(subA.OpsKey, metaA.SpaceID, metaA.GroupEpoch, hostA, afterKey, afterEnv)
	if err != nil {
		t.Fatalf("encrypt after chunk: %v", err)
	}
	if _, err := memMB.Put(ctx, afterKey, afterCT); err != nil {
		t.Fatalf("Put after chunk: %v", err)
	}

	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB.SyncOnce with corrupt far-future chunk: %v", err)
	}
	cursorAfterCorrupt, err := stB.GetSyncCursor(ctx, hostA)
	if err != nil || cursorAfterCorrupt == nil || cursorAfterCorrupt.LastChunk != afterKey {
		t.Fatalf("corrupt >24h op head-of-line blocked cursor! want=%q got=%+v err=%v", afterKey, cursorAfterCorrupt, err)
	}
	if hasExt("p18-corrupt-48h") {
		t.Fatalf("corrupt >24h op should have been quarantined and NOT applied")
	}
	if !hasExt("p18-valid-alongside") || !hasExt("p18-after-corrupt") {
		t.Fatalf("expected valid ops alongside and after corrupt >24h op to apply")
	}
}
