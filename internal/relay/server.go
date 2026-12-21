package relay

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"starhelm/internal/connectproto"
)

const (
	MaxConcurrentStreamsPerHost        = 32
	MaxConcurrentControlStreamsPerHost = 64
	MaxConcurrentPushDispatches        = 32
	MaxConcurrentHostHandshakes        = 64
	PairRateLimitPerMin                = 5
	RoutesRateLimitPerMin              = 30
	HostConnectRateLimitPerMin         = 60
	AdminAuthFailLimitPerMin           = 10
	defaultBodyReadDeadline            = 30 * time.Second
	rateLimiterSweepIntervalMs         = 30_000
	rateLimiterMaxBuckets              = 65536
)

func withBodyReadDeadline(w http.ResponseWriter, d time.Duration) func() {
	if w == nil || d <= 0 {
		return func() {}
	}
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(d)); err != nil {
		return func() {}
	}
	return func() {
		_ = rc.SetReadDeadline(time.Time{})
	}
}

// ServerConfig configures the StarHelm Connect relay server and optional blind mailbox / admin console.
type ServerConfig struct {
	PublicBaseURL      string        // e.g. https://connect.starhelm.dev
	SyncDataDir        string        // optional persistent blind mailbox directory (empty = 100% pure in-memory stateless)
	AdminEnabled       bool          // explicitly enable the /admin console
	AdminUser          string        // initial super_admin username on first boot (default "admin")
	AdminPassword      string        // optional initial super_admin password on first boot (empty = auto-generate random strong password)
	AdminToken         string        // legacy/headless API bearer token (also enables admin console when set)
	AdminAddr          string        // optional dedicated admin listen address (e.g. 127.0.0.1:8081)
	LeaseSweepInterval time.Duration // optional lease expiry sweep interval (defaults to 15s)
	Push               PushConfig
	NowFunc            func() time.Time // optional clock injection for tests
}

// IsAdminEnabled returns true whenever the admin console is explicitly enabled or configured via any admin setting.
func (c ServerConfig) IsAdminEnabled() bool {
	return c.AdminEnabled ||
		strings.TrimSpace(c.AdminAddr) != "" ||
		strings.TrimSpace(c.AdminUser) != "" ||
		strings.TrimSpace(c.AdminPassword) != "" ||
		strings.TrimSpace(c.AdminToken) != ""
}

// AdminHostSummary exposes live Connect tunnel host session telemetry for the Admin Console.
type AdminHostSummary struct {
	HostID             string                        `json:"hostId"`
	HostName           string                        `json:"hostName"`
	ConnectedAt        time.Time                     `json:"connectedAt"`
	UptimeSec          int64                         `json:"uptimeSec"`
	StateSynced        bool                          `json:"stateSynced"`
	Routes             []connectproto.RouteCandidate `json:"routes"`
	PairedDevicesCount int                           `json:"pairedDevicesCount"`
	PairingActive      bool                          `json:"pairingActive"`
	PairExpiresAtMs    int64                         `json:"pairExpiresAtMs,omitempty"`
	ActiveStreams      int                           `json:"activeStreams"`
	MaxStreams         int                           `json:"maxStreams"`
}

type hostSession struct {
	hostID     string
	hostPubKey ed25519.PublicKey
	session    *yamux.Session
	transport  *http.Transport
	proxy      *httputil.ReverseProxy
	sem        chan struct{}
	ctrlSem    chan struct{}

	mu              sync.RWMutex
	hostName        string
	routes          []connectproto.RouteCandidate
	authorizedPubs  map[string]struct{}
	stateSynced     bool
	pairCodeHash    string
	pairExpiresAtMs int64
	connectedAt     time.Time
}

func (h *hostSession) isStateSynced() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.stateSynced
}

func (h *hostSession) snapshotState() (hostName string, routes []connectproto.RouteCandidate) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	hostName = h.hostName
	routes = append([]connectproto.RouteCandidate(nil), h.routes...)
	return
}

func (h *hostSession) isDeviceAuthorized(pubB64 string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.authorizedPubs[strings.TrimSpace(pubB64)]
	return ok
}

func (h *hostSession) verifyPairWindow(nowMs int64, devicePubB64 string, tsMs int64, nonce, proof string) bool {
	h.mu.RLock()
	hash := h.pairCodeHash
	exp := h.pairExpiresAtMs
	h.mu.RUnlock()
	if hash == "" || exp <= 0 || nowMs > exp {
		return false
	}
	return connectproto.VerifyPairProof(hash, h.hostID, devicePubB64, tsMs, nonce, proof)
}

type rateLimiter struct {
	mu          sync.Mutex
	limit       int
	window      time.Duration
	maxBuckets  int
	buckets     map[string][]int64
	lastSweepMs int64
}

