package app

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	synceng "starhelm/internal/sync"
	"starhelm/internal/sync/mailbox"
	"starhelm/internal/updater"
)

func setupWave41SyncService(t *testing.T) (*Service, *synceng.Engine, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mb := mailbox.NewMemoryMailbox(true)
	eng := synceng.NewEngine(synceng.EngineOptions{
		Store: st,
		MailboxFactory: func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
			return mb, nil
		},
	})
	if err := eng.Init(ctx); err != nil {
		t.Fatalf("eng.Init: %v", err)
	}
	if _, _, err := eng.CreateSpace(ctx, synceng.CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://mem-relay.local",
	}); err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	svc.SetSyncEngine(eng)
	svc.updCheckFn = func(_ context.Context) (updater.CheckResult, error) {
		return updater.CheckResult{
			CurrentVersion: "0.1.224",
			LatestVersion:  "0.1.225",
			HasUpdate:      true,
		}, nil
	}
	return svc, eng, eng.SelfHostID()
}

func TestWave41MultiHostUpdateCoversPeersWhenMembersEmpty(t *testing.T) {
	ctx := context.Background()
	svc, _, selfHostID := setupWave41SyncService(t)

	now := time.Now().UTC()
	connOff := false
	coord := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   selfHostID,
		selfHostName: "Self-Desktop",
		spaceID:      "space_w41_empty_members",
		status: &domain.SyncStatus{
			Enabled:  true,
			SpaceID:  "space_w41_empty_members",
			HostID:   selfHostID,
			HostName: "Self-Desktop",
			Members:  nil, // Simulate empty/lagging st.Members
			Peers: []domain.SyncPeerProfile{
				{
					HostID: selfHostID, HostName: "Self-Desktop", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
				},
				{
					HostID: "peer_hb_admin", HostName: "Heartbeat-Admin", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
				},
				{
					HostID: "peer_hb_empty_role", HostName: "Heartbeat-LegacyRole", Role: "",
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
				},
				{
					HostID: "peer_mobile", HostName: "Mobile-Viewer", Role: domain.SyncRoleMobileClient,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
				},
				{
					HostID: "peer_latest", HostName: "Already-Latest", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.225", LastHeartbeat: now,
				},
				{
					HostID: "peer_old_unsupported", HostName: "Old-Desktop", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.220", LastHeartbeat: now,
				},
			},
		},
	}
	svc.syncStatusFn = coord.Status

	// 1. checkMultiHostUpdates must surface heartbeat-discovered desktop peers even when st.Members is empty.
	rawCheck, err := svc.Call(ctx, "checkMultiHostUpdates", json.RawMessage(`{"pollOnly":false}`))
	if err != nil {
		t.Fatalf("checkMultiHostUpdates: %v", err)
	}
	chkRes := rawCheck.(MultiHostUpdateCheckResult)
	byID := make(map[string]MultiHostPeerUpdateInfo, len(chkRes.Peers))
	for _, p := range chkRes.Peers {
		byID[p.HostID] = p
	}
	if _, exists := byID["peer_mobile"]; exists {
		t.Fatalf("mobile peer should not be included in desktop update check: %+v", byID["peer_mobile"])
	}
	for _, wantID := range []string{selfHostID, "peer_hb_admin", "peer_hb_empty_role", "peer_latest", "peer_old_unsupported"} {
		if _, ok := byID[wantID]; !ok {
			t.Fatalf("expected peer %q in checkMultiHostUpdates result, got keys=%v", wantID, byID)
		}
	}
	if !byID["peer_hb_admin"].NeedsUpdate || !byID["peer_hb_admin"].SupportsRemoteUpdate {
		t.Fatalf("expected peer_hb_admin updatable, got %+v", byID["peer_hb_admin"])
	}
	if !byID["peer_hb_empty_role"].NeedsUpdate || !byID["peer_hb_empty_role"].SupportsRemoteUpdate {
		t.Fatalf("expected peer_hb_empty_role updatable, got %+v", byID["peer_hb_empty_role"])
	}

	// 2. triggerMultiHostUpdate with empty hostIDs ("一键全部升级") must dispatch to both outdated updatable st.Peers entries.
	batchRes, err := svc.triggerMultiHostUpdate(ctx, nil, false, "0.1.225", false)
	if err != nil {
		t.Fatalf("triggerMultiHostUpdate: %v", err)
	}
	if len(batchRes.Results) != 2 || batchRes.AcceptedCount != 2 || batchRes.MailboxCount != 2 || batchRes.FailedCount != 0 {
		t.Fatalf("expected 2 accepted mailbox updates (peer_hb_admin + peer_hb_empty_role), got %+v", batchRes)
	}
	gotTargets := make(map[string]MultiHostPeerTriggerResult, len(batchRes.Results))
	for _, r := range batchRes.Results {
		gotTargets[r.HostID] = r
	}
	for _, wantID := range []string{"peer_hb_admin", "peer_hb_empty_role"} {
		r, ok := gotTargets[wantID]
		if !ok || !r.Accepted || r.Channel != "sync_mailbox" || r.TargetVersion != "0.1.225" {
			t.Fatalf("expected accepted sync_mailbox dispatch for %q, got %+v", wantID, r)
		}
	}
}

func TestWave41MultiHostUpdateDeduplicatesMemberAndPeer(t *testing.T) {
	ctx := context.Background()
	svc, _, selfHostID := setupWave41SyncService(t)

	now := time.Now().UTC()
	connOff := false
	coord := &stubAppSyncCoord{
		enabled:      true,
		selfHostID:   selfHostID,
		selfHostName: "Self-Desktop",
		spaceID:      "space_w41_dedup",
		status: &domain.SyncStatus{
			Enabled:  true,
			SpaceID:  "space_w41_dedup",
			HostID:   selfHostID,
			HostName: "Self-Desktop",
			Members: []domain.SyncGroupMember{
				{HostID: selfHostID, HostName: "Self-Desktop", Role: domain.SyncRoleDesktopAdmin},
				{HostID: "peer_in_both", HostName: "Both-PC", Role: domain.SyncRoleDesktopAdmin},
			},
			Peers: []domain.SyncPeerProfile{
				{
					HostID: "PEER_IN_BOTH", HostName: "Both-PC", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
				},
				{
					HostID: "peer_only_hb", HostName: "HB-Only-PC", Role: domain.SyncRoleDesktopAdmin,
					Online: true, ConnectEnabled: &connOff, AppVersion: "0.1.224", LastHeartbeat: now,
				},
			},
		},
	}
	svc.syncStatusFn = coord.Status

	batchRes, err := svc.triggerMultiHostUpdate(ctx, nil, false, "0.1.225", false)
	if err != nil {
		t.Fatalf("triggerMultiHostUpdate: %v", err)
	}
	if len(batchRes.Results) != 2 || batchRes.AcceptedCount != 2 || batchRes.FailedCount != 0 {
		t.Fatalf("expected 2 deduplicated accepted updates, got %+v", batchRes)
	}
}
