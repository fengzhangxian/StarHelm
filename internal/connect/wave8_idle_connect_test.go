package connect

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/relay"
	"starhelm/internal/store"
)

func TestConnectNetworkWatchIntervalAndFingerprint(t *testing.T) {
	if connectNetworkWatchInterval != 15*time.Second {
		t.Fatalf("expected connectNetworkWatchInterval=15s, got %v", connectNetworkWatchInterval)
	}
	fp1 := InterfaceFingerprint()
	fp2 := InterfaceFingerprint()
	if fp1 != fp2 {
		t.Fatalf("expected deterministic InterfaceFingerprint, got %q vs %q", fp1, fp2)
	}
}

func TestConnectIdleRelayNoPollingAndWakesOnAllowRelayToggle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	// Start Connect with AllowRelay=false and a valid RelayURL.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Idle-Relay-Host"
		cc.AllowLAN = false
		cc.AllowTailscale = false
		cc.AllowRelay = false
		cc.RelayURL = relayHTTP.URL
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings(AllowRelay=false): %v", err)
	}

	mgr := NewManager(Options{Store: st})
	defer mgr.Close()
	go mgr.RunLoop(ctx)

	waitUntil(t, 3*time.Second, func() bool {
		return mgr.IsEnabled()
	}, "manager running with AllowRelay=false")

	// Give watchNetworkAndRunTunnel a moment to park on wakeTunnelCh, and verify relay stays disconnected.
	time.Sleep(150 * time.Millisecond)
	if st0 := mgr.Status(ctx); st0.RelayConnected {
		t.Fatalf("expected RelayConnected=false when AllowRelay=false")
	}

	// Enable AllowRelay=true and notify via OnSettingsChanged: must wake immediately without any 10s poll timer.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := s.EffectiveConnectConfig()
		cc.AllowRelay = true
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings(AllowRelay=true): %v", err)
	}
	start := time.Now()
	mgr.OnSettingsChanged(ctx)

	waitUntil(t, 4*time.Second, func() bool {
		return mgr.Status(ctx).RelayConnected
	}, "relay tunnel wakes immediately on AllowRelay=true")
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("expected immediate wake on AllowRelay=true, took %v", elapsed)
	}

	// Disable AllowRelay=false and notify via OnSettingsChanged: must tear down active tunnel promptly.
	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		cc := s.EffectiveConnectConfig()
		cc.AllowRelay = false
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings(AllowRelay=false #2): %v", err)
	}
	mgr.OnSettingsChanged(ctx)

	waitUntil(t, 4*time.Second, func() bool {
		return !mgr.Status(ctx).RelayConnected
	}, "relay tunnel disconnects promptly on AllowRelay=false")

	// WakeTunnel must be safe and non-blocking even when called repeatedly.
	mgr.WakeTunnel()
	mgr.WakeTunnel()
}
