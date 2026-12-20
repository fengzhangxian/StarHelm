package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/connect"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/relay"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
	synceng "starhelm/internal/sync"
)

func TestWave10AutoPeerRelayTunnelAndProfilePublishOnCreateSyncSpace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	relaySrv, err := relay.NewServer(relay.ServerConfig{
		SyncDataDir: t.TempDir(),
		AdminToken:  "w10-test-adm",
	})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	defer relaySrv.Close()
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	// Switch relay registration mode to open so createSyncSpace works end-to-end against real HTTP Relay.
	cfgReq, _ := http.NewRequestWithContext(ctx, http.MethodPut, relayHTTP.URL+"/admin/api/config", strings.NewReader(`{"registrationMode":"open"}`))
	cfgReq.Header.Set("Content-Type", "application/json")
	cfgReq.Header.Set("Authorization", "Bearer w10-test-adm")
	cfgResp, err := http.DefaultClient.Do(cfgReq)
	if err != nil {
		t.Fatalf("enable open registration: %v", err)
	}
	_ = cfgResp.Body.Close()
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("enable open registration status=%d", cfgResp.StatusCode)
	}

	// Boot Host A with Mobile Connect OFF and Sync initially disabled.
	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open A: %v", err)
	}
	defer stA.Close()

	schedA := scheduler.New(stA, probe.New(), sources.NewSyncer(stA), agents.NewRegistry(), nil, func(string, any) {})
	svcA := NewService(stA, schedA, nil, nil, true)
	connA := connect.NewManager(connect.Options{
		Store:  stA,
		RPCFn:  svcA.Call,
		SnapFn: schedA.Snapshot,
	})
	defer connA.Close()
	svcA.SetConnectManager(connA)
	go connA.RunLoop(ctx)

	// Confirm initially idle (Connect OFF, Sync OFF -> PeerTunnelReachable == false).
	time.Sleep(60 * time.Millisecond)
	if connA.PeerTunnelReachable() || connA.IsEnabled() || connA.Status(ctx).Enabled {
		t.Fatalf("expected Connect completely idle before creating Sync Space")
	}

	// Create Relay Sync Space via Service RPC (createSyncSpace) WITHOUT turning on Mobile Connect!
	createRaw, _ := json.Marshal(synceng.CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    relayHTTP.URL,
	})
	if _, err := svcA.Call(ctx, "createSyncSpace", createRaw); err != nil {
		t.Fatalf("createSyncSpace: %v", err)
	}

	// Connect Manager must automatically enter peerRelayOnly mode and connect to Relay.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if connA.PeerTunnelReachable() && connA.Status(ctx).RelayConnected {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !connA.PeerTunnelReachable() || !connA.Status(ctx).RelayConnected {
		t.Fatalf("expected peerRelayOnly tunnel to auto-connect after createSyncSpace, status=%+v", connA.Status(ctx))
	}
	if connA.Status(ctx).Enabled {
		t.Fatalf("expected Status().Enabled == false (Mobile Connect toggle stays OFF)")
	}
	if connA.LocalBridgeURL() != "" {
		t.Fatalf("expected no LAN port bound in peerRelayOnly mode, got %q", connA.LocalBridgeURL())
	}

	// Verify Host A's profile.enc was promptly republished with ConnectEnabled == true and Relay route
	// by joining Host B into the same space and inspecting Host A's peer profile!
	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open B: %v", err)
	}
	defer stB.Close()

	engA := svcA.currentSyncEngine()
	if engA == nil {
		t.Fatalf("expected syncEngine initialized after createSyncSpace")
	}
	engB := synceng.NewEngine(synceng.EngineOptions{Store: stB})
	if err := engB.Init(ctx); err != nil {
		t.Fatalf("engB.Init: %v", err)
	}
	defer engB.Close()

	joinID, err := engB.GetJoinIdentity(ctx)
	if err != nil {
		t.Fatalf("engB.GetJoinIdentity: %v", err)
	}
	if _, err := engA.ApproveJoinMember(ctx, domain.SyncGroupMember{
		HostID:       joinID.HostID,
		HostName:     joinID.HostName,
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       joinID.PubKey,
		X25519PubKey: joinID.X25519PubKey,
	}); err != nil {
		t.Fatalf("ApproveJoinMember B: %v", err)
	}
	pairSess, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("StartPairing: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatalf("engB.JoinSpace: %v", err)
	}

	// Poll Host B briefly until it sees Host A's republished profile.enc with ConnectEnabled == true
	// AND MobileConnectEnabled == false (peerRelayOnly mode).
	var sawConnectEnabled bool
	var sawMobileConnectDisabled bool
	var sawRelayRoute bool
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		engB.RefreshPeerProfiles(ctx)
		stSyncB := engB.Status(ctx)
		for _, p := range stSyncB.Peers {
			if strings.EqualFold(p.HostID, engA.SelfHostID()) {
				if p.ConnectEnabled != nil && *p.ConnectEnabled {
					sawConnectEnabled = true
				}
				if p.MobileConnectEnabled != nil && !*p.MobileConnectEnabled {
					sawMobileConnectDisabled = true
				}
				for _, rt := range p.ConnectRoutes {
					if strings.HasPrefix(rt, relayHTTP.URL+"/h/") {
						sawRelayRoute = true
					}
				}
			}
		}
		if sawConnectEnabled && sawMobileConnectDisabled && sawRelayRoute {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !sawConnectEnabled || !sawMobileConnectDisabled || !sawRelayRoute {
		t.Fatalf("expected Host B to see Host A ConnectEnabled=true, MobileConnectEnabled=false & Relay route via profile.enc (sawConnect=%v sawMobileOff=%v sawRoute=%v)",
			sawConnectEnabled, sawMobileConnectDisabled, sawRelayRoute)
	}

	// Enabling full Mobile Connect via saveSettings must republish profile.enc with MobileConnectEnabled == true.
	cfgEnableMobile, err := stA.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings A (enable mobile): %v", err)
	}
	cc := cfgEnableMobile.EffectiveConnectConfig()
	cc.Enabled = true
	cfgEnableMobile.Connect = &cc
	enableRaw, _ := json.Marshal(cfgEnableMobile)
	if _, err := svcA.Call(ctx, "saveSettings", enableRaw); err != nil {
		t.Fatalf("saveSettings enable mobile connect: %v", err)
	}
	var sawMobileConnectEnabled bool
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		engB.RefreshPeerProfiles(ctx)
		stSyncB := engB.Status(ctx)
		for _, p := range stSyncB.Peers {
			if strings.EqualFold(p.HostID, engA.SelfHostID()) {
				if p.ConnectEnabled != nil && *p.ConnectEnabled && p.MobileConnectEnabled != nil && *p.MobileConnectEnabled {
					sawMobileConnectEnabled = true
				}
			}
		}
		if sawMobileConnectEnabled {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !sawMobileConnectEnabled {
		t.Fatalf("expected Host B to see Host A ConnectEnabled=true & MobileConnectEnabled=true after enabling Mobile Connect")
	}

	// Disable Mobile Connect again before testing sync teardown.
	cfgDisableMobile, err := stA.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings A (disable mobile): %v", err)
	}
	ccOff := cfgDisableMobile.EffectiveConnectConfig()
	ccOff.Enabled = false
	cfgDisableMobile.Connect = &ccOff
	disableMobileRaw, _ := json.Marshal(cfgDisableMobile)
	if _, err := svcA.Call(ctx, "saveSettings", disableMobileRaw); err != nil {
		t.Fatalf("saveSettings disable mobile connect: %v", err)
	}

	// Disabling Sync via saveSettings must tear down peerRelayOnly tunnel cleanly.
	cfgA, err := stA.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings A: %v", err)
	}
	sc := cfgA.EffectiveSyncConfig()
	sc.Enabled = false
	cfgA.Sync = &sc
	saveRaw, _ := json.Marshal(cfgA)
	if _, err := svcA.Call(ctx, "saveSettings", saveRaw); err != nil {
		t.Fatalf("saveSettings disable sync: %v", err)
	}

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if !connA.PeerTunnelReachable() && !connA.Status(ctx).RelayConnected {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if connA.PeerTunnelReachable() || connA.Status(ctx).RelayConnected {
		t.Fatalf("expected peerRelayOnly tunnel stopped after disabling Sync, status=%+v", connA.Status(ctx))
	}
}
