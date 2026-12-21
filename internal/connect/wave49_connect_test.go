package connect

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func TestWave49PullMissingMobilePushDoesNotLockOutOnZeroTargetsOrFailedRPC(t *testing.T) {
	ctx := context.Background()

	stA, mgrA, _ := mustOpenConnectManager(t, "Desktop-A", "", nil, nil)
	stC, mgrC, _ := mustOpenConnectManager(t, "Desktop-C", "", nil, nil)

	hostAID, hostAPub, _ := mgrA.HostIdentity()
	hostCID, hostCPub, _ := mgrC.HostIdentity()

	mobPub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate mobile key: %v", err)
	}
	mobPubB64 := connectproto.EncodeB64(mobPub)
	mobHostID := connectproto.DeriveHostID(mobPub)

	const spaceID = "space_w49_pull_lockout"
	now := time.Now().UTC()
	connOn := true

	members := []domain.SyncGroupMember{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostAPub)},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, PubKey: connectproto.EncodeB64(hostCPub)},
		{HostID: mobHostID, HostName: "Phone-M1", Role: domain.SyncRoleMobileClient, PubKey: mobPubB64},
	}

	// Pair Desktop A <-> Desktop C for peer RPC auth.
	if err := stA.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID: "peer_" + hostCID, DevicePubKey: connectproto.EncodeB64(hostCPub),
		Fingerprint: connectproto.PubKeyFingerprint(hostCPub), Name: "Desktop-C",
		Platform: "desktop", Role: PeerRoleDesktopPeer, SpaceID: spaceID, HostID: hostCID, PairedAt: now,
	}); err != nil {
		t.Fatalf("seed A->C peer: %v", err)
	}
	if err := stC.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID: "peer_" + hostAID, DevicePubKey: connectproto.EncodeB64(hostAPub),
		Fingerprint: connectproto.PubKeyFingerprint(hostAPub), Name: "Desktop-A",
		Platform: "desktop", Role: PeerRoleDesktopPeer, SpaceID: spaceID, HostID: hostAID, PairedAt: now,
	}); err != nil {
		t.Fatalf("seed C->A peer: %v", err)
	}

	// Desktop A has the mobile PushToken; Desktop C is missing it.
	if err := stA.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID: "mob_" + mobHostID, DevicePubKey: mobPubB64,
		Fingerprint: connectproto.PubKeyFingerprint(mobPub), Name: "Phone-M1",
		Platform: "ios", Role: PeerRoleMobile, SpaceID: spaceID, HostID: mobHostID,
		PushToken: "apns-tok-from-a", PushChannel: "apns",
		NotifyCheckpoint: true, NotifyDone: true, PairedAt: now, LastSeenAt: &now,
	}); err != nil {
		t.Fatalf("seed A mobile: %v", err)
	}
	if err := stC.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID: "mob_" + mobHostID, DevicePubKey: mobPubB64,
		Fingerprint: connectproto.PubKeyFingerprint(mobPub), Name: "Phone-M1",
		Platform: "ios", Role: PeerRoleMobile, SpaceID: spaceID, HostID: mobHostID,
		PushToken: "", PushChannel: "",
		NotifyCheckpoint: true, NotifyDone: true, PairedAt: now,
	}); err != nil {
		t.Fatalf("seed C mobile: %v", err)
	}

	coordA := &stubSyncCoord{
		enabled: true, selfHostID: hostAID, selfHostName: "Desktop-A", spaceID: spaceID,
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: spaceID, HostID: hostAID, HostName: "Desktop-A",
			GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay, Members: members,
		},
	}
	mgrA.SetSyncCoordinator(coordA)

	// Phase 1: Boot call when 0 desktop peers are online yet.
	coordC := &stubSyncCoord{
		enabled: true, selfHostID: hostCID, selfHostName: "Desktop-C", spaceID: spaceID,
		status: &domain.SyncStatus{
			Enabled: true, SpaceID: spaceID, HostID: hostCID, HostName: "Desktop-C",
			GroupEpoch: 1, MailboxKind: domain.SyncMailboxRelay, Members: members,
			Peers: []domain.SyncPeerProfile{
				{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrC.LocalBridgeURL()}, LastHeartbeat: now},
			},
		},
	}
	mgrC.SetSyncCoordinator(coordC)

	if merged := mgrC.PullMissingMobilePushFromPeers(ctx); merged != 0 {
		t.Fatalf("0-target boot pull expected merged=0, got %d", merged)
	}
	mgrC.peerAlertMu.Lock()
	stampedAfterZero := mgrC.lastPushPullAt
	mgrC.peerAlertMu.Unlock()
	if !stampedAfterZero.IsZero() {
		t.Fatalf("0-target boot pull must NOT stamp lastPushPullAt, got %v", stampedAfterZero)
	}

	// Phase 2: All peer RPCs fail transiently (unreachable route).
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := deadSrv.URL
	deadSrv.Close()

	coordC.status.Peers = []domain.SyncPeerProfile{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{deadURL}, LastHeartbeat: now},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrC.LocalBridgeURL()}, LastHeartbeat: now},
	}
	if merged := mgrC.PullMissingMobilePushFromPeers(ctx); merged != 0 {
		t.Fatalf("failed-RPC pull expected merged=0, got %d", merged)
	}
	mgrC.peerAlertMu.Lock()
	stampedAfterFail := mgrC.lastPushPullAt
	mgrC.peerAlertMu.Unlock()
	if !stampedAfterFail.IsZero() {
		t.Fatalf("all-failed peer RPC pull must NOT stamp lastPushPullAt, got %v", stampedAfterFail)
	}

	// Phase 3: Desktop A route becomes reachable immediately (within the 5-minute window) -> pull must succeed!
	coordC.status.Peers = []domain.SyncPeerProfile{
		{HostID: hostAID, HostName: "Desktop-A", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrA.LocalBridgeURL()}, LastHeartbeat: now},
		{HostID: hostCID, HostName: "Desktop-C", Role: domain.SyncRoleDesktopAdmin, Online: true, ConnectEnabled: &connOn, ConnectRoutes: []string{mgrC.LocalBridgeURL()}, LastHeartbeat: now},
	}
	if merged := mgrC.PullMissingMobilePushFromPeers(ctx); merged != 1 {
		t.Fatalf("immediate retry pull after failure expected merged=1, got %d", merged)
	}
	mgrC.peerAlertMu.Lock()
	stampedAfterSuccess := mgrC.lastPushPullAt
	mgrC.peerAlertMu.Unlock()
	if stampedAfterSuccess.IsZero() {
		t.Fatalf("successful peer RPC pull must stamp lastPushPullAt")
	}
	got, err := stC.GetPairedMobileDeviceByPubKey(ctx, mobPubB64)
	if err != nil || got == nil || got.PushToken != "apns-tok-from-a" {
		t.Fatalf("expected backfilled push token apns-tok-from-a, got dev=%+v err=%v", got, err)
	}
}