func (rl *rateLimiter) maybeSweepLocked(nowMs, cutoff int64, preserveKey string) {
	capLimit := rl.maxBuckets
	if capLimit <= 0 {
		capLimit = rateLimiterMaxBuckets
	}
	overCap := len(rl.buckets) > capLimit
	if !overCap {
		if len(rl.buckets) <= 4096 {
			return
		}
		if rl.lastSweepMs > 0 && nowMs-rl.lastSweepMs < rateLimiterSweepIntervalMs {
			return
		}
	}
	rl.lastSweepMs = nowMs
	for k, v := range rl.buckets {
		if k == preserveKey {
			continue
		}
		if len(v) == 0 || v[len(v)-1] < cutoff {
			delete(rl.buckets, k)
		}
	}
	if len(rl.buckets) <= capLimit {
		return
	}
	type bucketAge struct {
		key    string
		lastTs int64
	}
	candidates := make([]bucketAge, 0, len(rl.buckets))
	for k, v := range rl.buckets {
		if k == preserveKey {
			continue
		}
		var last int64
		if len(v) > 0 {
			last = v[len(v)-1]
		}
		candidates = append(candidates, bucketAge{key: k, lastTs: last})
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].lastTs < candidates[j].lastTs
	})
	target := capLimit - capLimit/10
	if target >= capLimit {
		target = capLimit - 1
	}
	if target < 1 {
		target = 1
	}
	for _, c := range candidates {
		if len(rl.buckets) <= target {
			break
		}
		delete(rl.buckets, c.key)
	}
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		limit:      limit,
		window:     window,
		maxBuckets: rateLimiterMaxBuckets,
		buckets:    make(map[string][]int64),
	}
}

func (rl *rateLimiter) IsLimited(key string, nowMs int64) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	cutoff := nowMs - rl.window.Milliseconds()
	arr := rl.buckets[key]
	kept := arr[:0]
	for _, ts := range arr {
		if ts >= cutoff {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(rl.buckets, key)
		return false
	}
	rl.buckets[key] = kept
	return len(kept) >= rl.limit
}

func (rl *rateLimiter) Record(key string, nowMs int64) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	cutoff := nowMs - rl.window.Milliseconds()
	arr := rl.buckets[key]
	kept := arr[:0]
	for _, ts := range arr {
		if ts >= cutoff {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, nowMs)
	rl.buckets[key] = kept
	rl.maybeSweepLocked(nowMs, cutoff, key)
}

