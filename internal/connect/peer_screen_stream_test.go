package connect

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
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
