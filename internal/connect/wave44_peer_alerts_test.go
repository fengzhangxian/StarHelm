package connect

import (
	"context"
	"crypto/ed25519"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func TestWave44PullMissingMobilePushContinuesPastPeerWithAlreadyKnownDevice(t *testing.T) {
	ctx := context.Background()

	stA, mgrA, _ := mustOpenConnectManager(t, "Desktop-A", "", nil, nil)
	stB, mgrB, _ := mustOpenConnectManager(t, "Desktop-B", "", nil, nil)
	stC, mgrC, _ := mustOpenConnectManager(t, "Desktop-C", "", nil, nil)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostBID, hostBPub, _ := mgrB.HostIdentity()
	hostCID, hostCPub, _ := mgrC.HostIdentity()

	// listOnlineDesktopPeerTargets sorts targets by HostID ascending.
	// Ensure Desktop A is strictly queried BEFORE Desktop B.
	if hostAID > hostBID {
		stA, stB = stB, stA
		mgrA, mgrB = mgrB, mgrA
		hostAID, hostBID = hostBID, hostAID
		hostAPub, hostBPub = hostBPub, hostAPub
	}

	m1Pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate M1 key: %v", err)
	}
	m2Pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate M2 key: %v", err)
	}
	m1PubB64 := connectproto.EncodeB64(m1Pub)
	m2PubB64 := connectproto.EncodeB64(m2Pub)
	m1HostID := connectproto.DeriveHostID(m1Pub)
	m2HostID := connectproto.DeriveHostID(m2Pub)

	const spaceID = "space_w44_multi_mobile_push"
	connOn := true
	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostBPub)},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostCPub)},
		{HostID: m1HostID, HostName: "Phone-M1", Role: domain.SyncRoleMobileClient, PubKey: m1PubB64},
		{HostID: m2HostID, HostName: "Phone-M2", Role: domain.SyncRoleMobileClient, PubKey: m2PubB64},
	}
	now := time.Now().UTC()
	peers := []domain.SyncPeerProfile{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: now},
		{HostID: hostBID, HostName: "Desktop-B", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrB.LocalBridgeURL()}, LastHeartbeat: now},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrC.LocalBridgeURL()}, LastHeartbeat: now},
	}
	mkCoord := func(hid, hname string) *stubSyncCoord {
		return &stubSyncCoord{
			enabled:      true,
			selfHostID:   hid,
			selfHostName: hname,
			spaceID:      spaceID,
			status: &domain.SyncStatus{
				Enabled:     true,
				SpaceID:     spaceID,
				HostID:      hid,
				HostName:    hname,
				GroupEpoch:  1,
				MailboxKind: domain.SyncMailboxRelay,
				Members:     members,
				Peers:       peers,
			},
		}
	}

	// Pair desktop peers with each other so peer.listMobilePush RPC auth passes.
	upsertDesktopPeer := func(st interface {
		UpsertPairedPeer(context.Context, domain.PairedMobileDevice) error
	}, hid, hname string, pub ed25519.PublicKey) {
		if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
			ID:           "peer_" + hid,
			DevicePubKey: connectproto.EncodeB64(pub),
			Fingerprint:  connectproto.PubKeyFingerprint(pub),
			Name:         hname,
			Platform:     "desktop",
			Role:         PeerRoleDesktopPeer,
			SpaceID:      spaceID,
			HostID:       hid,
			PairedAt:     now,
		}); err != nil {
			t.Fatalf("UpsertPairedPeer(%s): %v", hname, err)
		}
	}
	upsertDesktopPeer(stA, hostCID, "Desktop-C", hostCPub)
	upsertDesktopPeer(stB, hostCID, "Desktop-C", hostCPub)
	upsertDesktopPeer(stC, hostAID, "Desktop-A", hostAPub)
	upsertDesktopPeer(stC, hostBID, "Desktop-B", hostBPub)

	mkMobile := func(id, name string, pub ed25519.PublicKey, token string) domain.PairedMobileDevice {
		return domain.PairedMobileDevice{
			ID:               "mob_" + id,
			DevicePubKey:     connectproto.EncodeB64(pub),
			Fingerprint:      connectproto.PubKeyFingerprint(pub),
			Name:             name,
			Platform:         "ios",
			Role:             PeerRoleMobile,
			SpaceID:          spaceID,
			HostID:           id,
			PushToken:        token,
			PushChannel:      "apns",
			NotifyCheckpoint: true,
			NotifyDone:       true,
			PairedAt:         now,
		}
	}

	// Desktop A returns ONLY [M1] (M2 has empty PushToken on A).
	if err := stA.UpsertPairedPeer(ctx, mkMobile(m1HostID, "Phone-M1", m1Pub, "apns-m1-from-a")); err != nil {
		t.Fatalf("seed A M1: %v", err)
	}
	if err := stA.UpsertPairedPeer(ctx, mkMobile(m2HostID, "Phone-M2", m2Pub, "")); err != nil {
		t.Fatalf("seed A M2: %v", err)
	}

	// Desktop B returns ONLY [M2] (M1 has empty PushToken on B).
	if err := stB.UpsertPairedPeer(ctx, mkMobile(m1HostID, "Phone-M1", m1Pub, "")); err != nil {
		t.Fatalf("seed B M1: %v", err)
	}
	if err := stB.UpsertPairedPeer(ctx, mkMobile(m2HostID, "Phone-M2", m2Pub, "apns-m2-from-b")); err != nil {
		t.Fatalf("seed B M2: %v", err)
	}

	// Desktop C already has M1's token, and is missing M2's token.
	if err := stC.UpsertPairedPeer(ctx, mkMobile(m1HostID, "Phone-M1", m1Pub, "apns-m1-local-c")); err != nil {
		t.Fatalf("seed C M1: %v", err)
	}
	if err := stC.UpsertPairedPeer(ctx, mkMobile(m2HostID, "Phone-M2", m2Pub, "")); err != nil {
		t.Fatalf("seed C M2: %v", err)
	}

	mgrA.SetSyncCoordinator(mkCoord(hostAID, "Desktop-A"))
	mgrB.SetSyncCoordinator(mkCoord(hostBID, "Desktop-B"))
	mgrC.SetSyncCoordinator(mkCoord(hostCID, "Desktop-C"))

	// Confirm target ordering puts Desktop A before Desktop B.
	targets := mgrC.listOnlineDesktopPeerTargets(ctx)
	if len(targets) != 2 || targets[0].HostID != hostAID || targets[1].HostID != hostBID {
		t.Fatalf("expected targets [%s, %s], got %+v", hostAID, hostBID, targets)
	}

	// Desktop C pulls missing push tokens: must NOT break after Desktop A returns [M1],
	// must continue to Desktop B and persist M2's token.
	merged := mgrC.PullMissingMobilePushFromPeers(ctx)
	if merged != 1 {
		t.Fatalf("PullMissingMobilePushFromPeers merged = %d, want 1", merged)
	}

	devM2, err := stC.GetPairedMobileDeviceByPubKey(ctx, m2PubB64)
	if err != nil || devM2 == nil || devM2.PushToken != "apns-m2-from-b" {
		t.Fatalf("expected Desktop C to persist M2 token apns-m2-from-b, got dev=%+v err=%v", devM2, err)
	}
	devM1, err := stC.GetPairedMobileDeviceByPubKey(ctx, m1PubB64)
	if err != nil || devM1 == nil || devM1.PushToken != "apns-m1-local-c" {
		t.Fatalf("expected Desktop C M1 token to remain apns-m1-local-c, got dev=%+v err=%v", devM1, err)
	}

	// Once all mobile devices have PushToken, a subsequent pull is a no-op.
	mgrC.peerAlertMu.Lock()
	mgrC.lastPushPullAt = time.Time{}
	mgrC.peerAlertMu.Unlock()
	if again := mgrC.PullMissingMobilePushFromPeers(ctx); again != 0 {
		t.Fatalf("expected 0 merged when no mobile push tokens are missing, got %d", again)
	}
}
