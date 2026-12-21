package connect

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func mustSetupWave39PeerTargetManager(t *testing.T) (*Manager, string, string, *PeerClient) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	peerPub, peerPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	peerPubB64 := connectproto.EncodeB64(peerPub)

	cfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	cc := cfg.EffectiveConnectConfig()
	cc.Enabled = true
	cc.AllowLAN = false
	cc.AllowRelay = false
	cfg.Connect = &cc
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			return map[string]any{"pong": true, "action": action}, nil
		},
	})
	t.Cleanup(func() { mgr.Close() })
	mgr.applyFromSettings(ctx)

	if err := st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
		ID:           "wave39-peer-1",
		DevicePubKey: peerPubB64,
		Name:         "Wave39 Peer",
		Role:         PeerRoleDesktopPeer,
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedMobileDevice: %v", err)
	}

	hostID, hostPub, _ := mgr.HostIdentity()
	pc := NewPeerClient(peerPub, peerPriv, nil)
	t.Cleanup(func() { pc.Close() })
	return mgr, hostID, connectproto.EncodeB64(hostPub), pc
}

func TestWave39PeerClientSingleRouteEOFAnd503RetriesWithoutSelfBackoff(t *testing.T) {
	ctx := context.Background()
	mgr, hostID, hostPubB64, pc := mustSetupWave39PeerTargetManager(t)

	var handshakeCount atomic.Int32
	var rpcCount atomic.Int32
	var injectMode atomic.Int32 // 0=normal, 1=drop-with-EOF-once, 2=return-503-once, 3=fail-handshake-and-rpc-503

	relayProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r2.URL.Path, "/h/"+hostID)
		switch r2.URL.Path {
		case "/api/handshake":
			handshakeCount.Add(1)
			if injectMode.Load() == 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"host_syncing"}`))
				return
			}
		case "/api/rpc":
			rpcCount.Add(1)
			mode := injectMode.Load()
			if mode == 1 && injectMode.CompareAndSwap(1, 0) {
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						_ = conn.Close()
						return
					}
				}
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if mode == 2 && injectMode.CompareAndSwap(2, 0) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"host_syncing"}`))
				return
			}
			if mode == 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"host_syncing"}`))
				return
			}
		}
		mgr.bridgeHandler().ServeHTTP(w, r2)
	}))
	defer relayProxy.Close()

	relayRoute := relayProxy.URL + "/h/" + hostID
	target := PeerTarget{
		HostID:     hostID,
		HostPubKey: hostPubB64,
		Routes:     []string{relayRoute},
	}

	// Prime the cached E2EE session on the sole Relay route.
	resp0, status0, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "w39-prime")
	if err != nil || status0 != http.StatusOK || !resp0.OK {
		t.Fatalf("prime CallRPC failed: status=%d resp=%+v err=%v", status0, resp0, err)
	}
	if handshakeCount.Load() != 1 {
		t.Fatalf("expected 1 initial handshake, got %d", handshakeCount.Load())
	}

	// 1. Keep-alive EOF on first /api/rpc must NOT self-backoff the sole Relay route; attempt==1 re-handshakes and succeeds.
	injectMode.Store(1)
	startEOF := time.Now()
	resp1, status1, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "w39-eof")
	elapsedEOF := time.Since(startEOF)
	if err != nil || status1 != http.StatusOK || !resp1.OK {
		t.Fatalf("CallRPC after keep-alive EOF failed: status=%d resp=%+v err=%v", status1, resp1, err)
	}
	if elapsedEOF >= 2*time.Second {
		t.Fatalf("expected immediate retry without 5s backoff lockout on EOF, took %v", elapsedEOF)
	}
	if handshakeCount.Load() != 2 {
		t.Fatalf("expected re-handshake after keep-alive EOF (total 2), got %d", handshakeCount.Load())
	}
	pc.mu.Lock()
	boEOF, hasEOF := pc.routeBackoff[relayRoute]
	pc.mu.Unlock()
	if hasEOF && boEOF.until.After(time.Now()) {
		t.Fatalf("expected sole Relay route not to be backed off after successful EOF retry, got %+v", boEOF)
	}

	// 2. Transient HTTP 503 on first /api/rpc must NOT self-backoff the sole Relay route; attempt==1 re-handshakes and succeeds.
	injectMode.Store(2)
	start503 := time.Now()
	resp2, status2, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "w39-503")
	elapsed503 := time.Since(start503)
	if err != nil || status2 != http.StatusOK || !resp2.OK {
		t.Fatalf("CallRPC after transient 503 failed: status=%d resp=%+v err=%v", status2, resp2, err)
	}
	if elapsed503 >= 2*time.Second {
		t.Fatalf("expected immediate retry without 5s backoff lockout on 503, took %v", elapsed503)
	}
	if handshakeCount.Load() != 3 {
		t.Fatalf("expected re-handshake after transient 503 (total 3), got %d", handshakeCount.Load())
	}
	pc.mu.Lock()
	bo503, has503 := pc.routeBackoff[relayRoute]
	pc.mu.Unlock()
	if has503 && bo503.until.After(time.Now()) {
		t.Fatalf("expected sole Relay route not to be backed off after successful 503 retry, got %+v", bo503)
	}

	// 3. When the re-handshake itself fails on attempt==1, getOrEstablishSession must naturally apply Relay backoff.
	injectMode.Store(3)
	_, _, err = pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "w39-hard-503")
	if err == nil {
		t.Fatalf("expected CallRPC to fail when both RPC and re-handshake return 503")
	}
	pc.mu.Lock()
	boHard, hasHard := pc.routeBackoff[relayRoute]
	pc.mu.Unlock()
	if !hasHard || !boHard.until.After(time.Now()) {
		t.Fatalf("expected Relay route backoff after failed re-handshake, got %+v", boHard)
	}
}

func TestWave39PeerClientMultiRouteFailsOverAndBacksOffDeadLAN(t *testing.T) {
	ctx := context.Background()
	mgr, hostID, hostPubB64, pc := mustSetupWave39PeerTargetManager(t)

	var lanHits atomic.Int32
	var relayHits atomic.Int32
	var relayRPC503Once atomic.Bool

	lanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lanHits.Add(1)
		mgr.bridgeHandler().ServeHTTP(w, r)
	}))
	relayProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayHits.Add(1)
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r2.URL.Path, "/h/"+hostID)
		if r2.URL.Path == "/api/rpc" && relayRPC503Once.CompareAndSwap(true, false) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"transient_relay_503"}`))
			return
		}
		mgr.bridgeHandler().ServeHTTP(w, r2)
	}))
	defer relayProxy.Close()

	relayRoute := relayProxy.URL + "/h/" + hostID
	target := PeerTarget{
		HostID:     hostID,
		HostPubKey: hostPubB64,
		Routes:     []string{lanSrv.URL, relayRoute},
	}

	// First call uses LAN and caches the LAN session.
	resp1, status1, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "w39-lan-1")
	if err != nil || status1 != http.StatusOK || !resp1.OK {
		t.Fatalf("initial LAN CallRPC failed: status=%d resp=%+v err=%v", status1, resp1, err)
	}
	if lanHits.Load() == 0 || relayHits.Load() != 0 {
		t.Fatalf("expected initial RPC on LAN only, got lanHits=%d relayHits=%d", lanHits.Load(), relayHits.Load())
	}

	// Kill LAN -> attempt==0 must back off dead LAN and attempt==1 must immediately fail over to Relay.
	lanSrv.Close()
	resp2, status2, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "w39-failover")
	if err != nil || status2 != http.StatusOK || !resp2.OK {
		t.Fatalf("failover CallRPC to Relay failed: status=%d resp=%+v err=%v", status2, resp2, err)
	}
	if relayHits.Load() == 0 {
		t.Fatalf("expected failover RPC to reach Relay")
	}

	pc.mu.Lock()
	lanBO, hasLanBO := pc.routeBackoff[lanSrv.URL]
	relayBO, hasRelayBO := pc.routeBackoff[relayRoute]
	cachedSess := pc.sessions[hostID]
	pc.mu.Unlock()
	if !hasLanBO || !lanBO.until.After(time.Now()) {
		t.Fatalf("expected dead LAN route %q to be backed off, got %+v", lanSrv.URL, lanBO)
	}
	if hasRelayBO && relayBO.until.After(time.Now()) {
		t.Fatalf("expected healthy Relay route not to be backed off, got %+v", relayBO)
	}
	if cachedSess == nil || cachedSess.baseURL != relayRoute {
		t.Fatalf("expected active session on Relay %q, got %+v", relayRoute, cachedSess)
	}

	// While LAN is backed off, Relay is now the sole non-backed-off route: a transient 503 on Relay
	// must NOT self-backoff Relay and must succeed on attempt==1 re-handshake.
	relayRPC503Once.Store(true)
	resp3, status3, err := pc.CallRPC(ctx, target, "peer.getSelfUpdateStatus", nil, "w39-relay-sole-retry")
	if err != nil || status3 != http.StatusOK || !resp3.OK {
		t.Fatalf("expected sole remaining Relay route to retry without self-backoff, got status=%d resp=%+v err=%v", status3, resp3, err)
	}
}

