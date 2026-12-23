package connect

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

// ErrBindReqNonceDowngrade is returned when a peer previously negotiated BindReqNonce=true
// and a subsequent handshake response attempts to downgrade to BindReqNonce=false.
var ErrBindReqNonceDowngrade = errors.New("bindReqNonce downgrade detected")

// PeerTarget identifies a remote same-space desktop peer and its candidate Connect base URLs.
type PeerTarget struct {
	HostID     string   // self-certifying hostId (derived from HostPubKey if omitted)
	HostPubKey string   // base64url Ed25519 public key of target desktop
	Routes     []string // candidate base URLs ordered or unordered (LAN > Tailscale > Relay)
}

type peerCachedSession struct {
	baseURL      string
	sessionID    string
	token        string
	c2sKey       []byte
	s2cKey       []byte
	txAEAD       cipher.AEAD
	rxAEAD       cipher.AEAD
	bindReqNonce bool
	dualSession  bool
	expiresAt    time.Time
}

type routeBackoffState struct {
	until    time.Time
	failures int
}

// PeerClient is a lightweight pure-Go StarHelm Connect E2EE client enabling a desktop host
// to invoke peer/mobile RPCs directly on another authorized same-space desktop host
// using the exact Connect handshake (/api/handshake) and encrypted RPC (/api/rpc) wire protocol.
type PeerClient struct {
	selfHostID string
	selfPub    ed25519.PublicKey
	selfPubB64 string
	selfPriv   ed25519.PrivateKey
	httpClient *http.Client
	nowFn      func() time.Time

	mu                 sync.Mutex
	sessions           map[string]*peerCachedSession // targetHostID -> active E2EE session
	routeBackoff       map[string]routeBackoffState  // baseURL -> skip until after failure
	clockOffsets       map[string]int64              // targetHostID -> serverTimeMs - localNowMs
	hsMu               map[string]*sync.Mutex        // targetHostID -> singleflight handshake mutex
	pinnedBindReqNonce map[string]bool               // targetHostID -> peer negotiated BindReqNonce=true (anti-downgrade pin)
}

// NewPeerClient constructs a pure-Go Connect client authenticated by the local desktop's Ed25519 keypair.
func NewPeerClient(selfPub ed25519.PublicKey, selfPriv ed25519.PrivateKey, httpClient *http.Client) *PeerClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	pubCopy := append(ed25519.PublicKey(nil), selfPub...)
	privCopy := append(ed25519.PrivateKey(nil), selfPriv...)
	return &PeerClient{
		selfHostID:         connectproto.DeriveHostID(pubCopy),
		selfPub:            pubCopy,
		selfPubB64:         connectproto.EncodeB64(pubCopy),
		selfPriv:           privCopy,
		httpClient:         httpClient,
		nowFn:              time.Now,
		sessions:           make(map[string]*peerCachedSession),
		routeBackoff:       make(map[string]routeBackoffState),
		clockOffsets:       make(map[string]int64),
		hsMu:               make(map[string]*sync.Mutex),
		pinnedBindReqNonce: make(map[string]bool),
	}
}

// InvalidateSession drops any cached E2EE session for targetHostID.
func (c *PeerClient) InvalidateSession(targetHostID string) {
	c.invalidateSessionIfMatch(targetHostID, "")
}

func (c *PeerClient) invalidateSessionIfMatch(targetHostID, sessionID string) {
	key := strings.ToLower(strings.TrimSpace(targetHostID))
	c.mu.Lock()
	if cur := c.sessions[key]; cur != nil && (sessionID == "" || cur.sessionID == sessionID) {
		delete(c.sessions, key)
	}
	c.mu.Unlock()
}

func (c *PeerClient) targetHandshakeLock(targetHostID string) *sync.Mutex {
	key := strings.ToLower(strings.TrimSpace(targetHostID))
	c.mu.Lock()
	if c.hsMu == nil {
		c.hsMu = make(map[string]*sync.Mutex)
	}
	mu := c.hsMu[key]
	if mu == nil {
		mu = &sync.Mutex{}
		c.hsMu[key] = mu
	}
	c.mu.Unlock()
	return mu
}

func (c *PeerClient) nowMsForTarget(targetHostID string) int64 {
	key := strings.ToLower(strings.TrimSpace(targetHostID))
	c.mu.Lock()
	off := c.clockOffsets[key]
	c.mu.Unlock()
	return c.nowMs() + off
}

func (c *PeerClient) setClockOffset(targetHostID string, serverTimeMs int64) {
	if serverTimeMs <= 0 {
		return
	}
	key := strings.ToLower(strings.TrimSpace(targetHostID))
	c.mu.Lock()
	if c.clockOffsets == nil {
		c.clockOffsets = make(map[string]int64)
	}
	c.clockOffsets[key] = serverTimeMs - c.nowMs()
	c.mu.Unlock()
}

// Close clears all cached E2EE peer sessions, backoff/clock maps, and closes idle HTTP connections.
func (c *PeerClient) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.sessions = make(map[string]*peerCachedSession)
	c.routeBackoff = make(map[string]routeBackoffState)
	c.clockOffsets = make(map[string]int64)
	c.mu.Unlock()
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