func (rl *rateLimiter) Allow(key string, nowMs int64) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	cutoff := nowMs - rl.window.Milliseconds()
	arr := rl.buckets[key]
	kept := arr[:0]
	for _, ts := range arr {
		if ts >= cutoff {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= rl.limit {
		rl.buckets[key] = kept
		return false
	}
	kept = append(kept, nowMs)
	rl.buckets[key] = kept
	rl.maybeSweepLocked(nowMs, cutoff, key)
	return true
}

// Server is the zero-knowledge, stateless StarHelm Connect relay.
// It stores ZERO business data and recovers automatically on restart as desktops reconnect.
type Server struct {
	cfg           ServerConfig
	startedAt     time.Time
	push             *PushDispatcher
	pushSem          chan struct{}
	hostHandshakeSem chan struct{}
	replay           *connectproto.ReplayGuard
	pairRL           *rateLimiter
	routesRL         *rateLimiter
	hostConnectRL    *rateLimiter
	syncInitRL       *rateLimiter
	adminAuthRL      *rateLimiter
	syncStore     *syncStore
	adminAuth     *adminAuthStore
	holidays      *relayHolidayCache
	runtimeEvents *runtimeEventBuffer
	nowFn         func() time.Time

	connectReqs       rolling24hCounter
	connectRateLimits rolling24hCounter
	connectErrors     rolling24hCounter

	mu    sync.RWMutex
	hosts map[string]*hostSession

	// Optional test hook for observing dispatched push requests
	onPushFn atomic.Pointer[func(connectproto.RelayPushDispatchRequest)]
}

func NewServer(cfg ServerConfig) (*Server, error) {
	pd, err := NewPushDispatcher(cfg.Push)
	if err != nil {
		return nil, err
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	cfg.PublicBaseURL = strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")
	cfg.SyncDataDir = strings.TrimSpace(cfg.SyncDataDir)
	cfg.AdminUser = strings.TrimSpace(cfg.AdminUser)
	cfg.AdminPassword = strings.TrimSpace(cfg.AdminPassword)
	cfg.AdminToken = strings.TrimSpace(cfg.AdminToken)
	cfg.AdminAddr = strings.TrimSpace(cfg.AdminAddr)
	syncSt, err := newSyncStore(cfg.SyncDataDir, nowFn, cfg.LeaseSweepInterval)
	if err != nil {
		return nil, err
	}
	var authSt *adminAuthStore
	if cfg.IsAdminEnabled() {
		authSt, err = newAdminAuthStore(cfg.SyncDataDir, cfg.AdminUser, cfg.AdminPassword, nowFn)
		if err != nil {
			if syncSt != nil {
				_ = syncSt.Close()
			}
			return nil, err
		}
		if u, pw, gen := authSt.InitialCredentials(); gen {
			fmt.Printf("\n======================================================================\n"+
				"  StarHelm Relay Admin Console Initialized (First Boot)\n"+
				"  Username: %s\n"+
				"  Password: %s\n"+
				"  (One-time generated password — change immediately after first login)\n"+
				"======================================================================\n\n", u, pw)
		}
	}
	return &Server{
		cfg:           cfg,
		startedAt:     nowFn(),
		push:             pd,
		pushSem:          make(chan struct{}, MaxConcurrentPushDispatches),
		hostHandshakeSem: make(chan struct{}, MaxConcurrentHostHandshakes),
		replay:           connectproto.NewReplayGuard(connectproto.MaxClockSkewMs),
		pairRL:           newRateLimiter(PairRateLimitPerMin, time.Minute),
		routesRL:         newRateLimiter(RoutesRateLimitPerMin, time.Minute),
		hostConnectRL:    newRateLimiter(HostConnectRateLimitPerMin, time.Minute),
		syncInitRL:       newRateLimiter(SyncInitRateLimitPerMin, time.Minute),
		adminAuthRL:      newRateLimiter(AdminAuthFailLimitPerMin, time.Minute),
		syncStore:     syncSt,
		adminAuth:     authSt,
		holidays:      newRelayHolidayCache(cfg.SyncDataDir),
		runtimeEvents: newRuntimeEventBuffer(nowFn),
		nowFn:         nowFn,
		hosts:         make(map[string]*hostSession),
	}, nil
}

// AdminEnabled reports whether the embedded admin console is active.
func (s *Server) AdminEnabled() bool {
	return s != nil && s.adminAuth != nil
}

// InitialAdminCredentials returns the first-boot admin credentials if created during this startup.
func (s *Server) InitialAdminCredentials() (username, password string, generated bool) {
	if s == nil || s.adminAuth == nil {
		return "", "", false
	}
	return s.adminAuth.InitialCredentials()
}

// ListOnlineHosts returns live telemetry for all currently connected desktop Connect hosts.
func (s *Server) ListOnlineHosts() []AdminHostSummary {
	now := s.nowFn()
	nowMs := now.UnixMilli()
	s.mu.RLock()
	sessions := make([]*hostSession, 0, len(s.hosts))
	for _, hs := range s.hosts {
		sessions = append(sessions, hs)
	}
	s.mu.RUnlock()

	out := make([]AdminHostSummary, 0, len(sessions))
	for _, hs := range sessions {
		out = append(out, hs.adminSummary(now, nowMs))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ConnectedAt.Equal(out[j].ConnectedAt) {
			return out[i].ConnectedAt.After(out[j].ConnectedAt)
		}
		return out[i].HostID < out[j].HostID
	})
	return out
}

// DisconnectHost forcibly closes a connected host's yamux session and removes it from active hosts.
func (s *Server) DisconnectHost(hostID string) (AdminHostSummary, bool) {
	key := strings.ToLower(strings.TrimSpace(hostID))
	now := s.nowFn()
	nowMs := now.UnixMilli()

	s.mu.Lock()
	hs, ok := s.hosts[key]
	if ok {
		delete(s.hosts, key)
	}
	s.mu.Unlock()
	if !ok || hs == nil {
		return AdminHostSummary{}, false
	}
	summary := hs.adminSummary(now, nowMs)
	hs.closeResources()
	if s.runtimeEvents != nil {
		s.runtimeEvents.Record("warn", "host", summary.HostID, "host_force_disconnected",
			fmt.Sprintf("Host %s (%s) forcibly disconnected by admin", summary.HostName, summary.HostID))
	}
	return summary, true
}

func (h *hostSession) adminSummary(now time.Time, nowMs int64) AdminHostSummary {
	h.mu.RLock()
	hostName := h.hostName
	routes := append([]connectproto.RouteCandidate(nil), h.routes...)
	pairedCount := len(h.authorizedPubs)
	stateSynced := h.stateSynced
	pairActive := h.pairCodeHash != "" && h.pairExpiresAtMs > nowMs
	pairExp := h.pairExpiresAtMs
	connAt := h.connectedAt
	h.mu.RUnlock()

	if routes == nil {
		routes = []connectproto.RouteCandidate{}
	}
	uptime := int64(now.Sub(connAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}
	if !pairActive {
		pairExp = 0
	}
	return AdminHostSummary{
		HostID:             h.hostID,
		HostName:           hostName,
		ConnectedAt:        connAt.UTC(),
		UptimeSec:          uptime,
		StateSynced:        stateSynced,
		Routes:             routes,
		PairedDevicesCount: pairedCount,
		PairingActive:      pairActive,
		PairExpiresAtMs:    pairExp,
		ActiveStreams:      len(h.sem),
		MaxStreams:         cap(h.sem),
	}
}

// Close stops optional background workers (such as the blind mailbox lease sweeper),
// closes all active host yamux sessions, and flushes/closes persistent WAL handles cleanly.
func (s *Server) Close() error {
	var firstErr error
	s.mu.Lock()
	activeHosts := make([]*hostSession, 0, len(s.hosts))
	for id, hs := range s.hosts {
		if hs != nil {
			activeHosts = append(activeHosts, hs)
		}
		delete(s.hosts, id)
	}
	s.mu.Unlock()
	for _, hs := range activeHosts {
		hs.closeResources()
	}
	if s.adminAuth != nil {
		if err := s.adminAuth.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.syncStore != nil {
		if err := s.syncStore.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// SetPushObserver registers an optional callback (used in integration tests).
func (s *Server) SetPushObserver(fn func(connectproto.RelayPushDispatchRequest)) {
	if fn == nil {
		s.onPushFn.Store(nil)
		return
	}
	s.onPushFn.Store(&fn)
}

// HostsOnline returns the count of currently connected desktop hosts.
func (s *Server) HostsOnline() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.hosts)
}

// Handler returns the HTTP handler serving healthz, host tunnel connect, routes lookup, /h/{hostId} proxy,
// optional blind mailbox /v1/sync/spaces/..., and (when AdminAddr is empty) /admin console.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/v1/host/connect", s.handleHostConnect)
	mux.HandleFunc("/v1/hosts/", s.handleHostRoutes)
	mux.HandleFunc("/h/", s.handleHostTunnelProxy)
	mux.HandleFunc("/v1/sync/spaces/", s.handleSyncSpaces)
	mux.HandleFunc("/v1/holidays/", s.handleHolidays)
	if s.AdminEnabled() && s.cfg.AdminAddr == "" {
		mux.HandleFunc("/admin", s.handleAdminRoute)
		mux.HandleFunc("/admin/", s.handleAdminRoute)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, isAdmin := canonicalAdminPath(r.URL.Path); isAdmin {
			if s.applyAdminCORS(w, r) {
				return
			}
			if s.AdminEnabled() && s.cfg.AdminAddr == "" {
				s.handleAdminRoute(w, r)
				return
			}
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Origin") != "" && r.Header.Get("Upgrade") == "" {
			w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Admin-Token, X-StarHelm-Device-Pub, X-StarHelm-Pub, X-StarHelm-Ts, X-StarHelm-Nonce, X-StarHelm-Sig, X-StarHelm-Pair-Proof, If-Match, If-None-Match, X-Lease-TTL-Sec, X-Sync-Compaction")
			w.Header().Set("Access-Control-Expose-Headers", "ETag")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) nowMs() int64 {
	return s.nowFn().UnixMilli()
}

func (s *Server) publicBaseForRequest(r *http.Request) string {
	if s.cfg.PublicBaseURL != "" {
		return s.cfg.PublicBaseURL
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"hostsOnline": s.HostsOnline(),
		"uptimeSec":   int64(s.nowFn().Sub(s.startedAt).Seconds()),
		"serverTimeMs": s.nowMs(),
	})
}

func (s *Server) handleHostConnect(w http.ResponseWriter, r *http.Request) {
	now := s.nowFn()
	ip := clientIP(r)
	if !s.hostConnectRL.Allow(ip, now.UnixMilli()) {
		s.connectRateLimits.Inc(now)
		s.runtimeEvents.Record("warn", "rate_limit", ip, "host_connect_rate_limited", "Host connect rate limit exceeded")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "host connect rate limit exceeded",
			"code":  "rate_limited",
		})
		return
	}

	select {
	case s.hostHandshakeSem <- struct{}{}:
	default:
		s.connectRateLimits.Inc(now)
		s.runtimeEvents.Record("warn", "rate_limit", ip, "host_handshake_busy", "Host connect handshake concurrency limit reached")
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "host connect handshake busy",
			"code":  "handshake_busy",
		})
		return
	}
	hsSemHeld := true
	releaseHandshakeSem := func() {
		if hsSemHeld {
			hsSemHeld = false
			<-s.hostHandshakeSem
		}
	}
	defer releaseHandshakeSem()

	wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	wsConn.SetReadLimit(connectproto.MaxHTTPBodyBytes)

	// 1) Self-certifying Ed25519 challenge-response handshake (prevents hostId hijacking without accounts).
	challenge, err := connectproto.RandomToken(24)
	if err != nil {
		_ = wsConn.Close(websocket.StatusInternalError, "rng error")
		return
	}
	hsCtx, hsCancel := context.WithTimeout(r.Context(), 15*time.Second)
	chBytes, _ := json.Marshal(connectproto.HostChallengePayload{
		Challenge:    challenge,
		ServerTimeMs: s.nowMs(),
	})
	if err := wsConn.Write(hsCtx, websocket.MessageText, chBytes); err != nil {
		hsCancel()
		_ = wsConn.CloseNow()
		return
	}

	_, authRaw, err := wsConn.Read(hsCtx)
	if err != nil {
		hsCancel()
		_ = wsConn.CloseNow()
		return
	}
	var authReq connectproto.HostAuthPayload
	if err := json.Unmarshal(authRaw, &authReq); err != nil {
		hsCancel()
		s.writeHostAuthErr(r.Context(), wsConn, "invalid auth payload")
		return
	}
	nowMs := s.nowMs()
	if abs64(nowMs-authReq.TsMs) > connectproto.MaxClockSkewMs {
		hsCancel()
		s.connectErrors.Inc(s.nowFn())
		s.runtimeEvents.Record("warn", "replay", clientIP(r), "clock_skew", "Host connect handshake rejected: clock skew")
		s.writeHostAuthErr(r.Context(), wsConn, "clock_skew")
		return
	}
	hostPubBytes, err := connectproto.DecodeB64(authReq.HostPubKeyB64)
	if err != nil || len(hostPubBytes) != ed25519.PublicKeySize {
		hsCancel()
		s.connectErrors.Inc(s.nowFn())
		s.runtimeEvents.Record("warn", "auth", clientIP(r), "invalid_host_key", "Host connect handshake rejected: invalid host public key")
		s.writeHostAuthErr(r.Context(), wsConn, "invalid host public key")
		return
	}
	sigBytes, err := connectproto.DecodeB64(authReq.SignatureB64)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		hsCancel()
		s.connectErrors.Inc(s.nowFn())
		s.runtimeEvents.Record("warn", "auth", clientIP(r), "invalid_signature", "Host connect handshake rejected: invalid signature")
		s.writeHostAuthErr(r.Context(), wsConn, "invalid signature")
		return
	}
	hostPub := ed25519.PublicKey(hostPubBytes)
	if !ed25519.Verify(hostPub, connectproto.HostChallengeMessage(challenge, authReq.TsMs), sigBytes) {
		hsCancel()
		s.connectErrors.Inc(s.nowFn())
		s.runtimeEvents.Record("warn", "auth", clientIP(r), "signature_failed", "Host connect handshake rejected: signature verification failed")
		s.writeHostAuthErr(r.Context(), wsConn, "signature verification failed")
		return
	}

	hostID := connectproto.DeriveHostID(hostPub)
	relayEndpoint := s.publicBaseForRequest(r) + "/h/" + hostID
	resBytes, _ := json.Marshal(connectproto.HostAuthResult{
		OK:           true,
		HostID:       hostID,
		RelayBaseURL: relayEndpoint,
		ServerTimeMs: s.nowMs(),
	})
	if err := wsConn.Write(hsCtx, websocket.MessageText, resBytes); err != nil {
		hsCancel()
		_ = wsConn.CloseNow()
		return
	}
	hsCancel()
	releaseHandshakeSem()

	// 2) Upgrade the authenticated WebSocket into a yamux stream multiplexer.
	// Note: use Background ctx so websocket.NetConn lifetime is controlled by yamux + close.
	netConn := websocket.NetConn(context.Background(), wsConn, websocket.MessageBinary)
	yCfg := newHostYamuxConfig()
	ySess, err := yamux.Server(netConn, yCfg)
	if err != nil {
		_ = netConn.Close()
		return
	}

	hs := s.newHostSession(hostID, hostPub, authReq.HostName, ySess)
	s.registerHost(hs)
	defer s.unregisterHost(hs)

	// 3) Accept control stream(s) opened by Desktop (sync_state, push_dispatch, ping),
	// capped per host session to prevent unbounded goroutine fan-out.
	for {
		stream, err := ySess.AcceptStream()
		if err != nil {
			return
		}
		select {
		case hs.ctrlSem <- struct{}{}:
			go func(st *yamux.Stream) {
				defer func() { <-hs.ctrlSem }()
				s.serveHostControlStream(hs, st)
			}(stream)
		default:
			_ = stream.Close()
		}
	}
}

