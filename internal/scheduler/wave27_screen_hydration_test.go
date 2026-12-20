package scheduler

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type wave27StubSession struct {
	fastRefreshCount atomic.Int32
}

func (s *wave27StubSession) SendInput(context.Context, string) error { return nil }
func (s *wave27StubSession) Abort() error                            { return nil }
func (s *wave27StubSession) Detach() error                           { return nil }
func (s *wave27StubSession) SessionID() string                       { return "stub-sess-1" }
func (s *wave27StubSession) Detachable() bool                        { return true }
func (s *wave27StubSession) TriggerFastRefresh()                     { s.fastRefreshCount.Add(1) }

func TestWave27SetFocusedTaskMonotonicSeqAndSerialization(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var evMu sync.Mutex
	var emittedSeqs []uint64
	var emittedScreens []string

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, payload any) {
		if ev != "task:screen" {
			return
		}
		mp, ok := payload.(map[string]any)
		if !ok {
			return
		}
		evMu.Lock()
		if seq, ok := mp["seq"].(uint64); ok {
			emittedSeqs = append(emittedSeqs, seq)
		}
		if scr, ok := mp["screen"].(string); ok {
			emittedScreens = append(emittedScreens, scr)
		}
		evMu.Unlock()
	})

	taskID := "task_wave27_focus"
	stubSess := &wave27StubSession{}
	sched.mu.Lock()
	sched.sessions[taskID] = stubSess
	sched.liveScreens[taskID] = "line 1\nline 2\nline 3"
	sched.lastSentSeq[taskID] = 42
	sched.lastSentMainHash[taskID] = "stale-main-hash"
	sched.lastSentScreen[taskID] = "old-screen"
	sched.lastSentLineCount[taskID] = 1
	sched.pendingScreenEmit[taskID] = pendingTermScreenEmit{screen: "queued-frame"}
	sched.mu.Unlock()

	// 1. First focus switch must advance seq monotonically (42 -> 43), NOT reset to 1.
	sched.SetFocusedTask(ctx, taskID)

	sched.mu.Lock()
	gotSeq1 := sched.lastSentSeq[taskID]
	_, hasMainHash := sched.lastSentMainHash[taskID]
	_, hasPending := sched.pendingScreenEmit[taskID]
	sched.mu.Unlock()

	if gotSeq1 != 43 {
		t.Fatalf("expected lastSentSeq=43 after first SetFocusedTask, got %d", gotSeq1)
	}
	if hasMainHash {
		t.Fatalf("expected lastSentMainHash cleared on SetFocusedTask")
	}
	if hasPending {
		t.Fatalf("expected pendingScreenEmit cleared on SetFocusedTask")
	}
	if stubSess.fastRefreshCount.Load() != 1 {
		t.Fatalf("expected TriggerFastRefresh called once, got %d", stubSess.fastRefreshCount.Load())
	}

	// 2. Unfocus and re-focus must continue advancing monotonically (43 -> 44).
	sched.SetFocusedTask(ctx, "")
	sched.SetFocusedTask(ctx, taskID)

	evMu.Lock()
	seqsCopy := append([]uint64(nil), emittedSeqs...)
	screensCopy := append([]string(nil), emittedScreens...)
	evMu.Unlock()

	if len(seqsCopy) != 2 || seqsCopy[0] != 43 || seqsCopy[1] != 44 {
		t.Fatalf("expected emitted task:screen seqs [43 44], got %v", seqsCopy)
	}
	if len(screensCopy) != 2 || screensCopy[0] != "line 1\nline 2\nline 3" || screensCopy[1] != "line 1\nline 2\nline 3" {
		t.Fatalf("unexpected emitted screens: %#v", screensCopy)
	}

	// 3. Concurrent SetFocusedTask + GetLiveOrStoredScreenWithSeq + flushPendingTermScreen must not deadlock
	// and emitted seqs must remain strictly increasing under taskScreenEmitMu serialization.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				sched.SetFocusedTask(ctx, taskID)
				_, _ = sched.GetLiveOrStoredScreenWithSeq(ctx, taskID)
				sched.flushPendingTermScreen(taskID)
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout waiting for concurrent SetFocusedTask/screen emit serialization (possible deadlock)")
	}

	evMu.Lock()
	for i := 1; i < len(emittedSeqs); i++ {
		if emittedSeqs[i] <= emittedSeqs[i-1] {
			evMu.Unlock()
			t.Fatalf("expected strictly monotonic emitted seqs, saw %d followed by %d (all=%v)", emittedSeqs[i-1], emittedSeqs[i], emittedSeqs)
		}
	}
	evMu.Unlock()
}