func (c *PeerClient) nowMs() int64 {
	if c.nowFn != nil {
		return c.nowFn().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (c *PeerClient) signEdgeHeaders(req *http.Request, targetHostID string, tsMs int64) {
	if targetHostID == "" || len(c.selfPriv) != ed25519.PrivateKeySize {
		return
	}
	nonce, err := connectproto.RandomToken(10)
	if err != nil {
		return
	}
	req.Header.Set("X-StarHelm-Device-Pub", c.selfPubB64)
	req.Header.Set("X-StarHelm-Ts", fmt.Sprintf("%d", tsMs))
	req.Header.Set("X-StarHelm-Nonce", nonce)
	req.Header.Set("X-StarHelm-Sig", connectproto.SignEdgeAuth(c.selfPriv, targetHostID, tsMs, nonce))
}

func classifyRouteCandidate(rawURL string) (connectproto.RouteCandidate, bool) {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if trimmed == "" {
		return connectproto.RouteCandidate{}, false
	}
	if strings.Contains(trimmed, "/h/") {
		return connectproto.RouteCandidate{
			Kind:     connectproto.RouteRelay,
			BaseURL:  trimmed,
			Priority: 3,
		}, true
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return connectproto.RouteCandidate{
			Kind:     connectproto.RouteRelay,
			BaseURL:  trimmed,
			Priority: 3,
		}, true
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || host == "127.0.0.1" {
		return connectproto.RouteCandidate{
			Kind:     connectproto.RouteLAN,
			BaseURL:  trimmed,
			Priority: 1,
		}, true
	}
	if ip := net.ParseIP(host); ip != nil {
		if isPrivateLANIPv4(ip) {
			return connectproto.RouteCandidate{
				Kind:     connectproto.RouteLAN,
				BaseURL:  trimmed,
				Priority: 1,
			}, true
		}
		if isTailscaleIPv4(ip) {
			return connectproto.RouteCandidate{
				Kind:     connectproto.RouteTailscale,
				BaseURL:  trimmed,
				Priority: 2,
			}, true
		}
	}
	if strings.HasSuffix(host, ".ts.net") {
		return connectproto.RouteCandidate{
			Kind:     connectproto.RouteTailscale,
			BaseURL:  trimmed,
			Priority: 2,
		}, true
	}
	return connectproto.RouteCandidate{
		Kind:     connectproto.RouteRelay,
		BaseURL:  trimmed,
		Priority: 3,
	}, true
}

func routeURLsToCandidates(rawRoutes []string) []connectproto.RouteCandidate {
	sorted := sortPeerRoutes(rawRoutes)
	out := make([]connectproto.RouteCandidate, 0, len(sorted))
	for _, r := range sorted {
		if cand, ok := classifyRouteCandidate(r); ok {
			out = append(out, cand)
		}
	}
	return out
}

func classifyPeerRoutePriority(rawURL string) int {
	cand, ok := classifyRouteCandidate(rawURL)
	if !ok {
		return 99
	}
	return cand.Priority
}

func sortPeerRoutes(routes []string) []string {
	type scored struct {
		url      string
		priority int
		idx      int
	}
	seen := make(map[string]bool, len(routes))
	list := make([]scored, 0, len(routes))
	for i, r := range routes {
		clean := strings.TrimRight(strings.TrimSpace(r), "/")
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		list = append(list, scored{
			url:      clean,
			priority: classifyPeerRoutePriority(clean),
			idx:      i,
		})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].priority != list[j].priority {
			return list[i].priority < list[j].priority
		}
		return list[i].idx < list[j].idx
	})
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.url
	}
	return out
}

func (c *PeerClient) resolveTargetIdentity(target PeerTarget) (hostID string, hostPub ed25519.PublicKey, err error) {
	pubBytes, err := connectproto.DecodeB64(target.HostPubKey)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return "", nil, errors.New("invalid target host public key")
	}
	hostPub = ed25519.PublicKey(pubBytes)
	hostID = strings.ToLower(strings.TrimSpace(target.HostID))
	if hostID == "" {
		hostID = connectproto.DeriveHostID(hostPub)
	}
	return hostID, hostPub, nil
}

func (c *PeerClient) handshake(ctx context.Context, targetHostID string, remoteHostPub ed25519.PublicKey, baseURL string) (*peerCachedSession, error) {
	return c.handshakeWithPurpose(ctx, targetHostID, remoteHostPub, baseURL, "")
}

func (c *PeerClient) handshakeWithPurpose(ctx context.Context, targetHostID string, remoteHostPub ed25519.PublicKey, baseURL, purpose string) (*peerCachedSession, error) {
	if len(c.selfPriv) != ed25519.PrivateKeySize || len(c.selfPub) != ed25519.PublicKeySize {
		return nil, errors.New("local peer Ed25519 identity not initialized")
	}

	tsMs := c.nowMsForTarget(targetHostID)
	for attempt := 0; attempt < 2; attempt++ {
		cXPriv, err := connectproto.GenerateX25519Keypair()
		if err != nil {
			return nil, err
		}
		cXPubBytes := cXPriv.PublicKey().Bytes()
		cXPubB64 := connectproto.EncodeB64(cXPubBytes)
		nonce, err := connectproto.RandomToken(12)
		if err != nil {
			return nil, err
		}
		sigMsg := []byte(fmt.Sprintf("starhelm-hs-req-v1|%s|%s|%s|%d|%s", targetHostID, c.selfPubB64, cXPubB64, tsMs, nonce))
		sig := ed25519.Sign(c.selfPriv, sigMsg)

		reqBytes, err := json.Marshal(connectproto.HandshakeRequest{
			HostID:        targetHostID,
			DevicePubKey:  c.selfPubB64,
			ClientXPubB64: cXPubB64,
			TsMs:          tsMs,
			Nonce:         nonce,
			SignatureB64:  connectproto.EncodeB64(sig),
			BindReqNonce:  true,
			Purpose:       purpose,
		})
		if err != nil {
			return nil, err
		}

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/handshake", bytes.NewReader(reqBytes))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		c.signEdgeHeaders(httpReq, targetHostID, tsMs)

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			return nil, err
		}
		rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}

		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			var skew connectproto.ClockSkewErrorBody
			if json.Unmarshal(rawBody, &skew) == nil && skew.Code == "clock_skew" && skew.ServerTimeMs > 0 {
				c.setClockOffset(targetHostID, skew.ServerTimeMs)
				tsMs = skew.ServerTimeMs
				continue
			}
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("peer handshake %s failed (%d): %s", baseURL, resp.StatusCode, truncatePeerErrorBody(rawBody, 512))
		}

		var hsResp connectproto.HandshakeResponse
		if err := json.Unmarshal(rawBody, &hsResp); err != nil {
			return nil, fmt.Errorf("decode handshake response: %w", err)
		}
		if hsResp.SessionID == "" || hsResp.Token == "" {
			return nil, errors.New("incomplete handshake response")
		}
		if hsResp.ServerTimeMs > 0 {
			c.setClockOffset(targetHostID, hsResp.ServerTimeMs)
		}

		hXBytes, err := connectproto.DecodeB64(hsResp.HostXPubB64)
		if err != nil {
			return nil, fmt.Errorf("decode host x25519 pubkey: %w", err)
		}
		hSigBytes, err := connectproto.DecodeB64(hsResp.HostSigB64)
		if err != nil || len(hSigBytes) != ed25519.SignatureSize {
			return nil, connectproto.ErrInvalidSignature
		}
		th := connectproto.HandshakeTranscriptHashWithFlags(targetHostID, remoteHostPub, c.selfPub, cXPubBytes, hXBytes, tsMs, nonce, hsResp.BindReqNonce)
		if !ed25519.Verify(remoteHostPub, th, hSigBytes) {
			return nil, connectproto.ErrInvalidSignature
		}
		hostKey := strings.ToLower(strings.TrimSpace(targetHostID))
		c.mu.Lock()
		if c.pinnedBindReqNonce == nil {
			c.pinnedBindReqNonce = make(map[string]bool)
		}
		if hsResp.BindReqNonce {
			c.pinnedBindReqNonce[hostKey] = true
		} else if c.pinnedBindReqNonce[hostKey] {
			c.mu.Unlock()
			return nil, fmt.Errorf("peer handshake %s rejected: %w for host %s", baseURL, ErrBindReqNonceDowngrade, targetHostID)
		}
		c.mu.Unlock()
		hXPub, err := cXPriv.Curve().NewPublicKey(hXBytes)
		if err != nil {
			return nil, fmt.Errorf("parse host x25519 pubkey: %w", err)
		}
		shared, err := cXPriv.ECDH(hXPub)
		if err != nil {
			return nil, fmt.Errorf("ecdh: %w", err)
		}
		c2sKey, s2cKey, err := connectproto.DeriveSessionKeys(shared, th)
		if err != nil {
			return nil, err
		}
		txAEAD, err := connectproto.NewAESGCMAEAD(c2sKey)
		if err != nil {
			return nil, err
		}
		rxAEAD, err := connectproto.NewAESGCMAEAD(s2cKey)
		if err != nil {
			return nil, err
		}
		localNow := time.Now()
		if c.nowFn != nil {
			localNow = c.nowFn()
		}
		var exp time.Time
		if hsResp.ExpiresAtMs > 0 && hsResp.ServerTimeMs > 0 && hsResp.ExpiresAtMs > hsResp.ServerTimeMs {
			exp = localNow.Add(time.Duration(hsResp.ExpiresAtMs-hsResp.ServerTimeMs) * time.Millisecond)
		} else if hsResp.ExpiresAtMs > 0 {
			exp = time.UnixMilli(hsResp.ExpiresAtMs)
		}
		if exp.IsZero() {
			exp = localNow.Add(SessionTTL)
		}
		return &peerCachedSession{
			baseURL:      baseURL,
			sessionID:    hsResp.SessionID,
			token:        hsResp.Token,
			c2sKey:       c2sKey,
			s2cKey:       s2cKey,
			txAEAD:       txAEAD,
			rxAEAD:       rxAEAD,
			bindReqNonce: hsResp.BindReqNonce,
			dualSession:  hsResp.DualSession,
			expiresAt:    exp,
		}, nil
	}
	return nil, errors.New("peer handshake failed after clock skew retry")
}