func (s *Server) writeHostAuthErr(ctx context.Context, wsConn *websocket.Conn, msg string) {
	b, _ := json.Marshal(connectproto.HostAuthResult{
		OK:           false,
		Error:        msg,
		ServerTimeMs: s.nowMs(),
	})
	wCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = wsConn.Write(wCtx, websocket.MessageText, b)
	_ = wsConn.Close(websocket.StatusPolicyViolation, msg)
}

func newHostYamuxConfig() *yamux.Config {
	yCfg := yamux.DefaultConfig()
	yCfg.EnableKeepAlive = true
	yCfg.KeepAliveInterval = 15 * time.Second
	yCfg.ConnectionWriteTimeout = 10 * time.Second
	yCfg.StreamOpenTimeout = 15 * time.Second
	yCfg.LogOutput = io.Discard
	return yCfg
}

func openYamuxStreamContext(ctx context.Context, openFn func() (net.Conn, error)) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type openRes struct {
		conn net.Conn
		err  error
	}
	ch := make(chan openRes)
	go func() {
		conn, err := openFn()
		select {
		case ch <- openRes{conn: conn, err: err}:
		case <-ctx.Done():
			if err == nil && conn != nil {
				_ = conn.Close()
			}
		}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			return nil, res.err
		}
		if err := ctx.Err(); err != nil {
			if res.conn != nil {
				_ = res.conn.Close()
			}
			return nil, err
		}
		return res.conn, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) newHostSession(hostID string, pub ed25519.PublicKey, hostName string, ySess *yamux.Session) *hostSession {
	targetURL, _ := url.Parse("http://starhelm-host.local")
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return openYamuxStreamContext(ctx, func() (net.Conn, error) {
				return ySess.OpenStream()
			})
		},
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
	}
	rp := httputil.NewSingleHostReverseProxy(targetURL)
	rp.Transport = tr
	rp.FlushInterval = -1
	rp.ModifyResponse = func(resp *http.Response) error {
		// Relay's outer CORS middleware owns Access-Control-* headers; strip upstream duplicates
		// so browsers never receive duplicate Access-Control-Allow-Origin values.
		resp.Header.Del("Access-Control-Allow-Origin")
		resp.Header.Del("Access-Control-Allow-Methods")
		resp.Header.Del("Access-Control-Allow-Headers")
		return nil
	}
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"error": "request body too large",
				"code":  "body_too_large",
			})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": "host tunnel unreachable: " + err.Error(),
			"code":  "host_unreachable",
		})
	}
	return &hostSession{
		hostID:         hostID,
		hostPubKey:     pub,
		hostName:       strings.TrimSpace(hostName),
		session:        ySess,
		transport:      tr,
		proxy:          rp,
		sem:            make(chan struct{}, MaxConcurrentStreamsPerHost),
		ctrlSem:        make(chan struct{}, MaxConcurrentControlStreamsPerHost),
		authorizedPubs: make(map[string]struct{}),
		connectedAt:    s.nowFn(),
	}
}

