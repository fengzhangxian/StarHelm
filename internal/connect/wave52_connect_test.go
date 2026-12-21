package connect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

func TestWave52MarkRouteFailedIgnoresCanceledNilAndNonceDowngrade(t *testing.T) {
	pub, priv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	pc := NewPeerClient(pub, priv, nil)
	fixedNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	pc.nowFn = func() time.Time { return fixedNow }

	routes := []string{
		"http://192.168.1.50:19123",
		"http://100.64.0.10:19123",
		"https://relay.example.com/h/testhost",
	}
	ignoredErrs := []error{
		nil,
		context.Canceled,
		fmt.Errorf("rpc canceled mid-flight: %w", context.Canceled),
		ErrBindReqNonceDowngrade,
		fmt.Errorf("handshake rejected: %w", ErrBindReqNonceDowngrade),
	}

	for _, rt := range routes {
		for _, e := range ignoredErrs {
			pc.markRouteFailed(rt, e)
		}
	}

	pc.mu.Lock()
	boLen := len(pc.routeBackoff)
	pc.mu.Unlock()
	if boLen != 0 {
		t.Fatalf("expected 0 routeBackoff entries for nil/canceled/downgrade errors, got %d", boLen)
	}

	// Real transport errors must still trigger backoff as expected.
	realErr := errors.New("dial tcp: connection refused")
	for _, rt := range routes {
		pc.markRouteFailed(rt, realErr)
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if bo := pc.routeBackoff[routes[0]]; !bo.until.Equal(fixedNow.Add(30 * time.Second)) {
		t.Fatalf("expected LAN 30s backoff, got %+v", bo)
	}
	if bo := pc.routeBackoff[routes[1]]; !bo.until.Equal(fixedNow.Add(30 * time.Second)) {
		t.Fatalf("expected Tailscale 30s backoff, got %+v", bo)
	}
	if bo := pc.routeBackoff[routes[2]]; !bo.until.Equal(fixedNow.Add(5 * time.Second)) {
		t.Fatalf("expected Relay 5s initial backoff, got %+v", bo)
	}
}

func TestWave52GetOrEstablishSessionCtxCancelNoBackoffNoNextRoute(t *testing.T) {
	ctx := context.Background()
	stPeer, mgrPeer, cancelMgr := mustOpenConnectManager(t, "Desktop-W52-Peer", "", nil, nil)
	defer cancelMgr()
	hostID, hostPub, _ := mgrPeer.HostIdentity()

	clientPub, clientPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	if err := stPeer.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_w52_client",
		DevicePubKey: connectproto.EncodeB64(clientPub),
		Fingerprint:  connectproto.PubKeyFingerprint(clientPub),
		Name:         "W52-Client",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_w52",
		HostID:       connectproto.DeriveHostID(clientPub),
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedPeer: %v", err)
	}

	// 1. Pre-canceled context must dial 0 routes and poison 0 backoff entries.
	var preCancelHits atomic.Int32
	srvPre := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		preCancelHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srvPre.Close()

	pc := NewPeerClient(clientPub, clientPriv, nil)
	target := PeerTarget{
		HostID:     hostID,
		HostPubKey: connectproto.EncodeB64(hostPub),
		Routes:     []string{srvPre.URL, mgrPeer.LocalBridgeURL()},
	}

	preCtx, preCancel := context.WithCancel(ctx)
	preCancel()
	if _, _, err := pc.getOrEstablishSession(preCtx, target); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on pre-canceled ctx, got %v", err)
	}
	if preCancelHits.Load() != 0 {
		t.Fatalf("expected 0 dials on pre-canceled ctx, got %d", preCancelHits.Load())
	}

	// 2. Context canceled mid-handshake on route 1: route 1 must NOT be backed off and route 2 must NOT be dialed.
	route1Entered := make(chan struct{}, 1)
	srvSlowRelease := make(chan struct{})
	var route2Hits atomic.Int32

	srvSlow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case route1Entered <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-srvSlowRelease:
		}
	}))
	defer func() {
		close(srvSlowRelease)
		srvSlow.Close()
	}()

	srvFallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route2Hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srvFallback.Close()

	midCtx, midCancel := context.WithCancel(ctx)
	go func() {
		<-route1Entered
		midCancel()
	}()

	// srvSlow is loopback (priority 1), srvFallback has /h/ path so we ensure route1 runs first.
	// Using two routes where srvSlow is first in input order and same priority: sortPeerRoutes preserves order.
	targetMid := PeerTarget{
		HostID:     hostID,
		HostPubKey: connectproto.EncodeB64(hostPub),
		Routes:     []string{srvSlow.URL, srvFallback.URL + "/h/" + hostID},
	}
	_, _, err = pc.getOrEstablishSession(midCtx, targetMid)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled when canceled mid-handshake, got %v", err)
	}
	if route2Hits.Load() != 0 {
		t.Fatalf("expected route 2 NOT to be dialed after ctx canceled on route 1, got %d hits", route2Hits.Load())
	}
	pc.mu.Lock()
	boCount := len(pc.routeBackoff)
	pc.mu.Unlock()
	if boCount != 0 {
		t.Fatalf("expected 0 routeBackoff entries after canceled handshake, got %d", boCount)
	}
}

func TestWave52GetOrEstablishSessionRefreshesNowPerRouteIteration(t *testing.T) {
	ctx := context.Background()
	stPeer, mgrPeer, cancelMgr := mustOpenConnectManager(t, "Desktop-W52-Clock", "", nil, nil)
	defer cancelMgr()
	hostID, hostPub, _ := mgrPeer.HostIdentity()

	clientPub, clientPriv, err := connectproto.GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	if err := stPeer.UpsertPairedPeer(ctx, domain.PairedMobileDevice{
		ID:           "peer_w52_clock",
		DevicePubKey: connectproto.EncodeB64(clientPub),
		Fingerprint:  connectproto.PubKeyFingerprint(clientPub),
		Name:         "W52-Clock-Client",
		Platform:     "desktop",
		Role:         PeerRoleDesktopPeer,
		SpaceID:      "space_w52_clock",
		HostID:       connectproto.DeriveHostID(clientPub),
		PairedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertPairedPeer: %v", err)
	}

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	// Route 1 fails and simulates 4 seconds of elapsed wall time during its attempt.
	srvFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clockMu.Lock()
		curNow = curNow.Add(4 * time.Second)
		clockMu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srvFail.Close()

	// Route 2 is the real peer bridge; pre-seed its backoff to expire at curNow + 2s.
	// If getOrEstablishSession does NOT refresh now per iteration, it would see curNow < curNow+2s and skip Route 2!
	route2 := mgrPeer.LocalBridgeURL()
	pc := NewPeerClient(clientPub, clientPriv, nil)
	pc.nowFn = nowFn
	pc.mu.Lock()
	pc.routeBackoff[route2] = routeBackoffState{
		until:    curNow.Add(2 * time.Second),
		failures: 1,
	}
	pc.mu.Unlock()

	target := PeerTarget{
		HostID:     hostID,
		HostPubKey: connectproto.EncodeB64(hostPub),
		Routes:     []string{srvFail.URL, route2},
	}

	gotID, sess, err := pc.getOrEstablishSession(ctx, target)
	if err != nil {
		t.Fatalf("expected route 2 to succeed once its backoff expired during route 1 failure, got err=%v", err)
	}
	if gotID != hostID || sess == nil || sess.baseURL != route2 {
		t.Fatalf("unexpected session result: hostID=%s sess=%+v", gotID, sess)
	}
}