func truncatePeerErrorBody(raw []byte, maxBytes int) string {
	s := strings.TrimSpace(string(raw))
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return s[:maxBytes]
	}
	return s[:maxBytes-3] + "..."
}

func isRelayBackoffError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "failed (503)") ||
		strings.Contains(msg, "failed (502)") ||
		strings.Contains(msg, "failed (504)") ||
		strings.Contains(msg, "failed (404)") ||
		strings.Contains(msg, "response (503)") ||
		strings.Contains(msg, "response (502)") ||
		strings.Contains(msg, "response (504)") ||
		strings.Contains(msg, "response (404)") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "i/o timeout") ||
		strings.Contains(msg, "EOF")
}

func (c *PeerClient) pruneExpiredRouteBackoffLocked(now time.Time, keepRoute string) {
	for k, st := range c.routeBackoff {
		if k == keepRoute {
			continue
		}
		if st.until.IsZero() || !now.Before(st.until) {
			delete(c.routeBackoff, k)
		}
	}
}

func (c *PeerClient) markRouteFailed(rt string, err error) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, ErrBindReqNonceDowngrade) {
		return
	}
	now := time.Now()
	if c.nowFn != nil {
		now = c.nowFn()
	}
	cand, _ := classifyRouteCandidate(rt)
	if cand.Kind == connectproto.RouteLAN || cand.Kind == connectproto.RouteTailscale {
		// Failed direct LAN/Tailscale IPs back off for 30s so immediate failover to Relay stays fast.
		c.mu.Lock()
		c.pruneExpiredRouteBackoffLocked(now, rt)
		bo := c.routeBackoff[rt]
		c.routeBackoff[rt] = routeBackoffState{until: now.Add(30 * time.Second), failures: bo.failures + 1}
		c.mu.Unlock()
	} else if isRelayBackoffError(err) {
		// Relay 502/503/504/404, dial/transport errors, and timeouts use bounded 5s -> 30s exponential backoff (never 3 minutes!).
		c.mu.Lock()
		c.pruneExpiredRouteBackoffLocked(now, rt)
		bo := c.routeBackoff[rt]
		failures := bo.failures + 1
		delay := 5 * time.Second
		for i := 1; i < failures && delay < 30*time.Second; i++ {
			delay *= 2
		}
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
		c.routeBackoff[rt] = routeBackoffState{until: now.Add(delay), failures: failures}
		c.mu.Unlock()
	}
}

func routeInList(baseURL string, routes []string) bool {
	norm := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if norm == "" {
		return false
	}
	for _, rt := range routes {
		if strings.TrimRight(strings.TrimSpace(rt), "/") == norm {
			return true
		}
	}
	return false
}