func TestWave49BuildPushRecordUsesLastSeenAtAndStaleUpsertPreservesPrefs(t *testing.T) {
	ctx := context.Background()
	st, mgr, _ := mustOpenConnectManager(t, "Desktop-Prefs", "", nil, nil)

	fixedNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	mgr.nowFn = func() time.Time { return fixedNow }

	tOld := fixedNow.Add(-2 * time.Hour)
	tNew := fixedNow.Add(-10 * time.Minute)
	tNewer := fixedNow.Add(5 * time.Minute)

	// 1. buildPushRecord uses *dev.LastSeenAt when non-nil and non-zero, otherwise falls back to now.
	devWithSeen := domain.PairedMobileDevice{
		ID: "mob_seen", DevicePubKey: "pub_seen", SpaceID: "space_1",
		PushToken: "tok1", PushChannel: "apns", LastSeenAt: &tOld,
	}
	rec := mgr.buildPushRecord(ctx, devWithSeen)
	if !rec.UpdatedAt.Equal(tOld) {
		t.Fatalf("buildPushRecord UpdatedAt = %v, want *dev.LastSeenAt (%v)", rec.UpdatedAt, tOld)
	}
	devWithoutSeen := domain.PairedMobileDevice{
		ID: "mob_noseen", DevicePubKey: "pub_noseen", SpaceID: "space_1",
		PushToken: "tok2", PushChannel: "apns", LastSeenAt: nil,
	}
	recNoSeen := mgr.buildPushRecord(ctx, devWithoutSeen)
	if !recNoSeen.UpdatedAt.Equal(fixedNow) {
		t.Fatalf("buildPushRecord without LastSeenAt UpdatedAt = %v, want now (%v)", recNoSeen.UpdatedAt, fixedNow)
	}

	// 2. Stale upsert when existing already has PushToken: must preserve prefs, DND, PushToken, PushChannel, LastSeenAt.
	pub1, _, _ := ed25519.GenerateKey(nil)
	pub1B64 := connectproto.EncodeB64(pub1)
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID: "mob_1", DevicePubKey: pub1B64, Fingerprint: connectproto.PubKeyFingerprint(pub1),
		Name: "Phone-1", Platform: "ios", Role: PeerRoleMobile, SpaceID: "space_1",
		PushToken: "fresh-token", PushChannel: "apns",
		NotifyCheckpoint: false, NotifyDone: true, NotifyCodeReview: false,
		DNDStart: "23:00", DNDEnd: "07:00",
		PairedAt: tOld, LastSeenAt: &tNew,
	}); err != nil {
		t.Fatalf("seed pub1: %v", err)
	}

	if err := mgr.upsertSyncedMobilePush(ctx, PeerMobilePushRecord{
		DevicePubKey: pub1B64, SpaceID: "space_1", Platform: "android",
		PushToken: "stale-token", PushChannel: "fcm",
		NotifyCheckpoint: true, NotifyDone: false, NotifyCodeReview: true,
		DNDStart: "01:00", DNDEnd: "02:00",
		UpdatedAt: tOld,
	}); err != nil {
		t.Fatalf("stale upsert pub1: %v", err)
	}

	got1, err := st.GetPairedMobileDeviceByPubKey(ctx, pub1B64)
	if err != nil || got1 == nil {
		t.Fatalf("get pub1: %v", err)
	}
	if got1.PushToken != "fresh-token" || got1.PushChannel != "apns" ||
		got1.NotifyCheckpoint != false || got1.NotifyDone != true || got1.NotifyCodeReview != false ||
		got1.DNDStart != "23:00" || got1.DNDEnd != "07:00" ||
		got1.LastSeenAt == nil || !got1.LastSeenAt.Equal(tNew) {
		t.Fatalf("stale upsert overwrote fresh mobile device: %+v", got1)
	}

	// 3. Stale upsert when existing has EMPTY PushToken: backfill PushToken/PushChannel ONLY, preserve prefs/DND/LastSeenAt.
	pub2, _, _ := ed25519.GenerateKey(nil)
	pub2B64 := connectproto.EncodeB64(pub2)
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID: "mob_2", DevicePubKey: pub2B64, Fingerprint: connectproto.PubKeyFingerprint(pub2),
		Name: "Phone-2", Platform: "ios", Role: PeerRoleMobile, SpaceID: "space_1",
		PushToken: "", PushChannel: "",
		NotifyCheckpoint: false, NotifyDone: false, NotifyCodeReview: true,
		DNDStart: "22:30", DNDEnd: "06:30",
		PairedAt: tOld, LastSeenAt: &tNew,
	}); err != nil {
		t.Fatalf("seed pub2: %v", err)
	}

	if err := mgr.upsertSyncedMobilePush(ctx, PeerMobilePushRecord{
		DevicePubKey: pub2B64, SpaceID: "space_1",
		PushToken: "backfilled-token", PushChannel: "fcm",
		NotifyCheckpoint: true, NotifyDone: true, NotifyCodeReview: false,
		DNDStart: "00:00", DNDEnd: "05:00",
		UpdatedAt: tOld,
	}); err != nil {
		t.Fatalf("stale backfill pub2: %v", err)
	}

	got2, err := st.GetPairedMobileDeviceByPubKey(ctx, pub2B64)
	if err != nil || got2 == nil {
		t.Fatalf("get pub2: %v", err)
	}
	if got2.PushToken != "backfilled-token" || got2.PushChannel != "fcm" {
		t.Fatalf("expected stale upsert to backfill missing PushToken/PushChannel, got token=%q channel=%q", got2.PushToken, got2.PushChannel)
	}
	if got2.NotifyCheckpoint != false || got2.NotifyDone != false || got2.NotifyCodeReview != true ||
		got2.DNDStart != "22:30" || got2.DNDEnd != "06:30" ||
		got2.LastSeenAt == nil || !got2.LastSeenAt.Equal(tNew) {
		t.Fatalf("stale backfill must NOT overwrite prefs/DND/LastSeenAt, got %+v", got2)
	}

	// 4. Newer record updates prefs, DND, PushToken, PushChannel, and LastSeenAt normally.
	if err := mgr.upsertSyncedMobilePush(ctx, PeerMobilePushRecord{
		DevicePubKey: pub1B64, SpaceID: "space_1",
		PushToken: "newer-token", PushChannel: "fcm",
		NotifyCheckpoint: true, NotifyDone: false, NotifyCodeReview: true,
		DNDStart: "21:00", DNDEnd: "08:00",
		UpdatedAt: tNewer,
	}); err != nil {
		t.Fatalf("newer upsert pub1: %v", err)
	}
	got1After, err := st.GetPairedMobileDeviceByPubKey(ctx, pub1B64)
	if err != nil || got1After == nil {
		t.Fatalf("get pub1 after newer: %v", err)
	}
	if got1After.PushToken != "newer-token" || got1After.PushChannel != "fcm" ||
		got1After.NotifyCheckpoint != true || got1After.NotifyDone != false || got1After.NotifyCodeReview != true ||
		got1After.DNDStart != "21:00" || got1After.DNDEnd != "08:00" ||
		got1After.LastSeenAt == nil || !got1After.LastSeenAt.Equal(tNewer) {
		t.Fatalf("newer upsert did not apply cleanly: %+v", got1After)
	}
}