func TestWave27WriteBytesAtomicallyAndHydrateSizeCap(t *testing.T) {
	ctx := context.Background()

	// 1. writeBytesAtomically sets mode on tmpPath before rename and handles read-only existing destPath.
	tmpDir := t.TempDir()
	destPath := filepath.Join(tmpDir, "hydrated.bin")
	firstData := []byte("first-atomic-payload")
	if err := writeBytesAtomically(tmpDir, destPath, firstData); err != nil {
		t.Fatalf("writeBytesAtomically(first): %v", err)
	}
	got, err := os.ReadFile(destPath)
	if err != nil || !bytes.Equal(got, firstData) {
		t.Fatalf("first read mismatch: err=%v got=%q", err, got)
	}
	if runtime.GOOS != "windows" {
		if info, sErr := os.Stat(destPath); sErr != nil {
			t.Fatalf("stat destPath: %v", sErr)
		} else if info.Mode().Perm()&0o044 == 0 {
			t.Fatalf("expected world/group-readable 0644 permission on tmpPath before rename, got %o", info.Mode().Perm())
		}
	}

	// Mark existing destPath read-only and verify writeBytesAtomically can still atomically replace it.
	if err := os.Chmod(destPath, 0o444); err != nil {
		t.Fatalf("chmod 0444: %v", err)
	}
	secondData := []byte("second-atomic-payload-replacing-readonly")
	if err := writeBytesAtomically(tmpDir, destPath, secondData); err != nil {
		t.Fatalf("writeBytesAtomically(replace readonly): %v", err)
	}
	got2, err := os.ReadFile(destPath)
	if err != nil || !bytes.Equal(got2, secondData) {
		t.Fatalf("second read mismatch: err=%v got=%q", err, got2)
	}

	// 2. hydrateSourceMediaFromBlob fast-path MUST skip os.ReadFile when existing file exceeds maxSourceMediaUploadBytes.
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	taskID := "task_wave27_hydrate_cap"
	validBytes := []byte("small-valid-source-media-bytes")
	validSHA := sha256HexBytes(validBytes)
	media := domain.SourceMedia{
		ID:         "media_cap_1",
		Name:       "diagram.png",
		MimeType:   "image/png",
		BlobSHA256: validSHA,
	}
	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID:          taskID,
		Source:      domain.SourceLocal,
		ExternalID:  taskID,
		Title:       "Hydration cap test",
		Status:      domain.StatusInbox,
		SourceMedia: []domain.SourceMedia{media},
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	var downloadCalls atomic.Int32
	sched.SetBlobTransfer(nil, func(_ context.Context, sha string) ([]byte, error) {
		downloadCalls.Add(1)
		if sha != validSHA {
			t.Fatalf("unexpected blob sha %q", sha)
		}
		return validBytes, nil
	})

	mediaDir := sched.workspace.SourceMediaDir(taskID)
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("MkdirAll mediaDir: %v", err)
	}
	canonicalPath := chooseSourceMediaFilePath(mediaDir, media.ID, media.Name, media.MimeType, validSHA)

	// Create an oversized sparse file (> maxSourceMediaUploadBytes) at canonicalPath so fast-path os.ReadFile is bypassed.
	f, err := os.Create(canonicalPath)
	if err != nil {
		t.Fatalf("create oversized file: %v", err)
	}
	if err := f.Truncate(maxSourceMediaUploadBytes + 1); err != nil {
		_ = f.Close()
		t.Fatalf("truncate oversized file: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close oversized file: %v", err)
	}

	hydrated, ok := sched.hydrateSourceMediaFromBlob(ctx, taskID, media)
	if !ok {
		t.Fatalf("expected hydrateSourceMediaFromBlob to succeed by downloading valid blob when local file exceeds cap")
	}
	if downloadCalls.Load() != 1 {
		t.Fatalf("expected 1 blob download call (oversized local file skipped), got %d", downloadCalls.Load())
	}
	if hydrated.LocalPath != canonicalPath || hydrated.SizeBytes != int64(len(validBytes)) {
		t.Fatalf("unexpected hydrated media metadata: %+v", hydrated)
	}
	diskBytes, err := os.ReadFile(canonicalPath)
	if err != nil || !bytes.Equal(diskBytes, validBytes) {
		t.Fatalf("hydrated file bytes mismatch: err=%v got=%q", err, diskBytes)
	}

	// Second call now hits bounded fast-path without re-downloading.
	hydrated2, ok := sched.hydrateSourceMediaFromBlob(ctx, taskID, media)
	if !ok || hydrated2.LocalPath != canonicalPath {
		t.Fatalf("expected second hydrateSourceMediaFromBlob to hit fast-path: ok=%v media=%+v", ok, hydrated2)
	}
	if downloadCalls.Load() != 1 {
		t.Fatalf("expected fast-path cache hit without extra download, got %d calls", downloadCalls.Load())
	}
}