func (c *PeerClient) hasOtherAvailableRoute(routes []string, currentBaseURL string) bool {
	sorted := sortPeerRoutes(routes)
	cur := strings.TrimRight(strings.TrimSpace(currentBaseURL), "/")
	now := time.Now()
	if c.nowFn != nil {
		now = c.nowFn()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rt := range sorted {
		if rt == cur {
			continue
		}
		bo := c.routeBackoff[rt]
		if bo.until.IsZero() || !now.Before(bo.until) {
			return true
		}
	}
	return false
}

func (c *PeerClient) getOrEstablishSession(ctx context.Context, target PeerTarget) (string, *peerCachedSession, error) {
	targetHostID, remoteHostPub, err := c.resolveTargetIdentity(target)
	if err != nil {
		return "", nil, err
	}
	routes := sortPeerRoutes(target.Routes)
	if len(routes) == 0 {
		return "", nil, errors.New("no candidate routes for peer")
	}

	now := time.Now()
	if c.nowFn != nil {
		now = c.nowFn()
	}
	c.mu.Lock()
	if cached := c.sessions[targetHostID]; cached != nil {
		if !routeInList(cached.baseURL, routes) {
			delete(c.sessions, targetHostID)
		} else if now.Add(30*time.Second).Before(cached.expiresAt) {
			c.mu.Unlock()
			return targetHostID, cached, nil
		}
	}
	c.mu.Unlock()

	// Singleflight per-target handshake so concurrent RPCs don't race and evict each other's sessions.
	hsLock := c.targetHandshakeLock(targetHostID)
	hsLock.Lock()
	defer hsLock.Unlock()

	if c.nowFn != nil {
		now = c.nowFn()
	} else {
		now = time.Now()
	}
	c.mu.Lock()
	if cached := c.sessions[targetHostID]; cached != nil {
		if !routeInList(cached.baseURL, routes) {
			delete(c.sessions, targetHostID)
		} else if now.Add(30*time.Second).Before(cached.expiresAt) {
			c.mu.Unlock()
			return targetHostID, cached, nil
		}
	}
	c.mu.Unlock()

	var lastErr error
	for _, rt := range routes {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		if c.nowFn != nil {
			now = c.nowFn()
		} else {
			now = time.Now()
		}
		c.mu.Lock()
		bo := c.routeBackoff[rt]
		c.mu.Unlock()
		if !bo.until.IsZero() && now.Before(bo.until) {
			lastErr = fmt.Errorf("peer route %s in backoff until %s", rt, bo.until.Format(time.RFC3339))
			continue
		}
		hsCtx := ctx
		var hsCancel context.CancelFunc
		if len(routes) > 1 && classifyPeerRoutePriority(rt) <= 2 {
			hsCtx, hsCancel = context.WithTimeout(ctx, 3*time.Second)
		}
		sess, hsErr := c.handshake(hsCtx, targetHostID, remoteHostPub, rt)
		if hsCancel != nil {
			hsCancel()
		}
		if hsErr == nil {
			c.mu.Lock()
			c.sessions[targetHostID] = sess
			delete(c.routeBackoff, rt)
			c.mu.Unlock()
			return targetHostID, sess, nil
		}
		c.markRouteFailed(rt, hsErr)
		lastErr = hsErr
	}
	if lastErr == nil {
		lastErr = errors.New("unable to connect to peer on any route")
	}
	return "", nil, lastErr
}

// establishWSSession negotiates a fresh session for a persistent desktop-peer live screen WebSocket.
// Upgraded remote hosts honor Purpose="ws" and isolate this session from HTTP RPC sessions (DualSession=true)
// so RPC re-handshakes and WS rekeys NEVER evict each other. When talking to an older host that does not
// support DualSession, the fresh session is atomically published into c.sessions so subsequent RPCs share it
// instead of triggering a session-eviction ping-pong loop.
func (c *PeerClient) establishWSSession(ctx context.Context, target PeerTarget) (string, *peerCachedSession, error) {
	targetHostID, remoteHostPub, err := c.resolveTargetIdentity(target)
	if err != nil {
		return "", nil, err
	}
	routes := sortPeerRoutes(target.Routes)
	if len(routes) == 0 {
		return "", nil, errors.New("no candidate routes for peer")
	}

	// Prefer the currently proven RPC route first so WS immediately rides the fastest healthy link (LAN > TS > Relay).
	c.mu.Lock()
	preferredBase := ""
	if cached := c.sessions[targetHostID]; cached != nil && routeInList(cached.baseURL, routes) {
		preferredBase = strings.TrimRight(strings.TrimSpace(cached.baseURL), "/")
	}
	c.mu.Unlock()
	if preferredBase != "" {
		ordered := make([]string, 0, len(routes))
		ordered = append(ordered, preferredBase)
		for _, rt := range routes {
			if strings.TrimRight(strings.TrimSpace(rt), "/") != preferredBase {
				ordered = append(ordered, rt)
			}
		}
		routes = ordered
	}

	hsLock := c.targetHandshakeLock(targetHostID)
	hsLock.Lock()
	defer hsLock.Unlock()

	var lastErr error
	for _, rt := range routes {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		now := time.Now()
		if c.nowFn != nil {
			now = c.nowFn()
		}
		c.mu.Lock()
		bo := c.routeBackoff[rt]
		c.mu.Unlock()
		if !bo.until.IsZero() && now.Before(bo.until) {
			lastErr = fmt.Errorf("peer route %s in backoff until %s", rt, bo.until.Format(time.RFC3339))
			continue
		}
		hsCtx := ctx
		var hsCancel context.CancelFunc
		if len(routes) > 1 && classifyPeerRoutePriority(rt) <= 2 {
			hsCtx, hsCancel = context.WithTimeout(ctx, 3*time.Second)
		}
		sess, hsErr := c.handshakeWithPurpose(hsCtx, targetHostID, remoteHostPub, rt, "ws")
		if hsCancel != nil {
			hsCancel()
		}
		if hsErr == nil {
			c.mu.Lock()
			delete(c.routeBackoff, rt)
			if !sess.dualSession {
				// Older remote host evicts previous sessions on handshake: share this session with RPCs cleanly.
				c.sessions[targetHostID] = sess
			}
			c.mu.Unlock()
			return targetHostID, sess, nil
		}
		c.markRouteFailed(rt, hsErr)
		lastErr = hsErr
	}
	if lastErr == nil {
		lastErr = errors.New("unable to connect to peer ws on any route")
	}
	return "", nil, lastErr
}

// CallRPC invokes an encrypted StarHelm Connect RPC on a target same-space desktop peer,
// transparently negotiating E2EE session keys and preferring LAN > Tailscale > Relay routes.
func (c *PeerClient) CallRPC(ctx context.Context, target PeerTarget, action string, payload any, clientRequestID string) (connectproto.MobileRPCResponse, int, error) {
	var rawPayload json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return connectproto.MobileRPCResponse{}, 0, err
		}
		rawPayload = b
	}

	for attempt := 0; attempt < 2; attempt++ {
		targetHostID, sess, err := c.getOrEstablishSession(ctx, target)
		if err != nil {
			return connectproto.MobileRPCResponse{}, 0, err
		}
		rpcResp, statusCode, retrySession, routeFailed, err := c.sendEncryptedRPC(ctx, targetHostID, sess, action, rawPayload, clientRequestID)
		if routeFailed {
			// On attempt == 0, only back off the failed route immediately if another non-backed-off
			// route is available for failover (e.g. LAN -> Relay). If sess.baseURL is the sole
			// remaining available route, skip backoff on attempt == 0 so attempt == 1 can
			// immediately re-handshake on a fresh connection (and getOrEstablishSession will
			// naturally apply backoff if the handshake itself fails).
			if attempt > 0 || c.hasOtherAvailableRoute(target.Routes, sess.baseURL) {
				c.markRouteFailed(sess.baseURL, err)
			}
		}
		if retrySession && attempt == 0 {
			c.invalidateSessionIfMatch(targetHostID, sess.sessionID)
			continue
		}
		return rpcResp, statusCode, err
	}
	return connectproto.MobileRPCResponse{}, 0, errors.New("peer rpc failed after session refresh")
}

