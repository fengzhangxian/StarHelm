package connect

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestPeerScreenStreamEndToEndWatchSwitchAndDirectDeltaPush(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Create Host A (viewer) and Host B (executing host) stores & identities.
	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store A: %v", err)
	}
	defer stA.Close()
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store B: %v", err)
	}
	defer stB.Close()

	pubA, privA, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen key A: %v", err)
	}
	pubB, privB, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen key B: %v", err)
	}
	hostIDA := connectproto.DeriveHostID(pubA)
	hostIDB := connectproto.DeriveHostID(pubB)
	pubAB64 := connectproto.EncodeB64(pubA)
	pubBB64 := connectproto.EncodeB64(pubB)

	_ = stA.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{
		HostID: hostIDA, PubKeyB64: pubAB64, PrivKeyB64: connectproto.EncodeB64(privA),
	})
	_ = stB.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{
		HostID: hostIDB, PubKeyB64: pubBB64, PrivKeyB64: connectproto.EncodeB64(privB),
	})

	// Register Host A as an authorized same-space desktop peer on Host B.
	_ = stB.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "peer_A",
		Name:         "Home PC",
		Platform:     "windows",
		Role:         PeerRoleDesktopPeer,
		HostID:       hostIDA,
		SpaceID:      "space_1",
		DevicePubKey: pubAB64,
		Fingerprint:  connectproto.PubKeyFingerprint(pubA)[:12],
	})

	// Track remote watch callbacks on Host B.
	var watchMu sync.Mutex
	watchCh := make(chan []string, 8)
	var lastWatched []string

	mgrB := NewManager(Options{
		Store: stB,
		ScreenFn: func(_ context.Context, tid string) (string, uint64) {
			if tid == "task_1" {
				return "initial screen 1", 10
			}
			if tid == "task_2" {
				return "initial screen 2", 20
			}
			return "", 0
		},
	})
	defer mgrB.Close()
	mgrB.mu.Lock()
	mgrB.running = true
	mgrB.peerRelayOnly = true // Verify desktop-peer streaming works even when mobile connect is off!
	mgrB.hostID = hostIDB
	mgrB.hostName = "Office PC"
	mgrB.hostPub = pubB
	mgrB.hostPriv = privB
	mgrB.mu.Unlock()
	mgrB.SetOnRemoteWatchChanged(func(ids []string) {
		watchMu.Lock()
		lastWatched = append([]string(nil), ids...)
		watchMu.Unlock()
		select {
		case watchCh <- append([]string(nil), ids...):
		default:
		}
	})

	srvB := httptest.NewServer(mgrB.bridgeHandler())
	defer srvB.Close()

	// Host A knows Host B via paired desktop peer + SyncStatus routes.
	_ = stA.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "peer_B",
		Name:         "Office PC",
		Platform:     "windows",
		Role:         PeerRoleDesktopPeer,
		HostID:       hostIDB,
		SpaceID:      "space_1",
		DevicePubKey: pubBB64,
		Fingerprint:  connectproto.PubKeyFingerprint(pubB)[:12],
	})

	mgrA := NewManager(Options{Store: stA})
	defer mgrA.Close()
	mgrA.mu.Lock()
	mgrA.hostID = hostIDA
	mgrA.hostName = "Home PC"
	mgrA.hostPub = pubA
	mgrA.hostPriv = privA
	mgrA.mu.Unlock()
	mgrA.SetSyncCoordinator(&stubSyncCoord{
		enabled:      true,
		selfHostID:   hostIDA,
		selfHostName: "Home PC",
		spaceID:      "space_1",
		status: &domain.SyncStatus{
			Enabled:  true,
			SpaceID:  "space_1",
			HostID:   hostIDA,
			HostName: "Home PC",
			Members: []domain.SyncGroupMember{
				{HostID: hostIDB, HostName: "Office PC", Role: domain.SyncRoleDesktopAdmin, PubKey: pubBB64},
			},
			Peers: []domain.SyncPeerProfile{
				{HostID: hostIDB, HostName: "Office PC", Online: true, ConnectRoutes: []string{srvB.URL}},
			},
		},
	})

	framesCh := make(chan map[string]any, 16)
	mgrA.WatchRemoteTaskScreen(ctx, hostIDB, "local_1", "task_1", "", func(localTaskID string, payload map[string]any) {
		framesCh <- payload
	})

	// 1. Expect initial full screen pushed immediately upon WS connect.
	select {
	case fr := <-framesCh:
		if fr["taskId"] != "local_1" || fr["screen"] != "initial screen 1" || fr["remoteStream"] != true {
			t.Fatalf("unexpected initial frame: %+v", fr)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for initial remote screen frame")
	}
	if !mgrA.RemoteScreenStreamActive("local_1") {
		t.Fatal("expected RemoteScreenStreamActive(local_1) == true")
	}

	// Verify Host B recorded focus watch on task_1.
	watchMu.Lock()
	gotWatch := append([]string(nil), lastWatched...)
	watchMu.Unlock()
	if len(gotWatch) != 1 || gotWatch[0] != "task_1" {
		t.Fatalf("expected Host B watching [task_1], got %v", gotWatch)
	}

	// 2. Broadcast a live delta frame on Host B and verify sub-second direct push to Host A!
	t0 := time.Now()
	mgrB.BroadcastDesktopEvent("task:screen", map[string]any{
		"taskId":    "task_1",
		"delta":     true,
		"baseSeq":   uint64(10),
		"seq":       uint64(11),
		"keepLines": 1,
		"tail":      "streamed line",
	})
	select {
	case fr := <-framesCh:
		if fr["taskId"] != "local_1" || fr["delta"] != true || fr["tail"] != "streamed line" {
			t.Fatalf("unexpected delta frame: %+v", fr)
		}
		if elapsed := time.Since(t0); elapsed > 500*time.Millisecond {
			t.Fatalf("delta push too slow: %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pushed delta frame")
	}

	// 3. Switch watch to task_2 over the SAME persistent WS (zero re-handshake) and verify initial screen 2 arrives!
	mgrA.WatchRemoteTaskScreen(ctx, hostIDB, "local_2", "task_2", "", func(localTaskID string, payload map[string]any) {
		framesCh <- payload
	})
	select {
	case fr := <-framesCh:
		if fr["taskId"] != "local_2" || fr["screen"] != "initial screen 2" {
			t.Fatalf("unexpected switched frame: %+v", fr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for switched task_2 initial frame")
	}

	// 4. Stop watching -> Host B clears remote watch boost!
	mgrA.StopRemoteTaskScreenWatch()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		watchMu.Lock()
		n := len(lastWatched)
		watchMu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	watchMu.Lock()
	finalWatch := append([]string(nil), lastWatched...)
	watchMu.Unlock()
	if len(finalWatch) != 0 {
		t.Fatalf("expected Host B remote watches cleared after stop, got %v", finalWatch)
	}
}

func TestPeerScreenStreamIsolatedFromRPCRehandshakeAndUpgradesMismatchedDelta(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store A: %v", err)
	}
	defer stA.Close()
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store B: %v", err)
	}
	defer stB.Close()

	pubA, privA, _ := ed25519.GenerateKey(rand.Reader)
	pubB, privB, _ := ed25519.GenerateKey(rand.Reader)
	hostIDA := connectproto.DeriveHostID(pubA)
	hostIDB := connectproto.DeriveHostID(pubB)
	pubAB64 := connectproto.EncodeB64(pubA)
	pubBB64 := connectproto.EncodeB64(pubB)

	_ = stA.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{
		HostID: hostIDA, PubKeyB64: pubAB64, PrivKeyB64: connectproto.EncodeB64(privA),
	})
	_ = stB.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{
		HostID: hostIDB, PubKeyB64: pubBB64, PrivKeyB64: connectproto.EncodeB64(privB),
	})
	_ = stB.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID: "peer_A", Name: "Home PC", Platform: "windows", Role: PeerRoleDesktopPeer,
		HostID: hostIDA, SpaceID: "space_1", DevicePubKey: pubAB64,
		Fingerprint: connectproto.PubKeyFingerprint(pubA)[:12],
	})
	_ = stA.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID: "peer_B", Name: "Office PC", Platform: "windows", Role: PeerRoleDesktopPeer,
		HostID: hostIDB, SpaceID: "space_1", DevicePubKey: pubBB64,
		Fingerprint: connectproto.PubKeyFingerprint(pubB)[:12],
	})

	var scrMu sync.Mutex
	curScr := "line 1"
	var curSeq uint64 = 10

	mgrB := NewManager(Options{
		Store: stB,
		RPCFn: func(_ context.Context, action string, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "action": action}, nil
		},
		ScreenFn: func(_ context.Context, tid string) (string, uint64) {
			if tid != "task_1" {
				return "", 0
			}
			scrMu.Lock()
			defer scrMu.Unlock()
			return curScr, curSeq
		},
	})
	defer mgrB.Close()
	mgrB.mu.Lock()
	mgrB.running = true
	mgrB.peerRelayOnly = true
	mgrB.hostID = hostIDB
	mgrB.hostName = "Office PC"
	mgrB.hostPub = pubB
	mgrB.hostPriv = privB
	mgrB.mu.Unlock()

	srvB := httptest.NewServer(mgrB.bridgeHandler())
	defer srvB.Close()

	mgrA := NewManager(Options{Store: stA})
	defer mgrA.Close()
	mgrA.mu.Lock()
	mgrA.hostID = hostIDA
	mgrA.hostName = "Home PC"
	mgrA.hostPub = pubA
	mgrA.hostPriv = privA
	mgrA.mu.Unlock()
	mgrA.SetSyncCoordinator(&stubSyncCoord{
		enabled: true, selfHostID: hostIDA, selfHostName: "Home PC", spaceID: "space_1",
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: "space_1", HostID: hostIDA, HostName: "Home PC",
			Members: []domain.SyncGroupMember{{HostID: hostIDB, HostName: "Office PC", Role: domain.SyncRoleDesktopAdmin, PubKey: pubBB64}},
			Peers:   []domain.SyncPeerProfile{{HostID: hostIDB, HostName: "Office PC", Online: true, ConnectRoutes: []string{srvB.URL}}},
		},
	})

	framesCh := make(chan map[string]any, 16)
	mgrA.WatchRemoteTaskScreen(ctx, hostIDB, "local_1", "task_1", "", func(_ string, payload map[string]any) {
		framesCh <- payload
	})

	// Wait for initial WS screen frame.
	select {
	case fr := <-framesCh:
		if fr["screen"] != "line 1" {
			t.Fatalf("unexpected initial frame: %+v", fr)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for initial frame")
	}

	// 1. Force multiple HTTP RPC handshakes (simulating concurrent CallPeerAction + session invalidation).
	// The live WS stream MUST NOT be evicted or disconnected!
	pc := mgrA.getOrCreatePeerClient(ctx)
	for i := 0; i < 3; i++ {
		pc.InvalidateSession(hostIDB)
		resp, err := mgrA.CallPeerAction(ctx, hostIDB, "mobile.getTaskScreen", map[string]any{"taskId": "task_1"}, "")
		if err != nil || !resp.OK {
			t.Fatalf("CallPeerAction iteration %d failed: resp=%+v err=%v", i, resp, err)
		}
	}
	if !mgrA.RemoteScreenStreamActive("local_1") {
		t.Fatal("live WS stream was killed by concurrent RPC re-handshakes!")
	}

	// 2. Broadcast a mismatched delta (baseSeq=99 != peer's seq 10) and verify Host B automatically
	// upgrades it to a full frame instead of forwarding an unapplicable delta that UI would drop!
	scrMu.Lock()
	curScr = "line 1\nline 2\nline 3"
	curSeq = 100
	scrMu.Unlock()
	mgrB.BroadcastDesktopEvent("task:screen", map[string]any{
		"taskId":    "task_1",
		"delta":     true,
		"baseSeq":   uint64(99),
		"seq":       uint64(100),
		"keepLines": 2,
		"tail":      "line 3",
		"mainHash":  "mh_100",
	})
	select {
	case fr := <-framesCh:
		if fr["delta"] == true {
			t.Fatalf("expected mismatched delta to be upgraded to full frame, got delta: %+v", fr)
		}
		if fr["screen"] != "line 1\nline 2\nline 3" {
			t.Fatalf("unexpected upgraded full screen: %+v", fr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for upgraded full frame after RPC re-handshakes")
	}

	// 3. Now that peer is synced at seq=100 & mainHash=mh_100, a matching delta MUST flow directly as delta!
	mgrB.BroadcastDesktopEvent("task:screen", map[string]any{
		"taskId":    "task_1",
		"delta":     true,
		"baseSeq":   uint64(100),
		"seq":       uint64(101),
		"keepLines": 3,
		"tail":      "line 4",
		"mainHash":  "mh_101",
	})
	select {
	case fr := <-framesCh:
		if fr["delta"] != true || fr["tail"] != "line 4" {
			t.Fatalf("expected matching delta frame after sync, got: %+v", fr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for matching delta frame")
	}

	// 4. A dockOnly frame with mismatched mainHash MUST auto-upgrade to full frame instead of being dropped!
	scrMu.Lock()
	curScr = "line 1\nline 2\nline 3\nline 4\nline 5"
	curSeq = 102
	scrMu.Unlock()
	mgrB.BroadcastDesktopEvent("task:screen", map[string]any{
		"taskId":     "task_1",
		"dockOnly":   true,
		"mainHash":   "mh_different",
		"dockScreen": "spinner",
	})
	select {
	case fr := <-framesCh:
		if fr["dockOnly"] == true {
			t.Fatalf("expected mismatched dockOnly to upgrade to full frame, got: %+v", fr)
		}
		if fr["screen"] != "line 1\nline 2\nline 3\nline 4\nline 5" {
			t.Fatalf("unexpected upgraded dockOnly full screen: %+v", fr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for upgraded dockOnly full frame")
	}
}