func (h *hostSession) closeResources() {
	if h == nil {
		return
	}
	if h.transport != nil {
		h.transport.CloseIdleConnections()
	}
	if h.session != nil {
		_ = h.session.Close()
	}
}

func (s *Server) registerHost(hs *hostSession) {
	s.mu.Lock()
	old := s.hosts[hs.hostID]
	s.hosts[hs.hostID] = hs
	s.mu.Unlock()
	if old != nil && old != hs {
		old.closeResources()
	}
	if s.runtimeEvents != nil {
		hostName, _ := hs.snapshotState()
		s.runtimeEvents.Record("info", "host", hs.hostID, "host_connected",
			fmt.Sprintf("Desktop host %s (%s) connected", hostName, hs.hostID))
	}
}

func (s *Server) unregisterHost(hs *hostSession) {
	removed := false
	s.mu.Lock()
	if s.hosts[hs.hostID] == hs {
		delete(s.hosts, hs.hostID)
		removed = true
	}
	s.mu.Unlock()
	hs.closeResources()
	if removed && s.runtimeEvents != nil {
		hostName, _ := hs.snapshotState()
		s.runtimeEvents.Record("info", "host", hs.hostID, "host_disconnected",
			fmt.Sprintf("Desktop host %s (%s) disconnected", hostName, hs.hostID))
	}
}