func sendTestPairRequest(t *testing.T, mgr *Manager, devPub ed25519.PublicKey, devPriv ed25519.PrivateKey, deviceName, platform, accountID, nonce string) (*http.Response, []byte) {
	t.Helper()
	pairSess, err := mgr.StartPairingSession(context.Background())
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	qr := parseTestQR(t, pairSess.PairURI)
	hostPairXPub, err := connectproto.DecodeB64(qr.PairX25519Pub)
	if err != nil {
		t.Fatalf("decode hostPairXPub: %v", err)
	}

	devPubB64 := connectproto.EncodeB64(devPub)
	clientPairX, err := connectproto.GenerateX25519Keypair()
	if err != nil {
		t.Fatalf("GenerateX25519Keypair: %v", err)
	}
	clientPairXPubB64 := connectproto.EncodeB64(clientPairX.PublicKey().Bytes())
	pairTs := mgr.nowFn().UnixMilli()
	pairSig := ed25519.Sign(devPriv, []byte(fmt.Sprintf("starhelm-pair-v1|%s|%s|%s|%s|%d|%s", qr.HostID, qr.PairCode, devPubB64, clientPairXPubB64, pairTs, nonce)))
	plainPair, err := json.Marshal(connectproto.PairRequestBody{
		PairCode:      qr.PairCode,
		DeviceName:    deviceName,
		Platform:      platform,
		AccountID:     accountID,
		DevicePubKey:  devPubB64,
		ClientXPubB64: clientPairXPubB64,
		TsMs:          pairTs,
		Nonce:         nonce,
		SignatureB64:  connectproto.EncodeB64(pairSig),
	})
	if err != nil {
		t.Fatalf("marshal PairRequestBody: %v", err)
	}
	encX, encN, encCT, err := connectproto.EncryptPairPayload(hostPairXPub, qr.HostID, plainPair)
	if err != nil {
		t.Fatalf("EncryptPairPayload: %v", err)
	}
	envBytes, err := json.Marshal(connectproto.PairRequestEnvelope{
		HostID:        qr.HostID,
		DevicePubKey:  devPubB64,
		ClientXPubB64: encX,
		NonceB64:      encN,
		CiphertextB64: encCT,
	})
	if err != nil {
		t.Fatalf("marshal PairRequestEnvelope: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/pair", bytes.NewReader(envBytes))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mgr.handleBridgePair(rec, req)
	resp := rec.Result()
	return resp, rec.Body.Bytes()
}

func TestWave49HandleBridgePairRoleConflictAndPreserveExistingMobileFields(t *testing.T) {
	ctx := context.Background()
	st, mgr, _ := mustOpenConnectManager(t, "Desktop-Pair", "", nil, nil)

	origPairedAt := time.Date(2026, 10, 1, 8, 30, 0, 0, time.UTC)
	pairNow := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	mgr.nowFn = func() time.Time { return pairNow }

	// 1. Existing desktop_peer pubkey must be rejected with HTTP 409 peer_role_conflict (never downgraded).
	peerPub, peerPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair peer: %v", err)
	}
	peerPubB64 := connectproto.EncodeB64(peerPub)
	if err := st.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_desk_99",
		DevicePubKey: peerPubB64,
		Fingerprint:  connectproto.PubKeyFingerprint(peerPub),
		Name:         "Peer-Desktop-99",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_desktop_keep",
		HostID:       "host_desk_99",
		PairedAt:     origPairedAt,
	}); err != nil {
		t.Fatalf("seed desktop peer: %v", err)
	}

	resp, raw := sendTestPairRequest(t, mgr, peerPub, peerPriv, "Spoofed Phone", "ios", "", "w49-nonce-conflict")
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("desktop_peer pair expected 409 Conflict, got %d %s", resp.StatusCode, string(raw))
	}
	var errBody map[string]any
	if err := json.Unmarshal(raw, &errBody); err != nil || errBody["code"] != "peer_role_conflict" {
		t.Fatalf("expected code=peer_role_conflict, got %s", string(raw))
	}
	stillPeer, err := st.GetPairedMobileDeviceByPubKey(ctx, peerPubB64)
	if err != nil || stillPeer == nil || normalizePeerRole(stillPeer.Role) != PeerRoleDesktopPeer || stillPeer.ID != "peer_desk_99" {
		t.Fatalf("desktop_peer entry must remain untouched after 409, got %+v err=%v", stillPeer, err)
	}

	// 2. Re-pairing an existing mobile device must preserve SpaceID, HostID, PushToken, PushChannel,
	//    DNDStart, DNDEnd, Notify*, non-zero PairedAt, and AccountID (when body.AccountID is empty).
	mobPub, mobPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair mobile: %v", err)
	}
	mobPubB64 := connectproto.EncodeB64(mobPub)
	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:               "mob_keep01",
		DevicePubKey:     mobPubB64,
		Fingerprint:      connectproto.PubKeyFingerprint(mobPub),
		Name:             "Old Phone Name",
		Platform:         "ios",
		Role:             PeerRoleMobile,
		SpaceID:          "space_keep01",
		HostID:           "host_keep01",
		AccountID:        "acct_keep01",
		PushToken:        "apns_keep01",
		PushChannel:      "apns",
		DNDStart:         "22:00",
		DNDEnd:           "07:30",
		NotifyCheckpoint: false,
		NotifyDone:       true,
		NotifyCodeReview: false,
		PairedAt:         origPairedAt,
	}); err != nil {
		t.Fatalf("seed existing mobile: %v", err)
	}

	resp, raw = sendTestPairRequest(t, mgr, mobPub, mobPriv, "New Phone Name", "ios", "", "w49-nonce-repair-1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mobile re-pair expected 200 OK, got %d %s", resp.StatusCode, string(raw))
	}
	after1, err := st.GetPairedMobileDeviceByPubKey(ctx, mobPubB64)
	if err != nil || after1 == nil {
		t.Fatalf("get re-paired mobile: %v", err)
	}
	if after1.ID != "mob_keep01" ||
		after1.Name != "New Phone Name" ||
		after1.SpaceID != "space_keep01" ||
		after1.HostID != "host_keep01" ||
		after1.AccountID != "acct_keep01" ||
		after1.PushToken != "apns_keep01" ||
		after1.PushChannel != "apns" ||
		after1.DNDStart != "22:00" ||
		after1.DNDEnd != "07:30" ||
		after1.NotifyCheckpoint != false ||
		after1.NotifyDone != true ||
		after1.NotifyCodeReview != false ||
		!after1.PairedAt.Equal(origPairedAt) {
		t.Fatalf("re-pair did not preserve existing mobile fields: %+v", after1)
	}

	// 3. Re-pairing with an explicit non-empty body.AccountID updates AccountID while still preserving all other fields.
	resp, raw = sendTestPairRequest(t, mgr, mobPub, mobPriv, "New Phone Name 2", "ios", "acct_new02", "w49-nonce-repair-2")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mobile re-pair with new accountId expected 200 OK, got %d %s", resp.StatusCode, string(raw))
	}
	after2, err := st.GetPairedMobileDeviceByPubKey(ctx, mobPubB64)
	if err != nil || after2 == nil {
		t.Fatalf("get re-paired mobile 2: %v", err)
	}
	if after2.AccountID != "acct_new02" ||
		after2.SpaceID != "space_keep01" ||
		after2.PushToken != "apns_keep01" ||
		after2.DNDStart != "22:00" ||
		after2.NotifyCheckpoint != false ||
		!after2.PairedAt.Equal(origPairedAt) {
		t.Fatalf("re-pair with new AccountID failed to update AccountID or preserve other fields: %+v", after2)
	}
}