func (c *PeerClient) sendEncryptedRPC(
	ctx context.Context,
	targetHostID string,
	sess *peerCachedSession,
	action string,
	rawPayload json.RawMessage,
	clientRequestID string,
) (connectproto.MobileRPCResponse, int, bool, bool, error) {
	plain, err := json.Marshal(connectproto.MobileRPCRequest{
		Action:          action,
		Payload:         rawPayload,
		ClientRequestID: clientRequestID,
	})
	if err != nil {
		return connectproto.MobileRPCResponse{}, 0, false, false, err
	}

	for skewAttempt := 0; skewAttempt < 2; skewAttempt++ {
		nonce, err := connectproto.RandomNonce96()
		if err != nil {
			return connectproto.MobileRPCResponse{}, 0, false, false, err
		}
		tsMs := c.nowMsForTarget(targetHostID)
		aad := []byte(fmt.Sprintf("%s|%d", sess.sessionID, tsMs))
		var ct []byte
		if sess.txAEAD != nil {
			ct, err = connectproto.EncryptWithAEAD(sess.txAEAD, nonce, plain, aad)
		} else {
			ct, err = connectproto.EncryptAESGCM(sess.c2sKey, nonce, plain, aad)
		}
		if err != nil {
			return connectproto.MobileRPCResponse{}, 0, false, false, err
		}
		reqNonceB64 := connectproto.EncodeB64(nonce)
		envBytes, err := json.Marshal(connectproto.EncryptedHTTPEnvelope{
			SessionID:     sess.sessionID,
			TsMs:          tsMs,
			NonceB64:      reqNonceB64,
			CiphertextB64: connectproto.EncodeB64(ct),
		})
		if err != nil {
			return connectproto.MobileRPCResponse{}, 0, false, false, err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, sess.baseURL+"/api/rpc", bytes.NewReader(envBytes))
		if err != nil {
			return connectproto.MobileRPCResponse{}, 0, false, false, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+sess.token)
		c.signEdgeHeaders(req, targetHostID, tsMs)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return connectproto.MobileRPCResponse{}, 0, true, true, err
		}
		const maxPeerRPCResponseBytes = 2 * connectproto.MaxHTTPBodyBytes
		rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPeerRPCResponseBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return connectproto.MobileRPCResponse{}, resp.StatusCode, true, true, readErr
		}
		if int64(len(rawBody)) > maxPeerRPCResponseBytes {
			return connectproto.MobileRPCResponse{}, resp.StatusCode, false, false, fmt.Errorf("peer rpc response exceeds %d bytes limit", maxPeerRPCResponseBytes)
		}

		if resp.StatusCode == http.StatusUnauthorized {
			var skew connectproto.ClockSkewErrorBody
			if skewAttempt == 0 && json.Unmarshal(rawBody, &skew) == nil && skew.Code == "clock_skew" && skew.ServerTimeMs > 0 {
				c.setClockOffset(targetHostID, skew.ServerTimeMs)
				continue
			}
			return connectproto.MobileRPCResponse{}, resp.StatusCode, true, false, fmt.Errorf("peer session unauthorized (%d): %s", resp.StatusCode, truncatePeerErrorBody(rawBody, 512))
		}

		var outEnv connectproto.EncryptedHTTPEnvelope
		if err := json.Unmarshal(rawBody, &outEnv); err != nil || outEnv.CiphertextB64 == "" {
			respErr := fmt.Errorf("unexpected peer rpc response (%d): %s", resp.StatusCode, truncatePeerErrorBody(rawBody, 512))
			retry := resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout || resp.StatusCode == http.StatusNotFound
			return connectproto.MobileRPCResponse{}, resp.StatusCode, retry, retry, respErr
		}
		if outEnv.SessionID != sess.sessionID {
			return connectproto.MobileRPCResponse{}, resp.StatusCode, false, false, errors.New("peer rpc response session mismatch")
		}
		respNonce, err := connectproto.DecodeB64(outEnv.NonceB64)
		if err != nil || len(respNonce) != 12 {
			return connectproto.MobileRPCResponse{}, resp.StatusCode, false, false, connectproto.ErrInvalidNonce
		}
		respCT, err := connectproto.DecodeB64(outEnv.CiphertextB64)
		if err != nil {
			return connectproto.MobileRPCResponse{}, resp.StatusCode, false, false, err
		}
		var respAAD []byte
		if sess.bindReqNonce {
			respAAD = []byte(fmt.Sprintf("%s|%d|%s", sess.sessionID, outEnv.TsMs, reqNonceB64))
		} else {
			respAAD = []byte(fmt.Sprintf("%s|%d", sess.sessionID, outEnv.TsMs))
		}
		var pt []byte
		if sess.rxAEAD != nil {
			pt, err = connectproto.DecryptWithAEAD(sess.rxAEAD, respNonce, respCT, respAAD)
		} else {
			pt, err = connectproto.DecryptAESGCM(sess.s2cKey, respNonce, respCT, respAAD)
		}
		if err != nil {
			return connectproto.MobileRPCResponse{}, resp.StatusCode, false, false, err
		}
		var rpcResp connectproto.MobileRPCResponse
		if err := json.Unmarshal(pt, &rpcResp); err != nil {
			return connectproto.MobileRPCResponse{}, resp.StatusCode, false, false, err
		}
		return rpcResp, resp.StatusCode, false, false, nil
	}
	return connectproto.MobileRPCResponse{}, http.StatusUnauthorized, true, false, errors.New("peer rpc failed after clock skew retry")
}

// PushHotOps sends a batch of causal SyncOps directly to an online same-space desktop peer.
func (c *PeerClient) PushHotOps(ctx context.Context, target PeerTarget, ops []domain.SyncOp) (int, error) {
	if len(ops) == 0 {
		return 0, nil
	}
	resp, status, err := c.CallRPC(ctx, target, "peer.pushHotOps", map[string]any{"ops": ops}, "")
	if err != nil {
		return 0, err
	}
	if !resp.OK || status != http.StatusOK {
		return 0, fmt.Errorf("peer.pushHotOps failed (%d/%s): %s", status, resp.Code, resp.Error)
	}
	if mp, ok := resp.Data.(map[string]any); ok {
		if applied, ok := mp["applied"].(float64); ok {
			return int(applied), nil
		}
	}
	return 0, nil
}

// HandoffPrepare asks a remote online desktop peer to pause a task and upload its encrypted workspace delta.
func (c *PeerClient) HandoffPrepare(ctx context.Context, target PeerTarget, taskID, syncKey string) (map[string]any, error) {
	resp, status, err := c.CallRPC(ctx, target, "peer.handoffPrepare", map[string]any{
		"taskId":  taskID,
		"syncKey": syncKey,
	}, "")
	if err != nil {
		return nil, err
	}
	if !resp.OK || status != http.StatusOK {
		return nil, fmt.Errorf("peer.handoffPrepare failed (%d/%s): %s", status, resp.Code, resp.Error)
	}
	if mp, ok := resp.Data.(map[string]any); ok {
		return mp, nil
	}
	return map[string]any{"ok": true}, nil
}

// FetchWorkspaceDelta requests a remote desktop peer's encrypted workspace delta reference for a task.
func (c *PeerClient) FetchWorkspaceDelta(ctx context.Context, target PeerTarget, taskID, syncKey string) (map[string]any, error) {
	resp, status, err := c.CallRPC(ctx, target, "peer.fetchWorkspaceDelta", map[string]any{
		"taskId":  taskID,
		"syncKey": syncKey,
	}, "")
	if err != nil {
		return nil, err
	}
	if !resp.OK || status != http.StatusOK {
		return nil, fmt.Errorf("peer.fetchWorkspaceDelta failed (%d/%s): %s", status, resp.Code, resp.Error)
	}
	if mp, ok := resp.Data.(map[string]any); ok {
		return mp, nil
	}
	return map[string]any{"ok": true}, nil
}

// ErrPeerTargetIsSelf indicates the target host is the local desktop itself (execute locally).
var ErrPeerTargetIsSelf = errors.New("target peer is self")

