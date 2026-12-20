package connect

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestPeerClientCloseClearsBackoffAndClockOffsets(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	pc := NewPeerClient(pub, priv, nil)
	pc.nowFn = func() time.Time { return now }

	// Seed an expired LAN route, an active LAN route, a cached session, and a clock offset.
	pc.mu.Lock()
	pc.sessions["host_a"] = &peerCachedSession{baseURL: "http://192.168.1.10:39001", sessionID: "s1", expiresAt: now.Add(time.Hour)}
	pc.routeBackoff["http://192.168.1.11:39001"] = routeBackoffState{until: now.Add(-1 * time.Minute), failures: 1}
	pc.routeBackoff["http://192.168.1.12:39001"] = routeBackoffState{until: now.Add(20 * time.Second), failures: 1}
	pc.clockOffsets["host_a"] = 250
	pc.mu.Unlock()

	// Recording a failure on a new route must prune expired entries while keeping active ones.
	pc.markRouteFailed("http://192.168.1.13:39001", errors.New("connection refused"))

	pc.mu.Lock()
	if _, stillExpired := pc.routeBackoff["http://192.168.1.11:39001"]; stillExpired {
		pc.mu.Unlock()
		t.Fatalf("expected expired routeBackoff entry to be pruned by markRouteFailed")
	}
	if _, activeKept := pc.routeBackoff["http://192.168.1.12:39001"]; !activeKept {
		pc.mu.Unlock()
		t.Fatalf("expected non-expired routeBackoff entry to remain")
	}
	if _, newlyAdded := pc.routeBackoff["http://192.168.1.13:39001"]; !newlyAdded {
		pc.mu.Unlock()
		t.Fatalf("expected newly failed route to be added to routeBackoff")
	}
	pc.mu.Unlock()

	// Close() must clear sessions, routeBackoff, and clockOffsets.
	pc.Close()

	pc.mu.Lock()
	defer pc.mu.Unlock()
	if len(pc.sessions) != 0 {
		t.Fatalf("expected sessions to be cleared on Close, got %d", len(pc.sessions))
	}
	if len(pc.routeBackoff) != 0 {
		t.Fatalf("expected routeBackoff to be cleared on Close, got %d", len(pc.routeBackoff))
	}
	if len(pc.clockOffsets) != 0 {
		t.Fatalf("expected clockOffsets to be cleared on Close, got %d", len(pc.clockOffsets))
	}
}

func TestHandlePeerHandoffPrepareBoundsFlushTaskBlobs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	if err := st.SaveTask(ctx, domain.Task{
		ID:      "task-prep-1",
		SyncKey: "local:task-prep-1",
		Source:  domain.SourceLocal,
		Title:   "Handoff Prepare Budget Test",
		Status:  domain.StatusPaused,
		Summary: "ready for handoff",
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	mgr := NewManager(Options{Store: st})
	coord := &stubSyncCoord{
		enabled:      true,
		selfHostID:   "host_b",
		selfHostName: "Peer-B",
	}
	mgr.SetSyncCoordinator(coord)

	var observedBudget time.Duration
	mgr.SetFlushTaskBlobsFn(func(fCtx context.Context, taskID string) {
		if dl, ok := fCtx.Deadline(); ok {
			observedBudget = time.Until(dl)
		}
	})

	reqRaw, _ := json.Marshal(map[string]any{"taskId": "task-prep-1", "syncKey": "local:task-prep-1"})
	longCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp := mgr.handlePeerHandoffPrepare(longCtx, reqRaw)
	if !resp.OK {
		t.Fatalf("handlePeerHandoffPrepare failed: %+v", resp)
	}
	if observedBudget <= 0 || observedBudget > 2100*time.Millisecond {
		t.Fatalf("expected flushTaskBlobs budget to be capped at <=2s, got %v", observedBudget)
	}

	// When remaining RPC deadline is nearly exhausted (<=700ms -> rem <=200ms), flushTaskBlobs must be skipped.
	flushCalled := false
	mgr.SetFlushTaskBlobsFn(func(fCtx context.Context, taskID string) {
		flushCalled = true
	})
	tightCtx, tightCancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer tightCancel()
	resp2 := mgr.handlePeerHandoffPrepare(tightCtx, reqRaw)
	if !resp2.OK {
		t.Fatalf("handlePeerHandoffPrepare (tight ctx) failed: %+v", resp2)
	}
	if flushCalled {
		t.Fatalf("expected flushTaskBlobs to be skipped when remaining RPC budget is too small")
	}
}