func TestWave39PeerClientInvalidatesCachedSessionWhenRouteRemoved(t *testing.T) {
	ctx := context.Background()
	mgr, hostID, hostPubB64, pc := mustSetupWave39PeerTargetManager(t)

	var routeAHits atomic.Int32
	var routeBHandshakes atomic.Int32
	var routeBRPCs atomic.Int32

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routeAHits.Add(1)
		mgr.bridgeHandler().ServeHTTP(w, r)
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r2.URL.Path, "/h/"+hostID)
		if r2.URL.Path == "/api/handshake" {
			routeBHandshakes.Add(1)
		} else if r2.URL.Path == "/api/rpc" {
			routeBRPCs.Add(1)
		}
		mgr.bridgeHandler().ServeHTTP(w, r2)
	}))
	defer srvB.Close()

	routeA := srvA.URL
	routeB := srvB.URL + "/h/" + hostID

	// Establish cached session on routeA.
	resp1, status1, err := pc.CallRPC(ctx, PeerTarget{
		HostID:     hostID,
		HostPubKey: hostPubB64,
		Routes:     []string{routeA, routeB},
	}, "peer.getSelfUpdateStatus", nil, "w39-route-a")
	if err != nil || status1 != http.StatusOK || !resp1.OK {
		t.Fatalf("initial CallRPC on routeA failed: status=%d resp=%+v err=%v", status1, resp1, err)
	}
	hitsAAfterFirst := routeAHits.Load()
	if hitsAAfterFirst == 0 || routeBRPCs.Load() != 0 {
		t.Fatalf("expected first RPC on routeA only, got routeA=%d routeB=%d", hitsAAfterFirst, routeBRPCs.Load())
	}

	// Remove routeA from target.Routes even though srvA is still healthy:
	// getOrEstablishSession must invalidate cached session on routeA and establish on routeB.
	resp2, status2, err := pc.CallRPC(ctx, PeerTarget{
		HostID:     hostID,
		HostPubKey: hostPubB64,
		Routes:     []string{routeB},
	}, "peer.getSelfUpdateStatus", nil, "w39-route-b")
	if err != nil || status2 != http.StatusOK || !resp2.OK {
		t.Fatalf("CallRPC after removing routeA failed: status=%d resp=%+v err=%v", status2, resp2, err)
	}
	if routeAHits.Load() != hitsAAfterFirst {
		t.Fatalf("expected zero traffic to removed routeA (before=%d after=%d)", hitsAAfterFirst, routeAHits.Load())
	}
	if routeBHandshakes.Load() != 1 || routeBRPCs.Load() != 1 {
		t.Fatalf("expected handshake and RPC on routeB, got handshakes=%d rpcs=%d", routeBHandshakes.Load(), routeBRPCs.Load())
	}
	pc.mu.Lock()
	sessB := pc.sessions[hostID]
	pc.mu.Unlock()
	if sessB == nil || sessB.baseURL != routeB {
		t.Fatalf("expected cached session updated to routeB %q, got %+v", routeB, sessB)
	}

	// Normalized/trimmed route match (trailing slash + whitespace) must reuse the cached session on routeB without re-handshaking.
	resp3, status3, err := pc.CallRPC(ctx, PeerTarget{
		HostID:     hostID,
		HostPubKey: hostPubB64,
		Routes:     []string{"  " + routeB + "/  "},
	}, "peer.getSelfUpdateStatus", nil, "w39-route-b-norm")
	if err != nil || status3 != http.StatusOK || !resp3.OK {
		t.Fatalf("CallRPC with normalized routeB failed: status=%d resp=%+v err=%v", status3, resp3, err)
	}
	if routeBHandshakes.Load() != 1 || routeBRPCs.Load() != 2 {
		t.Fatalf("expected cached session reuse on normalized routeB, got handshakes=%d rpcs=%d", routeBHandshakes.Load(), routeBRPCs.Load())
	}
}