// PeerUnreachableError describes why a remote same-space desktop peer cannot currently be reached
// over StarHelm Connect E2EE RPC, with a crisp user-facing Chinese message.
type PeerUnreachableError struct {
	HostID   string
	HostName string
	Reason   string // offline | connect_disabled | no_routes | no_identity | transport
	Cause    error
}

func (e *PeerUnreachableError) Error() string {
	name := strings.TrimSpace(e.HostName)
	if name == "" {
		name = strings.TrimSpace(e.HostID)
	}
	if name == "" {
		name = "远端主机"
	}
	return fmt.Sprintf("执行机「%s」当前离线或未开启移动直连（StarHelm Connect），暂时无法远程查看实时输出或原地遥控；可点击「接管到本机」切换至当前电脑执行。", name)
}

func (e *PeerUnreachableError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// GetTaskScreen fetches live terminal output of a task running on a remote same-space desktop peer.
// Optional syncKey enables cross-PC task ID resolution when local task IDs differ across hosts.
func (c *PeerClient) GetTaskScreen(ctx context.Context, target PeerTarget, taskID string, syncKey ...string) (connectproto.MobileRPCResponse, error) {
	payload := map[string]any{"taskId": strings.TrimSpace(taskID)}
	if len(syncKey) > 0 && strings.TrimSpace(syncKey[0]) != "" {
		payload["syncKey"] = strings.TrimSpace(syncKey[0])
	}
	resp, _, err := c.CallRPC(ctx, target, "mobile.getTaskScreen", payload, "")
	return resp, err
}

// ReplyCheckpoint submits a checkpoint decision to a task running on a remote same-space desktop peer.
func (c *PeerClient) ReplyCheckpoint(ctx context.Context, target PeerTarget, payload any, clientRequestID string) (connectproto.MobileRPCResponse, error) {
	resp, _, err := c.CallRPC(ctx, target, "mobile.replyCheckpoint", payload, clientRequestID)
	return resp, err
}

// SelfHostID returns this desktop's canonical hostId from SyncCoordinator, Connect identity, or store.
func (m *Manager) SelfHostID(ctx context.Context) string {
	if m == nil {
		return ""
	}
	if coord := m.getSyncCoordinator(); coord != nil {
		if hid := strings.TrimSpace(coord.SelfHostID()); hid != "" {
			return hid
		}
	}
	if hid, _, _ := m.HostIdentity(); strings.TrimSpace(hid) != "" {
		return strings.TrimSpace(hid)
	}
	if m.store != nil {
		if ident, err := m.store.GetConnectHostIdentity(ctx); err == nil && ident != nil {
			if pB, err1 := connectproto.DecodeB64(ident.PubKeyB64); err1 == nil && len(pB) == ed25519.PublicKeySize {
				return connectproto.DeriveHostID(ed25519.PublicKey(pB))
			}
		}
	}
	return ""
}

// SyncStatus returns the current Sync Space status from the attached SyncCoordinator, if any.
func (m *Manager) SyncStatus(ctx context.Context) *domain.SyncStatus {
	if m == nil {
		return nil
	}
	if coord := m.getSyncCoordinator(); coord != nil {
		return coord.Status(ctx)
	}
	return nil
}

// SelfHostName returns this host's human-readable display name from the SyncCoordinator or Connect config.
func (m *Manager) SelfHostName(ctx context.Context) string {
	if m == nil {
		return ""
	}
	if coord := m.getSyncCoordinator(); coord != nil {
		if st := coord.Status(ctx); st != nil {
			if hn := strings.TrimSpace(st.HostName); hn != "" {
				return hn
			}
		}
		if hn := strings.TrimSpace(coord.SelfHostName()); hn != "" {
			return hn
		}
	}
	m.mu.RLock()
	hn := strings.TrimSpace(m.hostName)
	m.mu.RUnlock()
	return hn
}

// PeerHostName returns the best known human-readable display name for targetHostID.
func (m *Manager) PeerHostName(ctx context.Context, targetHostID string) string {
	hid := strings.TrimSpace(targetHostID)
	if m == nil || hid == "" {
		return hid
	}
	if coord := m.getSyncCoordinator(); coord != nil {
		if st := coord.Status(ctx); st != nil {
			for _, p := range st.Peers {
				if strings.EqualFold(strings.TrimSpace(p.HostID), hid) && strings.TrimSpace(p.HostName) != "" {
					return strings.TrimSpace(p.HostName)
				}
			}
			for _, mem := range st.Members {
				if strings.EqualFold(strings.TrimSpace(mem.HostID), hid) && strings.TrimSpace(mem.HostName) != "" {
					return strings.TrimSpace(mem.HostName)
				}
			}
		}
	}
	if m.store != nil {
		if peers, err := m.store.ListPairedPeersByRole(ctx, PeerRoleDesktopPeer); err == nil {
			for _, p := range peers {
				if strings.EqualFold(strings.TrimSpace(p.HostID), hid) && strings.TrimSpace(p.Name) != "" {
					return strings.TrimSpace(p.Name)
				}
			}
		}
	}
	return hid
}

func (m *Manager) resolvePeerTarget(ctx context.Context, targetHostID string) (PeerTarget, string, error) {
	hid := strings.TrimSpace(targetHostID)
	selfHostID := m.SelfHostID(ctx)
	if hid == "" || (selfHostID != "" && strings.EqualFold(hid, selfHostID)) {
		return PeerTarget{}, "", ErrPeerTargetIsSelf
	}

	var (
		hostName     string
		pubKey       string
		spaceID      string
		prof         domain.SyncPeerProfile
		hasProf      bool
		relayURL     string
		extraRoutes  []string
	)

	if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
		if st := coord.Status(ctx); st != nil && st.Enabled {
			spaceID = strings.TrimSpace(st.SpaceID)
			for _, mem := range st.Members {
				if strings.EqualFold(strings.TrimSpace(mem.HostID), hid) {
					if strings.TrimSpace(mem.HostName) != "" {
						hostName = strings.TrimSpace(mem.HostName)
					}
					if strings.TrimSpace(mem.PubKey) != "" {
						pubKey = strings.TrimSpace(mem.PubKey)
					}
					break
				}
			}
			for _, p := range st.Peers {
				if strings.EqualFold(strings.TrimSpace(p.HostID), hid) {
					prof = p
					hasProf = true
					if strings.TrimSpace(p.HostName) != "" {
						hostName = strings.TrimSpace(p.HostName)
					}
					break
				}
			}
		}
	}

	if m.store != nil {
		if peers, err := m.store.ListPairedPeersByRole(ctx, PeerRoleDesktopPeer); err == nil {
			for _, p := range peers {
				if !strings.EqualFold(strings.TrimSpace(p.HostID), hid) {
					continue
				}
				if spaceID != "" && strings.TrimSpace(p.SpaceID) != "" && strings.TrimSpace(p.SpaceID) != spaceID {
					continue
				}
				if pubKey == "" && strings.TrimSpace(p.DevicePubKey) != "" {
					pubKey = strings.TrimSpace(p.DevicePubKey)
				}
				if hostName == "" && strings.TrimSpace(p.Name) != "" {
					hostName = strings.TrimSpace(p.Name)
				}
				break
			}
		}
		if cfg, err := m.store.LoadSettings(ctx); err == nil {
			sc := cfg.EffectiveSyncConfig()
			cc := cfg.EffectiveConnectConfig()
			if strings.TrimSpace(sc.RelayURL) != "" {
				relayURL = strings.TrimRight(strings.TrimSpace(sc.RelayURL), "/")
			} else if strings.TrimSpace(cc.RelayURL) != "" {
				relayURL = strings.TrimRight(strings.TrimSpace(cc.RelayURL), "/")
			}
		}
	}
	if relayURL == "" {
		m.mu.RLock()
		relayURL = strings.TrimRight(strings.TrimSpace(m.relayURL), "/")
		m.mu.RUnlock()
	}
	if hostName == "" {
		hostName = hid
	}

	if hasProf && prof.ConnectEnabled != nil && !*prof.ConnectEnabled {
		return PeerTarget{}, hostName, &PeerUnreachableError{
			HostID:   hid,
			HostName: hostName,
			Reason:   "connect_disabled",
		}
	}
	if hasProf && !prof.Online {
		return PeerTarget{}, hostName, &PeerUnreachableError{
			HostID:   hid,
			HostName: hostName,
			Reason:   "offline",
		}
	}

	routes := append([]string(nil), prof.ConnectRoutes...)
	routes = append(routes, extraRoutes...)
	connectAllowed := !hasProf || prof.ConnectEnabled == nil || *prof.ConnectEnabled
	if connectAllowed && relayURL != "" {
		routes = append(routes, relayURL+"/h/"+hid)
	}
	routes = sortPeerRoutes(routes)

	if pubKey == "" {
		return PeerTarget{}, hostName, &PeerUnreachableError{
			HostID:   hid,
			HostName: hostName,
			Reason:   "no_identity",
		}
	}
	if len(routes) == 0 {
		return PeerTarget{}, hostName, &PeerUnreachableError{
			HostID:   hid,
			HostName: hostName,
			Reason:   "no_routes",
		}
	}

	return PeerTarget{
		HostID:     hid,
		HostPubKey: pubKey,
		Routes:     routes,
	}, hostName, nil
}