func (s *Server) getHost(hostID string) *hostSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hosts[strings.ToLower(strings.TrimSpace(hostID))]
}

func (s *Server) serveHostControlStream(hs *hostSession, stream net.Conn) {
	defer stream.Close()
	sc := bufio.NewScanner(stream)
	sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
	enc := json.NewEncoder(stream)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg connectproto.ControlMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "ping":
			_ = enc.Encode(connectproto.ControlMessage{Type: "pong"})
		case "sync_state":
			var st connectproto.HostSyncState
			if err := json.Unmarshal(msg.Data, &st); err != nil {
				continue
			}
			hs.mu.Lock()
			if strings.TrimSpace(st.HostName) != "" {
				hs.hostName = strings.TrimSpace(st.HostName)
			}
			hs.routes = append([]connectproto.RouteCandidate(nil), st.Routes...)
			nextAuth := make(map[string]struct{}, len(st.AuthorizedDevicePubs))
			for _, pk := range st.AuthorizedDevicePubs {
				pk = strings.TrimSpace(pk)
				if pk != "" {
					nextAuth[pk] = struct{}{}
				}
			}
			hs.authorizedPubs = nextAuth
			hs.stateSynced = true
			hs.pairCodeHash = strings.TrimSpace(st.PairCodeHash)
			hs.pairExpiresAtMs = st.PairExpiresAtMs
			hs.mu.Unlock()
		case "push_dispatch":
			var pReq connectproto.RelayPushDispatchRequest
			if err := json.Unmarshal(msg.Data, &pReq); err != nil {
				continue
			}
			pReq.HostID = hs.hostID
			if fnPtr := s.onPushFn.Load(); fnPtr != nil && *fnPtr != nil {
				(*fnPtr)(pReq)
			}
			select {
			case s.pushSem <- struct{}{}:
				go func(req connectproto.RelayPushDispatchRequest) {
					defer func() { <-s.pushSem }()
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					if err := s.push.Dispatch(ctx, req); err != nil {
						s.connectErrors.Inc(s.nowFn())
						ch := req.PushChannel
						if ch == "" {
							ch = "push"
						}
						s.runtimeEvents.Record("error", "push", ch, "push_failed",
							fmt.Sprintf("Push dispatch failed for host %s: %v", req.HostID, err))
					}
				}(pReq)
			default:
				s.connectErrors.Inc(s.nowFn())
				s.runtimeEvents.Record("warn", "push", "push", "push_saturated",
					fmt.Sprintf("Push dispatch dropped for host %s: concurrency limit (%d) reached", pReq.HostID, MaxConcurrentPushDispatches))
			}
		}
	}
}