func startFakeTunnelRelayServer(t *testing.T, onControlStream func(ctx context.Context, ctrlStream io.ReadWriteCloser)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/host/connect" {
			http.NotFound(w, r)
			return
		}
		wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer wsConn.CloseNow()

		ctx := r.Context()
		chRaw, _ := json.Marshal(connectproto.HostChallengePayload{
			Challenge:    "wave39-challenge",
			ServerTimeMs: time.Now().UnixMilli(),
		})
		if err := wsConn.Write(ctx, websocket.MessageText, chRaw); err != nil {
			return
		}
		_, authRaw, err := wsConn.Read(ctx)
		if err != nil {
			return
		}
		var authReq connectproto.HostAuthPayload
		if err := json.Unmarshal(authRaw, &authReq); err != nil {
			return
		}
		pubBytes, err := connectproto.DecodeB64(authReq.HostPubKeyB64)
		if err != nil {
			return
		}
		hostID := connectproto.DeriveHostID(pubBytes)
		resRaw, _ := json.Marshal(connectproto.HostAuthResult{
			OK:           true,
			HostID:       hostID,
			RelayBaseURL: "http://" + r.Host + "/h/" + hostID,
		})
		if err := wsConn.Write(ctx, websocket.MessageText, resRaw); err != nil {
			return
		}

		netConn := websocket.NetConn(ctx, wsConn, websocket.MessageBinary)
		yCfg := yamux.DefaultConfig()
		yCfg.EnableKeepAlive = false
		yCfg.LogOutput = io.Discard
		ySess, err := yamux.Server(netConn, yCfg)
		if err != nil {
			return
		}
		defer ySess.Close()

		ctrlStream, err := ySess.AcceptStream()
		if err != nil {
			return
		}
		defer ctrlStream.Close()
		onControlStream(ctx, ctrlStream)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWave39TunnelPongDrainAndInitialBarrierFailure(t *testing.T) {
	t.Run("DrainPongChHelper", func(t *testing.T) {
		ch := make(chan struct{}, 4)
		// Draining an empty channel must not block.
		drainPongCh(ch)
		// Queue multiple stale pongs and confirm drainPongCh removes all of them.
		ch <- struct{}{}
		ch <- struct{}{}
		ch <- struct{}{}
		drainPongCh(ch)
		if len(ch) != 0 {
			t.Fatalf("expected pongCh to be empty after drainPongCh, len=%d", len(ch))
		}
	})

	t.Run("InitialBarrierTimeoutReturnsErrorWithoutAdvertisingConnected", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()

		cfg, err := st.LoadSettings(ctx)
		if err != nil {
			t.Fatalf("LoadSettings: %v", err)
		}
		cc := cfg.EffectiveConnectConfig()
		cc.Enabled = true
		cc.AllowLAN = false
		cc.AllowRelay = false
		cfg.Connect = &cc
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		mgr := NewManager(Options{Store: st})
		defer mgr.Close()
		mgr.applyFromSettings(ctx)
		mgr.tunnelBarrierTimeout = 150 * time.Millisecond

		var everConnected atomic.Bool
		mgr.onRelayStateChanged = func(connected bool) {
			if connected {
				everConnected.Store(true)
			}
		}

		var sawSyncState atomic.Bool
		var sawPing atomic.Bool
		srv := startFakeTunnelRelayServer(t, func(sCtx context.Context, ctrlStream io.ReadWriteCloser) {
			sc := bufio.NewScanner(ctrlStream)
			for sc.Scan() {
				var cm connectproto.ControlMessage
				if json.Unmarshal(sc.Bytes(), &cm) == nil {
					if cm.Type == "sync_state" {
						sawSyncState.Store(true)
					}
					if cm.Type == "ping" {
						sawPing.Store(true)
						// Deliberately withhold "pong" to simulate unresponsive control stream / host_syncing.
					}
				}
			}
		})

		start := time.Now()
		runErr := mgr.runSingleTunnelSession(ctx, srv.URL)
		elapsed := time.Since(start)
		if runErr == nil {
			t.Fatalf("expected runSingleTunnelSession to return error on initial barrier timeout")
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected fast initial barrier timeout (~150ms), took %v", elapsed)
		}
		if !sawSyncState.Load() || !sawPing.Load() {
			t.Fatalf("expected control stream to send sync_state and ping before timing out (sync_state=%v ping=%v)", sawSyncState.Load(), sawPing.Load())
		}
		if everConnected.Load() {
			t.Fatalf("expected relayConnected never to be advertised as true when initial barrier times out")
		}
		if status := mgr.Status(ctx); status.RelayConnected {
			t.Fatalf("expected RelayConnected=false after barrier timeout, got %+v", status)
		}
	})

	t.Run("DelayedPongDoesNotMaskNextHeartbeatPing", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()

		cfg, err := st.LoadSettings(ctx)
		if err != nil {
			t.Fatalf("LoadSettings: %v", err)
		}
		cc := cfg.EffectiveConnectConfig()
		cc.Enabled = true
		cc.AllowLAN = false
		cc.AllowRelay = false
		cfg.Connect = &cc
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		mgr := NewManager(Options{Store: st})
		defer mgr.Close()
		mgr.applyFromSettings(ctx)
		mgr.tunnelBarrierTimeout = 400 * time.Millisecond
		mgr.tunnelHeartbeatInterval = 110 * time.Millisecond
		mgr.tunnelPongTimeout = 45 * time.Millisecond

		var connectedOnce atomic.Bool
		mgr.onRelayStateChanged = func(connected bool) {
			if connected {
				connectedOnce.Store(true)
			}
		}

		var pingCount atomic.Int32
		srv := startFakeTunnelRelayServer(t, func(sCtx context.Context, ctrlStream io.ReadWriteCloser) {
			enc := json.NewEncoder(ctrlStream)
			sc := bufio.NewScanner(ctrlStream)
			for sc.Scan() {
				var cm connectproto.ControlMessage
				if json.Unmarshal(sc.Bytes(), &cm) != nil {
					continue
				}
				if cm.Type != "ping" {
					continue
				}
				n := pingCount.Add(1)
				switch n {
				case 1:
					// Initial sync barrier ping: answer immediately so tunnel enters connected state.
					_ = enc.Encode(connectproto.ControlMessage{Type: "pong"})
				case 2:
					// First heartbeat ping: wait past pongTimeout (45ms) so miss #1 occurs,
					// then send a LATE pong before the next heartbeat tick (110ms).
					// Without drainPongCh before ping #3, this stale pong would satisfy ping #3!
					time.Sleep(65 * time.Millisecond)
					_ = enc.Encode(connectproto.ControlMessage{Type: "pong"})
				case 3:
					// Second heartbeat ping: never reply. Since drainPongCh discarded the late pong
					// from ping #2, ping #3 MUST time out (miss #2) and tear down the session.
				}
			}
		})

		runErr := mgr.runSingleTunnelSession(ctx, srv.URL)
		if runErr == nil {
			t.Fatalf("expected runSingleTunnelSession to terminate after 2 consecutive heartbeat misses")
		}
		if ctx.Err() != nil {
			t.Fatalf("tunnel did not tear down before test context deadline (late pong likely masked ping #3): %v", ctx.Err())
		}
		if !connectedOnce.Load() {
			t.Fatalf("expected tunnel to pass initial barrier and advertise connected=true")
		}
		if got := pingCount.Load(); got != 3 {
			t.Fatalf("expected exactly 3 pings (1 barrier + 2 missed heartbeats), got %d", got)
		}
	})
}