// CallPeerAction invokes an encrypted StarHelm Connect RPC on another desktop host in the same Sync Space.
// Returns ErrPeerTargetIsSelf when targetHostID is empty or refers to this host, or *PeerUnreachableError
// with a friendly Chinese explanation when the target host is offline or has Connect disabled.
func (m *Manager) CallPeerAction(ctx context.Context, targetHostID, action string, payload any, clientRequestID string) (connectproto.MobileRPCResponse, error) {
	if m == nil {
		return connectproto.MobileRPCResponse{}, &PeerUnreachableError{
			HostID:   strings.TrimSpace(targetHostID),
			HostName: strings.TrimSpace(targetHostID),
			Reason:   "no_identity",
		}
	}
	target, hostName, err := m.resolvePeerTarget(ctx, targetHostID)
	if err != nil {
		return connectproto.MobileRPCResponse{}, err
	}
	client := m.getOrCreatePeerClient(ctx)
	if client == nil {
		return connectproto.MobileRPCResponse{}, &PeerUnreachableError{
			HostID:   target.HostID,
			HostName: hostName,
			Reason:   "no_identity",
		}
	}
	resp, _, callErr := client.CallRPC(ctx, target, action, payload, clientRequestID)
	if callErr != nil {
		return connectproto.MobileRPCResponse{}, &PeerUnreachableError{
			HostID:   target.HostID,
			HostName: hostName,
			Reason:   "transport",
			Cause:    callErr,
		}
	}
	return resp, nil
}

func (m *Manager) getOrCreatePeerClient(ctx context.Context) *PeerClient {
	m.peerClientMu.Lock()
	defer m.peerClientMu.Unlock()
	if m.peerClient != nil {
		return m.peerClient
	}
	_, pub, priv := m.HostIdentity()
	if (len(pub) != ed25519.PublicKeySize || len(priv) != ed25519.PrivateKeySize) && m.store != nil {
		if ident, err := m.store.GetConnectHostIdentity(ctx); err == nil && ident != nil {
			pB, err1 := connectproto.DecodeB64(ident.PubKeyB64)
			kB, err2 := connectproto.DecodeB64(ident.PrivKeyB64)
			if err1 == nil && err2 == nil && len(pB) == ed25519.PublicKeySize && len(kB) == ed25519.PrivateKeySize {
				pub = ed25519.PublicKey(pB)
				priv = ed25519.PrivateKey(kB)
			}
		}
	}
	if len(pub) != ed25519.PublicKeySize || len(priv) != ed25519.PrivateKeySize {
		return nil
	}
	pc := NewPeerClient(pub, priv, &http.Client{Timeout: 180 * time.Second})
	if m.nowFn != nil {
		pc.nowFn = m.nowFn
	}
	m.peerClient = pc
	return pc
}