// handleHostRoutes handles GET /v1/hosts/{hostId}/routes with edge Ed25519 authentication.
func (s *Server) handleHostRoutes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	now := s.nowFn()
	s.connectReqs.Inc(now)
	ip := clientIP(r)
	if !s.routesRL.Allow(ip, now.UnixMilli()) {
		s.connectRateLimits.Inc(now)
		s.runtimeEvents.Record("warn", "rate_limit", ip, "routes_rate_limited", "Host routes lookup rate limit exceeded")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate limit exceeded", "code": "rate_limited"})
		return
	}
	// Path: /v1/hosts/{hostId}/routes
	rest := strings.TrimPrefix(r.URL.Path, "/v1/hosts/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 || parts[1] != "routes" || parts[0] == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	hostID := strings.ToLower(parts[0])
	hs := s.getHost(hostID)
	if hs == nil {
		// Return 403 unless caller is valid or host is offline? To avoid leaking online status to unauthorized callers,
		// still require valid Ed25519 signature format; if host is offline we return online:false only after basic sig verify.
		if _, err := s.verifyEdgeAuthHeaders(r, hostID, nil); err != nil {
			s.recordEdgeAuthFailure(ip, hostID, err)
			s.writeAuthError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, connectproto.RelayRoutesResponse{
			HostID:       hostID,
			Online:       false,
			Routes:       []connectproto.RouteCandidate{},
			ServerTimeMs: s.nowMs(),
		})
		return
	}
	if !hs.isStateSynced() {
		// Validate edge signature format first; for valid signed phones arriving before initial sync_state,
		// return 503 (never 403) so phones never mistake a host-restart race for revocation.
		if _, err := s.verifyEdgeAuthHeaders(r, hostID, nil); err != nil {
			s.recordEdgeAuthFailure(ip, hostID, err)
			s.writeAuthError(w, err)
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "desktop host syncing state",
			"code":  "host_syncing",
		})
		return
	}

	if _, err := s.verifyEdgeAuthHeaders(r, hostID, hs); err != nil {
		s.recordEdgeAuthFailure(ip, hostID, err)
		s.writeAuthError(w, err)
		return
	}
	hostName, routes := hs.snapshotState()
	relayURL := s.publicBaseForRequest(r) + "/h/" + hostID
	hasRelay := false
	for _, rt := range routes {
		if rt.Kind == connectproto.RouteRelay {
			hasRelay = true
			break
		}
	}
	if !hasRelay {
		routes = append(routes, connectproto.RouteCandidate{
			Kind:     connectproto.RouteRelay,
			BaseURL:  relayURL,
			Priority: 3,
		})
	}
	writeJSON(w, http.StatusOK, connectproto.RelayRoutesResponse{
		HostID:       hostID,
		HostName:     hostName,
		Online:       true,
		Routes:       routes,
		ServerTimeMs: s.nowMs(),
	})
}

// handleHostTunnelProxy handles /h/{hostId}/pair, /h/{hostId}/api/..., and /h/{hostId}/ws.
func (s *Server) handleHostTunnelProxy(w http.ResponseWriter, r *http.Request) {
	now := s.nowFn()
	s.connectReqs.Inc(now)
	rest := strings.TrimPrefix(r.URL.Path, "/h/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	hostID := strings.ToLower(rest[:slash])
	subPath := rest[slash:]
	hs := s.getHost(hostID)
	if hs == nil {
		// Routine probes against a host that is powered off, restarting, or has Connect disabled
		// are expected in multi-host setups and must not inflate the red 24h server error counter.
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "desktop host offline",
			"code":  "host_offline",
		})
		return
	}

	if !hs.isStateSynced() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "desktop host syncing state",
			"code":  "host_syncing",
		})
		return
	}

	ip := clientIP(r)
	if subPath == "/pair" || subPath == "/pair/status" {
		if !s.pairRL.Allow(ip, now.UnixMilli()) {
			s.connectRateLimits.Inc(now)
			s.runtimeEvents.Record("warn", "rate_limit", ip, "pair_rate_limited", "Pair endpoint rate limit exceeded for host "+hostID)
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "pair rate limit exceeded", "code": "rate_limited"})
			return
		}
		if err := s.verifyPairEdgeHeaders(r, hostID, hs); err != nil {
			s.recordEdgeAuthFailure(ip, hostID, err)
			s.writeAuthError(w, err)
			return
		}
	} else {
		if _, err := s.verifyEdgeAuthHeaders(r, hostID, hs); err != nil {
			s.recordEdgeAuthFailure(ip, hostID, err)
			s.writeAuthError(w, err)
			return
		}
	}

	// Enforce 4MB request body ceiling on HTTP requests; only genuine /ws WebSocket upgrades bypass MaxBytesReader.
	isWSUpgrade := subPath == "/ws" && strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
	if !isWSUpgrade {
		if r.ContentLength > connectproto.MaxHTTPBodyBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"error": "request body too large",
				"code":  "body_too_large",
			})
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, connectproto.MaxHTTPBodyBytes)
		}
	}

	// Enforce max 32 concurrent streams per hostId
	select {
	case hs.sem <- struct{}{}:
		defer func() { <-hs.sem }()
	default:
		s.connectRateLimits.Inc(now)
		s.runtimeEvents.Record("warn", "rate_limit", hostID, "too_many_streams", "Host concurrent stream limit (32) reached")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "host concurrency limit reached",
			"code":  "too_many_streams",
		})
		return
	}

	// Rewrite URL path to strip /h/{hostId} before forwarding over yamux to Desktop Remote Bridge.
	r2 := r.Clone(r.Context())
	r2.URL.Path = subPath
	r2.URL.RawPath = ""
	hs.proxy.ServeHTTP(w, r2)
}