// listOnlineDesktopPeerTargets returns all reachable online same-space desktop peers
// with Connect allowed. Works even when local Connect is disabled, as long as Sync Space is active.
func (m *Manager) listOnlineDesktopPeerTargets(ctx context.Context) []PeerTarget {
	if m == nil || m.store == nil {
		return nil
	}
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return nil
	}
	st := coord.Status(ctx)
	if st == nil || !st.Enabled || strings.TrimSpace(st.SpaceID) == "" {
		return nil
	}
	spaceID := strings.TrimSpace(st.SpaceID)
	selfHostID := m.SelfHostID(ctx)

	relayURL := ""
	if cfg, err := m.store.LoadSettings(ctx); err == nil {
		sc := cfg.EffectiveSyncConfig()
		cc := cfg.EffectiveConnectConfig()
		if strings.TrimSpace(sc.RelayURL) != "" {
			relayURL = strings.TrimRight(strings.TrimSpace(sc.RelayURL), "/")
		} else if strings.TrimSpace(cc.RelayURL) != "" {
			relayURL = strings.TrimRight(strings.TrimSpace(cc.RelayURL), "/")
		}
	}
	if relayURL == "" {
		m.mu.RLock()
		relayURL = strings.TrimRight(strings.TrimSpace(m.relayURL), "/")
		m.mu.RUnlock()
	}

	profileByHost := make(map[string]domain.SyncPeerProfile, len(st.Peers))
	for _, p := range st.Peers {
		if hid := strings.TrimSpace(p.HostID); hid != "" {
			profileByHost[strings.ToLower(hid)] = p
		}
	}
	pubByHost := make(map[string]string, len(st.Members))
	for _, mem := range st.Members {
		if mem.Role != "" && !strings.EqualFold(strings.TrimSpace(mem.Role), domain.SyncRoleDesktopAdmin) {
			continue
		}
		if hid := strings.TrimSpace(mem.HostID); hid != "" && strings.TrimSpace(mem.PubKey) != "" {
			pubByHost[strings.ToLower(hid)] = strings.TrimSpace(mem.PubKey)
		}
	}

	if peers, err := m.store.ListPairedPeersByRole(ctx, PeerRoleDesktopPeer); err == nil {
		for _, peer := range peers {
			if strings.TrimSpace(peer.SpaceID) != "" && strings.TrimSpace(peer.SpaceID) != spaceID {
				continue
			}
			hid := strings.TrimSpace(peer.HostID)
			if hid != "" && strings.TrimSpace(peer.DevicePubKey) != "" {
				if _, exists := pubByHost[strings.ToLower(hid)]; !exists {
					pubByHost[strings.ToLower(hid)] = strings.TrimSpace(peer.DevicePubKey)
				}
			}
		}
	}

	targets := make([]PeerTarget, 0, len(pubByHost))
	for lowerHid, pubKey := range pubByHost {
		if pubKey == "" {
			continue
		}
		if selfHostID != "" && strings.EqualFold(lowerHid, selfHostID) {
			continue
		}
		prof, hasProf := profileByHost[lowerHid]
		hid := lowerHid
		if hasProf && strings.TrimSpace(prof.HostID) != "" {
			hid = strings.TrimSpace(prof.HostID)
		} else {
			for _, mem := range st.Members {
				if strings.EqualFold(strings.TrimSpace(mem.HostID), lowerHid) {
					hid = strings.TrimSpace(mem.HostID)
					break
				}
			}
		}
		connectAllowed := !hasProf || prof.ConnectEnabled == nil || *prof.ConnectEnabled
		if !connectAllowed {
			continue
		}
		if hasProf && !prof.Online && len(prof.ConnectRoutes) == 0 {
			continue
		}
		routes := append([]string(nil), prof.ConnectRoutes...)
		if relayURL != "" && (!hasProf || prof.Online) {
			routes = append(routes, relayURL+"/h/"+hid)
		}
		routes = sortPeerRoutes(routes)
		if len(routes) == 0 {
			continue
		}
		targets = append(targets, PeerTarget{
			HostID:     hid,
			HostPubKey: pubKey,
			Routes:     routes,
		})
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].HostID < targets[j].HostID })
	return targets
}

// OnlineDesktopPeerHostIDs returns all currently known same-space desktop peer host IDs
// (excluding self and peers with Connect explicitly disabled), ordered online-first.
func (m *Manager) OnlineDesktopPeerHostIDs(ctx context.Context) []string {
	if m == nil || m.store == nil {
		return nil
	}
	coord := m.getSyncCoordinator()
	if coord == nil || !coord.IsEnabled() {
		return nil
	}
	st := coord.Status(ctx)
	if st == nil || !st.Enabled || strings.TrimSpace(st.SpaceID) == "" {
		return nil
	}
	spaceID := strings.TrimSpace(st.SpaceID)
	selfHostID := m.SelfHostID(ctx)

	type peerCandidate struct {
		hostID    string
		online    bool
		hasRoutes bool
	}
	candidates := make(map[string]*peerCandidate)
	ensure := func(rawHostID string) *peerCandidate {
		hid := strings.TrimSpace(rawHostID)
		if hid == "" {
			return nil
		}
		if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
			return nil
		}
		lower := strings.ToLower(hid)
		if c, ok := candidates[lower]; ok {
			return c
		}
		c := &peerCandidate{hostID: hid}
		candidates[lower] = c
		return c
	}

	disabled := make(map[string]bool)
	for _, p := range st.Peers {
		hid := strings.TrimSpace(p.HostID)
		if hid == "" {
			continue
		}
		if p.ConnectEnabled != nil && !*p.ConnectEnabled {
			disabled[strings.ToLower(hid)] = true
			continue
		}
		if c := ensure(hid); c != nil {
			if p.Online {
				c.online = true
			}
			if len(p.ConnectRoutes) > 0 {
				c.hasRoutes = true
			}
		}
	}
	for _, mem := range st.Members {
		if mem.Role != "" && !strings.EqualFold(strings.TrimSpace(mem.Role), domain.SyncRoleDesktopAdmin) {
			continue
		}
		hid := strings.TrimSpace(mem.HostID)
		if hid == "" || disabled[strings.ToLower(hid)] {
			continue
		}
		ensure(hid)
	}
	if peers, err := m.store.ListPairedPeersByRole(ctx, PeerRoleDesktopPeer); err == nil {
		for _, peer := range peers {
			if strings.TrimSpace(peer.SpaceID) != "" && strings.TrimSpace(peer.SpaceID) != spaceID {
				continue
			}
			hid := strings.TrimSpace(peer.HostID)
			if hid == "" || disabled[strings.ToLower(hid)] {
				continue
			}
			ensure(hid)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	list := make([]peerCandidate, 0, len(candidates))
	for lower, c := range candidates {
		if disabled[lower] {
			continue
		}
		list = append(list, *c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].online != list[j].online {
			return list[i].online
		}
		if list[i].hasRoutes != list[j].hasRoutes {
			return list[i].hasRoutes
		}
		return list[i].hostID < list[j].hostID
	})
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = c.hostID
	}
	return out
}

// PushHotOpsToPeer pushes freshly written SyncOps directly to a single target same-space desktop peer
// over Connect E2EE channels (preferring LAN > Tailscale > Relay).
func (m *Manager) PushHotOpsToPeer(ctx context.Context, targetHostID string, ops []domain.SyncOp) (int, error) {
	if m == nil || len(ops) == 0 || strings.TrimSpace(targetHostID) == "" {
		return 0, nil
	}
	target, _, err := m.resolvePeerTarget(ctx, targetHostID)
	if err != nil {
		return 0, err
	}
	client := m.getOrCreatePeerClient(ctx)
	if client == nil {
		return 0, &PeerUnreachableError{HostID: target.HostID, HostName: target.HostID, Reason: "no_identity"}
	}
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return client.PushHotOps(pCtx, target, ops)
}

// PushHotOpsToPeers pushes freshly written SyncOps best-effort to known online same-space desktop peers
// over Connect E2EE channels (preferring LAN > Tailscale > Relay) for sub-second hot sync.
func (m *Manager) PushHotOpsToPeers(ctx context.Context, ops []domain.SyncOp) {
	if len(ops) == 0 || m.store == nil {
		return
	}
	targets := m.listOnlineDesktopPeerTargets(ctx)
	if len(targets) == 0 {
		return
	}
	client := m.getOrCreatePeerClient(ctx)
	if client == nil {
		return
	}

	var wg sync.WaitGroup
	for _, tgt := range targets {
		wg.Add(1)
		go func(target PeerTarget) {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			_, _ = client.PushHotOps(pCtx, target, ops)
		}(tgt)
	}
	wg.Wait()
}