func (s *Server) verifyPairEdgeHeaders(r *http.Request, hostID string, hs *hostSession) error {
	devPub := strings.TrimSpace(r.Header.Get("X-StarHelm-Device-Pub"))
	tsStr := strings.TrimSpace(r.Header.Get("X-StarHelm-Ts"))
	nonce := strings.TrimSpace(r.Header.Get("X-StarHelm-Nonce"))
	proof := strings.TrimSpace(r.Header.Get("X-StarHelm-Pair-Proof"))
	tsMs, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || devPub == "" || proof == "" {
		return errors.New("missing pair edge headers")
	}
	nowMs := s.nowMs()
	if err := s.replay.ValidateClock(nowMs, tsMs); err != nil {
		return err
	}
	if !hs.verifyPairWindow(nowMs, devPub, tsMs, nonce, proof) {
		return errors.New("invalid or expired pair proof")
	}
	if err := s.replay.CheckAt(nowMs, tsMs, "pair:"+hostID+":"+nonce); err != nil {
		return err
	}
	return nil
}

func (s *Server) verifyEdgeAuthHeaders(r *http.Request, hostID string, hs *hostSession) (string, error) {
	devPub := strings.TrimSpace(r.Header.Get("X-StarHelm-Device-Pub"))
	tsStr := strings.TrimSpace(r.Header.Get("X-StarHelm-Ts"))
	nonce := strings.TrimSpace(r.Header.Get("X-StarHelm-Nonce"))
	sig := strings.TrimSpace(r.Header.Get("X-StarHelm-Sig"))
	// Support query-param edge auth for WebSocket Upgrade from clients unable to set custom WS headers.
	if devPub == "" {
		q := r.URL.Query()
		devPub = strings.TrimSpace(q.Get("dp"))
		tsStr = strings.TrimSpace(q.Get("ts"))
		nonce = strings.TrimSpace(q.Get("nonce"))
		sig = strings.TrimSpace(q.Get("sig"))
	}
	tsMs, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || devPub == "" || sig == "" {
		return "", errors.New("missing edge auth headers")
	}
	nowMs := s.nowMs()
	if err := s.replay.ValidateClock(nowMs, tsMs); err != nil {
		return "", err
	}
	pubBytes, err := connectproto.DecodeB64(devPub)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return "", connectproto.ErrInvalidSignature
	}
	if err := connectproto.VerifyEdgeAuth(ed25519.PublicKey(pubBytes), hostID, tsMs, nonce, sig); err != nil {
		return "", err
	}
	if hs != nil && !hs.isDeviceAuthorized(devPub) {
		return "", errors.New("device not authorized for host")
	}
	if err := s.replay.CheckAt(nowMs, tsMs, "edge:"+hostID+":"+nonce); err != nil {
		return "", err
	}
	return devPub, nil
}

func (s *Server) recordEdgeAuthFailure(ip, hostID string, err error) {
	s.connectErrors.Inc(s.nowFn())
	if s.runtimeEvents == nil || err == nil {
		return
	}
	switch {
	case errors.Is(err, connectproto.ErrClockSkew):
		s.runtimeEvents.Record("warn", "replay", ip, "clock_skew", fmt.Sprintf("Edge auth clock skew on host %s", hostID))
	case errors.Is(err, connectproto.ErrReplayDetected):
		s.runtimeEvents.Record("warn", "replay", ip, "replay_detected", fmt.Sprintf("Edge auth replay detected on host %s", hostID))
	default:
		s.runtimeEvents.Record("warn", "auth", ip, "edge_auth_failed", fmt.Sprintf("Edge auth failed on host %s: %v", hostID, err))
	}
}

func (s *Server) writeAuthError(w http.ResponseWriter, err error) {
	if errors.Is(err, connectproto.ErrClockSkew) {
		writeJSON(w, http.StatusUnauthorized, connectproto.ClockSkewErrorBody{
			Error:        "clock skew exceeds allowed window",
			Code:         "clock_skew",
			ServerTimeMs: s.nowMs(),
		})
		return
	}
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error": err.Error(),
		"code":  "forbidden",
	})
}

func isTrustedProxyIP(ip net.IP) bool {
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	// Only trust forwarding headers when the direct peer is loopback or a private-network reverse proxy.
	remoteIP := net.ParseIP(host)
	if !isTrustedProxyIP(remoteIP) {
		return host
	}

	// Parse X-Forwarded-For from right to left, skipping trusted loopback/private proxy hops so
	// attacker-prepended leftmost IPs or malformed headers can never spoof rate-limit buckets.
	var trustedFallback string
	if xffVals := r.Header.Values("X-Forwarded-For"); len(xffVals) > 0 {
		joined := strings.Join(xffVals, ",")
		parts := strings.Split(joined, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			if cand == "" {
				break
			}
			ip := net.ParseIP(cand)
			if ip == nil {
				break
			}
			if !isTrustedProxyIP(ip) {
				return ip.String()
			}
			if trustedFallback == "" || (!ip.IsLoopback() && net.ParseIP(trustedFallback).IsLoopback()) {
				trustedFallback = ip.String()
			}
		}
	}

	// Fallback to X-Real-IP (validated with net.ParseIP), then trusted private hop, then direct peer.
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if ip := net.ParseIP(xri); ip != nil {
			return ip.String()
		}
	}
	if trustedFallback != "" {
		return trustedFallback
	}
	return host
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
